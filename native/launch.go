package main

// Starting work from a description: a file, the form of the panel, a
// template, a rule or a stage of a chain. Every way ends in the same checks
// of rights, quotas and parameters as a plain submission.

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// TaskExtra are parameters of tasks added after 1.8.
type TaskExtra struct {
	// Git is where the program came from, with the exact commit.
	Git *GitSource `json:",omitempty"`
	// Folder is the working folder inside the project, Setup prepares the
	// project once, Tools must be present on the device.
	Folder string   `json:",omitempty"`
	Setup  string   `json:",omitempty"`
	Tools  []string `json:",omitempty"`
	// Secrets are IDs by variable; SecretEnv carries the values to the agent
	// and is never stored.
	Secrets   map[string]string `json:",omitempty"`
	SecretEnv map[string]string `json:",omitempty"`
	Mounts    []MountSpec       `json:",omitempty"`
	// Stdout "data": only stdout is the result, stderr goes to the log.
	Stdout string `json:",omitempty"`
	// Vars are the named values of this run.
	Vars        map[string]string `json:",omitempty"`
	Retry       *RetrySpec        `json:",omitempty"`
	Checkpoints bool              `json:",omitempty"`
	// Project groups tasks and series for comparison.
	Project string `json:",omitempty"`
	// Trial runs show how a task will work; they start nothing else.
	Trial bool `json:",omitempty"`
	// Template and its version, with the answers, when the task came from one.
	Template        string         `json:",omitempty"`
	TemplateVersion int            `json:",omitempty"`
	Params          map[string]any `json:",omitempty"`
	// Chain and Stage: the run of a chain this task belongs to.
	Chain string `json:",omitempty"`
	Stage string `json:",omitempty"`
	// GPUCount cards of GPUModel, or the particular card GPUIndex.
	GPUCount int    `json:",omitempty"`
	GPUModel string `json:",omitempty"`
	GPUIndex string `json:",omitempty"`
	// GPUVendors are the makers of cards the program can use, or "any"; none
	// means NVIDIA.
	GPUVendors []string `json:",omitempty"`
	// GPUCards are the cards Main assigned to this run.
	GPUCards []int `json:",omitempty"`
	// PartID names a part made by a splitter, Weight is its share of the work
	// and Near the chunks it reads: a device that has them goes first.
	PartID string   `json:",omitempty"`
	Weight float64  `json:",omitempty"`
	Near   []string `json:",omitempty"`
	// ParamFile is JSON the run finds in the file CLUSTER_PARAMS names.
	ParamFile string `json:",omitempty"`
	// Plugin the task runs a tool of, in one of its versions (pluginrun.go).
	Plugin *PluginRun `json:",omitempty"`
	// Entry is the script to start in the archive of a program of several
	// files. Variants are other ways to do the work, on some systems or in
	// WebAssembly (variants.go); Engine is the interpreter for the latter.
	Entry    string        `json:",omitempty"`
	Variants []TaskVariant `json:",omitempty"`
	Engine   string        `json:",omitempty"`
}

// needsNew tells whether an agent must know parameters newer than 1.8.
func (x TaskExtra) needsNew() bool {
	return x.Folder != "" || x.Setup != "" || len(x.Tools) > 0 || len(x.Secrets) > 0 || len(x.Mounts) > 0 || x.Stdout == "data" || x.Checkpoints ||
		x.GPUCount > 1 || x.GPUModel != "" || x.GPUIndex != ""
}

// Editor languages: the name of the file with the code of a stage.
var codeFiles = map[string]string{"py": "main.py", "js": "main.js", "ts": "main.ts", "sh": "main.sh", "ps1": "main.ps1", "go": "main.go", "rb": "main.rb", "php": "main.php"}
var codeNames = []string{"py", "js", "ts", "sh", "ps1", "go", "rb", "php"}

// codeCommands start code of the panel. Python and PowerShell have none: the
// device knows which of their versions it has.
var codeCommands = map[string]string{"js": "node ", "ts": "node --experimental-strip-types --no-warnings ", "sh": "sh ", "rb": "ruby ", "php": "php "}

// launch is work ready to be started.
type launch struct {
	owner string // who runs it, "" the administrator
	node  *yaml.Node
	spec  Spec
	doc   string // the description to repeat or edit later
	// author owns the secrets a template names itself.
	author   string
	template string
	version  int
	params   map[string]any
	// approved: the code was approved, so its runner needs no right to run
	// programs of their own.
	approved  bool
	requestID string
	check     bool
	trial     *trialPick
	binary    []byte
	hasBinary bool
	name      string
	chain     string // run of a chain and its stage
	stage     string
	// parent is the run this chain is a stage of; only is the one stage to
	// run, given the state of the others, taken from another run.
	parent, parentStage string
	only, from          string
	given               []StageRun
	// commit is what the branch pointed at when the launch began.
	fetched *gitFetched
	event   map[string]any
	project string
	origin  string
	lineage []string
	// sum tells two requests with one RequestID apart; pins are versions of
	// the templates of stages to keep.
	sum  string
	pins map[string]int
	// parts is the manifest of the task, read before the launch.
	parts *fetchedManifest
}

// fromOutside drops what only Main itself may set.
func (x TaskExtra) fromOutside() TaskExtra {
	x.SecretEnv, x.Template, x.TemplateVersion, x.Params, x.Chain, x.Stage, x.GPUCards, x.Git, x.Vars = nil, "", 0, nil, "", "", nil, nil, nil
	x.PartID, x.Weight, x.Near, x.Plugin, x.ParamFile = "", 0, nil, nil, ""
	x.Entry, x.Variants, x.Engine = "", nil, ""
	return x
}

// checkExtra checks the newer parameters of a task. Called with q locked.
func (q *queue) checkExtra(t *Task, user *Tenant) error {
	owner := ""
	if user != nil {
		owner = user.ID
	}
	if !relPath(t.Folder) {
		return badAt("Folder", "Рабочая папка указывается относительно проекта")
	}
	if len(t.Setup) > 4096 || strings.ContainsRune(t.Setup, 0) {
		return badAt("Setup", "Команда подготовки — до 4096 символов")
	}
	if t.Setup != "" && t.Kind != "program" {
		return badAt("Setup", "Подготовка нужна только программам")
	}
	if len(t.Tools) > 20 {
		return badAt("Tools", "Требований к устройству — до 20")
	}
	for _, x := range t.Tools {
		if !validTool(x) {
			return badAt("Tools", "Требование вида python>=3.12, node==22 или ffmpeg, а не «"+clipName(x, 60)+"»")
		}
	}
	for name, id := range t.Secrets {
		s := q.secretByID(id)
		if !envName.MatchString(name) || s == nil || t.Template == "" && t.Chain == "" && !s.usable(owner) {
			return badAt("Secrets", "Секрет для переменной "+clipName(name, 60)+" не найден или недоступен")
		}
	}
	if len(t.Mounts) > 10 {
		return badAt("Mounts", "Папок хранилища — до 10")
	}
	for i, m := range t.Mounts {
		p, ok := cleanStorePath(strings.TrimPrefix(m.Folder, "folder:"))
		if !ok || p == "" || m.Path != "" && !relPath(strings.TrimPrefix(m.Path, "/")) {
			return badAt("Mounts", "Укажите папку хранилища и путь для неё")
		}
		if t.Kind != "program" && t.Kind != "image" {
			return badAt("Mounts", "Папки хранилища подключаются к программам и контейнерам")
		}
		t.Mounts[i].Folder = p
	}
	if t.GPUCount < 0 || t.GPUCount > 64 || t.GPUCount > 1 && !t.GPU || len(t.GPUModel) > 100 || len(t.GPUIndex) > 100 {
		return badAt("GPUMiB", "Некорректный запрос видеокарт")
	}
	if vendors, err := cleanVendors(t.GPUVendors); err != nil {
		return badAt("GPUVendors", err.Error())
	} else if len(vendors) > 0 && !t.GPU {
		return badAt("GPUVendors", "Производитель указывается вместе с запросом видеокарты")
	} else {
		t.GPUVendors = vendors
	}
	if t.Stdout != "" && t.Stdout != "data" {
		return badAt("Stdout", "Вывод — data или пусто")
	}
	if utf8.RuneCountInString(t.Project) > 100 || strings.ContainsAny(t.Project, "\n\r\x00") {
		return badAt("Project", "Название проекта — до 100 символов")
	}
	return nil
}

// isHeld: the owner asked not to give out more work of this task. Called
// with q locked.
func (q *queue) isHeld(j Job) bool {
	if j.Parent == "" {
		return j.Held
	}
	i := q.position(j.Parent)
	return i >= 0 && q.Jobs[i].Held
}

// templateHidden: the user may run the template but not see its source.
// Called with q locked.
func (q *queue) templateHidden(id, viewer string) bool {
	if id == "" || viewer == "" {
		return false
	}
	t, ok := q.template(id)
	return !ok || !q.templateRight(t, viewer, "view")
}

// trialPick chooses the one run of a trial: by number from 1, or a file.
type trialPick struct {
	Index int
	File  string
}

// maxParamFile bounds the parameters kept with every task.
const maxParamFile = 256 << 10

func (l *launch) request(q *queue, now time.Time) (request, error) {
	return l.taskRequest(q, *l.spec.Task, "task", l.node, now)
}

// taskRequest turns a described task into a submission. Called with q locked.
func (l *launch) taskRequest(q *queue, s TaskSpec, at string, n *yaml.Node, now time.Time) (request, error) {
	fail := func(field, text string) error { return specErrors{{lineOf(n, at+"."+field), at + "." + field, text}} }
	var r request
	p, in, d, e, res := s.Program, s.Input, s.Distribute, s.Environment, s.Resources
	t := &r.Task
	t.Name = s.Name
	if t.Name == "" {
		t.Name = l.spec.Name
	}
	if l.name != "" {
		t.Name = l.name
	}
	each := Resources{max(1, res.CPU), res.Memory}
	if each.MiB == 0 {
		each.MiB = 512
	}
	t.DiskMiB, t.Target, t.Labels, t.OS = res.Disk, res.Device, res.Labels, res.OS
	if t.Timeout = res.Timeout; t.Timeout == 0 {
		t.Timeout = 600
	}
	if g := res.GPU; g != nil {
		t.setGPU(g)
	}
	t.Retries, t.Priority, t.After, t.Retry, t.Checkpoints = s.Control.Retries, s.Control.Priority, slices.Clone(s.Control.After), s.Control.Retry, s.Control.Checkpoints
	if t.Project = s.Control.Project; t.Project == "" {
		t.Project = l.project
	}
	t.Notify, t.OutputDir = s.Result.Notify, strings.Trim(strings.TrimPrefix(s.Result.Folder, "folder:"), "/")
	if s.Result.Stdout == "data" {
		t.Stdout = "data"
	}
	t.Packages, t.Setup, t.Tools, t.Mounts = e.Packages, e.Setup, e.Tools, e.Mounts
	t.Env = maps.Clone(e.Env)
	t.Folder = strings.Trim(p.Folder, "/")
	t.Template, t.TemplateVersion, t.Params = l.template, l.version, l.params
	t.Chain, t.Stage = l.chain, l.stage
	r.approved = l.approved

	switch {
	case p.Code != "":
		lang := p.Language
		if lang == "" {
			if lang = editorOf(p.File); lang == "" {
				lang = "py"
			}
		}
		if err := p.pack(&r, lang); err != nil {
			return r, err
		}
	case p.Git != nil:
		g := *p.Git
		t.Kind, t.File, t.Command = "program", "repo.zip", p.Command
		if l.fetched != nil {
			g.SHA, r.useModule = l.fetched.sha, l.fetched.module
		} else if l.check {
			r.HasBinary = true
		} else {
			return r, errors.New("the repository was not fetched")
		}
		t.Git = &g
	case p.Module != "" || p.Job != "" || p.File != "":
		t.Kind, t.File, t.Command = "program", cleanFile(p.File), p.Command
		switch {
		case p.Module != "":
			if !l.moduleAllowed(q, p.Module) {
				return r, fail("program.module", "программа не найдена: загрузите файл заново")
			}
			r.useModule = p.Module
		case p.Job != "":
			j, ok := q.find(p.Job)
			if !ok || j.Module == "" || l.owner != "" && j.Owner != l.owner || q.sourceHidden(j, l.owner) {
				return r, fail("program.job", "задача с этой программой не найдена")
			}
			if r.useModule = j.Module; p.File == "" {
				t.File = j.File
			}
			if t.Kind = j.Kind; t.Kind == "wasm" {
				t.File = "main.wasm"
			}
			t.Editor = j.Editor
		default:
			if r.Binary, r.HasBinary = l.binary, l.hasBinary; len(r.Binary) == 0 && !r.HasBinary {
				return r, fail("program.file", "приложите файл программы")
			}
		}
		if strings.HasSuffix(strings.ToLower(t.File), ".wasm") {
			t.Kind, t.File, t.Command = "wasm", "", ""
		}
	case p.Image != "":
		t.Kind, t.Image, t.Args, t.Workdir = "image", p.Image, slices.Clone(p.Args), p.Workdir
		if p.Command != "" {
			args, err := splitCommand(p.Command)
			if err != nil {
				return r, fail("program.command", err.Error())
			}
			t.Args = append(args, t.Args...)
		}
	case p.Profile != "":
		t.Kind, t.Profile = "local", p.Profile
	case p.Search != nil:
		t.Kind, t.Pattern, t.Count = "grep", p.Search.Text, p.Search.Count
	case p.Pi != nil:
		t.Kind, t.Steps = "pi", p.Pi.Steps
		if t.Steps == 0 {
			t.Steps = 2_000_000_000
		}
	}

	if p.Code == "" && len(p.Systems) > 0 {
		if err := p.pack(&r, ""); err != nil {
			return r, err
		}
	}

	// Values of parameters reach programs as PARAM_NAME.
	if t.Kind == "program" || t.Kind == "image" || t.Kind == "local" {
		if e.ParamsFile {
			if t.Kind == "local" {
				return r, fail("environment.params_file", "файл параметров получают программы и контейнеры")
			}
			given := maps.Clone(l.params)
			if given == nil {
				given = map[string]any{}
			}
			for _, p := range l.spec.Params {
				if p.Type == "secret" {
					delete(given, p.Name)
				}
			}
			b, err := json.Marshal(given)
			if err != nil {
				return r, err
			}
			if len(b) > maxParamFile {
				return r, fail("environment.params_file", fmt.Sprintf("параметры занимают больше %d КиБ: передайте их файлом хранилища", maxParamFile>>10))
			}
			t.ParamFile = string(b)
		} else if len(l.params) > 0 {
			if t.Env == nil {
				t.Env = map[string]string{}
			}
			secret := map[string]bool{}
			for _, p := range l.spec.Params {
				secret[p.Name] = p.Type == "secret"
			}
			for k, v := range l.params {
				if name := "PARAM_" + strings.ToUpper(k); !secret[k] && t.Env[name] == "" {
					t.Env[name] = clip(plainText(v), 8<<10)
				}
			}
		}
		for name, ref := range e.Secrets {
			if !envName.MatchString(name) {
				return r, fail("environment.secrets."+name, "некорректное имя переменной")
			}
			who, mine := l.author, false
			if ref, mine = strings.CutPrefix(ref, runnerSecret); mine {
				who = l.owner
			}
			if ref == "" {
				continue // an optional secret left empty
			}
			sec := q.secretFor(ref, who)
			if sec == nil {
				return r, fail("environment.secrets."+name, "секрет «"+clip(ref, 64)+"» не найден или недоступен")
			}
			if t.Secrets == nil {
				t.Secrets = map[string]string{}
			}
			t.Secrets[name] = sec.ID
		}
	} else if e.ParamsFile {
		return r, fail("environment.params_file", "файл параметров получают программы и контейнеры")
	} else if len(e.Secrets) > 0 {
		return r, fail("environment.secrets", "секреты получают только программы и контейнеры")
	}
	if err := q.markPlugin(l, &r); err != nil {
		return r, err
	}
	r.manifest = in.Manifest

	for _, f := range e.Files {
		if f != "" {
			r.AttachIDs = append(r.AttachIDs, q.fileRef(f, l.owner))
		}
	}
	for _, f := range e.Streams {
		if f != "" {
			r.StreamIDs = append(r.StreamIDs, q.fileRef(f, l.owner))
		}
	}
	// Input decides how many runs there are.
	limit := limits().Queue // what the queue holds
	tooMany := func(field string, n int) error {
		return fail(field, fmt.Sprintf("число запусков: %d, предел очереди: %d", n, limit))
	}
	many := false
	switch {
	case in.Matrix != nil:
		axes, err := matrixAxes(in.Matrix, at+".input.matrix")
		if err != nil {
			return r, err
		}
		n := combinations(axes)
		if n > limit {
			return r, tooMany("input.matrix", n)
		}
		lists := make([][]string, len(axes))
		for i, a := range axes {
			lists[i] = a.values()
		}
		for i := range n {
			c := combination(axes, lists, i)
			vars := map[string]string{}
			for k, a := range axes {
				vars[a.name] = c[k]
			}
			r.Batch, r.vars = append(r.Batch, runLine(c)), append(r.vars, vars)
		}
		var columns []string
		for _, a := range axes {
			columns = append(columns, a.name)
		}
		nameColumns(&r, columns)
		many = true
	case in.Rows != nil:
		columns, rows, err := tableRows(in.Rows, at+".input.rows")
		if err != nil {
			return r, err
		}
		if len(rows) > limit {
			return r, tooMany("input.rows", len(rows))
		}
		for _, row := range rows {
			vars := map[string]string{}
			for k, name := range columns {
				vars[name] = row[k]
			}
			r.Batch, r.vars = append(r.Batch, runLine(row)), append(r.vars, vars)
		}
		nameColumns(&r, columns)
		many = true
	case in.Range != nil:
		n, err := in.Range.count()
		if err != nil {
			return r, fail("input.range", err.Error())
		}
		if n > limit {
			return r, tooMany("input.range", n)
		}
		r.Batch, many = in.Range.values(), true
	case len(in.Values) > 0:
		if len(in.Values) > limit {
			return r, tooMany("input.values", len(in.Values))
		}
		for _, v := range in.Values {
			r.Batch = append(r.Batch, plainText(v))
		}
		many = true
	case len(in.Files) > 0:
		refs := []string{}
		for _, f := range in.Files {
			if f != "" {
				refs = append(refs, q.fileRef(f, l.owner))
			}
		}
		if len(refs) == 0 {
			return r, fail("input.files", "выберите файлы хранилища")
		}
		if t.Dataset, t.PerFile = refs[0], in.PerFile; len(refs) > 1 {
			t.Dataset = "files:" + strings.Join(refs, ",")
		}
		many = true
	case in.From != "":
		t.InputFrom = in.From
	case in.Manifest != "":
		if l.parts == nil {
			return r, errNoManifest
		}
		var err error
		if r.parts, err = l.parts.plan(q, l.owner); err != nil {
			return r, fail("input.manifest", err.Error())
		}
		r.eachPart = partEach{each, t.DiskMiB, t.Timeout}
		r.variants, r.partsAtOnce = l.parts.Variants, d.Parallel
		many = true
	default:
		t.Input = in.Text
	}
	if t.Kind == "pi" {
		many = true
		r.Parts = p.Pi.Parts
	}
	// Splitting. One value is one plain run.
	mode := d.Mode
	if mode == "" {
		mode = map[bool]string{true: "parts", false: "single"}[many]
	}
	if mode == "parts" && !many && strings.Count(strings.TrimSpace(in.Text), "\n") > 0 {
		for _, line := range strings.Split(in.Text, "\n") {
			if strings.TrimSpace(line) != "" {
				r.Batch = append(r.Batch, strings.TrimSuffix(line, "\r"))
			}
		}
		t.Input, many = "", true
	}
	if len(r.Batch) > limit {
		return r, tooMany("input", len(r.Batch))
	}
	if mode == "single" && many && len(r.Batch) != 1 {
		return r, fail("distribute.mode", "для нескольких запусков нужен режим parts или separate")
	}
	if l.trial != nil {
		if err := l.pickTrial(q, &r); err != nil {
			return r, err
		}
	}
	if len(r.Batch) == 1 && t.Dataset == "" && t.Kind != "pi" {
		t.Input = r.Batch[0]
		if r.vars != nil {
			t.Vars = r.vars[0]
			t.Env = withVars(t.Env, t.Vars)
		}
		r.Batch, r.vars, mode = nil, nil, "single"
	} else if many && mode == "separate" && t.Dataset == "" {
		r.Mode = "parallel"
	} else if many {
		mode = "parts"
	}
	switch mode {
	case "single":
		r.Mode = "single"
		t.Resources = each
	case "separate":
		if r.Mode != "parallel" {
			return r, fail("distribute.mode", "отдельными задачами запускаются только значения")
		}
		t.Resources = each
		if r.seriesMax = d.Parallel; r.seriesMax >= len(r.Batch) {
			r.seriesMax = 0
		}
	default:
		r.Mode = "distributed"
		conc := d.Parallel
		n := len(r.Batch) + len(r.parts)
		if n == 0 {
			n = limits().Queue
		}
		if conc == 0 || conc > n {
			conc = n
		}
		r.PartCPU, r.PartMiB = each.CPU, each.MiB
		t.Resources = Resources{min(4096, conc*each.CPU), min(1<<30, conc*each.MiB)}
		r.Merge, r.KeepGoing, r.NoSpec, r.Mesh = d.Merge, d.KeepGoing, d.NoCopies, d.Exchange
	}
	if s := l.spec.Schedule; s != nil && l.trial == nil && l.chain == "" && s.Cron != "" {
		r.Cron, r.scheduleOptions = s.Cron, scheduleOptions{s.Zone, s.Overlap, s.Later}
	}
	if r.parts != nil {
		r.countParts() // again when a variant is chosen
	}
	if l.trial != nil {
		t.Trial, t.Notify, t.After, t.Priority = true, "", nil, max(t.Priority, 1)
		t.Name = clipName(t.Name, 100) + own(" (проба)")
		t.OutputDir = own("Пробные запуски") + "/" + strings.ReplaceAll(clipName(t.Name, 60), "/", "-")
		if t.Kind == "program" || t.Kind == "image" {
			t.Env = withEnv(t.Env, "CLUSTER_TRIAL", "1")
		}
	}
	r.origin, r.lineage = l.origin, l.lineage
	if l.template == "" && l.chain == "" && (len(l.doc) <= 64<<10 || l.trial != nil) {
		r.doc = l.doc
	}
	r.RequestID = l.requestID
	return r, nil
}

// nameColumns names the values of the runs and lets a command use {name}.
func nameColumns(r *request, columns []string) {
	r.columns = columns
	t := &r.Task
	for k, name := range columns {
		mark, column := "{"+name+"}", fmt.Sprintf("{%d}", k+1)
		if len(columns) == 1 {
			column = inputMark
		}
		t.Command = strings.ReplaceAll(t.Command, mark, column)
		for i := range t.Args {
			t.Args[i] = strings.ReplaceAll(t.Args[i], mark, column)
		}
	}
}

func clipName(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func withEnv(env map[string]string, k, v string) map[string]string {
	out := maps.Clone(env)
	if out == nil {
		out = map[string]string{}
	}
	out[k] = v
	return out
}

// varOf finds the value a variable PARAM_NAME stands for.
func varOf(vars map[string]string, name string) (string, bool) {
	for k, v := range vars {
		if "PARAM_"+strings.ToUpper(k) == name {
			return v, true
		}
	}
	return "", false
}

// withVars gives a run its named values as PARAM_NAME.
func withVars(env, vars map[string]string) map[string]string {
	for k, v := range vars {
		env = withEnv(env, "PARAM_"+strings.ToUpper(k), v)
	}
	return env
}

// pickTrial leaves one run of many. Called with q locked.
func (l *launch) pickTrial(q *queue, r *request) error {
	i := max(1, l.trial.Index)
	if r.Kind == "pi" {
		r.Steps, r.Parts = min(r.Steps, 20_000_000), 2
		return nil
	}
	if r.Dataset != "" || r.parts != nil {
		if f := l.trial.File; f != "" && r.parts == nil {
			r.Dataset = q.fileRef(f, l.owner)
		}
		r.only = i
		return nil
	}
	if len(r.Batch) == 0 {
		return nil
	}
	if i > len(r.Batch) {
		return bad(fmt.Sprintf("Запуска %d нет, всего их %d", i, len(r.Batch)))
	}
	r.Batch = r.Batch[i-1 : i]
	if r.vars != nil {
		r.vars = r.vars[i-1 : i]
	}
	return nil
}

// fileRef accepts the ID of a file, "folder:PATH" or the path of a file, so
// descriptions can be written by hand. Called with q locked.
func (q *queue) fileRef(ref, owner string) string {
	// A rule may give the one new file to a template that asks for a folder.
	if id := strings.TrimPrefix(ref, "folder:"); id != ref && q.storedFile(id) != nil {
		return id
	}
	if strings.HasPrefix(ref, "folder:") || strings.HasPrefix(ref, "files:") || q.storedFile(ref) != nil {
		return ref
	}
	p, ok := cleanStorePath(ref)
	if !ok {
		return ref
	}
	viewer := &owner
	if owner == "" {
		viewer = nil
	}
	for i := range q.Files {
		if f := &q.Files[i]; f.live() && f.Name == p && f.Owner == owner {
			return f.ID
		}
	}
	for i := range q.Files {
		if f := &q.Files[i]; f.live() && f.Name == p && q.visible(*f, viewer) {
			return f.ID
		}
	}
	return ref
}

// moduleAllowed: a program can be named only by those who have seen it.
// Called with q locked.
func (l *launch) moduleAllowed(q *queue, module string) bool {
	if !q.hasModule(module) {
		return false
	}
	if l.owner == "" || l.template != "" {
		return true // the template was saved by someone who could
	}
	return q.knowsModule(module, l.owner)
}

func (q *queue) knowsModule(module, user string) bool {
	return slices.ContainsFunc(q.Held, func(h heldModule) bool { return h.Module == module && h.Owner == user }) ||
		slices.ContainsFunc(q.Jobs, func(j Job) bool { return j.Module == module && j.Owner == user && !q.sourceHidden(j, user) }) ||
		slices.ContainsFunc(q.Templates, func(t Template) bool {
			return q.templateRight(t, user, "view") && slices.ContainsFunc(t.Versions, func(v TemplateVersion) bool { return slices.Contains(v.Modules, module) })
		})
}

// heldModule is an uploaded program that no task or template uses yet.
type heldModule struct {
	Module, Owner, File string
	Until               int64
}

// holdModule keeps an uploaded program for a day, for a form being filled in.
// Called with q locked.
func (q *queue) holdModule(module, owner, file string, now time.Time) error {
	db := q.database
	db.Held = []heldModule{}
	for _, h := range q.Held {
		if h.Until > now.Unix() && (h.Module != module || h.Owner != owner) {
			db.Held = append(db.Held, h)
		}
	}
	if n := len(db.Held); n >= 500 {
		db.Held = db.Held[n-499:]
	}
	db.Held = append(db.Held, heldModule{module, owner, file, now.Add(24 * time.Hour).Unix()})
	return q.save(db)
}

// pruneHeld forgets uploads nobody used. Called with q locked.
func (q *queue) pruneHeld(now time.Time) {
	var gone []string
	db := q.database
	db.Held = nil
	for _, h := range q.Held {
		if h.Until > now.Unix() {
			db.Held = append(db.Held, h)
		} else {
			gone = append(gone, h.Module)
		}
	}
	if len(gone) == 0 || q.save(db) != nil {
		return
	}
	for _, m := range gone {
		q.removeUnusedModule(m)
	}
}

/* From text or template to a launch */

const runnerSecret = "runner/"

// resolveLaunchWith reads a description, asks the parameters and checks the
// structure. Called with q locked.
func (q *queue) resolveLaunchWith(r workRequest, owner string, event map[string]any) (*launch, error) {
	l := &launch{owner: owner, event: event, author: owner, requestID: r.RequestID, check: r.Check, trial: r.Trial, binary: r.Binary, hasBinary: r.HasBinary, name: strings.TrimSpace(r.Name)}
	b, _ := json.Marshal([]any{r.Text, r.Spec, r.Template, r.Version, r.Params, r.Name, r.Trial, digest(r.Binary), r.File, r.Only, r.From})
	l.sum = digest(b)
	var tree *yaml.Node
	var err error
	if r.Template != "" {
		t, v, err := q.templateForRun(r.Template, r.Version, owner)
		if err != nil {
			return nil, err
		}
		l.template, l.version, l.author, l.approved = t.ID, v.N, t.Owner, v.Approved > 0
		if tree, err = parseDoc([]byte(v.Text)); err != nil {
			return nil, err
		}
	} else {
		text := []byte(r.Text)
		if len(r.Spec) > 0 {
			text = r.Spec
		}
		if tree, err = parseDoc(text); err != nil {
			return nil, err
		}
	}
	l.doc = r.Text
	if len(r.Spec) > 0 {
		l.doc = string(r.Spec)
	}
	return l, q.expandLaunch(l, tree, r.Params)
}

// expandLaunch puts answers into a description. Called with q locked.
func (q *queue) expandLaunch(l *launch, tree *yaml.Node, given map[string]any) error {
	var head struct{ params []Param }
	var errs specErrors
	if p := child(tree, "params"); p != nil {
		fillInto(p, &head.params, "params", &errs)
	}
	if len(errs) > 0 {
		return errs
	}
	params, err := answers(head.params, given)
	if err != nil {
		return err
	}
	if e := foreignSecret(tree, ""); e != nil {
		return specErrors{*e}
	}
	if e := openAddress(tree); e != nil {
		return specErrors{*e}
	}
	l.params = params
	values := maps.Clone(params)
	for _, p := range head.params {
		if s, ok := values[p.Name].(string); ok && strings.Contains(s, "${{") {
			return specErrors{{Field: "params." + p.Name, Text: "значение не может содержать ${{"}}
		} else if ok && p.Type == "secret" && s != "" {
			values[p.Name] = runnerSecret + s
		}
	}
	o := evalOptions{look: lookup(values, map[string]any{"event": l.event}, child(tree, "stages") != nil), secret: secretParams(head.params), open: isOpen(tree)}
	full := expand(tree, "", o, &errs)
	if len(errs) > 0 {
		return errs
	}
	if l.spec, err = decodeSpec(full); err != nil {
		return err
	}
	l.node = full
	return nil
}

// foreignSecret finds a secret named by hand as if the runner had chosen it.
func foreignSecret(n *yaml.Node, path string) *specError {
	if n.Kind == yaml.ScalarNode {
		if strings.HasPrefix(strings.TrimSpace(n.Value), runnerSecret) && (strings.Contains(path, "environment.secrets") || strings.Contains(path, "http.secrets") || strings.HasSuffix(path, "git.token")) {
			return &specError{n.Line, path, "некорректное имя секрета"}
		}
		return nil
	}
	for i, c := range n.Content {
		p := path
		if n.Kind == yaml.MappingNode {
			if i%2 == 0 {
				continue
			}
			p += "." + n.Content[i-1].Value
		}
		if e := foreignSecret(c, p); e != nil {
			return e
		}
	}
	return nil
}

func isOpen(tree *yaml.Node) bool {
	n := child(tree, "open")
	return n != nil && n.Value == "true"
}

func secretParams(params []Param) func(string) bool {
	return func(expr string) bool {
		expr = strings.TrimPrefix(expr, "params.")
		return slices.ContainsFunc(params, func(p Param) bool { return p.Name == expr && p.Type == "secret" })
	}
}

var pathStep = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// lookup reads "name", "params.name" and "event.path". In a chain the values
// of stages are left for later.
func lookup(params, more map[string]any, chain bool) func(string) (any, error) {
	return func(expr string) (any, error) {
		steps := strings.Split(expr, ".")
		for _, s := range steps {
			if !pathStep.MatchString(s) {
				return nil, fmt.Errorf("нераспознанная подстановка «%s»: допускаются имена параметров, event и stages", clipName(expr, 60))
			}
		}
		if steps[0] == "params" && len(steps) > 1 {
			steps = steps[1:]
		} else if _, own := params[steps[0]]; steps[0] == "stages" || steps[0] == "run" || steps[0] == "cluster" && !own {
			if chain {
				return "${{ " + expr + " }}", nil
			}
			return nil, errors.New("этапы есть только в цепочке")
		} else if m, ok := more[steps[0]]; ok {
			if steps[0] == "event" && m.(map[string]any) == nil {
				return "", nil // started by hand
			}
			return dig(m, steps[1:]), nil
		}
		v, ok := params[steps[0]]
		if !ok {
			return nil, errors.New("нет параметра «" + clipName(steps[0], 60) + "»")
		}
		return dig(v, steps[1:]), nil
	}
}

// dig walks into objects and lists; what is missing is empty.
func dig(v any, steps []string) any {
	for _, s := range steps {
		switch x := v.(type) {
		case map[string]any:
			v = x[s]
		case []any:
			i, err := strconv.Atoi(s)
			if err != nil || i < 0 || i >= len(x) {
				return nil
			}
			v = x[i]
		default:
			return nil
		}
	}
	return v
}

/* GitHub */

type gitFetched struct {
	sha, module string
	data        []byte
}

// gitNeeds finds the repository a task of the launch needs and its token.
// Called with q locked.
func (q *queue) gitNeeds(l *launch, t *TaskSpec) (*GitSource, string, error) {
	if t == nil || t.Program.Git == nil {
		return nil, "", nil
	}
	g := *t.Program.Git
	token := ""
	if g.Token != "" {
		ref, mine := strings.CutPrefix(g.Token, runnerSecret)
		who := l.author
		if mine {
			who = l.owner
		}
		s := q.secretFor(ref, who)
		if s == nil {
			return nil, "", badAt("program.git.token", "Секрет «"+clip(ref, 64)+"» с токеном GitHub не найден или недоступен")
		}
		token = q.seal.open(s.Value)
	}
	return &g, token, nil
}

// fetchGit downloads a commit and packs it as a program. It must be called
// without the lock.
func (q *queue) fetchGit(g GitSource, token string) (*gitFetched, error) {
	repo, err := parseRepo(g.Repo)
	if err != nil {
		return nil, badAt("program.git.repo", err.Error())
	}
	sha := g.SHA
	if sha == "" {
		ref := g.Ref
		if ref == "" {
			info, err := q.gh.repo(repo, token)
			if err != nil {
				return nil, badAt("program.git.repo", err.Error())
			}
			ref = info.DefaultBranch
		}
		c, err := q.gh.commit(repo, ref, token)
		if err != nil {
			return nil, badAt("program.git.ref", err.Error())
		}
		sha = c.SHA
	}
	id := repo + "@" + sha
	q.Lock()
	if m := q.gitCache[id]; m != "" && q.hasModule(m) {
		q.Unlock()
		return &gitFetched{sha: sha, module: m}, nil
	}
	q.Unlock()
	module, err := q.repoArchive(repo, sha, token, "", true)
	if err != nil {
		if g.SHA != "" {
			return nil, badAt("program.git.sha", "Точная версия "+clipName(sha, 10)+" недоступна: "+err.Error())
		}
		return nil, badAt("program.git.repo", err.Error())
	}
	q.Lock()
	if q.gitCache == nil || len(q.gitCache) > 1000 {
		q.gitCache = map[string]string{}
	}
	q.gitCache[id] = module
	q.Unlock()
	return &gitFetched{sha: sha, module: module}, nil
}

// gitRefs describes a repository for the form.
func (q *queue) gitRefs(repo, token string) (any, error) {
	repo, err := parseRepo(repo)
	if err != nil {
		return nil, badAt("program.git.repo", err.Error())
	}
	info, err := q.gh.repo(repo, token)
	if err != nil {
		return nil, badAt("program.git.repo", err.Error())
	}
	type named struct{ Name string }
	var branches, tags []named
	q.gh.do("GET", "/repos/"+repo+"/branches?per_page=100", token, nil, &branches)
	q.gh.do("GET", "/repos/"+repo+"/tags?per_page=100", token, nil, &tags)
	names := func(list []named) []string {
		out := []string{}
		for _, x := range list {
			out = append(out, x.Name)
		}
		return out
	}
	files, _ := q.gh.listing(repo, info.DefaultBranch, "", token)
	command, setup := "", ""
	for _, f := range files {
		switch strings.ToLower(f) {
		case "main.py", "app.py", "run.py":
			command = "python " + f
		case "package.json":
			setup = "npm install"
			if command == "" {
				command = "npm start"
			}
		case "go.mod":
			command = "go run ."
		}
	}
	return map[string]any{"Repo": repo, "Private": info.Private, "Default": info.DefaultBranch, "Branches": names(branches), "Tags": names(tags),
		"Command": command, "Setup": setup, "Requirements": slices.Contains(files, "requirements.txt")}, nil
}

/* Describing an existing task */

// describeJob writes a task back as a description. Text of programs written
// in the panel must be given, others are named by their module. Called with
// q locked.
func (q *queue) describeJob(j Job, code string) (string, error) {
	if j.Doc != "" {
		return j.Doc, nil
	}
	// Named values go back under their names; see namedInput.
	var named []Job
	s := Spec{Orbita: specVersion, Name: j.Name}
	t := &TaskSpec{}
	s.Task = t
	switch j.Kind {
	case "program":
		t.Program.Command = j.Command
		if code != "" {
			t.Program.Code, t.Program.Language, t.Program.File = code, j.Editor, j.File
			if j.Editor == "" {
				t.Program.Language = editorOf(j.File)
			}
			if t.Program.Command == codeCommands[t.Program.Language]+j.File {
				t.Program.Command = ""
			}
		} else if j.Git != nil {
			t.Program.Git = j.Git
		} else {
			t.Program.File, t.Program.Module = j.File, j.Module
		}
		t.Program.Folder = j.Folder
	case "wasm":
		t.Program.File, t.Program.Module = "main.wasm", j.Module
	case "image":
		t.Program.Image, t.Program.Args, t.Program.Workdir = j.Image, j.Args, j.Workdir
	case "local":
		t.Program.Profile = j.Profile
	case "grep":
		t.Program.Search = &SearchSpec{j.Pattern, j.Count}
	case "pi", "":
		t.Program.Pi = &PiSpec{Steps: j.Steps}
	default:
		return "", bad("Эту задачу нельзя описать: она создана самой Орбитой")
	}
	each := j.Resources
	if j.Plan != nil {
		each = Resources{max(1, j.Plan.PartCPU), j.Plan.PartMiB}
		d := &t.Distribute
		d.Merge, d.KeepGoing, d.NoCopies, d.Exchange = j.Plan.Merge, j.Plan.KeepGoing, j.Plan.NoSpec && !j.Plan.Mesh, j.Plan.Mesh
		if conc := min(j.CPU/each.CPU, j.MiB/max(1, each.MiB)); conc < j.Plan.Parts {
			d.Parallel = conc
		}
		if d.Merge == "pi" {
			d.Merge, t.Program.Pi.Parts = "", j.Plan.Parts
		}
		if j.Dataset == "" && j.Kind != "pi" {
			for _, p := range byGroup(q.Jobs)[j.ID] {
				if p.Stream != nil {
					return "", bad("Входные данные этой задачи слишком велики для описания; загрузите их в хранилище")
				}
				t.Input.Values = append(t.Input.Values, p.Input)
				if len(p.Vars) > 0 {
					named = append(named, p)
				}
			}
		}
	} else if j.Stream != nil {
		return "", bad("Входные данные этой задачи слишком велики для описания; загрузите их в хранилище")
	} else if len(j.Vars) > 0 {
		named = []Job{j}
	} else {
		t.Input.Text = j.Input
	}
	if j.Dataset != "" {
		t.Input.Files, t.Input.PerFile, t.Input.Text = strings.Split(strings.TrimPrefix(j.Dataset, "files:"), ","), j.PerFile, ""
	}
	if j.InputFrom != "" {
		t.Input = InputSpec{From: j.InputFrom}
	}
	t.Resources = ResourceSpec{CPU: each.CPU, Memory: each.MiB, Disk: j.DiskMiB, Timeout: j.Timeout, Device: j.Target, Labels: j.Labels, OS: j.OS}
	if j.GPU {
		t.Resources.GPU = &GPUSpec{Count: max(1, j.GPUCount), Model: j.GPUModel, Memory: j.GPUMiB, Index: j.GPUIndex, Vendors: j.GPUVendors}
	}
	e := &t.Environment
	e.Packages, e.Setup, e.Tools, e.Mounts = j.Packages, j.Setup, j.Tools, j.Mounts
	for k, v := range j.Env {
		// Values of the run come back with the input. Those of parameters stay:
		// the description has no questions to take them from.
		_, own := varOf(j.Vars, k)
		if !own && k != "CLUSTER_TRIAL" {
			e.Env = withEnv(e.Env, k, v)
		}
	}
	for k, id := range j.Secrets {
		if s := q.secretByID(id); s != nil {
			e.Secrets = withEnv(e.Secrets, k, s.Name)
		}
	}
	for _, a := range j.Attach {
		if a.Stream {
			e.Streams = append(e.Streams, a.File)
		} else {
			e.Files = append(e.Files, a.File)
		}
	}
	t.Result = ResultSpec{Folder: j.OutputDir, Notify: j.Notify, Stdout: j.Stdout}
	after := slices.DeleteFunc(slices.Clone(j.After), func(id string) bool { return id == j.InputFrom })
	t.Control = ControlSpec{Priority: j.Priority, After: after, Retries: j.Retries, Retry: j.Retry, Checkpoints: j.Checkpoints, Project: j.Project}
	if len(named) > 0 {
		t.Input = InputSpec{Text: "-"}
	}
	b, err := json.Marshal(s)
	if err != nil || len(named) == 0 {
		return string(b), err
	}
	tree, err := parseDoc(b)
	if err != nil {
		return "", err
	}
	var columns []string
	if j.Plan != nil {
		columns = j.Plan.Columns
	}
	*child(child(tree, "task"), "input") = *namedInput(named, columns)
	out, err := nodeJSON(tree)
	return string(out), err
}

// namedInput describes the named values of runs: as a matrix when they are
// all combinations in its order, else row by row.
func namedInput(runs []Job, columns []string) *yaml.Node {
	if len(columns) != len(runs[0].Vars) {
		columns = slices.Sorted(maps.Keys(runs[0].Vars))
	}
	node := func(kind yaml.Kind, content ...*yaml.Node) *yaml.Node {
		return &yaml.Node{Kind: kind, Tag: map[yaml.Kind]string{yaml.MappingNode: "!!map", yaml.SequenceNode: "!!seq"}[kind], Content: content}
	}
	text := func(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s} }
	value := func(s string) *yaml.Node {
		// A number that reads back as the very same text is a number.
		if f, ok := asNumber(s); ok && plainText(number(f)) == s {
			n := &yaml.Node{}
			if yaml.Unmarshal([]byte(s), n) == nil && len(n.Content) == 1 && n.Content[0].Tag != "!!str" {
				return n.Content[0]
			}
		}
		return text(s)
	}
	lists := make([][]string, len(columns))
	total := 1
	for k, c := range columns {
		for _, r := range runs {
			if !slices.Contains(lists[k], r.Vars[c]) {
				lists[k] = append(lists[k], r.Vars[c])
			}
		}
		total = min(total*len(lists[k]), limits().Queue+1)
	}
	whole := total == len(runs)
	for i := 0; i < len(runs) && whole; i++ {
		n := i // the last value changes first
		for k := len(columns) - 1; k >= 0; k-- {
			whole = whole && runs[i].Vars[columns[k]] == lists[k][n%len(lists[k])]
			n /= len(lists[k])
		}
	}
	if whole {
		m := node(yaml.MappingNode)
		for k, c := range columns {
			list := node(yaml.SequenceNode)
			for _, v := range lists[k] {
				list.Content = append(list.Content, value(v))
			}
			m.Content = append(m.Content, text(c), list)
		}
		return node(yaml.MappingNode, text("matrix"), m)
	}
	rows := node(yaml.SequenceNode)
	for _, r := range runs {
		m := node(yaml.MappingNode)
		for _, c := range columns {
			m.Content = append(m.Content, text(c), value(r.Vars[c]))
		}
		rows.Content = append(rows.Content, m)
	}
	return node(yaml.MappingNode, text("rows"), rows)
}
