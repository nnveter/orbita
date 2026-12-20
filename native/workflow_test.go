package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestCron(t *testing.T) {
	at := time.Date(2026, 12, 21, 10, 7, 30, 0, time.Local) // Monday
	cases := map[string]time.Time{
		"0 3 * * *":    time.Date(2026, 12, 22, 3, 0, 0, 0, time.Local),
		"*/15 * * * *": time.Date(2026, 12, 21, 10, 15, 0, 0, time.Local),
		"30 9 * * 1-5": time.Date(2026, 12, 22, 9, 30, 0, 0, time.Local),
		"0 0 1 1 *":    time.Date(2027, 1, 1, 0, 0, 0, 0, time.Local),
		"5 10 * * 7":   time.Date(2026, 12, 27, 10, 5, 0, 0, time.Local),
	}
	for expr, want := range cases {
		c, err := parseCron(expr)
		if err != nil {
			t.Fatal(expr, err)
		}
		if got := c.next(at); !got.Equal(want) {
			t.Errorf("%s: %v, want %v", expr, got, want)
		}
	}
	for _, bad := range []string{"", "* * * *", "61 * * * *", "* * * * 8", "*/0 * * * *", "a * * * *"} {
		if _, err := parseCron(bad); err == nil {
			t.Error("accepted", bad)
		}
	}
}

// A reduce step runs after the map and reads its result; a failed
// dependency fails the tasks waiting for it.
func TestDependenciesAndInputFrom(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	var first, second, third Job
	call(s.URL, "submit", "admin", request{Task: Task{Kind: "pi", Resources: Resources{1, 256}, Steps: 1000}, Plan: Plan{Mode: "single"}}, &first)
	if err := call(s.URL, "submit", "admin", request{Task: Task{Kind: "grep", Pattern: "3", Resources: Resources{1, 256}, InputFrom: first.ID}, Plan: Plan{Mode: "single"}}, &second); err != nil {
		t.Fatal(err)
	}
	n := node("a", 4)
	n.ReadsBlobs = true
	var jobs []Job
	call(s.URL, "poll", "worker", Poll{Node: n}, &jobs)
	if len(jobs) != 1 || jobs[0].ID != first.ID {
		t.Fatal("only the first task may start", len(jobs))
	}
	r := execute(context.Background(), jobs[0], nil, s.URL, "worker", n)
	call(s.URL, "poll", "worker", Poll{Node: n, Results: map[string]Result{first.ID: r}}, &jobs)
	if len(jobs) != 1 || jobs[0].ID != second.ID {
		t.Fatal("the second task starts after the first", len(jobs))
	}
	r2 := execute(context.Background(), jobs[0], nil, s.URL, "worker", n)
	if r2.Error != "" || strings.TrimSpace(r2.Output) != "1" {
		t.Fatal("the second task reads the first one's result", r2)
	}
	// A dependency that fails takes its followers down.
	call(s.URL, "submit", "admin", request{Task: Task{Kind: "pi", Resources: Resources{1, 256}, Steps: 1000, After: []string{"MISSING"}}, Plan: Plan{Mode: "single"}}, &third)
	if third.ID != "" {
		t.Fatal("a dependency on an unknown task accepted")
	}
	var pending Job
	call(s.URL, "submit", "admin", request{Task: Task{Kind: "pi", Resources: Resources{1, 256}, Steps: 1000}, Plan: Plan{Mode: "single"}}, &pending)
	call(s.URL, "submit", "admin", request{Task: Task{Kind: "pi", Resources: Resources{1, 256}, Steps: 1000, After: []string{pending.ID}}, Plan: Plan{Mode: "single"}}, &third)
	var ok any
	call(s.URL, "action", "admin", request{Action: "cancel", ID: pending.ID}, &ok)
	q.Lock()
	q.failBrokenDeps(time.Now())
	j, _ := q.find(third.ID)
	q.Unlock()
	if j.State != "failed" {
		t.Fatal("a follower of a cancelled task must fail", j.State)
	}
}

func TestLabels(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	job := add(t, q, Task{Resources: Resources{1, 256}, Steps: 1000, Labels: []string{"ssd"}})
	plain := node("plain", 4)
	if got, _ := q.poll(Poll{Node: plain}, now, "k"); len(got) != 0 {
		t.Fatal("a device without the label took the task")
	}
	q.Agents = map[string]AgentSettings{"fast": {Labels: []string{"ssd"}}}
	fast := node("fast", 4)
	if got, _ := q.poll(Poll{Node: fast}, now, "k"); len(got) != 1 || got[0].ID != job.ID {
		t.Fatal("a device labelled in the panel takes it")
	}
}

func TestSchedules(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	var job Job
	call(s.URL, "submit", "admin", request{Task: Task{Kind: "pi", Resources: Resources{1, 256}, Steps: 1000}, Plan: Plan{Mode: "single"}}, &job)
	var sc Schedule
	if err := call(s.URL, "action", "admin", request{Action: "schedule", ID: job.ID, Cron: "*/5 * * * *"}, &sc); err != nil {
		t.Fatal(err)
	}
	if call(s.URL, "action", "admin", request{Action: "schedule", ID: job.ID, Cron: "every day"}, &sc) == nil {
		t.Fatal("a wrong expression accepted")
	}
	q.Lock()
	q.Schedules[0].Next = time.Now().Add(-time.Minute).Unix()
	q.runSchedules(time.Now())
	runs, n := q.Schedules[0].Runs, len(q.Jobs)
	q.Unlock()
	if runs != 1 || n != 2 {
		t.Fatal("the schedule repeated the task", runs, n)
	}
	var ok any
	if call(s.URL, "action", "admin", request{Action: "delete", ID: job.ID}, &ok) == nil {
		t.Fatal("the template of a schedule was deleted")
	}
}

func TestTES(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	do := func(method, path, body string) (int, map[string]any) {
		req, _ := http.NewRequest(method, s.URL+"/ga4gh/tes/v1"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer admin")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	if code, info := do("GET", "/service-info", ""); code != 200 || info["type"].(map[string]any)["artifact"] != "tes" {
		t.Fatal("service-info", code, info)
	}
	code, created := do("POST", "/tasks", `{"name":"hello","resources":{"cpu_cores":2,"ram_gb":0.5},"inputs":[{"path":"/in/data.txt","content":"x y"}],"executors":[{"image":"alpine:3.20","command":["wc","-w","/in/data.txt"],"env":{"A":"1"}}]}`)
	if code != 200 || created["id"] == "" {
		t.Fatal("create", code, created)
	}
	id := created["id"].(string)
	if code, task := do("GET", "/tasks/"+id+"?view=FULL", ""); code != 200 || task["state"] != "QUEUED" || task["executors"].([]any)[0].(map[string]any)["image"] != "alpine:3.20" {
		t.Fatal("get", code, task)
	}
	if code, list := do("GET", "/tasks?name_prefix=hel", ""); code != 200 || len(list["tasks"].([]any)) != 1 {
		t.Fatal("list", code, list)
	}
	if code, _ := do("POST", "/tasks", `{"executors":[{"image":"alpine","command":["true"]}],"outputs":[{"path":"/out","url":"s3://x"}]}`); code != 400 {
		t.Fatal("outputs must be refused", code)
	}
	if code, _ := do("POST", "/tasks/"+id+":cancel", ""); code != 200 {
		t.Fatal("cancel", code)
	}
	if _, task := do("GET", "/tasks/"+id, ""); task["state"] != "CANCELED" {
		t.Fatal("state after cancel", task)
	}
	req, _ := http.NewRequest("GET", s.URL+"/ga4gh/tes/v1/tasks", nil)
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != 401 {
		t.Fatal("TES without a key", resp.StatusCode)
	}
}

func TestCloudEventsNotification(t *testing.T) {
	got := make(chan cloudEvent, 1)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ev cloudEvent
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &ev)
		if r.Header.Get("Content-Type") == "application/cloudevents+json; charset=utf-8" {
			got <- ev
		}
	}))
	defer hook.Close()
	q, _ := newQueue(t)
	q.Lock()
	q.Jobs = append(q.Jobs, Job{Task: Task{Name: "x", Notify: hook.URL}, ID: "J1", State: "done", Result: Result{Output: "42"}})
	q.sendNotifications()
	q.sendNotifications() // only once
	q.Unlock()
	select {
	case ev := <-got:
		if ev.SpecVersion != "1.0" || ev.Type != "org.orbita.task.done" || ev.Subject != "J1" {
			t.Fatal(ev)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no notification")
	}
	select {
	case <-got:
		t.Fatal("notified twice")
	case <-time.After(300 * time.Millisecond):
	}
}

// TestImageTask runs a real container. It needs Docker and
// ORBITA_DOCKER_TEST=1.
func TestImageTask(t *testing.T) {
	if os.Getenv("ORBITA_DOCKER_TEST") != "1" || exec.Command("docker", "version").Run() != nil {
		t.Skip("set ORBITA_DOCKER_TEST=1 with Docker available")
	}
	j := Job{ID: "IMG1", Task: Task{Kind: "image", Image: "busybox:1.36", Args: []string{"sh", "-c", "cat /in/a.txt; echo $GREETING; wc -w"}, Resources: Resources{1, 128}, Timeout: 120,
		Env: map[string]string{"GREETING": "hello"}, Files: []TaskFile{{Path: "/in/a.txt", Content: "from file"}}, Input: "one two three"}}
	var out bytes.Buffer
	if err := runImage(context.Background(), j, strings.NewReader(j.Input), &out, Node{Name: "t"}); err != nil {
		t.Fatal(err, out.String())
	}
	if s := out.String(); !strings.Contains(s, "from file") || !strings.Contains(s, "hello") || !strings.Contains(s, "3") {
		t.Fatal(s)
	}
}
