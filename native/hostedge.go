package main

// What Main does with a request before a project sees it: maintenance page,
// allowed addresses, a limit of requests, a password, redirects, rewrites
// and response headers. The rules belong to the project and act at once,
// without a new deployment.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Edge holds the request rules of a project.
type Edge struct {
	Rules   []EdgeRule   `json:",omitempty"`
	Headers []HeaderRule `json:",omitempty"`
	// Password protects the project ("all") or only its previews
	// ("preview"); it is kept as a digest.
	Password string   `json:",omitempty"`
	Protect  string   `json:",omitempty"`
	Allow    []string `json:",omitempty"` // addresses and networks; empty: everyone
	RPM      int      `json:",omitempty"` // requests a minute from one address
	MaxBody  int      `json:",omitempty"` // MiB of a request body
	// Maintenance shows a page with Notice instead of the project.
	Maintenance bool   `json:",omitempty"`
	Notice      string `json:",omitempty"`
}

// EdgeRule matches a path. From may end with *, and * in To takes what it
// matched. Code 301, 302, 307 or 308 redirects; 200 rewrites the path the
// project sees.
type EdgeRule struct {
	From, To string
	Code     int
}

type HeaderRule struct{ Path, Name, Value string }

// ProjectCron requests a path of the project by schedule.
type ProjectCron struct {
	Path, Cron string
	Paused     bool `json:",omitempty"`
}

type cronRun struct {
	Next, Last int64
	Code       int
	MS         int64
	Error      string
}

func matchPath(pattern, p string) (rest string, ok bool) {
	if pre, wild := strings.CutSuffix(pattern, "*"); wild {
		if strings.HasPrefix(p, pre) {
			return p[len(pre):], true
		}
		// "/blog/*" covers "/blog" itself.
		return "", p == strings.TrimSuffix(pre, "/") && p != ""
	}
	return "", p == pattern
}

func validEdge(e *Edge) error {
	if len(e.Rules) > 100 || len(e.Headers) > 50 || len(e.Allow) > 200 {
		return bad("Допускается до 100 правил, 50 заголовков и 200 адресов")
	}
	line := func(s string, max int) bool { return len(s) <= max && !strings.ContainsAny(s, "\x00\r\n") }
	for i := range e.Rules {
		r := &e.Rules[i]
		r.From, r.To = strings.TrimSpace(r.From), strings.TrimSpace(r.To)
		if !strings.HasPrefix(r.From, "/") || !line(r.From, 500) || strings.Contains(strings.TrimSuffix(r.From, "*"), "*") {
			return bad("Правило: исходный путь начинается с /, звёздочка допускается только в конце: " + r.From)
		}
		switch r.Code {
		case 301, 302, 307, 308:
			u, err := url.Parse(strings.ReplaceAll(r.To, "*", "x"))
			if err != nil || !line(r.To, 2000) || !strings.HasPrefix(r.To, "/") && u.Scheme != "https" && u.Scheme != "http" {
				return bad("Перенаправление ведёт на путь, начинающийся с /, или на адрес https://…: " + r.To)
			}
		case 200:
			if !strings.HasPrefix(r.To, "/") || !line(r.To, 500) {
				return bad("Подмена пути ведёт на путь этого же проекта: " + r.To)
			}
		default:
			return bad("Код правила: 301, 302, 307, 308 или 200 (подмена пути)")
		}
		if r.From == r.To {
			return bad("Правило ведёт само на себя: " + r.From)
		}
	}
	for i := range e.Headers {
		h := &e.Headers[i]
		if h.Path = strings.TrimSpace(h.Path); h.Path == "" {
			h.Path = "/*"
		}
		h.Name = strings.TrimSpace(h.Name)
		if !strings.HasPrefix(h.Path, "/") || !headerName(h.Name) || !line(h.Value, 4000) {
			return bad("Проверьте заголовок «" + h.Name + "»: путь начинается с /, имя — латиница и дефисы, значение в одну строку")
		}
	}
	for i, a := range e.Allow {
		e.Allow[i] = strings.TrimSpace(a)
		if _, err := netip.ParsePrefix(e.Allow[i]); err != nil {
			if _, err := netip.ParseAddr(e.Allow[i]); err != nil {
				return bad("Некорректный адрес или сеть: " + a)
			}
		}
	}
	if e.RPM < 0 || e.RPM > 1e6 || e.MaxBody < 0 || e.MaxBody > 1<<20 {
		return bad("Ограничения не могут быть отрицательными")
	}
	if e.Protect != "" && e.Protect != "all" && e.Protect != "preview" {
		return bad("Пароль защищает весь проект или только предварительные версии")
	}
	if e.Protect != "" && e.Password == "" {
		return bad("Задайте пароль")
	}
	if utf8.RuneCountInString(e.Notice) > 1000 {
		return bad("Текст страницы обслуживания — до 1000 символов")
	}
	return nil
}

func headerName(s string) bool {
	if s == "" || len(s) > 100 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

/* Password gate */

const gateCookie = "orbita_gate"

func (q *queue) gateToken(project, password string) string {
	m := hmac.New(sha256.New, q.gateKey())
	m.Write([]byte(project + ":" + password))
	return hex.EncodeToString(m.Sum(nil))
}

// gateKey signs the cookies. Main and all gateways share it, so a visitor who
// signed in stays so whoever answers next.
func (q *queue) gateKey() []byte {
	if q.edgeOnly {
		return q.gateSecret
	}
	k := sha256.Sum256(append([]byte("orbita-gate:"), q.chunkMaster...))
	return k[:]
}

func gateHash(project, plain string) string { return secretHash("gate:" + project + ":" + plain) }

// gatePassed lets a request in: by the cookie of an earlier sign in, by the
// header scripts send, or by the form, which sets the cookie.
func (q *queue) gatePassed(w http.ResponseWriter, r *http.Request, id, prefix, password string) bool {
	want := q.gateToken(id, password)
	for _, c := range r.CookiesNamed(gateCookie) {
		if hmac.Equal([]byte(c.Value), []byte(want)) {
			return true
		}
	}
	try := r.Header.Get("X-Orbita-Password")
	form := r.Method == "POST" && r.URL.Query().Has("orbita-gate")
	if form {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		try = r.PostFormValue("password")
	}
	wrong := try != ""
	if try != "" && hmac.Equal([]byte(gateHash(id, try)), []byte(password)) {
		if !form {
			return true
		}
		http.SetCookie(w, &http.Cookie{Name: gateCookie, Value: want, Path: prefix + "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
			Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https", MaxAge: 30 * 24 * 3600})
		back := *r.URL
		v := back.Query()
		v.Del("orbita-gate")
		back.RawQuery = v.Encode()
		http.Redirect(w, r, back.RequestURI(), http.StatusSeeOther)
		return false
	}
	if wrong {
		time.Sleep(500 * time.Millisecond)
	}
	v := r.URL.Query()
	v.Set("orbita-gate", "1")
	msg := ""
	if wrong {
		msg = `<p role="alert" class="bad">Пароль не подошёл.</p>`
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusUnauthorized)
	io.WriteString(w, phrase(r, fmt.Sprintf(`<!doctype html><html lang="ru"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><meta name="robots" content="noindex"><title>Вход</title><style>:root{color-scheme:light dark}body{font:16px/1.5 system-ui,sans-serif;max-width:22rem;margin:18vh auto;padding:0 20px}h1{font-size:22px}input,button{font:inherit;padding:10px 12px;border-radius:8px;border:1px solid #8888;width:100%%;box-sizing:border-box;margin-top:10px}button{background:#3d3bf3;color:#fff;border:0}.bad{color:#d33}</style><h1>Сайт закрыт паролем</h1>%s<form method="post" action="%s"><label>Пароль<input type="password" name="password" autocomplete="current-password" autofocus required></label><button>Войти</button></form>`,
		msg, html.EscapeString("?"+v.Encode()))))
	return false
}

/* Requests per minute */

type rateWindow struct {
	minute int64
	hits   map[string]int
}

var rates = struct {
	sync.Mutex
	m map[string]*rateWindow
}{m: map[string]*rateWindow{}}

func rateExceeded(id, addr string, rpm int, now time.Time) bool {
	rates.Lock()
	defer rates.Unlock()
	w := rates.m[id]
	if m := now.Unix() / 60; w == nil || w.minute != m {
		w = &rateWindow{minute: m, hits: map[string]int{}}
		rates.m[id] = w
	}
	if len(w.hits) > 100000 {
		return false // too many addresses to count; protect Main's memory
	}
	w.hits[addr]++
	return w.hits[addr] > rpm
}

func allowedAddr(list []string, addr string) bool {
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	for _, a := range list {
		if p, err := netip.ParsePrefix(a); err == nil {
			if p.Contains(ip) {
				return true
			}
		} else if x, err := netip.ParseAddr(a); err == nil && x.Unmap() == ip {
			return true
		}
	}
	return false
}

// edge applies the rules; false means the request is already answered.
func (q *queue) edge(w http.ResponseWriter, r *http.Request, e *Edge, project, prefix string, preview bool) bool {
	if r.Header.Get("X-Orbita-Cron") != "" {
		r.Header.Del("X-Orbita-Cron") // only Main sets it, in the context
	}
	if c, ok := r.Context().Value(cronKey{}).(string); ok {
		r.Header.Set("X-Orbita-Cron", c)
		return true
	}
	addr := remoteAddr(r)
	if len(e.Allow) > 0 && !allowedAddr(e.Allow, addr) {
		page(w, r, http.StatusForbidden, "Доступ ограничен", "Владелец разрешил вход только с определённых адресов.")
		return false
	}
	if e.RPM > 0 && rateExceeded(project, addr, e.RPM, time.Now()) {
		w.Header().Set("Retry-After", "60")
		page(w, r, http.StatusTooManyRequests, "Слишком много запросов", "Повторите через минуту.")
		return false
	}
	if e.Maintenance && !preview {
		w.Header().Set("Retry-After", "600")
		notice := e.Notice
		if notice == "" {
			notice = "Проводятся технические работы."
		}
		page(w, r, http.StatusServiceUnavailable, "Идут технические работы", html.EscapeString(notice))
		return false
	}
	if (e.Protect == "all" || e.Protect == "preview" && preview) && !q.gatePassed(w, r, project, prefix, e.Password) {
		return false
	}
	if e.MaxBody > 0 {
		if r.ContentLength > int64(e.MaxBody)<<20 {
			page(w, r, http.StatusRequestEntityTooLarge, "Слишком большой запрос", fmt.Sprintf("Допускается не более %d МиБ.", e.MaxBody))
			return false
		}
		r.Body = http.MaxBytesReader(w, r.Body, int64(e.MaxBody)<<20)
	}
	p := strings.TrimPrefix(r.URL.Path, prefix)
	for _, rule := range e.Rules {
		rest, ok := matchPath(rule.From, p)
		if !ok {
			continue
		}
		if rule.Code == 200 {
			r.URL.Path, r.URL.RawPath = prefix+strings.ReplaceAll(rule.To, "*", rest), ""
			break
		}
		to := strings.ReplaceAll(rule.To, "*", (&url.URL{Path: rest}).EscapedPath())
		if strings.HasPrefix(to, "/") {
			// Never "//host": that would leave the site.
			to = prefix + "/" + strings.TrimLeft(to, "/")
		}
		if r.URL.RawQuery != "" && !strings.Contains(to, "?") {
			to += "?" + r.URL.RawQuery
		}
		w.Header().Set("Location", to)
		w.WriteHeader(rule.Code)
		return false
	}
	return true
}

func (e *Edge) setHeaders(h http.Header, p string) {
	if e.Protect != "" && (h.Get("Cache-Control") == "" || strings.Contains(h.Get("Cache-Control"), "public")) {
		h.Set("Cache-Control", "private, no-cache") // no copies behind the password
	}
	for _, x := range e.Headers {
		if _, ok := matchPath(x.Path, p); !ok {
			continue
		}
		if x.Value == "" {
			h.Del(x.Name)
		} else {
			h.Set(x.Name, x.Value)
		}
	}
}

/* Scheduled requests */

type cronKey struct{}

// quietWriter takes the answer to a scheduled request.
type quietWriter struct {
	h    http.Header
	code int
}

func (w *quietWriter) Header() http.Header { return w.h }
func (w *quietWriter) WriteHeader(c int) {
	if w.code == 0 && c >= 200 {
		w.code = c
	}
}
func (w *quietWriter) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = 200
	}
	return len(b), nil
}

func validCrons(list []ProjectCron) error {
	if len(list) > 20 {
		return bad("Допускается до 20 расписаний на проект")
	}
	for i := range list {
		c := &list[i]
		c.Path, c.Cron = strings.TrimSpace(c.Path), strings.Join(strings.Fields(c.Cron), " ")
		if !strings.HasPrefix(c.Path, "/") || len(c.Path) > 500 || strings.ContainsAny(c.Path, "\x00\r\n ") {
			return bad("Путь запроса по расписанию начинается с /")
		}
		if _, err := url.ParseRequestURI(c.Path); err != nil {
			return bad("Некорректный путь: " + c.Path)
		}
		if _, err := parseCron(c.Cron); err != nil {
			return err
		}
	}
	return nil
}

func cronID(project string, c ProjectCron) string { return project + " " + c.Cron + " " + c.Path }

// runCrons sends requests whose time has come. Called with q locked.
func (q *queue) runCrons(now time.Time) {
	if q.cronRuns == nil {
		q.cronRuns = map[string]*cronRun{}
	}
	keep := map[string]bool{}
	for _, p := range q.Projects {
		s := q.service("p-" + p.ID)
		for _, c := range p.Crons {
			id := cronID(p.ID, c)
			keep[id] = true
			run := q.cronRuns[id]
			if run == nil {
				run = &cronRun{}
				q.cronRuns[id] = run
			}
			spec, err := parseCron(c.Cron)
			if err != nil || c.Paused || s == nil || s.Stopped || q.suspended(p.Owner) {
				run.Next = 0
				continue
			}
			if run.Next == 0 {
				run.Next = spec.next(now).Unix()
				continue
			}
			if run.Next > now.Unix() {
				continue
			}
			run.Next, run.Last = spec.next(now).Unix(), now.Unix()
			go q.cronRequest(s.ID, id, c)
		}
	}
	for id := range q.cronRuns {
		if !keep[id] {
			delete(q.cronRuns, id)
		}
	}
}

func (q *queue) cronRequest(service, id string, c ProjectCron) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	w := &quietWriter{h: http.Header{}}
	start := time.Now()
	req, err := http.NewRequest("GET", "http://orbita-cron"+c.Path, nil)
	if err == nil {
		req = req.WithContext(context.WithValue(ctx, cronKey{}, c.Cron))
		req.RemoteAddr = "127.0.0.1:0"
		req.Header.Set("User-Agent", "orbita-cron/1.0")
		func() {
			defer func() {
				if v := recover(); v != nil {
					err = fmt.Errorf("запрос прерван: %v", v)
				}
			}()
			q.proxy(w, req, service, "")
		}()
	}
	q.Lock()
	defer q.Unlock()
	if run := q.cronRuns[id]; run != nil {
		run.Code, run.MS, run.Error = w.code, time.Since(start).Milliseconds(), ""
		if err != nil {
			run.Error = err.Error()
		}
	}
	q.notify()
}

/* Notifications */

// tell reports an event of a project to its address. "text" suits Slack,
// Mattermost and the Telegram Bot API (…/sendMessage?chat_id=…), "content"
// suits Discord.
func (q *queue) tell(p Project, event, text, link string) {
	if p.Notify == "" {
		return
	}
	text = catalogs()[clusterLang()].text(text)
	msg := p.Name + ": " + text
	if link != "" {
		msg += "\n" + link
	}
	body, _ := json.Marshal(map[string]any{"text": msg, "content": msg, "event": event, "project": p.Name, "message": text, "url": link, "time": time.Now().UTC()})
	go func() {
		for attempt := range 3 {
			if attempt > 0 {
				time.Sleep(time.Duration(attempt*attempt) * 10 * time.Second)
			}
			resp, err := notifier(p.Owner, p.Notify).Post(p.Notify, "application/json; charset=utf-8", bytes.NewReader(body))
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode < 300 {
					return
				}
				err = fmt.Errorf("ответ %s", resp.Status)
			}
			// The address may carry a bot token: name the project only.
			log.Printf("notification of project %s failed: %v", p.Name, redactURL(err, p.Notify))
		}
	}()
}

func redactURL(err error, u string) string { return strings.ReplaceAll(err.Error(), u, "<адрес>") }

func validNotify(target string, admin bool) error {
	if target == "" {
		return nil
	}
	u, err := url.Parse(target)
	if err != nil || u.Host == "" || len(target) > 1000 || u.Scheme != "https" && !(u.Scheme == "http" && admin) {
		return bad("Адрес уведомлений: https://…")
	}
	if !admin && privateHost(u.Hostname()) {
		return bad("Уведомления пользователей не отправляются на внутренние адреса")
	}
	return nil
}

// watchSites notices projects that went down or came back. Called with q
// locked, every few seconds.
func (q *queue) watchSites(now time.Time) {
	if q.down == nil {
		q.down = map[string]time.Time{}
	}
	for _, p := range q.Projects {
		s := q.service("p-" + p.ID)
		if s == nil || s.Stopped || q.suspended(p.Owner) || s.Sleep && now.Sub(q.lastHit[s.ID]) > q.sleepAfter() || now.Sub(time.Unix(s.Created, 0)) < 5*time.Minute {
			delete(q.down, p.ID)
			continue
		}
		up := len(q.routes(s)) > 0
		q.sampleUptime(s.ID, up, now)
		since, was := q.down[p.ID]
		switch {
		case !up && !was:
			q.down[p.ID] = now
		case !up && !since.IsZero() && now.Sub(since) > 90*time.Second && now.Sub(q.started) > 3*time.Minute:
			q.down[p.ID] = time.Time{} // told once
			q.tell(p, "down", "проект недоступен. "+q.whyDown(s), "")
		case up && was:
			if since.IsZero() {
				q.tell(p, "up", "проект снова работает", absoluteURL(q, q.labelURL(p.Name)))
			}
			delete(q.down, p.ID)
		}
	}
}

func (q *queue) whyDown(s *Service) string {
	for _, r := range q.replicas {
		if r.Service == s.ID && r.Error != "" {
			return "Последняя ошибка: " + strings.SplitN(r.Error, "\n", 2)[0]
		}
	}
	return q.whyWaiting(s)
}

func absoluteURL(q *queue, u string) string {
	if strings.HasPrefix(u, "/") {
		return q.Settings.PublicURL + u
	}
	return u
}

/* Changes from the panel */

// projectPatch changes parts of a project; absent fields stay.
type projectPatch struct {
	Edge                     *Edge
	EdgePassword             *string // plain; empty keeps the saved one
	Env, PreviewEnv          *map[string]string
	Crons                    *[]ProjectCron
	WatchPaths               *[]string
	NoAutoDeploy, NoPreviews *bool
	Notify, Branch, Token    *string
}

func validEnv(env map[string]string) error {
	if len(env) > 200 {
		return bad("Допускается не более 200 переменных окружения")
	}
	size := 0
	for k, v := range env {
		size += len(k) + len(v)
		if !envName.MatchString(k) || strings.ContainsRune(v, 0) {
			return bad("Некорректная переменная окружения " + k)
		}
	}
	if size > 64<<10 {
		return bad("Объём переменных окружения превышает 64 КиБ")
	}
	return nil
}

func (a *projectPatch) apply(p *Project, admin bool, seal func(string) string) error {
	if a.Edge != nil {
		e := *a.Edge
		e.Password = p.Edge.Password
		if a.EdgePassword != nil && *a.EdgePassword != "" {
			e.Password = gateHash(p.ID, *a.EdgePassword)
		}
		if e.Protect == "" {
			e.Password = ""
		}
		if err := validEdge(&e); err != nil {
			return err
		}
		p.Edge = e
	}
	for _, x := range []struct {
		from *map[string]string
		to   *map[string]string
	}{{a.Env, &p.Env}, {a.PreviewEnv, &p.PreviewEnv}} {
		if x.from != nil {
			if err := validEnv(*x.from); err != nil {
				return err
			}
			*x.to = *x.from
		}
	}
	if a.Crons != nil {
		list := slices.Clone(*a.Crons)
		if err := validCrons(list); err != nil {
			return err
		}
		p.Crons = list
	}
	if a.WatchPaths != nil {
		p.WatchPaths = nil
		for _, w := range *a.WatchPaths {
			if w = strings.Trim(strings.TrimSpace(w), "/"); w != "" {
				if len(w) > 200 || len(p.WatchPaths) >= 50 {
					return bad("Допускается до 50 путей длиной до 200 символов")
				}
				p.WatchPaths = append(p.WatchPaths, w)
			}
		}
	}
	if a.NoAutoDeploy != nil {
		p.NoAutoDeploy = *a.NoAutoDeploy
	}
	if a.NoPreviews != nil {
		p.NoPreviews = *a.NoPreviews
	}
	if a.Notify != nil {
		p.Notify = strings.TrimSpace(*a.Notify)
	}
	if a.Branch != nil && *a.Branch != "" {
		p.Branch = clip(strings.TrimSpace(*a.Branch), 200)
	}
	if a.Token != nil && *a.Token != "" {
		p.Token = seal(*a.Token)
	}
	return nil
}

// watched tells whether a push touches the paths a project follows. Without
// a list of files (a large push) it always does.
func watched(paths, files []string) bool {
	if len(paths) == 0 || len(files) == 0 {
		return true
	}
	return slices.ContainsFunc(files, func(f string) bool {
		return slices.ContainsFunc(paths, func(p string) bool { return under(f, p) })
	})
}

// deployHook starts a deployment for whoever knows the secret address.
func (q *queue) deployHook(w http.ResponseWriter, r *http.Request, token string) {
	h := digest([]byte(token))
	q.Lock()
	var p Project
	for _, x := range q.Projects {
		if x.DeployHook != "" && len(token) >= 32 && hmac.Equal([]byte(digest([]byte(x.DeployHook))), []byte(h)) {
			p = x
		}
	}
	recent := p.ID != "" && slices.ContainsFunc(q.Deployments, func(d Deployment) bool {
		return d.Project == p.ID && (d.State == "queued" || time.Now().Unix()-d.Created < 10)
	})
	blocked := p.ID != "" && q.suspended(p.Owner)
	q.Unlock()
	if p.ID == "" || blocked {
		q.deny(r)
		http.NotFound(w, r)
		return
	}
	if recent {
		http.Error(w, "Развёртывание уже запущено; повторите через несколько секунд", http.StatusTooManyRequests)
		return
	}
	d, err := q.deployLatest(p, r.URL.Query().Get("branch"))
	if err == nil {
		q.record(r, "project-hook", p.ID, p.Name, d.ID)
	}
	writeReply(w, map[string]string{"Deployment": d.ID, "State": d.State}, err)
}

// deployLatest deploys the newest commit of a branch: of the production
// branch to production, of another one as a preview. Projects from an
// archive are deployed again from the last one.
func (q *queue) deployLatest(p Project, branch string) (Deployment, error) {
	if p.Repo == "" {
		if p.Builder == "image" {
			return q.newDeployment(p.ID, "production", "", commitInfo{}, 0, "image", "")
		}
		q.Lock()
		var last *Deployment
		for i, d := range q.Deployments {
			if d.Project == p.ID && d.Code != "" && (last == nil || d.Created > last.Created) {
				last = &q.Deployments[i]
			}
		}
		var old Deployment
		if last != nil {
			old = *last
		}
		q.Unlock()
		if last == nil {
			return Deployment{}, bad("Загрузите архив проекта")
		}
		return q.newDeploymentFromCode(p.ID, old)
	}
	target := "production"
	if branch = strings.TrimSpace(branch); branch == "" || branch == p.Branch {
		branch = p.Branch
	} else {
		target = "preview"
	}
	c, err := q.gh.commit(p.Repo, branch, q.seal.open(p.Token))
	if err != nil {
		return Deployment{}, bad(err.Error())
	}
	if target == "production" {
		q.updateProject(p.ID, func(x *Project) { x.LastSHA = c.SHA })
	}
	return q.newDeployment(p.ID, target, branch, c, 0, "github", "")
}

func newDeployHook() string { return rand.Text() + rand.Text() }

func (g *github) branches(repo, token string) ([]string, error) {
	var list []struct {
		Name string `json:"name"`
	}
	err := g.do("GET", "/repos/"+repo+"/branches?per_page=100", token, nil, &list)
	out := []string{}
	for _, b := range list {
		out = append(out, b.Name)
	}
	return out, err
}
