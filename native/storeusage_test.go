package main

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func putFile(t *testing.T, q *queue, name, body string) StoredFile {
	t.Helper()
	f, err := q.upload(context.Background(), strings.NewReader(body), StoredFile{ID: randomID(), Name: name, Replicas: 1, Created: time.Now().Unix()}, 1<<20, 1<<40)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// Versions follow their file through renames and leave with it, so nothing
// keeps taking room out of sight.
func TestVersionsFollowTheFile(t *testing.T) {
	q, _ := newQueue(t)
	putFile(t, q, "docs/a.txt", "one")
	f := putFile(t, q, "docs/a.txt", "two")
	act := func(a fsRequest) {
		t.Helper()
		q.Lock()
		defer q.Unlock()
		if _, err := q.fsAction(a, nil, time.Now()); err != nil {
			t.Fatal(a.Action, err)
		}
	}
	act(fsRequest{Action: "rename", IDs: []string{f.ID}, Name: "b.txt"})
	act(fsRequest{Action: "rename", Folders: []string{"docs"}, Name: "papers"})
	for _, x := range q.Files {
		if x.Name != "papers/b.txt" {
			t.Fatal("a version stayed behind:", x.Name)
		}
	}
	if v := q.usageView(nil); v.Files.Count != 1 || v.Versions.Count != 1 || v.Versions.Items[0].Lost {
		t.Fatalf("usage %+v", v)
	}
	act(fsRequest{Action: "delete", IDs: []string{f.ID}})
	act(fsRequest{Action: "empty-trash"})
	if len(q.Files) != 0 {
		t.Fatal("versions of a purged file remain", q.Files)
	}
}

// Moving a folder over another one must not put two files under one name.
func TestMovedFilesDoNotHideEachOther(t *testing.T) {
	q, _ := newQueue(t)
	putFile(t, q, "a/x.txt", "1")
	putFile(t, q, "b/a/x.txt", "2")
	q.Lock()
	defer q.Unlock()
	if _, err := q.fsAction(fsRequest{Action: "move", Folders: []string{"a"}, To: "b"}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, f := range q.Files {
		names[f.Name] = true
	}
	if !names["b/a/x.txt"] || !names["b/a/x (2).txt"] {
		t.Fatal(names)
	}
}

func TestStoredPathsCanBeOpened(t *testing.T) {
	for in, want := range map[string]string{"https://x.y//z /a.txt": "https:/x.y/z/a.txt", "/a/../b": "a/b", " ": "file", "ok/a.txt": "ok/a.txt"} {
		if got := fixStorePath(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
		if c, ok := cleanStorePath(fixStorePath(in)); !ok || c != want {
			t.Errorf("%q is not a clean path", want)
		}
	}
	file := filepath.Join(t.TempDir(), "jobs.json")
	q, err := openQueue(file)
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, q, "good.txt", "x")
	db := q.database
	db.Files = append([]StoredFile{}, q.Files...)
	db.Files[0].Name = "task //a/part-0001/out.txt"
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	if q, err = openQueue(file); err != nil || q.Files[0].Name != "task/a/part-0001/out.txt" {
		t.Fatal("not repaired", err, q.Files[0].Name)
	}
}

// With two computers and two copies there is nowhere to move a copy, yet a
// device being cleared must become empty.
func TestDrainWithoutThirdComputer(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	// storePool starts a check of the device that reads the queue at once.
	q.Lock()
	defer q.Unlock()
	for _, n := range []string{"one", "two"} {
		s := n + "-session-00000000"
		q.nodes[s] = presence{Node: Node{Resources: Resources{1, 1024}, Name: n, Session: s, Storage: true, DiskMiB: 1000, FreeDiskMiB: 9000, HWIDs: []string{n}}, Seen: now}
		q.storePool(s)
	}
	db := q.database
	db.Files = []StoredFile{{ID: "f", Name: "f", Size: 1, Chunks: []string{"c"}, Sizes: []int64{1}, Replicas: 2}}
	db.stageBlob("c", &Blob{Size: 1, Holders: []string{"one", "two"}, Created: 1, PerChunk: true})
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	clear(q.checking)
	if _, err := q.setDrain("two", true); err != nil {
		t.Fatal(err)
	}
	q.syncTopologyLocked(now)
	if p := q.planLocked("c", now); len(p.drop) != 1 || p.drop[0] != "two" {
		t.Fatalf("plan %+v", p)
	}
	// Never the last copy.
	db = q.database
	db.stageBlob("c", &Blob{Size: 1, Holders: []string{"two"}, Created: 1, PerChunk: true})
	q.save(db)
	if p := q.planLocked("c", now); len(p.drop) != 0 || !p.copy {
		t.Fatalf("the only copy: %+v", p)
	}
}

func TestUnknownChunksWait(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	d := digest([]byte("stray"))
	q.noteUnknown("pc", map[string]int64{d: 5}, now)
	q.noteUnknown("pc", map[string]int64{d: 5}, now.Add(time.Hour))
	if c := q.unknown["pc"][d]; !c.first.Equal(now) {
		t.Fatal("first sight forgotten")
	}
	if v := q.usageView(nil); len(v.Unknown) != 1 || v.Unknown[0].Size != 5 {
		t.Fatal(v.Unknown)
	}
	q.noteUnknown("pc", nil, now)
	if len(q.unknown) != 0 {
		t.Fatal("gone chunks stay listed")
	}
}

// The panel submits a stored file as a distributed task over HTTP.
func TestSubmitStoredFileOverHTTP(t *testing.T) {
	q, _ := newQueue(t)
	f := putFile(t, q, "a.log", "one\ntwo\n")
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	var j Job
	if err := call(s.URL, "submit", "admin", request{Task: Task{Kind: "grep", Pattern: "o", Dataset: f.ID, Resources: Resources{1, 256}}, Plan: Plan{Mode: "distributed", PartMiB: 256, Merge: "sum"}}, &j); err != nil {
		t.Fatal(err)
	}
	if j.Plan == nil || j.Plan.Parts != 1 {
		t.Fatal(j.Plan)
	}
}

// Chunks Main does not know leave a real device only after a while, and
// known ones never do.
func TestDropUnknownFromDevice(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	a := storageNode("a")
	defer close(keepOnline(t, s.URL, a))
	dir := t.TempDir()
	st := startStorage(s.URL, "worker", a, dir)
	defer st.stop()
	waitStores(t, q, "a")
	f := putFile(t, q, "keep.txt", "data\n")
	stray := digest([]byte("stray"))
	if err := os.WriteFile(filepath.Join(dir, stray), []byte("stray"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the first inventory", func() bool { q.Lock(); defer q.Unlock(); return len(q.checking) == 0 })
	now := time.Now()
	if n, _, err := q.dropUnknown("a", now); err != nil || n != 0 {
		t.Fatal("a fresh chunk may belong to an upload", n, err)
	}
	if n, size, err := q.dropUnknown("a", now.Add(unknownAge+time.Minute)); err != nil || n != 1 || size != 5 {
		t.Fatal("stray chunk", n, size, err)
	}
	if fileExists(filepath.Join(dir, stray)) || !fileExists(filepath.Join(dir, f.Chunks[0])) {
		t.Fatal("wrong chunk removed")
	}
}
