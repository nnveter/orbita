package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Counts are bounded by the queue, the processors and the memory, not by
// numbers of their own.
func TestCountsHaveNoLimits(t *testing.T) {
	q, url := newMain(t)
	launch := func(text string) (started, error) {
		var s started
		err := work(url, "admin", workRequest{Action: "launch", Text: text}, &s)
		return s, err
	}
	s, err := launch("orbita: 1\nname: many\ntask:\n  program: {code: 'print(1)'}\n  input: {range: {from: 1, to: 5000}}\n  resources: {memory_mib: 128}\n")
	if err != nil || s.Job.Plan == nil || s.Job.Plan.Parts != 5000 {
		t.Fatal(err, s)
	}
	// A large device takes as many as it has processors.
	n := node("big", 100)
	n.MiB, n.Code, n.Level, n.ReadsBlobs = 1<<20, true, agentLevel, true
	var jobs []Job
	if err := call(url, "poll", "worker", Poll{Node: n}, &jobs); err != nil || len(jobs) != 100 {
		t.Fatal(err, len(jobs))
	}
	if _, err := launch("orbita: 1\nname: apart\ntask:\n  program: {code: 'print(1)'}\n  input: {range: {from: 1, to: 700}}\n  distribute: {mode: separate}\n  resources: {memory_mib: 128}\n"); err != nil {
		t.Fatal(err)
	}
	// The queue is the only bound, and a huge number is refused at once.
	at := time.Now()
	if _, err := launch("orbita: 1\nname: x\ntask:\n  program: {code: 'print(1)'}\n  input: {range: {from: 1, to: 1000000000}}\n"); err == nil || !strings.Contains(err.Error(), "предел очереди") || time.Since(at) > 2*time.Second {
		t.Fatal(err, time.Since(at))
	}
	q.Lock()
	_, err = q.submit(request{Task: Task{Kind: "pi", Steps: 1 << 60, Resources: Resources{4, 1024}}, Plan: Plan{Mode: "distributed", Parts: 1 << 62, PartMiB: 128}}, time.Now())
	q.Unlock()
	if err == nil {
		t.Fatal("more parts than the queue holds")
	}
	// A long chain with every stage after the one before.
	var b strings.Builder
	b.WriteString("orbita: 1\nname: long\nstages:\n")
	for i := range 400 {
		fmt.Fprintf(&b, "  - id: s%d\n", i)
		if i > 0 {
			fmt.Fprintf(&b, "    after: [s%d]\n", i-1)
		}
		b.WriteString("    task: {program: {code: 'print(1)'}, resources: {memory_mib: 128, timeout: 31536000}, control: {retries: 50}}\n")
	}
	at = time.Now()
	if _, err := launch(b.String()); err != nil || time.Since(at) > 5*time.Second {
		t.Fatal(err, time.Since(at))
	}
}

// One answer to a device stays readable for it, whatever the tasks carry.
func TestAssignmentsBySize(t *testing.T) {
	q, url := newMain(t)
	q.Lock()
	db := q.database
	for i := range 60 {
		db.Jobs = append(db.Jobs, Job{Task: Task{Kind: "program", Name: "x", Module: digest([]byte("x")), File: "m.py", Input: strings.Repeat("я", 200<<10), Resources: Resources{1, 128}, Timeout: 60}, ID: fmt.Sprint("J", i), State: "pending", Created: 1})
	}
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	q.Unlock()
	n := node("big", 64)
	n.MiB, n.Code, n.Level = 1<<20, true, agentLevel
	var active []string
	for range 10 {
		var jobs []Job
		if err := call(url, "poll", "worker", Poll{Node: n, Active: active}, &jobs); err != nil {
			t.Fatal(err)
		}
		if len(jobs) == 60 {
			return
		}
		if len(jobs) <= len(active) {
			t.Fatal("nothing new came", len(jobs))
		}
		active = nil
		for _, j := range jobs {
			active = append(active, j.ID)
		}
	}
	t.Fatal("not all tasks were given out")
}

func TestResultsBySize(t *testing.T) {
	all := map[string]Result{}
	for i := range 100 {
		all[fmt.Sprint("r", i)] = Result{Output: strings.Repeat("x", 60<<10)}
	}
	seen := 0
	for len(all) > 0 {
		batch, rest := splitResults(all, 1<<20)
		if len(batch) == 0 || len(batch)+len(rest) != len(all) || len(batch) > 18 {
			t.Fatal(len(batch), len(rest), len(all))
		}
		for id := range batch {
			delete(all, id)
			seen++
		}
	}
	if seen != 100 {
		t.Fatal(seen)
	}
	if batch, _ := splitResults(map[string]Result{"big": {Output: strings.Repeat("x", 100)}}, 10); len(batch) != 1 {
		t.Fatal("one result always goes")
	}
}

// Files of results are rows; those inside a task of an earlier Main move.
func TestPostgresOutputs(t *testing.T) {
	dsn, file := postgresTestURL(t), filepath.Join(t.TempDir(), "jobs.json")
	q, err := openQueueWithDatabase(file, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { q.pg.close() }()
	out := func(i int) OutputFile {
		return OutputFile{Name: fmt.Sprint("f", i), File: fmt.Sprint("F", i), Size: int64(i), Part: i}
	}
	change := func(f func(*Job)) {
		t.Helper()
		q.Lock()
		defer q.Unlock()
		db := q.database
		db.Jobs = append([]Job(nil), q.Jobs...)
		if len(db.Jobs) == 0 {
			db.Jobs = []Job{{ID: "A", State: "done"}, {ID: "B", State: "done"}}
		}
		f(&db.Jobs[0])
		if err := q.save(db); err != nil {
			t.Fatal(err)
		}
	}
	reopen := func(want ...int) {
		t.Helper()
		q.pg.close()
		if q, err = openQueueWithDatabase(file, dsn); err != nil {
			t.Fatal(err)
		}
		got := q.Jobs[0].Outputs
		if len(got) != len(want) {
			t.Fatal(got, want)
		}
		for i, n := range want {
			if got[i] != out(n) {
				t.Fatal(got, want)
			}
		}
	}
	change(func(j *Job) { j.Outputs = []OutputFile{out(1), out(2)} })
	change(func(j *Job) { j.Outputs = append(j.Outputs[:2:2], out(3)) })
	reopen(1, 2, 3)
	change(func(j *Job) { j.Outputs = []OutputFile{out(1), out(3)}; j.Name = "renamed" })
	reopen(1, 3)
	// As an earlier Main left it.
	written(q)
	if _, err := q.pg.conn.Exec(t.Context(), `UPDATE orbita_jobs SET payload=convert_to('{"ID":"A","State":"done","Outputs":[{"Name":"f1","File":"F1","Size":1,"Part":1},{"Name":"f7","File":"F7","Size":7,"Part":7}]}','UTF8') WHERE id='A'`); err != nil {
		t.Fatal(err)
	}
	reopen(1, 3, 7)
	reopen(1, 3, 7)
	change(func(j *Job) { j.Outputs = nil })
	reopen()
	change(func(j *Job) { j.Outputs = []OutputFile{out(5)} })
	q.Lock()
	db := q.database
	db.Jobs = append([]Job(nil), q.Jobs[1:]...)
	err = q.save(db)
	q.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	left := -1
	written(q)
	if err := q.pg.conn.QueryRow(t.Context(), "SELECT count(*) FROM orbita_outputs").Scan(&left); err != nil || left != 0 {
		t.Fatal("rows of a deleted task stay", left, err)
	}
}
