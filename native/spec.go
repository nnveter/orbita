package main

// The versioned description of a task or a chain of tasks. The form of the
// panel, YAML, JSON, the command line and the SDK all use this one model and
// the checks below. JSON is read by the YAML parser too, so mistakes in both
// are reported with their line.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	specVersion = 1
	maxSpec     = 512 << 10
)

// Spec describes a task (Task) or a chain (Stages).
type Spec struct {
	Orbita      int     `json:"orbita"`
	Name        string  `json:"name,omitempty"`
	Description string  `json:"description,omitempty"`
	Params      []Param `json:"params,omitempty"`
	// Open lets parameters choose the program itself. Such a template is a
	// form for people who may run any code; it can never be approved.
	Open bool `json:"open,omitempty"`
	// Notes for people: what the template takes, gives and needs.
	About    *AboutSpec    `json:"about,omitempty"`
	Task     *TaskSpec     `json:"task,omitempty"`
	Stages   []Stage       `json:"stages,omitempty"`
	Schedule *ScheduleSpec `json:"schedule,omitempty"`
	// Notify is told how a chain ended.
	Notify string `json:"notify,omitempty"`
}

type AboutSpec struct {
	Category string `json:"category,omitempty"`
	Icon     string `json:"icon,omitempty"`
	Inputs   string `json:"inputs,omitempty"`
	Outputs  string `json:"outputs,omitempty"`
	Needs    string `json:"needs,omitempty"`
	Devices  string `json:"devices,omitempty"`
	Limits   string `json:"limits,omitempty"`
	// Consent is a question to answer before the first run, e.g. about a
	// large download.
	Consent string `json:"consent,omitempty"`
}

// Param is a question asked before a run.
type Param struct {
	Name     string   `json:"name"`
	Title    string   `json:"title,omitempty"`
	Type     string   `json:"type,omitempty"`
	Default  any      `json:"default,omitempty"`
	Required bool     `json:"required,omitempty"`
	Min      *float64 `json:"min,omitempty"`
	Max      *float64 `json:"max,omitempty"`
	Step     *float64 `json:"step,omitempty"`
	Integer  bool     `json:"integer,omitempty"`
	Options  []string `json:"options,omitempty"`
	// Labels are what people read instead of the options, in their order.
	Labels []string `json:"labels,omitempty"`
	// More puts the question among the additional ones.
	More bool   `json:"more,omitempty"`
	Hint string `json:"hint,omitempty"`
}

type TaskSpec struct {
	Name        string       `json:"name,omitempty"`
	Program     ProgramSpec  `json:"program"`
	Input       InputSpec    `json:"input,omitzero"`
	Distribute  SplitSpec    `json:"distribute,omitzero"`
	Environment EnvSpec      `json:"environment,omitzero"`
	Resources   ResourceSpec `json:"resources,omitzero"`
	Result      ResultSpec   `json:"result,omitzero"`
	Control     ControlSpec  `json:"control,omitzero"`
}

// ProgramSpec is what runs: exactly one source.
type ProgramSpec struct {
	Code     string `json:"code,omitempty"`     // text of a script
	Language string `json:"language,omitempty"` // one of codeFiles
	// Files are more files of the program: text by path, next to the code.
	Files map[string]string `json:"files,omitempty"`
	// Systems replace the action on devices with some systems; on the others
	// the program itself runs.
	Systems []SystemSpec `json:"systems,omitempty"`
	// Convert "wasm" lets devices that cannot run the script itself run it in
	// WebAssembly.
	Convert string `json:"convert,omitempty"`
	// File is the name of the script or archive; on the command line a path
	// to upload. Module is the uploaded program.
	File    string      `json:"file,omitempty"`
	Module  string      `json:"module,omitempty"`
	Job     string      `json:"job,omitempty"` // take the program of a task
	Git     *GitSource  `json:"git,omitempty"`
	Command string      `json:"command,omitempty"`
	Folder  string      `json:"folder,omitempty"` // working folder in the project
	Image   string      `json:"image,omitempty"`
	Args    []string    `json:"args,omitempty"`
	Workdir string      `json:"workdir,omitempty"`
	Profile string      `json:"profile,omitempty"`
	Search  *SearchSpec `json:"search,omitempty"`
	Pi      *PiSpec     `json:"pi,omitempty"`
}

// GitSource is a repository of GitHub at a branch, tag or commit.
type GitSource struct {
	Repo string `json:"repo"`
	Ref  string `json:"ref,omitempty"`
	// SHA is the exact commit of a run.
	SHA string `json:"sha,omitempty"`
	// Token names the secret with access to a private repository.
	Token string `json:"token,omitempty"`
}

type SearchSpec struct {
	Text  string `json:"text"`
	Count string `json:"count,omitempty"`
}

type PiSpec struct {
	Steps int64 `json:"steps,omitempty"`
	Parts int   `json:"parts,omitempty"`
}

// InputSpec is what the runs read: one kind of input.
type InputSpec struct {
	Text string `json:"text,omitempty"`
	// Values give a run each; Range counts them; Matrix makes all
	// combinations of named parameters.
	Values []any      `json:"values,omitempty"`
	Range  *RangeSpec `json:"range,omitempty"`
	Matrix *yaml.Node `json:"matrix,omitempty"`
	// Rows are chosen combinations: [{rate: 0.1, size: 16}, …].
	Rows *yaml.Node `json:"rows,omitempty"`
	// Files are stored files or folders ("folder:PATH"): split by lines, or
	// whole with PerFile.
	Files   []string `json:"files,omitempty"`
	PerFile bool     `json:"per_file,omitempty"`
	From    string   `json:"from,omitempty"` // the result of a task
	// Manifest names what a splitter wrote: a task with manifest.json among
	// its files or in its output, or a file of the storage (parts.go).
	Manifest string `json:"manifest,omitempty"`
}

type RangeSpec struct {
	From float64 `json:"from"`
	To   float64 `json:"to"`
	Step float64 `json:"step,omitempty"`
}

type SplitSpec struct {
	// Mode: "" by the input, single, parts or separate.
	Mode      string `json:"mode,omitempty"`
	Merge     string `json:"merge,omitempty"` // sum, lines, json, table, parts
	Parallel  int    `json:"parallel,omitempty"`
	KeepGoing bool   `json:"keep_going,omitempty"`
	NoCopies  bool   `json:"no_copies,omitempty"` // do not double slow runs
	Exchange  bool   `json:"exchange,omitempty"`  // runs talk to each other
}

type EnvSpec struct {
	Packages []string `json:"packages,omitempty"`
	// Setup installs what the project needs, once per version of it.
	Setup string   `json:"setup,omitempty"`
	Tools []string `json:"tools,omitempty"` // python>=3.12, ffmpeg
	// Env holds plain values, Secrets names of secrets by variable.
	Env     map[string]string `json:"env,omitempty"`
	Secrets map[string]string `json:"secrets,omitempty"`
	// ParamsFile gives the parameters in one JSON file instead of variables.
	ParamsFile bool     `json:"params_file,omitempty"`
	Files      []string `json:"files,omitempty"` // next to the program
	// Streams are files a program reads in ranges over HTTP from its own
	// device (stream.go), without waiting for the whole.
	Streams []string `json:"streams,omitempty"`
	// Mounts are folders of the storage opened inside the run.
	Mounts []MountSpec `json:"mounts,omitempty"`
}

type MountSpec struct {
	Folder string `json:"folder"`
	Path   string `json:"path,omitempty"`
	Write  bool   `json:"write,omitempty"`
	// Mode: mount, copy (prepare files before and send results after) or
	// "" for whichever the device can.
	Mode string `json:"mode,omitempty"`
}

type ResourceSpec struct {
	CPU     int      `json:"cpu,omitempty"`
	Memory  int      `json:"memory_mib,omitempty"`
	Disk    int      `json:"disk_mib,omitempty"`
	GPU     *GPUSpec `json:"gpu,omitempty"`
	Timeout int      `json:"timeout,omitempty"` // seconds
	Device  string   `json:"device,omitempty"`
	Labels  []string `json:"labels,omitempty"`
	OS      string   `json:"os,omitempty"`
}

type GPUSpec struct {
	Count  int    `json:"count,omitempty"`
	Model  string `json:"model,omitempty"`
	Memory int    `json:"memory_mib,omitempty"`
	Index  string `json:"index,omitempty"` // a particular card
	// Vendors: nvidia, amd, intel, apple… or any; NVIDIA when left out.
	Vendors []string `json:"vendors,omitempty"`
}

type ResultSpec struct {
	Folder string `json:"folder,omitempty"`
	Notify string `json:"notify,omitempty"`
	// Stdout "data" keeps messages of stderr out of the result.
	Stdout string `json:"stdout,omitempty"`
}

type ControlSpec struct {
	Priority    int        `json:"priority,omitempty"`
	After       []string   `json:"after,omitempty"`
	Retries     int        `json:"retries,omitempty"`
	Retry       *RetrySpec `json:"retry,omitempty"`
	Checkpoints bool       `json:"checkpoints,omitempty"`
	Project     string     `json:"project,omitempty"`
}

// RetrySpec limits retries to kinds of failures and spaces them out.
type RetrySpec struct {
	On    []string `json:"on,omitempty"`
	Delay int      `json:"delay,omitempty"` // seconds, doubled each time
}

type ScheduleSpec struct {
	Cron    string `json:"cron"`
	Zone    string `json:"zone,omitempty"`
	Overlap string `json:"overlap,omitempty"`
	Later   bool   `json:"later,omitempty"`
}

/* Reading */

// specError is a mistake with its place in the text.
type specError struct {
	Line  int    `json:",omitempty"`
	Field string `json:",omitempty"`
	Text  string
}

type specErrors []specError

func (e specErrors) Error() string {
	var out []string
	for _, x := range e {
		s := x.Text
		if x.Field != "" {
			s = x.Field + ": " + s
		}
		if x.Line > 0 {
			s = fmt.Sprintf("строка %d, %s", x.Line, s)
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

var yamlLine = regexp.MustCompile(`line (\d+): `)

// parseDoc reads YAML or JSON into a tree that keeps lines and order.
func parseDoc(text []byte) (*yaml.Node, error) {
	if len(text) > maxSpec {
		return nil, specErrors{{Text: "описание больше 512 КиБ"}}
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(text, &doc); err != nil {
		e := specError{Text: "ошибка разметки: " + strings.TrimPrefix(err.Error(), "yaml: ")}
		if m := yamlLine.FindStringSubmatch(err.Error()); m != nil {
			e.Line, _ = strconv.Atoi(m[1])
			e.Text = strings.Replace(e.Text, m[0], "", 1)
		}
		return nil, specErrors{e}
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, specErrors{{Line: 1, Text: "ожидается описание с полями orbita, name, task или stages"}}
	}
	n := doc.Content[0]
	count := 0
	if err := plainNodes(n, &count, 0); err != nil {
		return nil, err
	}
	return n, nil
}

// plainNodes refuses aliases, which could blow a small text up to gigabytes,
// and depth without a purpose.
func plainNodes(n *yaml.Node, count *int, depth int) error {
	if *count++; *count > 100_000 || depth > 40 {
		return specErrors{{Line: n.Line, Text: "описание слишком сложное"}}
	}
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return specErrors{{Line: n.Line, Text: "ссылки YAML (& и *) не поддерживаются"}}
	}
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 && c.Kind != yaml.ScalarNode {
			return specErrors{{Line: c.Line, Text: "ключом может быть только строка"}}
		}
		if err := plainNodes(c, count, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// child finds a value of a mapping.
func child(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// items are the elements of a list, none of a missing one.
func items(n *yaml.Node) []*yaml.Node {
	if n == nil || n.Kind != yaml.SequenceNode {
		return nil
	}
	return n.Content
}

// fillInto fills the value to points at.
func fillInto(n *yaml.Node, to any, path string, errs *specErrors) {
	fill(n, reflect.ValueOf(to).Elem(), path, errs)
}

// lineOf finds the line of a path like task.input.values[2]; the nearest
// parent stands for a missing one.
func lineOf(n *yaml.Node, path string) int {
	line := 0
	for _, step := range strings.FieldsFunc(path, func(r rune) bool { return r == '.' || r == '[' || r == ']' }) {
		var next *yaml.Node
		if i, err := strconv.Atoi(step); err == nil && n.Kind == yaml.SequenceNode && i < len(n.Content) {
			next = n.Content[i]
		} else {
			next = child(n, step)
		}
		if next == nil {
			break
		}
		n, line = next, next.Line
	}
	return line
}

var nodeType = reflect.TypeFor[yaml.Node]()

func jsonName(f reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	return name
}

// fill checks a tree against a Go type and stores the values. Unlike the
// decoder of the library it names the field and the line of every mistake.
func fill(n *yaml.Node, v reflect.Value, path string, errs *specErrors) {
	fail := func(text string) { *errs = append(*errs, specError{n.Line, path, text}) }
	if n.Tag == "!!null" {
		return
	}
	if v.Kind() == reflect.Pointer {
		if v.Type().Elem() == nodeType {
			v.Set(reflect.ValueOf(n))
			return
		}
		v.Set(reflect.New(v.Type().Elem()))
		fill(n, v.Elem(), path, errs)
		return
	}
	join := func(key string) string {
		if path == "" {
			return key
		}
		return path + "." + key
	}
	switch v.Kind() {
	case reflect.Struct:
		if n.Kind == yaml.ScalarNode && strings.HasPrefix(n.Value, "${{") {
			return
		}
		if n.Kind != yaml.MappingNode {
			fail("ожидается набор полей")
			return
		}
		t := v.Type()
		seen := map[string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			at := -1
			var known []string
			for j := range t.NumField() {
				if name := jsonName(t.Field(j)); name == k.Value {
					at = j
				} else {
					known = append(known, name)
				}
			}
			switch {
			case at < 0:
				*errs = append(*errs, specError{k.Line, join(k.Value), "неизвестное поле; есть " + strings.Join(known, ", ")})
			case seen[k.Value]:
				*errs = append(*errs, specError{k.Line, join(k.Value), "поле указано дважды"})
			default:
				seen[k.Value] = true
				fill(n.Content[i+1], v.Field(at), join(k.Value), errs)
			}
		}
	case reflect.Slice:
		if n.Kind == yaml.ScalarNode && strings.HasPrefix(n.Value, "${{") && v.Type().Elem().Kind() != reflect.String {
			return
		}
		if n.Kind == yaml.ScalarNode && v.Type().Elem().Kind() == reflect.String {
			n = &yaml.Node{Kind: yaml.SequenceNode, Line: n.Line, Content: []*yaml.Node{n}} // one item without a dash
		}
		if n.Kind != yaml.SequenceNode {
			fail("ожидается список")
			return
		}
		if list := n.Content; v.Type().Elem().Kind() == reflect.String && slices.ContainsFunc(list, func(c *yaml.Node) bool { return c.Kind == yaml.SequenceNode }) {
			// A placeholder in a list may stand for a list: files of a stage.
			flat := *n
			flat.Content = nil
			for _, c := range list {
				if c.Kind == yaml.SequenceNode {
					flat.Content = append(flat.Content, c.Content...)
				} else {
					flat.Content = append(flat.Content, c)
				}
			}
			n = &flat
		}
		out := reflect.MakeSlice(v.Type(), len(n.Content), len(n.Content))
		for i, c := range n.Content {
			fill(c, out.Index(i), fmt.Sprintf("%s[%d]", path, i), errs)
		}
		v.Set(out)
	case reflect.Map:
		if n.Kind != yaml.MappingNode {
			fail("ожидается набор «имя: значение»")
			return
		}
		out := reflect.MakeMap(v.Type())
		for i := 0; i+1 < len(n.Content); i += 2 {
			x := reflect.New(v.Type().Elem()).Elem()
			fill(n.Content[i+1], x, join(n.Content[i].Value), errs)
			out.SetMapIndex(reflect.ValueOf(n.Content[i].Value), x)
		}
		v.Set(out)
	case reflect.Interface:
		var x any
		if err := n.Decode(&x); err != nil {
			fail("некорректное значение")
			return
		}
		if x != nil {
			v.Set(reflect.ValueOf(x))
		}
	default:
		if n.Kind != yaml.ScalarNode {
			fail("ожидается одно значение")
			return
		}
		if v.Kind() != reflect.String && strings.HasPrefix(n.Value, "${{") {
			return // known only when the stage starts
		}
		switch v.Kind() {
		case reflect.String:
			v.SetString(n.Value)
		case reflect.Bool:
			var b bool
			if n.Decode(&b) != nil {
				fail("ожидается true или false")
				return
			}
			v.SetBool(b)
		case reflect.Int, reflect.Int64:
			f, err := strconv.ParseFloat(strings.ReplaceAll(n.Value, "_", ""), 64)
			if err != nil || f != float64(int64(f)) {
				fail("ожидается целое число")
				return
			}
			v.SetInt(int64(f))
		case reflect.Float64:
			f, err := strconv.ParseFloat(strings.ReplaceAll(n.Value, "_", ""), 64)
			if err != nil {
				fail("ожидается число")
				return
			}
			v.SetFloat(f)
		}
	}
}

// decodeSpec turns a tree without placeholders into a description.
func decodeSpec(n *yaml.Node) (Spec, error) {
	var s Spec
	var errs specErrors
	fill(n, reflect.ValueOf(&s).Elem(), "", &errs)
	if len(errs) == 0 {
		errs = s.check(n)
	}
	if len(errs) > 0 {
		return s, errs
	}
	return s, nil
}

var stageID = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,39}$`)
var paramName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,39}$`)
var paramTypes = []string{"string", "number", "range", "list", "switch", "file", "folder", "secret"}

// check finds mistakes in the structure; limits of tasks are checked where
// every task is.
func (s Spec) check(n *yaml.Node) specErrors {
	var errs specErrors
	add := func(field, text string) { errs = append(errs, specError{lineOf(n, field), field, text}) }
	switch {
	case s.Orbita == 0:
		add("orbita", "укажите версию описания: orbita: 1")
	case s.Orbita > specVersion:
		add("orbita", fmt.Sprintf("версия %d новее этой Орбиты, поддерживается до %d", s.Orbita, specVersion))
	case s.Orbita < 0:
		add("orbita", "некорректная версия")
	}
	if len(s.Name) > 120 {
		add("name", "название — до 120 символов")
	}
	if s.Task != nil && len(s.Stages) > 0 {
		add("stages", "укажите либо task, либо stages")
	}
	if s.Task == nil && len(s.Stages) == 0 {
		add("task", "опишите задачу (task) или этапы цепочки (stages)")
	}
	names := map[string]bool{}
	for i, p := range s.Params {
		at := fmt.Sprintf("params[%d]", i)
		if !paramName.MatchString(p.Name) || p.Name == "stages" || p.Name == "event" || p.Name == "run" {
			add(at+".name", "имя параметра — латинские буквы, цифры и _, до 40 символов")
		}
		if names[p.Name] {
			add(at+".name", "параметр «"+p.Name+"» уже есть")
		}
		names[p.Name] = true
		if p.Type != "" && !slices.Contains(paramTypes, p.Type) {
			add(at+".type", "тип — "+strings.Join(paramTypes, ", "))
		}
		if p.Min != nil && p.Max != nil && *p.Min > *p.Max {
			add(at+".min", "нижняя граница больше верхней")
		}
		if n := len(p.Labels); n > 0 && n != len(p.Options) {
			add(at+".labels", "подписей должно быть столько же, сколько значений options")
		}
		if p.Type == "secret" && p.Default != nil {
			add(at+".default", "у секрета не бывает значения по умолчанию")
		} else if p.Default != nil {
			if _, err := p.value(p.Default); err != nil {
				add(at+".default", err.Error())
			}
		}
	}
	if s.Task != nil {
		s.Task.check("task", add)
	}
	if len(s.Stages) > 0 {
		s.checkStages(add)
	}
	return errs
}

func (t TaskSpec) check(at string, add func(field, text string)) {
	p := t.Program
	var have []string
	for name, set := range map[string]bool{"code": p.Code != "", "image": p.Image != "", "profile": p.Profile != "", "search": p.Search != nil, "pi": p.Pi != nil,
		"git": p.Git != nil, "job": p.Job != "", "module": p.Module != "", "file": p.File != "" && p.Code == "" && p.Module == "" && p.Job == ""} {
		if set {
			have = append(have, name)
		}
	}
	slices.Sort(have)
	if len(have) != 1 {
		add(at+".program", "укажите один источник: code, file, git, image, profile, search или pi"+map[bool]string{true: "; сейчас " + strings.Join(have, ", ")}[len(have) > 1])
	}
	if p.Code != "" && p.Language != "" && codeFiles[p.Language] == "" {
		add(at+".program.language", "язык — "+strings.Join(codeNames, ", "))
	}
	if p.Git != nil {
		if _, err := parseRepo(p.Git.Repo); err != nil {
			add(at+".program.git.repo", err.Error())
		}
		if p.Command == "" {
			add(at+".program.command", "укажите команду запуска проекта")
		}
	}
	p.checkSystems(at+".program", t, add)
	if !relPath(p.Folder) {
		add(at+".program.folder", "папка указывается относительно проекта")
	}
	in := t.Input
	kinds := 0
	for _, set := range []bool{in.Text != "", len(in.Values) > 0, in.Range != nil, in.Matrix != nil, in.Rows != nil, len(in.Files) > 0, in.From != "", in.Manifest != ""} {
		if set {
			kinds++
		}
	}
	if kinds > 1 {
		add(at+".input", "укажите один вид входных данных: text, values, range, matrix, rows, files, from или manifest")
	}
	if in.PerFile && len(in.Files) == 0 {
		add(at+".input.per_file", "укажите файлы или папки в files")
	}
	d := t.Distribute
	if !slices.Contains([]string{"", "single", "parts", "separate"}, d.Mode) {
		add(at+".distribute.mode", "режим — single, parts или separate")
	}
	if in.Manifest != "" && (d.Mode == "single" || d.Mode == "separate" || d.Exchange) {
		add(at+".distribute.mode", "части манифеста выполняются в режиме parts и не обмениваются данными")
	}
	if !slices.Contains([]string{"", "sum", "lines", "json", "table", "parts"}, d.Merge) {
		add(at+".distribute.merge", "объединение — sum, lines, json, table или parts")
	}
	if d.Parallel < 0 || d.Parallel > maxCount {
		add(at+".distribute.parallel", "одновременных запусков — от 1")
	}
	if s := t.Result.Stdout; s != "" && s != "data" && s != "all" {
		add(at+".result.stdout", "вывод — all или data")
	}
	if r := t.Control.Retry; r != nil {
		for i, k := range r.On {
			if !slices.Contains(failureKinds, k) {
				add(fmt.Sprintf("%s.control.retry.on[%d]", at, i), "причина — "+strings.Join(failureKinds, ", "))
			}
		}
		if r.Delay < 0 || r.Delay > 86400 {
			add(at+".control.retry.delay", "задержка — до суток, в секундах")
		}
	}
	for i, m := range t.Environment.Mounts {
		if f, ok := cleanStorePath(strings.TrimPrefix(m.Folder, "folder:")); !ok || f == "" {
			add(fmt.Sprintf("%s.environment.mounts[%d].folder", at, i), "укажите папку хранилища")
		}
		if m.Path != "" && !relPath(strings.TrimPrefix(m.Path, "/")) {
			add(fmt.Sprintf("%s.environment.mounts[%d].path", at, i), "некорректный путь")
		}
		if !slices.Contains([]string{"", "mount", "copy"}, m.Mode) {
			add(fmt.Sprintf("%s.environment.mounts[%d].mode", at, i), "режим — mount или copy")
		}
	}
}

// failureKinds classify errors of a run (failure.go).
var failureKinds = []string{"program", "environment", "network", "resources", "timeout", "agent"}

/* Writing */

// formatDoc writes a tree as YAML with readable text blocks.
func formatDoc(n *yaml.Node) (string, error) {
	c := cloneNode(n)
	readable(c)
	var b bytes.Buffer
	e := yaml.NewEncoder(&b)
	e.SetIndent(2)
	if err := e.Encode(c); err != nil {
		return "", err
	}
	return b.String(), nil
}

func readable(n *yaml.Node) {
	n.Style = 0
	if n.Kind == yaml.ScalarNode {
		if strings.Contains(n.Value, "\n") {
			n.Style = yaml.LiteralStyle
		} else if n.Tag == "!!str" || n.Tag == "" {
			var probe yaml.Node // quote what would read back as another type
			if yaml.Unmarshal([]byte(n.Value), &probe) == nil && (len(probe.Content) == 0 || probe.Content[0].Tag != "!!str" || probe.Content[0].Kind != yaml.ScalarNode) {
				n.Style = yaml.DoubleQuotedStyle
			}
		}
	}
	short := n.Kind == yaml.SequenceNode && len(n.Content) <= 12
	for _, c := range n.Content {
		readable(c)
		short = short && c.Kind == yaml.ScalarNode && len(c.Value) < 40 && c.Style != yaml.LiteralStyle
	}
	if short || n.Kind == yaml.SequenceNode && len(n.Content) == 0 {
		n.Style = yaml.FlowStyle
	}
}

func cloneNode(n *yaml.Node) *yaml.Node {
	c := *n
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, x := range n.Content {
		c.Content[i] = cloneNode(x)
	}
	return &c
}

// nodeJSON writes a tree as JSON in the order of the text.
func nodeJSON(n *yaml.Node) (json.RawMessage, error) {
	var b bytes.Buffer
	var write func(*yaml.Node) error
	write = func(n *yaml.Node) error {
		switch n.Kind {
		case yaml.MappingNode, yaml.SequenceNode:
			isMap := n.Kind == yaml.MappingNode
			b.WriteByte("[{"[map[bool]int{true: 1}[isMap]])
			for i, c := range n.Content {
				if isMap && i%2 == 1 {
					b.WriteByte(':')
				} else if i > 0 {
					b.WriteByte(',')
				}
				if isMap && i%2 == 0 {
					k, _ := json.Marshal(c.Value)
					b.Write(k)
				} else if err := write(c); err != nil {
					return err
				}
			}
			b.WriteByte("]}"[map[bool]int{true: 1}[isMap]])
			return nil
		}
		var x any
		if err := n.Decode(&x); err != nil {
			return err
		}
		v, err := json.Marshal(x)
		if err != nil {
			v, err = json.Marshal(n.Value)
		}
		b.Write(v)
		return err
	}
	if err := write(n); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// specNode turns a description made by Main into a tree.
func specNode(s Spec) (*yaml.Node, error) {
	b, err := marshalSpec(s)
	if err != nil {
		return nil, err
	}
	return parseDoc(b)
}

func marshalSpec(s Spec) ([]byte, error) {
	// A matrix is kept as a tree; encoding/json needs its JSON.
	var tasks []*TaskSpec
	if s.Task != nil {
		tasks = append(tasks, s.Task)
	}
	for i := range s.Stages {
		if s.Stages[i].Task != nil {
			tasks = append(tasks, s.Stages[i].Task)
		}
	}
	for _, t := range tasks {
		if t.Input.Matrix != nil || t.Input.Rows != nil {
			return nil, errors.New("matrix is written from its tree")
		}
	}
	return json.Marshal(s)
}

/* Placeholders: ${{ name }} */

var placeholder = regexp.MustCompile(`\$\{\{\s*([^{}]*?)\s*\}\}`)

func hasPlaceholder(s string) bool { return placeholder.MatchString(s) }

// fixedPaths are parts of a description that decide what code runs, so
// parameters never reach them: whoever may only run a template must not be
// able to replace its program.
var fixedPaths = regexp.MustCompile(`^(params|about|orbita)(\[|\.|$)|(^|\.)(task\.)?program\.(code|language|file|files|systems|convert|module|job|git|folder|image|workdir|profile)(\.|\[|$)|(^|\.)environment\.(packages|setup|tools)(\[|\.|$)|environment\.mounts\[\d+\]\.(path|write|mode)$|environment\.env\.(LD_[A-Z_]+|DYLD_[A-Z_]+|PATH|PYTHONPATH|PYTHONSTARTUP|PYTHONHOME|NODE_OPTIONS|BASH_ENV|ENV|PERL5OPT|RUBYOPT)$|^stages\[\d+\]\.(id|type|template|version|after|on_error|task\.program\.(code|image|git).*)$`)

var openPaths = regexp.MustCompile(`program\.(git\.(repo|ref|sha)|folder|image|profile)$|environment\.(setup|packages|tools)(\[|$)`)

// evalOptions tell how placeholders are read.
type evalOptions struct {
	open bool // parameters may choose code
	look func(expr string) (any, error)
	// secret reports a parameter whose value is the name of a secret; it may
	// stand only where a secret is expected.
	secret func(expr string) bool
}

// expand replaces placeholders in a copy of the tree. A value that is one
// placeholder takes the type of the parameter; inside text it becomes text.
var (
	toolsPath = regexp.MustCompile(`(^|\.)environment\.tools$`)
	toolItem  = regexp.MustCompile(`(^|\.)environment\.tools\[\d+\]$`)
	toolWhen  = regexp.MustCompile(`^\s*(.+?)\s+when\s+(.+?)\s*$`)
)

// toolCondition splits "whisper-cli>=1.9 when params.engine == 'whisper'".
func toolCondition(s string) (tool, cond string) {
	m := toolWhen.FindStringSubmatch(s)
	if m == nil {
		return s, ""
	}
	if x := placeholder.FindStringSubmatch(m[2]); x != nil && x[0] == m[2] {
		m[2] = x[1]
	}
	return m[1], m[2]
}

// conditionalTool decides whether a requirement with a condition counts: the
// plain requirement, nil, or the same again while its stages are not over.
func conditionalTool(n *yaml.Node, path string, o evalOptions, errs *specErrors) *yaml.Node {
	tool, cond := toolCondition(n.Value)
	if cond == "" {
		return n
	}
	out := *n
	if err := checkExpr(cond); err != nil {
		*errs = append(*errs, specError{n.Line, path, "условие: " + err.Error()})
		return &out
	}
	later := false
	v, err := evalExpr(cond, exprEnv{calls: exprCalls(), look: func(p string) (any, error) {
		v, err := o.look(p)
		if s, ok := v.(string); ok && strings.HasPrefix(s, "${{") {
			later = true
		}
		return v, err
	}})
	switch {
	case later:
		out.Value = tool + " when ${{ " + cond + " }}"
	case err != nil:
		*errs = append(*errs, specError{n.Line, path, "условие: " + err.Error()})
	case !truth(v):
		return nil
	default:
		out.Value = tool
	}
	return &out
}

func expand(n *yaml.Node, path string, o evalOptions, errs *specErrors) *yaml.Node {
	switch n.Kind {
	case yaml.MappingNode, yaml.SequenceNode:
		c := *n
		c.Content = nil
		for i, x := range n.Content {
			if n.Kind == yaml.MappingNode {
				if i%2 == 0 {
					if hasPlaceholder(x.Value) {
						*errs = append(*errs, specError{x.Line, path, "имя поля не может зависеть от параметра"})
					}
					c.Content = append(c.Content, x)
					continue
				}
				p := n.Content[i-1].Value
				if path != "" {
					p = path + "." + p
				}
				c.Content = append(c.Content, expand(x, p, o, errs))
				continue
			}
			at := fmt.Sprintf("%s[%d]", path, i)
			if toolsPath.MatchString(path) && x.Kind == yaml.ScalarNode {
				if x = conditionalTool(x, at, o, errs); x == nil {
					continue // not needed this time
				}
			}
			c.Content = append(c.Content, expand(x, at, o, errs))
		}
		return &c
	case yaml.ScalarNode:
		if toolsPath.MatchString(path) { // one tool without a list
			if n = conditionalTool(n, path, o, errs); n == nil {
				return &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
			}
			if _, cond := toolCondition(n.Value); cond != "" {
				return n
			}
		}
		if _, cond := toolCondition(n.Value); cond != "" && toolItem.MatchString(path) {
			return n // decided when the stages it asks about are over
		}
		if !hasPlaceholder(n.Value) {
			return n
		}
		fail := func(text string) *yaml.Node {
			*errs = append(*errs, specError{n.Line, path, text})
			return n
		}
		token := strings.HasSuffix(path, "program.git.token")
		if token && !(placeholder.FindString(n.Value) == strings.TrimSpace(n.Value) && o.secret(placeholder.FindStringSubmatch(n.Value)[1])) {
			return fail("здесь допускается имя секрета или параметр типа secret")
		}
		if fixedPaths.MatchString(path) && !token && !(o.open && openPaths.MatchString(path)) {
			return fail("параметры здесь не допускаются: это поле определяет, какой код выполняется. Передайте значение через команду, переменные окружения или вход")
		}
		if strings.HasSuffix(path, ".when") {
			return n // conditions are computed, not pasted
		}
		if m := placeholder.FindStringSubmatchIndex(n.Value); m[0] == 0 && m[1] == len(n.Value) && (o.open || !strings.HasSuffix(path, ".command")) {
			expr := n.Value[m[2]:m[3]]
			if o.secret(expr) != forSecrets(path) && !token {
				if o.secret(expr) {
					return fail("секрет можно передать только в environment.secrets")
				}
				if forSecrets(path) {
					return fail("здесь допускается только параметр типа secret")
				}
			}
			v, err := o.look(expr)
			if err != nil {
				return fail(err.Error())
			}
			var out yaml.Node
			if err := out.Encode(v); err != nil {
				return fail("значение нельзя подставить")
			}
			setLines(&out, n.Line)
			return &out
		}
		var bad error
		put := func(quote bool) string {
			return placeholder.ReplaceAllStringFunc(n.Value, func(m string) string {
				expr := placeholder.FindStringSubmatch(m)[1]
				if o.secret(expr) {
					bad = errors.New("секрет можно передать только в environment.secrets")
					return ""
				}
				v, err := o.look(expr)
				if err != nil {
					bad = err
					return ""
				}
				return plainText(v)
			})
		}
		text := ""
		if strings.HasSuffix(path, ".command") && !o.open {
			text, bad = expandCommand(n.Value, o)
		} else {
			text = put(false)
		}
		if bad != nil {
			return fail(bad.Error())
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: text, Line: n.Line}
	}
	return n
}

// forSecrets: names of secrets are given here.
func forSecrets(path string) bool {
	return strings.Contains(path, "environment.secrets.") || strings.Contains(path, "http.secrets.")
}

func setLines(n *yaml.Node, line int) {
	n.Line = line
	for _, c := range n.Content {
		setLines(c, line)
	}
}

// plainText is a value inside text: numbers without an exponent, lists by
// commas, objects as JSON.
func plainText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case []any:
		var out []string
		for _, e := range x {
			out = append(out, plainText(e))
		}
		return strings.Join(out, ",")
	case []string:
		return strings.Join(x, ",")
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// evalFlags make interpreters run text of an argument as code.
var evalFlags = []string{"-c", "/c", "/k", "-e", "--eval", "-p", "--print", "-command", "-encodedcommand", "-enc", "-ec", "-m", "-r", "--require", "-lc"}

var interpreter = regexp.MustCompile(`^(python[0-9.]*|py|pypy3?|node|go|deno|bun|ruby|perl|php|lua|rscript|julia|sh|bash|zsh|dash|cmd|powershell|pwsh)$`)

// expandCommand puts values into a command so that each stays inside its own
// argument and can neither add options nor become code.
func expandCommand(command string, o evalOptions) (string, error) {
	// Spaces inside placeholders must not split arguments.
	command = placeholder.ReplaceAllStringFunc(command, func(m string) string {
		return "${{" + strings.Join(strings.Fields(placeholder.FindStringSubmatch(m)[1]), "\x01") + "}}"
	})
	args, err := splitCommand(command)
	if err != nil {
		return "", err
	}
	script := false // an interpreter takes the first plain argument as a program
	if len(args) > 0 {
		name := strings.TrimSuffix(strings.ToLower(args[0][strings.LastIndexAny(args[0], `/\\`)+1:]), ".exe")
		script = interpreter.MatchString(name)
	}
	for i, a := range args {
		chooses := script && i > 0 && !strings.HasPrefix(a, "-")
		if chooses {
			script = false
		}
		if !hasPlaceholder(a) {
			continue
		}
		if i == 0 || chooses || slices.Contains(evalFlags, strings.ToLower(args[i-1])) {
			return "", errors.New("параметр не может быть программой или её кодом")
		}
		var bad error
		out := placeholder.ReplaceAllStringFunc(a, func(m string) string {
			expr := strings.ReplaceAll(placeholder.FindStringSubmatch(m)[1], "\x01", " ")
			if o.secret(expr) {
				bad = errors.New("секрет передаётся через environment.secrets: команда видна в списке процессов")
				return ""
			}
			v, err := o.look(expr)
			if err != nil {
				bad = err
			}
			return plainText(v)
		})
		if bad != nil {
			return "", bad
		}
		if strings.ContainsAny(out, "\"\x00\n\r") {
			return "", errors.New("значение для команды не может содержать кавычки и переводы строк")
		}
		if strings.HasPrefix(a, "${{") && strings.HasPrefix(out, "-") {
			if _, err := strconv.ParseFloat(out, 64); err != nil {
				return "", errors.New("значение для команды не может начинаться с «-»")
			}
		}
		args[i] = out
	}
	for i, a := range args {
		if a == "" || strings.ContainsFunc(a, func(r rune) bool { return r == ' ' || r == '\t' }) {
			args[i] = `"` + a + `"`
		}
	}
	return strings.Join(args, " "), nil
}
