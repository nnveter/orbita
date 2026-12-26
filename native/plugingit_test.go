package main

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// hub is GitHub as far as plugins need it: it checks signatures, scopes and
// the exchange of codes, as the real one does.
type hub struct {
	t  *testing.T
	mu sync.Mutex
	*httptest.Server
	key    *rsa.PrivateKey
	repos  map[string]*hubRepo
	tokens map[string][]string // token -> repositories, "*" to list
	users  map[string][]string // user token -> repositories of the person
	codes  map[string]string   // code -> challenge
	allow  bool                // the App is installed and may see its repositories
	limit  bool
	down   bool
	seen   []string // every request with its credentials
}

type hubRepo struct {
	id       int64
	private  bool
	refs     map[string]string            // heads/main, tags/v1 -> SHA
	commits  map[string]map[string]string // SHA -> files
	releases []gitRelease
}

const hubPEM = "RSA PRIVATE KEY"

func newHub(t *testing.T, q *queue) *hub {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	h := &hub{t: t, key: key, repos: map[string]*hubRepo{}, tokens: map[string][]string{}, users: map[string][]string{}, codes: map[string]string{}}
	h.Server = httptest.NewServer(http.HandlerFunc(h.serve))
	t.Cleanup(h.Close)
	t.Setenv("ORBITA_GITHUB_WEB", h.URL+"/web")
	q.gh = newGitHub(h.URL)
	t.Cleanup(func() { q.tidyPlugins(time.Now().Add(48 * time.Hour)) }) // packages that were shown only
	return h
}

func (h *hub) pem() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: hubPEM, Bytes: x509.MarshalPKCS1PrivateKey(h.key)}))
}

func (h *hub) put(repo, ref string, files map[string]string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.repos[repo]
	b, _ := json.Marshal([]any{files, len(r.commits)})
	sha := digest(b)[:40]
	r.commits[sha], r.refs[ref] = files, sha
	return sha
}

func (h *hub) add(repo string, id int64, private bool) {
	h.repos[repo] = &hubRepo{id: id, private: private, refs: map[string]string{}, commits: map[string]map[string]string{}}
}

func (h *hub) isApp(token string) bool {
	p := strings.Split(token, ".")
	if len(p) != 3 {
		return false
	}
	sum := sha256.Sum256([]byte(p[0] + "." + p[1]))
	sign, _ := base64.RawURLEncoding.DecodeString(p[2])
	if rsa.VerifyPKCS1v15(&h.key.PublicKey, crypto.SHA256, sum[:], sign) != nil {
		return false
	}
	b, _ := base64.RawURLEncoding.DecodeString(p[1])
	var c struct {
		Iss      string
		Iat, Exp int64
	}
	json.Unmarshal(b, &c)
	now := time.Now().Unix()
	return c.Iss == "42" && c.Iat <= now && c.Exp > now && c.Exp-c.Iat <= 600
}

func (h *hub) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	h.seen = append(h.seen, r.Method+" "+r.URL.String())
	say := func(code int, v any) {
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	refuse := func(code int) { say(code, map[string]string{"message": http.StatusText(code)}) }
	if h.down {
		refuse(503)
		return
	}
	if h.limit {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", fmt.Sprint(time.Now().Add(10*time.Minute).Unix()))
		refuse(403)
		return
	}
	p := r.URL.Path
	var body map[string]any
	if r.Method == "POST" {
		json.NewDecoder(r.Body).Decode(&body)
	}
	switch {
	case strings.HasPrefix(p, "/app-manifests/"):
		if p != "/app-manifests/good-code/conversions" {
			refuse(404)
			return
		}
		say(201, map[string]any{"id": 42, "client_id": "Iv1.client", "client_secret": "client-secret-value", "pem": h.pem()})
		return
	case p == "/web/login/oauth/access_token":
		if body["client_id"] != "Iv1.client" || body["client_secret"] != "client-secret-value" {
			refuse(401)
			return
		}
		if body["grant_type"] == "refresh_token" {
			if body["refresh_token"] != "ghr_one" {
				say(200, map[string]string{"error": "bad_refresh_token"})
				return
			}
			say(200, map[string]any{"access_token": "ghu_new", "refresh_token": "ghr_two", "expires_in": 28800})
			return
		}
		sum := sha256.Sum256([]byte(fmt.Sprint(body["code_verifier"])))
		if c, ok := h.codes[fmt.Sprint(body["code"])]; !ok || c != base64.RawURLEncoding.EncodeToString(sum[:]) {
			say(200, map[string]string{"error": "bad_verification_code"})
			return
		}
		delete(h.codes, fmt.Sprint(body["code"]))
		say(200, map[string]any{"access_token": "ghu_one", "refresh_token": "ghr_one", "expires_in": 28800})
		return
	case p == "/app" && h.isApp(token):
		say(200, map[string]any{"id": 42, "slug": "orbita-test", "name": "Orbita test", "html_url": h.URL, "owner": map[string]string{"login": "me"}, "permissions": readRights})
		return
	case p == "/app/installations" && h.isApp(token):
		list := []any{}
		if h.allow {
			list = append(list, map[string]any{"id": 5, "account": map[string]string{"login": "me", "type": "User"}, "repository_selection": "selected"})
		}
		say(200, list)
		return
	case p == "/app/installations/5/access_tokens" && h.isApp(token):
		rights, _ := body["permissions"].(map[string]any)
		if !h.allow || len(rights) != 2 || rights["contents"] != "read" || rights["metadata"] != "read" {
			refuse(403)
			return
		}
		name, may := "ghs_"+rand.Text(), []string{"*"}
		if list, _ := body["repositories"].([]any); len(list) == 1 {
			may = []string{"me/" + fmt.Sprint(list[0])}
		}
		h.tokens[name] = may
		say(201, map[string]any{"token": name, "expires_at": time.Now().Add(time.Hour)})
		return
	case p == "/user":
		login := map[string]string{"github_pat_good": "me", "ghu_one": "bob", "ghu_new": "bob"}[token]
		if login == "" {
			refuse(401)
			return
		}
		say(200, map[string]string{"login": login})
		return
	case p == "/installation/repositories" && slices.Contains(h.tokens[token], "*"):
		list := []any{}
		for name, x := range h.repos {
			if x.private {
				list = append(list, map[string]any{"id": x.id, "full_name": name, "private": true})
			}
		}
		say(200, map[string]any{"repositories": list})
		return
	case p == "/user/installations/5/repositories" && h.users[token] != nil:
		list := []any{}
		for _, name := range h.users[token] {
			list = append(list, map[string]any{"id": h.repos[name].id, "full_name": name, "private": true})
		}
		say(200, map[string]any{"repositories": list})
		return
	}
	parts := strings.SplitN(strings.TrimPrefix(r.URL.EscapedPath(), "/repos/"), "/", 3)
	if !strings.HasPrefix(p, "/repos/") || len(parts) < 2 {
		refuse(404)
		return
	}
	name := parts[0] + "/" + parts[1]
	repo := h.repos[name]
	rest := ""
	if len(parts) > 2 {
		rest, _ = url.PathUnescape(parts[2])
	}
	if rest == "installation" && h.isApp(token) {
		if repo == nil || !h.allow {
			refuse(404)
			return
		}
		say(200, map[string]any{"id": 5})
		return
	}
	if token != "" && h.tokens[token] == nil && h.users[token] == nil && token != "github_pat_good" {
		refuse(401)
		return
	}
	if repo == nil || repo.private && token != "github_pat_good" && !slices.Contains(h.tokens[token], name) && !slices.Contains(h.users[token], name) {
		refuse(404)
		return
	}
	switch {
	case rest == "":
		say(200, map[string]any{"id": repo.id, "full_name": name, "private": repo.private, "default_branch": "main"})
	case rest == "releases/latest":
		for _, x := range repo.releases {
			if !x.Preview {
				say(200, x)
				return
			}
		}
		refuse(404)
	case rest == "releases":
		say(200, repo.releases)
	case rest == "tags" || rest == "branches":
		list := []any{}
		for ref := range repo.refs {
			if n, ok := strings.CutPrefix(ref, map[string]string{"tags": "tags/", "branches": "heads/"}[rest]); ok {
				list = append(list, map[string]string{"name": n})
			}
		}
		say(200, list)
	case strings.HasPrefix(rest, "commits/"):
		ref := strings.TrimPrefix(rest, "commits/")
		sha := repo.refs[ref]
		if repo.commits[ref] != nil {
			sha = ref
		}
		if sha == "" {
			refuse(422)
			return
		}
		say(200, map[string]string{"sha": sha})
	case strings.HasPrefix(rest, "contents/"):
		ref := r.URL.Query().Get("ref")
		files := repo.commits[ref]
		if files == nil {
			files = repo.commits[repo.refs["tags/"+ref]]
		}
		text, ok := files[strings.TrimPrefix(rest, "contents/")]
		if !ok {
			refuse(404)
			return
		}
		say(200, map[string]string{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(text))})
	case strings.HasPrefix(rest, "zipball/"):
		sha := strings.TrimPrefix(rest, "zipball/")
		files := map[string]string{}
		for k, v := range repo.commits[sha] {
			files[strings.ReplaceAll(name, "/", "-")+"-"+sha[:7]+"/"+k] = v
		}
		w.Write(zipOf(h.t, files))
	default:
		refuse(404)
	}
}

func (h *hub) release(repo string, files map[string]string, tag string) string {
	sha := h.put(repo, "tags/"+tag, files)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.repos[repo].releases = append([]gitRelease{{Tag: tag, Name: tag, HTML: "https://github.com/" + repo, At: time.Now(), Preview: strings.Contains(tag, "-")}}, h.repos[repo].releases...)
	return sha
}

func install(t *testing.T, link, key string, src PluginSource) (pluginPreview, error) {
	t.Helper()
	var p pluginPreview
	if err := work(link, key, workRequest{Action: "plugin-preview", Plugin: &pluginRequest{Source: &src}}, &p); err != nil {
		return p, err
	}
	return p, work(link, key, workRequest{Action: "plugin-install", Plugin: agree(p)}, nil)
}

func TestPluginFromPublicGitHub(t *testing.T) {
	q, link := newMain(t)
	h := newHub(t, q)
	h.add("me/tiny", 7, false)
	old := h.release("me/tiny", tinyFiles(), "v1.0.0")
	h.put("me/tiny", "heads/main", tinyFiles("version: 1.0.0", "version: 1.5.0-dev"))
	p, err := install(t, link, "admin", PluginSource{Repo: "https://github.com/me/tiny"})
	if err != nil {
		t.Fatal(err)
	}
	if s := p.Source; s.SHA != old || s.RepoID != 7 || s.RefKind != "release" || s.Ref != "v1.0.0" || s.Private {
		t.Fatalf("%+v", s)
	}
	id := "com.example.tiny"
	check := func() *PluginRelease {
		t.Helper()
		var out struct{ Available *PluginRelease }
		if err := work(link, "admin", workRequest{Action: "plugin-check", ID: id}, &out); err != nil {
			t.Fatal(err)
		}
		return out.Available
	}
	if a := check(); a != nil {
		t.Fatalf("%+v", a)
	}
	h.release("me/tiny", tinyFiles("version: 1.0.0", "version: 2.0.0-rc.1"), "v2.0.0-rc.1")
	if a := check(); a != nil {
		t.Fatal("a preview is offered to those who did not ask")
	}
	h.release("me/tiny", tinyFiles("version: 1.0.0", "version: 1.2.0", "settings.store]", "settings.store, network]"), "v1.2.0")
	if a := check(); a == nil || a.Version != "1.2.0" || !slices.Equal(a.Permissions, []string{allowNetwork}) {
		t.Fatalf("%+v", a)
	}
	// Even with automatic updates new permissions wait for a person.
	yes := true
	if err := work(link, "admin", workRequest{Action: "plugin-settings", ID: id, Plugin: &pluginRequest{AutoUpdate: &yes}}, nil); err != nil {
		t.Fatal(err)
	}
	q.autoUpdatePlugin(id)
	if v := q.plugin(id).version(0).Manifest.Version; v != "1.0.0" {
		t.Fatal(v)
	}
	h.release("me/tiny", tinyFiles("version: 1.0.0", "version: 1.3.0"), "v1.3.0")
	check()
	q.autoUpdatePlugin(id)
	if x := q.plugin(id); x.version(0).Manifest.Version != "1.3.0" || x.Available != nil {
		t.Fatalf("%s %+v", x.version(0).Manifest.Version, x.Log)
	}
	// GitHub is away: the installed version works, the page and tools too.
	h.down = true
	trust(t, link, "a")
	if err := work(link, "admin", workRequest{Action: "launch", Template: tinyEcho}, nil); err != nil {
		t.Fatal(err)
	}
	refusedWith(t, work(link, "admin", workRequest{Action: "plugin-check", ID: id}, nil), "недоступен")
	h.down, h.limit = false, true
	refusedWith(t, work(link, "admin", workRequest{Action: "plugin-check", ID: id}, nil), "лимит")
	h.limit = false
	// Damaged: the same commit gives the same package.
	if err := work(link, "admin", workRequest{Action: "plugin-reinstall", ID: id}, nil); err != nil {
		t.Fatal(err)
	}
	if x := q.plugin(id); len(x.Versions) != 2 {
		t.Fatal(len(x.Versions))
	}
	// Another repository took the name.
	h.repos["me/tiny"].id = 8
	refusedWith(t, work(link, "admin", workRequest{Action: "plugin-check", ID: id}, nil), "заменён другим")
	_, err = install(t, link, "admin", PluginSource{Repo: "me/tiny"})
	refusedWith(t, err, "другого источника")
	// Kinds of references, and a folder of a larger repository.
	h.add("me/many", 9, false)
	inside := map[string]string{"README.md": "x"}
	for k, v := range tinyFiles("id: com.example.tiny", "id: com.example.other") {
		inside["plugins/tiny/"+k] = v
	}
	sha := h.put("me/many", "heads/main", inside)
	if p, err := install(t, link, "admin", PluginSource{Repo: "https://github.com/me/many/tree/main/plugins/tiny"}); err != nil || p.Source.RefKind != "branch" || p.Source.SHA != sha || p.Source.Path != "plugins/tiny" {
		t.Fatalf("%v %+v", err, p.Source)
	}
	if p, err := install(t, link, "admin", PluginSource{Repo: "me/many", Ref: sha, Path: "plugins/tiny"}); err != nil || p.Source.RefKind != "commit" {
		t.Fatalf("%v %+v", err, p.Source)
	}
	for repo, want := range map[string]string{"me/none": "не найден", "https://gitlab.com/me/tiny": "github.com", "me": "owner/name"} {
		_, err := install(t, link, "admin", PluginSource{Repo: repo})
		refusedWith(t, err, want)
	}
	_, err = install(t, link, "admin", PluginSource{Repo: "me/many", Ref: "none"})
	refusedWith(t, err, "нет «none»")
}

func TestGitHubRedirects(t *testing.T) {
	g := newGitHub("http://127.0.0.1:1")
	for link, ok := range map[string]bool{"http://127.0.0.1:1/x": true, "https://codeload.github.com/x": true, "https://objects.githubusercontent.com/x": true, "http://codeload.github.com/x": false,
		"https://evil.example/x": false, "http://169.254.169.254/": false, "https://github.com.evil.example/": false, "https://github.com:8443/": false} {
		r, _ := http.NewRequest("GET", link, nil)
		if (g.redirects(r, nil) == nil) != ok {
			t.Error(link)
		}
	}
}

// The whole way of a private repository: registration of the App, its
// installation, a plugin, and then access is taken back.
func TestPluginFromPrivateGitHub(t *testing.T) {
	q, link := newMain(t)
	h := newHub(t, q)
	h.add("me/secret", 11, true)
	h.add("me/other", 12, true)
	h.release("me/secret", tinyFiles(), "v1.0.0")
	h.release("me/other", tinyFiles("id: com.example.tiny", "id: com.example.other"), "v1.0.0")
	_, err := install(t, link, "admin", PluginSource{Repo: "me/secret"})
	refusedWith(t, err, "Для приватного репозитория требуется подключение GitHub")

	boss := addUser(t, q, "zed", false, permAdmin)
	begin := func(key string) string {
		t.Helper()
		var out struct{ URL string }
		if err := work(link, key, workRequest{Action: "github-app-start", GitHub: &gitRequest{Origin: link}}, &out); err != nil {
			t.Fatal(err)
		}
		return out.URL
	}
	page := func(at string) (*http.Response, string) {
		t.Helper()
		c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := c.Get(link + at)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	start := begin("admin")
	_, text := page(start)
	m := regexp.MustCompile(`name="manifest" value="([^"]+)"`).FindStringSubmatch(text)
	if m == nil || !strings.Contains(text, h.URL+"/web/settings/apps/new?state=") {
		t.Fatal(text)
	}
	var man struct {
		Permissions map[string]string `json:"default_permissions"`
		Redirect    string            `json:"redirect_url"`
		Public      bool
	}
	if json.Unmarshal([]byte(html.UnescapeString(m[1])), &man); len(man.Permissions) != 2 || man.Permissions["contents"] != "read" || man.Public || man.Redirect != link+"/github/callback" {
		t.Fatalf("%+v", man)
	}
	state := strings.TrimPrefix(start, "/github/start?state=")
	resp, _ := page("/github/callback?code=good-code&state=" + state)
	if to := resp.Header.Get("Location"); to != "/#plugins/github/finish/"+state+"/good-code" {
		t.Fatal(to)
	}
	if resp, _ := page("/github/callback?code=%3Cscript%3E&state=x"); resp.Header.Get("Location") != "/#plugins/github/refused" {
		t.Fatal("a strange code passed")
	}
	finish := func(key, state, code string) error {
		return work(link, key, workRequest{Action: "github-finish", GitHub: &gitRequest{State: state, Code: code}}, nil)
	}
	// Somebody else's session cannot finish it, and spoils it for good.
	refusedWith(t, finish(boss, state, "good-code"), "в другом сеансе")
	refusedWith(t, finish("admin", state, "good-code"), "устарело")
	state = strings.TrimPrefix(begin("admin"), "/github/start?state=")
	if err := finish("admin", state, "good-code"); err != nil {
		t.Fatal(err)
	}
	refusedWith(t, finish("admin", state, "good-code"), "устарело")
	refusedWith(t, finish("admin", "made-up", "good-code"), "устарело")

	conn := q.GitHubs[0].ID
	src := PluginSource{Repo: "me/secret", Connection: conn}
	_, err = install(t, link, "admin", src)
	refusedWith(t, err, "Перечень репозиториев задаётся в настройках GitHub App")
	h.allow = true
	if err := work(link, "admin", workRequest{Action: "github-refresh", ID: conn}, nil); err != nil || len(q.GitHubs[0].Installs) != 1 {
		t.Fatal(err)
	}
	var repos []gitRepo
	if err := work(link, "admin", workRequest{Action: "github-repos", ID: conn}, &repos); err != nil || len(repos) != 2 {
		t.Fatal(err, repos)
	}
	p, err := install(t, link, "admin", src)
	if err != nil || !p.Source.Private {
		t.Fatal(err)
	}
	for _, may := range h.tokens {
		if len(may) != 1 {
			t.Fatal("a token for more than it is needed for", may)
		}
	}

	// A manager of plugins gets nothing by himself, then only what GitHub
	// shows to him.
	mia := addUser(t, q, "mia", false, permPluginsManage)
	_, err = install(t, link, mia, src)
	refusedWith(t, err, "Подключение GitHub не найдено")
	for _, a := range []string{"github-remove", "github-users", "github-app-start", "github-refresh", "github-token-add"} {
		refusedWith(t, work(link, mia, workRequest{Action: a, ID: conn, GitHub: &gitRequest{Origin: link}}, nil), "прав")
	}
	work(link, "admin", workRequest{Action: "github-users", ID: conn, GitHub: &gitRequest{Users: []string{"mia"}}}, nil)
	_, err = install(t, link, mia, src)
	refusedWith(t, err, "Требуется вход в GitHub")
	var out struct{ URL string }
	if err := work(link, mia, workRequest{Action: "github-user-start", ID: conn, GitHub: &gitRequest{Origin: link}}, &out); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(out.URL)
	v := u.Query()
	if v.Get("code_challenge_method") != "S256" || len(v.Get("code_challenge")) != 43 || v.Get("scope") != "" {
		t.Fatal(out.URL)
	}
	h.codes["user-code"], h.users["ghu_one"], h.users["ghu_new"] = v.Get("code_challenge"), []string{"me/other"}, []string{"me/other"}
	if err := finish(mia, v.Get("state"), "user-code"); err != nil {
		t.Fatal(err)
	}
	if err := work(link, mia, workRequest{Action: "github-repos", ID: conn}, &repos); err != nil || len(repos) != 1 || repos[0].Name != "me/other" {
		t.Fatal(err, repos)
	}
	_, err = install(t, link, mia, src)
	refusedWith(t, err, "не найден")
	// An old sign-in is renewed.
	q.Lock()
	q.GitUsers[0].Expires = 1
	q.Unlock()
	if _, err = install(t, link, mia, PluginSource{Repo: "me/other", Connection: conn}); err != nil {
		t.Fatal(err)
	}
	if q.seal.open(q.GitUsers[0].Token) != "ghu_new" {
		t.Fatal("not renewed")
	}

	// Nothing secret in views, the journal, addresses or tasks.
	var all strings.Builder
	for _, a := range []workRequest{{Action: "github-connections"}, {Action: "plugins"}, {Action: "plugin", ID: "com.example.tiny"}} {
		var x any
		if err := work(link, "admin", a, &x); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(x)
		all.Write(b)
	}
	trust(t, link, "a")
	work(link, "admin", workRequest{Action: "launch", Template: tinyEcho}, nil)
	b, _ := json.Marshal(q.Jobs)
	all.Write(b)
	b, _ = os.ReadFile(q.auditPath())
	all.Write(b)
	b, _ = os.ReadFile(q.file)
	all.Write(b)
	all.WriteString(strings.Join(h.seen, "\n"))
	secrets := []string{"client-secret-value", "ghu_one", "ghu_new", "ghr_", hubPEM}
	for x := range h.tokens {
		secrets = append(secrets, x)
	}
	for _, x := range secrets {
		if strings.Contains(all.String(), x) {
			t.Error("leaked", x)
		}
	}

	// Access is taken back at GitHub: the installed version stays.
	h.allow = false
	q.forgetTokens(conn)
	refusedWith(t, work(link, "admin", workRequest{Action: "plugin-check", ID: "com.example.tiny"}, nil), "не найден")
	if err := work(link, "admin", workRequest{Action: "launch", Template: tinyEcho}, nil); err != nil {
		t.Fatal(err)
	}
	if err := work(link, "admin", workRequest{Action: "github-remove", ID: conn}, nil); err != nil || len(q.GitHubs)+len(q.GitUsers) != 0 {
		t.Fatal(err)
	}
	refusedWith(t, work(link, "admin", workRequest{Action: "plugin-check", ID: "com.example.tiny"}, nil), "Подключение GitHub не найдено")

	// The spare way: a token with little.
	add := func(token string) error {
		return work(link, "admin", workRequest{Action: "github-token-add", GitHub: &gitRequest{Token: token}}, nil)
	}
	refusedWith(t, add("ghp_classic"), "fine-grained")
	refusedWith(t, add("github_pat_bad"), "отклонил доступ")
	if err := add("github_pat_good"); err != nil {
		t.Fatal(err)
	}
	if err := work(link, "admin", workRequest{Action: "plugin-remove", ID: "com.example.tiny"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := install(t, link, "admin", PluginSource{Repo: "me/secret", Connection: q.GitHubs[0].ID}); err != nil {
		t.Fatal(err)
	}
}
