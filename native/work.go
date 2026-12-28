package main

// The API of descriptions, templates, chains, rules and secrets: POST /work
// with {"Action": …}. The panel, the command line and the SDK use it alike.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type workRequest struct {
	Action string
	ID     string `json:",omitempty"`
	// A description as text (YAML or JSON) or as JSON, or a template.
	Text     string          `json:",omitempty"`
	Spec     json.RawMessage `json:",omitempty"`
	Template string          `json:",omitempty"`
	Version  int             `json:",omitempty"`
	Params   map[string]any  `json:",omitempty"`
	Name     string          `json:",omitempty"`
	// RequestID makes a repeated request harmless.
	RequestID string `json:",omitempty"`
	// Note is what a person adds to a decision.
	Note string `json:",omitempty"`
	// Only is the one stage of a chain to run, on the results of the run
	// From.
	Only      string     `json:",omitempty"`
	From      string     `json:",omitempty"`
	Check     bool       `json:",omitempty"`
	Trial     *trialPick `json:",omitempty"`
	Binary    []byte     `json:",omitempty"`
	HasBinary bool       `json:",omitempty"`
	File      string     `json:",omitempty"`
	// Stage of a chain and a result given by hand.
	Stage  string `json:",omitempty"`
	Output string `json:",omitempty"`
	// Latest: take the newest commit, files and template instead of those
	// of the first run.
	Latest bool `json:",omitempty"`

	Save     *templateRequest `json:",omitempty"`
	Secret   *secretRequest   `json:",omitempty"`
	Rule     *Rule            `json:",omitempty"`
	Life     *LifeRule        `json:",omitempty"`
	Sync     *SyncRule        `json:",omitempty"`
	Schedule *workSchedule    `json:",omitempty"`
	Repo     string           `json:",omitempty"`
	Token    string           `json:",omitempty"`
	Other    int              `json:",omitempty"`
	Format   string           `json:",omitempty"`
	Plugin   *pluginRequest   `json:",omitempty"`
	GitHub   *gitRequest      `json:",omitempty"`
	// session of the panel the request came with, never read from it.
	session string
	lang    string // of the one who asks
	workMore
}

// workMore are the fields of history and experiments (experiments.go).
type workMore struct {
	Project string   `json:",omitempty"`
	IDs     []string `json:",omitempty"`
	Metric  string   `json:",omitempty"`
	Goal    string   `json:",omitempty"`
	Part    int      `json:",omitempty"`
	Attempt int      `json:",omitempty"`
	Level   string   `json:",omitempty"`
	Query   string   `json:",omitempty"`
	Offset  int64    `json:",omitempty"`
	// Parts of a stage to run again, by ID or number.
	Parts []string `json:",omitempty"`
}

// workSchedule repeats a template or a description.
type workSchedule struct {
	Launch
	Cron string
	scheduleOptions
}

// started is the answer to a launch.
type started struct {
	*Submitted `json:",omitempty"`
	Chain      string    `json:",omitempty"`
	Schedule   *Schedule `json:",omitempty"`
	Repeated   bool      `json:",omitempty"`
}

// begin starts resolved work: it fetches what the network has, checks rights
// and limits, and saves the work together with whatever also adds. Called
// without the lock.
func (q *queue) begin(l *launch, also func(*database, []string) error) (started, error) {
	var out started
	if l.owner != "" {
		addresses := []string{l.spec.Notify}
		if l.spec.Task != nil {
			addresses = append(addresses, l.spec.Task.Result.Notify)
		}
		for _, s := range l.spec.Stages {
			if s.Task != nil {
				addresses = append(addresses, s.Task.Result.Notify)
			}
			if s.Confirm != nil {
				addresses = append(addresses, s.Confirm.Notify)
			}
		}
		for _, a := range addresses {
			if a != "" && !hasPlaceholder(a) {
				if err := validNotify(a, false); err != nil {
					return out, err
				}
			}
		}
	}
	q.Lock()
	g, token, err := q.gitNeeds(l, l.spec.Task)
	q.Unlock()
	if err != nil {
		return out, err
	}
	if g != nil {
		if l.fetched, err = q.fetchGit(*g, token); err != nil {
			return out, err
		}
	}
	if err := q.readManifest(l); err != nil {
		return out, err
	}
	q.Lock()
	defer q.Unlock()
	now := time.Now()
	q.expire(now)
	who, err := q.runner(l)
	if err != nil {
		return out, err
	}
	if l.spec.Task == nil {
		if m := q.markOf(l.requestID, l.owner, now); m != nil {
			if m.Sum != l.sum {
				return out, errOtherRequest
			}
			out = started{Chain: m.Job, Repeated: true}
			if i := slices.IndexFunc(q.Schedules, func(s Schedule) bool { return s.ID == m.Schedule }); i >= 0 {
				x := q.Schedules[i]
				out.Schedule = &x
			} else if m.Job == "" {
				return out, bad("Расписание этого запроса уже создано и удалено")
			}
			return out, nil
		}
		if s := l.spec.Schedule; s != nil && s.Cron != "" && l.trial == nil {
			sched, err := q.newSchedule(s.Cron, scheduleOptions{s.Zone, s.Overlap, s.Later}, l.owner, nil, now)
			if err != nil {
				return out, err
			}
			x := l.later()
			sched.Launch = &x
			out.Schedule = &sched
			if s.Later {
				db := q.database
				db.Schedules = append(slices.Clone(q.Schedules), sched)
				q.addMark(&db, l, requestMark{Schedule: sched.ID}, now)
				return out, q.save(db)
			}
		}
		var fail error
		c, err := q.newChain(l, func(db *database, ids []string) {
			if out.Schedule != nil {
				out.Schedule.Live = ids
				db.Schedules = append(slices.Clone(q.Schedules), *out.Schedule)
			}
			m := requestMark{Job: ids[0]}
			if out.Schedule != nil {
				m.Schedule = out.Schedule.ID
			}
			q.addMark(db, l, m, now)
			if also != nil {
				fail = also(db, ids)
			}
		}, now)
		if fail != nil {
			err = fail
		}
		out.Chain = c.ID
		return out, err
	}
	r, err := l.request(q, now)
	if err != nil {
		return out, err
	}
	if err := q.checkLaunch(&r, who, now); err != nil {
		return out, err
	}
	r.also, r.sum = also, l.sum
	v, repeated, err := q.submitOnce(r, who, now)
	if err != nil {
		return out, err
	}
	res := v.(Submitted)
	out.Submitted, out.Schedule, out.Repeated = &res, res.Schedule, repeated
	if !repeated {
		q.stats.Submitted++
	}
	return out, nil
}

// readManifest fetches the manifest of a task that has one. Called without
// the lock.
func (q *queue) readManifest(l *launch) error {
	if l.spec.Task == nil || l.spec.Task.Input.Manifest == "" || l.parts != nil {
		return nil
	}
	var err error
	l.parts, err = q.fetchManifest(l.spec.Task.Input.Manifest, l.owner)
	return err
}

// checkLaunch applies rights, quotas and the rules of tasks. Called with q
// locked.
func (q *queue) checkLaunch(r *request, who *Tenant, now time.Time) error {
	if who != nil {
		r.Owner = who.ID // whose files the plugin is checked against
	}
	if err := q.checkPlugin(r); err != nil { // names the programs of parts
		return err
	}
	if r.parts != nil { // it may choose larger parts, so before the limits
		if err := q.checkParts(r, who); err != nil {
			return err
		}
	}
	if who != nil {
		if err := q.checkTask(who, r, now); err != nil {
			return err
		}
	}
	return q.checkExtras(&r.Task, who)
}

// runner is the user a launch belongs to, nil for the administrator.
func (q *queue) runner(l *launch) (*Tenant, error) {
	if l.owner == "" {
		return nil, nil
	}
	who := q.tenantCopy(l.owner)
	if who == nil {
		return nil, bad("Учётная запись не найдена")
	}
	if who.Suspended {
		return nil, bad("Учётная запись приостановлена администратором")
	}
	if l.spec.Task == nil && !who.can(accessCompute) {
		return nil, errNoPerm
	}
	return who, nil
}

// later is the launch as it is stored for a schedule.
func (l *launch) later() Launch {
	x := Launch{Template: l.template, Version: 0, Params: l.params, Name: l.name, Project: l.project}
	if l.template == "" {
		x.Text, x.Modules = l.doc, modulesOf(l.node)
	}
	return x
}

func (q *queue) markOf(key, owner string, now time.Time) *requestMark {
	if key == "" {
		return nil
	}
	for i := range q.Requests {
		if m := &q.Requests[i]; m.Key == key && m.Owner == owner && now.Unix()-m.At <= int64(requestKeep.Seconds()) {
			return m
		}
	}
	return nil
}

func (q *queue) addMark(db *database, l *launch, m requestMark, now time.Time) {
	if l.requestID == "" {
		return
	}
	m.Key, m.Owner, m.Sum, m.At = l.requestID, l.owner, l.sum, now.Unix()
	q.keepMark(db, m, now)
}

// planLaunch explains a launch without starting anything. Called without the
// lock.
func (q *queue) planLaunch(l *launch) taskPlan {
	now := time.Now()
	if err := q.readManifest(l); err != nil {
		return specFailure(l.place(err, "task"))
	}
	q.Lock()
	defer q.Unlock()
	who, err := q.runner(l)
	if err != nil {
		return specFailure(err)
	}
	var next []int64
	if s := l.spec.Schedule; s != nil && s.Cron != "" {
		if next, err = nextRuns(s.Cron, s.Zone, now, 5); err != nil {
			return specFailure(specErrors{{lineOf(l.node, "schedule"), "schedule.cron", err.Error()}})
		}
	}
	if l.spec.Task != nil {
		r, err := l.request(q, now)
		if err == nil {
			err = q.checkLaunch(&r, who, now)
		}
		if err != nil {
			return specFailure(l.place(err, "task"))
		}
		r.Cron = ""
		p := q.planRequest(who, r, nil, now)
		p.Next = next
		for i := range p.Errors {
			p.Errors[i].Field = specField(p.Errors[i].Field, "task")
			p.Errors[i].Line = lineOf(l.node, p.Errors[i].Field)
		}
		if l.spec.Task.Program.Git != nil {
			p.Unknown = append(p.Unknown, "Репозиторий и команда проверяются при запуске: сейчас код не загружался.")
		}
		return p
	}
	// A chain: every stage that does not depend on others' results.
	p := taskPlan{State: "ready", Text: "Цепочка готова к запуску", Devices: []devicePlan{}, Next: next, Runs: len(l.spec.Stages), QueueFree: limits().Queue - len(q.index().pending)}
	run := &ChainRun{Name: l.spec.Name, Owner: l.owner, Author: l.author, Approved: l.approved, Template: l.template, Version: l.version, Params: l.params}
	if b, err := nodeJSON(l.node); err == nil {
		run.Text = string(b)
	}
	for i, s := range l.spec.Stages {
		at := fmt.Sprintf("stages[%d]", i)
		sp := stagePlan{ID: s.ID, Name: s.title(), Kind: s.kind(), State: "ready"}
		text, _ := json.Marshal(stageText(s))
		switch {
		case s.kind() == "template":
			as := l.owner
			if l.approved {
				as = l.author // like ChainRun.runsAs
			}
			if _, _, err := q.templateForRun(s.Template, l.stageVersion(s), as); err != nil {
				sp.State, sp.Text = "invalid", err.Error()
				p.Errors = append(p.Errors, planError{Field: at + ".template", Text: "Этап «" + s.title() + "»: " + err.Error(), Line: lineOf(l.node, at)})
			} else if strings.Contains(string(text), "${{") {
				sp.Text = "зависит от предыдущих этапов"
			}
		case s.Task != nil && strings.Contains(string(text), "${{"):
			sp.State, sp.Text = "later", "ресурсы проверятся, когда завершатся предыдущие этапы"
		case s.Task != nil:
			x := *l
			x.stage, x.chain = s.ID, "check"
			r, err := x.taskRequest(q, *s.Task, at+".task", l.node, now)
			if err == nil {
				err = q.checkLaunch(&r, who, now)
			}
			if err != nil {
				f := specFailure(l.place(err, at+".task"))
				sp.State, sp.Text = "invalid", err.Error()
				p.Errors = append(p.Errors, f.Errors...)
				break
			}
			r.Cron = ""
			sub := q.planRequest(who, r, nil, now)
			sp.State, sp.Text, sp.Runs = sub.State, sub.Text, sub.Runs
			for _, e := range sub.Errors {
				e.Field = specField(e.Field, at+".task")
				p.Errors = append(p.Errors, e)
			}
			if sub.State == "none" {
				p.State, p.Text = "none", "Для этапа «"+s.title()+"» нет подходящих устройств"
			}
			for _, d := range sub.Devices {
				if !slices.ContainsFunc(p.Devices, func(x devicePlan) bool { return x.Name == d.Name }) {
					p.Devices = append(p.Devices, d)
				}
			}
		}
		p.Stages = append(p.Stages, sp)
	}
	if len(p.Errors) > 0 {
		p.State, p.Text = "invalid", p.Errors[0].Text
	}
	p.Unknown = append(p.Unknown, "Этапы, которые читают результаты других этапов, проверяются перед своим запуском.")
	return p
}

type stagePlan struct {
	ID, Name, Kind, State string
	Text                  string `json:",omitempty"`
	Runs                  int    `json:",omitempty"`
}

// place gives a mistake of a submission its field in the description.
func (l *launch) place(err error, at string) error {
	var f fieldError
	if errors.As(err, &f) {
		field := specField(f.Field, at)
		return specErrors{{lineOf(l.node, field), field, f.Text}}
	}
	return err
}

// specFields maps parameters of a submission to fields of a description.
var specFields = map[string]string{"CPU": "resources.cpu", "MiB": "resources.memory_mib", "Name": "name", "Timeout": "resources.timeout", "Packages": "environment.packages",
	"Retries": "control.retries", "Priority": "control.priority", "DiskMiB": "resources.disk_mib", "GPUMiB": "resources.gpu", "Image": "program.image", "Profile": "program.profile",
	"Pattern": "program.search", "Steps": "program.pi", "After": "control.after", "Command": "program.command", "Binary": "program.file", "Tools": "environment.tools", "Secrets": "environment.secrets", "Mounts": "environment.mounts",
	"Cron": "schedule.cron", "Zone": "schedule.zone", "Overlap": "schedule.overlap"}

func specField(f, at string) string {
	if x := specFields[f]; x != "" {
		if strings.HasPrefix(x, "schedule.") {
			return x
		}
		return at + "." + x
	}
	if strings.HasPrefix(f, "program.") {
		return at + "." + f
	}
	return f
}

func specFailure(err error) taskPlan {
	var list specErrors
	if errors.As(err, &list) {
		p := taskPlan{State: "invalid", Text: list[0].Text, Devices: []devicePlan{}}
		for _, e := range list {
			p.Errors = append(p.Errors, planError{Field: e.Field, Text: e.Text, Line: e.Line})
		}
		return p
	}
	return planFailure(err)
}

func (q *queue) resolveLaunch(r workRequest, owner string) (*launch, error) {
	return q.resolveLaunchWith(r, owner, nil)
}

/* HTTP */

// workAPI serves POST /work.
func (s *server) workAPI(w http.ResponseWriter, r *http.Request) {
	q := s.queue
	if id, ok := isRuleHook(r); ok {
		q.ruleHook(w, r, id)
		return
	}
	if r.Method != "POST" || r.URL.Path != "/work" && r.URL.Path != "/work/program" {
		http.NotFound(w, r)
		return
	}
	who := q.sender(r, s.admin)
	if !who.admin && who.tenant == nil {
		q.refuse(w, r, s.admin, "Неверный ключ")
		return
	}
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Now().Add(5 * time.Minute))
	rc.SetWriteDeadline(time.Now().Add(10 * time.Minute))
	if r.URL.Path == "/work/program" {
		user := ""
		if !who.admin {
			t := who.tenant
			if user = t.ID; t.Suspended || !t.Programs && !t.can(accessHosting) && !who.may(permPluginsManage) {
				http.Error(w, "Загрузка программ не разрешена для учётной записи", http.StatusForbidden)
				return
			}
		}
		if r.Method != "POST" {
			http.NotFound(w, r)
			return
		}
		q.receiveProgram(w, r, user)
		return
	}
	var a workRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<20)).Decode(&a); err != nil {
		http.Error(w, "Некорректный запрос", 400)
		return
	}
	var t *Tenant
	if !who.admin {
		t = who.tenant
		if t.Suspended || !t.can(accessCompute) && !who.may(permTasksView) && !who.may(permTemplates) && !who.may(permPluginsView) && !(strings.HasPrefix(a.Action, "plugin") && q.seesPlugins(t.ID)) {
			http.Error(w, "Распределённые вычисления недоступны для учётной записи", http.StatusForbidden)
			return
		}
	}
	a.session, a.lang = digest([]byte(bearer(r))), langOf(r)
	out, err := q.workAction(a, t)
	if strings.HasPrefix(a.Action, "plugin") || strings.HasPrefix(a.Action, "github-") {
		q.recordPlugin(r, a, out, err)
	} else if err == nil && !quietWork[a.Action] && !a.Check {
		target := a.ID
		if target == "" {
			target = a.Template
		}
		q.record(r, "work-"+a.Action, target, a.Name, a.Stage)
	}
	if x, ok := out.(*logExport); ok && err == nil {
		x.serve(w, r)
		return
	}
	var list specErrors
	if errors.As(err, &list) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(422)
		writeJSON(w, map[string]any{"Errors": list, "Text": catalogOf(w).text(list.Error())})
		return
	}
	writeReply(w, out, err)
}

// sender finds who makes a request, outside the lock.
func (q *queue) sender(r *http.Request, admin string) role {
	q.Lock()
	defer q.Unlock()
	return q.who(r, admin)
}

var quietWork = map[string]bool{"parse": true, "format": true, "export": true, "template": true, "templates": true, "chain": true, "secrets": true, "rules": true, "git": true, "diff": true,
	"logs": true, "log-file": true, "log-link": true, "series": true, "life": true, "syncs": true, "life-preview": true, "attempts": true, "compare": true, "report": true, "projects": true, "module": true, "checkpoints": true, "estimate": true}

// workAction does one action. It takes the lock itself, because some need
// the network. t is nil for the administrator.
func (q *queue) workAction(a workRequest, t *Tenant) (any, error) {
	now := time.Now()
	user := ""
	owner := (*string)(nil)
	if t != nil {
		user = t.ID
		if q.Lock(); !q.permsOf(t).may(permTasksManage) {
			owner = &t.ID
		}
		q.Unlock()
	}
	ownCode := t == nil || t.Programs
	locked := func(f func() (any, error)) (any, error) {
		q.Lock()
		defer q.Unlock()
		return f()
	}
	switch a.Action {
	case "launch":
		if a.Template == "" && !ownCode {
			// Descriptions of what needs no code of one's own still pass
			// checkTask; chains could hide code in their stages.
			if tree, err := parseDoc(workText(a)); err == nil && child(tree, "stages") != nil {
				return nil, bad("Собственные цепочки требуют права на собственный код. Выберите утверждённый шаблон")
			}
		}
		l, err := locked2(q, func() (*launch, error) { return q.resolveLaunch(a, user) })
		if err != nil {
			if a.Check {
				return specFailure(err), nil
			}
			return nil, err
		}
		if a.Check {
			return q.planLaunch(l), nil
		}
		if a.Only != "" {
			if err := q.onlyStage(l, a.Only, a.From, owner); err != nil {
				return nil, err
			}
		}
		if a.Trial != nil && l.spec.Task == nil {
			return nil, bad("Пробный запуск есть у отдельной задачи. Чтобы проверить цепочку, запустите её на небольшой папке")
		}
		if l.spec.Task != nil {
			if out, err := q.begin(l, nil); err != nil {
				return nil, l.place(err, "task")
			} else {
				return out, nil
			}
		}
		return q.begin(l, nil)
	case "relaunch":
		return q.relaunch(a, user, owner)
	case "schedule":
		return locked(func() (any, error) {
			if a.Schedule == nil {
				return nil, bad("Укажите расписание")
			}
			x := a.Schedule.Launch
			if err := q.checkLaunchLater(&x, user); err != nil {
				return nil, err
			}
			if x.Name == "" && x.Template != "" {
				if tpl, ok := q.template(x.Template); ok {
					x.Name = tpl.Name
				}
			}
			sc, err := q.newSchedule(a.Schedule.Cron, a.Schedule.scheduleOptions, user, nil, now)
			if err != nil {
				return nil, err
			}
			sc.Launch = &x
			db := q.database
			db.Schedules = append(slices.Clone(q.Schedules), sc)
			return sc, q.save(db)
		})
	case "parse":
		text := workText(a)
		tree, err := parseDoc(text)
		if err != nil {
			return nil, err
		}
		doc, err := nodeJSON(tree)
		if err != nil {
			return nil, err
		}
		var warn error
		q.Lock()
		_, _, warn = q.checkTemplate(string(text), user)
		q.Unlock()
		out := map[string]any{"Doc": doc}
		var list specErrors
		if errors.As(warn, &list) {
			out["Errors"] = list
		} else if warn != nil {
			out["Errors"] = specErrors{{Text: warn.Error()}}
		}
		return out, nil
	case "format":
		tree, err := parseDoc(workText(a))
		if err != nil {
			return nil, err
		}
		if a.Format == "json" {
			b, err := nodeJSON(tree)
			if err != nil {
				return nil, err
			}
			return map[string]string{"Text": indentJSON(b)}, nil
		}
		text, err := formatDoc(tree)
		return map[string]string{"Text": text}, err
	case "export":
		return q.exportJob(a, user, owner)
	case "module":
		if !ownCode {
			return nil, bad("Запуск собственных программ не разрешён для учётной записи")
		}
		if len(a.Binary) == 0 || len(a.Binary) > maxInline {
			return nil, bad("Загрузите программу или zip-архив проекта; больше 32 МиБ передаются частями")
		}
		if err := q.keepModule(a.Binary); err != nil {
			return nil, err
		}
		return locked(func() (any, error) {
			m := digest(a.Binary)
			return map[string]any{"Module": m, "File": cleanFile(a.File), "Size": len(a.Binary)}, q.holdModule(m, user, cleanFile(a.File), now)
		})
	case "git":
		token := ""
		if a.Token != "" {
			q.Lock()
			s := q.secretFor(a.Token, user)
			if s != nil {
				token = q.seal.open(s.Value)
			}
			q.Unlock()
			if s == nil {
				return nil, badAt("program.git.token", "Секрет с токеном не найден")
			}
		}
		return q.gitRefs(a.Repo, token)
	case "templates":
		return locked(func() (any, error) { return q.templateList(user, a.lang), nil })
	case "template":
		return locked(func() (any, error) { return q.templateDetail(a.ID, a.Version, user) })
	case "diff":
		return locked(func() (any, error) {
			x, ok := q.template(a.ID)
			if !ok || !q.templateRight(x, user, "view") {
				return nil, bad("Шаблон не найден или его исходник недоступен")
			}
			var from, to string
			for _, v := range x.Versions {
				if v.N == a.Version {
					from = v.Text
				}
				if v.N == a.Other {
					to = v.Text
				}
			}
			return map[string]any{"Lines": textDiff(from, to)}, nil
		})
	case "template-save", "template-copy", "template-restore", "template-access", "template-approve", "template-unapprove", "template-delete":
		return locked(func() (any, error) {
			r := templateRequest{Version: a.Version}
			if a.Save != nil {
				r = *a.Save
				if r.Version == 0 {
					r.Version = a.Version
				}
			}
			return q.templateAction(a.Action, a.ID, r, t, now)
		})
	case "chain":
		return locked(func() (any, error) {
			see := owner
			if t != nil && q.permsOf(t).may(permTasksView) {
				see = nil
			}
			return q.chainDetail(a.ID, see, user)
		})
	case "chain-cancel", "chain-pause", "chain-resume", "chain-retry", "chain-skip", "chain-delete":
		return locked(func() (any, error) { return q.chainAction(a.Action, a.ID, a.Stage, a.Output, owner, now) })
	case "chain-answer":
		return locked(func() (any, error) { return true, q.answerStage(a.ID, a.Stage, a.Output, a.Note, owner, user, now) })
	case "chain-redo":
		return locked(func() (any, error) {
			// The parts of a stage, or of a task of its own.
			c := q.chain(a.ID)
			job := a.ID
			if c != nil {
				if owner != nil && c.Owner != *owner {
					return nil, bad("Запуск цепочки не найден")
				}
				if s := c.stage(a.Stage); s != nil {
					job = s.Job
				}
			}
			j, err := q.ownJob(job, owner)
			if err != nil {
				return nil, err
			}
			if owner != nil {
				r := request{Task: j.Task, approved: j.Template != "" || c != nil && c.Approved}
				if j.Plan != nil {
					r.Plan = *j.Plan
				}
				r.Mode = "distributed"
				if err := q.checkTask(q.tenantCopy(j.Owner), &r, now); err != nil {
					return nil, err
				}
			}
			if c == nil {
				return q.action(request{Action: "redo", ID: a.ID, Redo: a.Parts}, now)
			}
			_, spec, err := q.chainSpec(c)
			if err != nil {
				return nil, err
			}
			if err := q.pluginChainOpen(c, spec); err != nil {
				return nil, err
			}
			return true, q.redoStage(c, spec, a.Stage, a.Parts, "Повтор по запросу", "", now)
		})
	case "secrets":
		return locked(func() (any, error) { return q.secretViews(t), nil })
	case "secret-save", "secret-delete":
		return locked(func() (any, error) {
			r := secretRequest{}
			if a.Secret != nil {
				r = *a.Secret
			}
			return q.secretAction(a.Action, a.ID, r, t, now)
		})
	case "rules":
		return locked(func() (any, error) { return q.ruleViews(owner), nil })
	case "rule-save", "rule-key", "rule-on", "rule-off", "rule-delete":
		return locked(func() (any, error) { return q.ruleAction(a.Action, a.ID, a.Rule, t, now) })
	}
	if strings.HasPrefix(a.Action, "plugin") {
		return q.pluginAction(a, t)
	}
	if strings.HasPrefix(a.Action, "github-") {
		return q.gitHubAction(a, t)
	}
	if strings.HasPrefix(a.Action, "sync") {
		return locked(func() (any, error) { return q.syncAction(a.Action, a.ID, a.Sync, t, now) })
	}
	if strings.HasPrefix(a.Action, "life") {
		return q.lifeAction(a.Action, a.ID, a.Life, t, now)
	}
	if out, ok, err := q.historyAction(a, user, owner); ok {
		return out, err
	}
	return nil, bad("Неизвестное действие")
}

func workText(a workRequest) []byte {
	if len(a.Spec) > 0 {
		return a.Spec
	}
	return []byte(a.Text)
}

func locked2[T any](q *queue, f func() (T, error)) (T, error) {
	q.Lock()
	defer q.Unlock()
	return f()
}

func indentJSON(b []byte) string {
	var x json.RawMessage = b
	out, err := json.MarshalIndent(x, "", "  ")
	if err != nil {
		return string(b)
	}
	return string(out) + "\n"
}

// ownJob finds a task a user may work with; owner nil is any. Called with q
// locked.
func (q *queue) ownJob(id string, owner *string) (Job, error) {
	j, ok := q.find(id)
	if !ok || j.Parent != "" || owner != nil && j.Owner != *owner {
		return Job{}, bad("Задача не найдена")
	}
	return j, nil
}

// exportJob describes a task, or a run of a chain, as text.
func (q *queue) exportJob(a workRequest, user string, owner *string) (any, error) {
	q.Lock()
	doc := ""
	var chainParams map[string]any
	var j Job
	var err error
	if c := q.chain(a.ID); c != nil && (owner == nil || c.Owner == *owner) {
		if q.templateHidden(c.Template, user) {
			err = bad("Исходник шаблона недоступен")
		}
		if doc = c.Doc; doc == "" {
			doc = c.Text
		} else {
			chainParams = c.Params
		}
	} else if j, err = q.ownJob(a.ID, owner); err == nil && q.sourceHidden(j, user) {
		err = bad("Исходник шаблона недоступен")
	}
	q.Unlock()
	if err != nil {
		return nil, err
	}
	if doc == "" {
		code := ""
		if j.Kind == "program" && j.Doc == "" && j.Git == nil {
			if s, err := q.sourceOf(j); err == nil {
				code = s.(taskSource).Text
			}
		}
		q.Lock()
		doc, err = q.describeJob(j, code)
		q.Unlock()
		if err != nil {
			return nil, err
		}
	}
	tree, err := parseDoc([]byte(doc))
	if err != nil {
		return nil, err
	}
	params := j.Params
	if c := chainParams; c != nil {
		params = c
	}
	if a.Format == "doc" {
		b, err := nodeJSON(tree)
		return map[string]any{"Doc": json.RawMessage(b), "Params": j.Params}, err
	}
	if err := setDefaults(tree, params); err != nil {
		return nil, err
	}
	b, err := nodeJSON(tree)
	if err != nil {
		return nil, err
	}
	if a.Format == "json" {
		return map[string]string{"Text": indentJSON(b)}, nil
	}
	text, err := formatDoc(tree)
	return map[string]string{"Text": text}, err
}

// setDefaults makes the answers given to this very run the usual ones, so the
// exported description starts the same thing again.
func setDefaults(tree *yaml.Node, params map[string]any) error {
	for _, p := range items(child(tree, "params")) {
		name := child(p, "name")
		if name == nil {
			continue
		}
		v, ok := params[name.Value]
		if !ok {
			continue
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		n, err := parseDoc([]byte(`{"v":` + string(b) + `}`))
		if err != nil {
			return err
		}
		if d := child(p, "default"); d != nil {
			*d = *child(n, "v")
		} else {
			p.Content = append(p.Content, n.Content...)
			p.Content[len(p.Content)-2].Value = "default"
		}
	}
	return nil
}

// relaunch repeats a task from its description. Without Latest the exact
// commit, files and version of the template are taken.
func (q *queue) relaunch(a workRequest, user string, owner *string) (any, error) {
	q.Lock()
	j, err := q.ownJob(a.ID, owner)
	if err != nil {
		if c := q.chain(a.ID); c != nil && (owner == nil || c.Owner == *owner) {
			r := workRequest{Text: c.Doc, Params: c.Params, Name: c.Name, RequestID: a.RequestID}
			if c.Template != "" {
				if r.Text, r.Template, r.Version = "", c.Template, c.Version; a.Latest {
					r.Version = 0
				}
			}
			run, c := c.Owner, *c
			q.Unlock()
			l, err := locked2(q, func() (*launch, error) { return q.resolveLaunch(r, run) })
			if err != nil {
				return nil, err
			}
			l.spec.Schedule = nil
			if !a.Latest {
				l.pins = c.Pins // the same versions of the templates of stages
			}
			return q.begin(l, nil)
		}
	}
	q.Unlock()
	if err != nil {
		return nil, err
	}
	if !a.Latest {
		return locked2(q, func() (any, error) {
			if why := q.notRepeatable(j); why != "" {
				return nil, bad("Повторить ту же версию нельзя: " + why + ". Можно запустить последнюю версию")
			}
			if owner != nil {
				if err := q.checkRuns(q.tenantCopy(j.Owner), []Job{j}, time.Now()); err != nil {
					return nil, err
				}
			}
			return q.action(request{Action: "repeat", ID: j.ID}, time.Now())
		})
	}
	r := workRequest{Params: j.Params, Name: j.Name, RequestID: a.RequestID, Template: j.Template}
	if j.Template == "" {
		d, err := q.exportJob(workRequest{ID: a.ID, Format: "json"}, user, owner)
		if err != nil {
			return nil, err
		}
		r.Text = d.(map[string]string)["Text"]
		if j.Doc == "" {
			r.Params = nil // rebuilt from the task, with the values in place
		}
	}
	l, err := locked2(q, func() (*launch, error) { return q.resolveLaunch(r, j.Owner) })
	if err != nil {
		return nil, err
	}
	l.spec.Schedule = nil
	if l.spec.Task != nil && l.spec.Task.Program.Git != nil {
		if l.spec.Task.Program.Git.SHA != "" && l.spec.Task.Program.Git.Ref != "" {
			l.spec.Task.Program.Git.SHA = ""
		}
	}
	l.project = j.Project
	return q.begin(l, nil)
}

// notRepeatable says what an exact repetition lacks. Called with q locked.
func (q *queue) notRepeatable(j Job) string {
	if j.Module != "" && !q.hasModule(j.Module) {
		return "программа больше не хранится"
	}
	files := slices.Clone(j.Attach)
	if j.Plan != nil {
		for _, p := range byGroup(q.Jobs)[j.ID] {
			files = append(files, p.Attach...)
			if p.Slice != nil && q.storedFile(p.Slice.File) == nil {
				return "исходный объект изменён или удалён в S3"
			}
			if p.Blob != "" {
				if _, ok := q.Blobs[p.Blob]; !ok {
					return "исходные файлы удалены"
				}
			}
		}
	}
	for _, f := range files {
		if q.storedFile(f.File) == nil {
			return "файл " + f.Name + " удалён из хранилища"
		}
	}
	if j.InputFrom != "" {
		if _, ok := q.find(j.InputFrom); !ok {
			return "задача, результат которой читался, удалена"
		}
	}
	return ""
}
