package main

// Pages of plugins. A page is somebody else's program in the browser of a
// person who may do a lot, so it lives in a frame without an origin: it has
// no access to the panel, its key, storage or cookies, and its policy lets it
// load nothing but its own files. All it can do is ask the panel through a
// channel, and the panel asks Main with the person's own key. Main then
// checks both: what the person may do, and what the plugin may.

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	uiPrefix       = "/plugin-ui/"
	uiKeep         = 12 * time.Hour
	maxUISessions  = 500
	maxUIRead      = 1 << 20
	maxUISave      = 16 << 20
	maxDataValue   = 64 << 10
	maxDataUser    = 256 << 10
	maxDataKeys    = 100
	maxDataPlugin  = 4 << 20
	uiCallsSecond  = 20
	uiCallsBurst   = 80
	uiRunsPerMin   = 30
	uiFilesGranted = 2000
)

//go:embed web/pluginsdk.js
var pluginSDK []byte

type uiRequest struct {
	Page    string          `json:",omitempty"`
	Session string          `json:",omitempty"`
	Method  string          `json:",omitempty"`
	Args    json.RawMessage `json:",omitempty"`
	Files   []string        `json:",omitempty"`
	// Confirmed: the person has agreed to what the tool asks about.
	Confirmed bool `json:",omitempty"`
}

// uiSession is one open page. token is in the address of the frame and opens
// only files; id goes with calls, which also need the person's key.
type uiSession struct {
	id, token, user, plugin, page, hash string
	n                                   int
	used                                time.Time
	calls                               float64
	runs                                []time.Time
	reach                               pluginReach // what the person chose, and results
}

type uiSessions struct {
	sync.Mutex
	list []*uiSession
}

func (s *uiSessions) find(f func(*uiSession) bool) *uiSession {
	s.Lock()
	defer s.Unlock()
	if i := slices.IndexFunc(s.list, f); i >= 0 {
		return s.list[i]
	}
	return nil
}

func (q *queue) closeUISessions(plugin string) {
	q.pages.Lock()
	defer q.pages.Unlock()
	q.pages.list = slices.DeleteFunc(q.pages.list, func(s *uiSession) bool { return s.plugin == plugin })
}

func (q *queue) dropUISessions(now time.Time) {
	q.pages.Lock()
	defer q.pages.Unlock()
	q.pages.list = slices.DeleteFunc(q.pages.list, func(s *uiSession) bool { return now.Sub(s.used) > uiKeep })
}

var errPageOver = badAt("Session", "Страница плагина устарела: плагин обновлён, выключен или Main перезапущен. Откройте её заново")

// uiAction serves plugin-ui-*. Called without the lock.
func (q *queue) uiAction(action, id string, r pluginRequest, user string, now time.Time) (any, error) {
	if action == "plugin-ui-open" {
		return q.openPage(id, r, user, now)
	}
	s := q.pages.find(func(s *uiSession) bool { return s.id == r.Session })
	if s == nil || s.user != user {
		return nil, errPageOver
	}
	if action == "plugin-ui-close" {
		q.pages.Lock()
		defer q.pages.Unlock()
		q.pages.list = slices.DeleteFunc(q.pages.list, func(x *uiSession) bool { return x == s })
		return true, nil
	}
	q.Lock()
	m, err := q.pageOpen(s)
	q.Unlock()
	if err != nil {
		return nil, err
	}
	switch action {
	case "plugin-ui-grant":
		// Asked by the panel itself after the person has picked the files.
		if !m.allows(allowFiles) {
			return nil, bad("Плагину не разрешено читать файлы")
		}
		q.Lock()
		defer q.Unlock()
		return q.grantFiles(s, r.Files)
	case "plugin-ui-call":
		if !s.take(&q.pages, now) {
			return nil, limitError("Страница отправляет слишком много запросов")
		}
		return q.pageCall(s, m, r, now)
	}
	return nil, bad("Неизвестное действие")
}

// take counts a call: a steady rate with some to spare.
func (s *uiSession) take(all *uiSessions, now time.Time) bool {
	all.Lock()
	defer all.Unlock()
	s.calls = min(uiCallsBurst, s.calls+now.Sub(s.used).Seconds()*uiCallsSecond)
	s.used = now
	if s.calls < 1 {
		return false
	}
	s.calls--
	return true
}

// pageOpen checks that the page is still the one of the plugin as it is now,
// and that its reader may still use it. Called with q locked.
func (q *queue) pageOpen(s *uiSession) (PluginManifest, error) {
	p := q.plugin(s.plugin)
	if p == nil || p.open() != nil || p.Current != s.n || !q.pluginRight(p, s.user, "run", "") {
		return PluginManifest{}, errPageOver
	}
	return p.version(0).Manifest, nil
}

func (q *queue) openPage(id string, r pluginRequest, user string, now time.Time) (any, error) {
	q.Lock()
	defer q.Unlock()
	p := q.plugin(id)
	if p == nil || !q.pluginRight(p, user, "run", "") {
		return nil, errNoPlugin
	}
	if err := p.open(); err != nil {
		return nil, err
	}
	v := p.version(0)
	if why := v.Manifest.fitsOrbita(); why != "" {
		return nil, bad("Плагин несовместим: " + why)
	}
	i := slices.IndexFunc(v.Manifest.UI, func(x PluginPage) bool { return x.ID == r.Page })
	if i < 0 {
		return nil, bad("У плагина нет такой страницы")
	}
	page := v.Manifest.UI[i]
	s := &uiSession{id: rand.Text(), token: rand.Text() + rand.Text(), user: user, plugin: p.ID, page: page.ID, hash: v.Hash, n: v.N, used: now, calls: uiCallsBurst, reach: pluginReach{files: map[string]bool{}, jobs: map[string]bool{}}}
	files := []uiFile{}
	if len(r.Files) > 0 { // opened from the menu of a file
		if !v.Manifest.allows(allowFiles) {
			return nil, bad("Плагину не разрешено читать файлы")
		}
		var err error
		if files, err = q.grantFiles(s, r.Files); err != nil {
			return nil, err
		}
	}
	q.pages.Lock()
	if n := len(q.pages.list); n >= maxUISessions {
		slices.SortFunc(q.pages.list, func(a, b *uiSession) int { return a.used.Compare(b.used) })
		q.pages.list = q.pages.list[n-maxUISessions+1:]
	}
	q.pages.list = append(q.pages.list, s)
	q.pages.Unlock()
	tools := []map[string]any{}
	for _, t := range factsOf(v.Manifest, v.Tools, "").Tools {
		if q.pluginRight(p, user, "run", t.Tool) {
			tools = append(tools, map[string]any{"id": t.Tool, "name": t.Name, "description": t.Description, "kind": t.Kind, "params": t.Params})
		}
	}
	set, _ := answers(v.Manifest.Settings, known(v.Manifest.Settings, p.Settings))
	name := ""
	if t := q.tenant(user); t != nil {
		name = t.Name
	}
	return map[string]any{"Session": s.id, "URL": uiPrefix + s.token + "/a/" + escapePath(page.Entry), "Name": page.Name, "Plugin": v.Manifest.Name,
		// What the page is told when it starts.
		"Context": map[string]any{"api": pluginAPI, "plugin": map[string]any{"id": p.ID, "name": v.Manifest.Name, "version": v.Manifest.Version}, "page": page.ID, "user": map[string]string{"name": name},
			"permissions": v.Manifest.Permissions, "tools": tools, "settings": set, "files": files}}, nil
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i := range parts {
		parts[i] = urlPathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

/* Files of pages */

var pageTypes = map[string]string{".html": "text/html; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".mjs": "text/javascript; charset=utf-8", ".css": "text/css; charset=utf-8", ".json": "application/json", ".map": "application/json",
	".svg": "image/svg+xml", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp", ".avif": "image/avif", ".ico": "image/x-icon", ".woff": "font/woff", ".woff2": "font/woff2",
	".ttf": "font/ttf", ".wasm": "application/wasm", ".txt": "text/plain; charset=utf-8", ".mp3": "audio/mpeg", ".mp4": "video/mp4", ".webm": "video/webm"}

var plainHost = regexp.MustCompile(`^([A-Za-z0-9-]+\.)*[A-Za-z][A-Za-z0-9-]*(:\d+)?$|^127\.0\.0\.1(:\d+)?$`)

// pageBase is where pages of plugins live, in the words of a policy: only
// this folder, not other addresses of Main, such as sites of its users.
// Policies know no other IP addresses, so there the whole origin stands.
func pageBase(r *http.Request, folder string) string {
	if plainHost.MatchString(r.Host) {
		return r.Host + uiPrefix + folder
	}
	return "'self'"
}

// panelFrames is what the panel may show in a frame, and so where a page may
// go by itself: pages of plugins and previews of stored files.
func panelFrames(r *http.Request) string {
	if base := pageBase(r, ""); base != "'self'" {
		return base + " " + r.Host + "/storage/download"
	}
	return "'self'"
}

// servePage sends files of an open page: /plugin-ui/TOKEN/a/PATH from the
// package and /plugin-ui/TOKEN/f/ID chosen by the person.
func (q *queue) servePage(w http.ResponseWriter, r *http.Request) {
	token, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, uiPrefix), "/")
	kind, name, _ := strings.Cut(rest, "/")
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-DNS-Prefetch-Control", "off")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), display-capture=(), usb=(), serial=(), bluetooth=(), clipboard-read=()")
	base := pageBase(r, token+"/")
	own, given := base+"a/", base+"f/"
	if base == "'self'" {
		own, given = base, ""
	}
	h.Set("Content-Security-Policy", "sandbox allow-scripts; default-src 'none'; script-src "+own+" 'wasm-unsafe-eval'; style-src "+own+" 'unsafe-inline'; font-src "+own+" data:; img-src "+own+" "+given+" data: blob:; media-src "+own+" "+given+" data: blob:; worker-src blob:; connect-src 'none'; form-action 'none'; base-uri 'none'; frame-ancestors 'self'")
	// The frame has no origin of its own, so modules and fonts are foreign
	// requests for it. Without the token there is nothing to read.
	h.Set("Access-Control-Allow-Origin", "*")
	s := (*uiSession)(nil)
	if len(token) >= 40 && (r.Method == "GET" || r.Method == "HEAD") {
		s = q.pages.find(func(s *uiSession) bool { return sameKey(s.token, token) })
	}
	if s == nil {
		http.Error(w, "Страница плагина закрыта", http.StatusNotFound)
		return
	}
	q.Lock()
	m, err := q.pageOpen(s)
	q.Unlock()
	if err != nil {
		http.Error(w, "Страница плагина закрыта", http.StatusGone)
		return
	}
	switch kind {
	case "a":
		if name == "_orbita/v1.js" {
			h.Set("Content-Type", pageTypes[".js"])
			w.Write(pluginSDK)
			return
		}
		z, err := q.pluginZip(s.hash)
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		defer z.close()
		b, err := z.read(name, 64<<20)
		mime := pageTypes[strings.ToLower(path.Ext(name))]
		if err != nil || mime == "" { // scripts and templates are not pages
			http.NotFound(w, r)
			return
		}
		if strings.HasPrefix(mime, "text/html") {
			b = withSDK(b, uiPrefix+token+"/a/_orbita/v1.js")
		}
		if h.Set("Content-Type", mime); !strings.HasPrefix(mime, "text/html") {
			// A picture opened as a page runs no scripts: only pages get the
			// SDK, which takes away what no policy bounds.
			h.Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'self'")
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
	case "f":
		q.Lock()
		f, err := q.pageFile(s, m, name)
		q.Unlock()
		if err != nil {
			http.NotFound(w, r)
			return
		}
		q.serveStored(w, r, f, true)
	default:
		http.NotFound(w, r)
	}
}

var headTag = regexp.MustCompile(`(?i)<head(\s[^>]*)?>`)
var docType = regexp.MustCompile(`(?i)^\s*<!doctype[^>]*>`)

// withSDK puts the SDK before the scripts of the page.
func withSDK(page []byte, address string) []byte {
	tag := []byte(`<script src="` + address + `"></script>`)
	at := 0
	if m := headTag.FindIndex(page); m != nil {
		at = m[1]
	} else if m := docType.FindIndex(page); m != nil {
		at = m[1]
	}
	return slices.Concat(page[:at], tag, page[at:])
}

/* Calls */

type uiFile struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Path   string `json:"path,omitempty"`
	Size   int64  `json:"size"`
	Folder bool   `json:"folder,omitempty"`
	Type   string `json:"type,omitempty"`
	Time   int64  `json:"modified,omitempty"`
}

func aboutFile(f StoredFile) uiFile {
	return uiFile{ID: f.ID, Name: path.Base(f.Name), Path: f.Name, Size: f.Size, Type: strings.ToLower(strings.TrimPrefix(path.Ext(f.Name), ".")), Time: f.modTime().Unix()}
}

// grantFiles lets a page read what its reader has picked, as far as they may
// read it themselves. Called with q locked.
func (q *queue) grantFiles(s *uiSession, refs []string) ([]uiFile, error) {
	viewer := s.viewer()
	out := []uiFile{}
	if len(refs) > 100 || len(s.reach.files)+len(refs) > uiFilesGranted {
		return nil, bad("Выбрано слишком много файлов")
	}
	for _, x := range refs {
		if p, ok := strings.CutPrefix(x, "folder:"); ok {
			if p, ok = cleanStorePath(p); !ok {
				return nil, bad("Некорректная папка")
			}
			s.reach.folders = addOnce(s.reach.folders, p)
			out = append(out, uiFile{ID: "folder:" + p, Name: orText(path.Base(p), "Хранилище"), Path: p, Folder: true})
			continue
		}
		f := q.storedFile(x)
		if f == nil || !f.live() || !q.visible(*f, viewer) {
			return nil, bad("Файл не найден")
		}
		s.reach.files[f.ID] = true
		out = append(out, aboutFile(*f))
	}
	return out, nil
}

func (s *uiSession) viewer() *string {
	if s.user == "" {
		return nil
	}
	return &s.user
}

// pageFile finds a file the page was given; its reader must still see it.
// Called with q locked.
func (q *queue) pageFile(s *uiSession, m PluginManifest, id string) (StoredFile, error) {
	f := q.storedFile(id)
	if !m.allows(allowFiles) && !m.allows(allowRead) {
		return StoredFile{}, bad("Плагину не разрешено читать файлы")
	}
	if f == nil || !q.visible(*f, s.viewer()) || !s.reach.file(f) {
		return StoredFile{}, bad("Файл не выбран для этой страницы")
	}
	return *f, nil
}

type uiRun struct {
	ID       string             `json:"id"`
	Kind     string             `json:"kind"` // task or chain
	Name     string             `json:"name"`
	Tool     string             `json:"tool"`
	Version  int                `json:"version"`
	State    string             `json:"state"`
	Progress *float64           `json:"progress,omitempty"`
	Step     string             `json:"step,omitempty"`
	Message  string             `json:"message,omitempty"`
	Metrics  map[string]float64 `json:"metrics,omitempty"`
	Error    string             `json:"error,omitempty"`
	Output   string             `json:"output,omitempty"`
	Cut      bool               `json:"cut,omitempty"` // the output is longer
	Files    []uiFile           `json:"files,omitempty"`
	Created  int64              `json:"created"`
	Finished int64              `json:"finished,omitempty"`
	Parts    map[string]int     `json:"parts,omitempty"`
	Stages   []uiStage          `json:"stages,omitempty"`
}

type uiStage struct {
	ID    string `json:"id"`
	Name  string `json:"name,omitempty"`
	State string `json:"state"`
	Error string `json:"error,omitempty"`
}

// pageRun describes a run the page may see: started by its reader with a tool
// of this plugin. Called with q locked.
func (q *queue) pageRun(s *uiSession, id string, whole bool) (uiRun, error) {
	none := bad("Запуск не найден")
	files := func(list []OutputFile) (out []uiFile) {
		for _, o := range list {
			if f := q.storedFile(o.File); f != nil && len(out) < 500 {
				if whole && len(s.reach.files) < uiFilesGranted {
					s.reach.files[f.ID] = true
				}
				x := aboutFile(*f)
				x.Name = path.Base(o.Name)
				out = append(out, x)
			}
		}
		return out
	}
	if c := q.chain(id); c != nil {
		if c.Owner != s.user || pluginOf(c.Template) != s.plugin {
			return uiRun{}, none
		}
		_, tool, _ := splitToolID(c.Template)
		r := uiRun{ID: c.ID, Kind: "chain", Name: c.Name, Tool: tool, Version: c.Version, State: c.State, Error: c.Error, Created: c.Created, Finished: c.Finished}
		over, live := 0.0, 0.0
		for i := range c.Stages {
			x := &c.Stages[i]
			title := x.Name
			r.Stages = append(r.Stages, uiStage{x.ID, orText(title, x.ID), x.State, x.Error})
			if x.over() {
				over++
			} else if x.Job != "" {
				if j, ok := q.find(x.Job); ok {
					if t := q.jobRun(j, false); t.Progress != nil {
						live += *t.Progress
						r.Step, r.Message = t.Step, t.Message
					}
				}
			}
			if whole && x.State == "done" { // the result is that of the last stage
				r.Output, r.Cut = x.Output, x.Cut
				if len(x.Files) > 0 {
					r.Files = files(x.Files)
				}
			}
		}
		if n := float64(len(c.Stages)); n > 0 && c.State == "running" {
			v := (over + live) / n
			r.Progress = &v
		}
		return r, nil
	}
	j, ok := q.find(id)
	if !ok || j.Parent != "" || j.Owner != s.user || j.Plugin == nil || j.Plugin.ID != s.plugin {
		return uiRun{}, none
	}
	r := q.jobRun(j, whole)
	if whole {
		r.Files = files(j.Outputs)
	}
	return r, nil
}

// jobRun is a task as pages see it. Called with q locked.
func (q *queue) jobRun(j Job, whole bool) uiRun {
	_, tool, _ := splitToolID(j.Template)
	r := uiRun{ID: j.ID, Kind: "task", Name: j.Name, Tool: tool, Version: j.TemplateVersion, State: j.State, Error: j.Error, Created: j.Created, Finished: j.Finished, Step: j.Step, Metrics: j.Metrics}
	live := func(x *liveView) {
		if x != nil {
			r.Progress, r.Step, r.Message, r.Metrics = x.Progress, x.Step, x.Message, x.Metrics
		}
	}
	if j.Plan != nil {
		busy := q.busyParts()[j.ID]
		v := q.groupSummary(j, busy)
		r.Parts = map[string]int{"total": j.Plan.Parts, "done": v.Completed, "running": v.Running, "failed": v.Failed}
		if j.State == "pending" {
			if v.Running > 0 {
				r.State = "running"
			}
			share := float64(v.Completed)
			if x := q.groupLive(busy); x != nil && x.Progress != nil {
				share += *x.Progress
			}
			share /= float64(max(1, j.Plan.Parts))
			r.Progress = &share
		}
	} else if _, ok := q.leases[j.ID]; ok && j.State == "pending" {
		r.State = "running"
		if x, ok := q.live[j.ID]; ok {
			live(&liveView{x.Progress, x.Step, x.Message, x.Metrics})
		}
	}
	if whole && j.State != "pending" {
		r.Output = q.output(j)
		r.Cut = j.Cut || j.Full != ""
	}
	return r
}

// pageCall does what a page asks for. Every branch names the permission it
// takes; an unknown method is refused. Called without the lock.
func (q *queue) pageCall(s *uiSession, m PluginManifest, r pluginRequest, now time.Time) (any, error) {
	var a struct {
		ID        string          `json:"id"`
		IDs       []string        `json:"ids"`
		Tool      string          `json:"tool"`
		Params    map[string]any  `json:"params"`
		Name      string          `json:"name"`
		RequestID string          `json:"requestId"`
		Offset    int64           `json:"offset"`
		Length    int64           `json:"length"`
		Text      *string         `json:"text"`
		Data      []byte          `json:"data"`
		Key       string          `json:"key"`
		Value     json.RawMessage `json:"value"`
	}
	if len(r.Args) > 0 {
		if len(r.Args) > maxUISave*3/2 {
			return nil, bad("Сообщение слишком велико")
		}
		d := json.NewDecoder(bytes.NewReader(r.Args))
		d.DisallowUnknownFields()
		if err := d.Decode(&a); err != nil {
			return nil, bad("Некорректные аргументы вызова " + clipName(r.Method, 40))
		}
	}
	need := map[string]string{"tools.run": allowSubmit, "runs.get": allowRead, "runs.list": allowRead, "runs.log": allowRead, "runs.cancel": allowCancel,
		"files.info": allowFiles, "files.list": allowFiles, "files.read": "", "files.url": "", "files.save": allowOutputs,
		"store.get": allowData, "store.set": allowData, "store.remove": allowData, "store.keys": allowData}
	perm, known := need[r.Method]
	if !known {
		return nil, bad("Неизвестный вызов " + clipName(r.Method, 40))
	}
	if perm != "" && !m.allows(perm) {
		return nil, bad("Плагину не разрешено: " + perm)
	}
	q.Lock()
	locked := true
	unlock := func() {
		if locked {
			locked = false
			q.Unlock()
		}
	}
	defer unlock()
	switch r.Method {
	case "tools.run":
		p := q.plugin(s.plugin)
		_, tool, ok := p.version(0).tool(a.Tool)
		if !ok || !q.pluginRight(p, s.user, "run", a.Tool) {
			return nil, bad("Инструмент плагина не найден или недоступен")
		}
		q.pages.Lock()
		s.runs = slices.DeleteFunc(s.runs, func(t time.Time) bool { return now.Sub(t) > time.Minute })
		busy := len(s.runs) >= uiRunsPerMin
		if !busy {
			s.runs = append(s.runs, now)
		}
		q.pages.Unlock()
		if busy {
			return nil, limitError("Страница запускает слишком много задач. Повторите через минуту")
		}
		head := templateHead(tool.Text)
		for _, x := range head.params {
			v, given := a.Params[x.Name].(string)
			if !given || v == "" {
				continue
			}
			switch x.Type {
			case "file", "folder":
				if x.Type == "folder" && !strings.HasPrefix(v, "folder:") {
					v = "folder:" + v
				}
				if q.pluginMay(&s.reach, v, s.user) != nil {
					return nil, bad("Файл для «" + x.title() + "» не выбран пользователем")
				}
			case "secret":
				return nil, bad("Секрет выбирает пользователь: откройте форму инструмента (ui.openTool)")
			}
		}
		if head.about != nil && head.about.Consent != "" && !r.Confirmed {
			return nil, badAt("Consent", head.about.Consent)
		}
		l, err := q.resolveLaunch(workRequest{Template: pluginToolID(s.plugin, a.Tool), Version: s.n, Params: a.Params, Name: clipName(a.Name, 110), RequestID: clip(a.RequestID, 100)}, s.user)
		if err != nil {
			return nil, err
		}
		unlock()
		out, err := q.begin(l, nil)
		if err != nil {
			return nil, l.place(err, "task")
		}
		if out.Chain != "" {
			return map[string]any{"id": out.Chain, "kind": "chain"}, nil
		}
		return map[string]any{"id": out.ID, "kind": "task"}, nil
	case "runs.get":
		return q.pageRun(s, a.ID, true)
	case "runs.list":
		out := []uiRun{}
		for i := len(q.Chains) - 1; i >= 0 && len(out) < 50; i-- {
			if c := &q.Chains[i]; c.Owner == s.user && pluginOf(c.Template) == s.plugin {
				if x, err := q.pageRun(s, c.ID, false); err == nil {
					out = append(out, x)
				}
			}
		}
		tops := q.index().tops
		for i, n := len(tops)-1, 0; i >= 0 && n < 50; i-- {
			if j := &q.Jobs[tops[i]]; j.Chain == "" && j.Owner == s.user && j.Plugin != nil && j.Plugin.ID == s.plugin {
				if x, err := q.pageRun(s, j.ID, false); err == nil {
					out, n = append(out, x), n+1
				}
			}
		}
		slices.SortStableFunc(out, func(a, b uiRun) int { return int(b.Created - a.Created) })
		return out[:min(50, len(out))], nil
	case "runs.log":
		if _, err := q.pageRun(s, a.ID, false); err != nil {
			return nil, err
		}
		unlock()
		v, _, err := q.historyAction(workRequest{Action: "logs", ID: a.ID}, s.user, s.viewer())
		if err != nil {
			return nil, err
		}
		b, _ := json.Marshal(v)
		var x struct {
			Lines []struct {
				T int64
				S string
				M string
			}
			More bool
		}
		json.Unmarshal(b, &x)
		out := []map[string]any{}
		for _, l := range x.Lines[max(0, len(x.Lines)-1000):] {
			out = append(out, map[string]any{"time": l.T, "stream": l.S, "text": l.M})
		}
		return map[string]any{"lines": out, "more": x.More}, nil
	case "runs.cancel":
		x, err := q.pageRun(s, a.ID, false)
		if err != nil {
			return nil, err
		}
		if x.Kind == "chain" {
			return q.chainAction("chain-cancel", a.ID, "", "", s.viewer(), now)
		}
		_, err = q.action(request{Action: "cancel", ID: a.ID}, now)
		return true, err
	case "files.info":
		out := []uiFile{}
		for _, id := range a.IDs[:min(100, len(a.IDs))] {
			f, err := q.pageFile(s, m, id)
			if err != nil {
				return nil, err
			}
			out = append(out, aboutFile(f))
		}
		return out, nil
	case "files.list":
		p, ok := cleanStorePath(strings.TrimPrefix(a.ID, "folder:"))
		if !ok || !s.reach.folder(p) {
			return nil, bad("Папка не выбрана для этой страницы")
		}
		list, err := q.folderFiles(p, s.viewer())
		if err != nil {
			return nil, err
		}
		out := []uiFile{}
		for _, f := range list {
			if len(out) == 1000 {
				break
			}
			out = append(out, aboutFile(f))
		}
		return map[string]any{"files": out, "more": len(list) > len(out)}, nil
	case "files.url":
		if _, err := q.pageFile(s, m, a.ID); err != nil {
			return nil, err
		}
		return uiPrefix + s.token + "/f/" + a.ID, nil
	case "files.read":
		f, err := q.pageFile(s, m, a.ID)
		unlock()
		if err != nil {
			return nil, err
		}
		if a.Offset < 0 || a.Length < 0 {
			return nil, bad("Некорректный диапазон")
		}
		if a.Length == 0 || a.Length > maxUIRead {
			a.Length = maxUIRead
		}
		rd := q.openFile(f)
		defer rd.Close()
		if _, err := rd.Seek(min(a.Offset, f.Size), io.SeekStart); err != nil {
			return nil, err
		}
		b, err := io.ReadAll(io.LimitReader(rd, a.Length))
		if err != nil {
			return nil, limitError("Файл пока недоступен: " + err.Error())
		}
		return map[string]any{"data": base64.StdEncoding.EncodeToString(b), "offset": a.Offset, "size": f.Size}, nil
	case "files.save":
		name := cleanFile(a.Name)
		folder := "Плагины/" + strings.ReplaceAll(clipName(m.Name, 60), "/", "-")
		if s.user != "" {
			if t := q.tenant(s.user); t == nil || !t.can(accessStorage) {
				return nil, errNoPerm
			}
		}
		data := a.Data
		if a.Text != nil {
			data = []byte(*a.Text)
		}
		if a.Name == "" || len(data) > maxUISave {
			return nil, bad(fmt.Sprintf("Укажите имя файла; содержимое — до %d МиБ", maxUISave>>20))
		}
		unlock()
		f, err := q.storeText(s.user, folder+"/"+name, data)
		if err != nil {
			return nil, err
		}
		q.Lock()
		s.reach.files[f.ID] = true
		q.Unlock()
		return aboutFile(f), nil
	}
	return q.pageStore(s, r.Method, a.Key, a.Value)
}

// pageStore keeps small values of a page for its reader. Called with q
// locked.
func (q *queue) pageStore(s *uiSession, method, key string, value json.RawMessage) (any, error) {
	p := q.plugin(s.plugin)
	mine := p.Data[s.user]
	if method == "store.keys" {
		return slices.AppendSeq([]string{}, maps.Keys(mine)), nil
	}
	if key == "" || len(key) > 100 {
		return nil, bad("Имя значения — до 100 символов")
	}
	if method == "store.get" {
		if v, ok := mine[key]; ok {
			return v, nil
		}
		return nil, nil
	}
	next := maps.Clone(mine)
	if next == nil {
		next = map[string]json.RawMessage{}
	}
	if delete(next, key); method == "store.set" {
		if !json.Valid(value) || len(value) > maxDataValue {
			return nil, bad("Значение — до 64 КиБ")
		}
		if bytes.Equal(mine[key], value) {
			return true, nil
		}
		next[key] = slices.Clone(value)
	}
	size, all := 0, 0
	for k, v := range next {
		size += len(k) + len(v)
	}
	for who, m := range p.Data {
		if who != s.user {
			for k, v := range m {
				all += len(k) + len(v)
			}
		}
	}
	if len(next) > maxDataKeys || size > maxDataUser || all+size > maxDataPlugin {
		return nil, bad("Хранилище настроек плагина заполнено")
	}
	return true, q.updatePlugin(s.plugin, func(p *Plugin) {
		p.Data = maps.Clone(p.Data)
		if p.Data == nil {
			p.Data = map[string]map[string]json.RawMessage{}
		}
		p.Data[s.user] = next
	})
}
