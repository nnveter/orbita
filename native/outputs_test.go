package main

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// Files a program writes to CLUSTER_OUTPUT end up in storage and on the
// task, one folder per part.
func TestOutputFiles(t *testing.T) {
	py := python()
	if _, err := exec.LookPath(py); err != nil {
		t.Skip("python is not installed")
	}
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	code := zipOf(t, map[string]string{"w.py": "import os, sys\nd = os.environ['CLUSTER_OUTPUT']\nx = sys.stdin.read().strip()\nos.makedirs(os.path.join(d, 'sub'), exist_ok=True)\nopen(os.path.join(d, 'square.txt'), 'w').write(str(int(x) ** 2))\nopen(os.path.join(d, 'sub', 'note.txt'), 'w').write('part ' + x)\nprint(x)\n"})
	var root Job
	if err := call(s.URL, "submit", "admin", request{Task: Task{Kind: "program", Name: "squares", File: "w.zip", Command: py + " w.py", Resources: Resources{2, 512}, Timeout: 60},
		Plan: Plan{Mode: "distributed", PartMiB: 256, Merge: "lines"}, Binary: code, Batch: []string{"3", "4"}}, &root); err != nil {
		t.Fatal(err)
	}
	n := node("a", 2)
	n.Code = true
	var jobs []Job
	call(s.URL, "poll", "worker", Poll{Node: n}, &jobs)
	results := map[string]Result{}
	for _, j := range jobs {
		r := execute(context.Background(), j, nil, s.URL, "worker", n)
		if r.Error != "" {
			t.Fatal(r.Error)
		}
		results[j.ID] = r
	}
	call(s.URL, "poll", "worker", Poll{Node: n, Results: results}, &jobs)
	q.Lock()
	j, _ := q.find(root.ID)
	var names []string
	for _, o := range j.Outputs {
		names = append(names, q.storedFile(o.File).Name)
	}
	q.Unlock()
	slices.Sort(names)
	want := []string{"squares/part-0001/square.txt", "squares/part-0001/sub/note.txt", "squares/part-0002/square.txt", "squares/part-0002/sub/note.txt"}
	if j.State != "done" || !slices.Equal(names, want) {
		t.Fatal(j.State, names)
	}
	// The content is read back from storage.
	for _, o := range j.Outputs {
		if o.Name == "square.txt" && o.Part == 2 {
			q.Lock()
			f := *q.storedFile(o.File)
			q.Unlock()
			rd := q.openFile(f) // decrypts: chunks are encrypted
			buf := make([]byte, 16)
			n, _ := rd.Read(buf)
			rd.Close()
			if string(buf[:n]) != "16" {
				t.Fatal(string(buf[:n]))
			}
		}
	}
}

// TestImageOutputs keeps a file a container writes (TES outputs). It needs
// Docker and ORBITA_DOCKER_TEST=1.
func TestImageOutputs(t *testing.T) {
	if os.Getenv("ORBITA_DOCKER_TEST") != "1" || exec.Command("docker", "version").Run() != nil {
		t.Skip("set ORBITA_DOCKER_TEST=1 with Docker available")
	}
	dir := t.TempDir()
	j := Job{ID: "IMGOUT", Task: Task{Kind: "image", Image: "busybox:1.36", Args: []string{"sh", "-c", "echo tes > /results/a.txt; echo plain > /output/b.txt"}, Resources: Resources{1, 128}, OutPaths: []string{"/results/a.txt"}}}
	run, err := startRunner("http://127.0.0.1:1", "k", Node{Name: "t"}, j, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer run.close()
	if err := runImage(context.Background(), run, j, strings.NewReader(""), os.Stdout, os.Stdout, Node{Name: "t"}, dir, ""); err != nil {
		t.Fatal(err)
	}
	for f, want := range map[string]string{"a.txt": "tes\n", "b.txt": "plain\n"} {
		if b, err := os.ReadFile(dir + "/" + f); err != nil || string(b) != want {
			t.Fatal(f, string(b), err)
		}
	}
}
