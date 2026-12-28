package main

// Ways to do the work of a task. A task may name another action for devices
// with some system, and may allow its script to run in WebAssembly. Main
// chooses when it gives the work out: the agent receives a plain task.
//
// The code of all actions and the further files of a program lie in one
// archive, so they are kept, copied and deleted like any other program.

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// freshLevel: agents that know archives with an entry, packages of npm and
// the languages added with them.
const freshLevel = 17

const maxVariants = 8

// systemNames are the systems an action can be meant for.
var systemNames = []string{"linux", "windows", "darwin", "android", "browser"}

// SystemSpec is the action for devices with one system. What it leaves out,
// the input, files and resources, is that of the task.
type SystemSpec struct {
	OS       string            `json:"os"`
	Language string            `json:"language,omitempty"`
	Code     string            `json:"code,omitempty"`
	Files    map[string]string `json:"files,omitempty"`
	Command  string            `json:"command,omitempty"`
	Image    string            `json:"image,omitempty"`
	Args     []string          `json:"args,omitempty"`
	Profile  string            `json:"profile,omitempty"`
}

// TaskVariant is a way to do the work: on one system, or with Engine on any
// device that has it.
type TaskVariant struct {
	OS      string   `json:",omitempty"`
	Kind    string   `json:",omitempty"`
	File    string   `json:",omitempty"`
	Entry   string   `json:",omitempty"`
	Folder  string   `json:",omitempty"`
	Command string   `json:",omitempty"`
	Editor  string   `json:",omitempty"`
	Image   string   `json:",omitempty"`
	Args    []string `json:",omitempty"`
	Profile string   `json:",omitempty"`
	Tools   []string `json:",omitempty"`
	Engine  string   `json:",omitempty"`
}

// as is the task done in one of its ways.
func (j Job) as(v TaskVariant) Job {
	if v.Editor != j.Editor {
		j.Packages = nil // they are for the language of the task
	}
	j.Kind, j.File, j.Entry, j.Folder, j.Command, j.Editor, j.Image, j.Args, j.Profile, j.Tools, j.Engine = v.Kind, v.File, v.Entry, v.Folder, v.Command, v.Editor, v.Image, v.Args, v.Profile, v.Tools, v.Engine
	if j.Kind != "program" && j.Kind != "wasm" {
		j.Module = ""
	}
	j.Variants = nil
	return j
}

// fit chooses how a device does a task: the action for its system or the
// usual one, else WebAssembly. Without any it says why. Called with q locked.
func (q *queue) fit(j Job, n Node) (Job, refused) {
	one := j
	one.Variants = nil
	if len(j.Variants) == 0 {
		return one, q.refusal(one, n)
	}
	if one.Kind != "program" && one.Kind != "wasm" {
		one.Module = "" // the archive holds the code of other systems
	}
	for _, v := range j.Variants {
		if v.OS != "" && v.OS == n.OS {
			one = j.as(v)
			break
		}
	}
	no := q.refusal(one, n)
	if no.Code == "" {
		return one, no
	}
	for _, v := range j.Variants {
		if v.Engine == "" {
			continue
		}
		if x := j.as(v); q.refusal(x, n).Code == "" {
			return x, refused{}
		}
	}
	return one, no
}

// fresh: only agents of freshLevel do this right.
func (j Job) fresh() bool {
	return j.Entry != "" && (j.Editor == "ps1" || j.Editor == "go" || len(j.Attach) > 0) || j.Editor == "go" || (j.Editor == "js" || j.Editor == "ts") && len(j.Packages) > 0
}

/* Reading a description */

func (p ProgramSpec) checkSystems(at string, t TaskSpec, add func(field, text string)) {
	if len(p.Files) > 0 && p.Code == "" {
		add(at+".files", "дополнительные файлы сопровождают код программы (code)")
	}
	main := func(lang, file string) string {
		if lang == "" {
			if lang = editorOf(file); lang == "" {
				lang = "py"
			}
		}
		if file != "" && editorOf(file) == lang {
			return cleanFile(file)
		}
		return codeFiles[lang]
	}
	checkFiles(at+".files", p.Files, main(p.Language, p.File), add)
	seen := map[string]bool{}
	if len(p.Systems) >= maxVariants {
		add(at+".systems", fmt.Sprintf("систем — до %d", maxVariants-1))
	}
	if len(p.Systems) > 0 && p.Code == "" && p.Image == "" && p.Profile == "" {
		add(at+".systems", "действия по системам дополняют код, контейнер или программу устройства")
	}
	if len(p.Systems) > 0 && t.Control.Checkpoints {
		add(at+".systems", "контрольные точки недоступны: повтор может начаться на устройстве с другим действием")
	}
	for i, s := range p.Systems {
		at := fmt.Sprintf("%s.systems[%d]", at, i)
		switch {
		case !slices.Contains(systemNames[:4], s.OS):
			add(at+".os", "система — "+strings.Join(systemNames[:4], ", "))
		case seen[s.OS]:
			add(at+".os", "действие для этой системы уже указано")
		}
		seen[s.OS] = true
		n := 0
		for _, set := range []bool{s.Code != "", s.Image != "", s.Profile != "", s.Code == "" && s.Image == "" && s.Command != ""} {
			if set {
				n++
			}
		}
		if n != 1 {
			add(at, "укажите одно действие: code, command, image или profile")
		} else if s.Code == "" && s.Image == "" && s.Command != "" && p.Code == "" {
			add(at+".command", "другая команда возможна, если у программы есть код (code)")
		}
		if s.Code != "" && s.Language != "" && codeFiles[s.Language] == "" {
			add(at+".language", "язык — "+strings.Join(codeNames, ", "))
		}
		if len(s.Files) > 0 && s.Code == "" {
			add(at+".files", "дополнительные файлы сопровождают код программы (code)")
		}
		checkFiles(at+".files", s.Files, main(s.Language, ""), add)
	}
	if p.Convert == "" {
		return
	}
	lang := p.Language
	if lang == "" {
		lang = "py"
	}
	e := t.Environment
	switch {
	case p.Convert != "wasm":
		add(at+".convert", "преобразование — wasm")
	case p.Code == "" || engineOf(lang) == "":
		add(at+".convert", "в WebAssembly выполняется код на JavaScript и Python")
	case p.Command != "":
		add(at+".convert", "в WebAssembly собственная команда запуска не действует: уберите её или преобразование")
	case len(e.Packages) > 0:
		add(at+".convert", "в WebAssembly не устанавливаются библиотеки: уберите их или преобразование")
	case e.Setup != "":
		add(at+".convert", "в WebAssembly нет подготовки окружения: уберите её или преобразование")
	case len(e.Mounts) > 0:
		add(at+".convert", "в WebAssembly не подключаются папки хранилища: используйте файлы рядом с программой")
	case len(e.Streams) > 0:
		add(at+".convert", "в WebAssembly нет сети, поэтому потоковое чтение недоступно")
	case t.Resources.GPU != nil:
		add(at+".convert", "в WebAssembly недоступна видеокарта")
	case t.Distribute.Exchange:
		add(at+".convert", "в WebAssembly нет сети, поэтому обмен между запусками недоступен")
	}
}

const maxCodeFiles = 100

var badFileName = regexp.MustCompile(`[<>:"|?*\\\x00-\x1f]`)

func checkFiles(at string, files map[string]string, main string, add func(field, text string)) {
	if len(files) > maxCodeFiles {
		add(at, fmt.Sprintf("файлов — до %d; для большего проекта загрузите архив", maxCodeFiles))
	}
	seen := map[string]bool{strings.ToLower(main): true}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		low := strings.ToLower(name)
		switch {
		case !relPath(name) || badFileName.MatchString(name) || path.Clean(name) != name || name == "." || strings.HasPrefix(name, "_on/") || strings.HasPrefix(name, "."):
			add(at+"."+name, "имя файла указывается относительно программы, например lib/util.py")
		case seen[low]:
			add(at+"."+name, "такой файл уже есть")
		}
		seen[low] = true
	}
}

/* One archive for the code of a task */

type codeFile struct{ Name, Text string }

// mainOf is the file of a script with its bytes.
func mainOf(lang, code string) []byte {
	code = strings.ReplaceAll(code, "\r\n", "\n")
	if lang == "ps1" { // Windows PowerShell reads UTF-8 only with a mark
		code = byteMark + strings.TrimPrefix(code, byteMark)
	}
	return []byte(code)
}

// pack puts the code of a task and of its other ways into the request. lang
// is empty when the task itself is a container or a program of the device.
func (p ProgramSpec) pack(r *request, lang string) error {
	t := &r.Task
	files := map[string][]byte{}
	put := func(dir, lang, name string, code string, more map[string]string) {
		files[path.Join(dir, name)] = mainOf(lang, code)
		for k, v := range more {
			files[path.Join(dir, k)] = mainOf(editorOf(k), v)
		}
		if _, own := more["go.mod"]; lang == "go" && !own {
			files[path.Join(dir, "go.mod")] = []byte("module task\n\ngo 1.21\n")
		}
	}
	start := func(lang, file, command string) string {
		if command == "" && codeCommands[lang] != "" {
			return codeCommands[lang] + file
		}
		return command
	}
	needs := func(lang string) []string {
		if lang == "ts" && !slices.ContainsFunc(t.Tools, func(x string) bool { n, _, _, _ := parseTool(x); return n == "node" }) {
			return append(slices.Clone(t.Tools), "node>=22.6")
		}
		return t.Tools
	}
	tools := t.Tools
	if lang != "" {
		file := codeFiles[lang]
		if p.File != "" && editorOf(p.File) == lang {
			file = cleanFile(p.File)
		}
		put("", lang, file, p.Code, p.Files)
		t.Kind, t.Editor, t.File, t.Entry, t.Command, t.Tools = "program", lang, file, file, start(lang, file, p.Command), needs(lang)
	}
	for _, s := range p.Systems {
		v := TaskVariant{OS: s.OS, Tools: tools}
		switch {
		case s.Code != "":
			l := s.Language
			if l == "" {
				l = "py"
			}
			dir := "_on/" + s.OS
			put(dir, l, codeFiles[l], s.Code, s.Files)
			t.Tools = tools
			v.Kind, v.Editor, v.Entry, v.Folder, v.Command, v.Tools = "program", l, codeFiles[l], dir, start(l, codeFiles[l], s.Command), needs(l)
			if lang != "" {
				t.Tools = needs(lang)
			}
		case s.Image != "":
			v.Kind, v.Image, v.Args = "image", s.Image, slices.Clone(s.Args)
			if s.Command != "" {
				args, err := splitCommand(s.Command)
				if err != nil {
					return err
				}
				v.Args = append(args, v.Args...)
			}
		case s.Profile != "":
			v.Kind, v.Profile = "local", s.Profile
		default:
			v.Kind, v.Editor, v.Entry, v.Command = "program", lang, t.Entry, s.Command
		}
		t.Variants = append(t.Variants, v)
	}
	if p.Convert == "wasm" && lang != "" {
		// Versions of the interpreter outside do not matter inside.
		inside := slices.DeleteFunc(slices.Clone(tools), func(x string) bool { n, _, _, _ := parseTool(x); return n == "python" || n == "node" })
		t.Variants = append(t.Variants, TaskVariant{Kind: "wasm", Editor: lang, Entry: t.Entry, Tools: inside, Engine: engineOf(lang)})
	}
	if len(files) == 0 {
		return nil
	}
	if len(files) == 1 && lang != "" {
		// A single script stays what it was: agents of all versions run it.
		r.Binary, t.Entry = files[t.File], ""
		for i := range t.Variants {
			if t.Variants[i].Entry != "" {
				t.Variants[i].File, t.Variants[i].Entry = t.File, ""
			}
		}
		return nil
	}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate}) // without times: the same code is the same program
		if err == nil {
			_, err = w.Write(files[name])
		}
		if err != nil {
			return err
		}
	}
	if err := z.Close(); err != nil {
		return err
	}
	r.Binary = b.Bytes()
	if lang != "" {
		t.File = "project.zip"
	}
	for i := range t.Variants {
		if k := t.Variants[i].Kind; k == "program" || k == "wasm" {
			t.Variants[i].File = "project.zip"
		}
	}
	return nil
}

// unpackCode reads such an archive back: the text of the script and the
// other files.
func unpackCode(b []byte, j Job) ([]byte, []codeFile) {
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return b, nil
	}
	var main []byte
	var more []codeFile
	for _, f := range z.File {
		rd, err := f.Open()
		if err != nil {
			continue
		}
		text, _ := io.ReadAll(io.LimitReader(rd, maxEditable))
		rd.Close()
		if f.Name == path.Join(j.Folder, j.Entry) {
			main = text
		} else {
			more = append(more, codeFile{strings.TrimPrefix(f.Name, "_on/"), strings.TrimPrefix(strings.ToValidUTF8(string(text), "?"), byteMark)})
		}
	}
	return main, more
}

// scriptsIn are the languages a device runs in WebAssembly for this Main.
func scriptsIn(engines []string) (out []string) {
	for name, e := range wasmEngines {
		if slices.Contains(engines, engineMark(name)) {
			out = append(out, e.Languages...)
		}
	}
	slices.Sort(out)
	return
}

func childItems(n *yaml.Node) (out []*yaml.Node) {
	if n != nil && n.Kind == yaml.MappingNode {
		for i := 1; i < len(n.Content); i += 2 {
			out = append(out, n.Content[i])
		}
	}
	return
}

/* Engines on Main */

var engineMu sync.Mutex

// fetchPinned saves a file whose sum is known. It goes on when the agent that
// asked gives up: the next one finds the file.
func fetchPinned(from, to, sum string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", from, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{}).Do(req) // releases of GitHub lie behind a redirect
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return errors.New(resp.Status)
	}
	f, err := os.CreateTemp(filepath.Dir(to), ".engine-*")
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, 1<<30))
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil && hex.EncodeToString(h.Sum(nil)) != sum {
		err = errors.New("контрольная сумма не совпадает")
	}
	if err == nil {
		err = os.Rename(f.Name(), to)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

func (q *queue) engineFile(name string) string {
	return q.file + ".engine-" + wasmEngines[name].Sum[:24]
}

// serveEngine gives an agent the interpreter for scripts in WebAssembly. The
// large one is fetched by Main at the first request.
func (q *queue) serveEngine(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	e, ok := wasmEngines[name]
	if !ok || r.URL.Query().Get("sum") != "" && r.URL.Query().Get("sum") != e.Sum {
		http.Error(w, "На Main нет такой среды WebAssembly. Обновите агент", http.StatusNotFound)
		return
	}
	http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Minute))
	w.Header().Set("Content-Type", "application/octet-stream")
	if e.URL == "" {
		w.Header().Set("Content-Length", fmt.Sprint(len(quickJS)))
		w.Write(quickJS)
		return
	}
	file := q.engineFile(name)
	engineMu.Lock()
	var err error
	if !fileExists(file) {
		err = fetchPinned(e.URL, file, e.Sum)
	}
	engineMu.Unlock()
	if err != nil {
		http.Error(w, fmt.Sprintf("Main не загрузил %s для WebAssembly (%v). Без доступа к интернету сохраните %s как %s", e.Title, err, e.URL, filepath.Base(file)), http.StatusServiceUnavailable)
		return
	}
	http.ServeFile(w, r, file)
}
