package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// really makes a robot run the work it is given.
func (r *robot) really() *robot {
	r.answer = func(j Job) Result {
		n := r.nodes[0]
		for _, x := range r.nodes {
			r.q.Lock()
			mine := r.q.leases[j.ID].Owner == x.Session
			r.q.Unlock()
			if mine {
				n = x
			}
		}
		return execute(context.Background(), j, nil, r.url, "worker", n)
	}
	return r
}

func (r *robot) run(text string, params map[string]any) string {
	r.t.Helper()
	return r.launch(workRequest{Text: text, Params: params}).Chain
}

// ended waits for a run and returns its stages by their names.
func (r *robot) ended(id string) map[string]StageRun {
	r.t.Helper()
	r.until("the end of the chain", func() bool { return r.q.chain(id).State != "running" })
	r.q.Lock()
	defer r.q.Unlock()
	out := map[string]StageRun{}
	for _, s := range r.q.chain(id).Stages {
		out[s.ID] = s
	}
	return out
}

func (r *robot) refused(want, text string) {
	r.t.Helper()
	r.q.Lock()
	_, _, err := r.q.checkTemplate(text, "")
	r.q.Unlock()
	if err == nil || !strings.Contains(err.Error(), want) {
		r.t.Errorf("%s: %v", want, err)
	}
}

const twoSystems = `orbita: 1
name: x
stages:
  - id: a
    task:
      program:
        code: "echo usual"
        language: sh
        systems:
          - {os: windows, language: ps1, code: "Write-Output 'windows'", files: {lib/util.ps1: "$x = 1"}}
          - {os: darwin, image: "alpine:3", command: echo mac}
          - {os: android, command: sh main.sh --small}
      input: {range: {from: 1, to: 40}}
      distribute: {mode: separate}
      environment: {tools: [git]}
`

func TestActionsOfSystems(t *testing.T) {
	r := newRobot(t, "lin", "win", "mac", "phone")
	for i, os := range []string{"linux", "windows", "darwin", "android"} {
		r.nodes[i].OS, r.nodes[i].CPU, r.nodes[i].MiB = os, 1, 600
		r.nodes[i].Tools = map[string][]string{"git": {"2.4"}, "sh": {"5"}}
		r.nodes[i].Builders = []string{"image"}
	}
	got := map[string]Job{}
	r.answer = func(j Job) Result {
		r.q.Lock()
		for _, n := range r.nodes {
			if r.q.leases[j.ID].Owner == n.Session {
				got[n.OS] = j
			}
		}
		r.q.Unlock()
		return Result{Output: "ok"}
	}
	id := r.run(twoSystems, nil)
	if s := r.ended(id)["a"]; s.State != "done" {
		t.Fatal(s.Error)
	}
	if j := got["linux"]; j.Kind != "program" || j.Command != "sh main.sh" || j.Entry != "main.sh" || j.File != "project.zip" || j.Editor != "sh" {
		t.Errorf("linux: %+v", j.Task)
	}
	if j := got["windows"]; j.Editor != "ps1" || j.Entry != "main.ps1" || j.Folder != "_on/windows" || j.Command != "" || !slices.Equal(j.Tools, []string{"git"}) {
		t.Errorf("windows: %+v", j.Task)
	}
	if j := got["darwin"]; j.Kind != "image" || j.Image != "alpine:3" || !slices.Equal(j.Args, []string{"echo", "mac"}) || j.Module != "" {
		t.Errorf("darwin: %+v", j.Task)
	}
	if j := got["android"]; j.Command != "sh main.sh --small" || j.Entry != "main.sh" || j.Folder != "" {
		t.Errorf("android: %+v", j.Task)
	}
	for os, j := range got {
		if len(j.Variants) > 0 {
			t.Error(os, "got the other ways too")
		}
	}
	// The code is read back with all its files.
	r.q.Lock()
	j, _ := r.q.find(r.q.chain(id).Stages[0].Job)
	r.q.Unlock()
	src, err := r.q.sourceOf(j)
	if s := src.(taskSource); err != nil || s.Text != "echo usual" || s.File != "main.sh" || len(s.Files) != 2 || s.Files[0] != (codeFile{"windows/lib/util.ps1", "$x = 1"}) || s.Files[1].Text != "Write-Output 'windows'" {
		t.Errorf("%+v %v", src, err)
	}
	// A device whose own action it cannot do does not take the usual one.
	win := r.nodes[1]
	win.Code = false
	r.q.Lock()
	_, no := r.q.fit(j, win)
	r.q.Unlock()
	if no.Code != "code" {
		t.Error(no)
	}
}

func TestActionsAreChecked(t *testing.T) {
	r := newRobot(t, "a")
	task := func(program, more string) string {
		return "orbita: 1\nname: x\ntask:\n  program: " + program + "\n" + more
	}
	for _, c := range [][3]string{
		{"система —", `{code: x, systems: [{os: beos, code: y}]}`, ""},
		{"уже указано", `{code: x, systems: [{os: linux, code: y}, {os: linux, code: z}]}`, ""},
		{"одно действие", `{code: x, systems: [{os: linux}]}`, ""},
		{"одно действие", `{code: x, systems: [{os: linux, code: y, image: z}]}`, ""},
		{"есть код (code)", `{image: x, systems: [{os: linux, command: y}]}`, ""},
		{"дополняют код", `{pi: {steps: 1000}, systems: [{os: linux, code: y}]}`, ""},
		{"контрольные точки", `{code: x, systems: [{os: linux, code: y}]}`, "  control: {checkpoints: true}\n"},
		{"JavaScript и Python", `{code: x, language: sh, convert: wasm}`, ""},
		{"JavaScript и Python", `{image: x, convert: wasm}`, ""},
		{"не устанавливаются библиотеки", `{code: x, convert: wasm}`, "  environment: {packages: [numpy]}\n"},
		{"недоступна видеокарта", `{code: x, convert: wasm}`, "  resources: {gpu: {}}\n"},
		{"относительно программы", `{code: x, files: {"../x.py": y}}`, ""},
		{"относительно программы", `{code: x, files: {"_on/linux/main.py": y}}`, ""},
		{"уже есть", `{code: x, files: {"Main.py": y}}`, ""},
		{"сопровождают код", `{image: x, files: {"a.py": y}}`, ""},
		{"язык —", `{code: x, language: cobol}`, ""},
	} {
		r.refused(c[0], task(c[1], c[2]))
	}
	// What runs is not for parameters to decide.
	r.refused("параметры здесь не допускаются", "orbita: 1\nname: x\nparams: [{name: p, type: string, default: y}]\ntask: {program: {code: x, systems: [{os: linux, code: '${{ p }}'}]}}\n")
	r.refused("параметры здесь не допускаются", "orbita: 1\nname: x\nparams: [{name: p, type: string, default: y}]\ntask: {program: {code: x, files: {a.py: '${{ p }}'}}}\n")
	// A user without the right to code cannot bring it in as a variant.
	r.q.Lock()
	defer r.q.Unlock()
	who := &Tenant{ID: "u", Quota: Quota{Access: []string{accessCompute}, CPU: Unlimited, MiB: Unlimited, DiskMiB: Unlimited}}
	q := request{Task: Task{Kind: "local", Profile: "x", TaskExtra: TaskExtra{Variants: []TaskVariant{{OS: "linux", Kind: "program"}}}}}
	if err := r.q.checkTask(who, &q, time.Now()); err == nil || !strings.Contains(err.Error(), "собственных программ") {
		t.Error(err)
	}
	if x := (TaskExtra{Variants: []TaskVariant{{}}, Entry: "x", Engine: "js"}).fromOutside(); x.Variants != nil || x.Entry+x.Engine != "" {
		t.Error("ways to do the work were taken from outside")
	}
}

func TestSeveralFilesOfAStage(t *testing.T) {
	r := newRobot(t, "a").really()
	r.nodes[0].Tools = nil
	r.put("data.txt", "seven")
	languages := []struct{ tool, lang, code, name, lib string }{
		{"node", "js", `const { twice } = require('./lib/util'); console.log(twice(21), require('fs').readFileSync('data.txt', 'utf8'))`, "lib/util.js", "exports.twice = (x) => 2 * x"},
		{"go", "go", "package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\nfunc main() {\n\tb, _ := os.ReadFile(\"data.txt\")\n\tfmt.Println(twice(21), string(b))\n}\n", "util.go", "package main\n\nfunc twice(x int) int { return 2 * x }\n"},
		{python(), "py", "from lib.util import twice\nprint(twice(21), open('data.txt').read())", "lib/util.py", "def twice(x): return 2 * x"},
		{"ruby", "rb", "require_relative 'util'\nputs \"#{twice(21)} #{File.read('data.txt')}\"", "util.rb", "def twice(x) = 2 * x"},
		{"php", "php", "<?php require __DIR__ . '/util.php'; echo twice(21), ' ', file_get_contents('data.txt');", "util.php", "<?php function twice($x) { return 2 * $x; }"},
		{"sh", "sh", `. "$(dirname "$0")/util.sh"; echo "$(twice 21) $(cat data.txt)"`, "util.sh", "twice() { echo $((2 * $1)); }"},
	}
	for _, x := range languages {
		if _, err := exec.LookPath(x.tool); err != nil {
			t.Log(x.tool, "is not installed")
			continue
		}
		doc, _ := json.Marshal(map[string]any{"orbita": 1, "name": x.lang, "stages": []any{map[string]any{"id": "a", "task": map[string]any{
			"program": map[string]any{"language": x.lang, "code": x.code, "files": map[string]string{x.name: x.lib}}, "environment": map[string]any{"files": []string{"data.txt"}}, "resources": map[string]any{"memory_mib": 1024, "timeout": 120}}}}})
		if s := r.ended(r.run(string(doc), nil))["a"]; s.State != "done" || strings.TrimSpace(s.Output) != "42 seven" {
			t.Errorf("%s: %s %q %s", x.lang, s.State, s.Output, s.Error)
		}
	}
}

func TestTypeScriptStage(t *testing.T) {
	v, err := exec.Command("node", "--version").Output()
	if m := anyVersion.FindSubmatch(v); err != nil || !versionFits(string(m[1]), ">=", "22.6") {
		t.Skip("Node.js 22.6 is not installed")
	}
	r := newRobot(t, "a").really()
	r.nodes[0].Tools = map[string][]string{"node": {"22.5"}}
	id := r.run("orbita: 1\nname: x\nstages: [{id: a, task: {program: {language: ts, code: 'const x: number = 41; console.log(x + 1); throw new Error(\"нет\")'}}}]\n", nil)
	r.step()
	r.q.Lock()
	if n := len(r.ran); n > 0 {
		t.Error("a device with an old Node.js got TypeScript")
	}
	r.q.Unlock()
	r.nodes[0].Tools = nil
	r.nodes[0].Tools = map[string][]string{"node": {"22.6"}}
	// The output and the errors are two streams: either may come first.
	if s := r.ended(id)["a"]; !strings.Contains(s.Output, "42\n") && !strings.Contains(s.Output, "42\r\n") || s.Error != "Error: нет (exit status 1)" {
		t.Errorf("%q %q", s.Output, s.Error)
	}
}

// wasmOnly is a device that allows no programs.
func (r *robot) wasmOnly() *robot {
	r.nodes[0].Code, r.nodes[0].Engines = false, ownEngines()
	return r
}

func TestScriptInWebAssembly(t *testing.T) {
	r := newRobot(t, "a").really().wasmOnly()
	r.put("in/data.txt", "семь")
	id := r.run(`orbita: 1
name: x
stages:
  - id: a
    task:
      program:
        language: js
        convert: wasm
        code: |
          const fs = require('fs'), { twice } = require('./lib');
          fs.writeFileSync(process.env.CLUSTER_OUTPUT + '/итог.txt', 'готово');
          fs.appendFileSync(process.env.CLUSTER_PROGRESS, JSON.stringify({ step: 'конец' }) + '\n');
          console.log(JSON.stringify({ x: twice(+fs.readFileSync(0, 'utf8')), file: fs.readFileSync('data.txt', 'utf8'), name: process.env.NAME }));
        files: {lib.js: "exports.twice = (x) => 2 * x"}
      input: {text: "21"}
      environment: {files: [in/data.txt], env: {NAME: мир}}
  - id: b
    after: [a]
    task:
      program: {language: js, convert: wasm, code: "let n = 0\nnull.x"}
      input: {text: "${{ stages.a.json.x }}"}
`, nil)
	s := r.ended(id)
	if a := s["a"]; a.State != "done" || strings.TrimSpace(a.Output) != `{"x":42,"file":"семь","name":"мир"}` || len(a.Files) != 1 || a.Files[0].Name != "итог.txt" {
		t.Errorf("%s %q %s %v", a.State, a.Output, a.Error, a.Files)
	}
	if b := s["b"]; b.Error != "TypeError: cannot read property 'x' of null (exit status 1)" || !strings.Contains(b.Output, "main.js:2") {
		t.Errorf("%q %q", b.Error, b.Output)
	}
}

func TestScriptStaysInItsFolder(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret")
	for _, d := range []string{"p", "s", "o", "f", "e"} {
		os.Mkdir(filepath.Join(dir, d), 0o755)
	}
	os.WriteFile(secret, []byte("secret"), 0o600)
	os.WriteFile(filepath.Join(dir, "e", "engine"), quickJS, 0o644)
	os.WriteFile(filepath.Join(dir, "f", "given.txt"), []byte("given"), 0o644)
	links := os.Symlink(secret, filepath.Join(dir, "p", "link")) == nil
	os.WriteFile(filepath.Join(dir, "p", "main.js"), []byte(`const fs = require('fs'), tried = [];
for (const p of ['../secret', '/../secret', '../../secret', 'link', '/output/../../secret', `+"`${process.env.SECRET}`"+`]) try { tried.push(fs.readFileSync(p, 'utf8')) } catch (e) { tried.push(e.code) }
console.log(tried.includes('secret'));
fs.writeFileSync('given.txt', 'changed'); fs.writeFileSync('main.js', 'changed');
console.log(fs.readFileSync('given.txt', 'utf8'));
try { for (let i = 0; i < 100; i++) fs.appendFileSync('/output/big', 'x'.repeat(100000)) } catch (e) { console.log('full') }
`), 0o644)
	var out strings.Builder
	at := func(d string) string { return filepath.Join(dir, d) }
	err := guestRun{engine: "js", engineDir: at("e"), project: at("p"), entry: "main.js", files: at("f"), scratch: at("s"), output: at("o"), run: "", mib: 256, most: 1 << 20,
		env: []string{"SECRET=" + filepath.ToSlash(secret)}, in: strings.NewReader(""), out: &out, errs: &out}.start(context.Background())
	if err != nil || out.String() != "false\nchanged\nfull\n" {
		t.Errorf("%v %q (links %v)", err, out.String(), links)
	}
	for _, p := range []string{"f/given.txt", "p/main.js", "secret"} {
		if b, _ := os.ReadFile(at(p)); string(b) == "changed" {
			t.Error(p, "was changed")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	os.WriteFile(filepath.Join(dir, "p", "main.js"), []byte("for (;;);"), 0o644)
	os.Remove(at("s/main.js"))
	began := time.Now()
	if err := (guestRun{engine: "js", engineDir: at("e"), project: at("p"), entry: "main.js", scratch: at("s"), mib: 256, most: 1, in: strings.NewReader(""), out: &out, errs: &out}).start(ctx); err != context.DeadlineExceeded || time.Since(began) > 10*time.Second {
		t.Error(err, time.Since(began))
	}
}

func TestPythonInWebAssembly(t *testing.T) {
	file := os.Getenv("ORBITA_TEST_WASM_PYTHON")
	if file == "" {
		t.Skip("ORBITA_TEST_WASM_PYTHON names no archive")
	}
	r := newRobot(t, "a").really().wasmOnly()
	if err := copyFile(file, r.q.engineFile("py")); err != nil {
		t.Fatal(err)
	}
	s := r.ended(r.run("orbita: 1\nname: x\nstages: [{id: a, task: {program: {convert: wasm, code: \"import sys, json, util\\nprint(json.dumps({'n': util.twice(int(input()))}))\\nraise ValueError('плохо')\", files: {util.py: 'def twice(x): return 2 * x'}}, input: {text: '21'}, resources: {timeout: 120}}}]\n", nil))["a"]
	if !strings.Contains(s.Output, `{"n": 42}`) || s.Error != "ValueError: плохо (exit status 1)" {
		t.Errorf("%q %q", s.Output, s.Error)
	}
}

func TestBrowserTakesOnlySingleScripts(t *testing.T) {
	r := newRobot(t, "a").wasmOnly()
	n := r.nodes[0]
	n.OS, n.Engines = "browser", []string{engineMark("js")}
	j := Job{Task: Task{Kind: "program", File: "main.js", Editor: "js", Command: "node main.js", Module: strings.Repeat("0", 64), Resources: Resources{1, 128}, TaskExtra: TaskExtra{Variants: []TaskVariant{{Kind: "wasm", File: "main.js", Editor: "js", Engine: "js"}}}}}
	r.q.Lock()
	defer r.q.Unlock()
	if x, no := r.q.fit(j, n); no.Code != "" || x.Engine != "js" {
		t.Error(no)
	}
	j.Attach = []Attachment{{File: "x", Name: "x"}}
	if _, no := r.q.fit(j, n); no.Code == "" {
		t.Error("files cannot be given to a browser")
	}
	j.Attach, n.Engines = nil, nil
	if _, no := r.q.fit(j, n); no.Code == "" {
		t.Error("an old browser agent got a script")
	}
}

func TestHTTPStage(t *testing.T) {
	var hits, fails atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		b, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/echo":
			json.NewEncoder(w).Encode(map[string]string{"method": r.Method, "body": string(b), "type": r.Header.Get("Content-Type"), "auth": r.Header.Get("Authorization")})
		case "/flaky":
			if fails.Add(1) < 2 {
				http.Error(w, "busy", 503)
				return
			}
			io.WriteString(w, "ok")
		case "/no":
			http.Error(w, "нет прав", 403)
		case "/file":
			io.WriteString(w, strings.Repeat("x", 100_000))
		}
	}))
	defer srv.Close()
	r := newRobot(t, "a")
	if err := work(r.url, "admin", workRequest{Action: "secret-save", Secret: &secretRequest{Name: "key", Value: "top"}}, nil); err != nil {
		t.Fatal(err)
	}
	s := r.ended(r.run(`orbita: 1
name: x
stages:
  - {id: echo, http: {url: "`+srv.URL+`/echo", body: '{"a": 1}', headers: {Authorization: "Bearer {KEY}"}, secrets: {KEY: key}}}
  - {id: flaky, http: {url: "`+srv.URL+`/flaky", retries: 2}}
  - {id: no, http: {url: "`+srv.URL+`/no"}, on_error: continue}
  - {id: any, http: {url: "`+srv.URL+`/no", any_status: true}}
  - {id: status, after: [any], if: "stages.any.status == 403"}
  - {id: file, http: {url: "`+srv.URL+`/file", to: Ответы/файл.txt}}
  - {id: use, after: [echo, flaky], http: {url: "`+srv.URL+`/echo?q=${{ stages.flaky.output }}\n", headers: {X-Said: "${{ stages.echo.output }}"}, body: "${{ stages.echo.json.auth }}"}}
`, nil))
	if got := s["echo"]; got.State != "done" || !strings.Contains(got.Output, `"auth":"Bearer top"`) || !strings.Contains(got.Output, `"method":"POST"`) || !strings.Contains(got.Output, "application/json") || got.Status != 200 {
		t.Errorf("%+v", got)
	}
	if got := s["flaky"]; got.State != "done" || got.Output != "ok" {
		t.Errorf("%+v", got)
	}
	if got := s["no"]; got.State != "failed" || got.Error != "сервер ответил 403 Forbidden: нет прав" {
		t.Errorf("%+v", got)
	}
	if got := s["status"]; got.Branch != "yes" {
		t.Errorf("%+v", got)
	}
	if got := s["file"]; len(got.Files) != 1 || got.Files[0].Size != 100_000 || got.Output != "файл.txt" {
		t.Errorf("%+v", got)
	}
	if !strings.Contains(s["use"].Output, `"body":"Bearer top"`) {
		t.Errorf("%+v", s["use"])
	}
	// After a restart in the middle a request that changes something is not
	// sent again.
	id := r.run("orbita: 1\nname: x\nstages: [{id: a, http: {url: '"+srv.URL+"/echo', body: x}}]\n", nil)
	r.q.Lock()
	r.q.updateChain(id, func(c *ChainRun) { c.stage("a").State = "running" })
	r.q.Unlock()
	was := hits.Load()
	if got := r.ended(id)["a"]; got.State != "failed" || hits.Load() != was {
		t.Errorf("%+v", got)
	}
	r.refused("адрес сервера указывается без подстановок", "orbita: 1\nname: x\nparams: [{name: host, type: string, default: a.b}]\nstages: [{id: a, http: {url: 'https://${{ host }}/x', headers: {A: '{K}'}, secrets: {K: key}}}]\n")
	r.refused("секрет не используется", "orbita: 1\nname: x\nstages: [{id: a, http: {url: 'https://a.b/x', secrets: {K: key}}}]\n")
	r.refused("метод —", "orbita: 1\nname: x\nstages: [{id: a, http: {url: 'https://a.b/x', method: FETCH}}]\n")
	// A user reaches no address inside the network.
	if _, _, _, err := r.q.request(ChainRun{Owner: "someone"}, HTTPSpec{URL: srv.URL + "/echo"}, strings.NewReplacer()); err == nil {
		t.Error("a user reached an inside address")
	}
}

func TestConfirmStage(t *testing.T) {
	r := newRobot(t, "a")
	text := `orbita: 1
name: x
stages:
  - {id: ask, confirm: {text: 'Продолжить?'}}
  - {id: plain, after: [ask], task: {program: {code: x}}}
  - {id: "yes1", after: [ask.yes], task: {program: {code: x}}}
  - {id: "no1", after: [ask.no], task: {program: {code: x}}}
`
	waits := func(id string) {
		r.until("the question", func() bool { return r.q.chain(id).stage("ask").State == "running" })
		r.step()
		r.step()
	}
	answer := func(id, what string) error {
		return work(r.url, "admin", workRequest{Action: "chain-answer", ID: id, Stage: "ask", Output: what, Note: "проверено"}, nil)
	}
	id := r.run(text, nil)
	waits(id)
	if len(r.ran) > 0 {
		t.Fatal("the chain did not wait", r.ran)
	}
	if answer(id, "maybe") == nil {
		t.Error("a strange answer was taken")
	}
	if err := answer(id, "yes"); err != nil {
		t.Fatal(err)
	}
	if answer(id, "no") == nil {
		t.Error("a decision was changed")
	}
	if s := r.ended(id); s["plain"].State+s["yes1"].State+s["no1"].State != "donedoneskipped" || s["ask"].By == "" || s["ask"].Output != "проверено" {
		t.Errorf("%+v", s)
	}
	id = r.run(text, nil)
	waits(id)
	answer(id, "no")
	if s := r.ended(id); s["plain"].State+s["yes1"].State+s["no1"].State != "skippedskippeddone" {
		t.Errorf("%+v", s)
	}
	for otherwise, want := range map[string]string{"": "skipped", ", otherwise: yes": "done"} {
		id = r.run(strings.Replace(text, "text: 'Продолжить?'", "timeout: 60"+otherwise, 1), nil)
		waits(id)
		r.q.Lock()
		r.q.updateChain(id, func(c *ChainRun) { c.stage("ask").Until = time.Now().Unix() - 1 })
		r.q.Unlock()
		if s := r.ended(id); s["plain"].State != want || s["ask"].Note != "время ожидания истекло" {
			t.Errorf("%q: %+v", otherwise, s)
		}
	}
}

func TestChainInsideAChain(t *testing.T) {
	r := newRobot(t, "a")
	r.answer = func(j Job) Result {
		if strings.Contains(j.Input, "bad") {
			return Result{Error: "не вышло"}
		}
		return Result{Output: "<" + j.Input + ">"}
	}
	save := func(id, text string) string {
		var out struct{ ID string }
		if err := work(r.url, "admin", workRequest{Action: "template-save", ID: id, Version: map[bool]int{true: 1}[id != ""], Save: &templateRequest{Text: text, Version: map[bool]int{true: 1}[id != ""]}}, &out); err != nil {
			t.Fatal(err)
		}
		return out.ID
	}
	inner := save("", "orbita: 1\nname: Внутренняя\nparams: [{name: v, type: string, required: true}]\nstages:\n  - {id: one, task: {program: {code: x}, input: {text: '${{ v }}'}}}\n  - {id: two, after: [one], task: {program: {code: x}, input: {text: '${{ stages.one.output }}'}}}\n")
	outer := func(v string) string {
		return "orbita: 1\nname: Внешняя\nstages:\n  - {id: first, task: {program: {code: x}, input: {text: " + v + "}}}\n  - {id: sub, after: [first], template: " + inner + ", params: {v: '${{ stages.first.output }}'}}\n  - {id: last, after: [sub], task: {program: {code: x}, input: {text: '${{ stages.sub.output }}'}}}\n"
	}
	id := r.run(outer("a"), nil)
	s := r.ended(id)
	if s["last"].Output != "<<<<a>>>>" || s["sub"].Chain == "" {
		t.Errorf("%+v", s)
	}
	r.q.Lock()
	if c := r.q.chain(s["sub"].Chain); c == nil || c.Parent != id || c.ParentStage != "sub" {
		t.Errorf("%+v", c)
	}
	r.q.Unlock()
	// Cancelling and deleting reach what is inside.
	r.answer = func(j Job) Result { return Result{Output: j.Input} }
	id = r.run(outer("b"), nil)
	r.until("the inner chain", func() bool { return r.q.chain(id).stage("sub").Chain != "" })
	if err := work(r.url, "admin", workRequest{Action: "chain-cancel", ID: id}, nil); err != nil {
		t.Fatal(err)
	}
	r.q.Lock()
	child := r.q.chain(id).stage("sub").Chain
	if c := r.q.chain(child); c.State != "cancelled" {
		t.Error(c.State)
	}
	r.q.Unlock()
	if err := work(r.url, "admin", workRequest{Action: "chain-delete", ID: id}, nil); err != nil {
		t.Fatal(err)
	}
	r.q.Lock()
	if r.q.chain(child) != nil {
		t.Error("the inner chain is left")
	}
	r.q.Unlock()
	// A failure inside is the failure of the stage.
	r.answer = func(j Job) Result {
		if j.Stage == "two" {
			return Result{Error: "не вышло"}
		}
		return Result{Output: j.Input}
	}
	if s := r.ended(r.run(outer("c"), nil)); s["sub"].State != "failed" || !strings.Contains(s["sub"].Error, "не вышло") || s["last"].State != "skipped" {
		t.Errorf("%+v", s)
	}
	// A chain does not contain itself, even through another one.
	loop := save("", "orbita: 1\nname: Петля\nstages: [{id: a, task: {program: {code: x}}}]\n")
	save(loop, "orbita: 1\nname: Петля\nstages: [{id: a, template: "+loop+"}]\n")
	r.answer = func(j Job) Result { return Result{Output: "ok"} }
	if s := r.ended(r.launch(workRequest{Template: loop}).Chain); !strings.Contains(s["a"].Error, "саму себя") {
		t.Errorf("%+v", s)
	}
}

func TestOneStageByItself(t *testing.T) {
	r := newRobot(t, "a")
	n := 0
	r.answer = func(j Job) Result { n++; return Result{Output: j.Stage + "(" + j.Input + ")"} }
	text := "orbita: 1\nname: x\nstages:\n  - {id: a, task: {program: {code: x}}}\n  - {id: b, after: [a], when: failure() || success(), task: {program: {code: x}, input: {text: '${{ stages.a.output }}'}}}\n  - {id: c, after: [b], task: {program: {code: x}}}\n"
	id := r.run(text, nil)
	r.ended(id)
	n = 0
	one := r.launch(workRequest{Text: strings.Replace(text, "text: '", "text: 'new ", 1), Only: "b", From: id}).Chain
	if s := r.ended(one); s["b"].Output != "b(new a())" || s["c"].State != "skipped" || n != 1 {
		t.Errorf("%d %+v", n, s)
	}
	err := work(r.url, "admin", workRequest{Action: "launch", Text: text, Only: "b"}, nil)
	if err == nil || !strings.Contains(err.Error(), "Нет данных этапов «a»") {
		t.Error(err)
	}
	if s := r.ended(r.launch(workRequest{Text: text, Only: "a"}).Chain); s["a"].State != "done" || s["b"].State != "skipped" {
		t.Errorf("%+v", s)
	}
}

func TestPackagesOfNPM(t *testing.T) {
	if !validPackages([]string{"lodash", "@types/node@^22", "sharp@0.33.5"}, "js") || validPackages([]string{"lodash && rm"}, "js") || validPackages([]string{"--registry=x"}, "js") || validPackages([]string{"git+https://x"}, "ts") || validPackages([]string{"@a/b"}, "py") {
		t.Error("names of packages")
	}
	if os.Getenv("ORBITA_NPM_TEST") == "" {
		t.Skip("ORBITA_NPM_TEST is not set")
	}
	r := newRobot(t, "a").really()
	r.nodes[0].Tools = map[string][]string{"node": {"24.0"}}
	for lang, code := range map[string]string{"js": "console.log(require('is-odd')(3))", "ts": "import odd from 'is-odd';\nconst x: number = 3;\nconsole.log(odd(x))"} {
		doc, _ := json.Marshal(map[string]any{"orbita": 1, "name": "x", "stages": []any{map[string]any{"id": "a", "task": map[string]any{"program": map[string]any{"language": lang, "code": code}, "environment": map[string]any{"packages": []string{"is-odd@3.0.1"}, "tools": []string{}}}}}})
		if s := r.ended(r.run(string(doc), nil))["a"]; strings.TrimSpace(s.Output) != "true" {
			t.Errorf("%s: %q %s", lang, s.Output, s.Error)
		}
	}
}
