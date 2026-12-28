package main

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestInputColumns(t *testing.T) {
	args := []string{"train", "--lr={1}", "--batch", "{2}", "{9}"}
	if _, err := fillInput(args, strings.NewReader("0.1; 32\n")); err != nil || !slices.Equal(args, []string{"train", "--lr=0.1", "--batch", "32", "{9}"}) {
		t.Fatal(args, err)
	}
	for in, want := range map[string]int{"a b  c": 3, "a,b": 2, "x\ty z": 2, "one": 1} {
		if got := len(inputColumns(in)); got != want {
			t.Errorf("%q: %d", in, got)
		}
	}
}

func TestPackageNames(t *testing.T) {
	if !validPackages([]string{"numpy", "pandas==2.2.*", "uvicorn[standard]>=0.30,<1", "requirements.txt"}, "py") {
		t.Fatal("good names refused")
	}
	for _, p := range []string{"--index-url=http://x", "-r", "a b", "git+https://x", "x;rm", ""} {
		if validPackages([]string{p}, "py") {
			t.Error("accepted", p)
		}
	}
}

// Every file of a folder is one run with that file next to it; the task's
// own files come along, and one bad file does not stop the rest.
func TestWholeFilesAndErrors(t *testing.T) {
	q, _ := newQueue(t)
	for _, n := range []string{"in/a.png", "in/deep/b.png", "in/c.png"} {
		putFile(t, q, n, n)
	}
	model := putFile(t, q, "models/m.bin", "model")
	now := time.Now()
	out, err := q.submit(request{Task: Task{Kind: "program", File: "a.py", Dataset: "folder:in", PerFile: true, Resources: Resources{4, 1024}}, AttachIDs: []string{model.ID, "folder:models"},
		Plan: Plan{Mode: "distributed", PartMiB: 256, KeepGoing: true}, Binary: []byte("x")}, now)
	if err != nil {
		t.Fatal(err)
	}
	root := out.(Job)
	if root.Plan.Parts != 3 || len(root.Attach) != 2 || root.Attach[1].Name != "models/m.bin" {
		t.Fatalf("%+v", root)
	}
	n := Node{Resources: Resources{4, 4096}, Name: "pc", OS: "linux", Session: "pc-session-00000000", Code: true, Level: agentLevel}
	old := n
	old.Name, old.Session, old.Level = "old", "old-session-0000000", 10
	if got, _ := q.poll(Poll{Node: old}, now, "k"); len(got) != 0 {
		t.Fatal("an older agent cannot place files")
	}
	delete(q.nodes, old.Session)
	got, err := q.poll(Poll{Node: n}, now.Add(5*time.Second), "k")
	if err != nil || len(got) != 3 {
		t.Fatal(len(got), err)
	}
	results := map[string]Result{}
	for _, j := range got {
		if len(j.Attach) != 3 || j.Attach[2].Name != j.Input {
			t.Fatalf("files of a run: %+v, input %q", j.Attach, j.Input)
		}
		results[j.ID] = Result{Output: "ok " + j.Input}
		if j.Input == "deep/b.png" {
			results[j.ID] = Result{Error: "broken file"}
		}
	}
	if _, err := q.poll(Poll{Node: n, Results: results}, now.Add(6*time.Second), "k"); err != nil {
		t.Fatal(err)
	}
	done, _ := q.find(root.ID)
	if done.State != "done" || done.FailedParts != 1 || done.Output != "ok a.png\nok c.png" || !strings.Contains(done.LastError, "broken file") {
		t.Fatalf("%s %d %q %q", done.State, done.FailedParts, done.Output, done.LastError)
	}
	again, err := q.action(request{ID: root.ID, Action: "repeat-failed"}, now)
	if err != nil || again.(Job).Plan.Parts != 1 {
		t.Fatal(again, err)
	}
	if _, err := q.submit(request{Task: Task{Kind: "program", File: "a.py", Attach: []Attachment{{File: "x"}}, Resources: Resources{1, 256}}, Binary: []byte("x")}, now); err != nil {
		t.Fatal(err)
	}
	if last := q.Jobs[len(q.Jobs)-1]; len(last.Attach) != 0 {
		t.Fatal("a client must not name stored files directly")
	}
}

func TestStorageAccessIsSeparate(t *testing.T) {
	q := Quota{Access: []string{accessStorage}, StorageMiB: 100}
	if !validQuota(q) || q.can(accessCompute) {
		t.Fatal("storage alone")
	}
	db := database{Tenants: []Tenant{{Quota: Quota{Access: []string{accessCompute}, StorageMiB: 5}}, {Quota: Quota{Access: []string{accessCompute}}}}}
	migrateQuotas(&db)
	migrateQuotas(&db)
	if !db.Tenants[0].can(accessStorage) || len(db.Tenants[0].Access) != 2 || db.Tenants[1].can(accessStorage) {
		t.Fatal(db.Tenants)
	}
}

func TestClusterMessages(t *testing.T) {
	q, _ := newQueue(t)
	q.Settings.Notify = "http://127.0.0.1:1/"
	now := time.Now()
	q.Keys["pc"] = "k"
	q.nodes["s"] = presence{Node: Node{Name: "pc"}, Seen: now}
	q.watchCluster(now)
	delete(q.nodes, "s")
	q.watchCluster(now.Add(time.Minute))
	if q.watch.devices["pc"].told {
		t.Fatal("too early")
	}
	q.watchCluster(now.Add(3 * time.Minute))
	if !q.watch.devices["pc"].told {
		t.Fatal("a lost device is not reported")
	}
}
