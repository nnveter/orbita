package main

import (
	"crypto/rand"
	"embed"
	"fmt"
	"log"
	"maps"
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
	Force    bool           `json:",omitempty"`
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
	lostMesh  bool // "repeat" by Main itself, spends one retry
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
	case "gateway-device":
		return q.deviceGateway(a.Name, a.Input, a.Force, now)
	case "gateway-check":
		go q.checkGateways(now, a.Name)
		return true, nil
	case "gateway-issue", "gateway-revoke":
		return q.gatewayAction(a, now)
	case "peer-check":
		go q.checkPeers(now, true)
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
		next := AgentSettings{Rev: old.Rev + 1, Updated: now.Unix(), Profiles: old.Profiles, Machine: old.Machine, Labels: old.Labels, Drain: old.Drain, Maintenance: old.Maintenance, MaintenanceUntil: old.MaintenanceUntil, Gateway: old.Gateway, GatewayForce: old.GatewayForce}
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
	case "connect-qr":
		// The link of the page a phone opens to install the app and connect.
		if !strings.Contains(a.Input, "/connect#1.") {
			return nil, bad("Некорректная ссылка подключения")
		}
		svg, err := qrSVG(a.Input)
		if err != nil {
			return nil, bad(err.Error())
		}
		return map[string]string{"QR": svg}, nil
	case "join-issue", "join-revoke":
		return q.joinAction(a, now)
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
			if i := q.joinedBy(a.Name); i >= 0 {
				return nil, bad("Имя занято устройством, подключённым по общему токену «" + q.JoinTokens[i].Name + "»")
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
			q.kick([]string{a.Name}, now)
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
