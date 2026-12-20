package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// GitHub access for projects: repository info, source archives, webhooks
// and commit statuses. Tokens are stored sealed with a key derived from the
// administrator key, so a copy of jobs.json alone does not reveal them.

var repoPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$`)

type github struct {
	api    string
	client *http.Client
}

func newGitHub(api string) *github {
	return &github{api: strings.TrimRight(api, "/"), client: &http.Client{Timeout: 5 * time.Minute}}
}

// parseRepo accepts owner/name or a github.com URL.
func parseRepo(s string) (string, error) {
	s = strings.TrimSpace(s)
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		if !strings.EqualFold(u.Host, "github.com") && !strings.EqualFold(u.Host, "www.github.com") {
			return "", errors.New("поддерживаются репозитории github.com")
		}
		s = strings.Trim(u.Path, "/")
	}
	s = strings.TrimSuffix(s, ".git")
	if !repoPattern.MatchString(s) {
		return "", errors.New("укажите репозиторий как owner/name или ссылку https://github.com/owner/name")
	}
	return s, nil
}

func (g *github) do(method, path, token string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, g.api+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "orbita-cluster")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return fmt.Errorf("GitHub недоступен: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var e struct{ Message string }
		json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&e)
		switch resp.StatusCode {
		case 401:
			return errors.New("GitHub отклонил токен")
		case 403, 404:
			return fmt.Errorf("нет доступа к репозиторию или ресурсу (%d %s). Для приватного репозитория нужен токен", resp.StatusCode, e.Message)
		}
		return fmt.Errorf("GitHub: %d %s", resp.StatusCode, e.Message)
	}
	if out == nil {
		return nil
	}
	if w, ok := out.(io.Writer); ok {
		_, err = io.Copy(w, resp.Body)
		return err
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
}

type repoInfo struct {
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private"`
}

func (g *github) repo(repo, token string) (repoInfo, error) {
	var r repoInfo
	err := g.do("GET", "/repos/"+repo, token, nil, &r)
	return r, err
}

type commitInfo struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
		Author  struct {
			Name string `json:"name"`
		} `json:"author"`
	} `json:"commit"`
}

func (g *github) commit(repo, ref, token string) (commitInfo, error) {
	var c commitInfo
	err := g.do("GET", "/repos/"+repo+"/commits/"+url.PathEscape(ref), token, nil, &c)
	return c, err
}

// archive downloads the repository at a commit as a zip.
func (g *github) archive(repo, sha, token string, limit int64) ([]byte, error) {
	var buf limitedBuffer
	buf.limit = limit
	if err := g.do("GET", "/repos/"+repo+"/zipball/"+url.PathEscape(sha), token, nil, &buf); err != nil {
		return nil, err
	}
	if buf.over {
		return nil, fmt.Errorf("репозиторий больше %d МиБ", limit>>20)
	}
	return buf.Bytes(), nil
}

type limitedBuffer struct {
	bytes.Buffer
	limit int64
	over  bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if int64(b.Len()+len(p)) > b.limit {
		b.over = true
		return 0, errors.New("too large")
	}
	return b.Buffer.Write(p)
}

type contentEntry struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// listing returns names in the project folder; folders end with a slash.
func (g *github) listing(repo, ref, root, token string) ([]string, error) {
	var entries []contentEntry
	p := "/repos/" + repo + "/contents/" + strings.Trim(root, "/") + "?ref=" + url.QueryEscape(ref)
	if err := g.do("GET", p, token, nil, &entries); err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.Type == "dir" {
			out = append(out, e.Name+"/")
		} else {
			out = append(out, e.Name)
		}
	}
	return out, nil
}

func (g *github) file(repo, ref, path, token string) []byte {
	var c struct {
		Content, Encoding string
	}
	p := "/repos/" + repo + "/contents/" + strings.Trim(path, "/") + "?ref=" + url.QueryEscape(ref)
	if g.do("GET", p, token, nil, &c) != nil || c.Encoding != "base64" {
		return nil
	}
	b, _ := base64.StdEncoding.DecodeString(strings.ReplaceAll(c.Content, "\n", ""))
	return b
}

func (g *github) createHook(repo, token, target, secret string) (int64, error) {
	var out struct {
		ID int64 `json:"id"`
	}
	body := map[string]any{"name": "web", "active": true, "events": []string{"push", "pull_request"},
		"config": map[string]string{"url": target, "content_type": "json", "secret": secret, "insecure_ssl": "0"}}
	err := g.do("POST", "/repos/"+repo+"/hooks", token, body, &out)
	return out.ID, err
}

func (g *github) deleteHook(repo, token string, id int64) {
	g.do("DELETE", fmt.Sprintf("/repos/%s/hooks/%d", repo, id), token, nil, nil)
}

// status reports a deployment on the commit, like other hosting platforms do.
func (g *github) status(repo, token, sha, state, target, description string) {
	if token == "" || sha == "" {
		return
	}
	body := map[string]string{"state": state, "description": clip(description, 140), "context": "Orbita"}
	if strings.HasPrefix(target, "https://") {
		body["target_url"] = target
	}
	g.do("POST", "/repos/"+repo+"/statuses/"+sha, token, body, nil)
}

// validSignature checks X-Hub-Signature-256 of a webhook delivery.
func validSignature(secret string, body []byte, header string) bool {
	sig, ok := strings.CutPrefix(header, "sha256=")
	if !ok || secret == "" {
		return false
	}
	want, err := hex.DecodeString(sig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), want)
}

// sealer encrypts stored secrets such as GitHub tokens.
type sealer struct{ aead cipher.AEAD }

func newSealer(adminKey string) *sealer {
	key := sha256.Sum256([]byte("orbita-secrets:" + adminKey))
	block, _ := aes.NewCipher(key[:])
	aead, _ := cipher.NewGCM(block)
	return &sealer{aead}
}

func (s *sealer) seal(plain string) string {
	if plain == "" {
		return ""
	}
	nonce := make([]byte, s.aead.NonceSize())
	rand.Read(nonce)
	return base64.StdEncoding.EncodeToString(s.aead.Seal(nonce, nonce, []byte(plain), nil))
}

func (s *sealer) open(sealed string) string {
	b, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil || len(b) < s.aead.NonceSize() {
		return ""
	}
	plain, err := s.aead.Open(nil, b[:s.aead.NonceSize()], b[s.aead.NonceSize():], nil)
	if err != nil {
		return ""
	}
	return string(plain)
}
