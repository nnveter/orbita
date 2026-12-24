package main

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func pyTask(name string) request {
	return request{Task: Task{Kind: "program", Name: name, File: "main.py", Editor: "py", Resources: Resources{1, 256}}, Binary: []byte("print('привет')\n")}
}

func newMain(t *testing.T) (*queue, string) {
	t.Helper()
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	t.Cleanup(s.Close)
	return q, s.URL
}

func pendingNames(q *queue) []string {
	var out []string
	for _, j := range q.Jobs {
		if j.State == "pending" && j.Parent == "" {
			out = append(out, j.Name+"="+j.Input)
		}
	}
	return out
}

func cancelAll(t *testing.T, q *queue) {
	t.Helper()
	for _, j := range slices.Clone(q.Jobs) {
		if j.State == "pending" && j.Parent == "" {
			if _, err := q.action(request{Action: "cancel", ID: j.ID}, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// Every run of a schedule repeats the whole series of separate tasks.
func TestScheduleRepeatsWholeSeries(t *testing.T) {
	q, url := newMain(t)
	r := pyTask("v")
	r.Mode, r.Batch, r.Cron = "parallel", []string{"A", "B", "C"}, "0 3 * * *"
	var out Submitted
	if err := call(url, "submit", "admin", r, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.SeriesJobs) != 3 || out.Schedule == nil {
		t.Fatalf("series %v, schedule %v", out.SeriesJobs, out.Schedule)
	}
	want := []string{"v #1=A", "v #2=B", "v #3=C"}
	for day := range 2 {
		q.Lock()
		cancelAll(t, q)
		q.Schedules[0].Next = 1
		q.runSchedules(time.Now())
		got := pendingNames(q)
		q.Unlock()
		if !slices.Equal(got, want) {
			t.Fatalf("run %d: %v", day, got)
		}
	}
	// One variant alone.
	q.Lock()
	cancelAll(t, q)
	q.Unlock()
	if err := call(url, "action", "admin", request{Action: "repeat", ID: out.SeriesJobs[1]}, new(any)); err != nil {
		t.Fatal(err)
	}
	q.Lock()
	defer q.Unlock()
	if got := pendingNames(q); !slices.Equal(got, []string{"v #2=B"}) {
		t.Fatal(got)
	}
	// The pattern of the schedule survives the cleaning of the history.
	cancelAll(t, q)
	q.purge()
	for _, id := range q.Schedules[0].jobs() {
		if _, ok := q.find(id); !ok {
			t.Fatal("the pattern of a schedule was deleted")
		}
	}
}

// A task and its schedule are created together or not at all.
func TestSubmitWithScheduleIsAtomic(t *testing.T) {
	q, url := newMain(t)
	r := pyTask("x")
	r.Cron = "61 * * * *"
	if err := call(url, "submit", "admin", r, new(any)); err == nil {
		t.Fatal("a wrong cron was accepted")
	}
	r.Cron, r.Zone = "0 0 30 2 *", ""
	if err := call(url, "submit", "admin", r, new(any)); err == nil {
		t.Fatal("a schedule without runs was accepted")
	}
	r.Cron, r.Zone = "0 3 * * *", "Mars/Base"
	if err := call(url, "submit", "admin", r, new(any)); err == nil {
		t.Fatal("an unknown zone was accepted")
	}
	r.Zone = "Asia/Tokyo"
	q.Lock()
	q.Schedules = make([]Schedule, maxSchedules)
	q.Unlock()
	if err := call(url, "submit", "admin", r, new(any)); err == nil {
		t.Fatal("the limit of schedules was ignored")
	}
	q.Lock()
	q.Schedules = nil
	n := len(q.Jobs)
	file := q.file
	q.file = file + "/no/such/folder" // saving fails
	q.Unlock()
	if err := call(url, "submit", "admin", r, new(any)); err == nil {
		t.Fatal("a failed save was reported as success")
	}
	q.Lock()
	q.file = file
	if n != 0 || len(q.Jobs) != 0 || len(q.Schedules) != 0 {
		t.Fatalf("left behind: %d tasks, %d schedules", len(q.Jobs), len(q.Schedules))
	}
	q.Unlock()
}

// A submission repeated after a broken connection makes nothing new.
func TestSubmitIsIdempotent(t *testing.T) {
	q, url := newMain(t)
	r := pyTask("once")
	r.RequestID, r.Cron = "form-1", "0 3 * * *"
	var a, b Submitted
	if err := call(url, "submit", "admin", r, &a); err != nil {
		t.Fatal(err)
	}
	if err := call(url, "submit", "admin", r, &b); err != nil {
		t.Fatal(err)
	}
	if a.ID != b.ID || !b.Repeated || b.Schedule == nil || len(q.Jobs) != 1 || len(q.Schedules) != 1 {
		t.Fatalf("%s %s, %d tasks, %d schedules", a.ID, b.ID, len(q.Jobs), len(q.Schedules))
	}
	r.Name = "another"
	if err := call(url, "submit", "admin", r, new(any)); err == nil {
		t.Fatal("the key was reused for another task")
	}
	// It is remembered across a restart.
	q2, err := openQueue(q.file)
	if err != nil {
		t.Fatal(err)
	}
	if len(q2.Requests) != 1 || len(q2.Schedules) != 1 {
		t.Fatal("requests were not saved")
	}
}

func TestScheduleOnlyLater(t *testing.T) {
	q, url := newMain(t)
	r := pyTask("later")
	r.Mode, r.Batch, r.Cron, r.Later = "parallel", []string{"A", "B"}, "0 3 * * *", true
	var out Submitted
	if err := call(url, "submit", "admin", r, &out); err != nil {
		t.Fatal(err)
	}
	var st struct{ Jobs []Job }
	call(url, "status", "admin", nil, &st)
	if len(st.Jobs) != 0 {
		t.Fatal("the first run did not wait", st.Jobs)
	}
	q.Lock()
	q.Schedules[0].Next = 1
	q.runSchedules(time.Now())
	n := len(pendingNames(q))
	cancelAll(t, q)
	q.Unlock()
	if n != 2 {
		t.Fatal("runs:", n)
	}
	if err := call(url, "action", "admin", request{Action: "schedule-delete", ID: out.Schedule.ID}, new(any)); err != nil {
		t.Fatal(err)
	}
	q.Lock()
	defer q.Unlock()
	for _, j := range q.Jobs {
		if j.State == stateTemplate {
			t.Fatal("a pattern outlived its schedule")
		}
	}
}

func TestScheduleOverlap(t *testing.T) {
	for policy, want := range map[string]int{"": 3, "skip": 1, "queue": 1, "replace": 1} {
		q, url := newMain(t)
		r := pyTask("slow")
		r.Cron, r.Overlap = "* * * * *", policy
		if err := call(url, "submit", "admin", r, new(any)); err != nil {
			t.Fatal(err)
		}
		q.Lock()
		first := q.Jobs[0].ID
		for range 2 {
			q.Schedules[0].Next = 1
			q.runSchedules(time.Now())
		}
		if got := len(pendingNames(q)); got != want {
			t.Errorf("%q: %d runs at once, want %d", policy, got, want)
		}
		j, _ := q.find(first)
		if policy == "replace" && j.State != "cancelled" {
			t.Error("the previous run goes on")
		}
		if policy == "queue" {
			cancelAll(t, q)
			q.runSchedules(time.Now())
			if len(pendingNames(q)) != 1 || q.Schedules[0].Waiting {
				t.Error("the queued run did not start")
			}
		}
		q.Unlock()
	}
}

func TestScheduleZone(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	next, err := nextRuns("0 3 * * *", "Asia/Tokyo", now, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := time.Unix(next[0], 0).UTC(); !got.Equal(time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)) || next[1]-next[0] != 86400 {
		t.Fatal(got)
	}
}

// The text of the editor comes back; whoever may only look does not get it.
func TestTaskSource(t *testing.T) {
	q, url := newMain(t)
	var j Job
	src := pyTask("src")
	src.Binary = []byte("print('src')\n")
	if err := call(url, "submit", "admin", src, &j); err != nil {
		t.Fatal(err)
	}
	var s taskSource
	if err := call(url, "action", "admin", request{Action: "source", ID: j.ID}, &s); err != nil {
		t.Fatal(err)
	}
	if s.Text != "print('src')\n" || s.Editor != "py" {
		t.Fatalf("%+v", s)
	}
	zip := pyTask("zip")
	zip.File, zip.Editor, zip.Command, zip.Binary = "app.zip", "", "python main.py", []byte("PK\x03\x04")
	call(url, "submit", "admin", zip, &j)
	if err := call(url, "action", "admin", request{Action: "source", ID: j.ID}, &s); err != nil || !s.Binary {
		t.Fatal(err, s)
	}
	key := strings.Repeat("v", 40)
	q.Lock()
	db := q.database
	db.Roles = []Role{{ID: "r", Name: "Наблюдатель", Perms: []string{permTasksView}}}
	db.Tenants = []Tenant{{ID: "t", Name: "Viewer", Key: digest([]byte(key)), Roles: []string{"r"}, Quota: Quota{Access: []string{accessNone}}}}
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	q.Unlock()
	if err := call(url, "action", key, request{Action: "source", ID: j.ID}, &s); err == nil {
		t.Fatal("a viewer got the code")
	}
	var d Job
	if err := call(url, "action", key, request{Action: "detail", ID: j.ID}, &d); err != nil || d.Command != "" {
		t.Fatal("the command is shown to a viewer", err)
	}
}

func TestManyDependencies(t *testing.T) {
	q, url := newMain(t)
	var ids []string
	for range 20 {
		var j Job
		if err := call(url, "submit", "admin", pyTask("dep"), &j); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, j.ID)
	}
	r := pyTask("after")
	r.After, r.InputFrom = ids[1:], ids[0]
	var j Job
	if err := call(url, "submit", "admin", r, &j); err != nil {
		t.Fatal(err)
	}
	if len(j.After) != 20 || j.InputFrom != ids[0] {
		t.Fatal("dependencies were lost", len(j.After))
	}
	r.After, r.InputFrom = append(ids[:1:1], "GONE"), ""
	var p taskPlan
	if err := call(url, "plan", "admin", r, &p); err != nil || p.State != "invalid" || p.Errors[0].Field != "After" {
		t.Fatalf("%v %+v", err, p)
	}
	q.Lock()
	defer q.Unlock()
	i := q.position(ids[3])
	q.Jobs[i].State = "done"
	if q.removable(ids[3]) == nil {
		t.Fatal("a dependency of a waiting task can be deleted")
	}
}

// The plan and the scheduler follow the same rules, and a plan stores nothing.
func TestPlan(t *testing.T) {
	q, url := newMain(t)
	now := time.Now()
	set := func(n Node) { q.nodes[n.Session] = presence{Node: n, Seen: now} }
	small, code, busy := node("small", 1), node("code", 4), node("busy", 2)
	small.MiB = 128
	code.Code, busy.Code, small.Code = true, true, true
	code.DiskMiB, code.FreeDiskMiB, busy.DiskMiB, busy.FreeDiskMiB = 10000, 5000, 10000, 10000
	q.Lock()
	set(small)
	set(code)
	set(busy)
	set(node("nocode", 8))
	db := q.database
	db.Jobs = []Job{{ID: "run", State: "pending", Task: Task{Kind: "pi", Steps: 10, Resources: Resources{2, 256}}}}
	q.save(db)
	q.leases["run"] = lease{Owner: busy.Session, Until: now.Add(time.Hour), Started: now}
	q.Unlock()
	plan := func(r request) taskPlan {
		t.Helper()
		var p taskPlan
		if err := call(url, "plan", "admin", r, &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	by := func(p taskPlan, name string) devicePlan {
		return p.Devices[slices.IndexFunc(p.Devices, func(d devicePlan) bool { return d.Name == name })]
	}
	r := pyTask("p")
	r.Binary, r.HasBinary, r.DiskMiB = nil, true, 2000
	r.Mode, r.Batch = "distributed", []string{"1", "2", "3", "4", "5"}
	r.PartMiB, r.CPU, r.MiB = 256, 5, 5*256
	p := plan(r)
	if p.State != "ready" || p.Runs != 5 || p.Start != 2 {
		t.Fatalf("two runs fit on the free disk: %+v", p)
	}
	if by(p, "small").Code != "resources" || by(p, "nocode").Code != "code" || by(p, "busy").Code != "cpu" || by(p, "busy").Max != 2 {
		t.Fatalf("%+v", p.Devices)
	}
	r.Target = "busy"
	if p = plan(r); p.State != "busy" {
		t.Fatal(p.State, p.Text)
	}
	r.Target = "nocode"
	if p = plan(r); p.State != "none" {
		t.Fatal(p.State, p.Text)
	}
	r.Target, r.Cron = "", "0 3 * * *"
	if p = plan(r); len(p.Next) != 5 {
		t.Fatal("no preview of the schedule")
	}
	r.Cron = "x"
	if p = plan(r); p.State != "invalid" || p.Errors[0].Field != "Cron" {
		t.Fatalf("%+v", p)
	}
	q.Lock()
	defer q.Unlock()
	if len(q.Jobs) != 1 || len(q.Schedules) != 0 {
		t.Fatal("a check changed the queue")
	}
}

// Every action with schedules works over HTTP for the administrator and for
// the owner of the task.
func TestScheduleActionsOverHTTP(t *testing.T) {
	q, url := newMain(t)
	q.Lock()
	q.Tenants = append(q.Tenants, Tenant{ID: "u1", Name: "Маша", Key: digest([]byte("user-key-user-key-user-key-user-1")), Quota: Quota{Access: []string{accessCompute}, CPU: 4, MiB: 4096, Tasks: 10, CPUHours: 10}})
	q.Unlock()
	for _, key := range []string{"admin", "user-key-user-key-user-key-user-1"} {
		act := func(a request, out any) {
			t.Helper()
			if err := call(url, "action", key, a, out); err != nil {
				t.Fatalf("%s as %.5s: %v", a.Action, key, err)
			}
		}
		var next struct{ Next []int64 }
		act(request{Action: "schedule-preview", Cron: "0 3 * * *"}, &next)
		if len(next.Next) != 5 {
			t.Error("preview:", next)
		}
		var j Job
		if err := call(url, "submit", key, request{Task: Task{Kind: "pi", Steps: 1000, Resources: Resources{1, 256}}}, &j); err != nil {
			t.Fatal(err)
		}
		var s Schedule
		var ok any
		act(request{Action: "schedule", ID: j.ID, Cron: "0 3 * * *"}, &s)
		act(request{Action: "schedule-update", ID: s.ID, Cron: "0 4 * * *"}, &ok)
		act(request{Action: "schedule-pause", ID: s.ID}, &ok)
		act(request{Action: "schedule-resume", ID: s.ID}, &ok)
		q.Lock()
		jobs := len(q.Jobs)
		q.Unlock()
		act(request{Action: "schedule-run", ID: s.ID}, &ok)
		q.Lock()
		if len(q.Jobs) != jobs+1 || q.Schedules[0].Cron != "0 4 * * *" {
			t.Error("the schedule did not run or change:", len(q.Jobs)-jobs, q.Schedules)
		}
		q.Unlock()
		act(request{Action: "schedule-delete", ID: s.ID}, &ok)
	}
}
