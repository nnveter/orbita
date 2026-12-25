package main

// Defects found at the acceptance of the work after 1.8, one test for each:
// the first ones as the reviewer wrote them, then what lies next to them.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const acceptChain = `orbita: 1
name: Review
stages:
  - id: batch
    task:
      program: {code: "print(input())"}
      input: {values: ["A", "B"]}
      distribute: {mode: separate}
  - id: post
    after: [batch]
    task:
      program: {code: "print('done')"}
`

func TestAcceptChainSeparate(t *testing.T) {
	r := newRobot(t, "agent")
	r.answer = func(j Job) Result {
		if j.Input == "A" {
			return Result{Error: "job A failed"}
		}
		return Result{Output: "ok"}
	}
	var s started
	if err := work(r.url, "admin", workRequest{Action: "launch", Text: acceptChain}, &s); err != nil {
		t.Log("mixed batch was rejected explicitly:", err)
		return
	}
	r.until("finish", func() bool { return r.q.chain(s.Chain).State != "running" })
	r.q.Lock()
	defer r.q.Unlock()
	for _, j := range r.q.Jobs {
		t.Logf("%s input=%s state=%s", j.Stage, j.Input, j.State)
	}
	c := r.q.chain(s.Chain)
	if c.State != "failed" || c.stage("post").State == "done" {
		t.Fatalf("chain=%s, batch=%s, post=%s; A failed, so post must not run", c.State, c.stage("batch").State, c.stage("post").State)
	}
}

func TestAcceptRepeatedChainSchedule(t *testing.T) {
	q, url := newMain(t)
	a := workRequest{Action: "launch", RequestID: "client-7", Text: "orbita: 1\nstages:\n  - {id: first, task: {program: {code: x}}}\nschedule: {cron: '0 4 * * *', later: true}\n"}
	var first, next started
	if err := work(url, "admin", a, &first); err != nil {
		t.Fatal(err)
	}
	if err := work(url, "admin", a, &next); err != nil {
		t.Fatal(err)
	}
	if first.Schedule == nil {
		t.Fatal("no schedule")
	}
	t.Logf("first schedule=%s; second chain=%s; schedules=%d, chains=%d", first.Schedule.ID, next.Chain, len(q.Schedules), len(q.Chains))
	if next.Schedule == nil || next.Schedule.ID != first.Schedule.ID || next.Chain != "" || len(q.Schedules) != 1 || len(q.Chains) != 0 {
		t.Error("retry must return the same scheduled entity")
	}
}

func TestAcceptSeriesLimit(t *testing.T) {
	q, url := newMain(t)
	desc := "orbita: 1\ntask:\n  program: {code: 'print(input())'}\n  input: {values: [A, B, C]}\n  distribute: {mode: separate, parallel: 1}\n"
	a := workRequest{Action: "launch", Text: desc, Check: true}
	var p taskPlan
	if err := work(url, "admin", a, &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Errors) > 0 {
		t.Log("configuration rejected", p.Errors)
		return
	}
	a.Check = false
	if err := work(url, "admin", a, nil); err != nil {
		t.Fatal(err)
	}
	n := node("pc", 4)
	n.Level, n.Code, n.ReadsBlobs = agentLevel, true, true
	var jobs []Job
	if err := call(url, "poll", "worker", Poll{Node: n}, &jobs); err != nil {
		t.Fatal(err)
	}
	t.Logf("planned parallel=%d, assigned=%d, total=%d", p.Parallel, len(jobs), len(q.Jobs))
	if len(jobs) > 1 {
		t.Error("server accepted parallel: 1 yet handed out more than one job")
	}
}

func TestAcceptTrialStorage(t *testing.T) {
	a := newRealAgent(t)
	const trial = `orbita: 1
name: review
task:
  program:
    code: |
      import pathlib, os
      pathlib.Path(os.environ["CLUSTER_OUTPUT"], "check.orbreview").write_text("ok")
`
	rule := Rule{Name: "probe", On: "storage", Folder: "Пробные запуски", Exts: []string{"orbreview"}, Launch: Launch{Text: "orbita: 1\ntask: {program: {code: 'print(42)'}}\n"}}
	if err := work(a.url, "admin", workRequest{Action: "rule-save", Rule: &rule}, nil); err != nil {
		t.Fatal(err)
	}
	var j started
	if err := work(a.url, "admin", workRequest{Action: "launch", Text: trial, Trial: &trialPick{Index: 1}}, &j); err != nil {
		t.Fatal(err)
	}
	if out := a.run(t.Context()); len(out) != 1 || out[0].Error != "" {
		t.Fatal(out)
	}
	a.q.Lock()
	defer a.q.Unlock()
	if len(a.q.Files) == 0 || len(a.q.Rules) != 1 {
		t.Fatal("missing test file or rule")
	}
	events := a.q.ruleEvents(&a.q.Rules[0], a.q.fileOrigins, time.Now())
	for _, ev := range events {
		t.Log(ev.what)
		if strings.HasSuffix(ev.what, "check.orbreview") {
			t.Error("the file produced by a trial is eligible for automation")
		}
	}
}

func TestAcceptResumedUpload(t *testing.T) {
	old := workRoot
	workRoot = t.TempDir()
	defer func() { workRoot = old }()
	q, url := newMain(t)
	defaultChunkMiB.Store(16)
	defer defaultChunkMiB.Store(0)
	dir := t.TempDir()
	n := node("pc", 2)
	n.SyncDirs = []string{"d"}
	poll := func() {
		if err := call(url, "poll", "worker", Poll{Node: n}, new([]Job)); err != nil {
			t.Fatal(err)
		}
	}
	poll()
	rule := SyncRule{ID: "rev", Device: "pc", Dir: "d", Folder: "big", Way: "up", Confirmed: true, Rev: 1}
	db := q.database
	db.SyncRules = []SyncRule{rule}
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(dir, "big.bin")
	data := bytes.Repeat([]byte("AAAAAAAAAAAAAAA\n"), 3<<20)
	if err := os.WriteFile(local, data, 0644); err != nil {
		t.Fatal(err)
	}
	s := newSyncer(url, "worker", n, syncDirs{"d": dir})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for range 5000 {
			q.Lock()
			begun := len(q.Uploads) > 0 && len(q.Uploads[0].Chunks) > 0
			q.Unlock()
			if begun || ctx.Err() != nil {
				break
			}
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	s.round(ctx, rule, dir)
	cancel()
	<-ended
	q.Lock()
	var off int64
	if len(q.Uploads) > 0 {
		off = q.Uploads[0].committed()
	}
	q.Unlock()
	if off < 1 || off >= int64(len(data)) {
		t.Fatal("interruption needs at least one full chunk and an unfinished upload")
	}
	data = bytes.Repeat([]byte("BBBBBBBBBBBBBBB\n"), 3<<20)
	if err := os.WriteFile(local, data, 0644); err != nil {
		t.Fatal(err)
	}
	ts := time.Now().Add(2 * time.Minute)
	if err := os.Chtimes(local, ts, ts); err != nil {
		t.Fatal(err)
	}
	poll()
	if rep := s.round(t.Context(), rule, dir); rep.State != "ok" {
		t.Fatalf("resume: %+v", rep)
	}
	q.Lock()
	f := q.Files[q.liveFile(q.Files, "", "big/big.bin")]
	q.Unlock()
	got := readStored(t, q, f)
	again := s.round(t.Context(), rule, dir)
	t.Logf("resumed at %d, stored length %d, next check: %s %v", off, len(got), again.State, again.Counts)
	if len(got) != len(data) {
		t.Fatal("size mismatch")
	}
	if got != string(data) {
		t.Fatalf("expected all new content, first 8 bytes %.8s; at resume %.8s", got, got[off:])
	}
}

func TestAcceptExportOfRepeatedMatrix(t *testing.T) {
	q, url := newMain(t)
	const desc = "orbita: 1\nname: export\ntask:\n  program: {code: 'import os; print(os.environ[\"PARAM_RATE\"])'}\n  input: {matrix: {rate: [11, 22]}}\n  distribute: {merge: table}\n"
	var a, b started
	if err := work(url, "admin", workRequest{Action: "launch", Text: desc}, &a); err != nil {
		t.Fatal(err)
	}
	var copyJob Job
	if err := work(url, "admin", workRequest{Action: "relaunch", ID: a.ID}, &copyJob); err != nil {
		t.Fatal(err)
	}
	var x struct{ Text string }
	if err := work(url, "admin", workRequest{Action: "export", ID: copyJob.ID}, &x); err != nil {
		t.Fatal(err)
	}
	if err := work(url, "admin", workRequest{Action: "launch", Text: x.Text}, &b); err != nil {
		t.Fatal(err)
	}
	q.Lock()
	defer q.Unlock()
	groups := byGroup(q.Jobs)
	rates := func(id string) string {
		var values []string
		for _, j := range groups[id] {
			values = append(values, j.Env["PARAM_RATE"])
		}
		return strings.Join(values, ",")
	}
	t.Logf("initial PARAM_RATE=%q repeated=%q imported=%q", rates(a.ID), rates(copyJob.ID), rates(b.ID))
	if rates(a.ID) != "11,22" || rates(b.ID) != rates(a.ID) {
		t.Fatal("matrix lost on export of a repeat:\n", x.Text)
	}
}

func TestAcceptChainTemplateSnapshot(t *testing.T) {
	r := newRobot(t, "agent")
	var tpl struct{ ID string }
	save := func(n string) {
		d := "orbita: 1\nname: chosen\ntask: {program: {code: 'print(" + n + ")'}}\n"
		if err := work(r.url, "admin", workRequest{Action: "template-save", ID: tpl.ID, Save: &templateRequest{Text: d}}, &tpl); err != nil {
			t.Fatal(err)
		}
	}
	save("11")
	doc := "orbita: 1\nstages:\n  - {id: first, task: {program: {code: 'print(0)'}}}\n  - {id: use, after: [first], template: " + tpl.ID + "}\n"
	var c started
	if err := work(r.url, "admin", workRequest{Action: "launch", Text: doc}, &c); err != nil {
		t.Fatal(err)
	}
	save("22")
	r.until("finish", func() bool { return r.q.chain(c.Chain).State != "running" })
	r.q.Lock()
	defer r.q.Unlock()
	for _, j := range r.q.Jobs {
		if j.Stage == "use" {
			t.Logf("template version at chain creation: 1; actually used: %d", j.TemplateVersion)
			if j.TemplateVersion != 1 {
				t.Error("a waiting stage changed after template update")
			}
			return
		}
	}
	t.Fatal("template stage did not run")
}

func TestAcceptAgentRetryPolicy(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	j := add(t, q, Task{Kind: "local", Profile: "stats", Resources: Resources{1, 256}, Retries: 1, TaskExtra: TaskExtra{Retry: &RetrySpec{On: []string{"agent"}, Delay: 30}}})
	assigned := 0
	for i := range 5 {
		n := node("pc"+string(rune('A'+i)), 4)
		n.Level = agentLevel
		jobs, err := q.poll(Poll{Node: n}, now, "worker")
		if err != nil {
			t.Fatal(err)
		}
		if len(jobs) == 0 {
			break
		}
		assigned++
		if len(jobs) != 1 || jobs[0].ID != j.ID {
			t.Fatal("unexpected assignment")
		}
		l := q.leases[j.ID]
		l.Until = now.Add(-time.Second)
		q.leases[j.ID] = l
		delete(q.nodes, n.Session)
		q.expire(now)
		x := q.Jobs[q.position(j.ID)]
		t.Logf("lost=%d state=%s attempts=%d entries=%d next=%d", i+1, x.State, x.Attempts, len(x.Tries), x.NotBefore)
		if i == 0 && (x.State != "pending" || x.NotBefore < now.Unix()+30) {
			t.Error("delay ignored on agent loss")
		}
		if len(x.Tries) != assigned {
			t.Error("duplicate attempt record on agent loss")
		}
		now = now.Add(65 * time.Second)
	}
	if assigned != 2 || q.Jobs[q.position(j.ID)].State != "failed" {
		t.Fatalf("expected 2 assignments incl. 1 retry, got %d", assigned)
	}
}

func TestAcceptDuplicateGPU(t *testing.T) {
	q, _ := newQueue(t)
	cards := []gpuCard{{Index: 0, Name: "Test GPU", UUID: "GPU-one", MiB: 8192}}
	offered, err := pickCards(cards, "0,0")
	if err != nil {
		t.Log("invalid selection rejected")
		return
	}
	n := node("gpu", 4)
	n.Level, n.GPU, n.GPUs = agentLevel, cards[0].Name, offered
	add(t, q, Task{Kind: "local", Profile: "stats", Resources: Resources{1, 256}, GPU: true, TaskExtra: TaskExtra{GPUCount: 2}})
	jobs, err := q.poll(Poll{Node: n}, time.Now(), "worker")
	if err != nil {
		t.Log("duplicate inventory rejected")
		return
	}
	if len(jobs) > 0 {
		t.Errorf("one GPU satisfied a request for two cards: %v, visible %s", jobs[0].GPUCards, visibleCards(jobs[0], n))
	}
}

func TestAcceptMissingGPUSensors(t *testing.T) {
	cards, err := parseGPUs("0, GPU-one, 560.1, [N/A], [N/A], Test GPU, 8192, 128\n1, GPU-two, 560.1, 45, 0, Test GPU, 8192, 128")
	if err != nil || len(cards) != 2 {
		t.Fatal("inventory:", err)
	}
	n := Node{GPU: "GPU", GPUs: cards}
	b, err := json.Marshal(newGPURoom(n, 0).views())
	if err != nil {
		t.Fatal(err)
	}
	var panel []map[string]any
	if err := json.Unmarshal(b, &panel); err != nil || len(panel) != 2 {
		t.Fatal(err)
	}
	t.Logf("panel: %s", b)
	if panel[0]["Temp"] == float64(0) || panel[0]["Load"] == float64(0) || panel[1]["Load"] != float64(0) {
		t.Error("telemetry must distinguish unsupported sensors from a real zero")
	}
}

func TestAcceptDownloadResume(t *testing.T) {
	old := workRoot
	workRoot = t.TempDir()
	defer func() { workRoot = old }()
	q, url := newMain(t)
	local := t.TempDir()
	n := node("pc", 2)
	n.SyncDirs = []string{"d"}
	if err := call(url, "poll", "worker", Poll{Node: n}, new([]Job)); err != nil {
		t.Fatal(err)
	}
	rule := SyncRule{ID: "rev", Device: "pc", Dir: "d", Folder: "files", Way: "down", Confirmed: true, Rev: 1}
	db := q.database
	db.SyncRules = []SyncRule{rule}
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	expected := "abc123456789"
	f, err := q.storeText("", "files/sample.txt", []byte(expected))
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(local, "sample.txt")
	// Simulate corruption of the first three bytes of an interrupted download.
	if err := os.WriteFile(dst+"."+clipName(f.ID, 12)+".orbita-part", []byte("BAD"), 0644); err != nil {
		t.Fatal(err)
	}
	s := newSyncer(url, "worker", n, syncDirs{"d": local})
	rep := s.round(t.Context(), rule, local)
	got, err := os.ReadFile(dst)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err != nil && rep.State == "ok" {
		t.Fatalf("file not fetched: %+v", rep)
	}
	again := s.round(t.Context(), rule, local)
	t.Logf("state=%s, content=%q, next=%s %v", rep.State, got, again.State, again.Counts)
	if err == nil && string(got) != expected {
		t.Fatalf("partial data published, want %q", expected)
	}
}

// reopen restarts Main: a new queue reads the state from the disk.
func (r *robot) reopen() {
	r.t.Helper()
	r.q.Lock()
	file := r.q.file
	r.q.Unlock()
	q, err := openQueue(file)
	if err != nil {
		r.t.Fatal(err)
	}
	q.eagerRules = true
	s := httptest.NewServer(q.api("admin", "worker"))
	r.t.Cleanup(s.Close)
	r.q, r.url = q, s.URL
}

func (r *robot) launch(a workRequest) started {
	r.t.Helper()
	var s started
	a.Action = "launch"
	if err := work(r.url, "admin", a, &s); err != nil {
		r.t.Fatal(err)
	}
	return s
}

const seriesChain = `orbita: 1
name: Серия
stages:
  - id: batch
    task:
      program: {code: "print(input())"}
      input: {values: ["A", "B", "C"]}
      distribute: {mode: separate, parallel: 1}
  - id: post
    after: [batch]
    task:
      program: {code: "print(input())"}
      input: {text: "${{ stages.batch.output }}"}
  - {id: join, after: [batch], merge: {how: lines}}
`

// A stage of separate tasks waits for all of them, keeps their results in
// order, survives a restart, is retried and cancelled as a whole.
func TestChainSeriesStage(t *testing.T) {
	r := newRobot(t, "one", "two")
	broken := true
	most, input := 0, ""
	r.answer = func(j Job) Result {
		r.q.Lock()
		n := 0
		for id := range r.q.leases {
			if x, _ := r.q.find(id); x.Series != "" && x.State == "pending" {
				n++
			}
		}
		r.q.Unlock()
		most = max(most, n)
		if j.Stage == "post" {
			input = j.Input
		}
		if j.Input == "B" && broken {
			return Result{Error: "сломалось"}
		}
		return Result{Output: "<" + j.Input + ">"}
	}
	c := r.launch(workRequest{Text: seriesChain})
	r.until("the first task", func() bool { return len(r.ran) == 1 })
	r.reopen()
	r.until("the end", func() bool { return r.q.chain(c.Chain).State != "running" })
	run := r.q.chain(c.Chain)
	if b := run.stage("batch"); run.State != "failed" || b.State != "failed" || !strings.Contains(b.Error, "вариант 2: сломалось") || run.stage("post").State != "skipped" || len(b.Jobs) != 3 || r.count("batch") != 3 {
		t.Fatalf("%+v", run.Stages)
	}
	broken = false
	if err := work(r.url, "admin", workRequest{Action: "chain-retry", ID: c.Chain, Stage: "batch"}, nil); err != nil {
		t.Fatal(err)
	}
	r.until("the second end", func() bool { return r.q.chain(c.Chain).State != "running" })
	if s := r.q.chain(c.Chain); s.State != "done" || input != `["<A>","<B>","<C>"]` || r.count("batch") != 6 || s.stage("join").Output == "" {
		t.Fatalf("%q %+v", input, s.Stages)
	}
	if most != 1 {
		t.Error("tasks of the series at once:", most)
	}
	// Cancelling the chain cancels every task of the stage.
	c = r.launch(workRequest{Text: seriesChain})
	r.q.Lock()
	r.q.runChains(time.Now())
	r.q.Unlock()
	waitFor(t, "the tasks", func() bool { r.q.Lock(); defer r.q.Unlock(); return len(r.q.chain(c.Chain).stage("batch").Jobs) == 3 })
	if err := work(r.url, "admin", workRequest{Action: "chain-cancel", ID: c.Chain}, nil); err != nil {
		t.Fatal(err)
	}
	for _, id := range r.q.chain(c.Chain).stage("batch").Jobs {
		if j, _ := r.q.find(id); j.State != "cancelled" {
			t.Error("a task goes on:", j.Name, j.State)
		}
	}
	// One task cannot stand for the stage.
	bad := strings.Replace(seriesChain, "{text: \"${{ stages.batch.output }}\"}", "{from: \"${{ stages.batch.job }}\"}", 1)
	c = r.launch(workRequest{Text: bad})
	r.until("the refusal", func() bool { return r.q.chain(c.Chain).State != "running" })
	if p := r.q.chain(c.Chain).stage("post"); p.State != "failed" || !strings.Contains(p.Error, "несколькими задачами") {
		t.Errorf("%+v", p)
	}
}

// The limit holds on all devices together, after a restart, and for the runs
// of a schedule.
func TestSeriesLimitEverywhere(t *testing.T) {
	r := newRobot(t, "one", "two", "three")
	s := r.launch(workRequest{Text: "orbita: 1\ntask:\n  program: {code: 'print(input())'}\n  input: {values: [A, B, C, D, E]}\n  distribute: {mode: separate, parallel: 2}\nschedule: {cron: '0 4 * * *'}\n"})
	busy := func() (n int) {
		for _, node := range r.nodes {
			var jobs []Job
			if err := call(r.url, "poll", "worker", Poll{Node: node}, &jobs); err != nil {
				t.Fatal(err)
			}
			n += len(jobs)
		}
		return
	}
	for range 3 {
		if n := busy(); n != 2 {
			t.Fatal("at once:", n)
		}
	}
	var p taskPlan
	waiting := ""
	for _, id := range s.SeriesJobs {
		if r.q.leases[id].Owner == "" {
			waiting = id
		}
	}
	if err := call(r.url, "action", "admin", map[string]string{"Action": "why", "ID": waiting}, &p); err != nil || p.State != "series" {
		t.Error("the reason:", err, p.State, p.Text)
	}
	r.reopen()
	for range 3 {
		if n := busy(); n > 2 {
			t.Fatal("after a restart:", n)
		}
	}
	for _, id := range s.SeriesJobs {
		if err := call(r.url, "action", "admin", map[string]string{"Action": "cancel", "ID": id}, new(any)); err != nil {
			t.Fatal(err)
		}
	}
	if err := call(r.url, "action", "admin", map[string]string{"Action": "schedule-run", "ID": s.Schedule.ID}, new(any)); err != nil {
		t.Fatal(err)
	}
	if len(r.q.Jobs) != 10 || r.q.Jobs[9].SeriesMax != 2 {
		t.Fatal("the schedule:", len(r.q.Jobs), r.q.Jobs[len(r.q.Jobs)-1].SeriesMax)
	}
	if n := busy(); n != 2 {
		t.Error("a scheduled series at once:", n)
	}
}

// One RequestID: the same answer, also after a restart; another request
// under it is refused.
func TestRepeatedLaunches(t *testing.T) {
	r := newRobot(t, "one")
	chain := "orbita: 1\nstages:\n  - {id: first, task: {program: {code: x}}}\n"
	task := "orbita: 1\ntask: {program: {code: x}}\n"
	later := "schedule: {cron: '0 4 * * *', later: true}\n"
	now := "schedule: {cron: '0 4 * * *'}\n"
	for name, text := range map[string]string{"chain": chain, "chain and schedule": chain + now, "chain later": chain + later, "task": task, "task later": task + later,
		"series": "orbita: 1\ntask: {program: {code: x}, input: {values: [1, 2]}, distribute: {mode: separate}}\n"} {
		show := func(s started) string {
			id, sched := "", ""
			if s.Submitted != nil {
				id = s.ID + s.State + strings.Join(s.SeriesJobs, ",")
			}
			if s.Schedule != nil {
				sched = s.Schedule.ID
			}
			return "job " + id + " chain " + s.Chain + " schedule " + sched
		}
		a := r.launch(workRequest{Text: text, RequestID: name})
		size := []int{len(r.q.Jobs), len(r.q.Chains), len(r.q.Schedules)}
		r.reopen()
		b := r.launch(workRequest{Text: text, RequestID: name})
		if show(a) != show(b) || !b.Repeated {
			t.Errorf("%s:\n%s\n%s", name, show(a), show(b))
		}
		if strings.Contains(name, "later") && (b.Chain != "" || b.Schedule == nil) {
			t.Errorf("%s: %s", name, show(b))
		}
		if again := []int{len(r.q.Jobs), len(r.q.Chains), len(r.q.Schedules)}; !slices.Equal(size, again) {
			t.Errorf("%s made more: %v, then %v", name, size, again)
		}
		for _, other := range []string{chain + "description: other\n", task + "description: other\n"} {
			if err := work(r.url, "admin", workRequest{Action: "launch", Text: other, RequestID: name}, nil); err == nil || !strings.Contains(err.Error(), "другой задачи") {
				t.Errorf("%s: another request under its key: %v", name, err)
			}
		}
	}
	// A new version of a template between two tries is still the same request.
	var tpl struct{ ID string }
	for _, code := range []string{"1", "2"} {
		if err := work(r.url, "admin", workRequest{Action: "template-save", ID: tpl.ID, Save: &templateRequest{Text: "orbita: 1\nname: t\ntask: {program: {code: 'print(" + code + ")'}}\n"}}, &tpl); err != nil {
			t.Fatal(err)
		}
		if s := r.launch(workRequest{Template: tpl.ID, RequestID: "tpl"}); s.Repeated != (code == "2") {
			t.Error("template", code, s.Repeated)
		}
	}
}

// A result of a trial sets nothing off, also after a restart; the same name
// uploaded by hand does, once.
func TestTrialFilesAreQuiet(t *testing.T) {
	r := newRobot(t, "one")
	rule := Rule{Name: "probe", On: "storage", Folder: "Пробные запуски", Launch: Launch{Text: "orbita: 1\nname: reaction\ntask: {program: {code: 'print(42)'}}\n"}}
	if err := work(r.url, "admin", workRequest{Action: "rule-save", Rule: &rule}, nil); err != nil {
		t.Fatal(err)
	}
	r.step()
	r.files = func(j Job) map[string]string {
		if j.Trial {
			return map[string]string{"out.txt": "trial"}
		}
		return nil
	}
	r.launch(workRequest{Text: "orbita: 1\nname: t\ntask: {program: {code: x}}\n", Trial: &trialPick{Index: 1}})
	r.step()
	if len(r.q.Files) != 1 || len(r.q.TrialFiles) != 1 {
		t.Fatal("the trial left no file", len(r.q.Files))
	}
	name := r.q.Files[0].Name
	r.reopen()
	reactions := func() (n int) {
		for _, j := range r.q.Jobs {
			if strings.HasPrefix(j.Name, "probe") {
				n++
			}
		}
		return
	}
	for range 4 {
		r.step()
	}
	if reactions() != 0 {
		t.Fatal("a trial started a rule")
	}
	r.put(name, "by hand")
	for range 4 {
		r.step()
	}
	if reactions() != 1 {
		t.Fatalf("an upload into the same folder started %d: %+v %+v", reactions(), r.q.Rules[0].Log, r.q.Jobs[len(r.q.Jobs)-1].Task)
	}
	r.reopen()
	for range 3 {
		r.step()
	}
	if reactions() != 1 {
		t.Fatal("the event came again after a restart")
	}
}

// Loss of a device: old tasks go back to the queue as before; a policy that
// leaves devices out fails at once; parts of a group follow the policy too.
func TestLostDeviceByPolicy(t *testing.T) {
	lose := func(q *queue, now time.Time, name string) int {
		t.Helper()
		n := node(name, 4)
		n.Level = agentLevel
		jobs, err := q.poll(Poll{Node: n}, now, "worker")
		if err != nil {
			t.Fatal(err)
		}
		for id, l := range q.leases {
			l.Until = now.Add(-time.Second)
			q.leases[id] = l
		}
		delete(q.nodes, n.Session)
		q.expire(now)
		return len(jobs)
	}
	task := func(retries int, r *RetrySpec) Task {
		return Task{Kind: "local", Profile: "stats", Resources: Resources{1, 256}, Retries: retries, TaskExtra: TaskExtra{Retry: r}}
	}
	for name, c := range map[string]struct {
		task  Task
		given int
		state string
	}{
		"no policy, no retries": {task(0, nil), 4, "pending"},
		"no policy":             {task(1, nil), 4, "pending"},
		"only network errors":   {task(3, &RetrySpec{On: []string{"network"}}), 1, "failed"},
		"any error":             {task(2, &RetrySpec{Delay: 1}), 3, "failed"},
	} {
		q, _ := newQueue(t)
		j := add(t, q, c.task)
		now, given := time.Now(), 0
		for i := range 4 {
			given += lose(q, now, string(rune('a'+i))+"pc")
			now = now.Add(time.Minute)
		}
		x := q.Jobs[q.position(j.ID)]
		if given != c.given || x.State != c.state || len(x.Tries) != given {
			t.Errorf("%s: given %d, %s, entries %d", name, given, x.State, len(x.Tries))
		}
	}
	q, file := newQueue(t)
	out, err := q.submit(request{Task: Task{Kind: "local", Profile: "stats", Resources: Resources{2, 512}, Retries: 1, TaskExtra: TaskExtra{Retry: &RetrySpec{On: []string{"agent"}, Delay: 30}}}, Plan: Plan{Mode: "distributed", PartMiB: 256}, Batch: []string{"1", "2"}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	lose(q, now, "apc")
	if q, err = openQueue(file); err != nil { // the count and the delay are on the disk
		t.Fatal(err)
	}
	if n := lose(q, now.Add(10*time.Second), "bpc"); n != 0 {
		t.Error("given out before the delay:", n)
	}
	lose(q, now.Add(2*time.Minute), "cpc")
	if root, _ := q.find(out.(Job).ID); root.State != "failed" {
		t.Error("the group is", root.State)
	}
}

// What an export says starts the same runs: names, types and values.
func TestExportKeepsNamedValues(t *testing.T) {
	r := newRobot(t, "one", "two")
	type named struct {
		Input string
		Env   map[string]string
	}
	runs := func(id string) (out []string) {
		root, _ := r.q.find(id)
		list := byGroup(r.q.Jobs)[id]
		if root.Plan == nil {
			list = []Job{root}
		}
		for _, j := range list {
			b, _ := json.Marshal(named{j.Input, j.Env})
			out = append(out, string(b))
		}
		return
	}
	export := func(id string) string {
		t.Helper()
		var x struct{ Text string }
		if err := work(r.url, "admin", workRequest{Action: "export", ID: id}, &x); err != nil {
			t.Fatal(err)
		}
		return x.Text
	}
	same := func(what, id string) string {
		t.Helper()
		text := export(id)
		s := r.launch(workRequest{Text: text})
		if a, b := runs(id), runs(s.ID); !slices.Equal(a, b) {
			t.Errorf("%s:\n%s\n%s\n%s", what, a, b, text)
		}
		return text
	}
	r.answer = func(j Job) Result {
		if j.Vars["rate"] == "0.10" || j.Vars["kind"] == "10" && j.Vars["rate"] == "2" {
			return Result{Error: "x"}
		}
		return Result{Output: j.Input}
	}
	s := r.launch(workRequest{Text: "orbita: 1\nname: m\ntask:\n  program: {code: x, command: 'python main.py {rate} {kind}'}\n  input: {matrix: {rate: ['0.10', 2, 3.5], kind: [adam, '10', 'a, b']}}\n  distribute: {merge: table, keep_going: true}\n  environment: {env: {MODE: fast}}\n"})
	r.until("the end", func() bool { j, _ := r.q.find(s.ID); return j.State != "pending" })
	same("the original", s.ID)
	var c Job
	if err := work(r.url, "admin", workRequest{Action: "relaunch", ID: s.ID}, &c); err != nil {
		t.Fatal(err)
	}
	same("a repeat", c.ID)
	// Without the text the values come from the parts, whole or in rows.
	r.q.Lock()
	r.q.Jobs[r.q.position(s.ID)].Doc = ""
	r.q.Unlock()
	if text := same("rebuilt", s.ID); !strings.Contains(text, "matrix:") {
		t.Error(text)
	}
	if err := call(r.url, "action", "admin", map[string]string{"Action": "repeat-failed", "ID": s.ID}, &c); err != nil {
		t.Fatal(err)
	}
	if text := same("failed runs", c.ID); !strings.Contains(text, "rows:") || len(runs(c.ID)) != 4 {
		t.Error(len(runs(c.ID)), text)
	}
	// One variant of a series, and answers to parameters.
	v := r.launch(workRequest{Text: "orbita: 1\nparams: [{name: n, type: number, default: 1}]\ntask:\n  program: {code: x}\n  input: {matrix: {rate: [1, 2]}}\n  distribute: {mode: separate}\n  environment: {env: {N: '${{ params.n }}'}}\n", Params: map[string]any{"n": 7}})
	if err := work(r.url, "admin", workRequest{Action: "relaunch", ID: v.SeriesJobs[0]}, new(any)); err != nil {
		t.Fatal(err)
	}
	c = r.q.Jobs[len(r.q.Jobs)-1]
	same("one variant", c.ID)
	var latest started
	if err := work(r.url, "admin", workRequest{Action: "relaunch", ID: c.ID, Latest: true}, &latest); err != nil {
		t.Error("the latest version of one variant:", err)
	} else if !slices.Equal(runs(c.ID), runs(latest.ID)) {
		t.Error("the latest version differs:", runs(latest.ID))
	}
	if text := export(v.SeriesJobs[0]); !strings.Contains(text, "default: 7") {
		t.Error("the given parameter is lost:", text)
	}
	// A run of a schedule.
	l := r.launch(workRequest{Text: "orbita: 1\ntask:\n  program: {code: x}\n  input: {matrix: {rate: [11, 22]}}\nschedule: {cron: '0 4 * * *', later: true}\n"})
	if err := call(r.url, "action", "admin", map[string]string{"Action": "schedule-run", "ID": l.Schedule.ID}, new(any)); err != nil {
		t.Fatal(err)
	}
	roots := []Job{}
	for _, j := range r.q.Jobs {
		if j.Parent == "" {
			roots = append(roots, j)
		}
	}
	fired := roots[len(roots)-1]
	if fired.State != "pending" || !slices.Equal(runs(fired.ID), runs(l.ID)) || !strings.Contains(export(fired.ID), "matrix:") {
		t.Error("a scheduled run:", fired.State, export(fired.ID))
	}
	for _, bad := range []string{"{rows: [{a: 1}, {b: 2}]}", "{rows: [{a: 1}, {a: 1, b: 2}]}", "{rows: [{a: [1]}]}", "{rows: [1]}", "{rows: [{a: 1}], text: x}"} {
		if err := work(r.url, "admin", workRequest{Action: "launch", Text: "orbita: 1\ntask: {program: {code: x}, input: " + bad + "}\n"}, nil); err == nil {
			t.Error("accepted:", bad)
		}
	}
}

// A chain keeps the versions it began with; a new run takes the new one, an
// exact repeat the old one; a withdrawn template is told about.
func TestChainKeepsTemplateVersions(t *testing.T) {
	r := newRobot(t, "one")
	var tpl struct{ ID string }
	save := func(n string) {
		t.Helper()
		if err := work(r.url, "admin", workRequest{Action: "template-save", ID: tpl.ID, Save: &templateRequest{Text: "orbita: 1\nname: chosen\ntask: {program: {code: 'print(" + n + ")'}}\n"}}, &tpl); err != nil {
			t.Fatal(err)
		}
	}
	used := func(chain string) (v int) {
		t.Helper()
		r.until("the end", func() bool { return r.q.chain(chain).State != "running" })
		for _, j := range r.q.Jobs {
			if j.Chain == chain && j.Stage == "use" {
				v = j.TemplateVersion
			}
		}
		return
	}
	save("11")
	doc := "orbita: 1\nstages:\n  - {id: first, task: {program: {code: 'print(0)'}}}\n  - {id: use, after: [first], template: " + tpl.ID + "}\n"
	c := r.launch(workRequest{Text: doc})
	save("22")
	r.reopen()
	if v := used(c.Chain); v != 1 {
		t.Error("after a restart the stage took version", v)
	}
	if err := work(r.url, "admin", workRequest{Action: "chain-retry", ID: c.Chain, Stage: "use"}, nil); err != nil {
		t.Fatal(err)
	}
	if v := used(c.Chain); v != 1 {
		t.Error("a retry took version", v)
	}
	if v := used(r.launch(workRequest{Text: doc}).Chain); v != 2 {
		t.Error("a new run took version", v)
	}
	for latest, want := range map[bool]int{false: 1, true: 2} {
		var s started
		if err := work(r.url, "admin", workRequest{Action: "relaunch", ID: c.Chain, Latest: latest}, &s); err != nil {
			t.Fatal(err)
		}
		if v := used(s.Chain); v != want {
			t.Errorf("a repeat, latest %v, took version %d", latest, v)
		}
	}
	c = r.launch(workRequest{Text: doc})
	r.until("the first stage", func() bool { return r.count("first") == 5 })
	if err := work(r.url, "admin", workRequest{Action: "template-delete", ID: tpl.ID}, nil); err != nil {
		t.Log("a template in use cannot be deleted:", err)
		return
	}
	r.until("the refusal", func() bool { return r.q.chain(c.Chain).State != "running" })
	if s := r.q.chain(c.Chain).stage("use"); s.State == "failed" && !strings.Contains(s.Error, "недоступен") {
		t.Errorf("%+v", s)
	}
}

func TestCardsNamedOnce(t *testing.T) {
	cards := []gpuCard{{Index: 0, Name: "T", UUID: "a", MiB: 8192}, {Index: 1, Name: "T", UUID: "b", MiB: 8192}, {Index: 2, Name: "T", UUID: "c", MiB: 8192}}
	if _, err := pickCards(cards, "0,2,0"); err == nil || !strings.Contains(err.Error(), "дважды") {
		t.Error(err)
	}
	q, _ := newQueue(t)
	give := func(name string, offered []gpuCard) []Job {
		n := node(name, 4)
		n.Level, n.GPU, n.GPUs = agentLevel, "T", offered
		add(t, q, Task{Kind: "local", Profile: "stats", Target: name, Resources: Resources{1, 256}, GPU: true, TaskExtra: TaskExtra{GPUCount: 2}})
		jobs, err := q.poll(Poll{Node: n}, time.Now(), "worker")
		if err != nil {
			t.Fatal(err)
		}
		return jobs
	}
	two, err := pickCards(cards, "0,2")
	if err != nil {
		t.Fatal(err)
	}
	if jobs := give("two", two); len(jobs) != 1 || !slices.Equal(jobs[0].GPUCards, []int{0, 2}) {
		t.Errorf("%+v", jobs)
	}
	// An agent that says the same card twice, by number or by UUID.
	if jobs := give("twin", []gpuCard{cards[0], cards[0]}); len(jobs) != 0 {
		t.Error("one card was given as two")
	}
	if jobs := give("alias", []gpuCard{cards[0], {Index: 5, Name: "T", UUID: "a", MiB: 8192}}); len(jobs) != 0 {
		t.Error("one card under two numbers was given as two")
	}
}

// An unchanged file goes on from the stored chunks; a file that changes while
// it is sent is never published; a good partial download is used.
func TestSyncGoesOn(t *testing.T) {
	old := workRoot
	workRoot = t.TempDir()
	defer func() { workRoot = old }()
	q, url := newMain(t)
	defaultChunkMiB.Store(16)
	defer defaultChunkMiB.Store(0)
	dir := t.TempDir()
	n := node("pc", 2)
	n.SyncDirs = []string{"d"}
	poll := func() {
		if err := call(url, "poll", "worker", Poll{Node: n}, new([]Job)); err != nil {
			t.Fatal(err)
		}
	}
	poll()
	rule := SyncRule{ID: "s", Device: "pc", Dir: "d", Folder: "f", Way: "both", Confirmed: true, Rev: 1}
	db := q.database
	db.SyncRules = []SyncRule{rule}
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(dir, "a.bin")
	data := bytes.Repeat([]byte("0123456789abcde\n"), 3<<20)
	os.WriteFile(local, data, 0o644)
	s := newSyncer(url, "worker", n, syncDirs{"d": dir})
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for ctx.Err() == nil {
			q.Lock()
			begun := len(q.Uploads) > 0 && len(q.Uploads[0].Chunks) > 0
			q.Unlock()
			if begun {
				cancel()
			}
			time.Sleep(time.Millisecond)
		}
	}()
	s.round(ctx, rule, dir)
	cancel()
	time.Sleep(100 * time.Millisecond) // Main ends the broken request
	q.Lock()
	if len(q.Uploads) != 1 {
		t.Fatal("no unfinished upload")
	}
	id, first := q.Uploads[0].ID, q.Uploads[0].Chunks[0]
	q.Unlock()
	poll()
	if rep := s.round(t.Context(), rule, dir); rep.State != "ok" {
		t.Fatalf("%+v", rep)
	}
	q.Lock()
	f := q.Files[q.liveFile(q.Files, "", "f/a.bin")]
	left := len(q.Uploads)
	q.Unlock()
	if f.Chunks[0] != first || left != 0 {
		t.Error("the upload did not go on from", id)
	}
	if readStored(t, q, f) != string(data) {
		t.Error("the contents differ")
	}
	if rep := s.round(t.Context(), rule, dir); rep.Counts["same"] != 1 || len(rep.Counts) != 1 {
		t.Errorf("the next round: %+v", rep.Counts)
	}
	// Announced contents and sent ones differ: nothing appears.
	small := func(path, sum, body string) error {
		resp, err := s.call(t.Context(), "POST", "put", rule, map[string][]string{"path": {path}, "base": {""}, "size": {strconv.Itoa(len(body))}, "sum": {sum}}, strings.NewReader(body), int64(len(body)))
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	if err := small("torn.txt", digest([]byte("before")), "after!"); err != errSyncChanged {
		t.Error("a torn file:", err)
	}
	if q.liveFile(q.Files, "", "f/torn.txt") >= 0 {
		t.Error("a torn file was published")
	}
	if err := small("whole.txt", digest([]byte("whole")), "whole"); err != nil {
		t.Error(err)
	}
	// A download goes on when the bytes kept are right.
	i := q.liveFile(q.Files, "", "f/whole.txt")
	part := filepath.Join(dir, "whole.txt."+clipName(q.Files[i].ID, 12)+".orbita-part")
	os.WriteFile(part, []byte("wh"), 0o644)
	if rep := s.round(t.Context(), rule, dir); rep.State != "ok" {
		t.Fatalf("%+v", rep)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "whole.txt")); string(b) != "whole" {
		t.Errorf("%q", b)
	}
	if rep := s.round(t.Context(), rule, dir); rep.Counts["same"] != 2 || len(rep.Counts) != 1 {
		t.Errorf("the last round: %+v", rep.Counts)
	}
}

// Descriptions come out of the form of the panel with the same meaning, or do
// not go in; the server gives the final word on what they start.
func TestPanelForm(t *testing.T) {
	tool, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	q, url := newMain(t)
	fits := []string{
		"{program: {language: py, code: 'print(int(input())*2)'}, input: {text: \"10\\n20\\n30\"}, distribute: {mode: parts, merge: sum, parallel: 2}}",
		"{program: {code: x}, input: {text: \"a\\nb\"}}",
		"{program: {code: x, language: js}, input: {values: [1, 'two', 3]}, distribute: {mode: separate, parallel: 2}}",
		"{program: {code: x}, input: {values: [1, 2]}}",
		"{program: {code: x}, input: {range: {from: 1, to: 5}}, distribute: {merge: json, keep_going: true, no_copies: true}}",
		"{program: {code: x}, input: {matrix: {a: [1, 'b, c'], n: {from: 1, to: 3}}}, distribute: {merge: table}, control: {retries: 2, retry: {on: [network], delay: 5}, checkpoints: true}}",
		"{program: {code: x}, resources: {cpu: 3, memory_mib: 700, disk_mib: 2048, timeout: 90, labels: [ssd], gpu: {memory_mib: 2048}}, environment: {packages: [numpy], tools: [ffmpeg], env: {A: b}}, result: {folder: Out, stdout: data}}",
		"{program: {image: 'busybox:1', args: [echo, 'a b']}}",
		"{program: {code: x}, resources: {gpu: {vendors: [amd, intel], count: 2}}}",
		"{program: {code: x}, resources: {gpu: {vendors: any, memory_mib: 1024}}}",
		"{program: {code: x}, resources: {gpu: {model: radeon}}}",
		"{program: {search: {text: abc}}, input: {text: \"abc\\nd\"}, distribute: {mode: parts}}",
		"{program: {pi: {steps: 1000000}}}",
	}
	odd := []string{
		"{program: {code: x, file: calc.py}}",
		"{program: {code: x, folder: src}}",
		"{program: {code: x}, input: {rows: [{a: 1}, {a: 2}]}}",
		"{program: {code: x}, input: {values: [\"a\\nb\", c]}}",
		"{program: {code: x}, control: {retry: {on: [agent]}}}",
		"{program: {code: x}, input: {manifest: m.json}, distribute: {merge: parts}}",
	}
	var docs []json.RawMessage
	texts := append(slices.Clone(fits), odd...)
	for _, s := range texts {
		var p struct{ Doc json.RawMessage }
		if err := work(url, "admin", workRequest{Action: "parse", Text: "orbita: 1\nname: x\ntask: " + s}, &p); err != nil {
			t.Fatal(s, err)
		}
		docs = append(docs, p.Doc)
	}
	in, _ := json.Marshal(docs)
	cmd := exec.Command(tool, "testdata/panel.js", "web")
	cmd.Stdin = bytes.NewReader(in)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err, string(err.(*exec.ExitError).Stderr))
	}
	var x struct {
		Form []struct {
			OK   bool
			Gap  []string
			Back json.RawMessage
		}
		Cards string
	}
	if err := json.Unmarshal(out, &x); err != nil {
		t.Fatal(err)
	}
	made := func(spec json.RawMessage) string {
		t.Helper()
		from := len(q.Jobs)
		if err := work(url, "admin", workRequest{Action: "launch", Spec: spec}, nil); err != nil {
			t.Fatal(err, string(spec))
		}
		q.Lock()
		defer q.Unlock()
		text := ""
		for _, j := range q.Jobs[from:] {
			b, _ := json.Marshal([]any{j.Kind, j.Module, j.File, j.Command, j.Image, j.Args, j.Input, j.Env, j.Resources, j.DiskMiB, j.Timeout, j.Labels, j.GPU, j.GPUMiB, j.GPUVendors, j.GPUCount, j.GPUModel, j.Packages, j.Tools, j.Retries, j.Retry, j.Checkpoints, j.OutputDir, j.Stdout, j.Pattern, j.Steps, j.Plan, j.SeriesMax, j.Variant})
			text += string(b) + "\n"
		}
		return text
	}
	for i, f := range x.Form {
		if i >= len(fits) {
			if f.OK || len(f.Gap) == 0 {
				t.Errorf("the form took %s", texts[i])
			}
			continue
		}
		if !f.OK {
			t.Errorf("the form refused %s: %v", texts[i], f.Gap)
			continue
		}
		if a, b := made(docs[i]), made(f.Back); a != b {
			t.Errorf("%s\nbecame %s\n%s\n%s", texts[i], f.Back, a, b)
		}
	}
	if strings.Contains(x.Cards, "undefined") || !strings.Contains(x.Cards, "загрузка нет данных") || !strings.Contains(x.Cards, "загрузка 0%") || !strings.Contains(x.Cards, "45 °C") {
		t.Error(x.Cards)
	}
}
