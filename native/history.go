package main

// Looking back: how long similar work took, logs, projects of experiments and
// comparing their runs.

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// estimate is what similar runs say about a new task.
type estimate struct {
	Runs int // similar runs it is based on
	// Each and Total are seconds: of a typical run and of the whole task.
	Each, Low, High, Total float64
	CPUSeconds             float64 `json:",omitempty"`
	PeakMiB                float64 `json:",omitempty"`
}

// estimate adds a forecast to a plan when there are finished runs of the same
// program; fewer than three are too few to promise anything.
func (q *queue) estimate(p *taskPlan, t Task) {
	kind := t.Kind
	if kind == "pi" || p.Runs == 0 {
		return
	}
	key := workKey(t)
	if t.Template != "" {
		key = "template:" + t.Template
	}
	var ms, cpu, mem []float64
	for i := len(q.Jobs) - 1; i >= 0 && len(ms) < 500; i-- {
		j := &q.Jobs[i]
		if j.Plan != nil || j.State != "done" || j.DurationMS <= 0 {
			continue
		}
		k := workKey(j.Task)
		if t.Template != "" {
			k = "template:" + j.Template
		}
		if k != key {
			continue
		}
		ms = append(ms, float64(j.DurationMS)/1000)
		if j.Use != nil {
			cpu, mem = append(cpu, j.Use.CPUSeconds), append(mem, j.Use.PeakMiB)
		}
	}
	if len(ms) < 3 {
		p.Unknown = append(p.Unknown, "Оценка времени недоступна: завершено менее трёх похожих запусков.")
		return
	}
	at := func(v []float64, share float64) float64 {
		if len(v) == 0 {
			return 0
		}
		sort.Float64s(v)
		return v[int(share*float64(len(v)-1))]
	}
	e := &estimate{Runs: len(ms), Each: at(ms, 0.5), Low: at(ms, 0.1), High: at(ms, 0.9), CPUSeconds: at(cpu, 0.5), PeakMiB: at(mem, 0.9)}
	parallel := p.Start
	if parallel == 0 {
		for _, d := range p.Devices {
			parallel += d.Max
		}
		parallel = min(parallel, p.Parallel)
	}
	if parallel > 0 {
		e.Total = math.Ceil(float64(p.Runs)/float64(parallel)) * e.Each
	}
	p.Estimate = e
	if e.PeakMiB > float64(p.Each.MiB) && p.Each.MiB > 0 {
		p.Warnings = append(p.Warnings, fmt.Sprintf("Похожие запуски занимали до %s памяти, а задаче отведено %s.", gibText(int(e.PeakMiB)), gibText(p.Each.MiB)))
	}
}

/* Projects and experiments */

type projectSummary struct {
	Name                  string
	Tasks, Runs           int
	Done, Failed, Running int
	Last                  int64
	Metrics               []string `json:",omitempty"`
}

// experimentRun is a row of a comparison: one run with its values.
type experimentRun struct {
	Task, Name string
	Part       int               `json:",omitempty"`
	Series     string            `json:",omitempty"`
	Params     map[string]string `json:",omitempty"`
	State      string
	Error      string             `json:",omitempty"`
	Fail       string             `json:",omitempty"`
	Metrics    map[string]float64 `json:",omitempty"`
	Seconds    float64            `json:",omitempty"`
	Wait       float64            `json:",omitempty"`
	CPUSeconds float64            `json:",omitempty"`
	PeakMiB    float64            `json:",omitempty"`
	Worker     string             `json:",omitempty"`
	Version    string             `json:",omitempty"`
	Output     string             `json:",omitempty"`
	Created    int64
	Best       bool `json:",omitempty"`
}

// numberIn reads a result that is one number as a metric.
func numberIn(text string) (float64, bool) {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > 40 {
		return 0, false
	}
	f, err := strconv.ParseFloat(text, 64)
	return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
}

// experimentRuns lists runs of tasks, parts of groups one by one. Called with
// q locked.
func (q *queue) experimentRuns(tasks []Job) []experimentRun {
	var out []experimentRun
	groups := map[string][]Job{}
	if slices.ContainsFunc(tasks, func(j Job) bool { return j.Plan != nil }) {
		groups = byGroup(q.Jobs)
	}
	row := func(j, root Job) {
		r := experimentRun{Task: root.ID, Name: jobTitle(root), Part: j.Index, Series: root.Series, State: j.State, Error: clipName(j.Error, 300), Fail: j.Fail, Worker: j.Worker, Created: root.Created, Metrics: map[string]float64{}, Params: map[string]string{}}
		if _, ok := q.leases[j.ID]; ok && j.State == "pending" {
			r.State = "running"
		}
		for k, v := range root.Params {
			if v != nil && len(root.Plan.columns()) == 0 {
				r.Params[k] = clipName(plainText(v), 100)
			}
		}
		for k, v := range j.Vars {
			r.Params[k] = v
		}
		if len(j.Vars) == 0 && j.Input != "" && (j.Plan == nil && j.Parent != "" || root.Series != "") {
			r.Params["вход"] = clipName(j.Input, 100)
		}
		for k, v := range j.Metrics {
			r.Metrics[k] = v
		}
		out0 := q.output(j)
		if f, ok := numberIn(out0); ok {
			r.Metrics["результат"] = f
		} else {
			r.Output = clipName(strings.TrimSpace(out0), 200)
		}
		r.Seconds = float64(j.DurationMS) / 1000
		if n := len(j.Tries); n > 0 && j.Tries[0].Started > 0 {
			r.Wait = float64(max(0, j.Tries[0].Started-j.Created))
		}
		if j.Use != nil {
			r.CPUSeconds, r.PeakMiB = math.Round(j.Use.CPUSeconds*100)/100, math.Round(j.Use.PeakMiB)
		}
		switch {
		case j.Git != nil && j.Git.SHA != "":
			r.Version = clipName(j.Git.SHA, 10)
		case j.Template != "":
			r.Version = fmt.Sprintf("версия %d", j.TemplateVersion)
		case j.Module != "":
			r.Version = clipName(j.Module, 8)
		case j.Image != "":
			r.Version = j.Image
		}
		out = append(out, r)
	}
	for _, j := range tasks {
		if j.Plan == nil {
			row(j, j)
			continue
		}
		for _, p := range groups[j.ID] {
			row(p, j)
		}
	}
	return out
}

func (p *Plan) columns() []string {
	if p == nil {
		return nil
	}
	return p.Columns
}

// markBest finds the best finished run by a metric.
func markBest(rows []experimentRun, metric, goal string) int {
	best := -1
	for i, r := range rows {
		v, ok := r.value(metric)
		if !ok || r.State != "done" {
			continue
		}
		if best >= 0 {
			b, _ := rows[best].value(metric)
			if goal == "min" && v >= b || goal != "min" && v <= b {
				continue
			}
		}
		best = i
	}
	if best >= 0 {
		rows[best].Best = true
	}
	return best
}

func (r experimentRun) value(metric string) (float64, bool) {
	switch metric {
	case "":
		return 0, false
	case "time":
		return r.Seconds, r.Seconds > 0
	}
	v, ok := r.Metrics[metric]
	return v, ok
}

func sortedKeys[V any](rows []experimentRun, get func(experimentRun) map[string]V) []string {
	seen := map[string]bool{}
	for _, r := range rows {
		for k := range get(r) {
			seen[k] = true
		}
	}
	out := []string{}
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func experimentCSV(rows []experimentRun) string {
	params := sortedKeys(rows, func(r experimentRun) map[string]string { return r.Params })
	metrics := sortedKeys(rows, func(r experimentRun) map[string]float64 { return r.Metrics })
	var b strings.Builder
	b.WriteString("\ufeff") // Excel reads the letters right
	w := csv.NewWriter(&b)
	head := []string{"task", "name", "run", "state", "error"}
	head = append(head, params...)
	head = append(head, metrics...)
	w.Write(append(head, "seconds", "wait", "cpu_seconds", "peak_mib", "device", "version", "created"))
	num := func(f float64) string { return strconv.FormatFloat(f, 'g', -1, 64) }
	for _, r := range rows {
		line := []string{r.Task, safeCell(r.Name), strconv.Itoa(r.Part), r.State, safeCell(r.Error)}
		for _, k := range params {
			line = append(line, safeCell(r.Params[k]))
		}
		for _, k := range metrics {
			if v, ok := r.Metrics[k]; ok {
				line = append(line, num(v))
			} else {
				line = append(line, "")
			}
		}
		w.Write(append(line, num(r.Seconds), num(r.Wait), num(r.CPUSeconds), num(r.PeakMiB), r.Worker, safeCell(r.Version), time.Unix(r.Created, 0).UTC().Format(time.RFC3339)))
	}
	w.Flush()
	return b.String()
}

// safeCell keeps text from becoming a formula in a spreadsheet; numbers stay
// numbers.
func safeCell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t", rune(s[0])) {
		if _, err := strconv.ParseFloat(s, 64); err != nil {
			return "'" + s
		}
	}
	return s
}

/* Actions */

// historyAction reads logs and compares runs. It takes the lock itself.
func (q *queue) historyAction(a workRequest, user string, owner *string) (any, bool, error) {
	see := owner
	if owner != nil {
		q.Lock()
		if t := q.tenant(user); t != nil && q.permsOf(t).may(permTasksView) {
			see = nil
		}
		q.Unlock()
	}
	mine := func(j Job, who *string) bool { return who == nil || j.Owner == *who }
	switch a.Action {
	case "logs", "log-file", "log-link":
		q.Lock()
		root, found := q.find(a.ID)
		ok, title := found && root.Parent == "" && mine(root, see), jobTitle(root)
		if c := q.chain(a.ID); c != nil {
			ok, title = see == nil || c.Owner == *see, c.Name
		}
		var list []logSource
		if ok && a.Action != "log-link" { // a link looks for them when it is opened
			list = q.logSources(a.ID)
		}
		q.Unlock()
		if !ok {
			return nil, true, bad("Задача не найдена")
		}
		all := list
		list = slices.DeleteFunc(slices.Clone(list), func(s logSource) bool {
			return a.Part > 0 && s.Part != a.Part || a.Attempt > 0 && s.Attempt != a.Attempt || a.Stage != "" && s.Stage != a.Stage || a.Name != "" && s.Worker != a.Name
		})
		// "a|b" finds lines with either word.
		words := strings.Split(strings.ToLower(a.Query), "|")
		keep := func(_ logSource, l logLine) bool {
			switch a.Level {
			case "", "all":
				if l.S == "event" {
					return false
				}
			case "diag": // everything but the result
				if l.S != "err" && l.S != "sys" {
					return false
				}
			default:
				if l.S != a.Level {
					return false
				}
			}
			return a.Query == "" || slices.ContainsFunc(words, func(w string) bool { return w != "" && strings.Contains(strings.ToLower(l.M), w) })
		}
		if a.Action == "log-file" {
			return &logExport{q: q, list: list, keep: keep, name: logFileName(title), text: a.Format == "text"}, true, nil
		}
		if a.Action == "log-link" {
			a.Action, a.Format = "log-file", "text"
			now := time.Now()
			return map[string]string{"URL": "/storage/download?token=" + addDownload(download{log: &logLink{a, user, owner}, expires: now.Add(10 * time.Minute)}, now)}, true, nil
		}
		lines, more, unread := q.readRunLogs(list, keep, 2000)
		if lines == nil {
			lines = []logEntry{}
		}
		if len(all) > 3000 {
			all = all[:3000]
		}
		return map[string]any{"Lines": lines, "More": more, "Unread": unread, "Sources": all}, true, nil
	case "series": // values of metrics over time, for charts
		q.Lock()
		root, found := q.find(a.ID)
		found = found && mine(root, see)
		var list []logSource
		if found {
			list = q.logSources(a.ID)
		}
		q.Unlock()
		if !found {
			return nil, true, bad("Задача не найдена")
		}
		list = slices.DeleteFunc(list, func(s logSource) bool { return a.Part > 0 && s.Part != a.Part })
		if len(list) > 50 {
			list = list[len(list)-50:]
		}
		events, _, _ := q.readRunLogs(list, func(_ logSource, l logLine) bool { return l.S == "event" }, 20000)
		type point struct {
			T    int64
			Part int `json:",omitempty"`
			V    float64
		}
		out := map[string][]point{}
		for _, e := range events {
			var r runReport
			if json.Unmarshal(e.D, &r) == nil {
				for k, v := range r.Metrics {
					out[k] = append(out[k], point{e.T, e.Part, v})
				}
			}
		}
		for k, v := range out {
			if n := len(v); n > 2000 { // a chart has no more pixels anyway
				thin := make([]point, 0, 2000)
				for i := range 2000 {
					thin = append(thin, v[i*n/2000])
				}
				out[k] = thin
			}
		}
		return out, true, nil
	case "projects":
		q.Lock()
		defer q.Unlock()
		by := map[string]*projectSummary{}
		names := map[string]map[string]bool{}
		for at := range q.Jobs {
			j := &q.Jobs[at]
			if j.Project == "" || !mine(*j, see) || j.State == stateTemplate {
				continue
			}
			p := by[j.Project]
			if p == nil {
				p = &projectSummary{Name: j.Project}
				by[j.Project], names[j.Project] = p, map[string]bool{}
			}
			if j.Parent == "" {
				p.Tasks++
				p.Last = max(p.Last, j.Created, j.Finished)
			}
			if j.Plan != nil || j.Spec != "" {
				continue
			}
			p.Runs++
			switch j.State {
			case "done":
				p.Done++
			case "failed":
				p.Failed++
			case "pending":
				p.Running++
			}
			for k := range j.Metrics {
				names[j.Project][k] = true
			}
		}
		out := []projectSummary{}
		for name, p := range by {
			for k := range names[name] {
				p.Metrics = append(p.Metrics, k)
			}
			sort.Strings(p.Metrics)
			out = append(out, *p)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Last > out[j].Last })
		return out, true, nil
	case "compare", "report":
		q.Lock()
		defer q.Unlock()
		var tasks []Job
		for at := range q.Jobs {
			j := &q.Jobs[at]
			if j.Parent != "" || j.State == stateTemplate || !mine(*j, see) || j.Trial && a.Project != "" {
				continue
			}
			if a.Project != "" && j.Project == a.Project || slices.Contains(a.IDs, j.ID) || j.Series != "" && slices.Contains(a.IDs, j.Series) {
				tasks = append(tasks, *j)
			}
		}
		rows := q.experimentRuns(tasks)
		if len(rows) > 20000 {
			return nil, true, bad("Слишком много запусков для сравнения. Выберите меньше задач")
		}
		best := markBest(rows, a.Metric, a.Goal)
		if a.Action == "report" {
			if a.Format == "json" {
				b, err := json.MarshalIndent(rows, "", "  ")
				return map[string]string{"Text": string(b) + "\n"}, true, err
			}
			return map[string]string{"Text": experimentCSV(rows)}, true, nil
		}
		if rows == nil {
			rows = []experimentRun{}
		}
		return map[string]any{"Rows": rows, "Best": best, "Params": sortedKeys(rows, func(r experimentRun) map[string]string { return r.Params }), "Metrics": sortedKeys(rows, func(r experimentRun) map[string]float64 { return r.Metrics })}, true, nil
	case "project-set":
		q.Lock()
		defer q.Unlock()
		name := strings.TrimSpace(a.Project)
		if utf8.RuneCountInString(name) > 100 || strings.ContainsAny(name, "\n\r\x00") {
			return nil, true, badAt("Project", "Название проекта — до 100 символов")
		}
		db := q.database
		db.Jobs = slices.Clone(q.Jobs)
		n := 0
		set := map[string]bool{}
		for i := range db.Jobs {
			j := &db.Jobs[i]
			if j.Parent == "" && slices.Contains(a.IDs, j.ID) && mine(*j, owner) {
				j.Project = name
				set[j.ID] = true
				n++
			}
		}
		if n == 0 {
			return nil, true, bad("Задача не найдена")
		}
		for i := range db.Jobs {
			if set[db.Jobs[i].Parent] {
				db.Jobs[i].Project = name
			}
		}
		return n, true, q.save(db)
	case "rerun-one":
		// One run of a group again, as a task of its own with its values.
		q.Lock()
		defer q.Unlock()
		root, err := q.ownJob(a.ID, owner)
		if err != nil {
			return nil, true, err
		}
		now := time.Now()
		for _, p := range byGroup(q.Jobs)[root.ID] {
			if p.Index != a.Part {
				continue
			}
			t := p.Task
			t.Name = clipName(root.Name, 120) + fmt.Sprintf(" (запуск %d)", p.Index)
			t.Attach = q.allAttached(p)
			t.MeshToken, t.MeshParts = "", 0
			if why := q.notRepeatable(p); why != "" {
				return nil, true, bad("Повторить нельзя: " + why)
			}
			if owner != nil {
				c := q.tenantCopy(root.Owner)
				if err := q.checkTask(c, &request{Task: t, approved: root.Template != ""}, now); err != nil {
					return nil, true, err
				}
			}
			db := q.database
			db.Jobs = slices.Clone(q.Jobs)
			made, err := q.cloneRuns(&db, []Job{{Task: t}}, now)
			if err != nil {
				return nil, true, err
			}
			return made[0], true, q.save(db)
		}
		return nil, true, bad("Такого запуска нет")
	}
	return nil, false, nil
}
