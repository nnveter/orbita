package main

import (
	"context"
	"math"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestPlacement(t *testing.T) {
	file := filepath.Join(t.TempDir(), "jobs.json")
	q, err := openQueue(file)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	var j Job
	task := Task{Resources: Resources{2, 512}, Steps: 10000}
	if call(s.URL, "submit", "worker", task, &j) == nil {
		t.Fatal("worker submitted a job")
	}
	if call(s.URL, "status", "worker", nil, &j) == nil {
		t.Fatal("worker got admin access")
	}
	for i := 0; i < 3; i++ {
		if err := call(s.URL, "submit", "admin", task, &j); err != nil {
			t.Fatal(err)
		}
	}
	a := Poll{Node: Node{Resources: Resources{6, 1024}, Name: "a", OS: "windows", Session: "aaaaaaaaaaaaaaaa"}}
	b := Poll{Node: Node{Resources: Resources{1, 1024}, Name: "b", OS: "linux", Session: "bbbbbbbbbbbbbbbb"}}
	poll := func(p Poll, n int) []Job {
		t.Helper()
		var jobs []Job
		if err := call(s.URL, "poll", "worker", p, &jobs); err != nil || len(jobs) != n {
			t.Fatalf("%v %v", jobs, err)
		}
		return jobs
	}
	jobs := poll(a, 2)
	poll(a, 2)
	poll(b, 0)
	b.Name, b.Session, b.CPU = "c", "cccccccccccccccc", 2
	b.Results = map[string]Result{jobs[0].ID: {Pi: 3.14}}
	poll(b, 1)
	poll(a, 2)
	pi := integrate(context.Background(), task)
	if math.Abs(pi-math.Pi) > 1e-8 {
		t.Fatal(pi)
	}
	a.Results = map[string]Result{jobs[0].ID: {Pi: pi}}
	poll(a, 1)
	reloaded, err := openQueue(file)
	if err != nil || len(reloaded.Jobs) != 3 || reloaded.Jobs[0].Pi != pi || reloaded.Jobs[0].Worker != "a" {
		t.Fatal("queue persistence failed", err)
	}
}
func TestExpiry(t *testing.T) {
	q, err := openQueue(filepath.Join(t.TempDir(), "jobs.json"))
	if err != nil {
		t.Fatal(err)
	}
	q.Jobs = []Job{{ID: "job", State: "pending", Task: Task{Resources: Resources{1, 128}, Steps: 100, Target: "pc"}}}
	now := time.Now()
	p := Poll{Node: Node{Resources: Resources{1, 128}, Name: "laptop", OS: "linux", Session: "one"}}
	if j, _ := q.poll(p, now, "k"); len(j) != 0 {
		t.Fatal("wrong target")
	}
	p.Name = "pc"
	p.Session = "pc1"
	q.poll(p, now, "k")
	p.Session = "two"
	if j, _ := q.poll(p, now, "k"); len(j) != 0 {
		t.Fatal("duplicate assignment")
	}
	now = now.Add(leaseTTL)
	q.expire(now)
	if j, _ := q.poll(p, now, "k"); len(j) != 1 {
		t.Fatal("not requeued")
	}
}
