package main

import (
	"fmt"
	"math"
	"path"
	"slices"
	"strings"
	"testing"
)

func TestPackages(t *testing.T) {
	r := newRobot(t, "a", "b").trusted()
	files := buildsPlugin(t, "    install:\n", "    packages: {apt: my-tool, winget: Me.Tool}\n    install:\n")
	files["t.yaml"] = strings.Replace(files["t.yaml"], "[mytool>=2]", "[mytool>=2, ffmpeg]", 1)
	installFiles(t, r.url, files)
	for i := range r.nodes {
		r.nodes[i].OS, r.nodes[i].Arch, r.nodes[i].Managers = "linux", "arm64", []string{"apt"}
	}
	r.step()
	needs := func(tool string) pluginDependView {
		var d struct{ Needs []pluginDependView }
		if err := work(r.url, "admin", workRequest{Action: "plugin", ID: "com.example.tools"}, &d); err != nil {
			t.Fatal(err)
		}
		return d.Needs[slices.IndexFunc(d.Needs, func(x pluginDependView) bool { return x.Tool == tool })]
	}
	install := func(tool, hash string) error {
		return work(r.url, "admin", workRequest{Action: "plugin-tool-install", ID: "com.example.tools", Plugin: &pluginRequest{Tool: tool, Device: "a", Hash: hash}}, nil)
	}
	config := func(i int) []toolOrder {
		var cfg agentConfig
		if err := call(r.url, "config", "worker", Poll{Node: r.nodes[i]}, &cfg); err != nil {
			t.Fatal(err)
		}
		return cfg.Programs
	}
	ordered := func(i int) (out []string) {
		for _, o := range config(i) {
			if o.Package != "" {
				out = append(out, plainTool(o.Name)+" "+o.Manager+" "+o.Package)
			}
		}
		return
	}
	quiet := r.nodes[0].Tools
	r.nodes[0].Tools = nil
	r.step()
	if x := needs("ffmpeg"); len(x.Choices["a"]) != 0 || len(x.Choices["b"]) != 1 {
		t.Fatal("offered before the device has looked")
	}
	r.nodes[0].Tools = quiet
	r.step()
	own, known := needs("mytool").Choices["a"], needs("ffmpeg").Choices["b"]
	if len(own) != 1 || own[0].Package != "my-tool" || own[0].Manager != "apt" || len(known) != 1 || known[0].Package != "ffmpeg" {
		t.Fatalf("%+v %+v", own, known)
	}
	refusedWith(t, install("mytool", known[0].SHA256), "контрольную сумму")
	refusedWith(t, install("other", own[0].SHA256), "зависимости")
	for tool, x := range map[string]ToolInstall{"mytool": own[0], "ffmpeg": known[0]} {
		if err := install(tool, x.SHA256); err != nil {
			t.Fatal(err)
		}
	}
	if got := ordered(0); len(got) != 2 || !slices.Contains(got, "mytool apt my-tool") || !slices.Contains(got, "ffmpeg apt ffmpeg") || len(ordered(1)) != 0 {
		t.Fatal(got, ordered(1))
	}
	old := r.nodes[0]
	r.nodes[0].Level = packageLevel - 1
	if got := ordered(0); len(got) != 0 {
		t.Fatal("an old agent is asked", got)
	}
	r.nodes[0] = old
	// Once there, the package is the business of the system: taken away by
	// its owner it does not come back by itself.
	r.nodes[0].Tools["ffmpeg"] = []string{"7.1"}
	r.step()
	config(0)
	delete(r.nodes[0].Tools, "ffmpeg")
	r.step()
	if got := ordered(0); len(got) != 1 || !strings.HasPrefix(got[0], "mytool") {
		t.Fatal(got)
	}
	for _, x := range []string{"{apt: '-o x'}", "{apt: 'x y'}", "{apt: ssh-}", "{apt: ../x.deb}", "{apt: x=1}", "{pip: x}", "{dnf: '@all'}"} {
		if _, err := readTestPlugin(t, zipOf(t, buildsPlugin(t, "    install:\n", "    packages: "+x+"\n    install:\n"))); err == nil {
			t.Error("accepted", x)
		}
	}
	for tool, all := range knownPackages {
		for m, p := range all {
			if packageManagers[m] == nil || !systemPackage.MatchString(p) || !knownTool(tool) {
				t.Error(tool, m, p)
			}
		}
	}
}

func TestToolConditions(t *testing.T) {
	r := newRobot(t, "a").trusted()
	files := tinyFiles("settings:\n", "dependencies:\n  - {tool: whisper, check: {command: whisper}}\nsettings:\n")
	files["templates/echo.yaml"] = strings.Replace(files["templates/echo.yaml"], "environment: {", `environment: {tools: ["python>=3.9", "whisper>=1.9 when params.text == 'speech' && !params.file"], `, 1)
	files["templates/flow.yaml"] = `orbita: 1
name: Поток
params: [{name: file, type: file}]
stages:
  - id: one
    task:
      program: {file: scripts/echo.py}
      resources: {cpu: 1, memory_mib: 256}
  - id: two
    after: [one]
    task:
      program: {file: scripts/echo.py}
      environment: {tools: ["whisper when stages.one.output == 'need'", "ffmpeg when params.file"]}
      resources: {cpu: 1, memory_mib: 256}
`
	installFiles(t, r.url, files)
	tools := func(id string) string {
		j, _ := r.q.find(id)
		var out []string
		for _, x := range j.Tools {
			out = append(out, plainTool(x))
		}
		return strings.Join(out, " ")
	}
	if got := tools(r.launch(workRequest{Template: tinyEcho}).ID); got != "python>=3.9" {
		t.Error(got)
	}
	if got := tools(r.launch(workRequest{Template: tinyEcho, Params: map[string]any{"text": "speech"}}).ID); got != "python>=3.9 whisper>=1.9" {
		t.Error(got)
	}
	for _, said := range []string{"need", "no"} {
		r.answer = func(Job) Result { return Result{Output: said} }
		s := r.launch(workRequest{Template: "com.example.tiny:flow"})
		r.until("the second stage", func() bool { return r.q.chain(s.Chain).stage("two").Job != "" })
		if got := tools(r.q.chain(s.Chain).stage("two").Job); got != map[string]string{"need": "whisper", "no": ""}[said] {
			t.Error(said, got)
		}
	}
	for _, bad := range []string{"whisper when text ==", "whisper when nothing.x", "other when params.text"} {
		files["templates/echo.yaml"] = strings.Replace(tinyFiles()["templates/echo.yaml"], "environment: {", `environment: {tools: ["`+bad+`"], `, 1)
		if _, err := readTestPlugin(t, zipOf(t, files)); err == nil {
			t.Error("accepted", bad)
		}
	}
}

func TestChainProgress(t *testing.T) {
	q, _ := newQueue(t)
	stage := func(id, more string) string {
		return "  - {id: " + id + ", " + more + "task: {program: {code: x}}}\n"
	}
	text := "orbita: 1\nname: x\nstages:\n" + stage("prepare", "") + stage("encode", "after: [prepare], weight: 8, ") +
		stage("speech", "after: [prepare], weight: 50, when: \"params.speech\", ") + stage("words", "after: [speech], ") +
		stage("late", "after: [encode], when: \"stages.encode.output == 'x'\", ")
	c := &ChainRun{ID: "c", Text: text, State: "running", Params: map[string]any{"speech": false}}
	for _, id := range []string{"prepare", "encode", "speech", "words", "late"} {
		c.Stages = append(c.Stages, StageRun{ID: id, State: "waiting"})
	}
	q.Lock()
	defer q.Unlock()
	is := func(want float64, live map[string]float64) {
		t.Helper()
		if got := q.chainProgress(c, live); math.Abs(got-want) > 1e-9 {
			t.Errorf("%v, want %v", got, want)
		}
	}
	is(0, nil)
	c.Stages[0].State, c.Stages[1].State = "done", "running"
	is(5.0/10, map[string]float64{"encode": 0.5}) // speech and words will not run, late may
	c.Stages[1].State, c.Stages[1].Output = "done", "y"
	is(1, nil)
	c.Params["speech"] = true
	is(9.0/60, nil)
}

func TestGroupSays(t *testing.T) {
	q, _ := newQueue(t)
	q.live = map[string]liveRun{}
	var parts []*Job
	half := 0.5
	for i, step := range []string{"кодирование", "загрузка", "кодирование"} {
		j := &Job{ID: fmt.Sprint(i), Index: 3 - i, State: "pending"}
		parts = append(parts, j)
		x := liveRun{}
		x.Progress, x.Step, x.Message, x.Metrics = &half, step, fmt.Sprint("часть ", j.Index), map[string]float64{"fps": 10}
		q.live[j.ID] = x
	}
	var r uiRun
	q.Lock()
	q.partsSay(&r, parts)
	q.Unlock()
	if r.Step != "кодирование" || r.Message != "часть 1" || r.Metrics["fps"] != 30 || len(r.Live) != 3 || r.Live[0].Part != "1" {
		t.Fatalf("%+v", r)
	}
}

func TestFilesTree(t *testing.T) {
	for _, do := range []string{"copy", "move"} {
		r := newRobot(t, "a")
		r.put("work/a.txt", "1")
		r.put("work/sub/deep/b.txt", "2")
		r.put("work/sub/a.txt", "3")
		s := r.launch(workRequest{Text: "orbita: 1\nname: x\nstages:\n  - {id: f, files: {do: " + do + ", from: [\"folder:work\"], to: out/new, tree: true}}\n"})
		r.until("the end", func() bool { return r.q.chain(s.Chain).State != "running" })
		if c := r.q.chain(s.Chain); c.State != "done" || len(c.Stages[0].Files) != 3 {
			t.Fatalf("%+v", c)
		}
		var names []string
		for _, f := range r.q.Files {
			if f.live() {
				names = append(names, f.Name)
			}
		}
		for _, x := range []string{"a.txt", "sub/deep/b.txt", "sub/a.txt"} {
			if !slices.Contains(names, path.Join("out/new", x)) || slices.Contains(names, "work/"+x) != (do == "copy") {
				t.Error(do, x, names)
			}
		}
	}
	refusedWith(t, work(newRobot(t, "a").url, "admin", workRequest{Action: "launch", Text: "orbita: 1\nname: x\nstages:\n  - {id: f, files: {do: list, from: [\"folder:work\"], tree: true}}\n"}, nil), "подпапки")
}

func TestPluginGiven(t *testing.T) {
	r := newRobot(t, "a").trusted()
	installFiles(t, r.url, tinyFiles())
	one, two, dir := r.put("a/one.txt", "1"), r.put("a/two.txt", "2"), r.put("d/x.txt", "3")
	bob := addUser(t, r.q, "bob", true)
	must(t, r.url, workRequest{Action: "plugin-access", ID: "com.example.tiny", Plugin: &pluginRequest{Access: map[string][]string{"bob": {"run"}}}})
	type m = map[string]any
	grant := func(p testPage, key string, keep bool, refs ...string) error {
		return work(r.url, key, workRequest{Action: "plugin-ui-grant", ID: "com.example.tiny", Plugin: &pluginRequest{uiRequest: uiRequest{Session: p.Session, Files: refs, Keep: keep}}}, nil)
	}
	granted := func(p testPage, key string) string {
		var list []uiFile
		if err := p.call(r.url, key, "files.granted", m{}, &list); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, f := range list {
			out = append(out, f.Path)
		}
		return strings.Join(out, " ")
	}
	p := openTestPage(t, r.url, "admin")
	if err := grant(p, "admin", false, one.ID); err != nil {
		t.Fatal(err)
	}
	if err := grant(p, "admin", true, two.ID, "folder:d"); err != nil {
		t.Fatal(err)
	}
	p = openTestPage(t, r.url, "admin") // later
	if got := granted(p, "admin"); got != "a/two.txt d" {
		t.Fatal(got)
	}
	for id, ok := range map[string]bool{one.ID: false, two.ID: true, dir.ID: true} {
		if err := p.call(r.url, "admin", "files.read", m{"id": id}, nil); (err == nil) != ok {
			t.Error(id, err)
		}
	}
	// Everybody has files of their own.
	b := openTestPage(t, r.url, bob)
	refusedWith(t, grant(b, bob, true, two.ID), "не найден")
	if got := granted(b, bob); got != "" {
		t.Fatal(got)
	}
	must(t, r.url, workRequest{Action: "plugin-forget", ID: "com.example.tiny", Plugin: &pluginRequest{uiRequest: uiRequest{Files: []string{"folder:d"}}}})
	refusedWith(t, p.call(r.url, "admin", "files.read", m{"id": dir.ID}, nil), "устарела")
	p = openTestPage(t, r.url, "admin")
	refusedWith(t, p.call(r.url, "admin", "files.read", m{"id": dir.ID}, nil), "не выбран")
	if err := p.call(r.url, "admin", "files.forget", m{"ids": []string{two.ID}}, nil); err != nil {
		t.Fatal(err)
	}
	refusedWith(t, p.call(r.url, "admin", "files.read", m{"id": two.ID}, nil), "не выбран")
	// Removing the plugin takes everything back.
	if err := grant(p, "admin", true, one.ID); err != nil {
		t.Fatal(err)
	}
	must(t, r.url, workRequest{Action: "plugin-remove", ID: "com.example.tiny"})
	installFiles(t, r.url, tinyFiles())
	if got := granted(openTestPage(t, r.url, "admin"), "admin"); got != "" {
		t.Fatal(got)
	}
}
