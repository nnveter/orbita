package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// robot is a cluster with agents that answer by a function instead of
// running programs.
type robot struct {
	t      *testing.T
	q      *queue
	url    string
	nodes  []Node
	answer func(Job) Result
	files  func(Job) map[string]string
	ran    []string // "stage:input" of every run
}

func newRobot(t *testing.T, names ...string) *robot {
	t.Helper()
	q, url := newMain(t)
	q.eagerRules = true
	r := &robot{t: t, q: q, url: url, answer: func(Job) Result { return Result{Output: "ok"} }}
	for _, name := range names {
		n := node(name, 2)
		n.Code, n.Level, n.ReadsBlobs = true, agentLevel, true
		r.nodes = append(r.nodes, n)
	}
	return r
}

// step polls once with every agent and moves chains and rules.
func (r *robot) step() {
	r.t.Helper()
	r.q.Lock()
	r.q.runRules(time.Now())
	r.q.runRules(time.Now()) // the first look only notices
	r.q.runChains(time.Now())
	r.q.Unlock()
	for range 200 { // starts work outside the lock
		r.q.Lock()
		busy := len(r.q.stageWork) + len(r.q.firing)
		r.q.Unlock()
		if busy == 0 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	for i := range r.nodes {
		n := r.nodes[i]
		var jobs []Job
		if err := call(r.url, "poll", "worker", Poll{Node: n}, &jobs); err != nil {
			r.t.Fatal(err)
		}
		results := map[string]Result{}
		for _, j := range jobs {
			r.ran = append(r.ran, j.Stage+":"+j.Input)
			res := r.answer(j)
			if r.files != nil && res.Error == "" {
				for name, text := range r.files(j) {
					req, _ := http.NewRequest("POST", r.url+"/storage/output?job="+j.ID+"&name="+name, strings.NewReader(text))
					req.Header.Set("Authorization", "Bearer worker")
					req.Header.Set("X-Orbita-Session", n.Session)
					req.Header.Set("X-Orbita-Name", n.Name)
					resp, err := http.DefaultClient.Do(req)
					if err != nil || resp.StatusCode != 200 {
						r.t.Fatal(err, resp)
					}
					resp.Body.Close()
				}
			}
			results[j.ID] = res
		}
		if len(results) > 0 {
			if err := call(r.url, "poll", "worker", Poll{Node: n, Results: results}, new([]Job)); err != nil {
				r.t.Fatal(err)
			}
		}
	}
}

func (r *robot) until(what string, f func() bool) {
	r.t.Helper()
	for range 60 {
		r.q.Lock()
		ok := f()
		r.q.Unlock()
		if ok {
			return
		}
		r.step()
	}
	r.q.Lock()
	defer r.q.Unlock()
	b, _ := json.MarshalIndent(r.q.chainViews(nil), "", " ")
	r.t.Fatalf("%s did not happen\n%s", what, b)
}

func (r *robot) count(stage string) int {
	n := 0
	for _, x := range r.ran {
		if strings.HasPrefix(x, stage+":") {
			n++
		}
	}
	return n
}

func (r *robot) put(name, text string) StoredFile {
	r.t.Helper()
	f, err := r.q.storeText("", name, []byte(text))
	if err != nil {
		r.t.Fatal(err)
	}
	return f
}

const reportChain = `orbita: 1
name: Обработка входящих
params:
  - {name: input, type: file, required: true}
stages:
  - id: split
    task:
      program: {code: "split"}
      environment: {files: ["${{ input }}"]}
      resources: {memory_mib: 256}
  - id: work
    after: [split]
    task:
      program: {code: "work"}
      input: {values: "${{ stages.split.json }}"}
      distribute: {merge: json}
      resources: {memory_mib: 256}
  - id: gather
    after: [work]
    merge: {how: lines}
  - id: report
    after: [gather]
    task:
      program: {code: "report"}
      input: {text: "${{ stages.gather.output }}"}
      resources: {memory_mib: 256}
  - id: preview
    after: [gather]
    task:
      program: {code: "preview"}
      input: {from: "${{ stages.work.job }}"}
      resources: {memory_mib: 256}
  - id: save
    after: [report, preview]
    files: {do: write, to: "Входящие/отчёт.txt", text: "${{ stages.report.output }}|${{ stages.preview.count }}"}
  - id: tell
    after: [save]
    notify: {text: "Готов ${{ stages.save.names.0 }}"}
`

// A file appears, is split, its parts run on several agents, two branches
// follow, and one message is sent. One branch fails and is repeated, Main
// restarts on the way, and the result in the watched folder starts nothing.
func TestChainFromFileToNotification(t *testing.T) {
	var mu sync.Mutex
	var messages []string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		messages = append(messages, string(b))
		mu.Unlock()
	}))
	defer hook.Close()
	r := newRobot(t, "a", "b", "c")
	broken := true
	workers := map[string]bool{}
	r.answer = func(j Job) Result {
		switch j.Stage {
		case "split":
			if len(j.Attach) != 1 || j.Attach[0].Name != "данные.csv" {
				t.Errorf("split got %v", j.Attach)
			}
			return Result{Output: `["p1","p2","p3","p4","p5","p6"]`}
		case "work":
			return Result{Output: strings.ToUpper(j.Input)}
		case "report":
			return Result{Output: "отчёт"}
		case "preview":
			if broken {
				return Result{Error: "сбой превью"}
			}
			return Result{Output: "p"}
		}
		return Result{Error: "unknown stage " + j.Stage}
	}
	r.files = func(j Job) map[string]string {
		if j.Stage == "preview" {
			return map[string]string{"preview.png": "png"}
		}
		return nil
	}
	var tpl struct{ ID string }
	text := strings.Replace(reportChain, "params:", "notify: "+hook.URL+"\nparams:", 1)
	if err := work(r.url, "admin", workRequest{Action: "template-save", Save: &templateRequest{Text: text}}, &tpl); err != nil {
		t.Fatal(err)
	}
	rule := Rule{Name: "Входящие", On: "storage", Folder: "Входящие", Exts: []string{"csv", "txt"}, Launch: Launch{Template: tpl.ID, Params: map[string]any{"input": "${{ event.file }}"}}}
	if err := work(r.url, "admin", workRequest{Action: "rule-save", Rule: &rule}, nil); err != nil {
		t.Fatal(err)
	}
	r.put("Другое/мимо.csv", "x")
	r.put("Входящие/картинка.png", "x")
	r.put("Входящие/данные.csv", "1\n2\n")
	run := func() *ChainRun { return &r.q.Chains[0] }
	r.until("the parts", func() bool {
		for _, j := range r.q.Jobs {
			if j.Stage == "work" && j.Parent != "" && j.Worker != "" {
				workers[j.Worker] = true
			}
		}
		return len(r.q.Chains) == 1 && run().stage("work").State == "done"
	})
	if len(workers) < 2 {
		t.Error("the parts ran on", workers)
	}
	r.until("the failure", func() bool { return run().State == "failed" })
	r.q.Lock()
	c := *run()
	if c.stage("report").State != "done" || c.stage("preview").State != "failed" || c.stage("save").State != "skipped" || !strings.Contains(c.Error, "сбой превью") {
		t.Fatalf("%+v", c.Stages)
	}
	r.q.Unlock()

	// Main restarts: the state comes from the disk.
	q2, err := openQueue(r.q.file)
	if err != nil {
		t.Fatal(err)
	}
	q2.eagerRules = true
	s := httptest.NewServer(q2.api("admin", "worker"))
	defer s.Close()
	r.q, r.url = q2, s.URL
	broken = false
	before := map[string]int{"split": r.count("split"), "work": r.count("work"), "report": r.count("report")}
	if err := work(r.url, "admin", workRequest{Action: "chain-retry", ID: c.ID, Stage: "preview"}, nil); err != nil {
		t.Fatal(err)
	}
	r.until("the end", func() bool { return run().State == "done" })
	for stage, n := range before {
		if r.count(stage) != n {
			t.Error("an independent stage ran again:", stage)
		}
	}
	r.q.Lock()
	i := r.q.liveFile(r.q.Files, "", "Входящие/отчёт.txt")
	if i < 0 || run().stage("save").Files[0].File != r.q.Files[i].ID {
		t.Fatal("the report was not saved")
	}
	if p := run().stage("preview"); p.Attempt != 2 || len(p.Files) != 1 {
		t.Fatalf("%+v", p)
	}
	r.q.Unlock()
	// The report lies in the watched folder and must not start the rule.
	for range 5 {
		r.step()
	}
	r.q.Lock()
	if len(r.q.Chains) != 1 {
		t.Fatal("the rule started itself")
	}
	if log := r.q.Rules[0].Log; !slices.ContainsFunc(log, func(e ruleLogEntry) bool { return e.Skip != "" }) || r.q.Rules[0].Fired != 1 {
		t.Fatalf("%+v", log)
	}
	r.q.Unlock()
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	told := slices.DeleteFunc(messages, func(m string) bool { return !strings.Contains(m, "Готов отчёт.txt") })
	if len(told) != 1 {
		t.Fatal("messages about the report:", len(told), messages)
	}
}

func TestChainConditions(t *testing.T) {
	r := newRobot(t, "a")
	r.answer = func(j Job) Result {
		if j.Stage == "bad" {
			return Result{Error: "нет"}
		}
		return Result{Output: `{"count": 12, "name": "x.csv"}`}
	}
	step := func(id, extra string) string {
		return fmt.Sprintf("  - id: %s\n    task: {program: {code: %s}, resources: {memory_mib: 256}}\n%s", id, id, extra)
	}
	text := "orbita: 1\nname: Ветвление\nstages:\n" + step("first", "") +
		"  - {id: check, after: [first], if: 'stages.first.json.count > 10 && contains(stages.first.json.name, \".csv\")'}\n" +
		step("yes", "    after: [check.yes]\n") + step("no", "    after: [check.no]\n") + step("join", "    after: [yes, no]\n") +
		step("bad", "    after: [first]\n") + step("cleanup", "    after: [bad]\n    when: failure()\n") + step("lost", "    after: [bad]\n") +
		step("soft", "    after: [first]\n    when: stages.first.json.count < 5\n")
	var out started
	if err := work(r.url, "admin", workRequest{Action: "launch", Text: text}, &out); err != nil {
		t.Fatal(err)
	}
	r.until("the end", func() bool { return r.q.Chains[0].State != "running" })
	want := map[string]string{"first": "done", "check": "done", "yes": "done", "no": "skipped", "join": "done", "bad": "failed", "cleanup": "done", "lost": "skipped", "soft": "skipped"}
	for id, state := range want {
		if got := r.q.Chains[0].stage(id).State; got != state {
			t.Errorf("%s: %s, want %s", id, got, state)
		}
	}
	if r.q.Chains[0].State != "failed" {
		t.Error("a chain with a failed stage is", r.q.Chains[0].State)
	}
	// Skipping the failed stage lets its followers go on.
	if err := work(r.url, "admin", workRequest{Action: "chain-skip", ID: out.Chain, Stage: "bad"}, nil); err != nil {
		t.Fatal(err)
	}
	r.until("the second end", func() bool { return r.q.Chains[0].State == "done" })
	if r.q.Chains[0].stage("lost").State != "done" {
		t.Error("the follower did not run")
	}
}

func TestChainGraphIsChecked(t *testing.T) {
	q, _ := newQueue(t)
	stage := "{id: %s, after: [%s], task: {program: {code: '%s'}, input: {text: '%s'}}}"
	for name, stages := range map[string][]string{
		"цикл":           {fmt.Sprintf(stage, "a", "b", "x", ""), fmt.Sprintf(stage, "b", "a", "x", "")},
		"нет этапа":      {fmt.Sprintf(stage, "a", "zzz", "x", "")},
		"уже есть":       {fmt.Sprintf(stage, "a", "", "x", ""), fmt.Sprintf(stage, "a", "", "x", "")},
		"не связан":      {fmt.Sprintf(stage, "a", "", "x", ""), fmt.Sprintf(stage, "b", "", "x", "${{ stages.a.output }}")},
		"такого этапа":   {fmt.Sprintf(stage, "a", "", "x", "${{ stages.zzz.output }}")},
		"yes и no":       {fmt.Sprintf(stage, "a", "", "x", ""), fmt.Sprintf(stage, "b", "a.yes", "x", "")},
		"одно действие":  {"{id: a}"},
		"неизвестная ф":  {"{id: a, if: 'system(1)'}"},
		"не закрыта":     {"{id: a, if: 'stages.a.output == \"x'}"},
		"значения берут": {"{id: a, if: 'secrets.x == 1'}"},
	} {
		q.Lock()
		_, _, err := q.checkTemplate("orbita: 1\nname: x\nstages:\n  - "+strings.Join(stages, "\n  - "), "")
		q.Unlock()
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestExpressions(t *testing.T) {
	env := exprEnv{look: func(p string) (any, error) {
		return map[string]any{"a": 5.0, "s": "text", "e": "", "l": []any{"x", "y"}}[p], nil
	}, calls: exprCalls()}
	for s, want := range map[string]bool{
		"a > 4 && a <= 5": true, "a == 5.0": true, "a != 5": false, "!(a > 9) || e": true, "s == 'text'": true, "contains(l, 'y')": true, "length(l) == 2": true,
		"starts(s, 'te') && ends(s, 'xt')": true, "e || missing": false, "a > -1": true, "s < 'z'": true, "${{ a > 1 }}": true, "!e": true,
	} {
		v, err := evalExpr(s, env)
		if err != nil || truth(v) != want {
			t.Errorf("%s = %v, %v", s, v, err)
		}
	}
	for _, s := range []string{"", "a >", "(a", "a b", "a & b", "f(1)", "s > 1", strings.Repeat("(", 60) + "a", strings.Repeat("!", 100) + "a"} {
		if v, err := evalExpr(s, env); err == nil {
			t.Errorf("%s accepted: %v", s, v)
		}
	}
}

func TestHTTPRule(t *testing.T) {
	r := newRobot(t, "a")
	spec := "orbita: 1\nname: Вызов\nparams: [{name: n, type: number, required: true}]\ntask: {program: {code: x}, input: {text: 'n=${{ n }}'}, resources: {memory_mib: 256}}\n"
	var made struct{ ID, Key string }
	rule := Rule{Name: "api", On: "http", MaxActive: 2, Launch: Launch{Text: spec, Params: map[string]any{"n": "${{ event.body.value }}"}}}
	if err := work(r.url, "admin", workRequest{Action: "rule-save", Rule: &rule}, &made); err != nil || len(made.Key) < 40 {
		t.Fatal(err, made)
	}
	post := func(key, idem, body string) int {
		req, _ := http.NewRequest("POST", r.url+"/work/hook/"+made.ID, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Idempotency-Key", idem)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if post("wrong", "1", `{"value": 7}`) != 401 {
		t.Fatal("a wrong key works")
	}
	for range 3 {
		if c := post(made.Key, "1", `{"value": 7}`); c != 200 {
			t.Fatal(c)
		}
	}
	if len(r.q.Jobs) != 1 || r.q.Jobs[0].Input != "n=7" {
		t.Fatalf("%d tasks", len(r.q.Jobs))
	}
	if c := post(made.Key, "2", `{"value": "много"}`); c != 400 {
		t.Fatal("a wrong value gave", c)
	}
	post(made.Key, "3", `{"value": 8}`)
	if c := post(made.Key, "4", `{"value": 9}`); c != 429 {
		t.Fatal("the limit of runs is ignored:", c)
	}
	var raw json.RawMessage
	if call(r.url, "status", "admin", nil, &raw); strings.Contains(string(raw), made.Key) {
		t.Fatal("the key is shown")
	}
	work(r.url, "admin", workRequest{Action: "rule-off", ID: made.ID}, nil)
	if c := post(made.Key, "5", `{"value": 9}`); c != 409 {
		t.Fatal("a rule that is off answered", c)
	}
}

func TestGitHubRule(t *testing.T) {
	r := newRobot(t, "a")
	refs := fakeRepo(t, r.q)
	work(r.url, "admin", workRequest{Action: "secret-save", Secret: &secretRequest{Name: "gh", Value: "gh-token"}}, nil)
	spec := "orbita: 1\nname: Сборка\nparams: [{name: sha, type: string}]\ntask: {program: {git: {repo: me/app, token: gh}, command: 'python src/run.py ${{ sha }}'}, resources: {memory_mib: 256}}\n"
	rule := Rule{Name: "push", On: "github", Repo: "me/app", Branch: "main", Token: "gh", Launch: Launch{Text: spec, Params: map[string]any{"sha": "${{ event.sha }}"}}}
	var made struct{ ID string }
	if err := work(r.url, "admin", workRequest{Action: "rule-save", Rule: &rule}, &made); err != nil {
		t.Fatal(err)
	}
	jobs := func() int { r.step(); return len(r.q.Jobs) }
	r.q.watchRepos()
	if jobs() != 0 {
		t.Fatal("the commit that was there already counts as new")
	}
	(*refs)["main"] = strings.Repeat("d", 40)
	r.q.watchRepos()
	r.q.watchRepos()
	if jobs() != 1 || !strings.HasSuffix(r.q.Jobs[0].Command, strings.Repeat("d", 40)) {
		t.Fatal("runs:", len(r.q.Jobs))
	}
	rule.ID, rule.Paths = made.ID, []string{"src"}
	if err := work(r.url, "admin", workRequest{Action: "rule-save", ID: made.ID, Rule: &rule}, nil); err != nil {
		t.Fatal(err)
	}
	(*refs)["main"] = strings.Repeat("e", 40)
	r.q.watchRepos()
	if jobs() != 1 { // the fake change touches docs only
		t.Fatal("a change outside the watched folder started a run")
	}
}

func TestScheduleOfChain(t *testing.T) {
	r := newRobot(t, "a")
	text := "orbita: 1\nname: Ночная\nstages:\n  - {id: a, task: {program: {code: x}, resources: {memory_mib: 256}}}\n  - {id: b, after: [a], task: {program: {code: y}, resources: {memory_mib: 256}}}\nschedule: {cron: '0 3 * * *', later: true, overlap: skip}\n"
	if err := work(r.url, "admin", workRequest{Action: "launch", Text: text}, nil); err != nil {
		t.Fatal(err)
	}
	if len(r.q.Chains) != 0 || len(r.q.Schedules) != 1 {
		t.Fatal("the first run did not wait")
	}
	for i := range 2 {
		r.q.Lock()
		r.q.Schedules[0].Next = 1
		r.q.runSchedules(time.Now())
		r.q.Unlock()
		r.until("a run", func() bool { return len(r.q.Chains) == i+1 && r.q.Chains[i].State == "done" })
	}
	a, b := r.q.Chains[0], r.q.Chains[1]
	if a.stage("a").Job == b.stage("a").Job || r.q.Schedules[0].Runs != 2 {
		t.Fatal("runs share their stages")
	}
	j, _ := r.q.find(b.stage("b").Job)
	if j.Chain != b.ID {
		t.Fatal("a stage belongs to another run")
	}
}

func TestChainPauseAndCancel(t *testing.T) {
	r := newRobot(t, "a")
	text := "orbita: 1\nname: Пауза\nstages:\n  - {id: a, task: {program: {code: x}, resources: {memory_mib: 256}}}\n  - {id: b, after: [a], task: {program: {code: y}, resources: {memory_mib: 256}}}\n"
	var out started
	work(r.url, "admin", workRequest{Action: "launch", Text: text}, &out)
	if err := work(r.url, "admin", workRequest{Action: "chain-pause", ID: out.Chain}, nil); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		r.step()
	}
	if len(r.ran) != 0 {
		t.Fatal("a paused chain started", r.ran)
	}
	work(r.url, "admin", workRequest{Action: "chain-resume", ID: out.Chain}, nil)
	r.until("the first stage", func() bool { return r.q.Chains[0].stage("a").State == "done" })
	if err := work(r.url, "admin", workRequest{Action: "chain-cancel", ID: out.Chain}, nil); err != nil {
		t.Fatal(err)
	}
	r.step()
	if r.q.Chains[0].State != "cancelled" || len(pendingNames(r.q)) != 0 {
		t.Fatal("work goes on after a cancel")
	}
}
