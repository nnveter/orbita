package main

import (
	"context"
	"encoding/csv"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

// bench of one real agent: tasks are given by Main and run as programs.
type realAgent struct {
	t   *testing.T
	q   *queue
	url string
	n   Node
}

func newRealAgent(t *testing.T) *realAgent {
	t.Helper()
	if _, err := exec.LookPath(python()); err != nil {
		t.Skip("needs Python")
	}
	old := workRoot
	workRoot = t.TempDir()
	t.Cleanup(func() { workRoot = old })
	q, url := newMain(t)
	n := node("real", 4)
	n.Code, n.Level, n.ReadsBlobs = true, agentLevel, true
	return &realAgent{t, q, url, n}
}

func (a *realAgent) poll(results map[string]Result) []Job {
	a.t.Helper()
	var jobs []Job
	if err := call(a.url, "poll", "worker", Poll{Node: a.n, Results: results}, &jobs); err != nil {
		a.t.Fatal(err)
	}
	return jobs
}

// run does everything Main gives out, one round.
func (a *realAgent) run(ctx context.Context) []Result {
	a.t.Helper()
	var out []Result
	for _, j := range a.poll(nil) {
		r := execute(ctx, j, nil, a.url, "worker", a.n)
		a.poll(map[string]Result{j.ID: r})
		out = append(out, r)
	}
	return out
}

func (a *realAgent) launch(text string) Job {
	a.t.Helper()
	var s started
	if err := work(a.url, "admin", workRequest{Action: "launch", Text: text}, &s); err != nil {
		a.t.Fatal(err)
	}
	return s.Job
}

func (a *realAgent) job(id string) Job {
	a.q.Lock()
	defer a.q.Unlock()
	j, _ := a.q.find(id)
	return j
}

func (a *realAgent) logs(r workRequest) []logEntry {
	a.t.Helper()
	r.Action = "logs"
	var out struct{ Lines []logEntry }
	if err := work(a.url, "admin", r, &out); err != nil {
		a.t.Fatal(err)
	}
	return out.Lines
}

func has(lines []logEntry, stream, text string) bool {
	return slices.ContainsFunc(lines, func(l logEntry) bool { return l.S == stream && strings.Contains(l.M, text) })
}

func TestRunReportsLogsAndMetrics(t *testing.T) {
	a := newRealAgent(t)
	work(a.url, "admin", workRequest{Action: "secret-save", Secret: &secretRequest{Name: "s", Value: "top-secret-value"}}, nil)
	call(a.url, "action", "admin", request{Action: "trust", Task: Task{Name: "real"}}, new(any))
	j := a.launch(`orbita: 1
name: Журнал
task:
  program:
    code: |
      import json, os, sys
      print("диагностика", file=sys.stderr, flush=True)
      print("ключ", os.environ["TOKEN"], file=sys.stderr, flush=True)
      with open(os.environ["CLUSTER_PROGRESS"], "a", encoding="utf-8") as f:
          for i in range(1, 4):
              f.write(json.dumps({"progress": i / 4, "step": f"шаг {i}", "metrics": {"loss": 1 / i}}, ensure_ascii=False) + "\n")
      with open(os.path.join(os.environ["CLUSTER_OUTPUT"], "a.txt"), "w", encoding="utf-8") as f:
          f.write("файл")
      with open(os.environ["CLUSTER_PROGRESS"], "a") as f:
          f.write('{"file": "a.txt"}\n')
      print("ответ", os.environ["TOKEN"])
  environment: {secrets: {TOKEN: s}}
  result: {stdout: data}
  resources: {memory_mib: 256}
`)
	r := a.run(t.Context())
	if len(r) != 1 || r[0].Error != "" || strings.TrimSpace(r[0].Output) != "ответ "+secretMask {
		t.Fatalf("%+v", r)
	}
	j = a.job(j.ID)
	if j.Metrics["loss"] < 0.33 || j.Metrics["loss"] > 0.34 || j.Use == nil || j.Use.CPUSeconds <= 0 || j.Place["os"] == "" || len(j.Tries) != 1 || j.Tries[0].Worker != "real" || j.Tries[0].Why == "" {
		t.Fatalf("%+v %+v", j.Result, j.Tries)
	}
	if len(j.Outputs) != 1 {
		t.Fatal("the announced file was stored", len(j.Outputs), "times")
	}
	all := a.logs(workRequest{ID: j.ID})
	if !has(all, "err", "диагностика") || !has(all, "out", "ответ") || !has(all, "sys", "Запуск на устройстве real") || has(all, "err", "top-secret") || !has(all, "err", secretMask) {
		t.Fatalf("%+v", all)
	}
	q := workRequest{ID: j.ID}
	q.Query, q.Level = "диагн", "err"
	if l := a.logs(q); len(l) != 1 {
		t.Fatal("search found", l)
	}
	var series map[string][]struct{ V float64 }
	if err := work(a.url, "admin", workRequest{Action: "series", ID: j.ID}, &series); err != nil || len(series["loss"]) != 3 {
		t.Fatal(err, series)
	}
	var file struct{ Text string }
	if err := work(a.url, "admin", workRequest{Action: "log-file", ID: j.ID}, &file); err != nil || !strings.Contains(file.Text, "попытка 1 real err | диагностика") {
		t.Fatal(err, file.Text)
	}
	// The logs leave with the task.
	call(a.url, "action", "admin", request{Action: "delete", ID: j.ID}, new(any))
	if work(a.url, "admin", workRequest{Action: "logs", ID: j.ID}, nil) == nil {
		t.Fatal("logs of a deleted task")
	}
}

// Without the option stderr stays in the result, as older programs expect.
func TestStderrStaysInTheResult(t *testing.T) {
	a := newRealAgent(t)
	a.launch("orbita: 1\nname: x\ntask: {program: {code: \"import sys\\nprint('a', file=sys.stderr, flush=True)\\nprint('b')\"}, resources: {memory_mib: 256}}\n")
	if r := a.run(t.Context()); len(r) != 1 || !strings.Contains(r[0].Output, "a") || !strings.Contains(r[0].Output, "b") {
		t.Fatalf("%+v", r)
	}
}

func TestFailuresAndRetryRules(t *testing.T) {
	a := newRealAgent(t)
	spec := func(code, retry string) Job {
		return a.launch(fmt.Sprintf("orbita: 1\nname: x\ntask:\n  program: {code: %q}\n  resources: {memory_mib: 256, timeout: 2}\n  control: {retries: 2, retry: %s}\n", code, retry))
	}
	for code, want := range map[string]string{
		"raise SystemExit('беда')":              "program",
		"import no_such_module_x":               "environment",
		"raise MemoryError('много')":            "resources",
		"import time; time.sleep(30)":           "timeout",
		"import sys; sys.exit(137 if 1 else 0)": "resources",
	} {
		j := spec(code, "{on: [network]}")
		a.run(t.Context())
		j = a.job(j.ID)
		if j.State != "failed" || j.Fail != want || len(j.Tries) != 1 || j.Tries[0].Kind != want {
			t.Errorf("%s: %s %s %s", code, j.State, j.Fail, j.Error)
		}
	}
	j := spec("raise SystemExit('снова')", "{on: [program], delay: 30}")
	a.run(t.Context())
	j = a.job(j.ID)
	if j.State != "pending" || j.Attempts != 1 || j.NotBefore < time.Now().Unix()+25 {
		t.Fatalf("%s %d %d", j.State, j.Attempts, j.NotBefore)
	}
	if len(a.poll(nil)) != 0 {
		t.Fatal("the delay was ignored")
	}
	a.q.Lock()
	a.q.Jobs = slices.Clone(a.q.Jobs)
	a.q.Jobs[len(a.q.Jobs)-1].NotBefore = 0
	a.q.Unlock()
	a.run(t.Context())
	j = a.job(j.ID)
	if j.Attempts != 2 || j.NotBefore < time.Now().Unix()+55 || len(j.Tries) != 2 {
		t.Fatalf("the delay does not grow: %+v", j.Tries)
	}
}

const counterSpec = `orbita: 1
name: Счётчик
task:
  program:
    code: |
      import json, os, sys, time
      start = 0
      if "CLUSTER_RESTORE" in os.environ:
          start = int(open(os.path.join(os.environ["CLUSTER_RESTORE"], "state.txt")).read())
      print("с", start, flush=True)
      for i in range(start + 1, 6):
          d = os.path.join(os.environ["CLUSTER_CHECKPOINTS"], f"{i:04}")
          os.makedirs(d)
          with open(os.path.join(d, "state.txt"), "w") as f:
              f.write(str(i))
          with open(os.environ["CLUSTER_PROGRESS"], "a") as f:
              f.write(json.dumps({"checkpoint": f"{i:04}"}) + "\n")
          if start == 0 and i == 3:
              time.sleep(60)
      print("готово")
  control: {checkpoints: true}
  resources: {memory_mib: 256}
`

// The device disappears after a checkpoint; another one goes on from it.
func TestCheckpointSurvivesLostDevice(t *testing.T) {
	a := newRealAgent(t)
	j := a.launch(counterSpec)
	jobs := a.poll(nil)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan Result, 1)
	go func() { done <- execute(ctx, jobs[0], nil, a.url, "worker", a.n) }()
	for i := 0; a.job(j.ID).Checkpoint == nil || a.job(j.ID).Checkpoint.Name != "0003"; i++ {
		if i > 200 {
			t.Fatal("no checkpoint")
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel() // the computer is switched off: its result never arrives
	<-done
	a.q.Lock()
	l := a.q.leases[j.ID]
	l.Until = time.Now().Add(-time.Second)
	a.q.leases[j.ID] = l
	delete(a.q.nodes, a.n.Session)
	a.q.expire(time.Now())
	files := 0
	for _, f := range a.q.Files {
		if strings.HasPrefix(f.Name, checkpointFolder) {
			files++
		}
	}
	a.q.Unlock()
	if files != 1 {
		t.Fatal("old checkpoints stay:", files)
	}
	a.n.Name, a.n.Session = "other", strings.Repeat("other", 4)
	r := a.run(t.Context())
	if len(r) != 1 || !strings.HasPrefix(r[0].Output, "с 3") || !strings.Contains(r[0].Output, "готово") {
		t.Fatalf("%+v", r)
	}
	j = a.job(j.ID)
	if len(j.Tries) != 2 || j.Tries[0].Kind != "agent" || j.Tries[1].From != "0003" || j.Attempts != 0 {
		t.Fatalf("%+v", j.Tries)
	}
	if !has(a.logs(workRequest{ID: j.ID}), "sys", "Продолжение с контрольной точки 0003") {
		t.Fatal("the log does not tell about the checkpoint")
	}
	// Other parameters make the state useless.
	a.q.Lock()
	k := j
	k.Env = map[string]string{"X": "1"}
	same, other := a.q.checkpointKey(j), a.q.checkpointKey(k)
	a.q.Unlock()
	if same != j.Checkpoint.Key || other == same {
		t.Fatal("the key of a checkpoint does not depend on parameters")
	}
	call(a.url, "action", "admin", request{Action: "delete", ID: j.ID}, new(any))
	a.q.Lock()
	defer a.q.Unlock()
	for _, f := range a.q.Files {
		if strings.HasPrefix(f.Name, checkpointFolder) {
			t.Fatal("the checkpoint outlived its task")
		}
	}
}

func TestSetupRunsOncePerVersion(t *testing.T) {
	a := newRealAgent(t)
	spec := "orbita: 1\nname: x\ntask:\n  program: {code: \"print(open('prepared.txt').read().strip())\"}\n  environment: {setup: \"echo ready> prepared.txt\"}\n  resources: {memory_mib: 256}\n"
	for i := range 2 {
		j := a.launch(spec)
		r := a.run(t.Context())
		if len(r) != 1 || strings.TrimSpace(r[0].Output) != "ready" {
			t.Fatalf("%+v", r)
		}
		if has(a.logs(workRequest{ID: j.ID}), "sys", "Подготовка") != (i == 0) {
			t.Fatal("the prepared folder is not reused")
		}
	}
	a.launch(strings.Replace(spec, "echo ready> prepared.txt", "exit 3", 1))
	if r := a.run(t.Context()); r[0].Fail != "environment" {
		t.Fatalf("%+v", r)
	}
}

func TestToolsAndRules(t *testing.T) {
	q, _ := newQueue(t)
	n := node("a", 4)
	n.Code, n.Level = true, agentLevel
	job := func(tools ...string) Job {
		return Job{Task: Task{Kind: "program", File: "main.py", Resources: Resources{1, 256}, TaskExtra: TaskExtra{Tools: tools}}}
	}
	if r := q.refusal(job("ffmpeg"), n); r.Code != "tools" {
		t.Fatal("unknown tools", r)
	}
	n.Tools = map[string][]string{"python": {"3.12.4", "3.9.1"}, "ffmpeg": {"6.1"}}
	for want, ok := range map[string]bool{"python>=3.12": true, "python==3.9": true, "python==3.11": false, "python<3.9": false, "ffmpeg": true, "ffmpeg>=7": false, "blender": false} {
		if got := q.refusal(job(want), n).Code == ""; got != ok {
			t.Error(want, got)
		}
	}
	delete(n.Tools, "python")
	if q.refusal(job(), n).Code != "tools" {
		t.Fatal("a Python script on a device without Python")
	}

	now := time.Date(2026, 12, 24, 23, 30, 0, 0, time.UTC) // Thursday
	idle, temp, yes, no := 100, 91.0, true, false
	night := deviceRules{Zone: "UTC", Hours: []workHours{{Days: []int{4}, From: "22:00", To: "07:00"}}}
	for name, x := range map[string]struct {
		r    deviceRules
		s    *senses
		at   time.Time
		want string
	}{
		"night":         {night, nil, now, ""},
		"next morning":  {night, nil, now.Add(7 * time.Hour), ""},
		"next noon":     {night, nil, now.Add(12 * time.Hour), "hours"},
		"next night":    {night, nil, now.Add(24 * time.Hour), "hours"},
		"active":        {deviceRules{IdleMinutes: 5}, &senses{IdleSeconds: &idle}, now, "active"},
		"idle":          {deviceRules{IdleMinutes: 1}, &senses{IdleSeconds: &idle}, now, ""},
		"no sensor":     {deviceRules{MaxCPUTemp: 80}, &senses{}, now, "unknown"},
		"hot":           {deviceRules{MaxCPUTemp: 80}, &senses{CPUTemp: &temp}, now, "hot"},
		"game":          {deviceRules{Games: true}, &senses{Fullscreen: &yes}, now, "game"},
		"battery":       {deviceRules{Charging: true}, &senses{Charging: &no}, now, "battery"},
		"mobile":        {deviceRules{WiFi: true}, &senses{WiFi: &no}, now, "network"},
		"phone at home": {deviceRules{WiFi: true, Charging: true}, &senses{WiFi: &yes, Charging: &yes}, now, ""},
	} {
		if err := x.r.check(); err != nil {
			t.Error(name, err)
		}
		if got := x.r.rest(x.s, x.at).Code; got != x.want {
			t.Errorf("%s: %q, want %q", name, got, x.want)
		}
	}
}

// Rules only close the door, unless the owner wants running tasks to stop.
func TestOwnerRulesStopWork(t *testing.T) {
	for _, stop := range []bool{false, true} {
		q, _ := newQueue(t)
		now := time.Now()
		n := node("pc", 2)
		first, second := add(t, q, Task{Steps: 10, Resources: Resources{1, 256}}), add(t, q, Task{Steps: 10, Resources: Resources{2, 256}})
		calm, busy := 9999, 1
		n.Senses = &senses{IdleSeconds: &calm}
		if _, err := q.action(request{Action: "device-rules", Task: Task{Name: "pc"}, Rules: &deviceRules{IdleMinutes: 5, Stop: stop}}, now); err != nil {
			t.Fatal(err)
		}
		if got, _ := q.poll(Poll{Node: n}, now, "k"); len(got) != 1 || got[0].ID != first.ID {
			t.Fatal("an idle device works", ids(got))
		}
		n.Senses = &senses{IdleSeconds: &busy}
		got, _ := q.poll(Poll{Node: n, Active: []string{first.ID}}, now, "k")
		if stop != (len(got) == 0) {
			t.Fatal("stop", stop, "left", ids(got))
		}
		j, _ := q.find(first.ID)
		if stop && (j.State != "pending" || j.Attempts != 0 || len(j.Tries) != 1) {
			t.Fatalf("%+v", j)
		}
		p := q.explainJobs([]Job{second}, now)
		if p.State != "busy" || p.Devices[0].Code != "active" {
			t.Fatalf("%+v", p)
		}
	}
}

func TestSeveralCards(t *testing.T) {
	cards, err := parseGPUs("0, GPU-aaa, 560.1, 45, 3, NVIDIA RTX 4090, 24564, 500\n1, GPU-bbb, 560.1, 50, 0, NVIDIA RTX 4090, 24564, 100\n2, GPU-ccc, 560.1, [N/A], 0, Tesla T4, 16384, 0\n")
	if err != nil || len(cards) != 3 || cards[2].Name != "Tesla T4" || cards[0].Temp == nil || *cards[0].Temp != 45 || cards[1].UUID != "GPU-bbb" {
		t.Fatal(err, cards)
	}
	if two, err := pickCards(cards, "0,2"); err != nil || len(two) != 2 || two[1].Index != 2 {
		t.Fatal(err, two)
	}
	if _, err := pickCards(cards, "7"); err == nil {
		t.Fatal("a missing card was offered")
	}
	q, _ := newQueue(t)
	now := time.Now()
	n := node("gpu", 16)
	n.MiB, n.Level, n.GPU, n.GPUs = 32768, agentLevel, "3 cards", cards
	task := func(count, mib int, model, index string) Job {
		return add(t, q, Task{Kind: "local", Profile: "stats", Resources: Resources{1, 256}, GPU: true, GPUMiB: mib, TaskExtra: TaskExtra{GPUCount: count, GPUModel: model, GPUIndex: index}})
	}
	pair := task(2, 0, "4090", "")
	share := task(1, 4000, "", "")
	byID := task(1, 4000, "", "GPU-ccc")
	third := task(1, 0, "4090", "")
	got, err := q.poll(Poll{Node: n}, now, "k")
	if err != nil || !slices.Equal(ids(got), []string{pair.ID, share.ID, byID.ID}) {
		t.Fatal(err, ids(got))
	}
	if !slices.Equal(got[0].GPUCards, []int{0, 1}) || !slices.Equal(got[1].GPUCards, []int{2}) || !slices.Equal(got[2].GPUCards, []int{2}) {
		t.Fatal(got[0].GPUCards, got[1].GPUCards, got[2].GPUCards)
	}
	if v := visibleCards(got[0], n); v != "GPU-aaa,GPU-bbb" {
		t.Fatal(v)
	}
	// After a restart Main learns the cards from the agent.
	q2, err := openQueue(q.file)
	if err != nil {
		t.Fatal(err)
	}
	active, held := []string{pair.ID, share.ID}, map[string][]int{pair.ID: {0, 1}, share.ID: {2}}
	if _, err := q2.poll(Poll{Node: n, Active: active, Cards: held}, now, "k"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(q2.leases[pair.ID].Cards, []int{0, 1}) || q2.leases[third.ID].Owner != "" {
		t.Fatal("cards were forgotten")
	}
	for _, x := range []Task{{GPU: true, TaskExtra: TaskExtra{GPUCount: 3, GPUModel: "4090"}}, {GPU: true, GPUMiB: 20000, TaskExtra: TaskExtra{GPUModel: "T4"}}, {GPU: true, TaskExtra: TaskExtra{GPUIndex: "5"}}} {
		x.Kind, x.Profile, x.Resources = "local", "stats", Resources{1, 256}
		if r := q.refusal(Job{Task: x}, n); r.Code != "gpu-cards" {
			t.Errorf("%+v: %+v", x, r)
		}
	}
	// An agent of 1.8 reports one card and knows nothing of several.
	old := node("old", 4)
	old.GPU, old.GPUMiB, old.Level = "RTX", 8000, 12
	if q.refusal(Job{Task: Task{Kind: "local", Profile: "stats", Resources: Resources{1, 256}, GPU: true, GPUMiB: 4000}}, old).Code != "" {
		t.Fatal("an older agent lost its card")
	}
	if q.refusal(pair, old).Code == "" {
		t.Fatal("an older agent got a task for two cards")
	}
}

func TestExperimentTable(t *testing.T) {
	q, url := newMain(t)
	spec := strings.Replace(sweepSpec, "  resources:", "  control: {project: Опыт}\n  resources:", 1)
	var out started
	if err := work(url, "admin", workRequest{Action: "launch", Text: spec}, &out); err != nil {
		t.Fatal(err)
	}
	q.Lock()
	db := q.database
	db.Jobs = slices.Clone(q.Jobs)
	for i := range db.Jobs {
		if j := &db.Jobs[i]; j.Parent != "" {
			j.State, j.Metrics, j.DurationMS = "done", map[string]float64{"loss": float64(40 - j.Index)}, int64(j.Index*1000)
			if j.Index == 36 { // the lowest loss, but the run failed
				j.State, j.Error, j.Fail = "failed", "=cmd()", "program"
			}
		}
	}
	q.save(db)
	q.Unlock()
	var cmp struct {
		Rows            []experimentRun
		Best            int
		Params, Metrics []string
	}
	r := workRequest{Action: "compare"}
	r.Project, r.Metric, r.Goal = "Опыт", "loss", "min"
	if err := work(url, "admin", r, &cmp); err != nil {
		t.Fatal(err)
	}
	if len(cmp.Rows) != 36 || cmp.Rows[cmp.Best].Part != 35 || !cmp.Rows[34].Best || len(cmp.Params) != 4 || cmp.Metrics[0] != "loss" {
		t.Fatalf("%d rows, best %+v, %v %v", len(cmp.Rows), cmp.Rows[cmp.Best], cmp.Params, cmp.Metrics)
	}
	r.Action = "report"
	var text struct{ Text string }
	if err := work(url, "admin", r, &text); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(text.Text, "\ufeff"))).ReadAll()
	if err != nil || len(rows) != 37 || rows[36][3] != "failed" || rows[36][4] != "'=cmd()" {
		t.Fatal(err, len(rows))
	}
	one := workRequest{Action: "rerun-one", ID: out.ID}
	one.Part = 35
	var again Job
	if err := work(url, "admin", one, &again); err != nil || again.Vars["optimizer"] != cmp.Rows[34].Params["optimizer"] || again.Parent != "" || again.Plan != nil {
		t.Fatal(err, again.Vars)
	}
	// A forecast needs similar runs.
	var p taskPlan
	if err := work(url, "admin", workRequest{Action: "launch", Text: spec, Check: true}, &p); err != nil || p.Estimate == nil || p.Estimate.Runs != 35 {
		t.Fatalf("%v %+v", err, p.Estimate)
	}
}

func TestHoldParts(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	r := request{Task: Task{Kind: "local", Profile: "stats", Resources: Resources{6, 6 * 256}}, Batch: []string{"1", "2", "3", "4", "5", "6"}}
	r.Mode, r.PartMiB = "distributed", 256
	out, err := q.submit(r, now)
	if err != nil {
		t.Fatal(err)
	}
	root := out.(Job)
	n := node("a", 2)
	got, _ := q.poll(Poll{Node: n}, now, "k")
	if _, err := q.action(request{Action: "hold", ID: root.ID}, now); err != nil {
		t.Fatal(err)
	}
	res := map[string]Result{got[0].ID: {Output: "x"}}
	next, _ := q.poll(Poll{Node: n, Results: res, Active: ids(got[1:])}, now, "k")
	if len(got) != 2 || len(next) != 1 {
		t.Fatal("a held task gives out parts", len(got), len(next))
	}
	q.action(request{Action: "release", ID: root.ID}, now)
	if next, _ = q.poll(Poll{Node: n, Active: ids(next)}, now, "k"); len(next) != 2 {
		t.Fatal("work does not go on", len(next))
	}
}

func TestBench(t *testing.T) {
	b := runBench(2, t.TempDir())
	if b.CPU1 <= 0 || b.CPUAll < b.CPU1*0.8 || b.Memory <= 0 || b.Seconds > 10 {
		t.Fatalf("%+v", b)
	}
	q, _ := newQueue(t)
	now := time.Now()
	fast, slow := node("fast", 2), node("slow", 2)
	fast.Bench, slow.Bench = &benchResult{At: 1, CPU1: 900}, &benchResult{At: 1, CPU1: 300}
	q.poll(Poll{Node: fast}, now, "k1")
	q.poll(Poll{Node: slow}, now, "k2")
	q.pacedAt = time.Time{}
	q.learnPace(now)
	j := add(t, q, Task{Steps: 10, Resources: Resources{1, 256}})
	if got, _ := q.poll(Poll{Node: slow}, now, "k2"); len(got) != 0 {
		t.Fatal("the slow device was first")
	}
	got, _ := q.poll(Poll{Node: fast}, now, "k1")
	if len(got) != 1 || got[0].ID != j.ID || !strings.Contains(q.leases[j.ID].Why, "быстрее") {
		t.Fatal(len(got), q.leases[j.ID].Why)
	}
	// Nobody waits for long.
	add(t, q, Task{Steps: 10, Resources: Resources{1, 256}})
	if got, _ := q.poll(Poll{Node: slow}, now.Add(5*time.Second), "k2"); len(got) != 1 {
		t.Fatal("the slow device never works")
	}
}

func testRunner(t *testing.T, j Job) *runner {
	t.Helper()
	r, err := startRunner("http://127.0.0.1:1", "k", Node{Name: "t"}, j, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.close)
	return r
}
