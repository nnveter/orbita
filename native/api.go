package main

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"fmt"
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
	Plan
	Task
	ID, Action string
	Binary     []byte
	Batch      []string
	Split      bool
	sources    []*source
}

func (q *queue) module(id string) string { return q.file + "." + id + ".wasm" }
func (q *queue) submit(a request, now time.Time) (any, error) {
	t := a.Task
	if t.Kind == "" {
		t.Kind = "pi"
	}
	if t.Timeout == 0 {
		t.Timeout = 300
	}
	if t.Kind == "wasm" {
		if len(a.Binary) < 8 || len(a.Binary) > maxModule || string(a.Binary[:4]) != "\x00asm" {
			return nil, bad("Нужен файл .wasm до 8 МиБ")
		}
		t.Module = digest(a.Binary)
	}
	if a.Mode != "" && a.Mode != "auto" && a.Mode != "single" && a.Mode != "distributed" && a.Mode != "parallel" {
		return nil, bad("Неизвестный режим")
	}
	distributed := a.Mode == "distributed" || a.Mode == "auto" && (len(a.Batch) > 1 || t.Kind == "pi" && t.CPU >= 2 && t.MiB >= 256 && !q.canRunWhole(t))
	if distributed {
		a.Task = t
		return q.submitGroup(a, now)
	}
	if len(a.Batch) > 1 && len(a.Name) > 152 {
		return nil, bad("Сократите название группы")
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
	if len(a.Batch) > 100 || len(q.Jobs)+len(a.Batch) > 2000 {
		return nil, bad("До 100 задач за раз и 2000 в истории. Удалите старые результаты.")
	}
	db := q.database
	for i, data := range a.Batch {
		a.assignInput(&t, i, data)
		if len(a.Batch) > 1 {
			t.Name = fmt.Sprintf("%s #%d", a.Name, i+1)
		}
		db.Jobs = append(db.Jobs, Job{Task: t, ID: rand.Text(), Created: now.Unix(), State: "pending"})
	}
	if t.Kind == "wasm" {
		if err := atomicWrite(q.module(t.Module), a.Binary); err != nil {
			return nil, err
		}
	}
	return db.Jobs[len(db.Jobs)-1], q.save(db)
}
func (q *queue) action(a request, now time.Time) (any, error) {
	db := q.database
	switch a.Action {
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
					delete(q.nodes, session)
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
		case "repeat":
			if len(db.Jobs) >= 2000 {
				return nil, bad("Удалите старые результаты")
			}
			db.Jobs = append(db.Jobs, Job{Task: j.Task, ID: rand.Text(), Created: now.Unix(), State: "pending"})
		case "delete":
			if j.State == "pending" {
				return nil, bad("Сначала отмените задачу")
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
			q.removeUnusedModule(j.Module)
			q.removeInput(j.Stream)
		}
		return true, nil
	}
	return nil, bad("Задача не найдена")
}
func (q *queue) removeUnusedModule(module string) {
	if module != "" && !slices.ContainsFunc(q.Jobs, func(other Job) bool { return module == other.Module }) {
		if err := os.Remove(q.module(module)); err != nil {
			log.Print(err)
		}
	}
}
func (q *queue) api(admin, worker string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		path := r.URL.Path
		if r.Method == "GET" {
			mime := map[string]string{"/": "text/html; charset=utf-8", "/app.js": "text/javascript; charset=utf-8", "/style.css": "text/css; charset=utf-8", "/latin.woff2": "font/woff2", "/cyrillic.woff2": "font/woff2", "/art.js": "text/javascript; charset=utf-8"}[path]
			if mime == "" {
				http.NotFound(w, r)
				return
			}
			if path == "/" {
				path = "/index.html"
			}
			b, _ := assets.ReadFile("web" + path)
			w.Header().Set("Content-Type", mime)
			w.Write(b)
			return
		}
		isWorker := path == "/poll" || path == "/module" || path == "/input"
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || r.Method != "POST" || len(key) > 256 || (!isWorker && subtle.ConstantTimeCompare([]byte(key), []byte(admin)) != 1) {
			http.Error(w, "Неверный ключ", 401)
			return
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
			out, e := q.submit(a, now)
			committed = e == nil
			q.Unlock()
			writeReply(w, out, e)
			return
		}
		if path != "/status" && json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(input) != nil {
			http.Error(w, "Некорректный запрос", 400)
			return
		}
		q.Lock()
		now := time.Now()
		q.expire(now)
		var out any
		var err error
		if isWorker {
			h := digest([]byte(key))
			correct := q.Keys[p.Name] == h || (worker != "" && q.Keys[p.Name] == "" && subtle.ConstantTimeCompare([]byte(key), []byte(worker)) == 1)
			if !correct {
				q.Unlock()
				http.Error(w, "Неверный ключ устройства", 401)
				return
			}
			if !safeName.MatchString(p.Name) || len(p.Session) < 16 || len(p.Session) > 80 || len(p.Profiles) > 64 || len(p.GPU) > 256 || len(p.OS) > 32 || !p.Resources.valid() {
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
			if path == "/input" {
				q.serveInput(w, r, p, h)
				return
			}
			if path == "/poll" {
				out, err = q.poll(p, now, h)
			} else {
				err = bad("Нет активного задания")
				session := q.nodes[p.Session]
				if session.Key == h && session.Name == p.Name {
					id := r.URL.Query().Get("id")
					for _, j := range q.Jobs {
						if j.ID == id && j.Kind == "wasm" && q.leases[id].Owner == p.Session {
							out, err = os.ReadFile(q.module(j.Module))
							break
						}
					}
				}
			}
		} else {
			switch path {
			case "/status":
				out = q.status()
			case "/action":
				out, err = q.action(a, now)
			default:
				q.Unlock()
				http.NotFound(w, r)
				return
			}
		}
		q.Unlock()
		writeReply(w, out, err)
	})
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
