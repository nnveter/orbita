package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

/* Helpers */

const tinyPlugin = `plugin_api: 1
id: com.example.tiny
name: Малый плагин
version: 1.0.0
author: Example
license: MIT
permissions: [code.native, tasks.submit, tasks.read, files.read.selected, files.write.outputs, settings.store]
settings:
  - {name: greeting, type: string, default: привет}
tools:
  - {id: echo, name: Эхо, template: templates/echo.yaml, menu: {files: [txt], param: file}}
  - {id: flow, name: Поток, template: templates/flow.yaml}
  - {id: inner, name: Внутренний, template: templates/inner.yaml, hidden: true}
ui:
  - {id: main, name: Страница, entry: ui/index.html, placement: nav, menu: {files: [txt]}}
`

func tinyFiles(change ...string) map[string]string {
	files := map[string]string{
		pluginFile: tinyPlugin,
		"LICENSE":  "MIT",
		"templates/echo.yaml": `orbita: 1
name: Эхо
params:
  - {name: file, type: file}
  - {name: text, type: string, default: hi}
task:
  program: {file: scripts/echo.py}
  input: {text: "${{ text }}"}
  environment: {files: ["${{ file }}"]}
  resources: {cpu: 1, memory_mib: 256}
`,
		"templates/flow.yaml": `orbita: 1
name: Поток
params: [{name: file, type: file, required: true}]
stages:
  - id: one
    task:
      program: {file: scripts/echo.py}
      environment: {files: ["${{ file }}"]}
      resources: {cpu: 1, memory_mib: 256}
  - id: two
    after: [one]
    template: inner
    params: {name: "${{ stages.one.output }}"}
`,
		"templates/inner.yaml": `orbita: 1
name: Внутренний
params: [{name: name, type: file}]
task:
  program: {file: scripts/echo.py}
  environment: {files: ["${{ name }}"]}
  resources: {cpu: 1, memory_mib: 256}
`,
		"scripts/echo.py": "print(input())\n",
		"ui/index.html":   "<!doctype html><html><head><title>t</title><script src=\"app.js\"></script></head><body></body></html>",
		"ui/app.js":       "orbita.ready.then(() => {});\n",
	}
	for i := 0; i+1 < len(change); i += 2 {
		files[pluginFile] = strings.Replace(files[pluginFile], change[i], change[i+1], 1)
	}
	return files
}

func folderFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.Contains(p, "__pycache__") {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func readTestPlugin(t *testing.T, archive []byte) (*pluginPackage, error) {
	t.Helper()
	dir := t.TempDir()
	at := filepath.Join(dir, "in.zip")
	if err := os.WriteFile(at, archive, 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := readPlugin(at, "", false, filepath.Join(dir, "out.zip"))
	if p != nil {
		t.Cleanup(p.drop)
	}
	return p, err
}

// previewZip sends an archive the way the panel does.
func previewZip(t *testing.T, url, key string, archive []byte) (pluginPreview, error) {
	t.Helper()
	req, _ := http.NewRequest("POST", url+"/work/program?file=plugin.zip&offset=0&done=1", bytes.NewReader(archive))
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var kept keptProgram
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&kept) != nil {
		return pluginPreview{}, fmt.Errorf("upload: %s", resp.Status)
	}
	var p pluginPreview
	return p, func() error {
		err := work(url, key, workRequest{Action: "plugin-preview", Plugin: &pluginRequest{Module: kept.Module}}, &p)
		return err
	}()
}

func agree(p pluginPreview) *pluginRequest {
	return &pluginRequest{Token: p.Token, Hash: p.Hash, Permissions: p.Manifest.Permissions}
}

func installFiles(t *testing.T, url string, files map[string]string) pluginPreview {
	t.Helper()
	p, err := previewZip(t, url, "admin", zipOf(t, files))
	if err == nil {
		err = work(url, "admin", workRequest{Action: "plugin-install", Plugin: agree(p)}, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func trust(t *testing.T, url string, names ...string) {
	t.Helper()
	for _, n := range names {
		if err := call(url, "action", "admin", request{Action: "trust", Task: Task{Name: n}}, new(any)); err != nil {
			t.Fatal(err)
		}
	}
}

func refusedWith(t *testing.T, err error, words string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), words) {
		t.Fatalf("got %v, want a refusal with %q", err, words)
	}
}

const tinyEcho = "com.example.tiny:echo"

/* Versions */

func TestSemver(t *testing.T) {
	order := []string{"0.9.9", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "1.0.1", "1.10.0", "2.0.0"}
	for i := 1; i < len(order); i++ {
		a, ok1 := parseSemver(order[i-1])
		b, ok2 := parseSemver(order[i])
		if !ok1 || !ok2 || a.compare(b) >= 0 || b.compare(a) <= 0 {
			t.Error(order[i-1], "must be before", order[i])
		}
	}
	for _, bad := range []string{"1", "1.0", "01.0.0", "1.0.0-", "1.0.0-01", "v1.0.0", "1.0.0 ", "", "1.0.x"} {
		if _, ok := parseSemver(bad); ok {
			t.Error("accepted", bad)
		}
	}
	for _, c := range []struct {
		v, want string
		fits    bool
	}{{"1.10.1", ">=1.10.1", true}, {"1.10.0", ">=1.10.1", false}, {"1.10.1", ">= 1.10, <2", true}, {"2.0.0", ">=1.10 <2", false}, {"1.10.1", "^1.4", true}, {"2.0.0", "^1.4", false},
		{"0.3.1", "^0.3.0", true}, {"0.4.0", "^0.3.0", false}, {"1.4.9", "~1.4.2", true}, {"1.5.0", "~1.4.2", false}, {"1.10.7", "1.10", true}, {"1.11.0", "1.10", false}, {"3.0.0", "^1 || ^3", true}, {"1.0.0", "", true}} {
		v, _ := parseSemver(c.v)
		if ok, err := semverFits(v, c.want); err != nil || ok != c.fits {
			t.Errorf("%s fits %q: %v %v", c.v, c.want, ok, err)
		}
	}
	for _, bad := range []string{">", "abc", ">=1.x", "1 ||", "||"} {
		if _, err := semverFits(semver{}, bad); err == nil {
			t.Error("accepted", bad)
		}
	}
}

/* The package */

func TestPluginManifestIsStrict(t *testing.T) {
	if _, err := readTestPlugin(t, zipOf(t, tinyFiles())); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][3]string{
		{"plugin_api: 1", "plugin_api: 2", "Plugin API 1"},
		{"plugin_api: 1\n", "", "plugin_api"},
		{"author: Example\n", "", "author"},
		{"license: MIT\n", "", "license"},
		{"name: Малый плагин", "nmae: x", "неизвестное поле"},
		{"version: 1.0.0", "version: 1.0", "SemVer"},
		{"version: 1.0.0", "version: 1.0.0\nversion: 1.0.1", "дважды"},
		{"id: com.example.tiny", "id: Tiny", "идентификатор"},
		{"id: com.example.tiny", "id: orbita.video", "зарезервированы"},
		{"id: com.example.tiny", "id: \"com.example:x\"", "идентификатор"},
		{"tasks.submit", "tasks.everything", "неизвестное разрешение"},
		{"{id: flow,", "{id: echo,", "уже есть"},
		{"templates/echo.yaml", "templates/none.yaml", "нет файла"},
		{"templates/echo.yaml", "../echo.yaml", "за пределы"},
		{"ui/index.html", "/etc/index.html", "относительно пакета"},
		{"ui/index.html", "ui/app.js", ".html"},
		{"param: file", "param: text", "menu.param"},
		{"code.native, ", "", "code.native"},
		{"settings:\n", "requires: {orbita: \">>1\"}\nsettings:\n", "требование к версии"},
		{"type: string", "type: secret", "тип настройки"},
	} {
		_, err := readTestPlugin(t, zipOf(t, tinyFiles(c[0], c[1])))
		if err == nil || !strings.Contains(err.Error(), c[2]) {
			t.Errorf("%q instead of %q: %v", c[1], c[0], err)
		}
	}
}

// What a template of a plugin may not do is found before it is installed.
func TestPluginTemplatesAreBounded(t *testing.T) {
	for _, c := range [][2]string{
		{"program: {git: {repo: a/b}, command: make}", "git"},
		{"program: {module: " + strings.Repeat("a", 64) + ", file: x.py}", "module"},
		{"program: {job: ABC}", "job"},
		{"program: {image: 'python:3.13'}", "sha256"},
		{"program: {file: scripts/none.py}", "нет файла"},
		{"program: {file: scripts/echo.py}\n  environment: {packages: [numpy]}", "environment.install"},
		{"program: {file: scripts/echo.py}\n  environment: {secrets: {KEY: github}}", "секрет выбирает пользователь"},
		{"program: {file: scripts/echo.py}\n  environment: {tools: [exiftool]}", "dependencies"},
		{"program: {file: scripts/echo.py}\n  environment: {mounts: [{folder: a}]}", "files.mount"},
		{"program: {file: scripts/echo.py}\n  resources: {gpu: {count: 1}}", "gpu"},
		{"program: {file: scripts/echo.py}\n  result: {notify: 'https://evil.example'}", "network"},
	} {
		files := tinyFiles()
		files["templates/echo.yaml"] = "orbita: 1\nname: x\nparams: [{name: file, type: file}]\ntask:\n  " + c[0] + "\n"
		_, err := readTestPlugin(t, zipOf(t, files))
		if err == nil || !strings.Contains(err.Error(), c[1]) {
			t.Errorf("%s: %v", c[0], err)
		}
	}
	files := tinyFiles()
	files["templates/echo.yaml"] = "orbita: 1\nopen: true\nname: x\nparams: [{name: file, type: file, default: 'folder:'}]\ntask: {program: {file: scripts/echo.py}}\n"
	_, err := readTestPlugin(t, zipOf(t, files))
	refusedWith(t, err, "не может выбирать программу")
	refusedWith(t, err, "значение по умолчанию недопустимо")
}

func TestPluginArchiveTraps(t *testing.T) {
	raw := func(f func(w *zip.Writer)) []byte {
		var b bytes.Buffer
		w := zip.NewWriter(&b)
		for name, text := range tinyFiles() {
			x, _ := w.Create(name)
			io.WriteString(x, text)
		}
		f(w)
		w.Close()
		return b.Bytes()
	}
	put := func(name, text string) []byte {
		return raw(func(w *zip.Writer) { x, _ := w.Create(name); io.WriteString(x, text) })
	}
	link := raw(func(w *zip.Writer) {
		h := &zip.FileHeader{Name: "scripts/link"}
		h.SetMode(os.ModeSymlink | 0o777)
		x, _ := w.CreateHeader(h)
		io.WriteString(x, "../../../etc/passwd")
	})
	bomb := raw(func(w *zip.Writer) {
		x, _ := w.Create("zeros.bin")
		b := make([]byte, 1<<20)
		for range 64 {
			x.Write(b)
		}
	})
	many := raw(func(w *zip.Writer) {
		for i := range maxPluginFiles + 1 {
			w.Create(fmt.Sprintf("many/%d", i))
		}
	})
	// The header says ten bytes, the data are more.
	liar := put("liar.bin", strings.Repeat("x", 5000))
	at := bytes.LastIndex(liar, []byte("liar.bin"))
	binary.LittleEndian.PutUint32(liar[at-46+24:], 10)
	for name, c := range map[string]struct {
		zip  []byte
		want string
	}{
		"slip":            {put("../evil.py", "x"), "Недопустимый путь"},
		"deep":            {put("scripts/../../evil.py", "x"), "Недопустимый путь"},
		"absolute":        {put("/etc/evil", "x"), "Недопустимый путь"},
		"drive":           {put("C:/evil", "x"), "Недопустимый путь"},
		"slashes":         {put(`..\evil.py`, "x"), "Недопустимый путь"},
		"device":          {put("scripts/con.py", "x"), "зарезервировано"},
		"nested":          {put(strings.Repeat("a/", maxPluginDepth)+"x", "x"), "вложенность"},
		"same":            {put("Scripts/ECHO.py", "x"), "совпадают"},
		"file and folder": {put("scripts/echo.py/x", "x"), "совпадают"},
		"link":            {link, "символическую ссылку"},
		"bomb":            {bomb, "бомба"},
		"many":            {many, "файлов"},
		"liar":            {liar, "поврежд"},
		"not zip":         {[]byte("hello"), "ZIP"},
		"empty":           {zipOf(t, map[string]string{"a": "b"}), pluginFile},
	} {
		if _, err := readTestPlugin(t, c.zip); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The same files give the same digest however they were packed; any change
// gives another one.
func TestPluginDigest(t *testing.T) {
	a, err := readTestPlugin(t, zipOf(t, tinyFiles()))
	if err != nil {
		t.Fatal(err)
	}
	inside := map[string]string{}
	for k, v := range tinyFiles() {
		inside["tiny-main/"+k] = v
	}
	b, err := readTestPlugin(t, zipOf(t, inside))
	if err != nil || a.hash != b.hash {
		t.Fatal(err, a.hash, b.hash)
	}
	if f, err := os.ReadFile(a.file); err != nil || digest(f) != a.hash {
		t.Fatal("the digest is not that of the kept package", err)
	}
	files := tinyFiles()
	files["ui/app.js"] += "\n"
	c, err := readTestPlugin(t, zipOf(t, files))
	if err != nil || c.hash == a.hash || c.tools[0].Code == a.tools[0].Code {
		t.Fatal("a change of a page keeps the consent", err)
	}
}

/* Life */

func (r *robot) trusted() *robot {
	var names []string
	for i := range r.nodes {
		r.nodes[i].Tools = map[string][]string{"python": {"3.13"}}
		names = append(names, r.nodes[i].Name)
	}
	trust(r.t, r.url, names...)
	return r
}

func TestPluginLife(t *testing.T) {
	r := newRobot(t, "a").trusted()
	admin := func(a workRequest) error { return work(r.url, "admin", a, nil) }
	id := "com.example.tiny"
	p, err := previewZip(t, r.url, "admin", zipOf(t, tinyFiles()))
	if err != nil {
		t.Fatal(err)
	}
	if p.State != "new" || len(p.Tools) != 3 || p.Tools[0].Isolation != "native" || len(p.Warnings) == 0 {
		t.Fatalf("%+v", p)
	}
	// Nothing is there before a consent, and a consent is to all of it.
	refusedWith(t, admin(workRequest{Action: "launch", Template: tinyEcho}), "не найден")
	refusedWith(t, admin(workRequest{Action: "plugin-install", Plugin: &pluginRequest{Token: p.Token, Hash: p.Hash}}), "разрешения")
	refusedWith(t, admin(workRequest{Action: "plugin-install", Plugin: &pluginRequest{Token: p.Token, Hash: strings.Repeat("0", 64), Permissions: p.Manifest.Permissions}}), "другое содержимое")
	// Pressing twice installs once.
	var wg sync.WaitGroup
	errs := make([]error, 5)
	for i := range errs {
		wg.Go(func() { errs[i] = admin(workRequest{Action: "plugin-install", Plugin: agree(p)}) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if x := r.q.plugin(id); len(r.q.Plugins) != 1 || len(x.Versions) != 1 || x.Current != 1 {
		t.Fatalf("%+v", r.q.Plugins)
	}
	// Tools are templates: in the list, in the plan, in tasks.
	var list []templateView
	work(r.url, "admin", workRequest{Action: "templates"}, &list)
	if i := slices.IndexFunc(list, func(v templateView) bool { return v.ID == tinyEcho }); i < 0 || list[i].PluginVersion != "1.0.0" || len(list[i].Params) != 2 {
		t.Fatal("no tool in the list")
	}
	if slices.ContainsFunc(list, func(v templateView) bool { return strings.HasSuffix(v.ID, ":inner") }) {
		t.Fatal("a hidden tool is listed")
	}
	refusedWith(t, admin(workRequest{Action: "template-copy", ID: tinyEcho}), "не копируется")
	refusedWith(t, admin(workRequest{Action: "template-delete", ID: tinyEcho}), "владелец")
	refusedWith(t, admin(workRequest{Action: "template-approve", ID: tinyEcho, Version: 1}), "при установке")

	first := r.launch(workRequest{Template: tinyEcho})
	j, _ := r.q.find(first.ID)
	if j.Plugin == nil || j.Plugin.N != 1 || j.Module != p.Hash || j.Env["PLUGIN_GREETING"] != "привет" || j.File != "plugin.zip" || j.Command != "python scripts/echo.py" {
		t.Fatalf("%+v", j.Task)
	}
	// A schedule and a rule for the tests below.
	if err := admin(workRequest{Action: "schedule", Schedule: &workSchedule{Launch: Launch{Template: tinyEcho}, Cron: "0 0 1 1 *"}}); err != nil {
		t.Fatal(err)
	}
	if err := admin(workRequest{Action: "rule-save", Rule: &Rule{Name: "files", On: "storage", Folder: "in", Launch: Launch{Template: tinyEcho, Params: map[string]any{"file": "${{ event.file }}"}}}}); err != nil {
		t.Fatal(err)
	}
	own := r.launch(workRequest{Text: "orbita: 1\nname: Своя\nstages:\n  - {id: a, task: {program: {code: 'print(1)'}, resources: {memory_mib: 256}}}\n  - {id: b, after: [a], template: '" + tinyEcho + "'}\n"})

	// Update while they wait.
	next := tinyFiles("version: 1.0.0", "version: 1.1.0", "settings.store]", "settings.store, gpu]")
	next["scripts/echo.py"] = "print('new')\n"
	p2, err := previewZip(t, r.url, "admin", zipOf(t, next))
	if err != nil {
		t.Fatal(err)
	}
	if c := p2.Change; p2.State != "update" || c == nil || !slices.Equal(c.Permissions, []string{"gpu"}) || !slices.Equal(c.Changed, []string{pluginFile, "scripts/echo.py"}) {
		t.Fatalf("%s %+v", p2.State, p2.Change)
	}
	refusedWith(t, admin(workRequest{Action: "plugin-install", Plugin: &pluginRequest{Token: p2.Token, Hash: p2.Hash, Permissions: p.Manifest.Permissions}}), "gpu")
	if err := admin(workRequest{Action: "plugin-install", Plugin: agree(p2)}); err != nil {
		t.Fatal(err)
	}
	if err := admin(workRequest{Action: "plugin-disable", ID: id}); err != nil {
		t.Fatal(err)
	}

	// Switched off: every way in is closed.
	off := "выключен"
	refusedWith(t, admin(workRequest{Action: "launch", Template: tinyEcho}), off)
	refusedWith(t, admin(workRequest{Action: "launch", Template: tinyEcho, Version: 1}), off)
	refusedWith(t, admin(workRequest{Action: "launch", Text: "orbita: 1\nname: x\nstages: [{id: a, template: '" + tinyEcho + "'}]\n"}), off)
	refusedWith(t, admin(workRequest{Action: "launch", Text: "orbita: 1\nname: x\nstages: [{id: a, template: '" + tinyEcho + "', version: 1}]\n"}), off)
	refusedWith(t, admin(workRequest{Action: "schedule", Schedule: &workSchedule{Launch: Launch{Template: tinyEcho}, Cron: "0 0 1 1 *"}}), off)
	refusedWith(t, admin(workRequest{Action: "relaunch", ID: first.ID}), off)
	refusedWith(t, admin(workRequest{Action: "relaunch", ID: first.ID, Latest: true}), off)
	refusedWith(t, call(r.url, "action", "admin", request{Action: "repeat", ID: first.ID}, new(any)), off)
	r.q.Lock()
	db := r.q.database
	db.Jobs = append(slices.Clone(db.Jobs), Job{ID: "GROUP", State: "done", Plan: &Plan{Parts: 1}, Task: j.Task}, Job{ID: "PART", Parent: "GROUP", Index: 1, State: "done", Task: j.Task})
	if err := r.q.save(db); err != nil {
		t.Fatal(err)
	}
	r.q.Unlock()
	refusedWith(t, admin(workRequest{Action: "rerun-one", ID: "GROUP", workMore: workMore{Part: 1}}), off)
	for _, a := range []string{"repeat", "repeat-failed", "redo"} {
		refusedWith(t, call(r.url, "action", "admin", request{Action: a, ID: "GROUP"}, new(any)), off)
	}
	refusedWith(t, admin(workRequest{Action: "plugin-ui-open", ID: id, Plugin: &pluginRequest{uiRequest: uiRequest{Page: "main"}}}), off)
	list = nil
	work(r.url, "admin", workRequest{Action: "templates"}, &list)
	if slices.ContainsFunc(list, func(v templateView) bool { return v.Plugin != "" }) {
		t.Fatal("tools of a plugin that is off are listed")
	}
	r.put("in/new.txt", "x")
	before := len(r.q.Jobs)
	r.until("the rule", func() bool { return len(r.q.Rules[0].Log) > 0 })
	if e := r.q.Rules[0].Log[0]; !strings.Contains(e.Error, off) || len(r.q.Jobs) > before+1 {
		t.Fatalf("%+v", e)
	}
	r.q.Lock()
	sched := r.q.Schedules[0]
	r.q.Unlock()
	r.q.startLater(sched, time.Now())
	if e := r.q.Schedules[0].Error; !strings.Contains(e, off) {
		t.Fatal(e)
	}

	// Accepted work goes on with its version, also after a restart.
	r.reopen()
	trust(t, r.url, "a")
	var ran []Job
	r.answer = func(j Job) Result { ran = append(ran, j); return Result{Output: "ok"} }
	r.until("the accepted work", func() bool {
		x, _ := r.q.find(first.ID)
		return x.State == "done" && r.q.chain(own.Chain).State != "running"
	})
	if c := r.q.chain(own.Chain); c.State != "done" {
		t.Fatal(c.Error, c.Stages)
	}
	for _, j := range ran {
		if j.Plugin != nil && (j.Module != p.Hash || j.Plugin.N != 1) {
			t.Fatal("accepted work took other code", j.Plugin)
		}
	}
	x := r.q.plugin(id)
	if !x.Disabled || x.Current != 2 || len(x.Versions) != 2 {
		t.Fatalf("after the restart: %+v", x)
	}

	// On again, back, and the very same version for a repeat.
	admin = func(a workRequest) error { return work(r.url, "admin", a, nil) }
	if err := admin(workRequest{Action: "plugin-enable", ID: id}); err != nil {
		t.Fatal(err)
	}
	now := r.launch(workRequest{Template: tinyEcho})
	if j, _ := r.q.find(now.ID); j.Module != p2.Hash {
		t.Fatal("new work has old code")
	}
	if err := call(r.url, "action", "admin", request{Action: "repeat", ID: first.ID}, new(any)); err != nil {
		t.Fatal(err)
	}
	if j := r.q.Jobs[len(r.q.Jobs)-1]; j.Module != p.Hash || j.Plugin.N != 1 {
		t.Fatal("a repeat took other code")
	}
	if err := admin(workRequest{Action: "plugin-rollback", ID: id, Version: 1}); err != nil {
		t.Fatal(err)
	}
	if j, _ := r.q.find(r.launch(workRequest{Template: tinyEcho}).ID); j.Module != p.Hash {
		t.Fatal("no return to the earlier version")
	}
	var ok struct{ OK bool }
	if work(r.url, "admin", workRequest{Action: "plugin-verify", ID: id}, &ok); !ok.OK {
		t.Fatal("the package is damaged")
	}
	// The same archive again repairs and changes nothing.
	installFiles(t, r.url, tinyFiles())
	if x := r.q.plugin(id); x.Current != 1 || len(x.Versions) != 2 {
		t.Fatalf("%+v", x)
	}

	// Removing leaves results, files and the work under way.
	live := r.launch(workRequest{Template: tinyEcho})
	jobs, files := len(r.q.Jobs), len(r.q.Files)
	if err := admin(workRequest{Action: "plugin-remove", ID: id}); err != nil {
		t.Fatal(err)
	}
	refusedWith(t, admin(workRequest{Action: "launch", Template: tinyEcho}), "удалён")
	refusedWith(t, call(r.url, "action", "admin", request{Action: "repeat", ID: first.ID}, new(any)), "удалён")
	if len(r.q.Jobs) != jobs || len(r.q.Files) != files || len(r.q.Rules) != 1 {
		t.Fatal("something else was deleted")
	}
	r.until("the last task", func() bool { x, _ := r.q.find(live.ID); return x.State == "done" })
	r.until("the rest", func() bool { return len(r.q.index().pending) == 0 })
	if err := admin(workRequest{Action: "plugin-purge", ID: id}); err != nil || r.q.plugin(id) != nil {
		t.Fatal("the record stays", err)
	}
	b, _ := os.ReadFile(r.q.auditPath())
	for _, x := range []string{"plugin-install", "plugin-disable", "plugin-enable", "plugin-rollback", "plugin-remove", "ошибка: "} {
		if !strings.Contains(string(b), x) {
			t.Error("not in the journal:", x)
		}
	}
}

// A failed update leaves the working version; an ID cannot be taken over.
func TestPluginUpdateFails(t *testing.T) {
	r := newRobot(t, "a").trusted()
	installFiles(t, r.url, tinyFiles())
	broken := tinyFiles("version: 1.0.0", "version: 2.0.0")
	delete(broken, "scripts/echo.py")
	if _, err := previewZip(t, r.url, "admin", zipOf(t, broken)); err == nil {
		t.Fatal("a broken package passed")
	}
	p, err := previewZip(t, r.url, "admin", zipOf(t, tinyFiles("version: 1.0.0", "version: 2.0.0\nrequires: {orbita: '>=99'}")))
	if err != nil || p.Problem == "" {
		t.Fatal(err, p.Problem)
	}
	refusedWith(t, work(r.url, "admin", workRequest{Action: "plugin-install", Plugin: agree(p)}, nil), "несовместим")
	r.q.Lock()
	r.q.updatePlugin("com.example.tiny", func(p *Plugin) { p.Source = PluginSource{Kind: "github", Repo: "me/tiny", RepoID: 7} })
	r.q.Unlock()
	p, err = previewZip(t, r.url, "admin", zipOf(t, tinyFiles("version: 1.0.0", "version: 2.0.0")))
	if err != nil || p.OtherSource != "github.com/me/tiny" {
		t.Fatal(err, p.OtherSource)
	}
	refusedWith(t, work(r.url, "admin", workRequest{Action: "plugin-install", Plugin: agree(p)}, nil), "другого источника")
	if x := r.q.plugin("com.example.tiny"); x.Current != 1 || len(x.Versions) != 1 {
		t.Fatal("the working version is gone")
	}
	r.launch(workRequest{Template: tinyEcho})
	// Leftovers of previews go away with time.
	r.q.tidyPlugins(time.Now().Add(48 * time.Hour))
	if list, _ := filepath.Glob(r.q.file + ".plugin-stage-*"); len(list) != 0 {
		t.Fatal(list)
	}
}

func TestPluginRights(t *testing.T) {
	r := newRobot(t, "a").trusted()
	installFiles(t, r.url, tinyFiles())
	r.q.Shared["a"] = true
	id := "com.example.tiny"
	bob := addUser(t, r.q, "bob", false)
	mia := addUser(t, r.q, "mia", false, permPluginsManage)
	viewer := addUser(t, r.q, "vic", false, permPluginsView)
	refusedWith(t, work(r.url, bob, workRequest{Action: "launch", Template: tinyEcho}, nil), "недоступен")
	for _, a := range []string{"plugin", "plugin-disable", "plugin-remove", "plugin-access", "plugin-settings", "plugin-preview", "plugin-install", "plugin-rollback", "plugin-file", "github-connections", "github-token-add"} {
		if err := work(r.url, bob, workRequest{Action: a, ID: id, Version: 1}, nil); err == nil {
			t.Error("a user may", a)
		}
	}
	var seen []pluginView
	if work(r.url, bob, workRequest{Action: "plugins"}, &seen); len(seen) != 0 {
		t.Fatal("seen without a right")
	}
	if work(r.url, viewer, workRequest{Action: "plugins"}, &seen); len(seen) != 1 || slices.Contains(seen[0].Rights, "manage") {
		t.Fatalf("%+v", seen)
	}
	if err := work(r.url, viewer, workRequest{Action: "plugin-disable", ID: id}, nil); err == nil {
		t.Fatal("a viewer switched it off")
	}
	// One tool for one user; approval is that of the installation.
	if err := work(r.url, mia, workRequest{Action: "plugin-access", ID: id, Plugin: &pluginRequest{Access: map[string][]string{"bob": {"run:echo"}}}}, nil); err != nil {
		t.Fatal(err)
	}
	var out started
	if err := work(r.url, bob, workRequest{Action: "launch", Template: tinyEcho}, &out); err != nil {
		t.Fatal(err)
	}
	file := r.put("secret.txt", "x")
	refusedWith(t, work(r.url, bob, workRequest{Action: "launch", Template: id + ":flow", Params: map[string]any{"file": file.ID}}, nil), "недоступен")
	refusedWith(t, work(r.url, bob, workRequest{Action: "launch", Template: id + ":inner"}, nil), "недоступен")
	// The source and what it runs stay hidden, also through a task.
	var d struct{ Text string }
	work(r.url, bob, workRequest{Action: "template", ID: tinyEcho}, &d)
	if d.Text != "" {
		t.Fatal("the source is shown")
	}
	refusedWith(t, work(r.url, bob, workRequest{Action: "export", ID: out.ID}, nil), "недоступен")
	j, _ := r.q.find(out.ID)
	if err := work(r.url, bob, workRequest{Action: "launch", Text: "orbita: 1\nname: x\ntask: {program: {module: " + j.Module + ", file: plugin.zip, command: python scripts/echo.py}}\n"}, nil); err == nil {
		t.Fatal("the package ran without the plugin")
	}
	if err := call(r.url, "action", bob, request{Action: "repeat", ID: out.ID}, new(any)); err != nil {
		t.Fatal(err)
	}
	// The right is taken away: no repeats either.
	work(r.url, "admin", workRequest{Action: "plugin-access", ID: id, Plugin: &pluginRequest{Access: map[string][]string{}}}, nil)
	refusedWith(t, call(r.url, "action", bob, request{Action: "repeat", ID: out.ID}, new(any)), "недоступен")
	refusedWith(t, work(r.url, bob, workRequest{Action: "relaunch", ID: out.ID}, nil), "недоступен")
	// Nobody marks a task as a plugin's from outside.
	x := pyTask("fake")
	x.Plugin = &PluginRun{ID: id, N: 1, Outputs: true}
	var made Job
	if err := call(r.url, "submit", "admin", x, &made); err != nil || made.Plugin != nil {
		t.Fatal(err, made.Plugin)
	}
}

// Code of a plugin may name any file; it gets only those that were chosen or
// made by the same chain.
func TestPluginReach(t *testing.T) {
	r := newRobot(t, "a").trusted()
	installFiles(t, r.url, tinyFiles())
	mine, other := r.put("docs/mine.txt", "mine"), r.put("private/other.txt", "other")
	flow := func(says string) ChainRun {
		r.answer = func(j Job) Result { return Result{Output: says} }
		out := r.launch(workRequest{Template: "com.example.tiny:flow", Params: map[string]any{"file": mine.ID}})
		r.until("the end", func() bool { return r.q.chain(out.Chain).State != "running" })
		return *r.q.chain(out.Chain)
	}
	if c := flow(mine.ID); c.State != "done" {
		t.Fatal(c.Error)
	}
	for _, x := range []string{other.ID, "private/other.txt", "folder:private", "folder:", "files:" + mine.ID + "," + other.ID} {
		if c := flow(x); c.State != "failed" || !strings.Contains(c.Error, "не был выбран") {
			t.Errorf("%s: %s %s", x, c.State, c.Error)
		}
	}
	// A result of the chain itself is fine.
	r.files = func(j Job) map[string]string {
		if j.Stage == "one" {
			return map[string]string{"made.txt": "x"}
		}
		return nil
	}
	if c := flow("Цепочки"); c.State != "failed" { // not everything of all chains
		t.Fatal(c.State)
	}
	made := ""
	for _, f := range r.q.Files {
		if strings.HasSuffix(f.Name, "made.txt") {
			made = parentOf(f.Name)
		}
	}
	if c := flow("folder:" + made); c.State != "failed" { // that of another run
		t.Fatal(c.State)
	}
}

// Native code runs only on trusted devices, whatever the plugin says.
func TestPluginPlacement(t *testing.T) {
	r := newRobot(t, "a", "b")
	for i := range r.nodes {
		r.nodes[i].Tools = map[string][]string{"python": {"3.13"}}
	}
	installFiles(t, r.url, tinyFiles())
	r.step()
	var plan taskPlan
	if err := work(r.url, "admin", workRequest{Action: "launch", Template: tinyEcho, Check: true}, &plan); err != nil || plan.State != "none" || !strings.Contains(plan.Devices[0].Reason, "доверенным") {
		t.Fatalf("%v %+v", err, plan)
	}
	out := r.launch(workRequest{Template: tinyEcho})
	r.step()
	r.step()
	if j, _ := r.q.find(out.ID); j.State != "pending" || len(r.ran) != 0 {
		t.Fatal("ran on a device nobody trusts")
	}
	trust(t, r.url, "b")
	r.until("the run", func() bool { j, _ := r.q.find(out.ID); return j.State == "done" })
	if j, _ := r.q.find(out.ID); j.Worker != "b" {
		t.Fatal(j.Worker)
	}
	box := Job{Task: Task{Kind: "image", Resources: Resources{1, 256}, TaskExtra: TaskExtra{Plugin: &PluginRun{ID: "x"}}}}
	n := r.nodes[0]
	n.Builders, n.Level = []string{"image"}, sandboxLevel-1
	if got := r.q.refusal(box, n); got.Code != "agent" {
		t.Fatal(got)
	}
	if n.Level++; r.q.refusal(box, n) != (refused{}) {
		t.Fatal(r.q.refusal(box, n))
	}
	args := strings.Join(sandboxArgs(box), " ")
	for _, x := range []string{"--network none", "--cap-drop ALL", "--read-only", "no-new-privileges"} {
		if !strings.Contains(args, x) {
			t.Error("no", x)
		}
	}
	if box.Plugin.Network = true; strings.Contains(strings.Join(sandboxArgs(box), " "), "--network") {
		t.Error("the network that was agreed to is closed")
	}
}

/* Programs on devices */

const toolPlugin = `plugin_api: 1
id: com.example.tools
name: Программы
version: 1.0.0
author: Example
license: MIT
permissions: [code.native]
dependencies:
  - tool: mytool
    title: My Tool
    license: MIT
    check: {command: mytool, arg: --version, pattern: 'mytool (\d+\.\d+)'}
    install:
      linux-amd64: {url: "https://example.com/mytool.zip", sha256: "SUM", exe: bin/mytool}
tools:
  - {id: use, name: Использовать, template: t.yaml}
`

func TestPluginDependencies(t *testing.T) {
	r := newRobot(t, "a").trusted()
	sum := strings.Repeat("ab", 32)
	files := map[string]string{pluginFile: strings.Replace(toolPlugin, "SUM", sum, 1), "t.yaml": "orbita: 1\nname: x\ntask: {program: {file: x.py}, environment: {tools: [mytool>=2]}, resources: {memory_mib: 256}}\n", "x.py": ""}
	installFiles(t, r.url, files)
	r.nodes[0].Arch = "amd64"
	r.step()
	var cfg agentConfig
	if err := call(r.url, "config", "worker", Poll{Node: r.nodes[0]}, &cfg); err != nil || len(cfg.Programs) != 1 || cfg.Programs[0].Install != nil {
		t.Fatalf("%v %+v", err, cfg.Programs)
	}
	name := cfg.Programs[0].Name
	var plan taskPlan
	work(r.url, "admin", workRequest{Action: "launch", Template: "com.example.tools:use", Check: true}, &plan)
	if plan.State != "none" || plan.Devices[0].Reason != "нет mytool>=2" {
		t.Fatalf("%+v", plan.Devices)
	}
	// A program of the same name nobody checked does not count.
	r.nodes[0].Tools["mytool"] = []string{"9.0"}
	r.step()
	if work(r.url, "admin", workRequest{Action: "launch", Template: "com.example.tools:use", Check: true}, &plan); plan.State != "none" {
		t.Fatal("a foreign check answered")
	}
	order := func(hash string) error {
		return work(r.url, "admin", workRequest{Action: "plugin-tool-install", ID: "com.example.tools", Plugin: &pluginRequest{Tool: "mytool", Device: "a", Hash: hash}}, nil)
	}
	refusedWith(t, order(strings.Repeat("0", 64)), "контрольную сумму")
	if err := order(sum); err != nil {
		t.Fatal(err)
	}
	cfg = agentConfig{}
	if call(r.url, "config", "worker", Poll{Node: r.nodes[0]}, &cfg); cfg.Programs[0].Install == nil || cfg.Programs[0].Install.SHA256 != sum {
		t.Fatalf("%+v", cfg.Programs)
	}
	r.nodes[0].Tools[name] = []string{"2.1"}
	r.step()
	if work(r.url, "admin", workRequest{Action: "launch", Template: "com.example.tools:use", Check: true}, &plan); plan.State != "ready" {
		t.Fatalf("%+v", plan)
	}
	for _, c := range [][2]string{
		{"command: mytool", "command: python"}, {"command: mytool", "command: ../mytool"}, {"arg: --version", "arg: -c"}, {"https://example.com", "http://example.com"},
		{sum, "zz"}, {"pattern: 'mytool (\\d+\\.\\d+)'", "pattern: '('"}, {"tool: mytool\n    title", "tool: ffmpeg\n    title"}, {"arg: --version,", "arg: --version, paths: [/home/me/mytool],"},
	} {
		bad := map[string]string{"t.yaml": files["t.yaml"], "x.py": "", pluginFile: strings.Replace(files[pluginFile], c[0], c[1], 1)}
		if _, err := readTestPlugin(t, zipOf(t, bad)); err == nil {
			t.Error("accepted", c[1])
		}
	}
}

// The agent takes a program only over TLS and only with the agreed content.
func TestPrepareTool(t *testing.T) {
	if privileged() {
		t.Skip("programs are not prepared by a privileged agent")
	}
	old, oldClient := workRoot, toolClient
	workRoot = t.TempDir()
	t.Cleanup(func() { workRoot, toolClient = old, oldClient })
	archive := zipOf(t, map[string]string{"bin/mytool": "#!/bin/sh\necho mytool 2.5\n"})
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved.zip" {
			http.Redirect(w, r, "http://127.0.0.1/x.zip", http.StatusFound)
			return
		}
		w.Write(archive)
	}))
	defer s.Close()
	c := s.Client()
	c.CheckRedirect = oldClient.CheckRedirect
	toolClient = c
	x := ToolInstall{URL: s.URL + "/mytool.zip", SHA256: digest(archive), Exe: "bin/mytool"}
	wrong := x
	wrong.SHA256 = strings.Repeat("0", 64)
	refusedWith(t, prepareTool(context.Background(), wrong), "контрольная сумма")
	moved := x
	moved.URL = s.URL + "/moved.zip"
	refusedWith(t, prepareTool(context.Background(), moved), "перенаправление")
	if fileExists(toolExe(x)) {
		t.Fatal("something was left")
	}
	if err := prepareTool(context.Background(), x); err != nil || !fileExists(toolExe(x)) {
		t.Fatal(err)
	}
	slip := zipOf(t, map[string]string{"../../evil": "x"})
	archive = slip
	refusedWith(t, prepareTool(context.Background(), ToolInstall{URL: s.URL + "/s.zip", SHA256: digest(slip), Exe: "evil"}), "")
}
