package main

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeviceLifecycleAndWASI(t *testing.T) {
	file := filepath.Join(t.TempDir(), "jobs.json")
	q, e := openQueue(file)
	if e != nil {
		t.Fatal(e)
	}
	server := httptest.NewServer(q.api("owner", ""))
	defer server.Close()
	n := Node{Name: "laptop", OS: "windows", Session: "abcdefgh01234567", Resources: Resources{2, 512}}
	var keys struct{ Token string }
	do := func(action, id string, out any) {
		t.Helper()
		if e := call(server.URL, "action", "owner", request{Action: action, Task: Task{Name: n.Name}, ID: id}, out); e != nil {
			t.Fatal(e)
		}
	}
	do("issue", "", &keys)
	if len(keys.Token) < 32 {
		t.Fatal("missing device token")
	}
	var ok bool
	do("pause", "", &ok)
	mod, e := os.ReadFile("examples/sum.wasm")
	if e != nil {
		t.Fatal(e)
	}
	task := request{Task: Task{Resources: Resources{1, 256}, Kind: "wasm", Timeout: 120}, Binary: mod, Batch: []string{"2 3", "4 5"}}
	var job Job
	if e := call(server.URL, "submit", "owner", task, &job); e != nil {
		t.Fatal(e)
	}
	var jobs []Job
	poll := func(want int, results map[string]Result) {
		t.Helper()
		if e := call(server.URL, "poll", keys.Token, Poll{Node: n, Results: results}, &jobs); e != nil || len(jobs) != want {
			t.Fatalf("jobs=%d want %d err=%v", len(jobs), want, e)
		}
	}
	poll(0, nil)
	imposter := n
	imposter.Name = "other"
	if call(server.URL, "poll", keys.Token, Poll{Node: imposter}, &jobs) == nil {
		t.Fatal("key not tied to name")
	}
	do("resume", "", &ok)
	poll(2, nil)
	r := execute(context.Background(), jobs[0], nil, server.URL, keys.Token, n)
	if r.Error != "" || strings.TrimSpace(r.Output) != "sum = 5" {
		t.Fatal(r)
	}
	id := jobs[0].ID
	cancelled := jobs[1].ID
	do("cancel", cancelled, &ok)
	poll(0, map[string]Result{id: r, cancelled: r})
	do("detail", cancelled, &job)
	if job.State != "cancelled" {
		t.Fatal("stale result accepted")
	}
	do("repeat", id, &ok)
	poll(1, nil)
	do("revoke", "", &ok)
	if call(server.URL, "poll", keys.Token, Poll{Node: n}, &jobs) == nil {
		t.Fatal("revoked key accepted")
	}
	do("delete", cancelled, &ok)
	db, e := openQueue(file)
	if e != nil || len(db.Jobs) != 2 || len(db.Keys) != 0 || db.Jobs[0].Output != r.Output {
		t.Fatal("durability", e)
	}
}
func TestProgramAndGPUMatching(t *testing.T) {
	q, e := openQueue(filepath.Join(t.TempDir(), "jobs.json"))
	if e != nil {
		t.Fatal(e)
	}
	srv := httptest.NewServer(q.api("admin", "agent"))
	defer srv.Close()
	job := Task{Resources: Resources{1, 128}, Profile: "cuda", Kind: "local", GPU: true}
	var reply Job
	for range 2 {
		if e = call(srv.URL, "submit", "admin", job, &reply); e != nil {
			t.Fatal(e)
		}
	}
	p := Poll{Node: Node{Name: "node", Session: "1111111111111111", Resources: Resources{4, 1024}}}
	check := func(count int) {
		t.Helper()
		var jobs []Job
		if err := call(srv.URL, "poll", "agent", p, &jobs); err != nil || len(jobs) != count {
			t.Fatal(err, jobs)
		}
	}
	check(0)
	p.Profiles = []string{"cuda"}
	check(0)
	p.GPU = "NVIDIA"
	check(1)
	check(1)
}
