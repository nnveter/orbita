package main

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func writableBucket(t *S3Target) { t.Write, t.Replace = true, true }

// inFar reads an object of the other service, "" when there is none.
func (x *bucketFixture) inFar(name string) string {
	x.far.Lock()
	i := x.far.liveFile(x.far.Files, "", name)
	var f StoredFile
	if i >= 0 {
		f = x.far.Files[i]
	}
	x.far.Unlock()
	if i < 0 {
		return ""
	}
	b, _ := io.ReadAll(x.far.openFile(f))
	return string(b)
}

// settle waits for copies and deletions to end.
func (x *bucketFixture) settle(t *testing.T) {
	t.Helper()
	for range 300 {
		x.q.runS3Ops(time.Now().Add(time.Hour))
		x.q.Lock()
		n, ops := len(x.q.S3Ops), slices.Clone(x.q.S3Ops)
		x.q.Unlock()
		if n == 0 {
			return
		}
		if ops[0].Tries >= s3OpTries {
			t.Fatal(ops[0])
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("changes of the bucket do not end")
}

// Files go to the bucket and only there, small and in parts; they are renamed,
// copied and deleted in it, and a fresh list agrees with what Main knows.
func TestBucketFiles(t *testing.T) {
	q, addr := newMain(t)
	x := connectBucket(t, q, addr, map[string][]byte{"in/a.txt": []byte("aaa"), "in/b.txt": []byte("bb")}, writableBucket)
	big := make([]byte, 40<<20+17)
	rand.Read(big)
	putRaw(t, x.url, "admin", "Архив/out/small.txt", []byte("small"))
	putRaw(t, x.url, "admin", "Архив/out/empty.txt", nil)
	putRaw(t, x.url, "admin", "Архив/out/big.bin", big)
	if x.inFar("data/out/small.txt") != "small" || x.inFar("data/out/big.bin") != string(big) {
		t.Fatal("the objects are not in the bucket")
	}
	x.q.Lock()
	if len(x.q.Blobs) != 0 || x.q.storageUsage("") != 0 {
		t.Fatal("the cluster keeps nothing of them")
	}
	x.q.Unlock()
	// A resumable upload of the panel, broken in the middle.
	var s struct {
		ID        string
		Committed int64
	}
	if err := call(x.url, "storage/session", "admin", fsRequest{Path: "Архив/out/parts.bin", Size: int64(len(big))}, &s); err != nil {
		t.Fatal(err)
	}
	send := func(from, to int64) int {
		req, _ := http.NewRequest("POST", fmt.Sprintf("%s/storage/upload?session=%s&offset=%d", x.url, s.ID, from), bytes.NewReader(big[from:to]))
		req.Header.Set("Authorization", "Bearer admin")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if c := send(0, 20<<20); c == 200 {
		t.Fatal("half a file is not a file")
	}
	if err := call(x.url, "storage/session-state", "admin", fsRequest{Name: s.ID}, &s); err != nil || s.Committed != 16<<20 {
		t.Fatal(err, s)
	}
	if c := send(s.Committed, int64(len(big))); c != 200 || x.inFar("data/out/parts.bin") != string(big) {
		t.Fatal("the upload does not go on", c)
	}
	fs := func(a fsRequest) error { var ok any; return call(x.url, "storage/fs", "admin", a, &ok) }
	putRaw(t, x.url, "admin", "Мои/local.txt", []byte("local"))
	for _, a := range []fsRequest{
		{Action: "rename", IDs: []string{x.file(t, "Архив/in/a.txt").ID}, Name: "a2.txt"},
		{Action: "copy", IDs: []string{x.file(t, "Архив/in/b.txt").ID}, To: "Архив/out"},
		{Action: "copy", Folders: []string{"Мои"}, To: "Архив"},
		{Action: "delete", IDs: []string{x.file(t, "Архив/out/small.txt").ID}},
	} {
		if err := fs(a); err != nil {
			t.Fatal(a, err)
		}
	}
	x.settle(t)
	if x.inFar("data/in/a.txt") != "" || x.inFar("data/in/a2.txt") != "aaa" || x.inFar("data/out/b.txt") != "bb" || x.inFar("data/in/b.txt") != "bb" || x.inFar("data/Мои/local.txt") != "local" || x.inFar("data/out/small.txt") != "" {
		t.Fatal("the bucket does not follow")
	}
	if err := fs(fsRequest{Action: "rename", Folders: []string{"Архив/in"}, Name: "input"}); err != nil {
		t.Fatal(err)
	}
	x.settle(t)
	names := func() []string {
		var out []string
		for _, f := range x.files() {
			out = append(out, f.Name+" "+f.ID)
		}
		slices.Sort(out)
		return out
	}
	was := names()
	if err := x.q.refreshSource(x.id, time.Now()); err != nil || !slices.Equal(was, names()) || len(was) != 7 {
		t.Fatal(err, "\n", strings.Join(was, "\n"), "\n--\n", strings.Join(names(), "\n"))
	}
	if x.inFar("data/input/a2.txt") != "aaa" || x.inFar("data/in/a2.txt") != "" {
		t.Fatal("the folder was not renamed")
	}
}

// Without leave to replace, nothing that exists is ever overwritten or
// deleted, even an object Main has not seen yet: the new file gets a free name.
func TestBucketAddOnly(t *testing.T) {
	q, addr := newMain(t)
	x := connectBucket(t, q, addr, map[string][]byte{"a.txt": []byte("old")}, func(t *S3Target) { t.Write = true })
	putRaw(t, x.fars.URL, "far", "data/unseen.txt", []byte("unseen"))
	for _, name := range []string{"a.txt", "unseen.txt"} {
		req, _ := http.NewRequest("POST", x.url+"/storage/upload?name="+url.QueryEscape("Архив/"+name), strings.NewReader("new"))
		req.Header.Set("Authorization", "Bearer admin")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Error(name, resp.Status)
		}
	}
	if x.inFar("data/a (2).txt") != "new" || x.inFar("data/unseen (2).txt") != "new" {
		t.Error("the new files have no names of their own")
	}
	var ok any
	if err := call(x.url, "storage/fs", "admin", fsRequest{Action: "delete", IDs: []string{x.file(t, "Архив/a.txt").ID}}, &ok); err == nil {
		t.Error("deletion must be refused")
	}
	putRaw(t, x.url, "admin", "Архив/b.txt", []byte("b"))
	if x.inFar("data/a.txt") != "old" || x.inFar("data/unseen.txt") != "unseen" || x.inFar("data/b.txt") != "b" {
		t.Fatal("wrong contents")
	}
}

// One bucket may be a folder of files and keep chunks of the cluster at once;
// the chunks are not shown among the files.
func TestBucketForAll(t *testing.T) {
	q, addr := newMain(t)
	x := connectBucket(t, q, addr, map[string][]byte{"a.txt": []byte("a")}, func(t *S3Target) { writableBucket(t); t.NoStore = false; t.Prefix = "" })
	putRaw(t, x.url, "admin", "mine.txt", []byte(strings.Repeat("secret ", 1000)))
	for range 20 {
		q.repairStorage(time.Now())
	}
	q.Lock()
	i := q.liveFile(q.Files, "", "mine.txt")
	holders := q.Blobs[q.Files[i].Chunks[0]].Holders
	q.Unlock()
	if !slices.Contains(holders, "s3:src") {
		t.Fatal("the chunk is not in the bucket", holders)
	}
	if err := q.refreshSource(x.id, time.Now()); err != nil || len(x.files()) != 1 {
		t.Fatal(err, x.files())
	}
	// It cannot leave while data is there.
	var out S3Target
	in := q.S3Targets[0]
	in.NoStore, in.Secret = true, ""
	if err := call(x.url, "storage/s3-target-save", "admin", fsRequest{Target: &in}, &out); err == nil {
		t.Fatal("chunks of the cluster would be lost")
	}
}

// The pipeline: files of one bucket are processed and the results go to
// another, straight from the device where it can reach it.
func TestPipelineBetweenBuckets(t *testing.T) {
	a := newRealAgent(t)
	in := connectBucket(t, a.q, a.url, map[string][]byte{"photos/1.txt": []byte("one"), "photos/2.txt": []byte("two"), "photos/deep/3.txt": []byte("three")})
	out := connectBucket(t, a.q, a.url, map[string][]byte{"keep.txt": []byte("keep")}, func(t *S3Target) { t.Name, t.Folder = "results", "Результаты"; writableBucket(t) })
	run := func() Job {
		j := a.launch(`orbita: 1
name: Обработка
task:
  program:
    code: |
      import os, sys
      name = sys.stdin.read().strip()
      dest = os.path.join(os.environ["CLUSTER_OUTPUT"], name)
      os.makedirs(os.path.dirname(dest), exist_ok=True)
      open(dest, "w").write(open(name).read().upper())
  input: {files: ["folder:Архив/photos"], per_file: true}
  result: {folder: Результаты/done}
  resources: {memory_mib: 256}
`)
		for range 20 {
			if a.job(j.ID).State != "pending" {
				break
			}
			a.run(t.Context())
		}
		if j = a.job(j.ID); j.State != "done" || len(j.Outputs) != 3 {
			t.Fatal(j.State, j.Error, j.Outputs)
		}
		return j
	}
	run()
	if out.inFar("data/done/1.txt") != "ONE" || out.inFar("data/done/deep/3.txt") != "THREE" || out.inFar("data/keep.txt") != "keep" {
		t.Fatal("results are not in the second bucket")
	}
	if in.writes.Load() != 0 {
		t.Fatal("the first bucket is only read")
	}
	run() // the same results again take the same places
	if n := len(out.files()); n != 4 {
		t.Fatal(n, out.files())
	}
	// Results that go back beside their sources do not replace them, nor do
	// runs of one task replace each other.
	j := a.launch(`orbita: 1
name: На место
task:
  program:
    code: |
      import os, sys
      name = sys.stdin.read().strip()
      d = os.environ["CLUSTER_OUTPUT"]
      open(os.path.join(d, os.path.basename(name)), "w").write("new")
      open(os.path.join(d, "log.txt"), "w").write(name)
  input: {files: ["folder:Результаты/done"], per_file: true}
  result: {folder: Результаты/done}
  resources: {memory_mib: 256}
`)
	for range 20 {
		if a.job(j.ID).State != "pending" {
			break
		}
		a.run(t.Context())
	}
	if out.inFar("data/done/1.txt") != "ONE" || out.inFar("data/done/1 (2).txt") != "new" || out.inFar("data/done/log.txt") == "" || out.inFar("data/done/log (2).txt") == "" || out.inFar("data/done/log (3).txt") == "" {
		t.Fatal("sources or results were overwritten", a.job(j.ID).Error)
	}
	if n := len(out.files()); n != 10 {
		t.Fatal(n)
	}
}

// The same with the device sending the files itself: the service here is not
// on the loopback of another computer, so the check of that is bypassed.
func TestResultsGoDirect(t *testing.T) {
	a := newRealAgent(t)
	out := connectBucket(t, a.q, a.url, map[string][]byte{"keep.txt": []byte("keep")}, func(t *S3Target) { t.Name, t.Folder = "results", "Результаты"; writableBucket(t) })
	loopbackIsFar = true
	defer func() { loopbackIsFar = false }()
	j := a.launch(`orbita: 1
name: Прямо
task:
  program:
    code: |
      import os
      d = os.environ["CLUSTER_OUTPUT"]
      open(os.path.join(d, "small.txt"), "w").write("small")
      open(os.path.join(d, "empty.txt"), "w").close()
      open(os.path.join(d, "big.bin"), "wb").write(b"0123456789abcdef" * (40 << 16))
  result: {folder: Результаты/direct}
  resources: {memory_mib: 256}
`)
	jobs := a.poll(nil)
	if len(jobs) != 1 || jobs[0].Caps == nil || !jobs[0].Caps.Bucket {
		t.Fatal("the device was not told")
	}
	r := execute(t.Context(), jobs[0], nil, a.url, "worker", a.n)
	a.poll(map[string]Result{j.ID: r})
	if j = a.job(j.ID); j.State != "done" || len(j.Outputs) != 3 {
		t.Fatal(j.State, j.Error, j.Outputs)
	}
	if out.inFar("data/direct/small.txt") != "small" || out.inFar("data/direct/big.bin") != strings.Repeat("0123456789abcdef", 40<<16) {
		t.Fatal("wrong contents")
	}
	a.q.Lock()
	direct, left := a.q.stats.Direct, len(a.q.directs)
	a.q.Unlock()
	if direct != 3 || left != 0 {
		t.Fatal("files sent by the device itself:", direct, "left:", left)
	}
	if len(out.files()) != 4 {
		t.Fatal(out.files())
	}
}
