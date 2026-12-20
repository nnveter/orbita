package main

import (
	"bytes"
	"context"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestClusterSplit(t *testing.T) {
	file := filepath.Join(t.TempDir(), "jobs.json")
	q, e := openQueue(file)
	if e != nil {
		t.Fatal(e)
	}
	srv := httptest.NewServer(q.api("a", "w"))
	defer srv.Close()
	a := Node{Name: "small", Session: "aaaaaaaaaaaaaaaa", Resources: Resources{1, 256}}
	b := Node{Name: "big", Session: "bbbbbbbbbbbbbbbb", Resources: Resources{2, 512}}
	poll := func(n Node, rs map[string]Result) []Job {
		t.Helper()
		var tasks []Job
		if e := call(srv.URL, "poll", "w", Poll{Node: n, Results: rs}, &tasks); e != nil {
			t.Fatal(e)
		}
		return tasks
	}
	poll(a, nil)
	poll(b, nil)
	req := request{Task: Task{Kind: "pi", Steps: 123457, Resources: Resources{3, 768}}, Plan: Plan{Mode: "auto", Parts: 7}}
	var root Job
	if e := call(srv.URL, "submit", "a", req, &root); e != nil || root.Plan == nil {
		t.Fatal(e, root)
	}
	detail := func() GroupView {
		var v GroupView
		if e := call(srv.URL, "action", "a", request{Action: "detail", ID: root.ID}, &v); e != nil {
			t.Fatal(e)
		}
		return v
	}
	done := func(n Node, tasks []Job) map[string]Result {
		r := map[string]Result{}
		for _, j := range tasks {
			if j.Parent != root.ID || j.Kind != "wasm" {
				t.Fatal("wrong job", j)
			}
			x := execute(context.Background(), j, nil, srv.URL, "w", n)
			if x.Error != "" {
				t.Fatal(x)
			}
			r[j.ID] = x
		}
		return r
	}
	left, right := poll(a, nil), poll(b, nil)
	if len(left) != 1 || len(right) != 2 || detail().Running != 3 {
		t.Fatal(detail())
	}
	for i := 0; i < 5; i++ {
		right = poll(b, done(b, right))
		left = poll(a, done(a, left))
		if len(right)+len(left) == 0 {
			break
		}
	}
	v := detail()
	if v.Completed != 7 || v.State != "done" || len(v.Workers) != 2 || math.Abs(v.Pi-math.Pi) > 1e-10 {
		t.Fatal(v)
	}
	var st struct{ Jobs []Job }
	if e := call(srv.URL, "status", "a", nil, &st); e != nil || len(st.Jobs) != 1 {
		t.Fatal(st, e)
	}
	var repeat Job
	if e := call(srv.URL, "action", "a", request{Action: "repeat", ID: v.ID}, &repeat); e != nil || repeat.ID == v.ID {
		t.Fatal(e)
	}
	var ok bool
	for _, action := range []string{"cancel", "delete"} {
		if e := call(srv.URL, "action", "a", request{Action: action, ID: repeat.ID}, &ok); e != nil {
			t.Fatal(e)
		}
	}
	db, e := openQueue(file)
	if e != nil || len(db.Jobs) != 8 || db.Jobs[0].State != "done" {
		t.Fatal("snapshot", e)
	}
}
func TestResumeParts(t *testing.T) {
	file := filepath.Join(t.TempDir(), "queue.json")
	q, _ := openQueue(file)
	now := time.Now()
	a := Poll{Node: Node{Name: "a", Session: "one", Profiles: []string{"test"}, Resources: Resources{3, 1024}}}
	b := a
	b.Name = "b"
	b.Session = "two"
	q.poll(a, now, "a")
	q.poll(b, now, "b")
	r := request{Task: Task{Kind: "local", Profile: "test", Resources: Resources{3, 512}, Timeout: 60}, Plan: Plan{Mode: "distributed", Merge: "lines"}, Batch: []string{"x", "y", "z"}}
	root, e := q.submitGroup(r, now)
	if e != nil {
		t.Fatal(e)
	}
	first, _ := q.poll(a, now, "a")
	second, _ := q.poll(b, now, "b")
	if len(first) != 1 || len(second) != 1 {
		t.Fatal(first, second)
	}
	b.Results = map[string]Result{second[0].ID: {Output: "second"}}
	q.poll(b, now, "b")
	now = now.Add(leaseTTL)
	q.expire(now)
	b.Results = nil
	again, _ := q.poll(b, now, "b")
	if len(again) != 2 || again[0].ID != first[0].ID {
		t.Fatal(again)
	}
	a.Results = map[string]Result{first[0].ID: {Output: "obsolete"}}
	q.poll(a, now, "a")
	q, e = openQueue(file)
	if e != nil {
		t.Fatal(e)
	}
	again, _ = q.poll(b, now, "b")
	if len(again) != 2 {
		t.Fatal(again)
	}
	b.Results = map[string]Result{again[0].ID: {Output: "first"}, again[1].ID: {Output: "third"}}
	q.poll(b, now, "b")
	if q.Jobs[0].Output != "first\nsecond\nthird" || q.Jobs[0].ID != root.ID {
		t.Fatal(q.Jobs)
	}
}
func TestMapModule(t *testing.T) {
	b, e := os.ReadFile("kernels/map.wasm")
	if e != nil {
		t.Fatal(e)
	}
	var buf bytes.Buffer
	task := Task{Resources: Resources{1, 128}, Input: "x x * c3 + ; -12 0 3"}
	if e = wasm(context.Background(), b, task, &buf); e != nil || strings.TrimSpace(buf.String()) != "147\n3\n12" {
		t.Fatal(e, buf.String())
	}
	task.Input = "x x * ; 99999999999"
	if wasm(context.Background(), b, task, &buf) == nil {
		t.Fatal("overflow was not rejected")
	}
}
func TestFailedGroupAndBudget(t *testing.T) {
	q, _ := openQueue(filepath.Join(t.TempDir(), "jobs.json"))
	now := time.Now()
	n := Poll{Node: Node{Name: "agent", Session: "s", Profiles: []string{"calc"}, Resources: Resources{8, 4096}}}
	a := request{Plan: Plan{Mode: "distributed", Merge: "sum", PartMiB: 256}, Task: Task{Kind: "local", Profile: "calc", Resources: Resources{4, 512}, Timeout: 60}, Batch: []string{"1", "2", "3"}}
	_, e := q.submitGroup(a, now)
	if e != nil {
		t.Fatal(e)
	}
	jobs, _ := q.poll(n, now, "k")
	if len(jobs) != 2 {
		t.Fatal(jobs)
	}
	n.Results = map[string]Result{jobs[0].ID: {Error: "expected error"}}
	jobs, e = q.poll(n, now, "k")
	if e != nil || len(jobs) != 0 || q.Jobs[0].State != "failed" || q.Jobs[3].State != "cancelled" {
		t.Fatal(e, q.Jobs)
	}
	a.Batch = nil
	a.Input = "a single program"
	if _, e = q.submitGroup(a, now); e == nil {
		t.Fatal("unsplittable task accepted")
	}
}
