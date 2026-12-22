package main

// GA4GH Task Execution Service (TES) 1.1: a standard REST API for running
// containerised tasks, used by workflow engines such as Nextflow,
// Snakemake, Cromwell and Funnel clients. A TES task becomes an "image" task
// of the cluster; its standard output is returned in the task logs and its
// output files are kept in the cluster storage.

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

type tesInput struct {
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	URL         string `json:"url,omitempty"`
	Path        string `json:"path"`
	Type        string `json:"type,omitempty"`
	Content     string `json:"content,omitempty"`
}

type tesExecutor struct {
	Image       string            `json:"image"`
	Command     []string          `json:"command"`
	Workdir     string            `json:"workdir,omitempty"`
	Stdin       string            `json:"stdin,omitempty"`
	Stdout      string            `json:"stdout,omitempty"`
	Stderr      string            `json:"stderr,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	IgnoreError bool              `json:"ignore_error,omitempty"`
}

type tesResources struct {
	CPUCores    int      `json:"cpu_cores,omitempty"`
	Preemptible bool     `json:"preemptible,omitempty"`
	RAMGB       float64  `json:"ram_gb,omitempty"`
	DiskGB      float64  `json:"disk_gb,omitempty"`
	Zones       []string `json:"zones,omitempty"`
}

type tesExecutorLog struct {
	StartTime string `json:"start_time,omitempty"`
	EndTime   string `json:"end_time,omitempty"`
	Stdout    string `json:"stdout,omitempty"`
	Stderr    string `json:"stderr,omitempty"`
	ExitCode  int    `json:"exit_code"`
}

type tesTaskLog struct {
	Logs       []tesExecutorLog  `json:"logs"`
	Metadata   map[string]string `json:"metadata,omitempty"`
	StartTime  string            `json:"start_time,omitempty"`
	EndTime    string            `json:"end_time,omitempty"`
	Outputs    []any             `json:"outputs"`
	SystemLogs []string          `json:"system_logs,omitempty"`
}

type tesTask struct {
	ID           string            `json:"id,omitempty"`
	State        string            `json:"state,omitempty"`
	Name         string            `json:"name,omitempty"`
	Description  string            `json:"description,omitempty"`
	Inputs       []tesInput        `json:"inputs,omitempty"`
	Outputs      []json.RawMessage `json:"outputs,omitempty"`
	Resources    *tesResources     `json:"resources,omitempty"`
	Executors    []tesExecutor     `json:"executors,omitempty"`
	Volumes      []string          `json:"volumes,omitempty"`
	Tags         map[string]string `json:"tags,omitempty"`
	Logs         []tesTaskLog      `json:"logs,omitempty"`
	CreationTime string            `json:"creation_time,omitempty"`
}

func tesError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]any{"msg": msg, "status_code": code})
}

var exitStatus = regexp.MustCompile(`exit status (\d+)`)

// tesView turns a cluster task into a TES task of the requested view.
// Called with q locked.
func (q *queue) tesView(j Job, view string) tesTask {
	state := map[string]string{"done": "COMPLETE", "failed": "EXECUTOR_ERROR", "cancelled": "CANCELED"}[j.State]
	l, leased := q.leases[j.ID]
	if j.State == "pending" {
		state = "QUEUED"
		if leased && l.Owner != "" {
			state = "RUNNING"
		}
	}
	t := tesTask{ID: j.ID, State: state}
	if view == "MINIMAL" {
		return t
	}
	t.Name = j.Name
	t.CreationTime = time.Unix(j.Created, 0).UTC().Format(time.RFC3339)
	t.Resources = &tesResources{CPUCores: j.CPU, RAMGB: math.Round(float64(j.MiB)/1024*100) / 100, DiskGB: math.Round(float64(j.DiskMiB)/1024*100) / 100}
	t.Executors = []tesExecutor{{Image: j.Image, Command: j.Args, Workdir: j.Workdir, Env: j.Env}}
	for _, f := range j.Files {
		in := tesInput{Path: f.Path, URL: f.URL, Type: "FILE"}
		if view == "FULL" {
			in.Content = f.Content
		}
		t.Inputs = append(t.Inputs, in)
	}
	if j.State != "pending" || leased {
		log := tesExecutorLog{}
		if leased {
			log.StartTime = l.Started.UTC().Format(time.RFC3339)
		}
		if j.Finished > 0 {
			log.EndTime = time.Unix(j.Finished, 0).UTC().Format(time.RFC3339)
			if log.StartTime == "" && j.DurationMS > 0 {
				log.StartTime = time.UnixMilli(j.Finished*1000 - j.DurationMS).UTC().Format(time.RFC3339)
			}
		}
		if j.State == "failed" {
			log.ExitCode = 1
			if m := exitStatus.FindStringSubmatch(j.Error); m != nil {
				log.ExitCode, _ = strconv.Atoi(m[1])
			}
		}
		if view == "FULL" {
			log.Stdout = q.output(j)
			if j.State == "pending" {
				log.Stdout, _ = q.liveLog("job-" + j.ID)
			}
			log.Stderr = j.Error
		}
		outs := []any{}
		for _, o := range j.Outputs {
			outs = append(outs, map[string]any{"url": "orbita://storage/" + o.File, "path": outputInBox + "/" + o.Name, "size_bytes": strconv.FormatInt(o.Size, 10)})
		}
		tl := tesTaskLog{Logs: []tesExecutorLog{log}, Outputs: outs, StartTime: log.StartTime, EndTime: log.EndTime}
		if j.Worker != "" {
			tl.Metadata = map[string]string{"device": j.Worker}
		}
		t.Logs = []tesTaskLog{tl}
	}
	return t
}

// tesAPI serves /ga4gh/tes/v1/ for the administrator and users with
// computation.
func (q *queue) tesAPI(w http.ResponseWriter, r *http.Request, admin string) {
	path := strings.TrimPrefix(r.URL.Path, "/ga4gh/tes/v1")
	if path == "/service-info" && r.Method == "GET" {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"id": "org.orbita.tes", "name": "Орбита", "description": "Распределённые вычисления Орбиты",
			"type":         map[string]string{"group": "org.ga4gh", "artifact": "tes", "version": "1.1.0"},
			"organization": map[string]string{"name": "Orbita", "url": "https://github.com/"},
			"version":      version, "storage": []string{}, "tesResources_backend_parameters": []string{},
		})
		return
	}
	q.Lock()
	who := q.who(r, admin)
	var user *Tenant
	if who.tenant != nil {
		c := *who.tenant
		user = &c
	}
	q.Unlock()
	if !who.admin && (user == nil || user.Suspended || !user.can(accessCompute)) {
		q.deny(r)
		tesError(w, http.StatusUnauthorized, "Неверный ключ или вычисления недоступны")
		return
	}
	view := strings.ToUpper(r.URL.Query().Get("view"))
	if view == "" {
		view = "MINIMAL"
	}
	visible := func(j Job) bool { return j.Parent == "" && j.Kind == "image" && (user == nil || j.Owner == user.ID) }
	switch {
	case path == "/tasks" && r.Method == "POST":
		var t tesTask
		if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&t); err != nil {
			tesError(w, 400, "Некорректный JSON задачи")
			return
		}
		task, err := tesToTask(t)
		if err != nil {
			tesError(w, 400, err.Error())
			return
		}
		if user != nil && privateURL(task.Notify) {
			tesError(w, 400, errPrivateNotify.Error())
			return
		}
		q.Lock()
		now := time.Now()
		a := request{Task: task, Plan: Plan{Mode: "single"}}
		if user != nil {
			err = q.checkTask(user, &a, now)
		}
		if err == nil {
			err = q.checkExtras(&a.Task, user)
		}
		var out any
		if err == nil {
			out, err = q.submit(a, now)
		}
		q.Unlock()
		if err != nil {
			tesError(w, 400, err.Error())
			return
		}
		q.record(r, "submit", out.(Job).ID, task.Name, "TES")
		writeReply(w, map[string]string{"id": out.(Job).ID}, nil)
	case path == "/tasks" && r.Method == "GET":
		prefix := r.URL.Query().Get("name_prefix")
		size, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
		if size <= 0 || size > 2048 {
			size = 256
		}
		token := r.URL.Query().Get("page_token")
		q.Lock()
		jobs := slices.Clone(q.Jobs)
		sort.SliceStable(jobs, func(i, k int) bool { return jobs[i].Created > jobs[k].Created })
		var list []tesTask
		next := ""
		started := token == ""
		for _, j := range jobs {
			if !visible(j) || !strings.HasPrefix(j.Name, prefix) {
				continue
			}
			if !started {
				started = j.ID == token
				continue
			}
			if len(list) == size {
				next = list[len(list)-1].ID
				break
			}
			list = append(list, q.tesView(j, view))
		}
		q.Unlock()
		if list == nil {
			list = []tesTask{}
		}
		writeReply(w, map[string]any{"tasks": list, "next_page_token": next}, nil)
	case strings.HasPrefix(path, "/tasks/"):
		id := strings.TrimPrefix(path, "/tasks/")
		cancel := false
		if base, ok := strings.CutSuffix(id, ":cancel"); ok && r.Method == "POST" {
			id, cancel = base, true
		}
		q.Lock()
		j, ok := q.find(id)
		if !ok || !visible(j) {
			q.Unlock()
			tesError(w, 404, "Задача не найдена")
			return
		}
		if cancel {
			if j.State == "pending" {
				_, err := q.action(request{Action: "cancel", ID: id}, time.Now())
				if err != nil {
					q.Unlock()
					tesError(w, 400, err.Error())
					return
				}
			}
			q.Unlock()
			writeReply(w, map[string]any{}, nil)
			return
		}
		out := q.tesView(j, view)
		q.Unlock()
		writeReply(w, out, nil)
	default:
		tesError(w, 404, "Неизвестный путь TES")
	}
}

// tesToTask maps a TES task to a container task of the cluster.
func tesToTask(t tesTask) (Task, error) {
	if len(t.Executors) != 1 {
		return Task{}, bad("Поддерживается задача с одним исполнителем (executors)")
	}
	if len(t.Volumes) > 0 {
		return Task{}, bad("Тома (volumes) не поддерживаются")
	}
	e := t.Executors[0]
	task := Task{Kind: "image", Name: t.Name, Image: e.Image, Args: e.Command, Workdir: e.Workdir, Env: e.Env, Resources: Resources{1, 1024}, Timeout: 86400}
	if task.Name == "" {
		task.Name = "TES: " + e.Image
	}
	if res := t.Resources; res != nil {
		if res.CPUCores > 0 {
			task.CPU = res.CPUCores
		}
		if res.RAMGB > 0 {
			task.MiB = max(128, int(math.Ceil(res.RAMGB*1024)))
		}
		task.DiskMiB = int(math.Ceil(res.DiskGB * 1024))
	}
	for _, raw := range t.Outputs {
		var o struct {
			Path, URL, Type string
		}
		if json.Unmarshal(raw, &o) != nil || !strings.HasPrefix(o.Path, "/") || strings.Contains(o.Path, "..") || len(task.OutPaths) >= 32 {
			return Task{}, bad("Выходные файлы: до 32 абсолютных путей внутри контейнера")
		}
		task.OutPaths = append(task.OutPaths, o.Path)
	}
	for _, in := range t.Inputs {
		if in.Type == "DIRECTORY" {
			return Task{}, bad("Входные каталоги (type DIRECTORY) не поддерживаются")
		}
		if e.Stdin != "" && in.Path == e.Stdin && in.Content != "" {
			task.Input = in.Content
			continue
		}
		task.Files = append(task.Files, TaskFile{Path: in.Path, Content: in.Content, URL: in.URL})
	}
	if !task.valid() {
		return Task{}, bad(fmt.Sprintf("Проверьте образ, команду, пути входных файлов (абсолютные) и ресурсы: %d CPU, %d МиБ", task.CPU, task.MiB))
	}
	return task, nil
}
