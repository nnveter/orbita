package main

// Packages of plugins from GitHub. Public repositories need nothing. Private
// ones are reached through a GitHub App of this very cluster: the panel walks
// the administrator through its registration (App Manifest Flow), and Main
// then asks for tokens that live an hour and see one repository. A
// fine-grained token is the spare way. Hosting keeps its own access (github.go).
//
// Keys and tokens are sealed on Main and go to GitHub only: never to devices,
// pages, logs or addresses.

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// GitConnection is access to GitHub for plugins.
type GitConnection struct {
	ID, Kind, Name string // app or token
	Account        string `json:",omitempty"`
	URL            string `json:",omitempty"` // the page of the App
	AppID          int64  `json:",omitempty"`
	Slug           string `json:",omitempty"`
	ClientID       string `json:",omitempty"`
	// Sealed: the key and the client's secret of the App, or the token.
	Key    string `json:",omitempty"`
	Secret string `json:",omitempty"`
	// Users may take plugins through it; nobody but administrators unless
	// named here.
	Users    []string     `json:",omitempty"`
	Installs []gitInstall `json:",omitempty"`
	Created  int64
	Checked  int64  `json:",omitempty"`
	Error    string `json:",omitempty"`
}

type gitInstall struct {
	ID        int64
	Account   string
	Kind      string `json:",omitempty"` // User or Organization
	Selection string `json:",omitempty"` // all or selected
	URL       string `json:",omitempty"`
	Suspended bool   `json:",omitempty"`
}

// GitUser is a sign-in of one user at an App shared by the administrator: they
// reach only repositories GitHub itself shows them.
type GitUser struct {
	User, Connection, Login string
	Token                   string // sealed
	Refresh                 string `json:",omitempty"`
	Expires                 int64  `json:",omitempty"`
}

type gitRequest struct {
	Name, Org, Origin     string `json:",omitempty"`
	AppID                 int64  `json:",omitempty"`
	Key, ClientID, Secret string `json:",omitempty"`
	Token                 string `json:",omitempty"`
	State, Code           string `json:",omitempty"`
	Users                 []string
}

type gitFlow struct {
	kind, user, session, connection string
	origin, org, name, verifier     string
	expires                         time.Time
}

type gitToken struct {
	value   string
	expires time.Time
}

/* Asking GitHub */

// ghError keeps the status, for one text would not tell an expired token from
// a repository that is not there.
type ghError struct {
	Status int
	Text   string
}

func (e ghError) Error() string { return e.Text }

func ghStatus(err error) int {
	var e ghError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// gitHubWeb is where people sign in; tests have their own.
func gitHubWeb() string {
	return strings.TrimRight(env("ORBITA_GITHUB_WEB", "https://github.com"), "/")
}

func (g *github) redirects(r *http.Request, via []*http.Request) error {
	if len(via) > 5 {
		return errors.New("слишком много перенаправлений")
	}
	if api, err := url.Parse(g.api); err == nil && r.URL.Host == api.Host && r.URL.Scheme == api.Scheme {
		return nil
	}
	if h := strings.ToLower(r.URL.Hostname()); r.URL.Scheme == "https" && r.URL.Port() == "" && (h == "github.com" || h == "codeload.github.com" || strings.HasSuffix(h, ".githubusercontent.com")) {
		return nil
	}
	return errors.New("перенаправление на посторонний адрес " + r.URL.Hostname())
}

// ask makes one request with limits of time and size. auth is a token; out is
// a value for JSON or a writer.
func (g *github) ask(method, address, auth string, body, out any) error {
	limit := time.Minute
	w, file := out.(io.Writer)
	if file {
		limit = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	if strings.HasPrefix(address, "/") {
		address = g.api + address
	}
	req, err := http.NewRequestWithContext(ctx, method, address, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if !strings.HasPrefix(address, g.api+"/") {
		req.Header.Set("Accept", "application/json")
	}
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "orbita-cluster")
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c := &http.Client{CheckRedirect: g.redirects}
	resp, err := c.Do(req)
	if err != nil {
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err // the address may hold a code
		}
		return ghError{0, "GitHub недоступен: " + err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var e struct{ Message string }
		json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&e)
		text := "GitHub: " + strconv.Itoa(resp.StatusCode) + " " + clipName(e.Message, 200)
		switch h := resp.Header; {
		case resp.StatusCode == 429 || resp.StatusCode == 403 && (h.Get("X-RateLimit-Remaining") == "0" || h.Get("Retry-After") != ""):
			text = "Исчерпан лимит запросов к GitHub"
			if at, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
				text += fmt.Sprintf(". Повторный запрос возможен через %d мин", max(1, int(time.Until(time.Unix(at, 0)).Minutes())+1))
			} else if s, err := strconv.Atoi(h.Get("Retry-After")); err == nil {
				text += fmt.Sprintf(". Повторный запрос возможен через %d с", s)
			}
			if auth == "" {
				text += ". Подключение GitHub увеличивает лимит"
			}
			return ghError{429, text}
		case resp.StatusCode == 401:
			text = "GitHub отклонил доступ: ключ или токен отозван либо истёк. Требуется повторное подключение"
		case resp.StatusCode == 403:
			text = "GitHub запретил доступ: " + clipName(e.Message, 200)
		case resp.StatusCode >= 500:
			text = "GitHub временно недоступен: " + resp.Status
		}
		return ghError{resp.StatusCode, text}
	}
	if out == nil {
		return nil
	}
	if file {
		if _, err = io.Copy(w, resp.Body); err != nil && !isBad(err) {
			return ghError{0, "Загрузка из GitHub прервана: " + err.Error()}
		}
		return err
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out); err != nil {
		return ghError{0, "Некорректный ответ GitHub"}
	}
	return nil
}

/* The App */

func appKey(text string) (*rsa.PrivateKey, error) {
	b, _ := pem.Decode([]byte(strings.TrimSpace(text)))
	if b == nil {
		return nil, badAt("Key", "Требуется полный закрытый ключ, включая строки BEGIN и END")
	}
	if k, err := x509.ParsePKCS1PrivateKey(b.Bytes); err == nil {
		return k, nil
	}
	x, err := x509.ParsePKCS8PrivateKey(b.Bytes)
	k, ok := x.(*rsa.PrivateKey)
	if err != nil || !ok {
		return nil, badAt("Key", "Закрытый ключ приложения не распознан")
	}
	return k, nil
}

// appToken signs a pass of the App itself, good for a few minutes.
func appToken(id int64, key *rsa.PrivateKey, now time.Time) (string, error) {
	part := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	text := part(map[string]string{"alg": "RS256", "typ": "JWT"}) + "." + part(map[string]any{"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(8 * time.Minute).Unix(), "iss": strconv.FormatInt(id, 10)})
	sum := sha256.Sum256([]byte(text))
	sign, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	return text + "." + base64.RawURLEncoding.EncodeToString(sign), err
}

func (q *queue) appPass(c GitConnection) (string, error) {
	text := q.seal.open(c.Key)
	if text == "" {
		return "", bad("Ключ подключения GitHub недоступен: изменён ключ администратора. Требуется повторное подключение")
	}
	key, err := appKey(text)
	if err != nil {
		return "", err
	}
	return appToken(c.AppID, key, time.Now())
}

// readRights is all a token of an App may ever do here.
var readRights = map[string]string{"contents": "read", "metadata": "read"}

// installToken gets a token of an installation, for one repository or, with
// an empty name, to list them. Called without the lock.
func (q *queue) installToken(c GitConnection, install int64, repo string) (string, error) {
	key := fmt.Sprintf("%s/%d/%s", c.ID, install, strings.ToLower(repo))
	if v, ok := q.gitTokens.Load(key); ok && time.Until(v.(gitToken).expires) > 5*time.Minute {
		return v.(gitToken).value, nil
	}
	pass, err := q.appPass(c)
	if err != nil {
		return "", err
	}
	body := map[string]any{"permissions": readRights}
	if repo != "" {
		body["repositories"] = []string{path.Base(repo)}
	}
	var out struct {
		Token   string    `json:"token"`
		Expires time.Time `json:"expires_at"`
	}
	if err := q.gh.ask("POST", fmt.Sprintf("/app/installations/%d/access_tokens", install), pass, body, &out); err != nil {
		switch ghStatus(err) {
		case 403:
			return "", ghError{403, "Установка GitHub App приостановлена или не предоставляет право чтения содержимого"}
		case 404, 422:
			return "", ghError{404, "Доступ GitHub App к репозиторию отозван. Репозиторий выбирается в настройках установки в GitHub"}
		}
		return "", err
	}
	q.gitTokens.Store(key, gitToken{out.Token, out.Expires})
	return out.Token, nil
}

func (q *queue) forgetTokens(connection string) {
	q.gitTokens.Range(func(k, _ any) bool {
		if strings.HasPrefix(k.(string), connection+"/") {
			q.gitTokens.Delete(k)
		}
		return true
	})
}

const noRepoText = "Репозиторий не найден или недоступен этому подключению"

// gitAccess finds a connection the user may use and a token for a repository.
// An empty connection is public access. Called without the lock.
func (q *queue) gitAccess(connection, repo, user string) (string, error) {
	if connection == "" {
		return "", nil
	}
	c, err := q.gitConnection(connection, user)
	if err != nil {
		return "", err
	}
	if c.Kind == "token" {
		if t := q.seal.open(c.Key); t != "" {
			return t, nil
		}
		return "", bad("Токен подключения GitHub недоступен. Требуется повторное подключение")
	}
	if user != "" {
		// The App may see more than this person does: GitHub decides.
		own, err := q.userToken(c, user)
		if err != nil {
			return "", err
		}
		if err := q.gh.ask("GET", "/repos/"+repo, own, nil, nil); err != nil {
			if ghStatus(err) == 404 {
				return "", ghError{404, noRepoText}
			}
			return "", err
		}
	}
	pass, err := q.appPass(c)
	if err != nil {
		return "", err
	}
	var at struct {
		ID        int64   `json:"id"`
		Suspended *string `json:"suspended_at"`
	}
	if err := q.gh.ask("GET", "/repos/"+repo+"/installation", pass, nil, &at); err != nil {
		if ghStatus(err) == 404 {
			return "", ghError{404, noRepoText + ". Перечень репозиториев задаётся в настройках GitHub App"}
		}
		return "", err
	}
	if at.Suspended != nil {
		return "", ghError{403, "Установка GitHub App приостановлена в GitHub"}
	}
	return q.installToken(c, at.ID, repo)
}

func (q *queue) gitConnection(id, user string) (GitConnection, error) {
	q.Lock()
	defer q.Unlock()
	for _, c := range q.GitHubs {
		if c.ID == id && (user == "" || slices.Contains(c.Users, user)) {
			return c, nil
		}
	}
	return GitConnection{}, bad("Подключение GitHub не найдено или недоступно")
}

func (q *queue) updateConnection(id string, f func(*GitConnection)) error {
	q.Lock()
	defer q.Unlock()
	db := q.database
	db.GitHubs = slices.Clone(q.GitHubs)
	for i := range db.GitHubs {
		if db.GitHubs[i].ID == id {
			f(&db.GitHubs[i])
			return q.save(db)
		}
	}
	return bad("Подключение GitHub не найдено")
}

// refreshConnection asks GitHub what the connection reaches now.
func (q *queue) refreshConnection(id string) error {
	c, err := q.gitConnection(id, "")
	if err != nil {
		return err
	}
	q.forgetTokens(id)
	account, installs := c.Account, []gitInstall{}
	if c.Kind == "token" {
		var who struct{ Login string }
		if err = q.gh.ask("GET", "/user", q.seal.open(c.Key), nil, &who); err == nil {
			account = who.Login
		}
	} else {
		var pass string
		var list []struct {
			ID      int64 `json:"id"`
			Account struct{ Login, Type string }
			HTML    string  `json:"html_url"`
			Select  string  `json:"repository_selection"`
			Stopped *string `json:"suspended_at"`
		}
		if pass, err = q.appPass(c); err == nil {
			err = q.gh.ask("GET", "/app/installations?per_page=100", pass, nil, &list)
		}
		for _, x := range list {
			installs = append(installs, gitInstall{x.ID, x.Account.Login, x.Account.Type, x.Select, x.HTML, x.Stopped != nil})
		}
	}
	e := q.updateConnection(id, func(c *GitConnection) {
		c.Checked, c.Error = time.Now().Unix(), ""
		if err != nil {
			c.Error = clipName(err.Error(), 300)
			return
		}
		c.Account, c.Installs = account, installs
	})
	return errors.Join(err, e)
}

type gitRepo struct {
	ID      int64  `json:"id"`
	Name    string `json:"full_name"`
	Private bool   `json:"private"`
	About   string `json:"description"`
	Branch  string `json:"default_branch"`
}

// connectionRepos lists what a user may choose from.
func (q *queue) connectionRepos(id, user string) ([]gitRepo, error) {
	c, err := q.gitConnection(id, user)
	if err != nil {
		return nil, err
	}
	out := []gitRepo{}
	pages := func(address, token string, get func(json.RawMessage) ([]gitRepo, error)) error {
		sep := "?"
		if strings.Contains(address, "?") {
			sep = "&"
		}
		for page := 1; page <= 10; page++ {
			var raw json.RawMessage
			if err := q.gh.ask("GET", fmt.Sprintf("%s%sper_page=100&page=%d", address, sep, page), token, nil, &raw); err != nil {
				return err
			}
			list, err := get(raw)
			if err != nil {
				return err
			}
			if out = append(out, list...); len(list) < 100 {
				return nil
			}
		}
		return nil
	}
	inside := func(raw json.RawMessage) ([]gitRepo, error) {
		var x struct{ Repositories []gitRepo }
		return x.Repositories, json.Unmarshal(raw, &x)
	}
	if c.Kind == "token" {
		err = pages("/user/repos?affiliation=owner,collaborator,organization_member", q.seal.open(c.Key), func(raw json.RawMessage) (list []gitRepo, err error) {
			err = json.Unmarshal(raw, &list)
			return
		})
	} else {
		own := ""
		if user != "" {
			if own, err = q.userToken(c, user); err != nil {
				return nil, err
			}
		}
		for _, x := range c.Installs {
			if x.Suspended {
				continue
			}
			if user != "" {
				if e := pages(fmt.Sprintf("/user/installations/%d/repositories", x.ID), own, inside); e != nil && ghStatus(e) != 404 && ghStatus(e) != 403 {
					err = e
				}
				continue
			}
			var t string
			if t, err = q.installToken(c, x.ID, ""); err == nil {
				err = pages("/installation/repositories", t, inside)
			}
			if err != nil {
				break
			}
		}
	}
	slices.SortFunc(out, func(a, b gitRepo) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out, err
}

// userToken is a user's own access through the App, renewed when it is old.
func (q *queue) userToken(c GitConnection, user string) (string, error) {
	defer lockEntry("git-user-" + c.ID + user)()
	q.Lock()
	i := slices.IndexFunc(q.GitUsers, func(u GitUser) bool { return u.User == user && u.Connection == c.ID })
	var u GitUser
	if i >= 0 {
		u = q.GitUsers[i]
	}
	q.Unlock()
	need := badAt("GitHubUser", "Требуется вход в GitHub: «Плагины → Подключения GitHub»")
	if i < 0 {
		return "", need
	}
	if u.Expires == 0 || time.Now().Unix() < u.Expires-300 {
		if t := q.seal.open(u.Token); t != "" {
			return t, nil
		}
		return "", need
	}
	refresh := q.seal.open(u.Refresh)
	if refresh == "" {
		return "", need
	}
	got, err := q.tradeCode(c, map[string]string{"grant_type": "refresh_token", "refresh_token": refresh})
	if err != nil {
		return "", need
	}
	return got.Access, q.keepGitUser(c.ID, user, u.Login, got)
}

type userGrant struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Expires int64  `json:"expires_in"`
	Error   string `json:"error"`
}

func (q *queue) tradeCode(c GitConnection, body map[string]string) (userGrant, error) {
	var out userGrant
	body["client_id"], body["client_secret"] = c.ClientID, q.seal.open(c.Secret)
	err := q.gh.ask("POST", gitHubWeb()+"/login/oauth/access_token", "", body, &out)
	if err == nil && (out.Error != "" || out.Access == "") {
		err = bad("Вход отклонён GitHub")
	}
	return out, err
}

func (q *queue) keepGitUser(connection, user, login string, g userGrant) error {
	q.Lock()
	defer q.Unlock()
	db := q.database
	db.GitUsers = slices.DeleteFunc(slices.Clone(q.GitUsers), func(u GitUser) bool { return u.User == user && u.Connection == connection })
	u := GitUser{User: user, Connection: connection, Login: login, Token: q.seal.seal(g.Access), Refresh: q.seal.seal(g.Refresh)}
	if g.Expires > 0 {
		u.Expires = time.Now().Unix() + g.Expires
	}
	db.GitUsers = append(db.GitUsers, u)
	return q.save(db)
}

/* Actions of the panel */

type connectionView struct {
	ID, Kind, Name, Account string
	URL                     string       `json:",omitempty"`
	Install                 string       `json:",omitempty"` // where repositories are chosen
	Users                   []string     `json:",omitempty"`
	Installs                []gitInstall `json:",omitempty"`
	Created, Checked        int64
	Error                   string `json:",omitempty"`
	// Login is the viewer's own sign-in; CanLogin that there may be one.
	Login    string `json:",omitempty"`
	CanLogin bool   `json:",omitempty"`
	Manage   bool   `json:",omitempty"`
}

func (q *queue) gitHubAction(a workRequest, t *Tenant) (any, error) {
	user := ""
	r := gitRequest{}
	if a.GitHub != nil {
		r = *a.GitHub
	}
	if t != nil {
		user = t.ID
		q.Lock()
		may := q.permsOf(t).may(permPluginsManage)
		q.Unlock()
		if !may || !slices.Contains([]string{"github-connections", "github-repos", "github-user-start", "github-user-remove", "github-finish"}, a.Action) {
			return nil, errNoPerm
		}
	}
	switch a.Action {
	case "github-connections":
		q.Lock()
		defer q.Unlock()
		out := []connectionView{}
		for _, c := range q.GitHubs {
			if user != "" && !slices.Contains(c.Users, user) {
				continue
			}
			v := connectionView{ID: c.ID, Kind: c.Kind, Name: c.Name, Account: c.Account, Created: c.Created, Checked: c.Checked, Error: c.Error, CanLogin: c.Kind == "app" && c.ClientID != "" && c.Secret != "", Manage: user == ""}
			if user == "" {
				v.URL, v.Users, v.Installs = c.URL, c.Users, c.Installs
				if c.Slug != "" {
					v.Install = gitHubWeb() + "/apps/" + c.Slug + "/installations/new"
				}
			}
			for _, u := range q.GitUsers {
				if u.User == user && u.Connection == c.ID {
					v.Login = u.Login
				}
			}
			out = append(out, v)
		}
		return out, nil
	case "github-app-start":
		origin, err := clusterOrigin(r.Origin)
		if err != nil {
			return nil, bad("Не удалось определить адрес панели")
		}
		if r.Org != "" && !regexp.MustCompile(`^[A-Za-z0-9-]{1,39}$`).MatchString(r.Org) {
			return nil, badAt("Org", "Некорректное имя организации GitHub")
		}
		state := q.startFlow(gitFlow{kind: "app", user: user, session: a.session, origin: origin, org: r.Org, name: r.Name}, time.Hour)
		return map[string]string{"URL": "/github/start?state=" + state}, nil
	case "github-finish":
		return q.finishFlow(r, user, a.session)
	case "github-app-add":
		if r.AppID <= 0 {
			return nil, badAt("AppID", "Некорректный App ID")
		}
		if _, err := appKey(r.Key); err != nil {
			return nil, err
		}
		return q.addApp(GitConnection{AppID: r.AppID, ClientID: strings.TrimSpace(r.ClientID)}, r.Key, strings.TrimSpace(r.Secret))
	case "github-token-add":
		r.Token = strings.TrimSpace(r.Token)
		if !strings.HasPrefix(r.Token, "github_pat_") {
			return nil, badAt("Token", "Требуется fine-grained токен (github_pat_…). Классические токены не поддерживаются")
		}
		var who struct{ Login string }
		if err := q.gh.ask("GET", "/user", r.Token, nil, &who); err != nil {
			return nil, err
		}
		return q.addConnection(GitConnection{Kind: "token", Name: clipName(orText(r.Name, "Токен "+who.Login), 60), Account: who.Login, Key: q.seal.seal(r.Token), Checked: time.Now().Unix()})
	case "github-refresh":
		if err := q.refreshConnection(a.ID); err != nil {
			return nil, err
		}
		return true, nil
	case "github-repos":
		return q.connectionRepos(a.ID, user)
	case "github-users":
		q.Lock()
		for _, u := range r.Users {
			if q.tenant(u) == nil {
				q.Unlock()
				return nil, bad("Пользователь не найден")
			}
		}
		q.Unlock()
		return true, q.updateConnection(a.ID, func(c *GitConnection) { c.Users = slices.Clone(r.Users) })
	case "github-remove":
		q.forgetTokens(a.ID)
		q.Lock()
		defer q.Unlock()
		db := q.database
		db.GitHubs = slices.DeleteFunc(slices.Clone(q.GitHubs), func(c GitConnection) bool { return c.ID == a.ID })
		if len(db.GitHubs) == len(q.GitHubs) {
			return nil, bad("Подключение GitHub не найдено")
		}
		db.GitUsers = slices.DeleteFunc(slices.Clone(q.GitUsers), func(u GitUser) bool { return u.Connection == a.ID })
		return true, q.save(db)
	case "github-user-start":
		c, err := q.gitConnection(a.ID, user)
		if err != nil {
			return nil, err
		}
		if c.ClientID == "" || c.Secret == "" {
			return nil, bad("Для входа пользователей требуются Client ID и Client secret приложения")
		}
		origin, err := clusterOrigin(r.Origin)
		if err != nil {
			return nil, bad("Не удалось определить адрес панели")
		}
		verifier := rand.Text() + rand.Text()
		state := q.startFlow(gitFlow{kind: "user", user: user, session: a.session, origin: origin, connection: c.ID, verifier: verifier}, 10*time.Minute)
		sum := sha256.Sum256([]byte(verifier))
		v := url.Values{"client_id": {c.ClientID}, "redirect_uri": {origin + "/github/callback"}, "state": {state}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "allow_signup": {"false"}}
		return map[string]string{"URL": gitHubWeb() + "/login/oauth/authorize?" + v.Encode()}, nil
	case "github-user-remove":
		q.Lock()
		defer q.Unlock()
		db := q.database
		db.GitUsers = slices.DeleteFunc(slices.Clone(q.GitUsers), func(u GitUser) bool { return u.User == user && u.Connection == a.ID })
		return true, q.save(db)
	}
	return nil, bad("Неизвестное действие")
}

func orText(s, usual string) string {
	if strings.TrimSpace(s) == "" {
		return usual
	}
	return strings.TrimSpace(s)
}

// startFlow remembers who went to GitHub and from which session.
func (q *queue) startFlow(f gitFlow, keep time.Duration) string {
	now := time.Now()
	q.gitFlows.Range(func(k, v any) bool {
		if now.After(v.(gitFlow).expires) {
			q.gitFlows.Delete(k)
		}
		return true
	})
	f.expires = now.Add(keep)
	state := rand.Text() + rand.Text()
	q.gitFlows.Store(state, f)
	return state
}

// finishFlow takes the code GitHub gave. It works once, in time, and for the
// very session that began: a link made by somebody else connects nothing.
func (q *queue) finishFlow(r gitRequest, user, session string) (any, error) {
	v, ok := q.gitFlows.LoadAndDelete(r.State)
	stale := bad("Подключение устарело или начато в другом сеансе. Требуется повторное подключение")
	if !ok {
		return nil, stale
	}
	f := v.(gitFlow)
	if time.Now().After(f.expires) || f.user != user || f.session != session || !flowText.MatchString(r.Code) {
		return nil, stale
	}
	if f.kind == "app" {
		var app struct {
			ID     int64  `json:"id"`
			Client string `json:"client_id"`
			Secret string `json:"client_secret"`
			PEM    string `json:"pem"`
		}
		if err := q.gh.ask("POST", "/app-manifests/"+url.PathEscape(r.Code)+"/conversions", "", nil, &app); err != nil {
			return nil, err
		}
		return q.addApp(GitConnection{AppID: app.ID, ClientID: app.Client}, app.PEM, app.Secret)
	}
	c, err := q.gitConnection(f.connection, user)
	if err != nil {
		return nil, err
	}
	got, err := q.tradeCode(c, map[string]string{"code": r.Code, "code_verifier": f.verifier, "redirect_uri": f.origin + "/github/callback"})
	if err != nil {
		return nil, err
	}
	var who struct{ Login string }
	if err := q.gh.ask("GET", "/user", got.Access, nil, &who); err != nil {
		return nil, err
	}
	return map[string]string{"ID": c.ID, "Login": who.Login}, q.keepGitUser(c.ID, user, who.Login, got)
}

// addApp checks the key of an App and connects it.
func (q *queue) addApp(c GitConnection, key, secret string) (any, error) {
	k, err := appKey(key)
	if err != nil {
		return nil, err
	}
	pass, err := appToken(c.AppID, k, time.Now())
	if err != nil {
		return nil, err
	}
	var app struct {
		ID          int64  `json:"id"`
		Slug        string `json:"slug"`
		Name        string `json:"name"`
		HTML        string `json:"html_url"`
		Client      string `json:"client_id"`
		Owner       struct{ Login string }
		Permissions map[string]string `json:"permissions"`
	}
	if err := q.gh.ask("GET", "/app", pass, nil, &app); err != nil {
		return nil, err
	}
	if app.Permissions["contents"] == "" {
		return nil, bad("У приложения отсутствует право Contents: read")
	}
	c.Kind, c.Name, c.Slug, c.URL, c.Account = "app", app.Name, app.Slug, app.HTML, app.Owner.Login
	if c.ClientID == "" {
		c.ClientID = app.Client
	}
	c.Key, c.Secret = q.seal.seal(key), q.seal.seal(secret)
	out, err := q.addConnection(c)
	if err != nil {
		return nil, err
	}
	q.refreshConnection(out["ID"]) // none is installed yet, usually
	if c.Slug != "" {
		out["Install"] = gitHubWeb() + "/apps/" + c.Slug + "/installations/new"
	}
	return out, nil
}

func (q *queue) addConnection(c GitConnection) (map[string]string, error) {
	q.Lock()
	defer q.Unlock()
	db := q.database
	db.GitHubs = slices.Clone(q.GitHubs)
	c.Created = time.Now().Unix()
	if i := slices.IndexFunc(db.GitHubs, func(x GitConnection) bool { return c.Kind == "app" && x.AppID == c.AppID }); i >= 0 {
		c.ID, c.Users, c.Created = db.GitHubs[i].ID, db.GitHubs[i].Users, db.GitHubs[i].Created // connected again
		db.GitHubs[i] = c
	} else {
		if len(db.GitHubs) >= 50 {
			return nil, bad("Достигнуто наибольшее число подключений GitHub: 50")
		}
		c.ID = rand.Text()
		db.GitHubs = append(db.GitHubs, c)
	}
	return map[string]string{"ID": c.ID, "Name": c.Name}, q.save(db)
}

var flowText = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)

// gitHubPage serves the pages between the panel and GitHub. They need no key
// and tell nothing: the panel, which has one, completes the connection.
func (q *queue) gitHubPage(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action "+gitHubWeb()+"; frame-ancestors 'none'; base-uri 'none'")
	v := r.URL.Query()
	if r.Method != "GET" {
		http.NotFound(w, r)
		return
	}
	switch r.URL.Path {
	case "/github/start":
		x, ok := q.gitFlows.Load(v.Get("state"))
		if !ok || x.(gitFlow).kind != "app" || time.Now().After(x.(gitFlow).expires) {
			http.Error(w, "Ссылка устарела. Требуется повторное подключение в панели", http.StatusNotFound)
			return
		}
		f := x.(gitFlow)
		name := orText(f.name, "Orbita "+strings.ToLower(rand.Text()[:6])) // names are unique in all GitHub
		b, _ := json.Marshal(map[string]any{"name": clipName(name, 34), "url": f.origin, "redirect_url": f.origin + "/github/callback", "callback_urls": []string{f.origin + "/github/callback"}, "setup_url": f.origin + "/github/setup",
			"description": "Чтение плагинов кластера Орбита", "public": false, "default_permissions": readRights, "default_events": []string{}})
		to := gitHubWeb() + "/settings/apps/new"
		if f.org != "" {
			to = gitHubWeb() + "/organizations/" + f.org + "/settings/apps/new"
		}
		h.Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, phrase(r, fmt.Sprintf(`<!doctype html><html lang="ru"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><meta name="color-scheme" content="light dark"><title>Подключение GitHub</title>
<style>:root{color-scheme:light dark}body{font:16px/1.5 system-ui;max-width:28rem;margin:15vh auto;padding:0 1.25rem;background:light-dark(#f4f5f7,#0d0f13);color:light-dark(#15171c,#e8eaef)}main{padding:1.5rem;border:1px solid light-dark(#e4e6ea,#232731);border-radius:14px;background:light-dark(#fff,#14171d)}h1{margin:0;font-size:1.4rem}form{display:flex;flex-wrap:wrap;gap:.5rem 1rem;align-items:center}button{font:inherit;font-weight:600;min-height:44px;padding:0 1.1rem;border:0;border-radius:8px;background:light-dark(#3d3bf3,#8f8dff);color:light-dark(#fff,#0d0f13);cursor:pointer}a{color:light-dark(#3d3bf3,#8f8dff);padding:.6rem 0}:focus-visible{outline:2px solid light-dark(#3d3bf3,#8f8dff);outline-offset:2px}</style>
<main><h1>Подключение GitHub</h1><p>Требуется предварительный вход в GitHub в этом браузере.</p>
<form method="post" action="%s"><input type="hidden" name="manifest" value="%s"><button autofocus>Перейти в GitHub</button><a href="/#plugins/github">Отмена</a></form></main></html>`,
			html.EscapeString(to+"?state="+url.QueryEscape(v.Get("state"))), html.EscapeString(string(b)))))
	case "/github/callback":
		state, code := v.Get("state"), v.Get("code")
		if !flowText.MatchString(state) || !flowText.MatchString(code) {
			http.Redirect(w, r, "/#plugins/github/refused", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/#plugins/github/finish/"+state+"/"+code, http.StatusSeeOther)
	case "/github/setup":
		// Which installation it was is asked of GitHub, not read from here.
		http.Redirect(w, r, "/#plugins/github/installed", http.StatusSeeOther)
	default:
		http.NotFound(w, r)
	}
}

/* Packages */

var commitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// parsePluginSource reads owner/repo or an address of github.com, also of a
// folder, a release or a commit.
func parsePluginSource(s PluginSource) (PluginSource, error) {
	s.Kind, s.RepoID, s.SHA, s.File = "github", 0, "", ""
	text := strings.TrimSpace(s.Repo)
	if u, err := url.Parse(text); err == nil && u.Host != "" {
		p := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(p) > 3 {
			switch {
			case p[2] == "tree" || p[2] == "blob":
				if s.Ref == "" {
					s.RefKind, s.Ref = "", p[3]
				}
				if s.Path == "" {
					s.Path = strings.TrimSuffix(strings.TrimSuffix(strings.Join(p[4:], "/"), pluginFile), "/")
				}
			case p[2] == "releases" && len(p) > 4 && p[3] == "tag" && s.Ref == "":
				s.RefKind, s.Ref = "tag", p[4]
			case p[2] == "commit" && s.Ref == "":
				s.RefKind, s.Ref = "commit", p[3]
			}
		}
		if len(p) > 2 {
			u.Path, u.RawQuery, u.Fragment = "/"+p[0]+"/"+p[1], "", ""
			text = u.String()
		}
	}
	repo, err := parseRepo(text)
	if err != nil {
		return s, badAt("Repo", err.Error())
	}
	s.Repo, s.Path = repo, strings.Trim(s.Path, "/")
	if s.Path != "" && badPackagePath(s.Path) != "" {
		return s, badAt("Path", "Папка плагина указывается относительно репозитория")
	}
	if !slices.Contains([]string{"", "release", "tag", "branch", "commit"}, s.RefKind) || len(s.Ref) > 250 || strings.ContainsAny(s.Ref, " \x00\n\r?#\\") || strings.Contains(s.Ref, "..") {
		return s, badAt("Ref", "Некорректный релиз, тег, ветка или коммит")
	}
	return s, nil
}

type gitRelease struct {
	Tag     string    `json:"tag_name"`
	Name    string    `json:"name"`
	Body    string    `json:"body"`
	HTML    string    `json:"html_url"`
	Draft   bool      `json:"draft"`
	Preview bool      `json:"prerelease"`
	At      time.Time `json:"published_at"`
}

// resolveSource turns what a person named into one commit of one repository.
func (q *queue) resolveSource(s PluginSource, user string) (PluginSource, string, error) {
	s, err := parsePluginSource(s)
	if err != nil {
		return s, "", err
	}
	token, err := q.gitAccess(s.Connection, s.Repo, user)
	if err != nil {
		return s, "", err
	}
	var info struct {
		ID      int64  `json:"id"`
		Name    string `json:"full_name"`
		Private bool   `json:"private"`
		Branch  string `json:"default_branch"`
	}
	if err := q.gh.ask("GET", "/repos/"+s.Repo, token, nil, &info); err != nil {
		if ghStatus(err) == 401 {
			q.forgetTokens(s.Connection)
		}
		if ghStatus(err) == 404 {
			if s.Connection == "" {
				return s, "", badAt("Connection", "Публичный репозиторий "+s.Repo+" не найден. Для приватного репозитория требуется подключение GitHub")
			}
			return s, "", ghError{404, noRepoText}
		}
		return s, "", err
	}
	s.RepoID, s.Repo, s.Private = info.ID, info.Name, info.Private
	find := func(ref string) (string, error) {
		var c commitInfo
		err := q.gh.ask("GET", "/repos/"+s.Repo+"/commits/"+url.PathEscape(ref), token, nil, &c)
		if err == nil && !commitSHA.MatchString(c.SHA) {
			err = ghError{404, "Коммит не найден"}
		}
		return c.SHA, err
	}
	if s.Ref == "" {
		var latest gitRelease
		err := q.gh.ask("GET", "/repos/"+s.Repo+"/releases/latest", token, nil, &latest)
		switch {
		case err == nil && latest.Tag != "" && s.RefKind != "branch":
			s.RefKind, s.Ref = "release", latest.Tag
		case err != nil && ghStatus(err) != 404:
			return s, "", err
		case s.RefKind == "release":
			return s, "", badAt("Ref", "Релизы в репозитории отсутствуют")
		default:
			s.RefKind, s.Ref = "branch", info.Branch
		}
	}
	tries := map[string][][2]string{"release": {{"release", "tags/"}}, "tag": {{"tag", "tags/"}}, "branch": {{"branch", "heads/"}}, "commit": {{"commit", ""}},
		"": {{"tag", "tags/"}, {"branch", "heads/"}, {"commit", ""}}}[s.RefKind]
	for _, x := range tries {
		sha, err := find(x[1] + s.Ref)
		if err == nil {
			s.RefKind, s.SHA = x[0], sha
			return s, token, nil
		}
		if st := ghStatus(err); st != 404 && st != 422 && st != 409 {
			return s, "", err
		}
	}
	return s, "", badAt("Ref", "В репозитории "+s.Repo+" нет «"+clipName(s.Ref, 100)+"»")
}

// fetchPlugin gets a package, from GitHub at one commit or from an uploaded
// archive, and checks it. Called without the lock.
func (q *queue) fetchPlugin(r pluginRequest, user string) (*stagedPlugin, string, error) {
	f, err := os.CreateTemp(path.Dir(strings.ReplaceAll(q.file, `\`, "/")), path.Base(strings.ReplaceAll(q.file, `\`, "/"))+".plugin-get-*")
	if err != nil {
		return nil, "", err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	var src PluginSource
	switch {
	case r.Module != "":
		q.Lock()
		ok := q.hasModule(r.Module) && (user == "" || q.knowsModule(r.Module, user))
		file := ""
		for _, h := range q.Held {
			if h.Module == r.Module && h.Owner == user {
				file = h.File
			}
		}
		q.Unlock()
		if !ok {
			return nil, "", bad("Загруженный архив не найден. Требуется повторная загрузка")
		}
		rd, _, err := q.openModule(r.Module)
		if err != nil {
			return nil, "", bad("Архив пока недоступен: " + err.Error())
		}
		defer rd.Close()
		if _, err := io.Copy(&cappedFile{f, maxPluginZip}, rd); err != nil {
			return nil, "", err
		}
		src = PluginSource{Kind: "zip", File: orText(file, "plugin.zip")}
	case r.Source != nil:
		var token string
		if src, token, err = q.resolveSource(*r.Source, user); err != nil {
			return nil, "", err
		}
		most := int64(maxPluginZip)
		if src.Path != "" { // the rest of the repository comes along
			most = min(bytesOf(limits().RepoMiB), 512<<20)
		}
		if err := q.gh.ask("GET", "/repos/"+src.Repo+"/zipball/"+src.SHA, token, nil, &cappedFile{f, most}); err != nil {
			return nil, "", err
		}
	default:
		return nil, "", bad("Требуется репозиторий GitHub или ZIP-архив")
	}
	if err := f.Close(); err != nil {
		return nil, "", err
	}
	return q.stagePlugin(f.Name(), src, user)
}

type cappedFile struct {
	f    *os.File
	left int64
}

func (c *cappedFile) Write(b []byte) (int, error) {
	if c.left -= int64(len(b)); c.left < 0 {
		return 0, bad("Размер архива плагина превышает допустимый")
	}
	return c.f.Write(b)
}

// pluginRefs lists what can be installed from a repository.
func (q *queue) pluginRefs(r pluginRequest, user string) (any, error) {
	if r.Source == nil {
		return nil, bad("Репозиторий не указан")
	}
	src := *r.Source
	src.Ref, src.RefKind = "", ""
	src, token, err := q.resolveSource(src, user)
	if err != nil {
		return nil, err
	}
	type named struct{ Name string }
	var releases []gitRelease
	var tags, branches []named
	for address, to := range map[string]any{"/releases?per_page=30": &releases, "/tags?per_page=100": &tags, "/branches?per_page=100": &branches} {
		if err := q.gh.ask("GET", "/repos/"+src.Repo+address, token, nil, to); err != nil {
			return nil, err
		}
	}
	names := func(list []named) []string {
		out := []string{}
		for _, x := range list {
			out = append(out, x.Name)
		}
		return out
	}
	out := []PluginRelease{}
	for _, x := range releases {
		if !x.Draft {
			out = append(out, PluginRelease{RefKind: "release", Ref: x.Tag, Name: x.Name, URL: x.HTML, At: x.At.Unix()})
		}
	}
	return map[string]any{"Source": src, "Releases": out, "Tags": names(tags), "Branches": names(branches)}, nil
}

// checkPluginSource looks for a newer version than the current one and reads
// its manifest, so people see at once whether it fits and what it asks for.
// Called without the lock.
func (q *queue) checkPluginSource(id string) (any, error) {
	q.Lock()
	p := q.plugin(id)
	if p == nil || p.Removed > 0 {
		q.Unlock()
		return nil, errNoPlugin
	}
	src, cur, previews := p.Source, *p.version(0), p.Previews
	q.Unlock()
	if src.Kind != "github" {
		return nil, bad("Плагин установлен из архива: новая версия загружается вручную")
	}
	found, err := q.newerRelease(src, cur, previews)
	q.Lock()
	defer q.Unlock()
	e := q.updatePlugin(id, func(p *Plugin) {
		p.Checked, p.CheckError = time.Now().Unix(), ""
		if err != nil {
			p.CheckError = clipName(err.Error(), 300)
		} else if p.Current == cur.N {
			p.Available = found
		}
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"Available": found}, e
}

func (q *queue) newerRelease(src PluginSource, cur PluginVersion, previews bool) (*PluginRelease, error) {
	token, err := q.gitAccess(src.Connection, src.Repo, "")
	if err != nil {
		return nil, err
	}
	have, _ := parseSemver(cur.Manifest.Version)
	var best *PluginRelease
	switch src.RefKind {
	case "commit":
		return nil, nil // chosen to stay
	case "branch":
		now, _, err := q.resolveSource(PluginSource{Repo: src.Repo, Path: src.Path, RefKind: "branch", Ref: src.Ref, Connection: src.Connection}, "")
		if err != nil {
			return nil, err
		}
		if now.RepoID != src.RepoID {
			return nil, bad("Репозиторий " + src.Repo + " заменён другим: прежний удалён или переименован")
		}
		if now.SHA == src.SHA {
			return nil, nil
		}
		best = &PluginRelease{RefKind: "branch", Ref: src.Ref, SHA: now.SHA}
	default:
		now, _, err := q.resolveSource(PluginSource{Repo: src.Repo, RefKind: "tag", Ref: src.Ref, Connection: src.Connection}, "")
		if err == nil && now.RepoID != src.RepoID {
			return nil, bad("Репозиторий " + src.Repo + " заменён другим: прежний удалён или переименован")
		} else if err != nil && !isBad(err) {
			return nil, err
		}
		top := have
		take := func(r PluginRelease) {
			if v, ok := tagSemver(r.Ref); ok && v.compare(top) > 0 && (previews || v.pre == "") {
				top, best = v, &r
			}
		}
		if src.RefKind == "tag" {
			var tags []struct{ Name string }
			if err := q.gh.ask("GET", "/repos/"+src.Repo+"/tags?per_page=100", token, nil, &tags); err != nil {
				return nil, err
			}
			for _, t := range tags {
				take(PluginRelease{RefKind: "tag", Ref: t.Name})
			}
			break
		}
		var list []gitRelease
		if err := q.gh.ask("GET", "/repos/"+src.Repo+"/releases?per_page=100", token, nil, &list); err != nil {
			return nil, err
		}
		for _, x := range list {
			if !x.Draft && (previews || !x.Preview) {
				take(PluginRelease{RefKind: "release", Ref: x.Tag, Name: clipName(x.Name, 120), Notes: clipName(x.Body, 4000), URL: x.HTML, At: x.At.Unix()})
			}
		}
	}
	if best == nil {
		return nil, nil
	}
	ref := best.SHA
	if ref == "" {
		ref = best.Ref
	}
	var c struct{ Content, Encoding string }
	at := path.Join(src.Path, pluginFile)
	if err := q.gh.ask("GET", "/repos/"+src.Repo+"/contents/"+(&url.URL{Path: at}).EscapedPath()+"?ref="+url.QueryEscape(ref), token, nil, &c); err != nil {
		if ghStatus(err) != 404 {
			return nil, err
		}
		best.Problem = "в новой версии нет " + pluginFile
		return best, nil
	}
	text, _ := base64.StdEncoding.DecodeString(strings.ReplaceAll(c.Content, "\n", ""))
	m, err := readPluginManifest(text)
	switch {
	case err != nil:
		best.Problem = clipName(err.Error(), 300)
	case m.ID != cur.Manifest.ID:
		best.Problem = "в источнике размещён другой плагин: " + m.ID
	default:
		best.Version, best.Problem = m.Version, m.fitsOrbita()
		best.Manual = versionDoubt(*best, m.Version, cur.Manifest.Version, previews)
		for _, x := range m.Permissions {
			if !cur.Manifest.allows(x) {
				best.Permissions = append(best.Permissions, x)
			}
		}
	}
	return best, nil
}

// versionDoubt says why a found version is not simply the next one. The name
// of a tag is only a promise: the version is what the package says.
func versionDoubt(r PluginRelease, version, installed string, previews bool) string {
	v, _ := parseSemver(version)
	have, _ := parseSemver(installed)
	if r.RefKind == "branch" { // followed commit by commit
		if v.compare(have) < 0 {
			return "в пакете версия " + version + ", установлена более новая " + installed
		}
		return ""
	}
	tag, ok := tagSemver(r.Ref)
	switch {
	case ok && tag.compare(v) != 0:
		return "в пакете версия " + version + ", в теге указано " + r.Ref
	case v.compare(have) <= 0:
		return "в пакете версия " + version + ", она не новее установленной " + installed
	case v.pre != "" && !previews:
		return "версия " + version + " предварительная"
	}
	return ""
}

/* The journal */

// quietPlugin are actions that only show something.
var quietPlugin = map[string]bool{"plugins": true, "plugin": true, "plugin-file": true, "plugin-uses": true, "plugin-refs": true, "plugin-preview": true, "plugin-cancel": true, "plugin-verify": true, "plugin-check": true,
	"plugin-ui-open": true, "plugin-ui-close": true, "plugin-ui-grant": true, "github-connections": true, "github-repos": true, "github-refresh": true, "github-app-start": true, "github-user-start": true}

func (q *queue) recordPlugin(r *http.Request, a workRequest, out any, err error) {
	target, detail := a.ID, ""
	if m, ok := out.(map[string]any); ok {
		if id, ok := m["ID"].(string); ok && target == "" {
			target = id
		}
		if v, ok := m["Version"].(string); ok {
			detail = v
		}
	}
	if m, ok := out.(map[string]string); ok && target == "" {
		target = m["ID"]
	}
	if a.Action == "plugin-ui-call" {
		// Of what pages do, launches and changes of files count.
		if a.Plugin == nil || err != nil || !slices.Contains([]string{"tools.run", "runs.cancel", "files.save"}, a.Plugin.Method) {
			return
		}
		q.record(r, "work-plugin-"+strings.ReplaceAll(a.Plugin.Method, ".", "-"), target, "", "")
		return
	}
	if quietPlugin[a.Action] {
		return
	}
	if err != nil {
		if !isBad(err) && ghStatus(err) == 0 {
			err = errors.New("ошибка Main")
		}
		detail = "ошибка: " + clipName(err.Error(), 300)
	}
	if a.Plugin != nil && a.Plugin.Device != "" {
		detail = strings.TrimSpace(a.Plugin.Tool + " на " + a.Plugin.Device + " " + detail)
	}
	q.record(r, "work-"+a.Action, target, "", detail)
}
