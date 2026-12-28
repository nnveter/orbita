package main

// Chains: a graph of stages without cycles. A run keeps its state on Main,
// so it goes on after a restart. Stages are ordinary tasks or operations of
// Main; a stage and its task are saved together, so none starts twice.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Stage is a block of a chain.
type Stage struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// Type: task, template, files, merge, condition, notify, http or confirm; by the fields
	// when empty. split, parts and reduce are tasks too: one that writes a
	// manifest, one that runs its parts and one that joins their results.
	Type string `json:"type,omitempty"`
	// After lists stages to wait for; "check.yes" and "check.no" follow one
	// way out of a condition.
	After []string `json:"after,omitempty"`
	// When is a condition to run the stage. By default all stages before it
	// must have succeeded.
	When     string         `json:"when,omitempty"`
	OnError  string         `json:"on_error,omitempty"` // stop or continue
	Task     *TaskSpec      `json:"task,omitempty"`
	Template string         `json:"template,omitempty"`
	Version  int            `json:"version,omitempty"`
	Params   map[string]any `json:"params,omitempty"`
	Files    *FilesSpec     `json:"files,omitempty"`
	Merge    *MergeSpec     `json:"merge,omitempty"`
	If       string         `json:"if,omitempty"`
	Notify   *NotifySpec    `json:"notify,omitempty"`
	HTTP     *HTTPSpec      `json:"http,omitempty"`
	Confirm  *ConfirmSpec   `json:"confirm,omitempty"`
	// Redo is how many times this stage may send unusable parts of a stage
	// before it back: it fails and names them in CLUSTER_PROGRESS.
	Redo int `json:"redo,omitempty"`
	// Weight is its share of the progress next to the other stages, 1 unless
	// given.
	Weight float64 `json:"weight,omitempty"`
	X      float64 `json:"x,omitempty"`
	Y      float64 `json:"y,omitempty"`
}

// FilesSpec works with files of the storage without moving their data
// through a device.
type FilesSpec struct {
	Do   string   `json:"do"` // copy, move, delete, write or list
	From []string `json:"from,omitempty"`
	To   string   `json:"to,omitempty"`
	Text string   `json:"text,omitempty"`
	// Tree keeps the folders inside a copied or moved folder.
	Tree bool `json:"tree,omitempty"`
}

// MergeSpec joins the results of the stages before it.
type MergeSpec struct {
	How string `json:"how,omitempty"` // lines, json or sum
	To  string `json:"to,omitempty"`  // also save as a file
}

type NotifySpec struct {
	To   string `json:"to,omitempty"` // empty: the address of the chain or the cluster
	Text string `json:"text,omitempty"`
}

func (s Stage) kind() string {
	switch {
	case s.Type != "":
		return s.Type
	case s.Task != nil:
		return "task"
	case s.Template != "":
		return "template"
	case s.Files != nil:
		return "files"
	case s.Merge != nil:
		return "merge"
	case s.If != "":
		return "condition"
	case s.Notify != nil:
		return "notify"
	case s.HTTP != nil:
		return "http"
	case s.Confirm != nil:
		return "confirm"
	}
	return ""
}

func (s Stage) title() string {
	if s.Name != "" {
		return s.Name
	}
	return s.ID
}

// afterStage splits "check.yes" into the stage and its way out.
func afterStage(ref string) (id, branch string) {
	id, branch, _ = strings.Cut(ref, ".")
	return
}

// order sorts stages so that each follows those it waits for; it fails on a
// cycle and names a stage in it.
func stageOrder(stages []Stage) ([]int, error) {
	pos := map[string]int{}
	for i, s := range stages {
		pos[s.ID] = i
	}
	state := make([]int, len(stages))
	var out []int
	var visit func(i int) error
	visit = func(i int) error {
		switch state[i] {
		case 1:
			return errors.New("цикл: этап «" + stages[i].title() + "» зависит от самого себя через другие этапы")
		case 2:
			return nil
		}
		state[i] = 1
		for _, a := range stages[i].After {
			id, _ := afterStage(a)
			if j, ok := pos[id]; ok {
				if err := visit(j); err != nil {
					return err
				}
			}
		}
		state[i] = 2
		out = append(out, i)
		return nil
	}
	for i := range stages {
		if err := visit(i); err != nil {
			return nil, err
		}
	}
	return out, nil
}

var stageRef = regexp.MustCompile(`stages\.([A-Za-z][A-Za-z0-9_-]*)`)

// ancestors are all stages before the given one.
func ancestors(stages []Stage, id string) map[string]bool {
	by := map[string]Stage{}
	for _, s := range stages {
		by[s.ID] = s
	}
	out := map[string]bool{}
	var walk func(string)
	walk = func(id string) {
		for _, a := range by[id].After {
			if p, _ := afterStage(a); !out[p] {
				out[p] = true
				walk(p)
			}
		}
	}
	walk(id)
	return out
}

func (s Spec) checkStages(add func(field, text string)) {
	ids := map[string]string{}
	for i, x := range s.Stages {
		at := fmt.Sprintf("stages[%d]", i)
		if !stageID.MatchString(x.ID) {
			add(at+".id", "имя этапа — латинские буквы, цифры, - и _, до 40 символов, начиная с буквы")
		} else if ids[x.ID] != "" {
			add(at+".id", "этап «"+x.ID+"» уже есть")
		}
		ids[x.ID] = x.kind()
	}
	for i, x := range s.Stages {
		at := fmt.Sprintf("stages[%d]", i)
		n := 0
		for _, set := range []bool{x.Task != nil, x.Template != "", x.Files != nil, x.Merge != nil, x.If != "", x.Notify != nil, x.HTTP != nil, x.Confirm != nil} {
			if set {
				n++
			}
		}
		if n != 1 {
			add(at, "укажите одно действие этапа: task, template, files, merge, if, notify, http или confirm")
		}
		if x.Type != "" && !slices.Contains([]string{"task", "split", "parts", "reduce", "template", "files", "merge", "condition", "notify", "http", "confirm"}, x.Type) {
			add(at+".type", "неизвестный тип этапа")
		}
		if slices.Contains([]string{"split", "parts", "reduce"}, x.Type) && x.Task == nil {
			add(at+".type", "этапы split, parts и reduce описываются в task")
		} else if x.Type == "parts" && x.Task.Input.Manifest == "" {
			add(at+".task.input", "укажите манифест частей, например manifest: ${{ stages.split.job }}")
		}
		if x.Redo < 0 || x.Redo > maxCount || x.Redo > 0 && x.Task == nil {
			add(at+".redo", "повторов частей — не меньше 0, только у этапа task")
		}
		if x.OnError != "" && x.OnError != "stop" && x.OnError != "continue" {
			add(at+".on_error", "при ошибке — stop или continue")
		}
		seen := map[string]bool{}
		for k, a := range x.After {
			id, branch := afterStage(a)
			switch {
			case ids[id] == "":
				add(fmt.Sprintf("%s.after[%d]", at, k), "нет этапа «"+id+"»")
			case id == x.ID:
				add(fmt.Sprintf("%s.after[%d]", at, k), "этап не может зависеть от самого себя")
			case branch != "" && (ids[id] != "condition" && ids[id] != "confirm" || branch != "yes" && branch != "no"):
				add(fmt.Sprintf("%s.after[%d]", at, k), "выходы yes и no есть только у условия и подтверждения")
			case seen[a]:
				add(fmt.Sprintf("%s.after[%d]", at, k), "этап указан дважды")
			}
			seen[a] = true
		}
		if x.Task != nil {
			x.Task.check(at+".task", add)
			if len(x.Task.Control.After) > 0 {
				add(at+".task.control.after", "порядок этапов задаёт after самого этапа")
			}
		}
		for _, e := range [][2]string{{"when", x.When}, {"if", x.If}} {
			if e[1] != "" {
				if err := checkExpr(e[1]); err != nil {
					add(at+"."+e[0], err.Error())
				}
			}
		}
		if x.HTTP != nil {
			x.HTTP.check(at+".http", add)
		}
		if x.Confirm != nil {
			x.Confirm.check(at+".confirm", add)
		}
		if f := x.Files; f != nil {
			if !slices.Contains([]string{"copy", "move", "delete", "write", "list"}, f.Do) {
				add(at+".files.do", "действие — copy, move, delete, write или list")
			}
			if f.Do != "write" && len(f.From) == 0 {
				add(at+".files.from", "укажите файлы или папки")
			}
			if (f.Do == "copy" || f.Do == "move" || f.Do == "write") && f.To == "" {
				add(at+".files.to", "укажите, куда сохранить")
			}
		}
		if x.Weight < 0 || x.Weight > 1000 {
			add(at+".weight", "вес этапа — положительное число до 1000")
		}
		if f := x.Files; f != nil && f.Tree && f.Do != "copy" && f.Do != "move" {
			add(at+".files.tree", "подпапки сохраняют copy и move")
		}
		if m := x.Merge; m != nil {
			if !slices.Contains([]string{"", "lines", "json", "sum"}, m.How) {
				add(at+".merge.how", "объединение — lines, json или sum")
			}
			if len(x.After) == 0 {
				add(at+".merge", "объединять нечего: соедините этап с предыдущими")
			}
		}
	}
	if _, err := stageOrder(s.Stages); err != nil {
		add("stages", err.Error())
		return
	}
	// A stage may read only stages that finish before it.
	for i, x := range s.Stages {
		b, _ := json.Marshal(stageText(x))
		before := ancestors(s.Stages, x.ID)
		for _, m := range stageRef.FindAllStringSubmatch(string(b), -1) {
			if !before[m[1]] {
				why := "этап берёт данные «" + m[1] + "», но не связан с ним: добавьте связь"
				if !slices.ContainsFunc(s.Stages, func(y Stage) bool { return y.ID == m[1] }) {
					why = "этап берёт данные «" + m[1] + "», но такого этапа нет"
				}
				add(fmt.Sprintf("stages[%d]", i), why)
				break
			}
		}
	}
}

// stageText is what may hold references, without trees.
func stageText(s Stage) Stage {
	if s.Task != nil {
		t := *s.Task
		for _, tree := range []*yaml.Node{t.Input.Matrix, t.Input.Rows} {
			if tree == nil {
				continue
			}
			if text, err := formatDoc(tree); err == nil {
				t.Input.Text += text
			}
		}
		t.Input.Matrix, t.Input.Rows = nil, nil
		t.Program.Code, t.Program.Files, t.Program.Systems = "", nil, nil // may mention anything
		s.Task = &t
	}
	return s
}

// checkExpr tries a condition with empty values.
func checkExpr(s string) error {
	env := exprEnv{look: func(p string) (any, error) {
		if top, _, _ := strings.Cut(p, "."); top != "stages" && top != "params" && top != "event" && top != "run" && top != "cluster" {
			return nil, errors.New("значения берутся из stages, params, event и run, например stages.check.output")
		}
		return 0.0, nil
	}, calls: exprCalls()}
	for _, f := range []string{"success", "failure", "always"} {
		env.calls[f] = func([]any) (any, error) { return true, nil }
	}
	_, err := evalExpr(s, env)
	return err
}

/* Runs */

// ChainRun is one run of a chain.
type ChainRun struct {
	ID, Name, Owner string
	// Text is the description with the parameters filled in; Doc is what it
	// was made of.
	Text string
	Doc  string `json:",omitempty"`
	// Author owns the secrets the description names itself.
	Author           string         `json:",omitempty"`
	Template         string         `json:",omitempty"`
	Version          int            `json:",omitempty"`
	Params           map[string]any `json:",omitempty"`
	Approved         bool           `json:",omitempty"`
	Modules          []string       `json:",omitempty"`
	Origin           string         `json:",omitempty"` // schedule:ID or rule:ID
	Event            map[string]any `json:",omitempty"`
	Project          string         `json:",omitempty"`
	Lineage          []string       `json:",omitempty"`
	State            string         // running, done, failed or cancelled
	Paused           bool           `json:",omitempty"`
	Stages           []StageRun
	Created, Started int64
	Finished         int64  `json:",omitempty"`
	Error            string `json:",omitempty"`
	Notify           string `json:",omitempty"`
	// Pins are the versions of the templates of stages that name none, as
	// they were when the run began.
	Pins map[string]int `json:",omitempty"`
	// Parent is the run and the stage this chain is a stage of, Only the one
	// stage started with the results of the run From.
	Parent, ParentStage string `json:",omitempty"`
	Only, From          string `json:",omitempty"`
}

// StageRun is the state of a stage: waiting, running, done, failed, skipped
// or cancelled.
type StageRun struct {
	ID, State string
	Name      string `json:",omitempty"`
	Kind      string `json:",omitempty"`
	Job       string `json:",omitempty"`
	// Jobs are all tasks of a stage that runs its values as separate tasks;
	// Job is the last of them.
	Jobs     []string `json:",omitempty"`
	Attempt  int      `json:",omitempty"`
	Started  int64    `json:",omitempty"`
	Finished int64    `json:",omitempty"`
	Error    string   `json:",omitempty"`
	Note     string   `json:",omitempty"`
	Output   string   `json:",omitempty"`
	Cut      bool     `json:",omitempty"` // the output is longer
	// Full is the file with the whole output of a stage without a task.
	Full   string       `json:",omitempty"`
	Files  []OutputFile `json:",omitempty"`
	Folder string       `json:",omitempty"`
	Branch string       `json:",omitempty"`
	// Continued: it failed, but the chain was told to go on.
	Continued bool `json:",omitempty"`
	// Chain is the run of a chain that is this stage.
	Chain string `json:",omitempty"`
	// Until is when a confirmation is decided without people; By is who
	// decided, Status the answer of an HTTP request.
	Until  int64  `json:",omitempty"`
	Ask    string `json:",omitempty"` // the question as it was asked
	By     string `json:",omitempty"`
	Status int    `json:",omitempty"`
	// Redone counts how often it has sent parts back by itself.
	Redone int `json:",omitempty"`
}

const maxStageOutput = 64 << 10

func (s StageRun) jobs() []string {
	if len(s.Jobs) > 0 {
		return s.Jobs
	}
	if s.Job != "" {
		return []string{s.Job}
	}
	return nil
}

func (s StageRun) over() bool { return s.State != "waiting" && s.State != "running" }

func (q *queue) chain(id string) *ChainRun {
	i := slices.IndexFunc(q.Chains, func(c ChainRun) bool { return c.ID == id })
	if i < 0 {
		return nil
	}
	return &q.Chains[i]
}

// newChain saves a run of a chain; its stages start with the next look of
// Main. Called with q locked.
func (q *queue) newChain(l *launch, also func(*database, []string), now time.Time) (ChainRun, error) {
	if len(q.Chains) >= 5000 {
		return ChainRun{}, bad("Слишком много запусков цепочек в истории. Удалите ненужные")
	}
	active := 0
	for _, c := range q.Chains {
		if c.State == "running" && c.Owner == l.owner {
			active++
		}
	}
	if active >= 200 {
		return ChainRun{}, limitError("Одновременно выполняется уже 200 цепочек. Дождитесь завершения")
	}
	text, err := nodeJSON(l.node)
	if err != nil {
		return ChainRun{}, err
	}
	if p := q.plugin(pluginOf(l.template)); p != nil {
		if err := p.open(); err != nil {
			return ChainRun{}, err
		}
	}
	name := l.name
	if name == "" {
		name = l.spec.Name
	}
	if name == "" {
		name = own("Цепочка")
	}
	c := ChainRun{ID: rand.Text(), Name: clipName(name, 120), Owner: l.owner, Text: string(text), Doc: l.doc, Author: l.author, Template: l.template, Version: l.version, Params: l.params,
		Parent: l.parent, ParentStage: l.parentStage, Only: l.only, From: l.from,
		Approved: l.approved, Modules: modulesOf(l.node), Event: l.event, Lineage: l.lineage, State: "running", Created: now.Unix(), Started: now.Unix(), Notify: l.spec.Notify, Project: l.project}
	for _, s := range l.spec.Stages {
		c.Stages = append(c.Stages, StageRun{ID: s.ID, Name: s.Name, Kind: s.kind(), State: "waiting"})
	}
	if l.origin != "" {
		c.Origin = l.origin
	}
	if l.given != nil {
		c.Stages = l.given
	}
	for _, s := range l.spec.Stages {
		if l.only != "" && s.ID != l.only {
			continue
		}
		if s.Template == "" || s.Version != 0 && pluginOf(s.Template) == "" {
			continue
		}
		_, v, err := q.templateForRun(s.Template, l.stageVersion(s), c.runsAs())
		if err != nil {
			return ChainRun{}, bad("Этап «" + s.title() + "»: " + err.Error())
		}
		if c.Pins == nil {
			c.Pins = map[string]int{}
		}
		c.Pins[s.ID] = v.N
	}
	db := q.database
	db.Chains = append(slices.Clone(q.Chains), c)
	if also != nil {
		also(&db, []string{c.ID})
	}
	if err := q.save(db); err != nil {
		return ChainRun{}, err
	}
	q.kickChains()
	return c, nil
}

// stageVersion is the version of a template a stage runs: named, kept from an
// earlier run, or for a tool of the same plugin that of the chain itself.
func (l *launch) stageVersion(s Stage) int {
	if p := pluginOf(s.Template); p != "" && p == pluginOf(l.template) {
		return l.version
	}
	return max(s.Version, l.pins[s.ID])
}

// runsAs is the user whose right to templates counts: an approved chain runs
// with those of its author.
func (c *ChainRun) runsAs() string {
	if c.Approved {
		return c.Author
	}
	return c.Owner
}

// updateChain changes a run and saves it. Called with q locked.
func (q *queue) updateChain(id string, f func(*ChainRun)) error {
	db := q.database
	db.Chains = slices.Clone(q.Chains)
	for i := range db.Chains {
		if db.Chains[i].ID == id {
			c := db.Chains[i]
			c.Stages = slices.Clone(c.Stages)
			f(&c)
			db.Chains[i] = c
			return q.save(db)
		}
	}
	return bad("Запуск цепочки не найден")
}

func (c *ChainRun) stage(id string) *StageRun {
	i := slices.IndexFunc(c.Stages, func(s StageRun) bool { return s.ID == id })
	if i < 0 {
		return nil
	}
	return &c.Stages[i]
}

// kickChains looks at the chains soon.
func (q *queue) kickChains() {
	select {
	case q.chainWake <- struct{}{}:
	default:
	}
}

// chainLoop moves the chains on after every change and every few seconds.
func (q *queue) chainLoop(ctx context.Context) {
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-q.chainWake:
		}
		if !q.leading() {
			continue
		}
		q.Lock()
		q.runChains(time.Now())
		q.Unlock()
	}
}

// specs keeps parsed descriptions of active runs.
func (q *queue) chainSpec(c *ChainRun) (*yaml.Node, Spec, error) {
	tree, err := parseDoc([]byte(c.Text))
	if err != nil {
		return nil, Spec{}, err
	}
	spec, err := decodeSpec(tree)
	return tree, spec, err
}

// stageValues is what a later stage can read about the finished ones.
func (q *queue) stageValues(c *ChainRun) map[string]any {
	out := map[string]any{}
	for _, s := range c.Stages {
		if !s.over() {
			continue
		}
		v := map[string]any{"status": s.Status, "by": s.By, "state": s.State, "error": s.Error, "job": s.Job, "output": s.Output, "folder": s.Folder, "branch": s.Branch}
		if s.Folder != "" {
			v["folder"] = "folder:" + s.Folder
		}
		files, names := []any{}, []any{}
		for _, f := range s.Files {
			files, names = append(files, f.File), append(names, f.Name)
		}
		v["files"], v["names"], v["count"] = files, names, len(files)
		if j, ok := q.find(s.Job); ok { // the files given to the stage, in their version
			inputs := []any{}
			for _, a := range j.Attach {
				inputs = append(inputs, a.File)
			}
			v["inputs"] = inputs
		}
		if len(files) > 0 {
			v["file"] = files[0]
		}
		var x any
		d := json.NewDecoder(strings.NewReader(s.Output))
		d.UseNumber()
		if text := strings.TrimSpace(s.Output); text != "" && !s.Cut && d.Decode(&x) == nil && !d.More() {
			v["json"] = plainNumbers(x)
		}
		if lines := strings.Split(strings.TrimRight(s.Output, "\r\n"), "\n"); s.Output != "" {
			list := []any{}
			for _, x := range lines {
				list = append(list, strings.TrimSuffix(x, "\r"))
			}
			v["lines"] = list
		}
		out[s.ID] = v
	}
	return out
}

func plainNumbers(v any) any {
	switch x := v.(type) {
	case json.Number:
		if f, err := x.Float64(); err == nil {
			return number(f)
		}
		return x.String()
	case []any:
		for i := range x {
			x[i] = plainNumbers(x[i])
		}
	case map[string]any:
		for k := range x {
			x[k] = plainNumbers(x[k])
		}
	}
	return v
}

func (c *ChainRun) runInfo() map[string]any {
	return map[string]any{"id": c.ID, "name": c.Name, "started": time.Unix(c.Started, 0).Format(time.RFC3339), "date": time.Unix(c.Started, 0).Format("2006-01-02")}
}

// safeValue keeps data of events and outputs from being read as a
// placeholder again.
func safeValue(v any) any {
	switch x := v.(type) {
	case string:
		return strings.ReplaceAll(x, "${{", "$ {{")
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = safeValue(x[i])
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k := range x {
			out[k] = safeValue(x[k])
		}
		return out
	}
	return v
}

func (q *queue) chainLook(c *ChainRun) func(string) (any, error) {
	values := q.stageValues(c)
	return func(expr string) (any, error) {
		steps := strings.Split(expr, ".")
		switch steps[0] {
		case "stages":
			if len(steps) < 2 || c.stage(steps[1]) == nil {
				return nil, errors.New("нет такого этапа: " + clipName(expr, 60))
			}
			if s := c.stage(steps[1]); len(s.Jobs) > 0 && len(steps) > 2 && steps[2] == "job" {
				return nil, errors.New("этап «" + s.ID + "» выполняется несколькими задачами: используйте его output, json или files")
			}
			if s := c.stage(steps[1]); s.Cut && len(steps) > 2 && (steps[2] == "output" || steps[2] == "json" || steps[2] == "lines") {
				if s.Job == "" {
					return nil, errors.New("вывод этапа «" + s.ID + "» больше 64 КиБ: укажите в нём merge.to и передайте файл через ${{ stages." + s.ID + ".files }}")
				}
				return nil, errors.New("вывод этапа «" + s.ID + "» больше 64 КиБ: передайте его через input.from: ${{ stages." + s.ID + ".job }} или сохраните в файл")
			}
			return safeValue(dig(any(values), steps[1:])), nil
		case "cluster":
			return safeValue(dig(any(q.clusterFacts(c.Owner)), steps[1:])), nil
		case "run":
			return safeValue(dig(any(c.runInfo()), steps[1:])), nil
		case "event":
			return safeValue(dig(any(c.Event), steps[1:])), nil
		case "params":
			return safeValue(dig(any(c.Params), steps[1:])), nil
		}
		return nil, errors.New("неизвестное значение " + clipName(expr, 60))
	}
}

// ready decides about a waiting stage: "wait", "run", or "skip" with the
// reason.
func (q *queue) stageReady(c *ChainRun, s Stage) (string, string, error) {
	succeeded, failed := 0, false
	for _, a := range s.After {
		id, branch := afterStage(a)
		p := c.stage(id)
		if p == nil {
			return "", "", errors.New("нет этапа " + id)
		}
		if !p.over() {
			return "wait", "", nil
		}
		switch {
		case p.State == "done" && p.Kind == "confirm" && branch == "" && p.Branch == "no": // declined: nothing follows by itself
		case p.State == "done" && (branch == "" || branch == p.Branch):
			succeeded++
		case p.State == "failed" && p.Continued:
			succeeded++
		case p.State == "failed" || p.State == "cancelled" || p.State == "skipped" && p.Error != "":
			failed = true
		}
	}
	if s.When != "" {
		env := exprEnv{look: q.chainLook(c), calls: exprCalls()}
		env.calls["success"] = func([]any) (any, error) { return !failed && (succeeded > 0 || len(s.After) == 0), nil }
		env.calls["failure"] = func([]any) (any, error) { return failed, nil }
		env.calls["always"] = func([]any) (any, error) { return true, nil }
		v, err := evalExpr(s.When, env)
		if err != nil {
			return "", "", fmt.Errorf("условие запуска: %w", err)
		}
		// After a failure only a stage that asks about it may run.
		if failed && !strings.Contains(s.When, "failure(") && !strings.Contains(s.When, "always(") {
			return "skip", "предыдущий этап завершился с ошибкой", nil
		}
		if !truth(v) {
			return "skip", "", nil
		}
		return "run", "", nil
	}
	if failed {
		return "skip", "предыдущий этап завершился с ошибкой", nil
	}
	if len(s.After) > 0 && succeeded == 0 {
		return "skip", "", nil
	}
	return "run", "", nil
}

// runChains moves every active run on. Called with q locked.
func (q *queue) runChains(now time.Time) {
	for _, id := range q.activeChains() {
		steps := 1
		for _, c := range q.Chains {
			if c.ID == id {
				steps += len(c.Stages)
			}
		}
		for range steps { // decisions may follow at once
			if !q.stepChain(id, now) {
				break
			}
		}
	}
}

func (q *queue) activeChains() []string {
	var out []string
	for _, c := range q.Chains {
		if c.State == "running" {
			out = append(out, c.ID)
		}
	}
	return out
}

// stepChain takes finished tasks into account and starts what is due. It
// reports whether something changed. Called with q locked.
func (q *queue) stepChain(id string, now time.Time) bool {
	c := q.chain(id)
	if c == nil || c.State != "running" {
		return false
	}
	_, spec, err := q.chainSpec(c)
	if err != nil {
		q.logErr(q.updateChain(id, func(c *ChainRun) { c.State, c.Error, c.Finished = "failed", clipName(err.Error(), 1000), now.Unix() }))
		return false
	}
	sent, unsent := q.sendBack(c, spec, now)
	if sent {
		return true
	}
	by := map[string]Stage{}
	for _, s := range spec.Stages {
		by[s.ID] = s
	}
	next := *c
	next.Stages = slices.Clone(c.Stages)
	changed := false
	set := func(i int, f func(*StageRun)) { f(&next.Stages[i]); changed = true }
	var start []string
	for i, s := range next.Stages {
		switch s.State {
		case "running":
			if s.Chain != "" {
				if f := q.finishNested(s.Chain, by[s.ID], now); f != nil {
					set(i, f)
				}
				continue
			}
			if s.Kind == "confirm" {
				if s.Until > 0 && now.Unix() >= s.Until {
					set(i, by[s.ID].Confirm.late(now))
				}
				continue
			}
			if s.Job == "" {
				start = append(start, s.ID) // an operation of Main; goes on after a restart
				continue
			}
			if slices.ContainsFunc(s.jobs(), func(id string) bool { j, ok := q.find(id); return ok && j.State == "pending" }) {
				continue
			}
			set(i, func(s *StageRun) {
				q.finishStage(s, by[s.ID], now)
				if x := unsent[s.ID]; x != "" && s.State == "failed" {
					s.Error = clipName(s.Error+"; "+x, 1000)
				}
			})
		case "waiting":
			what, why, err := q.stageReady(&next, by[s.ID])
			if next.Only == s.ID { // asked for by itself
				what, err = "run", nil
			}
			switch {
			case err != nil:
				set(i, func(s *StageRun) { s.State, s.Error, s.Finished = "failed", err.Error(), now.Unix() })
			case what == "skip":
				set(i, func(s *StageRun) { s.State, s.Error, s.Finished = "skipped", why, now.Unix() })
			case what == "run" && !next.Paused:
				start = append(start, s.ID)
			}
		}
	}
	done := !slices.ContainsFunc(next.Stages, func(s StageRun) bool { return !s.over() })
	if done {
		next.State, next.Finished, next.Error = "done", now.Unix(), ""
		for _, s := range next.Stages {
			if (s.State == "failed" || s.State == "cancelled") && !s.Continued {
				next.State = "failed"
				title := s.Name
				if title == "" {
					title = s.ID
				}
				next.Error = "Этап «" + title + "»: " + s.Error
				break
			}
		}
		changed = true
	}
	if changed {
		if err := q.updateChain(id, func(c *ChainRun) { *c = next }); err != nil {
			q.logErr(err)
			return false
		}
		if done {
			q.chainFinished(next)
		}
	}
	for _, sid := range start {
		if key := id + "/" + sid; !q.stageWork[key] {
			if q.stageWork == nil {
				q.stageWork = map[string]bool{}
			}
			q.stageWork[key] = true
			go q.startStage(id, sid)
		}
	}
	return changed && !done
}

func (q *queue) logErr(err error) {
	if err != nil {
		log.Print(err)
	}
}

// finishStage copies the results of its tasks into a stage. All of them have
// ended.
func (q *queue) finishStage(s *StageRun, spec Stage, now time.Time) {
	s.Finished = now.Unix()
	s.Note = ""
	if len(s.Jobs) > 0 {
		q.finishSeries(s, spec)
		return
	}
	j, found := q.find(s.Job)
	if !found {
		s.State, s.Error = "failed", "задача этапа удалена"
		return
	}
	s.Finished = j.Finished
	s.Files = slices.Clip(j.Outputs)
	s.setOutput(q.output(j))
	s.Cut = s.Cut || j.Full != ""
	if s.Output == "" && j.Pi != 0 {
		s.Output = fmt.Sprintf("%.15f", j.Pi)
	}
	switch j.State {
	case "done":
		s.State, s.Error = "done", ""
	case "cancelled":
		s.State, s.Error = "cancelled", "этап отменён"
	default:
		s.State, s.Error, s.Continued = "failed", clipName(j.Error, 1000), spec.OnError == "continue"
	}
}

// finishSeries: a stage of separate tasks is as good as the worst of them.
// Its output is a JSON list with the output of every task in order.
func (q *queue) finishSeries(s *StageRun, spec Stage) {
	s.State, s.Error, s.Files = "done", "", nil
	var broken []string
	cancelled, full := false, false
	for i, id := range s.Jobs {
		j, ok := q.find(id)
		switch {
		case !ok:
			broken = append(broken, fmt.Sprintf("вариант %d: задача удалена", i+1))
		case j.State == "cancelled":
			cancelled = true
		case j.State != "done":
			broken = append(broken, fmt.Sprintf("вариант %d: %s", i+1, j.Error))
		}
		s.Files = append(s.Files, j.Outputs...)
		full = full || j.Full != ""
	}
	s.setOutput(q.seriesOutput(s.Jobs))
	s.Cut = s.Cut || full
	switch {
	case len(broken) > 0:
		s.State, s.Error, s.Continued = "failed", clipName(strings.Join(broken, "; "), 1000), spec.OnError == "continue"
	case cancelled:
		s.State, s.Error = "cancelled", "этап отменён"
	}
}

func (q *queue) seriesOutput(ids []string) string {
	out, size := []string{}, 0
	for _, id := range ids {
		if size > maxStageOutput { // the rest would be cut off anyway
			break
		}
		j, _ := q.find(id)
		out = append(out, q.output(j))
		size += len(out[len(out)-1])
	}
	return textList(out)
}

func textList(out []string) string {
	for i := range out {
		out[i] = strings.TrimRight(out[i], "\r\n")
	}
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false) // programs read it, not a page
	e.Encode(out)
	return strings.TrimSpace(b.String())
}

func (s *StageRun) setOutput(text string) {
	s.Output, s.Cut, s.Full = text, false, ""
	if len(text) > maxStageOutput {
		s.Output, s.Cut = strings.ToValidUTF8(text[:maxStageOutput], ""), true
	}
}

func (q *queue) chainFinished(c ChainRun) {
	if c.Parent != "" {
		q.kickChains() // its stage is over
		return
	}
	q.stats.Chains++
	if c.Notify != "" {
		text := map[string]string{"done": "цепочка завершена", "failed": "цепочка завершилась с ошибкой. " + c.Error}[c.State]
		q.tellSafely(Project{Name: c.Name, Notify: c.Notify, Owner: c.Owner}, "chain-"+c.State, text)
	}
	if c.State == "failed" && c.Owner == "" && q.Settings.Notify != "" {
		q.tellCluster("chain-failed", "цепочка «"+c.Name+"» завершилась с ошибкой: "+strings.SplitN(c.Error, "\n", 2)[0])
	}
}

// tellSafely refuses inside addresses for notifications of users; it asks
// DNS, so it works in the background.
func (q *queue) tellSafely(p Project, event, text string) {
	if p.Owner == "" {
		q.tell(p, event, text, "")
		return
	}
	go func() {
		if privateURL(p.Notify) {
			log.Printf("notification of %s: inside address refused", p.Name)
			return
		}
		q.tell(p, event, text, "")
	}()
}

/* Starting a stage */

// limitError is a limit that frees up by itself, so the work may wait.
type limitError string

func (e limitError) Error() string { return string(e) }

// startStage runs outside the lock: a stage may need the network. Only the
// last step, which saves the task and the stage together, takes effect.
func (q *queue) startStage(chainID, stageID string) {
	defer func() {
		q.Lock()
		delete(q.stageWork, chainID+"/"+stageID)
		q.Unlock()
		q.kickChains()
	}()
	err := q.beginStage(chainID, stageID)
	if err == nil {
		return
	}
	now := time.Now()
	var busy limitError
	q.Lock()
	defer q.Unlock()
	q.logErr(q.updateChain(chainID, func(c *ChainRun) {
		s := c.stage(stageID)
		if s == nil || s.over() || s.Job != "" {
			return
		}
		if errors.As(err, &busy) && now.Unix()-c.Started < 7*86400 {
			s.Note = err.Error() // it will be tried again
			return
		}
		s.State, s.Started, s.Finished, s.Error, s.Note = "failed", max(s.Started, now.Unix()), now.Unix(), clipName(err.Error(), 1000), ""
		if _, spec, e := q.chainSpec(c); e == nil {
			for _, x := range spec.Stages {
				if x.ID == stageID {
					s.Continued = x.OnError == "continue"
				}
			}
		}
	}))
}

// stageLaunch puts the values of earlier stages into a stage. Called with q
// locked.
func (q *queue) stageLaunch(c *ChainRun, stageID string) (*launch, Stage, *yaml.Node, error) {
	tree, _, err := q.chainSpec(c)
	if err != nil {
		return nil, Stage{}, nil, err
	}
	var node *yaml.Node
	at := 0
	for i, s := range items(child(tree, "stages")) {
		if id := child(s, "id"); id != nil && id.Value == stageID {
			node, at = s, i
		}
	}
	if node == nil {
		return nil, Stage{}, nil, errors.New("этап не найден")
	}
	var errs specErrors
	full := expand(node, fmt.Sprintf("stages[%d]", at), evalOptions{look: q.chainLook(c), secret: func(string) bool { return false }}, &errs)
	var s Stage
	if len(errs) == 0 {
		fillInto(full, &s, fmt.Sprintf("stages[%d]", at), &errs)
	}
	if len(errs) > 0 {
		return nil, s, nil, errs
	}
	l := &launch{owner: c.Owner, author: c.Author, approved: c.Approved, template: c.Template, version: c.Version, chain: c.ID, stage: stageID, lineage: c.Lineage, project: c.Project}
	l.spec = Spec{Orbita: specVersion, Name: c.Name}
	return l, s, full, nil
}

func (q *queue) beginStage(chainID, stageID string) error {
	q.Lock()
	c := q.chain(chainID)
	if c == nil || c.State != "running" || c.stage(stageID) == nil || c.stage(stageID).over() || c.stage(stageID).Job != "" {
		q.Unlock()
		return nil
	}
	run := *c
	attempt := c.stage(stageID).Attempt + 1
	l, s, node, err := q.stageLaunch(&run, stageID)
	if err != nil {
		q.Unlock()
		return err
	}
	folder := path.Join(own("Цепочки"), strings.ReplaceAll(clipName(run.Name, 60), "/", "-"), run.ID[:8], stageID)
	if attempt > 1 {
		folder += own(fmt.Sprintf(" (попытка %d)", attempt))
	}
	finish := func(f func(*StageRun)) error {
		now := time.Now().Unix()
		return q.updateChain(chainID, func(c *ChainRun) {
			if x := c.stage(stageID); x != nil && !x.over() && x.Job == "" {
				x.State, x.Started, x.Finished, x.Attempt, x.Error, x.Note = "done", max(x.Started, now), now, attempt, "", ""
				f(x)
			}
		})
	}
	switch s.kind() {
	case "condition":
		defer q.Unlock()
		env := exprEnv{look: q.chainLook(&run), calls: exprCalls()}
		env.calls["success"] = func([]any) (any, error) { return true, nil }
		env.calls["failure"] = func([]any) (any, error) { return false, nil }
		env.calls["always"] = env.calls["success"]
		v, err := evalExpr(s.If, env)
		if err != nil {
			return fmt.Errorf("условие: %w", err)
		}
		branch := map[bool]string{true: "yes", false: "no"}[truth(v)]
		return finish(func(x *StageRun) { x.Branch, x.Output = branch, branch })
	case "notify":
		defer q.Unlock()
		to := s.Notify.To
		if to == "" {
			to = run.Notify
		}
		if to == "" && run.Owner == "" {
			to = q.Settings.Notify
		}
		if to == "" {
			return errors.New("не указан адрес уведомления: заполните его в этапе, в цепочке или в настройках кластера")
		}
		text := s.Notify.Text
		if text == "" {
			text = "этап «" + s.title() + "» выполнен"
		}
		// Saved first: a restart must not send it twice.
		if err := finish(func(x *StageRun) { x.Output = text }); err != nil {
			return err
		}
		q.tellSafely(Project{Name: run.Name, Notify: to, Owner: run.Owner}, "chain-stage", clipName(text, 3500))
		return nil
	case "files", "merge":
		q.Unlock()
		return q.stageFiles(run, s, finish)
	case "http":
		return q.stageHTTP(run, l, s, finish) // unlocks
	case "confirm":
		defer q.Unlock()
		return q.askPeople(run, s, attempt)
	case "template":
		t, v, err := q.templateForRun(s.Template, max(s.Version, run.Pins[s.ID]), run.runsAs())
		if pluginOf(s.Template) != "" {
			// Accepted with the chain, so it goes on after the plugin is
			// switched off or updated.
			t, v, err = q.pluginForRun(s.Template, max(s.Version, run.Pins[s.ID]), run.runsAs(), true)
		}
		if err != nil {
			q.Unlock()
			return err
		}
		l.template, l.version, l.author = t.ID, v.N, t.Owner
		// An approved chain vouches only for the version it names.
		l.approved = v.Approved > 0 || run.Approved && s.Version > 0
		l.doc = v.Text
		tree, err := parseDoc([]byte(v.Text))
		if err == nil {
			err = q.expandLaunch(l, tree, dropEmpty(s.Params))
		}
		if err == nil && l.spec.Task == nil {
			err = q.beginNested(run, l, s, attempt)
			q.Unlock()
			return err
		}
		if err != nil {
			q.Unlock()
			return err
		}
		l.spec.Schedule = nil
	default:
		l.spec.Task, l.node = s.Task, node
		l.params = run.Params
		if tree, _, err := q.chainSpec(&run); err == nil {
			if p := child(tree, "params"); p != nil { // names of secrets
				var errs specErrors
				fillInto(p, &l.spec.Params, "params", &errs)
			}
		}
	}
	q.Unlock()
	if l.spec.Task.Name == "" {
		l.spec.Task.Name = clipName(run.Name+": "+s.title(), 150)
	}
	if l.spec.Task.Result.Folder == "" {
		l.spec.Task.Result.Folder = folder
	}
	folder = strings.Trim(strings.TrimPrefix(l.spec.Task.Result.Folder, "folder:"), "/")
	_, err = q.begin(l, func(db *database, ids []string) error {
		db.Chains = slices.Clone(q.Chains)
		i := slices.IndexFunc(db.Chains, func(c ChainRun) bool { return c.ID == chainID })
		if i < 0 || db.Chains[i].State != "running" {
			return errors.New("цепочка остановлена")
		}
		c := db.Chains[i]
		c.Stages = slices.Clone(c.Stages)
		x := c.stage(stageID)
		if x == nil || x.over() || x.Job != "" {
			return errors.New("этап уже выполняется")
		}
		if len(ids) > 1 {
			x.Jobs = ids
		}
		x.State, x.Job, x.Started, x.Attempt, x.Folder, x.Note, x.Error = "running", ids[len(ids)-1], time.Now().Unix(), attempt, folder, "", ""
		db.Chains[i] = c
		return nil
	})
	return err
}

// dropEmpty lets a stage leave a question to its default.
func dropEmpty(m map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		if v != nil {
			out[k] = v
		}
	}
	return out
}

// stageFiles does what needs no device: joins results and works with files.
func (q *queue) stageFiles(run ChainRun, s Stage, finish func(func(*StageRun)) error) error {
	done := func(output string, files []OutputFile, folder string) error {
		q.Lock()
		defer q.Unlock()
		return finish(func(x *StageRun) { x.setOutput(output); x.Files, x.Folder = files, folder })
	}
	save := func(to, text string) ([]OutputFile, error) {
		name, ok := cleanStorePath(strings.TrimPrefix(to, "folder:"))
		if !ok || name == "" {
			return nil, errors.New("некорректный путь " + clipName(to, 100))
		}
		f, err := q.storeText(run.Owner, name, []byte(text))
		if err != nil {
			return nil, err
		}
		return []OutputFile{{Name: path.Base(name), File: f.ID, Size: f.Size}}, nil
	}
	if s.Merge != nil {
		return q.mergeStages(run, s, finish)
	}
	f := s.Files
	if f.Do == "write" {
		files, err := save(f.To, f.Text)
		if err != nil {
			return err
		}
		return done(files[0].Name, files, parentOf(strings.Trim(f.To, "/")))
	}
	q.Lock()
	viewer := &run.Owner
	if run.Owner == "" {
		viewer = nil
	}
	var list []StoredFile
	inside := map[string]string{} // folders of files below the chosen one
	for _, ref := range f.From {
		if ref == "" {
			continue
		}
		got, err := q.datasetFiles(q.fileRef(ref, run.Owner), run.Owner)
		if err != nil {
			q.Unlock()
			return err
		}
		if p, ok := strings.CutPrefix(ref, "folder:"); ok && f.Tree {
			if p, ok = cleanStorePath(p); ok {
				for _, x := range got {
					if _, twice := inside[x.ID]; !twice {
						inside[x.ID] = strings.Trim(strings.TrimPrefix(parentOf(x.Name), p), "/")
					}
				}
			}
		}
		list = append(list, got...)
	}
	var files []OutputFile
	err := q.checkPluginFiles(&run, list)
	to, _ := cleanStorePath(strings.TrimPrefix(f.To, "folder:"))
	for _, x := range list {
		if err != nil {
			break
		}
		o := OutputFile{Name: path.Base(x.Name), File: x.ID, Size: x.Size}
		if f.Do != "list" {
			to := path.Join(to, inside[x.ID])
			if f.Do != "delete" && parentOf(x.Name) == to && x.Owner == run.Owner {
				files = append(files, o)
				continue // it is there already
			}
			if _, err = q.fsAction(fsRequest{Action: f.Do, IDs: []string{x.ID}, To: to}, viewer, time.Now()); err != nil {
				break
			}
			if f.Do == "copy" {
				last := q.Files[len(q.Files)-1]
				o.File, o.Name = last.ID, path.Base(last.Name)
			}
		}
		if f.Do != "delete" {
			files = append(files, o)
		}
	}
	q.Unlock()
	if err != nil {
		return err
	}
	var names []string
	for _, x := range list {
		names = append(names, x.Name)
	}
	folder := ""
	if f.Do == "copy" || f.Do == "move" {
		folder = to
	}
	return done(strings.Join(names, "\n"), files, folder)
}

// storeText saves a small file made by Main.
func (q *queue) storeText(owner, name string, data []byte) (StoredFile, error) {
	return q.storeStream(owner, name, bytes.NewReader(data), int64(len(data)))
}

// storeStream saves a file made by Main; about is its size as far as known.
func (q *queue) storeStream(owner, name string, data io.Reader, about int64) (StoredFile, error) {
	q.Lock()
	copies := q.folderReplicas(owner, name)
	limit := q.storageLimit(owner)
	q.Unlock()
	if limit <= 0 {
		return StoredFile{}, errors.New("превышен лимит хранилища учётной записи")
	}
	f, err := q.upload(context.Background(), data, StoredFile{ID: randomID(), Name: name, Owner: owner, Replicas: copies, Created: time.Now().Unix()}, chunkSize(about, 0), limit)
	if err == nil {
		q.kickStorage()
	}
	return f, err
}

/* Control */

// chainAction controls a run. Called with q locked.
func (q *queue) chainAction(action, id, stage, output string, owner *string, now time.Time) (any, error) {
	c := q.chain(id)
	if c == nil || owner != nil && c.Owner != *owner {
		return nil, bad("Запуск цепочки не найден")
	}
	_, spec, err := q.chainSpec(c)
	if err != nil {
		return nil, bad("Описание этой цепочки не удаётся прочитать: " + err.Error())
	}
	stop := func(ids []string) {
		for _, id := range ids {
			if j, ok := q.find(id); ok && j.State == "pending" {
				if _, err := q.action(request{Action: "cancel", ID: id}, now); err != nil {
					log.Print(err)
				}
			}
		}
	}
	var jobs []string
	for _, s := range c.Stages {
		if s.State == "running" {
			jobs = append(jobs, s.jobs()...)
		}
	}
	switch action {
	case "chain-cancel":
		if c.State != "running" {
			return nil, bad("Цепочка уже завершена")
		}
		err := q.updateChain(id, func(c *ChainRun) {
			c.State, c.Finished, c.Paused = "cancelled", now.Unix(), false
			for i := range c.Stages {
				if !c.Stages[i].over() {
					c.Stages[i].State, c.Stages[i].Finished = "cancelled", now.Unix()
				}
			}
		})
		if err != nil {
			return nil, err
		}
		stop(jobs)
		for _, x := range q.nestedOf(id) {
			if _, err := q.chainAction(action, x, "", "", nil, now); err != nil && !isBad(err) {
				return nil, err
			}
		}
		return true, nil
	case "chain-pause", "chain-resume":
		if c.State != "running" {
			return nil, bad("Цепочка уже завершена")
		}
		pause := action == "chain-pause"
		if err := q.updateChain(id, func(c *ChainRun) { c.Paused = pause }); err != nil {
			return nil, err
		}
		for _, j := range jobs {
			if _, err := q.action(request{Action: map[bool]string{true: "hold", false: "release"}[pause], ID: j}, now); err != nil && !isBad(err) {
				return nil, err
			}
		}
		for _, x := range q.nestedOf(id) {
			if _, err := q.chainAction(action, x, "", "", nil, now); err != nil && !isBad(err) {
				return nil, err
			}
		}
		q.kickChains()
		return true, nil
	case "chain-retry":
		if c.Only != "" && stage != c.Only {
			return nil, bad("В этом запуске выполняется только один этап. Запустите цепочку целиком")
		}
		// The stage and everything that depends on it run again; other
		// branches keep their results.
		if c.stage(stage) == nil {
			return nil, bad("Этап не найден")
		}
		if err := q.pluginChainOpen(c, spec); err != nil {
			return nil, err
		}
		again := map[string]bool{stage: true}
		for _, s := range spec.Stages {
			if ancestors(spec.Stages, s.ID)[stage] {
				again[s.ID] = true
			}
		}
		for id := range ancestors(spec.Stages, stage) {
			if p := c.stage(id); !p.over() {
				return nil, bad("Сначала должен завершиться предыдущий этап «" + p.ID + "»")
			} else if p.State == "cancelled" || p.State == "failed" && !p.Continued {
				return nil, bad("Предыдущий этап «" + p.ID + "» не выполнен: повторите цепочку с него")
			}
		}
		jobs = nil
		var nested []string
		for _, s := range c.Stages {
			if again[s.ID] && s.State == "running" {
				jobs = append(jobs, s.jobs()...)
				if s.Chain != "" {
					nested = append(nested, s.Chain)
				}
			}
		}
		for _, x := range nested {
			if _, err := q.chainAction("chain-cancel", x, "", "", nil, now); err != nil && !isBad(err) {
				return nil, err
			}
		}
		err := q.updateChain(id, func(c *ChainRun) {
			c.State, c.Finished, c.Error, c.Paused = "running", 0, "", false
			for i, s := range c.Stages {
				if again[s.ID] && (c.Only == "" || s.ID == c.Only) {
					c.Stages[i] = StageRun{ID: s.ID, Name: s.Name, Kind: s.Kind, State: "waiting", Attempt: s.Attempt}
				}
			}
		})
		if err != nil {
			return nil, err
		}
		stop(jobs)
		q.kickChains()
		return true, nil
	case "chain-skip":
		if c.State != "running" { // the stages after it would start anew
			if err := q.pluginChainOpen(c, spec); err != nil {
				return nil, err
			}
		}
		s := c.stage(stage)
		if s == nil || s.State == "done" || s.State == "skipped" && s.Error == "" {
			return nil, bad("Пропустить можно невыполненный этап")
		}
		// Later stages must not be left without data they read.
		uses := map[string]bool{}
		for _, x := range spec.Stages {
			b, _ := json.Marshal(stageText(x))
			for _, m := range regexp.MustCompile(`stages\.`+regexp.QuoteMeta(stage)+`\.([a-z]+)`).FindAllStringSubmatch(string(b), -1) {
				uses[m[1]] = true
			}
			if x.Merge != nil && slices.ContainsFunc(x.After, func(a string) bool { p, _ := afterStage(a); return p == stage }) {
				uses["output"] = true
			}
		}
		delete(uses, "state")
		delete(uses, "error")
		for _, k := range []string{"files", "file", "folder", "names", "count", "job"} {
			if uses[k] && len(s.Files) == 0 {
				return nil, bad("Следующим этапам нужны файлы этого этапа, поэтому пропустить его нельзя. Повторите этап")
			}
		}
		if len(uses) > 0 && output == "" && s.Output == "" {
			return nil, badAt("Output", "Последующие этапы используют результат этого этапа. Введите значение результата")
		}
		tasks := s.jobs()
		if s.Chain != "" && s.State == "running" {
			if _, err := q.chainAction("chain-cancel", s.Chain, "", "", nil, now); err != nil && !isBad(err) {
				return nil, err
			}
		}
		err := q.updateChain(id, func(c *ChainRun) {
			c.State, c.Finished, c.Error = "running", 0, ""
			x := c.stage(stage)
			x.State, x.Error, x.Note, x.Finished, x.Continued, x.Job, x.Jobs, x.Chain = "done", "", "пропущен вручную", now.Unix(), false, "", nil, ""
			if x.Kind == "confirm" {
				x.Branch = "yes"
			}
			if output != "" {
				x.setOutput(output)
			}
			// Stages skipped because of this one get another chance.
			for i, y := range c.Stages {
				if y.State == "skipped" && y.Error != "" && ancestors(spec.Stages, y.ID)[stage] {
					c.Stages[i] = StageRun{ID: y.ID, Name: y.Name, Kind: y.Kind, State: "waiting", Attempt: y.Attempt}
				}
			}
		})
		if err != nil {
			return nil, err
		}
		stop(tasks)
		q.kickChains()
		return true, nil
	case "chain-delete":
		if c.State == "running" {
			return nil, bad("Сначала отмените цепочку")
		}
		gone := map[string]bool{id: true}
		for list := []string{id}; len(list) > 0; list = list[1:] { // with the chains inside
			for _, x := range q.Chains {
				if x.Parent == list[0] && x.State != "running" {
					gone[x.ID] = true
					list = append(list, x.ID)
				}
			}
		}
		return true, q.dropChains(gone)
	}
	return nil, bad("Неизвестное действие")
}

func (q *queue) dropChains(gone map[string]bool) error {
	db := q.database
	var mods []string
	db.Chains = nil
	for _, c := range q.Chains {
		if gone[c.ID] {
			mods = append(mods, c.Modules...)
		} else {
			db.Chains = append(db.Chains, c)
		}
	}
	if err := q.save(db); err != nil {
		return err
	}
	for _, m := range mods {
		q.removeUnusedModule(m)
	}
	return nil
}

// chainJobs are tasks of active chains: later stages may read them.
func (q *queue) chainJobs(need map[string]bool) {
	for _, c := range q.Chains {
		if c.State == "running" {
			for _, s := range c.Stages {
				for _, id := range s.jobs() {
					need[id] = true
				}
			}
		}
	}
}

/* Views */

type stageView struct {
	ID, State string
	Name      string   `json:",omitempty"`
	Kind      string   `json:",omitempty"`
	Job       string   `json:",omitempty"`
	Jobs      []string `json:",omitempty"`
	Started   int64    `json:",omitempty"`
	Finished  int64    `json:",omitempty"`
	Note      string   `json:",omitempty"`
	Until     int64    `json:",omitempty"`
}

type chainView struct {
	ID, Name, Owner, State string
	Paused                 bool   `json:",omitempty"`
	Template               string `json:",omitempty"`
	Origin                 string `json:",omitempty"`
	Project                string `json:",omitempty"`
	Error                  string `json:",omitempty"`
	Parent                 string `json:",omitempty"`
	Only                   string `json:",omitempty"`
	Created                int64
	Finished               int64 `json:",omitempty"`
	Stages                 []stageView
}

func (q *queue) chainViews(owner *string) []chainView {
	out := []chainView{}
	for _, c := range q.Chains {
		if owner != nil && c.Owner != *owner {
			continue
		}
		v := chainView{ID: c.ID, Name: c.Name, Owner: c.Owner, State: c.State, Paused: c.Paused, Template: c.Template, Origin: c.Origin, Project: c.Project, Error: c.Error, Parent: c.Parent, Only: c.Only, Created: c.Created, Finished: c.Finished}
		for _, s := range c.Stages {
			v.Stages = append(v.Stages, stageView{s.ID, s.State, s.Name, s.Kind, s.Job, s.Jobs, s.Started, s.Finished, s.Note, s.Until})
		}
		out = append(out, v)
	}
	return out
}

// chainDetail is a run with its graph. The program text is left out for
// those who may only run its template. Called with q locked.
func (q *queue) chainDetail(id string, owner *string, viewer string) (any, error) {
	c := q.chain(id)
	if c == nil || owner != nil && c.Owner != *owner {
		return nil, bad("Запуск цепочки не найден")
	}
	_, spec, err := q.chainSpec(c)
	if err != nil {
		return nil, err
	}
	type graphStage struct {
		ID, Title, Kind string
		After           []string
		When, If        string
		X, Y            float64
		StageRun
	}
	run := *c
	run.Text, run.Doc, run.Modules = "", "", nil
	out := struct {
		ChainRun
		Graph  []graphStage
		Source bool
		// Asked are the questions the parameters answer.
		Asked []Param `json:",omitempty"`
	}{ChainRun: run, Source: !q.templateHidden(c.Template, viewer), Asked: spec.Params}
	for _, s := range spec.Stages {
		if r := c.stage(s.ID); r != nil {
			out.Graph = append(out.Graph, graphStage{ID: s.ID, Title: s.title(), Kind: s.kind(), After: s.After, When: s.When, If: s.If, X: s.X, Y: s.Y, StageRun: *r})
		}
	}
	return out, nil
}
