package main

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func computeUser(q *queue, id, key string, quota Quota) {
	q.Tenants = append(q.Tenants, Tenant{ID: id, Name: "user " + id, Key: digest([]byte(key)), Quota: quota})
}

var computeQuota = Quota{Access: []string{accessCompute}, CPU: 2, MiB: 1024, DiskMiB: 0, Tasks: 3, CPUHours: 10}

func TestUserTaskRights(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	computeUser(q, "u1", "key-one", computeQuota)
	u := q.tenant("u1")
	pi := func(cpu, mib int) request {
		return request{Task: Task{Kind: "pi", Resources: Resources{cpu, mib}, Steps: 1000}, Plan: Plan{Mode: "single"}}
	}
	a := pi(1, 256)
	if err := q.checkTask(u, &a, now); err != nil || a.Owner != "u1" || !a.Shared {
		t.Fatal("a small task is the user's and runs on shared devices", err, a.Owner, a.Shared)
	}
	for name, r := range map[string]request{
		"over the pool":  pi(4, 256),
		"too much disk":  {Task: Task{Kind: "pi", Resources: Resources{1, 256}, Steps: 1000, DiskMiB: 10}, Plan: Plan{Mode: "single"}},
		"own program":    {Task: Task{Kind: "wasm", Resources: Resources{1, 256}}},
		"gpu":            {Task: Task{Kind: "local", Profile: "x", Resources: Resources{1, 256}, GPU: true}},
		"build":          {Task: Task{Kind: "build", Resources: Resources{1, 256}}},
		"private device": {Task: Task{Kind: "pi", Resources: Resources{1, 256}, Steps: 1000, Target: "private"}},
	} {
		if q.checkTask(u, &r, now) == nil {
			t.Error(name, "accepted")
		}
	}
	hostingOnly := Tenant{ID: "h", Quota: Quota{Access: []string{accessHosting}, CPU: Unlimited, MiB: Unlimited}}
	b := pi(1, 256)
	if q.checkTask(&hostingOnly, &b, now) == nil {
		t.Fatal("a hosting user computed")
	}
	// The queue limit counts tasks waiting or running.
	for range 3 {
		q.Jobs = append(q.Jobs, Job{Task: Task{Kind: "pi", Resources: Resources{1, 256}, Steps: 1000, Owner: "u1", Shared: true}, ID: randID(), State: "pending"})
	}
	c := pi(1, 256)
	if err := q.checkTask(u, &c, now); err == nil || !strings.Contains(err.Error(), "очереди") {
		t.Fatal("the queue limit", err)
	}
	// CPU-hours: six finished hours of 2 CPU exceed the limit of 10.
	q.Jobs = []Job{{Task: Task{Resources: Resources{2, 256}, Owner: "u1"}, ID: randID(), State: "done", Finished: now.Unix(), Result: Result{DurationMS: 6 * 3600_000}}}
	if err := q.checkTask(u, &c, now); err == nil || !strings.Contains(err.Error(), "CPU-час") {
		t.Fatal("the CPU-hours limit", err)
	}
}

func randID() string {
	return strings.ToUpper(digest([]byte(time.Now().String() + string(rune(len(time.Now().String())))))[:26])
}

func TestUserTasksStayInThePool(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	computeUser(q, "u1", "key-one", computeQuota)
	for i := range 3 {
		q.Jobs = append(q.Jobs, Job{Task: Task{Kind: "pi", Resources: Resources{1, 256}, Steps: 1000, Owner: "u1", Shared: true}, ID: "JOB" + string(rune('A'+i)), State: "pending"})
	}
	q.Jobs = append(q.Jobs, Job{Task: Task{Kind: "pi", Resources: Resources{1, 256}, Steps: 1000}, ID: "ADMINJOB", State: "pending"})
	private := Node{Resources: Resources{8, 8192}, Name: "private", OS: "linux", Session: "private-session-0"}
	got, _ := q.poll(Poll{Node: private}, now, "k")
	if len(got) != 1 || got[0].ID != "ADMINJOB" {
		t.Fatal("a private device runs only the administrator's work", got)
	}
	q.Shared["open"] = true
	open := Node{Resources: Resources{8, 8192}, Name: "open", OS: "linux", Session: "open-session-000"}
	got, _ = q.poll(Poll{Node: open}, now, "k")
	if len(got) != 2 {
		t.Fatal("the user's pool of 2 CPU allows two tasks at once", len(got))
	}
	u := q.account(q.tenant("u1"), q.computeUsage(now), now)
	if u.PoolCPU != 2 || u.Running != 2 || u.Tasks != 3 {
		t.Fatal("usage", u)
	}
	// A suspended user starts nothing more.
	q.Tenants[0].Suspended = true
	q.leases = map[string]lease{}
	got, _ = q.poll(Poll{Node: open}, now, "k")
	for _, j := range got {
		if j.Owner != "" {
			t.Fatal("suspended user's work started", j.ID)
		}
	}
}

func TestUsersSeeOnlyTheirTasks(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	q.Lock()
	computeUser(q, "u1", "key-one-0123456789", computeQuota)
	computeUser(q, "u2", "key-two-0123456789", computeQuota)
	q.Shared["open"] = true
	q.Unlock()
	var job Job
	if err := call(s.URL, "submit", "key-one-0123456789", request{Task: Task{Kind: "pi", Resources: Resources{1, 256}, Steps: 1000}, Plan: Plan{Mode: "single"}}, &job); err != nil {
		t.Fatal(err)
	}
	if job.Owner != "u1" {
		t.Fatal("owner", job.Owner)
	}
	var st struct{ Jobs []summary }
	call(s.URL, "status", "key-two-0123456789", nil, &st)
	if len(st.Jobs) != 0 {
		t.Fatal("another user's task is visible")
	}
	var ok any
	if call(s.URL, "action", "key-two-0123456789", request{ID: job.ID, Action: "cancel"}, &ok) == nil {
		t.Fatal("another user cancelled the task")
	}
	if call(s.URL, "action", "key-one-0123456789", request{ID: job.ID, Action: "cancel"}, &ok) != nil {
		t.Fatal("the owner cannot cancel")
	}
	call(s.URL, "status", "key-one-0123456789", nil, &st)
	if len(st.Jobs) != 1 {
		t.Fatal("the owner sees the task")
	}
	call(s.URL, "status", "admin", nil, &st)
	if len(st.Jobs) != 1 {
		t.Fatal("the administrator sees every task")
	}
}
