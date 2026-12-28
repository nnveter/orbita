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
	Rules    *deviceRules   `json:",omitempty"`
	Cron     string         `json:",omitempty"`
	scheduleOptions
	// RequestID makes a repeated submission return the first answer.
	RequestID string `json:",omitempty"`
	// WholeSeries applies an action to every task submitted together.
	WholeSeries bool `json:",omitempty"`
	// HasBinary stands for the program in a check, which does not send it.
	HasBinary bool `json:",omitempty"`
	Force     bool `json:",omitempty"`
	// Brief asks for a large group in pieces, with the parts From..To whole
	// (parts.go).
	Brief    bool `json:",omitempty"`
	From, To int  `json:",omitempty"`
	Plan
	Task
	ID, Action string
	Binary     []byte
	Batch      []string
	Split      bool
	// Reuse takes the code of an earlier task instead of a new upload.
	Reuse string `json:",omitempty"`
	// Redo names parts of a group to run again in their places.
	Redo []string `json:",omitempty"`
	// AttachIDs are files and folders of the storage to place next to runs.
	AttachIDs []string `json:",omitempty"`
	// StreamIDs are files the program reads in ranges.
	StreamIDs []string `json:",omitempty"`
	sources   []*source
	lostMesh  bool // "repeat" by Main itself, spends one retry
	dry       bool // only check: nothing is stored
	// extend adds to the state that is saved together with the new tasks.
	extend  func(*database, []Job) error
	collect *[]Job // receives the new tasks and their parts
	// also adds to the same save, after the schedule.
	also func(*database, []string) error
	// What only Main itself may ask for.
	approved  bool // the code was approved for this user
	useModule string
	vars      []map[string]string // named values of the runs
	columns   []string
	sum       string // of the launch, for RequestID
	seriesMax int    // separate tasks at once
	only      int    // from 1: just this run of many
	doc       string
	origin    string
	lineage   []string
	parts     []partPlan // of a manifest
	eachPart  partEach   // of a part that names none
	variants  []manifestVariant
	// partsAtOnce bounds the parts of a manifest that run together, 0: all.
	partsAtOnce int
	manifest    string // where the parts are described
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
	if a.useModule != "" {
		if t.Module = a.useModule; !q.hasModule(t.Module) {
			return nil, badAt("Binary", "Программа больше не хранится. Приложите файл заново")
		}
	}
	reused := a.useModule != "" || (t.Kind == "wasm" || t.Kind == "program") && len(a.Binary) == 0 && a.Reuse != ""
	if a.useModule != "" {
		if t.Kind == "program" && t.Command == "" && t.Entry == "" && !runnable(t.File) {
			return nil, badAt("Command", "Укажите команду запуска, например: python main.py")
		}
	} else if reused {
		old, ok := q.find(a.Reuse)
		if !ok || old.Kind != t.Kind || old.Module == "" || t.Owner != "" && old.Owner != t.Owner {
			return nil, bad("Задача, код которой используется, не найдена. Приложите файл заново")
		}
		if !q.hasModule(old.Module) {
			return nil, bad("Код прежней задачи больше не хранится. Приложите файл заново")
		}
		if q.sourceHidden(old, t.Owner) {
			return nil, bad("Код этой задачи доступен только для запуска через шаблон")
		}
		t.Module, t.File = old.Module, old.File
	} else if t.Kind == "wasm" {
		if a.dry && a.HasBinary {
			a.Binary = []byte("\x00asm\x01\x00\x00\x00")
		}
		if len(a.Binary) < 8 || len(a.Binary) > maxInline || string(a.Binary[:4]) != "\x00asm" {
			return nil, bad("Требуется файл .wasm")
		}
		t.Module = digest(a.Binary)
	}
	if t.Kind == "program" && !reused {
		if a.dry && a.HasBinary {
			a.Binary = []byte{0}
		}
		if len(a.Binary) == 0 || len(a.Binary) > maxInline {
			return nil, badAt("Binary", "Загрузите программу или zip-архив проекта; больше 32 МиБ передаются частями: через панель, SDK или cluster run")
		}
		t.File = cleanFile(t.File)
		if t.Command == "" && t.Entry == "" && !runnable(t.File) {
			return nil, badAt("Command", "Укажите команду запуска, например: python main.py")
		}
		t.Module = digest(a.Binary)
	}
	if t.Kind != "program" && len(t.Variants) > 0 && len(a.Binary) > 0 {
		t.Module = digest(a.Binary) // the code for other systems
	}
	if a.Mode != "" && a.Mode != "auto" && a.Mode != "single" && a.Mode != "distributed" && a.Mode != "parallel" {
		return nil, bad("Неизвестный режим")
	}
	if t.Blob != "" || t.Slice != nil {
		return nil, bad("Кусок файла задаётся только через файл хранилища")
	}
	if q.readOnly(t.Owner, t.OutputDir) && t.OutputDir != "" || slices.ContainsFunc(t.Mounts, func(m MountSpec) bool { return m.Write && q.readOnly(t.Owner, m.Folder) }) {
		return nil, bad("Папка подключена из S3 только для чтения. Выберите для результатов другую папку")
	}
	// Only Main resolves files: a client names them in AttachIDs.
	t.Attach = nil
	if len(a.AttachIDs) > 0 {
		if t.Kind != "program" && t.Kind != "image" && t.Kind != "local" {
			return nil, bad("Файлы можно приложить к программе, контейнеру или программе устройства")
		}
		var err error
		if t.Attach, err = q.attachmentsAt(a.AttachIDs, t.Owner, t.Chain != ""); err != nil {
			return nil, err
		}
	}
	if len(a.StreamIDs) > 0 {
		if t.Kind != "program" && t.Kind != "image" && t.Kind != "local" {
			return nil, bad("Потоковое чтение файлов есть у программ, контейнеров и программ устройств")
		}
		list, err := q.attachmentsAt(a.StreamIDs, t.Owner, t.Chain != "")
		if err != nil {
			return nil, err
		}
		for _, x := range list {
			if t.Chain == "" && slices.ContainsFunc(t.Attach, func(y Attachment) bool { return y.Name == x.Name }) {
				return nil, bad("Имена приложенных файлов совпадают: " + x.Name)
			}
			x.Stream = true
			t.Attach = append(t.Attach, x)
		}
		if t.Chain != "" {
			t.Attach = q.apart(t.Attach)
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
		return nil, t.explain()
	}
	if len(a.Batch) == 0 {
		a.Batch = []string{t.Input}
	}
	if err := q.roomFor(len(a.Batch)); err != nil {
		return nil, err
	}
	db := q.database
	series := ""
	if len(a.Batch) > 1 {
		series = rand.Text()
	}
	for i, data := range a.Batch {
		a.assignInput(&t, i, data)
		j := Job{Task: t, ID: rand.Text(), Created: now.Unix(), State: "pending", Doc: a.doc, Origin: a.origin, Lineage: a.lineage}
		if i < len(a.vars) {
			j.Vars, j.Env = a.vars[i], withVars(t.Env, a.vars[i])
		}
		if len(a.Batch) > 1 {
			j.Name = fmt.Sprintf("%s #%d", a.Name, i+1)
			j.Series, j.Variant, j.SeriesMax = series, i+1, a.seriesMax
		}
		db.Jobs = append(db.Jobs, j)
	}
	keep := len(a.Binary) > 0 && (t.Kind == "wasm" || t.Kind == "program" || len(t.Variants) > 0)
	last := db.Jobs[len(db.Jobs)-1]
	return last, q.saveNew(&db, &a, keep)
}

// saveNew saves new tasks together with everything that belongs to them, or
// nothing at all. Called with q locked.
func (q *queue) saveNew(db *database, a *request, keep bool) error {
	made := db.Jobs[len(q.Jobs):]
	if a.extend != nil {
		if err := a.extend(db, made); err != nil {
			return err
		}
	}
	if a.collect != nil {
		*a.collect = made
	}
	if a.dry {
		return nil
	}
	if keep {
		if err := q.keepModule(a.Binary); err != nil {
			return err
		}
	}
	return q.save(*db)
}
func (q *queue) action(a request, now time.Time) (any, error) {
	db := q.database
	switch a.Action {
	case "audit":
		return q.readAudit(300), nil
	case "schedule", "schedule-preview", "schedule-update", "schedule-run", "schedule-pause", "schedule-resume", "schedule-delete":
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
	case "trust", "untrust":
		if !safeName.MatchString(a.Name) {
			return nil, bad("Некорректное имя устройства")
		}
		if a.Action == "untrust" && q.Agents[a.Name].Gateway != "" {
			return nil, bad("Устройство служит шлюзом и видит запросы посетителей. Сначала отключите на нём шлюз")
		}
		db.Agents = maps.Clone(q.Agents)
		if db.Agents == nil {
			db.Agents = map[string]AgentSettings{}
		}
		set := db.Agents[a.Name]
		set.Trusted = a.Action == "trust"
		db.Agents[a.Name] = set
		if err := q.save(db); err != nil {
			return nil, err
		}
		q.placeServices(now) // copies with secrets leave a device that lost trust
		return true, nil
	case "device-rules", "bench":
		if !safeName.MatchString(a.Name) {
			return nil, bad("Некорректное имя устройства")
		}
		db.Agents = maps.Clone(q.Agents)
		if db.Agents == nil {
			db.Agents = map[string]AgentSettings{}
		}
		set := db.Agents[a.Name]
		if a.Action == "bench" {
			set.Bench++
			set.Rev, set.Updated = set.Rev+1, now.Unix()
		} else {
			if a.Rules != nil {
				if err := a.Rules.check(); err != nil {
					return nil, err
				}
			}
			set.Rules = a.Rules
			delete(q.restUntil, a.Name)
		}
		db.Agents[a.Name] = set
		return set, q.save(db)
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
		next := AgentSettings{Rev: old.Rev + 1, Updated: now.Unix(), Profiles: old.Profiles, Machine: old.Machine, Labels: old.Labels, Drain: old.Drain, Maintenance: old.Maintenance, MaintenanceUntil: old.MaintenanceUntil, Gateway: old.Gateway, GatewayForce: old.GatewayForce, Trusted: old.Trusted, Site: old.Site, Rules: old.Rules, Bench: old.Bench}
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
	case "revoke-check":
		// Files only these devices keep, to warn before they are let go.
		return q.revokeStake(a.Name, a.Input), nil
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
			db.forgetTrust(a.Name)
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
	switch a.Action {
	case "repeat", "repeat-failed", "redo", "continue":
		if j, ok := q.find(a.ID); ok && !a.lostMesh {
			if err := q.pluginRepeat(j); err != nil {
				return nil, err
			}
		}
	}
	if a.Action == "why" {
		if j, ok := q.find(a.ID); ok && j.Parent == "" {
			return q.whyWaits(j, now), nil
		}
	}
	if i := q.position(a.ID); i >= 0 && q.Jobs[i].Parent == "" {
		j := q.Jobs[i]
		if j.Plan != nil {
			return q.changeGroup(j, a, now)
		}
		switch a.Action {
		case "detail": // reads only
		case "priority", "hold", "release":
			db = q.edit()
		default:
			db.Jobs = slices.Clone(q.Jobs)
		}
		switch a.Action {
		case "detail":
			j.Output = q.output(j)
			if j.State == "pending" && j.Output == "" {
				if j.Output, _ = q.liveLog("job-" + j.ID); j.Output == "" {
					j.Output = q.runText(j.ID)
				}
			}
			j.Doc = ""
			out := runningJob{Job: j}
			if l, ok := q.leases[j.ID]; ok {
				if n, ok := q.nodes[l.Owner]; ok {
					out.State, out.Worker, out.Started, out.Running = "running", n.Name, l.Started.Unix(), 1
				}
				if x, ok := q.live[j.ID]; ok {
					out.Live = &liveView{x.Progress, x.Step, x.Message, x.Metrics}
				}
			}
			return out, nil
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
			db.touch(i).Priority = a.Priority
		case "repeat":
			made, err := q.cloneRuns(&db, q.runsOf(j, a.WholeSeries), now)
			if err != nil {
				return nil, err
			}
			if err := q.save(db); err != nil || !a.WholeSeries {
				return true, err
			}
			return made[0], nil
		case "continue":
			// A new task that goes on from the last checkpoint of this one.
			if j.State == "pending" || j.Checkpoint == nil {
				return nil, bad("Продолжить можно завершённую задачу с контрольной точкой")
			}
			made, err := q.cloneRuns(&db, []Job{j}, now)
			if err != nil {
				return nil, err
			}
			db.Jobs[len(db.Jobs)-1].Checkpoint = j.Checkpoint
			return made[0], q.save(db)
		case "hold", "release":
			if j.State != "pending" {
				return nil, bad("Задача уже завершена")
			}
			db.touch(i).Held = a.Action == "hold"
		case "delete":
			if j.State == "pending" {
				return nil, bad("Сначала отмените задачу")
			}
			if err := q.removable(j.ID); err != nil {
				return nil, err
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
			q.removeRunLogs(j.ID)
			q.dropCheckpoints([]Job{j})
			q.removeUnusedModule(j.Module)
			q.removeInput(j.Stream)
		}
		return true, nil
	}
	return nil, bad("Задача не найдена")
}
func (q *queue) removeUnusedModule(module string) {
	if module != "" && !slices.ContainsFunc(q.Jobs, func(other Job) bool { return module == other.Module }) &&
		!slices.ContainsFunc(q.Services, func(s Service) bool { return module == s.Module }) && !q.moduleInUse(module) {
		if err := os.Remove(q.module(module)); err != nil {
			log.Print(err)
		}
	}
}

// purge deletes every finished task with its parts and files.
func (q *queue) purge() (any, error) {
	finished, kept := map[string]bool{}, q.neededRuns()
	for at := range q.Jobs {
		j := &q.Jobs[at]
		if j.Parent == "" && j.State != "pending" && !kept[j.ID] {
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
	for at := range q.Jobs {
		j := &q.Jobs[at]
		if finished[j.ID] || finished[j.Parent] {
			removed = append(removed, *j)
		} else {
			db.Jobs = append(db.Jobs, *j)
		}
	}
	if err := q.save(db); err != nil {
		return nil, err
	}
	modules := map[string]bool{}
	q.dropCheckpoints(removed)
	for _, j := range removed {
		delete(q.leases, j.ID)
		modules[j.Module] = true
	}
	q.removeInputs(removed)
	q.removeRunFiles(removed)
	for m := range modules {
		q.removeUnusedModule(m)
	}
	return len(finished), nil
}
