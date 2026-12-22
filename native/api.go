package main

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

//go:embed web/*
var assets embed.FS

type bad string

func (e bad) Error() string { return string(e) }

type request struct {
	Agent    *AgentSettings `json:",omitempty"`
	Group    *groupRequest  `json:",omitempty"`
	Settings *Settings      `json:",omitempty"`
	Cron     string         `json:",omitempty"`
	Plan
	Task
	ID, Action string
	Binary     []byte
	Batch      []string
	Split      bool
	// Reuse takes the code of an earlier task instead of a new upload.
	Reuse string `json:",omitempty"`
	// AttachIDs are files and folders of the storage to place next to runs.
	AttachIDs []string `json:",omitempty"`
	sources   []*source
}

const maxWait = 20 * time.Second

func (q *queue) module(id string) string { return q.file + "." + id + ".wasm" }
func (q *queue) submit(a request, now time.Time) (any, error) {
	t := a.Task
	if t.Kind == "" {
		t.Kind = "pi"
	}
	if t.Timeout == 0 {
		t.Timeout = 300
	}
	reused := (t.Kind == "wasm" || t.Kind == "program") && len(a.Binary) == 0 && a.Reuse != ""
	if reused {
		old, ok := q.find(a.Reuse)
		if !ok || old.Kind != t.Kind || old.Module == "" || t.Owner != "" && old.Owner != t.Owner {
			return nil, bad("Задача, код которой используется, не найдена. Приложите файл заново")
		}
		if !q.hasModule(old.Module) {
			return nil, bad("Код прежней задачи больше не хранится. Приложите файл заново")
		}
		t.Module, t.File = old.Module, old.File
	} else if t.Kind == "wasm" {
		if len(a.Binary) < 8 || len(a.Binary) > maxModule || string(a.Binary[:4]) != "\x00asm" {
			return nil, bad("Требуется файл .wasm размером до 8 МиБ")
		}
		t.Module = digest(a.Binary)
	}
	if t.Kind == "program" && !reused {
		if len(a.Binary) == 0 || len(a.Binary) > maxCode {
			return nil, bad("Загрузите программу или zip-архив проекта до 32 МиБ")
		}
		t.File = cleanFile(t.File)
		if t.Command == "" && !runnable(t.File) {
			return nil, bad("Укажите команду запуска, например: python main.py")
		}
		t.Module = digest(a.Binary)
	}
	if a.Mode != "" && a.Mode != "auto" && a.Mode != "single" && a.Mode != "distributed" && a.Mode != "parallel" {
		return nil, bad("Неизвестный режим")
	}
	if t.Blob != "" {
		return nil, bad("Кусок файла задаётся только через файл хранилища")
	}
	// Only Main resolves files: a client names them in AttachIDs.
	t.Attach = nil
	if len(a.AttachIDs) > 0 {
		if t.Kind != "program" && t.Kind != "image" && t.Kind != "local" {
			return nil, bad("Файлы можно приложить к программе, контейнеру или программе устройства")
		}
		var err error
		if t.Attach, err = q.attachments(a.AttachIDs, t.Owner); err != nil {
			return nil, err
		}
	}
	distributed := t.Dataset != "" || a.Mode == "distributed" || a.Mode == "auto" && (len(a.Batch) > 1 || t.Kind == "pi" && t.CPU >= 2 && t.MiB >= 256 && !q.canRunWhole(t))
	if distributed {
		a.Task = t
		return q.submitGroup(a, now)
	}
	if len(a.Batch) > 1 && len(a.Name) > 152 {
		return nil, bad("Название группы слишком длинное")
	}
	if a.Mode == "single" && len(a.Batch) > 1 {
		return nil, bad("Одиночное задание принимает один блок")
	}
	if a.Mode == "parallel" && len(a.Batch) < 2 {
		return nil, bad("Укажите несколько независимых строк")
	}
	if !t.valid() {
		return nil, bad("Проверьте параметры задачи")
	}
	if len(a.Batch) == 0 {
		a.Batch = []string{t.Input}
	}
	if len(a.Batch) > 500 {
		return nil, bad("Допускается до 500 задач за один раз")
	}
	if err := q.roomFor(len(a.Batch)); err != nil {
		return nil, err
	}
	db := q.database
	for i, data := range a.Batch {
		a.assignInput(&t, i, data)
		if len(a.Batch) > 1 {
			t.Name = fmt.Sprintf("%s #%d", a.Name, i+1)
		}
		db.Jobs = append(db.Jobs, Job{Task: t, ID: rand.Text(), Created: now.Unix(), State: "pending"})
	}
	if len(a.Binary) > 0 && (t.Kind == "wasm" || t.Kind == "program") {
		if err := q.keepModule(a.Binary); err != nil {
			return nil, err
		}
	}
	return db.Jobs[len(db.Jobs)-1], q.save(db)
}
func (q *queue) action(a request, now time.Time) (any, error) {
	db := q.database
	switch a.Action {
	case "audit":
		return q.readAudit(300), nil
	case "schedule", "schedule-pause", "schedule-resume", "schedule-delete":
		return q.scheduleAction(a, nil, now)
	case "purge":
		return q.purge()
	case "notify-test":
		if q.Settings.Notify == "" {
			return nil, bad("Сначала укажите и сохраните адрес")
		}
		q.tellCluster("test", "проверка уведомлений")
		return true, nil
	case "cluster-settings":
		return q.clusterSettings(a.Settings)
	case "group":
		return q.groupAction(a.Group, now)
	case "configure", "configure-reset", "reload-profiles":
		if !safeName.MatchString(a.Name) {
			return nil, bad("Некорректное имя устройства")
		}
		db.Agents = maps.Clone(q.Agents)
		if db.Agents == nil {
			db.Agents = map[string]AgentSettings{}
		}
		old := db.Agents[a.Name]
		next := AgentSettings{Rev: old.Rev + 1, Updated: now.Unix(), Profiles: old.Profiles, Machine: old.Machine, Labels: old.Labels, Drain: old.Drain, Maintenance: old.Maintenance, MaintenanceUntil: old.MaintenanceUntil}
		switch a.Action {
		case "configure":
			if a.Agent == nil {
				return nil, bad("Укажите настройки устройства")
			}
			var err error
			if next, err = old.configure(*a.Agent, now); err != nil {
				return nil, err
			}
		case "reload-profiles":
			next = old
			next.Rev, next.Updated = old.Rev+1, now.Unix()
			next.Profiles++
		}
		db.Agents[a.Name] = next
		return next, q.save(db)
	case "pause", "resume", "issue", "revoke":
		if !safeName.MatchString(a.Name) {
			return nil, bad("Имя устройства должно содержать от 1 до 64 букв, цифр, точек, дефисов или подчёркиваний")
		}
		db.Paused = maps.Clone(db.Paused)
		db.Keys = maps.Clone(db.Keys)
		if a.Action == "issue" {
			if db.Keys[a.Name] != "" {
				return nil, bad("Ключ уже выпущен")
			}
			k := rand.Text() + rand.Text()
			db.Keys[a.Name] = digest([]byte(k))
			return map[string]string{"Token": k}, q.save(db)
		}
		if a.Action == "revoke" {
			delete(db.Keys, a.Name)
			if e := q.save(db); e != nil {
				return nil, e
			}
			for session, p := range q.nodes {
				if p.Name == a.Name {
					q.disconnectNodeLocked(session, now)
					for id, l := range q.leases {
						if l.Owner == session {
							delete(q.leases, id)
						}
					}
				}
			}
			return true, nil
		}
		if a.Action == "pause" {
			db.Paused[a.Name] = true
		} else {
			delete(db.Paused, a.Name)
		}
		return true, q.save(db)
	}
	for i, j := range q.Jobs {
		if j.ID != a.ID || j.Parent != "" {
			continue
		}
		if j.Plan != nil {
			return q.changeGroup(j, a, now)
		}
		db.Jobs = slices.Clone(q.Jobs)
		switch a.Action {
		case "detail":
			j.Output = q.output(j)
			if j.State == "pending" && j.Output == "" {
				j.Output, _ = q.liveLog("job-" + j.ID)
			}
			return j, nil
		case "cancel":
			if j.State != "pending" {
				return nil, bad("Задача уже завершена")
			}
			j.State = "cancelled"
			j.Finished = now.Unix()
			if l, ok := q.leases[j.ID]; ok {
				j.Worker = q.nodes[l.Owner].Name
			}
			db.Jobs[i] = j
		case "priority":
			if j.State != "pending" {
				return nil, bad("Приоритет меняется только у задач в очереди")
			}
			if a.Priority < -maxPriority || a.Priority > maxPriority {
				return nil, bad("Приоритет от -10 до 10")
			}
			db.Jobs[i].Priority = a.Priority
		case "repeat":
			if err := q.roomFor(1); err != nil {
				return nil, err
			}
			db.Jobs = append(db.Jobs, Job{Task: j.Task, ID: rand.Text(), Created: now.Unix(), State: "pending"})
		case "delete":
			if j.State == "pending" {
				return nil, bad("Сначала отмените задачу")
			}
			if q.scheduled(j.ID) {
				return nil, bad("Задача служит образцом расписания; сначала удалите расписание")
			}
			db.Jobs = slices.Delete(db.Jobs, i, i+1)
		default:
			return nil, bad("Неизвестное действие")
		}
		if err := q.save(db); err != nil {
			return nil, err
		}
		if a.Action == "cancel" {
			delete(q.leases, j.ID)
		}
		if a.Action == "delete" {
			q.removeOutput(j)
			q.removeUnusedModule(j.Module)
			q.removeInput(j.Stream)
		}
		return true, nil
	}
	return nil, bad("Задача не найдена")
}
func (q *queue) removeUnusedModule(module string) {
	if module != "" && !slices.ContainsFunc(q.Jobs, func(other Job) bool { return module == other.Module }) &&
		!slices.ContainsFunc(q.Services, func(s Service) bool { return module == s.Module }) {
		if err := os.Remove(q.module(module)); err != nil {
			log.Print(err)
		}
	}
}

// purge deletes every finished task with its parts and files.
func (q *queue) purge() (any, error) {
	finished := map[string]bool{}
	for _, j := range q.Jobs {
		if j.Parent == "" && j.State != "pending" && !q.scheduled(j.ID) {
			finished[j.ID] = true
		}
	}
	return q.purgeSet(finished)
}

// purgeSet deletes the given finished tasks with their parts and files.
func (q *queue) purgeSet(finished map[string]bool) (any, error) {
	if len(finished) == 0 {
		return 0, nil
	}
	db := q.database
	db.Jobs = []Job{}
	var removed []Job
	for _, j := range q.Jobs {
		if finished[j.ID] || finished[j.Parent] {
			removed = append(removed, j)
		} else {
			db.Jobs = append(db.Jobs, j)
		}
	}
	if err := q.save(db); err != nil {
		return nil, err
	}
	modules := map[string]bool{}
	for _, j := range removed {
		delete(q.leases, j.ID)
		q.removeOutput(j)
		q.removeInput(j.Stream)
		modules[j.Module] = true
	}
	for m := range modules {
		q.removeUnusedModule(m)
	}
	return len(finished), nil
}

// find returns any job, including parts, by ID. Called with q locked.
func (q *queue) find(id string) (Job, bool) {
	for _, j := range q.Jobs {
		if j.ID == id {
			return j, true
		}
	}
	return Job{}, false
}

var mimes = map[string]string{"/": "text/html; charset=utf-8", "/app.js": "text/javascript; charset=utf-8", "/style.css": "text/css; charset=utf-8", "/latin.woff2": "font/woff2", "/cyrillic.woff2": "font/woff2", "/art.js": "text/javascript; charset=utf-8", "/favicon.svg": "image/svg+xml", "/theme.js": "text/javascript; charset=utf-8", "/hosting.js": "text/javascript; charset=utf-8", "/users.js": "text/javascript; charset=utf-8", "/roles.js": "text/javascript; charset=utf-8", "/storage.js": "text/javascript; charset=utf-8", "/project.js": "text/javascript; charset=utf-8", "/newtask.js": "text/javascript; charset=utf-8", "/settings.js": "text/javascript; charset=utf-8"}

func (q *queue) api(admin, worker string) http.Handler {
	allows := func(r *http.Request, perm string) bool { return q.permits(r, admin, perm) }
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		r = withActor(r)
		if isS3(r) {
			q.s3API(w, r)
			return
		}
		// Installers must distinguish an upgraded Main from the old server
		// even with TOTP enabled, without fetching a complete file listing.
		if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
			w.Header().Set("Cache-Control", "no-store")
			writeReply(w, map[string]string{"Version": version, "Database": q.backendName()}, nil)
			return
		}
		if r.URL.Path == "/backup" {
			w.Header().Set("Cache-Control", "no-store")
			if r.Method != "GET" || !allows(r, permBackup) {
				q.refuse(w, r, admin, "Только для администратора")
				return
			}
			q.record(r, "backup", "", "", "")
			q.serveBackup(w)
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
		if strings.HasPrefix(r.URL.Path, "/share/") {
			w.Header().Set("Cache-Control", "no-store")
			q.sharePage(w, r)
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
		if strings.HasPrefix(r.URL.Path, "/storage/") && r.URL.Path != "/storage/blob" {
			w.Header().Set("Cache-Control", "no-store")
			if r.URL.Path == "/storage/tunnel" {
				q.hostingAgent(w, r, "storage-tunnel", worker)
			} else if r.URL.Path == "/storage/output" {
				q.hostingAgent(w, r, "storage-output", worker)
			} else if r.URL.Path == "/storage/imported" {
				q.hostingAgent(w, r, "storage-imported", worker)
			} else if r.URL.Path == "/storage/attached" {
				q.hostingAgent(w, r, "storage-attached", worker)
			} else if r.URL.Path == "/storage/chunk-key" {
				q.hostingAgent(w, r, "storage-chunk-key", worker)
			} else {
				q.storageAPI(w, r, admin)
			}
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		path := r.URL.Path
		if r.Method == "GET" && path == "/metrics" {
			if !allows(r, permDevicesView) {
				q.refuse(w, r, admin, "Неверный ключ")
				return
			}
			q.Lock()
			q.expire(time.Now())
			var buf bytes.Buffer
			q.metrics(&buf)
			q.Unlock()
			w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
			w.Write(buf.Bytes())
			return
		}
		if platform, ok := strings.CutPrefix(path, "/agent/"); ok && r.Method == "GET" {
			// The admin downloads from the panel; a device fetches its own copy with its key.
			key, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			allowed := allows(r, permDevicesConnect)
			if !allowed && len(key) >= 32 && len(key) <= 256 {
				h := digest([]byte(key))
				q.Lock()
				for _, k := range q.Keys {
					allowed = allowed || subtle.ConstantTimeCompare([]byte(k), []byte(h)) == 1
				}
				q.Unlock()
				allowed = allowed || worker != "" && subtle.ConstantTimeCompare([]byte(key), []byte(worker)) == 1
			}
			if !allowed {
				http.Error(w, "Нужен ключ администратора или устройства", 401)
				return
			}
			http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Minute))
			serveAgent(w, platform)
			return
		}
		if r.Method == "GET" {
			mime := mimes[path]
			if mime == "" {
				http.NotFound(w, r)
				return
			}
			if path == "/" {
				path = "/index.html"
			}
			b, _ := assets.ReadFile("web" + path)
			if dir := os.Getenv("ORBITA_WEB_DIR"); dir != "" {
				b, _ = os.ReadFile(dir + path) // development: edit the panel without rebuilding
			}
			w.Header().Set("Content-Type", mime)
			w.Write(b)
			return
		}
		isWorker := path == "/poll" || path == "/module" || path == "/input" || path == "/config" || path == "/storage/blob"
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		// An invited user reaches the task API for own tasks only.
		// An administrator by role (boss) acts as the owner does.
		var user, boss string
		if ok && !isWorker && r.Method == "POST" && len(key) <= 256 && !q.admits(key, admin) {
			q.Lock()
			if who := q.who(r, admin); who.tenant != nil {
				user = who.tenant.ID
			} else if who.admin {
				boss = who.actor.ID
			}
			q.Unlock()
			if user != "" && path != "/status" && path != "/events" && path != "/submit" && path != "/action" && path != "/download" {
				http.Error(w, "Только для администратора", http.StatusForbidden)
				return
			}
		}
		if !ok || r.Method != "POST" || len(key) > 256 || (!isWorker && user == "" && boss == "" && !q.admits(key, admin)) {
			if !isWorker {
				q.refuse(w, r, admin, "Неверный ключ")
				return
			}
			http.Error(w, "Неверный ключ", 401)
			return
		}
		// tenant returns the user's current record, nil if it is gone.
		tenant := func() *Tenant {
			if t := q.tenant(user); t != nil {
				c := *t
				return &c
			}
			return nil
		}
		var a request
		var p Poll
		var input any = &a
		if isWorker {
			input = &p
		}
		if path == "/submit" {
			// Only the authenticated administrator may stream a submission.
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
				t := tenant()
				q.Unlock()
				if t == nil || t.Suspended || !t.can(accessCompute) {
					http.Error(w, "Распределённые вычисления недоступны для учётной записи", http.StatusForbidden)
					return
				}
			}
			if e := a.readSubmit(q, r); e != nil {
				if _, ok := e.(bad); ok {
					http.Error(w, e.Error(), 400)
				} else {
					log.Print(e)
					http.Error(w, "Не удалось сохранить входные данные. Проверьте соединение и место на диске Main.", 500)
				}
				return
			}
			q.Lock()
			now := time.Now()
			q.expire(now)
			a.Owner = ""
			var e error
			var who *Tenant
			if boss != "" && q.boss(boss) == nil {
				e = errNoPerm // the role was taken away during the upload
			} else if user != "" {
				if who = tenant(); who == nil {
					e = bad("Учётная запись не найдена")
				} else {
					e = q.checkTask(who, &a, now)
				}
			}
			if e == nil {
				e = q.checkExtras(&a.Task, who)
			}
			var out any
			if e == nil {
				out, e = q.submit(a, now)
			}
			committed = e == nil
			if committed {
				q.stats.Submitted++
			}
			q.Unlock()
			if j, ok := out.(Job); ok && committed {
				detail := j.Kind
				if j.Plan != nil {
					detail += fmt.Sprintf(", частей: %d", j.Plan.Parts)
				}
				q.record(r, "submit", j.ID, j.Name, detail)
			}
			writeReply(w, out, e)
			return
		}
		if path == "/events" {
			q.events(w, r, user+boss)
			return
		}
		if path != "/status" && json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(input) != nil {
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
		if isWorker {
			h := digest([]byte(key))
			authorized := func() bool {
				return q.Keys[p.Name] == h || (worker != "" && q.Keys[p.Name] == "" && subtle.ConstantTimeCompare([]byte(key), []byte(worker)) == 1)
			}
			if !authorized() {
				q.Unlock()
				http.Error(w, "Неверный ключ устройства", 401)
				return
			}
			if !safeName.MatchString(p.Name) || len(p.Session) < 16 || len(p.Session) > 80 || len(p.Profiles) > 64 || len(p.GPU) > 256 || len(p.OS) > 32 || len(p.Version) > 32 || len(p.Active) > 2*maxAssigned || p.WaitMS < 0 || !p.Resources.valid() {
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
			case "/config":
				out := agentConfig{q.Agents[p.Name], q.updateFor(p.Node)}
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
			}
			wait := min(time.Duration(p.WaitMS)*time.Millisecond, maxWait)
			deadline := now.Add(wait)
			if wait > 0 {
				http.NewResponseController(w).SetWriteDeadline(deadline.Add(15 * time.Second))
			}
			for {
				var jobs []Job
				jobs, err = q.poll(p, now, h)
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
		} else {
			t := tenant()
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
				case perms.may(permTasksView) && a.Action == "detail":
					out, err = q.action(a, now)
				case !t.can(accessCompute):
					err = errNoPerm
				case a.Action == "purge":
					out, err = q.purgeOwned(t.ID)
				case strings.HasPrefix(a.Action, "schedule"):
					out, err = q.scheduleAction(a, t, now)
				case a.Action != "detail" && a.Action != "cancel" && a.Action != "priority" && a.Action != "repeat" && a.Action != "repeat-failed" && a.Action != "delete":
					err = bad("Только для администратора")
				case !q.owns(t, a.ID):
					err = bad("Задача не найдена")
				case a.Action == "repeat" || a.Action == "repeat-failed":
					j, _ := q.find(a.ID)
					r := request{Task: j.Task}
					if j.Plan != nil {
						r.Mode, r.Plan = "distributed", *j.Plan
					}
					if err = q.checkTask(t, &r, now); err == nil {
						out, err = q.action(a, now)
					}
				default:
					out, err = q.action(a, now)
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
				text := q.output(j)
				if text == "" && j.Pi != 0 {
					text = fmt.Sprintf("%.15f", j.Pi)
				}
				if text == "" && j.Error != "" {
					text = j.Error
				}
				q.Unlock()
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.Header().Set("Content-Disposition", `attachment; filename="orbita-`+j.ID+`.txt"`)
				io.WriteString(w, text)
				return
			default:
				q.Unlock()
				http.NotFound(w, r)
				return
			}
		}
		q.Unlock()
		if path == "/action" && err == nil && a.Action != "detail" && a.Action != "audit" {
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
	})
}

// serveModule streams a leased task's WASI module. Called with q locked.
func (q *queue) serveModule(w http.ResponseWriter, r *http.Request, p Poll, key string) {
	mod := ""
	if n := q.nodes[p.Session]; n.Key == key && n.Name == p.Name {
		id := r.URL.Query().Get("id")
		if j, ok := q.find(id); ok && (j.Kind == "wasm" || j.Kind == "program" || j.Kind == "build") && q.leases[id].Owner == p.Session {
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
		data, err := io.ReadAll(io.LimitReader(rd, maxCode+1))
		writeReply(w, data, err) // JSON with base64 for agents before 1.3
		return
	}
	http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Minute))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", fmt.Sprint(size))
	io.Copy(w, rd)
}

// panelView is the last state sent to panels of one viewer.
type panelView struct {
	body    []byte
	changed chan struct{}
	at      time.Time
	cost    time.Duration
}

// snapshot returns the state for a viewer as JSON. Panels opened by the same
// viewer share it, so ten open tabs cost as much as one.
func (q *queue) snapshot(user string) ([]byte, chan struct{}, time.Duration) {
	q.Lock()
	now := time.Now()
	q.expire(now)
	q.deadlines(now)
	if v, ok := q.views[user]; ok && v.changed == q.changed && now.Sub(v.at) < 1500*time.Millisecond {
		q.Unlock()
		return v.body, v.changed, v.cost
	}
	var state any
	if user == "" {
		state = q.status()
	} else if t := q.boss(user); t != nil {
		state = q.bossStatus(t)
	} else if t := q.tenant(user); t != nil {
		state = q.tenantStatus(t)
	}
	changed := q.changed
	q.Unlock()
	if state == nil {
		return nil, nil, 0
	}
	b, err := json.Marshal(state)
	if err != nil {
		return nil, nil, 0
	}
	cost := time.Since(now)
	q.Lock()
	if q.views == nil {
		q.views = map[string]panelView{}
	}
	q.views[user] = panelView{b, changed, now, cost}
	q.Unlock()
	return b, changed, cost
}

// events streams status snapshots as server-sent events. Fetch with the
// Authorization header. It works through Caddy without buffering.
func (q *queue) events(w http.ResponseWriter, r *http.Request, user string) {
	rc := http.NewResponseController(w)
	rc.SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		b, changed, cost := q.snapshot(user)
		if b == nil {
			return // the account was deleted
		}
		rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil || rc.Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-changed:
			// Coalesce bursts, e.g. many parts finishing at once.
			select {
			case <-r.Context().Done():
				return
			case <-time.After(max(250*time.Millisecond, min(10*cost, 5*time.Second))):
			}
		case <-tick.C:
		}
	}
}

func writeReply(w http.ResponseWriter, out any, err error) {
	if err != nil {
		if _, ok := err.(bad); ok {
			http.Error(w, err.Error(), 400)
		} else {
			log.Print(err)
			http.Error(w, "Ошибка хранилища", 500)
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}
