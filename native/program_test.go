package main

import (
	"archive/zip"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, body := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(body))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSplitCommandAndNames(t *testing.T) {
	got, err := splitCommand(`python "my app.py" --n 3`)
	if err != nil || !slices.Equal(got, []string{"python", "my app.py", "--n", "3"}) {
		t.Fatal(got, err)
	}
	if _, err := splitCommand(`python "oops`); err == nil {
		t.Fatal("unclosed quote accepted")
	}
	if cleanFile(`..\..\evil/../run me.py`) != "runme.py" || cleanFile("...") != "program" {
		t.Fatal(cleanFile(`..\..\evil/../run me.py`), cleanFile("..."))
	}
	a := &amount{}
	if a.Set("max") != nil || a.resolve(23) != 23 || a.Set("4") != nil || a.resolve(23) != 4 {
		t.Fatal("amount flag")
	}
}

func TestZipCannotEscape(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"../escape.txt", "a/../../escape.txt"} {
		if err := extract(onDisk(t, zipOf(t, map[string]string{name: "x"})), filepath.Join(dir, "p"), 100); err == nil {
			t.Fatal("zip slip accepted:", name)
		}
	}
	if err := extract(onDisk(t, zipOf(t, map[string]string{"src/main.py": "print(1)"})), filepath.Join(dir, "ok"), 100); err != nil {
		t.Fatal(err)
	}
}

func TestAgentDownloadNeedsKey(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", ""))
	defer s.Close()
	var keys map[string]string
	if err := call(s.URL, "action", "admin", request{Action: "issue", Task: Task{Name: "pc"}}, &keys); err != nil {
		t.Fatal(err)
	}
	get := func(key string) int {
		req, _ := http.NewRequest("GET", s.URL+"/agent/windows-amd64", nil)
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	if get("") != 401 || get(strings.Repeat("x", 40)) != 401 {
		t.Fatal("agent download must require a key")
	}
	// With a valid device key the request passes auth: 200 or 404 when no binary is bundled.
	if code := get(keys["Token"]); code != 200 && code != 404 {
		t.Fatal("device key rejected", code)
	}
}

func TestUploadedProjectRunsInParts(t *testing.T) {
	py := python()
	if _, err := exec.LookPath(py); err != nil {
		t.Skip("python is not installed")
	}
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	project := zipOf(t, map[string]string{
		"app/main.py":    "import os, sys\nk = int(open('app/factor.txt').read())\nprint(sum(int(x) for x in sys.stdin.read().split()) * k, os.environ['CLUSTER_PART'])\n",
		"app/factor.txt": "10",
	})
	var root Job
	err := call(s.URL, "submit", "admin", request{
		Task:   Task{Kind: "program", File: "project.zip", Command: py + " app/main.py", Resources: Resources{2, 512}, Timeout: 60},
		Plan:   Plan{Mode: "distributed", PartMiB: 256, Merge: "lines"},
		Binary: project, Batch: []string{"1 2", "3 4"},
	}, &root)
	if err != nil {
		t.Fatal(err)
	}
	plain := node("a", 2)
	var jobs []Job
	if err := call(s.URL, "poll", "worker", Poll{Node: plain}, &jobs); err != nil || len(jobs) != 0 {
		t.Fatal("agent without -allow-code got code", jobs, err)
	}
	coder := node("b", 2)
	coder.Code = true
	if err := call(s.URL, "poll", "worker", Poll{Node: coder}, &jobs); err != nil || len(jobs) != 2 {
		t.Fatal(jobs, err)
	}
	results := map[string]Result{}
	for _, j := range jobs {
		r := execute(context.Background(), j, nil, s.URL, "worker", coder)
		if r.Error != "" {
			t.Fatal(r.Error, r.Output)
		}
		results[j.ID] = r
	}
	call(s.URL, "poll", "worker", Poll{Node: coder, Results: results}, &jobs)
	var done Job
	call(s.URL, "action", "admin", request{Action: "detail", ID: root.ID}, &done)
	if done.State != "done" || strings.ReplaceAll(done.Output, "\r", "") != "30 1\n70 2" {
		t.Fatalf("%s %q %s", done.State, done.Output, done.Error)
	}
}

// Output of a running program reaches the panel before the task ends.
func TestRunningTaskOutputIsLive(t *testing.T) {
	py := python()
	if _, err := exec.LookPath(py); err != nil {
		t.Skip("python is not installed")
	}
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	project := zipOf(t, map[string]string{"slow.py": "import time\nprint('first line', flush=True)\ntime.sleep(4)\nprint('second line')\n"})
	var job Job
	if err := call(s.URL, "submit", "admin", request{Task: Task{Kind: "program", File: "slow.zip", Command: py + " slow.py", Resources: Resources{1, 256}, Timeout: 60},
		Plan: Plan{Mode: "single"}, Binary: project}, &job); err != nil {
		t.Fatal(err)
	}
	coder := node("b", 2)
	coder.Code = true
	var jobs []Job
	if err := call(s.URL, "poll", "worker", Poll{Node: coder}, &jobs); err != nil || len(jobs) != 1 {
		t.Fatal(jobs, err)
	}
	done := make(chan Result)
	go func() { done <- execute(context.Background(), jobs[0], nil, s.URL, "worker", coder) }()
	waitFor(t, "live output", func() bool {
		var d Job
		call(s.URL, "action", "admin", request{Action: "detail", ID: job.ID}, &d)
		return strings.Contains(d.Output, "first line") && !strings.Contains(d.Output, "second line")
	})
	r := <-done
	call(s.URL, "poll", "worker", Poll{Node: coder, Results: map[string]Result{job.ID: r}}, &jobs)
	var d Job
	call(s.URL, "action", "admin", request{Action: "detail", ID: job.ID}, &d)
	if d.State != "done" || !strings.Contains(d.Output, "second line") {
		t.Fatal(d.State, d.Output)
	}
}

func onDisk(t *testing.T, b []byte) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(name, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}
