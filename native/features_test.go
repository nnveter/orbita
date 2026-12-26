package main

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stateDir is t.TempDir for the state of Main. Main lists buckets and writes
// its journal in the background, so a file may appear while the folder is
// being removed after a test: then it is removed again.
func stateDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "orbita-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		err := os.RemoveAll(dir)
		for end := time.Now().Add(5 * time.Second); err != nil && time.Now().Before(end); err = os.RemoveAll(dir) {
			time.Sleep(20 * time.Millisecond)
		}
		if err != nil {
			t.Error(err)
		}
	})
	return dir
}

func newQueue(t *testing.T) (*queue, string) {
	t.Helper()
	file := filepath.Join(stateDir(t), "jobs.json")
	q, err := openQueue(file)
	if err != nil {
		t.Fatal(err)
	}
	return q, file
}

func node(name string, cpu int) Node {
	return Node{Resources: Resources{cpu, 4096}, Name: name, OS: "linux", Session: strings.Repeat(name, 16)[:16], InputStream: true, Profiles: []string{"stats"}}
}

func add(t *testing.T, q *queue, task Task) Job {
	t.Helper()
	out, err := q.submit(request{Task: task}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return out.(Job)
}

func ids(jobs []Job) []string {
	out := []string{}
	for _, j := range jobs {
		out = append(out, j.ID)
	}
	return out
}

func TestActiveTasksAreNotResent(t *testing.T) {
	q, _ := newQueue(t)
	j := add(t, q, Task{Resources: Resources{1, 256}, Kind: "local", Profile: "stats", Input: "1 2 3"})
	now := time.Now()
	n := node("a", 2)
	first, _ := q.poll(Poll{Node: n}, now, "k")
	if len(first) != 1 || first[0].Input != "1 2 3" {
		t.Fatal("first assignment must carry the input", first)
	}
	again, _ := q.poll(Poll{Node: n, Active: []string{j.ID}}, now, "k")
	if len(again) != 1 || again[0].Input != "" {
		t.Fatal("running task was resent with its input", again)
	}
	old, _ := q.poll(Poll{Node: n}, now, "k")
	if old[0].Input == "" {
		t.Fatal("agents without Active still need the full task")
	}
}

func TestReadoptAfterRestart(t *testing.T) {
	q, file := newQueue(t)
	j := add(t, q, Task{Resources: Resources{1, 256}, Kind: "local", Profile: "stats"})
	a, b := node("a", 2), node("b", 2)
	now := time.Now()
	if got, _ := q.poll(Poll{Node: a}, now, "k"); len(got) != 1 {
		t.Fatal(got)
	}
	// Main restarts. Leases are gone; agent a still runs the task.
	q, err := openQueue(file)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := q.poll(Poll{Node: a, Active: []string{j.ID}}, now, "k"); len(got) != 1 || got[0].ID != j.ID {
		t.Fatal("agent lost its running task", got)
	}
	if got, _ := q.poll(Poll{Node: b}, now, "k"); len(got) != 0 {
		t.Fatal("re-adopted task given to another agent", got)
	}
	// A result for an unleased task after restart is still accepted.
	q, _ = openQueue(file)
	q.poll(Poll{Node: a, Results: map[string]Result{j.ID: {Output: "ok"}}}, now, "k")
	if q.Jobs[0].State != "done" || q.Jobs[0].Output != "ok" {
		t.Fatal("result after restart was dropped", q.Jobs[0])
	}
}

func TestRetriesPreferAnotherDevice(t *testing.T) {
	q, _ := newQueue(t)
	a, b := node("a", 2), node("b", 2)
	now := time.Now()
	q.poll(Poll{Node: b}, now, "k") // b online, but nothing to do yet
	j := add(t, q, Task{Resources: Resources{1, 256}, Kind: "local", Profile: "stats", Retries: 1})
	got, _ := q.poll(Poll{Node: a}, now, "k")
	if len(got) != 1 {
		t.Fatal("expected a to take the task")
	}
	got, _ = q.poll(Poll{Node: a, Results: map[string]Result{j.ID: {Error: "boom"}}}, now, "k")
	if len(got) != 0 || q.Jobs[0].State != "pending" || q.Jobs[0].Attempts != 1 {
		t.Fatal("failed attempt must requeue and avoid a", got, q.Jobs[0])
	}
	if got, _ = q.poll(Poll{Node: b}, now, "k"); len(got) != 1 {
		t.Fatal("b should run the retry")
	}
	q.poll(Poll{Node: b, Results: map[string]Result{j.ID: {Error: "boom again"}}}, now, "k")
	if q.Jobs[0].State != "failed" || q.Jobs[0].Error != "boom again" {
		t.Fatal("retries exhausted, task must fail", q.Jobs[0])
	}
}

func TestRetryFallsBackToSameDevice(t *testing.T) {
	q, _ := newQueue(t)
	j := add(t, q, Task{Resources: Resources{1, 256}, Kind: "local", Profile: "stats", Retries: 2})
	a := node("a", 2)
	now := time.Now()
	q.poll(Poll{Node: a}, now, "k")
	got, _ := q.poll(Poll{Node: a, Results: map[string]Result{j.ID: {Error: "x"}}}, now, "k")
	if len(got) != 1 {
		t.Fatal("with no other device the retry stays on a")
	}
}

func TestPriorityAndFairShare(t *testing.T) {
	q, _ := newQueue(t)
	low := add(t, q, Task{Resources: Resources{1, 256}, Kind: "local", Profile: "stats"})
	high := add(t, q, Task{Resources: Resources{1, 256}, Kind: "local", Profile: "stats", Priority: 5})
	got, _ := q.poll(Poll{Node: node("a", 1)}, time.Now(), "k")
	if len(got) != 1 || got[0].ID != high.ID {
		t.Fatal("high priority must run first", got, low.ID)
	}

	q, _ = newQueue(t)
	now := time.Now().Add(-time.Minute)
	if _, err := q.submit(request{Task: Task{Resources: Resources{4, 1024}, Kind: "local", Profile: "stats", Timeout: 60}, Plan: Plan{Mode: "distributed", PartMiB: 256}, Batch: []string{"1", "2", "3", "4"}}, now); err != nil {
		t.Fatal(err)
	}
	single := add(t, q, Task{Resources: Resources{1, 256}, Kind: "local", Profile: "stats"})
	got, _ = q.poll(Poll{Node: node("a", 2)}, time.Now(), "k")
	if len(got) != 2 || got[0].Parent == "" || got[1].ID != single.ID {
		t.Fatal("second slot must go to the task without running parts", got)
	}
}

func TestMainEnforcesTimeout(t *testing.T) {
	q, _ := newQueue(t)
	j := add(t, q, Task{Resources: Resources{1, 256}, Kind: "local", Profile: "stats", Timeout: 1})
	now := time.Now()
	q.poll(Poll{Node: node("a", 1)}, now, "k")
	q.deadlines(now.Add(10 * time.Second))
	if q.Jobs[0].State != "pending" {
		t.Fatal("still inside the grace period")
	}
	q.deadlines(now.Add(time.Second + deadlineGrace + time.Second))
	if q.Jobs[0].State != "failed" || !strings.Contains(q.Jobs[0].Error, "тайм-аут") || q.leases[j.ID].Owner != "" {
		t.Fatal("Main must stop overdue tasks", q.Jobs[0])
	}
}

func TestLargeOutputLivesOutsideSnapshot(t *testing.T) {
	q, file := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	j := add(t, q, Task{Resources: Resources{1, 256}, Kind: "local", Profile: "stats"})
	big := strings.Repeat("ш", 5000)
	now := time.Now()
	n := node("a", 1)
	q.poll(Poll{Node: n}, now, "k")
	q.poll(Poll{Node: n, Results: map[string]Result{j.ID: {Output: big}}}, now, "k")
	snapshot, _ := os.ReadFile(file)
	if strings.Contains(string(snapshot), "шшш") || !q.Jobs[0].Stored {
		t.Fatal("large output is still inline")
	}
	var detail Job
	if err := call(s.URL, "action", "admin", request{Action: "detail", ID: j.ID}, &detail); err != nil || detail.Output != big {
		t.Fatal("detail must load the stored output", err)
	}
	var file2 strings.Builder
	if err := send(context.Background(), client, s.URL, "download", "admin", request{ID: j.ID}, &file2); err != nil || file2.String() != big {
		t.Fatal("download failed", err)
	}
	var ok bool
	if err := call(s.URL, "action", "admin", request{Action: "delete", ID: j.ID}, &ok); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(q.outputPath(j.ID)); !os.IsNotExist(err) {
		t.Fatal("output file left behind")
	}
}

func TestLongPollWakesOnSubmit(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	n := node("a", 2)
	got := make(chan []Job, 1)
	start := time.Now()
	go func() {
		var jobs []Job
		c := &http.Client{Timeout: 30 * time.Second}
		if err := send(context.Background(), c, s.URL, "poll", "worker", Poll{Node: n, WaitMS: 10000}, &jobs); err != nil {
			t.Error(err)
		}
		got <- jobs
	}()
	time.Sleep(300 * time.Millisecond)
	var j Job
	if err := call(s.URL, "submit", "admin", Task{Resources: Resources{1, 256}, Kind: "local", Profile: "stats"}, &j); err != nil {
		t.Fatal(err)
	}
	select {
	case jobs := <-got:
		if len(jobs) != 1 || time.Since(start) > 5*time.Second {
			t.Fatal("long poll returned", jobs, time.Since(start))
		}
	case <-time.After(8 * time.Second):
		t.Fatal("long poll did not wake up")
	}
}

func TestMetricsAuditAndEvents(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	get := func(key string) (int, string) {
		req, _ := http.NewRequest("GET", s.URL+"/metrics", nil)
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, string(b)
	}
	if code, _ := get(""); code != 401 {
		t.Fatal("metrics must require the admin key")
	}
	var j Job
	if err := call(s.URL, "submit", "admin", Task{Resources: Resources{1, 256}, Name: "аудит", Steps: 1000}, &j); err != nil {
		t.Fatal(err)
	}
	var ok bool
	call(s.URL, "action", "admin", request{Action: "priority", ID: j.ID, Task: Task{Priority: 3}}, &ok)
	code, body := get("admin")
	if code != 200 || !strings.Contains(body, `orbita_jobs{state="pending"} 1`) || !strings.Contains(body, "orbita_submissions_total 1") {
		t.Fatal(code, body)
	}
	var log []auditEntry
	if err := call(s.URL, "action", "admin", request{Action: "audit"}, &log); err != nil || len(log) < 3 || log[0].Action != "priority" || log[1].Name != "аудит" || log[2].Action != "denied" {
		t.Fatal("audit log", log, err)
	}
	if q.Jobs[0].Priority != 3 {
		t.Fatal("priority not applied")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", s.URL+"/events", nil)
	req.Header.Set("Authorization", "Bearer admin")
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	line, _ := bufio.NewReader(r.Body).ReadString('\n')
	if r.Header.Get("Content-Type") != "text/event-stream" || !strings.HasPrefix(line, "data: {") || !strings.Contains(line, j.ID) {
		t.Fatal("events stream", line)
	}
}

func TestAgentRejectsUnknownTask(t *testing.T) {
	n := node("a", 2)
	seen := map[string]bool{}
	if check(Job{ID: "x", Task: Task{Resources: Resources{1, 256}, Kind: "future"}}, n, n.Resources, seen) == nil {
		t.Fatal("unknown kind must be rejected, not crash the agent")
	}
	if check(Job{ID: "y", Task: Task{Resources: Resources{1, 256}, Kind: "pi", Steps: 10}}, n, n.Resources, seen) != nil {
		t.Fatal("valid task rejected")
	}
}

func TestModuleCacheDownloadsOnce(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	module, err := os.ReadFile("examples/sum.wasm")
	if err != nil {
		t.Fatal(err)
	}
	var root Job
	if err := call(s.URL, "submit", "admin", request{Task: Task{Kind: "wasm", Resources: Resources{2, 512}, Timeout: 60}, Plan: Plan{Mode: "distributed", PartMiB: 256}, Binary: module, Batch: []string{"1 2", "3 4"}}, &root); err != nil {
		t.Fatal(err)
	}
	n := node("a", 2)
	var jobs []Job
	if err := call(s.URL, "poll", "worker", Poll{Node: n}, &jobs); err != nil || len(jobs) != 2 {
		t.Fatal(jobs, err)
	}
	for _, j := range jobs {
		if r := execute(context.Background(), j, nil, s.URL, "worker", n); r.Error != "" {
			t.Fatal(r.Error)
		}
	}
	modules.Lock()
	m := modules.m[jobs[0].Module]
	modules.Unlock()
	if m == nil || m.refs != 0 {
		t.Fatal("module not cached or leaked a reference")
	}
}

func TestPurgeRemovesFinishedOnly(t *testing.T) {
	q, _ := newQueue(t)
	done := add(t, q, Task{Resources: Resources{1, 256}, Kind: "local", Profile: "stats"})
	n := node("a", 1)
	now := time.Now()
	q.poll(Poll{Node: n}, now, "k")
	q.poll(Poll{Node: n, Results: map[string]Result{done.ID: {Output: strings.Repeat("x", 4000)}}}, now, "k")
	waiting := add(t, q, Task{Resources: Resources{1, 256}, Kind: "local", Profile: "stats"})
	out, err := q.action(request{Action: "purge"}, now)
	if err != nil || out != 1 || len(q.Jobs) != 1 || q.Jobs[0].ID != waiting.ID {
		t.Fatal("purge", out, err, q.Jobs)
	}
	if _, err := os.Stat(q.outputPath(done.ID)); !os.IsNotExist(err) {
		t.Fatal("purge left the output file")
	}
}

func TestLoadHistory(t *testing.T) {
	q, _ := newQueue(t)
	add(t, q, Task{Resources: Resources{1, 256}, Kind: "local", Profile: "stats"})
	now := time.Now()
	n := node("a", 4)
	n.UsedCPU = 1.5
	q.poll(Poll{Node: n}, now, "k")
	for i := 0; i < historySize+10; i++ {
		q.recordLoad(now)
	}
	if len(q.history) != historySize {
		t.Fatal("history must be bounded", len(q.history))
	}
	s := q.history[len(q.history)-1]
	if s.CPU != 4 || s.UsedCPU != 1.5 || s.Running != 1 || s.Pending != 0 {
		t.Fatal("sample", s)
	}
}
