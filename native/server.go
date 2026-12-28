package main

// Requests to Main: serve picks the part of the API by the path; agents and
// the panel's task API have handlers of their own below.

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// server answers HTTP requests with the keys Main was started with.
type server struct {
	*queue
	admin, worker string
}

func (q *queue) api(admin, worker string) http.Handler {
	return http.HandlerFunc((&server{q, admin, worker}).serve)
}

// agentStorage are the paths under /storage/ agents use.
var agentStorage = map[string]string{
	"/storage/tunnel": "storage-tunnel", "/storage/output": "storage-output", "/storage/direct": "storage-direct", "/storage/imported": "storage-imported",
	"/storage/attached": "storage-attached", "/storage/map": "storage-map", "/storage/chunk-key": "storage-chunk-key",
	"/keep/get": "keep-get", "/keep/put": "keep-put", "/keep/report": "keep-report",
	"/sync/list": "sync-list", "/sync/get": "sync-get", "/sync/sum": "sync-sum", "/sync/put": "sync-put", "/sync/delete": "sync-delete", "/sync/report": "sync-report",
	"/run/files": "run-files", "/run/file": "run-file", "/run/put": "run-put", "/run/remove": "run-remove", "/run/move": "run-move",
	"/run/log": "run-log", "/run/report": "run-report", "/run/checkpoint": "run-checkpoint",
}

func (s *server) serve(w http.ResponseWriter, r *http.Request) {
	q, admin, worker := s.queue, s.admin, s.worker
	q.fromGateway(r)
	// Hosted services first: their responses must not carry the panel's headers.
	if id, prefix, ok := q.resolve(r); ok {
		if target, redirect := strings.CutPrefix(id, "redirect:"); redirect {
			scheme := "https"
			if r.TLS == nil && r.Header.Get("X-Forwarded-Proto") == "http" {
				scheme = "http"
			}
			http.Redirect(w, r, scheme+"://"+target+r.URL.RequestURI(), http.StatusPermanentRedirect)
			return
		}
		q.proxy(w, r, id, prefix)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/ha/") {
		s.serveMirror(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/gateway/") {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != "POST" || !q.gatewayAllowed(bearer(r)) {
			http.Error(w, "forbidden", 403)
			return
		}
		q.gatewayControl(w, r)
		return
	}
	if q.pg != nil && q.pg.behind != nil && changes(r) {
		d := &durableWriter{ResponseWriter: w, wait: q.pg.behind.flush}
		defer d.end()
		w = d
	}
	r = withActor(r)
	if isS3(r) {
		q.s3API(w, r)
		return
	}
	// Installers must distinguish an upgraded Main from the old server
	// even with TOTP enabled, without fetching a complete file listing.
	w = inLang(w, r)
	if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
		w.Header().Set("Cache-Control", "no-store")
		writeReply(w, map[string]string{"Version": version, "Database": q.backendName()}, nil)
		return
	}
	if r.URL.Path == "/backup" {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != "GET" || !q.permits(r, admin, permBackup) {
			q.refuse(w, r, admin, "Только для администратора")
			return
		}
		q.record(r, "backup", "", "", "")
		q.serveBackup(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/auth/") {
		w.Header().Set("Cache-Control", "no-store")
		q.authAPI(w, r, admin)
		return
	}
	if r.URL.Path == davPrefix || strings.HasPrefix(r.URL.Path, davPrefix+"/") || isDAVRoot(r) {
		q.davAPI(w, r, admin)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/hosting/") {
		w.Header().Set("Cache-Control", "no-store")
		q.hostingAPI(w, r, admin, worker)
		return
	}
	if strings.HasPrefix(r.URL.Path, uiPrefix) {
		q.servePage(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/github/") {
		q.gitHubPage(w, r)
		return
	}
	if r.URL.Path == "/work" || strings.HasPrefix(r.URL.Path, "/work/") {
		w.Header().Set("Cache-Control", "no-store")
		s.workAPI(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/share/") {
		w.Header().Set("Cache-Control", "no-store")
		q.sharePage(w, r)
		return
	}
	if r.URL.Path == "/mesh/control" {
		w.Header().Set("Cache-Control", "no-store")
		s.agentRequest(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/mesh/") {
		w.Header().Set("Cache-Control", "no-store")
		q.meshAPI(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/ga4gh/tes/v1/") {
		w.Header().Set("Cache-Control", "no-store")
		q.tesAPI(w, r, admin)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/run/") || strings.HasPrefix(r.URL.Path, "/sync/") || strings.HasPrefix(r.URL.Path, "/keep/") {
		w.Header().Set("Cache-Control", "no-store")
		if kind := agentStorage[r.URL.Path]; kind != "" {
			q.hostingAgent(w, r, kind, worker)
		} else {
			http.NotFound(w, r)
		}
		return
	}
	if strings.HasPrefix(r.URL.Path, "/storage/") && r.URL.Path != "/storage/blob" {
		w.Header().Set("Cache-Control", "no-store")
		if kind := agentStorage[r.URL.Path]; kind != "" {
			q.hostingAgent(w, r, kind, worker)
		} else {
			q.storageAPI(w, r, admin)
		}
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-src "+panelFrames(r)+"; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	switch path := r.URL.Path; {
	case r.Method == "GET" && path == "/metrics":
		s.serveMetrics(w, r)
	case r.Method == "GET" && strings.HasPrefix(path, "/agent/"):
		s.serveAgentFile(w, r, strings.TrimPrefix(path, "/agent/"))
	case r.Method == "GET":
		servePanel(w, r)
	case path == "/poll" || path == "/module" || path == "/engine" || path == "/input" || path == "/config" || path == "/storage/blob":
		s.agentRequest(w, r)
	default:
		s.panelRequest(w, r)
	}
}

func (s *server) serveMetrics(w http.ResponseWriter, r *http.Request) {
	q := s.queue
	if !q.permits(r, s.admin, permDevicesView) {
		q.refuse(w, r, s.admin, "Неверный ключ")
		return
	}
	q.Lock()
	q.expire(time.Now())
	var buf bytes.Buffer
	q.metrics(&buf)
	q.Unlock()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Write(buf.Bytes())
}

// serveAgentFile sends the agent of a platform. The admin downloads it from
// the panel; a device fetches its own copy with its key.
func (s *server) serveAgentFile(w http.ResponseWriter, r *http.Request, platform string) {
	q, worker := s.queue, s.worker
	if platform == "browser" {
		s.serveExtension(w, r)
		return
	}
	if strings.HasPrefix(platform, "install") {
		s.serveInstaller(w, r, platform)
		return
	}
	key := bearer(r)
	allowed := q.permits(r, s.admin, permDevicesConnect)
	if !allowed && len(key) >= 32 && len(key) <= 256 {
		h := digest([]byte(key))
		q.Lock()
		for _, k := range q.Keys {
			allowed = allowed || subtle.ConstantTimeCompare([]byte(k), []byte(h)) == 1
		}
		allowed = allowed || q.joinToken(h) >= 0
		if _, ok := q.gatewayName(key); ok {
			allowed = true
		}
		q.Unlock()
		allowed = allowed || worker != "" && subtle.ConstantTimeCompare([]byte(key), []byte(worker)) == 1
	}
	if !allowed {
		http.Error(w, "Нужен ключ администратора или устройства", 401)
		return
	}
	http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Minute))
	if arch, ok := strings.CutPrefix(platform, "docker-"); ok {
		serveDockerContext(w, arch)
		return
	}
	serveAgent(w, platform)
}

// agentRequest serves the agents' task API: polls, settings, code and input.
func (s *server) agentRequest(w http.ResponseWriter, r *http.Request) {
	q, worker, path := s.queue, s.worker, r.URL.Path
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || r.Method != "POST" || len(key) > 256 || !q.knownKey(key, worker) {
		http.Error(w, "Неверный ключ устройства", 401)
		return
	}
	var p Poll
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&p) != nil {
		http.Error(w, "Некорректный запрос", 400)
		return
	}
	q.Lock()
	now := time.Now()
	q.expire(now)
	q.deadlines(now)
	var out any
	var err error
	h := digest([]byte(key))
	authorized := func() bool {
		return q.deviceKey(p.Name, key, worker)
	}
	if !authorized() {
		q.Unlock()
		http.Error(w, "Неверный ключ устройства", 401)
		return
	}
	if !safeName.MatchString(p.Name) || len(p.Session) < 16 || len(p.Session) > 80 || len(p.Profiles) > 64 || len(p.GPU) > 256 || len(p.OS) > 32 || len(p.Version) > 32 || p.WaitMS < 0 || !p.Resources.valid() {
		q.Unlock()
		http.Error(w, "Некорректный агент", 400)
		return
	}
	for _, name := range p.Profiles {
		if !safeName.MatchString(name) {
			q.Unlock()
			http.Error(w, "invalid profile", 400)
			return
		}
	}
	switch path {
	case "/mesh/control":
		permits := q.meshPermits(p, h)
		q.Unlock()
		if permits == nil {
			http.Error(w, "worker session not registered", 403)
			return
		}
		writeReply(w, permits, nil)
		return
	case "/config":
		out := agentConfig{AgentSettings: q.Agents[p.Name], Update: q.updateFor(p.Node, now), Exchange: q.peerMode(p.Name), Gateways: q.gatewayURLs(), Syncs: q.syncOrders(p.Name), Keep: q.keepOrders(p.Name), Gateway: q.gatewayOrder(p.Name), Programs: q.toolOrders(p.Node)}
		q.Unlock()
		writeReply(w, out, nil)
		return
	case "/input":
		q.serveInput(w, r, p, h)
		return
	case "/storage/blob":
		q.serveBlob(w, r, p, h)
		return
	case "/module":
		q.serveModule(w, r, p, h)
		return
	case "/engine":
		q.Unlock()
		q.serveEngine(w, r)
		return
	}
	wait := min(time.Duration(p.WaitMS)*time.Millisecond, maxWait)
	deadline := now.Add(wait)
	if wait > 0 {
		http.NewResponseController(w).SetWriteDeadline(deadline.Add(15 * time.Second))
	}
	for {
		var jobs []Job
		jobs, err = q.poll(p, now, h)
		if n, ok := q.nodes[p.Session]; ok {
			n.IP = remoteAddr(r)
			q.nodes[p.Session] = n
		}
		out = jobs
		if err != nil || wait <= 0 || !sameAssignment(jobs, p.Active) || !now.Before(deadline) {
			break
		}
		// Nothing new for this agent. Hold the request until the queue changes.
		changed := q.changed
		q.Unlock()
		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-changed:
		case <-timer.C:
		case <-r.Context().Done():
		}
		timer.Stop()
		q.Lock()
		if r.Context().Err() != nil {
			q.Unlock()
			return
		}
		now = time.Now()
		q.expire(now)
		q.deadlines(now)
		p.Results = nil
		if !authorized() {
			q.Unlock()
			http.Error(w, "Неверный ключ устройства", 401)
			return
		}
	}
	q.Unlock()
	writeReply(w, out, err)
}

// panelRequest serves the task API of the panel and the command line.
func (s *server) panelRequest(w http.ResponseWriter, r *http.Request) {
	q, admin, path := s.queue, s.admin, r.URL.Path
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	// An invited user reaches the task API for own tasks only.
	// An administrator by role (boss) acts as the owner does.
	var user, boss string
	if ok && r.Method == "POST" && len(key) <= 256 && !q.admits(key, admin) {
		q.Lock()
		if who := q.who(r, admin); who.tenant != nil {
			user = who.tenant.ID
		} else if who.admin {
			boss = who.actor.ID
		}
		q.Unlock()
		if user != "" && path != "/status" && path != "/events" && path != "/submit" && path != "/plan" && path != "/action" && path != "/download" {
			http.Error(w, "Только для администратора", http.StatusForbidden)
			return
		}
	}
	if !ok || r.Method != "POST" || len(key) > 256 || user == "" && boss == "" && !q.admits(key, admin) {
		q.refuse(w, r, admin, "Неверный ключ")
		return
	}
	switch path {
	case "/submit", "/plan":
		s.submitRequest(w, r, user, boss)
		return
	case "/events":
		q.events(w, r, user+boss)
		return
	}
	var a request
	if path != "/status" && json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&a) != nil {
		http.Error(w, "Некорректный запрос", 400)
		return
	}
	if path == "/status" {
		// An unread body makes some clients lose the answer.
		io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
	}
	q.Lock()
	now := time.Now()
	q.expire(now)
	q.deadlines(now)
	var out any
	var err error
	t := q.tenantCopy(user)
	perms := q.permsOf(t)
	if boss != "" && q.boss(boss) == nil {
		q.Unlock()
		http.Error(w, errNoPerm.Error(), http.StatusForbidden)
		return
	}
	if user != "" && (t == nil || path != "/status" && (t.Suspended || !t.can(accessCompute) && len(perms) == 0)) {
		q.Unlock()
		http.Error(w, "Распределённые вычисления недоступны для учётной записи", http.StatusForbidden)
		return
	}
	if path == "/action" && a.Action == "source" {
		// The program may lie on a device: read it without the lock.
		j, ok := q.find(a.ID)
		if !ok || j.Parent != "" || t != nil && (q.sourceHidden(j, t.ID) || j.Owner != t.ID && !perms.may(permTasksManage)) {
			err = bad("Задача не найдена или её код недоступен")
		}
		q.Unlock()
		if err == nil {
			out, err = q.sourceOf(j)
		}
		writeReply(w, out, err)
		return
	}
	switch path {
	case "/status":
		if boss != "" {
			out = q.bossStatus(q.boss(boss))
		} else if t != nil {
			out = q.tenantStatus(t)
		} else {
			out = q.status()
		}
	case "/action":
		switch {
		case t == nil:
			out, err = q.action(a, now)
			if s, ok := out.(map[string]any); ok && boss != "" {
				delete(s, "Security") // the owner's own
			}
		case actionPerm(a) != "":
			if !perms.may(actionPerm(a)) {
				err = errNoPerm
			} else if out, err = q.action(a, now); err == nil && a.Action == "cluster-settings" {
				delete(out.(map[string]any), "Security")
			}
		case perms.may(permTasksManage) && (a.Action == "purge" || !q.owns(t, a.ID)):
			out, err = q.action(a, now)
		case perms.may(permTasksView) && (a.Action == "detail" || a.Action == "why"):
			out, err = q.action(a, now)
			out = q.withoutSource(out, t.ID)
		case !t.can(accessCompute):
			err = errNoPerm
		case a.Action == "purge":
			out, err = q.purgeOwned(t.ID)
		case strings.HasPrefix(a.Action, "schedule"):
			out, err = q.scheduleAction(a, t, now)
		case a.Action != "detail" && a.Action != "why" && a.Action != "cancel" && a.Action != "priority" && a.Action != "hold" && a.Action != "release" && a.Action != "continue" && a.Action != "repeat" && a.Action != "repeat-failed" && a.Action != "redo" && a.Action != "delete":
			err = bad("Только для администратора")
		case !q.owns(t, a.ID):
			err = bad("Задача не найдена")
		case a.Action == "repeat" || a.Action == "repeat-failed" || a.Action == "redo" || a.Action == "continue":
			j, _ := q.find(a.ID)
			if err = q.checkRuns(t, q.runsOf(j, a.WholeSeries), now); err == nil {
				out, err = q.action(a, now)
			}
		default:
			out, err = q.action(a, now)
			out = q.withoutSource(out, t.ID)
		}
	case "/download":
		j, ok := q.find(a.ID)
		if ok && t != nil && !perms.may(permTasksView) && (j.Owner != t.ID || j.Parent != "") {
			ok = false
		}
		if !ok {
			q.Unlock()
			http.Error(w, "Задача не найдена", 404)
			return
		}
		text := q.said(j)
		if text.size == 0 && j.Error != "" {
			text.text = j.Error
		}
		q.Unlock()
		http.NewResponseController(w).SetWriteDeadline(time.Time{})
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="orbita-`+j.ID+`.txt"`)
		rd := q.openText(text)
		defer rd.Close()
		http.ServeContent(w, r, "", time.Time{}, rd)
		return
	default:
		q.Unlock()
		http.NotFound(w, r)
		return
	}
	q.Unlock()
	if path == "/action" && err == nil && !quietActions[a.Action] {
		target := a.ID
		if target == "" {
			target = a.Name
		}
		detail := ""
		if a.Action == "priority" {
			detail = fmt.Sprint(a.Priority)
		}
		if a.Action == "group" && a.Group != nil {
			a.Action, target = "group-"+a.Group.Op, strings.Join(a.Group.Names, ", ")
		}
		q.record(r, a.Action, target, "", detail)
	}
	writeReply(w, out, err)
}

// quietActions change nothing, so the audit log leaves them out.
var quietActions = map[string]bool{"detail": true, "why": true, "audit": true, "connect-qr": true, "schedule-preview": true}

// tenantCopy returns the user's current record, nil if it is gone. Called
// with q locked.
func (q *queue) tenantCopy(id string) *Tenant {
	if t := q.tenant(id); t != nil {
		c := *t
		return &c
	}
	return nil
}

// submitRequest accepts a task. Only an authenticated sender may stream one.
func (s *server) submitRequest(w http.ResponseWriter, r *http.Request, user, boss string) {
	q := s.queue
	var a request
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Time{})
	rc.SetWriteDeadline(time.Time{})
	committed := false
	defer func() {
		if !committed {
			for _, s := range a.sources {
				if s != nil {
					os.Remove(q.inputPath(s))
				}
			}
		}
	}()
	if user != "" {
		q.Lock()
		t := q.tenantCopy(user)
		q.Unlock()
		if t == nil || t.Suspended || !t.can(accessCompute) {
			http.Error(w, "Распределённые вычисления недоступны для учётной записи", http.StatusForbidden)
			return
		}
	}
	if e := a.readSubmit(q, r); e != nil {
		if r.URL.Path == "/plan" && isBad(e) {
			writeReply(w, planFailure(e), nil)
		} else if isBad(e) {
			writeReply(w, nil, e)
		} else {
			log.Print(e)
			http.Error(w, "Не удалось сохранить входные данные. Проверьте соединение и место на диске Main.", 500)
		}
		return
	}
	a.dry = r.URL.Path == "/plan"
	if user != "" && privateURL(a.Notify) {
		if a.dry {
			writeReply(w, planFailure(errPrivateNotify), nil)
			return
		}
		writeReply(w, nil, errPrivateNotify)
		return
	}
	a.TaskExtra = a.TaskExtra.fromOutside()
	q.Lock()
	now := time.Now()
	q.expire(now)
	a.Owner = ""
	var e error
	var who *Tenant
	if boss != "" && q.boss(boss) == nil {
		e = errNoPerm // the role was taken away during the upload
	} else if user != "" {
		if who = q.tenantCopy(user); who == nil {
			e = bad("Учётная запись не найдена")
		} else {
			e = q.checkTask(who, &a, now)
		}
	}
	if e == nil {
		e = q.checkExtras(&a.Task, who)
	}
	if a.dry {
		out := q.planRequest(who, a, e, now)
		q.Unlock()
		writeReply(w, out, nil)
		return
	}
	var out any
	repeated := false
	if e == nil {
		out, repeated, e = q.submitOnce(a, who, now)
	}
	committed = e == nil && !repeated
	if committed {
		q.stats.Submitted++
	}
	q.Unlock()
	if v, ok := out.(Submitted); ok && committed {
		j := v.Job
		detail := j.Kind
		if j.Plan != nil {
			detail += fmt.Sprintf(", частей: %d", j.Plan.Parts)
		}
		q.record(r, "submit", j.ID, j.Name, detail)
	}
	writeReply(w, out, e)
}

var mimes = map[string]string{"/": "text/html; charset=utf-8", "/connect": "text/html; charset=utf-8", "/connect.js": "text/javascript; charset=utf-8", "/app.js": "text/javascript; charset=utf-8", "/style.css": "text/css; charset=utf-8", "/latin.woff2": "font/woff2", "/cyrillic.woff2": "font/woff2", "/art.js": "text/javascript; charset=utf-8", "/morph.js": "text/javascript; charset=utf-8", "/favicon.svg": "image/svg+xml", "/theme.js": "text/javascript; charset=utf-8", "/hosting.js": "text/javascript; charset=utf-8", "/users.js": "text/javascript; charset=utf-8", "/roles.js": "text/javascript; charset=utf-8", "/storage.js": "text/javascript; charset=utf-8", "/lists.js": "text/javascript; charset=utf-8", "/project.js": "text/javascript; charset=utf-8", "/newtask.js": "text/javascript; charset=utf-8", "/work.js": "text/javascript; charset=utf-8", "/chains.js": "text/javascript; charset=utf-8", "/studio.js": "text/javascript; charset=utf-8", "/keep.js": "text/javascript; charset=utf-8", "/files.js": "text/javascript; charset=utf-8", "/settings.js": "text/javascript; charset=utf-8", "/network.js": "text/javascript; charset=utf-8", "/devices.js": "text/javascript; charset=utf-8", "/plugins.js": "text/javascript; charset=utf-8"}

// serveModule streams a leased task's WASI module. Called with q locked.
func (q *queue) serveModule(w http.ResponseWriter, r *http.Request, p Poll, key string) {
	mod := ""
	if n := q.nodes[p.Session]; n.Key == key && n.Name == p.Name {
		id := r.URL.Query().Get("id")
		if j, ok := q.find(id); ok && (j.Kind == "wasm" || j.Kind == "program" || j.Kind == "build" || j.Kind == "image" && j.Plugin != nil || len(j.Variants) > 0) && q.leases[id].Owner == p.Session {
			mod = j.Module
		}
	}
	q.Unlock()
	if mod == "" {
		writeReply(w, nil, bad("Нет активного задания"))
		return
	}
	// Code lies in storage: on a device, or briefly in Main's buffer.
	rd, size, err := q.openModule(mod)
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	defer rd.Close()
	if r.URL.Query().Get("raw") != "1" {
		data, err := io.ReadAll(io.LimitReader(rd, maxInline+1))
		writeReply(w, data, err) // JSON with base64 for agents before 1.3
		return
	}
	http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Minute))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", fmt.Sprint(size))
	io.Copy(w, rd)
}

func writeReply(w http.ResponseWriter, out any, err error) {
	if err != nil {
		if isDiskFull(err) {
			err = errMainFull
		}
		if isBad(err) {
			var more detailed
			if errors.As(err, &more) && more.Detail != "" {
				w.Header().Set("X-Orbita-Detail", url.QueryEscape(catalogOf(w).text(more.Detail)))
			}
			var at fieldError
			if errors.As(err, &at) {
				w.Header().Set("X-Orbita-Field", at.Field)
			}
			http.Error(w, err.Error(), 400)
		} else {
			log.Print(err)
			http.Error(w, "Ошибка хранилища", 500)
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, out)
}
