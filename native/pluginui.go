package main

// Pages of plugins. A page is somebody else's program in the browser of a
// person who may do a lot, so it lives in a frame without an origin: it has
// no access to the panel, its key, storage or cookies, and its policy lets it
// load nothing but its own files. All it can do is ask the panel through a
// channel, and the panel asks Main with the person's own key. Main then
// checks both: what the person may do, and what the plugin may.

import (
	"bytes"
	"cmp"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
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
	// Keep: the plugin may use the files in later pages too, until the person
	// takes that back.
	Keep bool `json:",omitempty"`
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

var errPageOver = badAt("Session", "Страница плагина устарела: плагин изменён или Main перезапущен")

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
		out, err := q.grantFiles(s, r.Files)
		if err == nil && r.Keep {
			err = q.keepGiven(s, r.Files)
		}
		return out, err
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
	if v.Manifest.allows(allowFiles) {
		for _, f := range q.givenFiles(p, user) {
			if len(s.reach.files) < uiFilesGranted {
				q.grantFiles(s, []string{f.ID})
			}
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
	set, err := p.settingsOf(v)
	if err != nil {
		return nil, err
	}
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

// pagePolicy is what a page may load: its own files and those it was given.
func pagePolicy(own, given string) string {
	return "sandbox allow-scripts; default-src 'none'; script-src " + own + " 'wasm-unsafe-eval'; style-src " + own + " 'unsafe-inline'; font-src " + own + " data:; img-src " + own + " " + given + " data: blob:; media-src " + own + " " + given + " data: blob:; worker-src blob:; connect-src 'none'; form-action 'none'; base-uri 'none'; frame-ancestors 'self'"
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
	h.Set("Content-Security-Policy", pagePolicy(own, given))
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

const maxGiven = 1000 // files and folders a person leaves to a plugin

// givenFiles are the files and folders a person has left to a plugin, as far
// as they are still there and theirs to read. Called with q locked.
func (q *queue) givenFiles(p *Plugin, user string) []uiFile {
	out := []uiFile{}
	probe := &uiSession{user: user, reach: pluginReach{files: map[string]bool{}}}
	for _, x := range p.Given[user] {
		if f, err := q.grantFiles(probe, []string{x}); err == nil {
			out = append(out, f...)
		}
	}
	return out
}

// keepGiven remembers a choice for later pages. Called with q locked.
func (q *queue) keepGiven(s *uiSession, refs []string) error {
	p := q.plugin(s.plugin)
	var next []string
	for _, f := range q.givenFiles(p, s.user) { // without those that are gone
		next = append(next, f.ID)
	}
	for _, x := range refs {
		next = addOnce(next, x)
	}
	if len(next) > maxGiven {
		return bad(fmt.Sprintf("Плагину предоставлено наибольшее число файлов и папок: %d. Отзовите лишние в карточке плагина", maxGiven))
	}
	return q.setGiven(s.plugin, s.user, next)
}

// setGiven replaces what a person has left to a plugin. Called with q locked.
func (q *queue) setGiven(plugin, user string, refs []string) error {
	return q.updatePlugin(plugin, func(p *Plugin) {
		p.Given = maps.Clone(p.Given)
		if p.Given == nil {
			p.Given = map[string][]string{}
		}
		if p.Given[user] = refs; len(refs) == 0 {
			delete(p.Given, user)
		}
	})
}

// forgetGiven takes files back, all of them without names. Called with q
// locked.
func (q *queue) forgetGiven(plugin, user string, refs []string) error {
	p := q.plugin(plugin)
	if p == nil {
		return errNoPlugin
	}
	var left []string
	if len(refs) > 0 {
		left = slices.DeleteFunc(slices.Clone(p.Given[user]), func(x string) bool { return slices.Contains(refs, x) })
	}
	return q.setGiven(plugin, user, left)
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
	Live     []uiPart           `json:"live,omitempty"` // parts running now
	Stages   []uiStage          `json:"stages,omitempty"`
}

// uiPart is what a running part of a group says.
type uiPart struct {
	Part     string             `json:"part"`
	Progress *float64           `json:"progress,omitempty"`
	Step     string             `json:"step,omitempty"`
	Message  string             `json:"message,omitempty"`
	Metrics  map[string]float64 `json:"metrics,omitempty"`
}

const maxLiveParts = 50

// partsSay gathers what running parts say: each by itself, and for the group
// the step most of them are at, the message of the first and the sums of
// their numbers. Called with q locked.
func (q *queue) partsSay(r *uiRun, parts []*Job) {
	parts = slices.Clone(parts)
	slices.SortFunc(parts, func(a, b *Job) int { return a.Index - b.Index })
	steps := map[string]int{}
	for _, p := range parts {
		x, ok := q.live[p.ID]
		if !ok || p.State != "pending" {
			continue
		}
		if len(r.Live) < maxLiveParts {
			r.Live = append(r.Live, uiPart{orText(p.PartID, fmt.Sprint(p.Index)), x.Progress, x.Step, x.Message, x.Metrics})
		}
		if x.Step != "" {
			if steps[x.Step]++; steps[x.Step] > steps[r.Step] {
				r.Step = x.Step
			}
		}
		if r.Message == "" {
			r.Message = x.Message
		}
		for k, v := range x.Metrics {
			if r.Metrics == nil {
				r.Metrics = map[string]float64{}
			}
			r.Metrics[k] += v
		}
	}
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
		live := map[string]float64{}
		for i := range c.Stages {
			x := &c.Stages[i]
			title := x.Name
			r.Stages = append(r.Stages, uiStage{x.ID, orText(title, x.ID), x.State, x.Error})
			if !x.over() && x.Job != "" {
				if j, ok := q.find(x.Job); ok {
					if t := q.jobRun(j, false); t.Progress != nil {
						live[x.ID] = *t.Progress
						r.Step, r.Message, r.Metrics, r.Live = t.Step, t.Message, t.Metrics, t.Live
						if t.Parts != nil {
							r.Parts = t.Parts
						}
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
		if len(c.Stages) > 0 && c.State == "running" {
			v := q.chainProgress(c, live)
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
			r.Step, r.Message, r.Metrics = "", "", nil
			q.partsSay(&r, busy)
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

// uiPermissions is what every call of a page takes, "" when it depends on the
// file.
var uiPermissions = map[string]string{"tools.run": allowSubmit, "tools.runMany": allowSubmit, "tools.requirements": allowSubmit, "runs.get": allowRead, "runs.list": allowRead, "runs.log": allowRead, "runs.cancel": allowCancel,
	"files.info": allowFiles, "files.granted": allowFiles, "files.forget": allowFiles, "files.list": allowFiles, "files.read": "", "files.url": "", "files.save": allowOutputs,
	"store.get": allowData, "store.set": allowData, "store.remove": allowData, "store.keys": allowData}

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
		Items     []uiStart       `json:"items"`
		Before    *uiCursor       `json:"before"`
		Limit     int             `json:"limit"`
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
	perm, known := uiPermissions[r.Method]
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
		l, consent, err := q.pageLaunch(s, uiStart{a.Tool, a.Params, a.Name, a.RequestID})
		if err != nil {
			return nil, err
		}
		if consent != "" && !r.Confirmed {
			return nil, badAt("Consent", consent)
		}
		unlock()
		return q.pageBegin(l)
	case "tools.runMany":
		if len(a.Items) == 0 || len(a.Items) > uiRunsAtOnce {
			return nil, bad(fmt.Sprintf("За один вызов запускается от 1 до %d задач", uiRunsAtOnce))
		}
		// The person agrees to every such call, so it is not counted with the
		// others. The launches fail one by one: the rest still run.
		out := make([]any, len(a.Items))
		list := make([]*launch, len(a.Items))
		var names, consents []string
		count := map[string]int{}
		refuse := func(i int, err error) { out[i] = map[string]any{"error": pageError(err)} }
		for i, x := range a.Items {
			l, consent, err := q.pageLaunch(s, x)
			if err != nil {
				refuse(i, err)
				continue
			}
			t, _, _ := q.plugin(s.plugin).version(0).tool(x.Tool)
			names, list[i] = addOnce(names, t.Name), l
			if count[t.Name]++; consent != "" {
				consents = addOnce(consents, consent)
			}
		}
		if len(names) == 0 {
			return out, nil
		}
		if !r.Confirmed {
			total := 0
			for i, n := range names {
				total += count[n]
				names[i] = fmt.Sprintf("%s — %d", n, count[n])
			}
			text := fmt.Sprintf("Плагин «%s» запускает задачи: %s.", m.Name, strings.Join(names, ", "))
			if len(names) > 1 {
				text += fmt.Sprintf(" Всего: %d.", total)
			}
			return nil, badAt("Consent", strings.Join(append([]string{text}, consents...), " "))
		}
		unlock()
		for i, l := range list {
			if l == nil {
				continue
			}
			if x, err := q.pageBegin(l); err != nil {
				refuse(i, err)
			} else {
				out[i] = x
			}
		}
		return out, nil
	case "tools.requirements":
		return q.pageNeeds(s), nil
	case "runs.get":
		return q.pageRun(s, a.ID, true)
	case "runs.list":
		return q.pageRuns(s, a.Before, a.Limit), nil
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
	case "files.granted":
		return q.givenFiles(q.plugin(s.plugin), s.user), nil
	case "files.forget":
		if len(a.IDs) == 0 {
			return nil, bad("Укажите файлы")
		}
		if err := q.forgetGiven(s.plugin, s.user, a.IDs); err != nil {
			return nil, err
		}
		for _, x := range a.IDs {
			delete(s.reach.files, x)
			if p, ok := strings.CutPrefix(x, "folder:"); ok {
				s.reach.folders = slices.DeleteFunc(s.reach.folders, func(f string) bool { return f == p })
			}
		}
		return true, nil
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
		folder := own("Плагины") + "/" + strings.ReplaceAll(clipName(m.Name, 60), "/", "-")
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

// uiStart is one run a page asks for.
type uiStart struct {
	Tool      string         `json:"tool"`
	Params    map[string]any `json:"params"`
	Name      string         `json:"name"`
	RequestID string         `json:"requestId"`
}

// uiRunsAtOnce are the runs of one tools.runMany.
const uiRunsAtOnce = 100

// pageLaunch checks what a page may start and tells what the person has to
// agree to. Called with q locked.
func (q *queue) pageLaunch(s *uiSession, a uiStart) (*launch, string, error) {
	p := q.plugin(s.plugin)
	if p == nil {
		return nil, "", errPageOver
	}
	_, tool, ok := p.version(0).tool(a.Tool)
	if !ok || !q.pluginRight(p, s.user, "run", a.Tool) {
		return nil, "", bad("Инструмент плагина не найден или недоступен")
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
				return nil, "", bad("Файл для «" + x.title() + "» не выбран пользователем")
			}
		case "secret":
			return nil, "", bad("Секрет выбирает пользователь: откройте форму инструмента (ui.openTool)")
		}
	}
	consent := ""
	if head.about != nil {
		consent = head.about.Consent
	}
	l, err := q.resolveLaunch(workRequest{Template: pluginToolID(s.plugin, a.Tool), Version: s.n, Params: a.Params, Name: clipName(a.Name, 110), RequestID: clip(a.RequestID, 100)}, s.user)
	return l, consent, err
}

// pageBegin starts it. Called without the lock.
func (q *queue) pageBegin(l *launch) (any, error) {
	out, err := q.begin(l, nil)
	if err != nil {
		return nil, l.place(err, "task")
	}
	if out.Chain != "" {
		return map[string]any{"id": out.Chain, "kind": "chain"}, nil
	}
	return map[string]any{"id": out.ID, "kind": "task"}, nil
}

// pageError is an error of one launch among many, as the SDK gives others.
func pageError(err error) map[string]any {
	fields := []map[string]string{}
	var list specErrors
	if errors.As(err, &list) {
		for _, x := range list {
			fields = append(fields, map[string]string{"field": x.Field, "message": x.Text})
		}
	}
	return map[string]any{"code": "error", "message": clip(err.Error(), 2000), "fields": fields}
}

// uiCursor is the last run of the page before.
type uiCursor struct {
	ID      string `json:"id"`
	Created int64  `json:"created"`
}

// pageRuns lists the runs of a page's reader, the newest first. Called with q
// locked.
func (q *queue) pageRuns(s *uiSession, before *uiCursor, limit int) []uiRun {
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, 200)
	type entry struct {
		id      string
		created int64
	}
	var all []entry
	for i := len(q.Chains) - 1; i >= 0; i-- {
		if c := &q.Chains[i]; c.Owner == s.user && pluginOf(c.Template) == s.plugin {
			all = append(all, entry{c.ID, c.Created})
		}
	}
	tops := q.index().tops
	for i := len(tops) - 1; i >= 0; i-- {
		if j := &q.Jobs[tops[i]]; j.Chain == "" && j.Owner == s.user && j.Plugin != nil && j.Plugin.ID == s.plugin {
			all = append(all, entry{j.ID, j.Created})
		}
	}
	slices.SortStableFunc(all, func(a, b entry) int { return cmp.Compare(b.created, a.created) })
	if before != nil {
		i := slices.IndexFunc(all, func(x entry) bool { return x.id == before.ID })
		if i < 0 { // removed meanwhile: those of the same second come again rather than get lost
			i = slices.IndexFunc(all, func(x entry) bool { return x.created <= before.Created }) - 1
			if i < -1 {
				i = len(all) - 1
			}
		}
		all = all[i+1:]
	}
	out := []uiRun{}
	for _, x := range all[:min(limit, len(all))] {
		if r, err := q.pageRun(s, x.id, false); err == nil {
			out = append(out, r)
		}
	}
	return out
}

// uiNeed is a program the tools of the plugin need. Devices are counted, not
// named: names are for those who manage them.
type uiNeed struct {
	Tool     string `json:"tool"`
	Title    string `json:"title"`
	Want     string `json:"want"`
	Homepage string `json:"homepage,omitempty"`
	Devices  int    `json:"devices"` // the reader may use
	Found    int    `json:"found"`   // of them have it
	// Installable are devices the plugin has a file for, Preparing those
	// already told to install it.
	Installable int    `json:"installable"`
	Preparing   int    `json:"preparing"`
	Optional    bool   `json:"optional"`
	Purpose     string `json:"purpose,omitempty"`
	Failed      int    `json:"failed"` // to install it
	// CanInstall: the reader may agree to an installation.
	CanInstall bool `json:"canInstall"`
}

// pageNeeds tells a page which programs are there. Called with q locked.
func (q *queue) pageNeeds(s *uiSession) []uiNeed {
	p := q.plugin(s.plugin)
	v := p.version(0)
	f := factsOf(v.Manifest, v.Tools, "")
	q.fillNeeds(&f, p.ID)
	manage := q.pluginRight(p, s.user, "manage", "")
	out := []uiNeed{}
	for _, x := range f.Needs {
		n := uiNeed{Tool: x.Tool, Title: orText(x.Title, x.Tool), Want: x.Want, Homepage: x.Homepage, CanInstall: manage, Optional: x.Optional, Purpose: x.Purpose}
		seen := map[string]bool{}
		for _, d := range q.nodes {
			if seen[d.Name] || s.user != "" && !q.Shared[d.Name] {
				continue
			}
			seen[d.Name] = true
			n.Devices++
			if _, ok := x.Have[d.Name]; ok {
				n.Found++
			} else if note, ok := x.Orders[d.Name]; ok {
				if strings.HasPrefix(note, "ошибка") {
					n.Failed++
				} else {
					n.Preparing++
				}
			} else if len(x.Choices[d.Name]) > 0 {
				n.Installable++
			}
		}
		out = append(out, n)
	}
	return out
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
