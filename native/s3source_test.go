package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// bucketFixture is a bucket of another Orbita connected as a source.
type bucketFixture struct {
	q, far *queue
	url    string
	fars   *httptest.Server
	gets   atomic.Int64 // reads of objects
	writes atomic.Int64 // anything but reading
	id     string
	key    map[string]string
	change func(*S3Target)
	// filter answers a request itself, or changes it, and says so.
	filter atomic.Pointer[func(http.ResponseWriter, *http.Request) bool]
}

func putRaw(t *testing.T, base, key, name string, b []byte) {
	t.Helper()
	req, _ := http.NewRequest("POST", base+"/storage/upload?name="+url.QueryEscape(name), bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatal(err, resp)
	}
	resp.Body.Close()
}

func newBucket(t *testing.T, files map[string][]byte) *bucketFixture {
	t.Helper()
	q, url := newMain(t)
	return connectBucket(t, q, url, files)
}

func connectBucket(t *testing.T, q *queue, url string, files map[string][]byte, change ...func(*S3Target)) *bucketFixture {
	t.Helper()
	x := &bucketFixture{q: q, url: url}
	if len(change) > 0 {
		x.change = change[0]
	}
	x.far, _ = newQueue(t)
	api := x.far.api("far", "farworker")
	x.fars = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/data") {
			if r.Method != "GET" {
				x.writes.Add(1)
			} else if !r.URL.Query().Has("list-type") {
				x.gets.Add(1)
			}
			if f := x.filter.Load(); f != nil && (*f)(w, r) {
				return
			}
		}
		api.ServeHTTP(w, r)
	}))
	t.Cleanup(x.fars.Close)
	for name, b := range files {
		putRaw(t, x.fars.URL, "far", "data/"+name, b)
	}
	var key map[string]string
	if err := call(x.fars.URL, "storage/s3-key-create", "far", map[string]string{"Name": "reader"}, &key); err != nil {
		t.Fatal(err)
	}
	x.key = key
	in := S3Target{Name: "src", Folder: "Архив", NoStore: true, Read: true, Endpoint: x.fars.URL, Bucket: "data", AccessKey: key["ID"], Secret: key["Secret"], PathStyle: true, Every: 15}
	if x.change != nil {
		x.change(&in)
	}
	var out S3Target
	if err := call(x.url, "storage/s3-target-save", "admin", fsRequest{Target: &in}, &out); err != nil {
		t.Fatal(err)
	}
	if out.Secret != "" {
		t.Fatal("the secret must not be shown")
	}
	x.id = out.ID
	x.await(t, len(files))
	return x
}

func (x *bucketFixture) files() []StoredFile {
	x.q.Lock()
	defer x.q.Unlock()
	return slices.DeleteFunc(slices.Clone(x.q.Files), func(f StoredFile) bool { return f.Remote == nil || f.Remote.Source != x.id })
}

func (x *bucketFixture) file(t *testing.T, name string) StoredFile {
	t.Helper()
	for _, f := range x.files() {
		if f.Name == name {
			return f
		}
	}
	t.Fatalf("no file %s", name)
	return StoredFile{}
}

func (x *bucketFixture) await(t *testing.T, n int) {
	t.Helper()
	for range 200 {
		x.q.Lock()
		s, _ := x.q.source(x.id)
		x.q.Unlock()
		if s.Listed > 0 && len(x.files()) == n {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the bucket was not listed", len(x.files()))
}

// Objects appear as files, are read in ranges, take no room, and nothing can
// change them: neither through the panel nor S3, WebDAV or the state itself.
func TestSourceIsReadOnly(t *testing.T) {
	big := bytes.Repeat([]byte("0123456789abcdef"), 200000)
	x := newBucket(t, map[string][]byte{"кадры/a b+c.bin": big, "readme.txt": []byte("hello\n"), "empty": {}})
	f := x.file(t, "Архив/кадры/a b+c.bin")
	if f.Size != int64(len(big)) || len(f.Chunks) != 0 {
		t.Fatal(f)
	}
	rd := x.q.openFile(f)
	rd.Seek(1_000_003, io.SeekStart)
	got := make([]byte, 100)
	if _, err := io.ReadFull(rd, got); err != nil || !bytes.Equal(got, big[1_000_003:1_000_103]) {
		t.Fatal(err)
	}
	rd.Close()
	x.q.Lock()
	used, blobs, secret := x.q.storageUsage(""), len(x.q.Blobs), x.q.S3Targets[0].Secret
	view := x.q.storageView(nil)["S3Targets"].([]s3TargetView)
	x.q.Unlock()
	if used != 0 || blobs != 0 {
		t.Fatal("objects take no room in the cluster", used, blobs)
	}
	if secret == "" || len(view) != 1 || view[0].Secret != "" || view[0].Files != 3 || view[0].Direct {
		t.Fatal("view of the source", view)
	}
	// Kept over a restart, in PostgreSQL as well.
	if again, err := openQueue(x.q.file); err != nil {
		t.Fatal(err)
	} else if g := again.storedFile(f.ID); g == nil || g.Remote == nil || *g.Remote != *f.Remote || len(again.S3Targets) != 1 {
		t.Fatal("the source is lost by a restart", g)
	}
	var ok any
	// Copied into the cluster by a device, from a signed address.
	if err := call(x.url, "storage/fs", "admin", fsRequest{Action: "copy", IDs: []string{f.ID}, To: "Копии"}, &ok); err != nil {
		t.Fatal(err)
	}
	x.q.Lock()
	fetch := x.q.Jobs[len(x.q.Jobs)-1]
	x.q.Unlock()
	resp, err := http.Get(fetch.Input)
	if err != nil || fetch.Kind != "fetch" || fetch.Root != "Копии/a b+c.bin" {
		t.Fatal(err, fetch)
	}
	whole, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Equal(whole, big) {
		t.Fatal("the signed address gives", resp.Status, len(whole))
	}
	for _, a := range []fsRequest{
		{Action: "delete", IDs: []string{f.ID}}, {Action: "rename", IDs: []string{f.ID}, Name: "x"}, {Action: "move", IDs: []string{f.ID}, To: "y"},
		{Action: "delete", Folders: []string{"Архив"}}, {Action: "rename", Folders: []string{"Архив"}, Name: "z"}, {Action: "delete", Folders: []string{"Архив/кадры"}},
		{Action: "mkdir", Path: "Архив/new"}, {Action: "folder-settings", Path: "Архив", Replicas: 2},
	} {
		if err := call(x.url, "storage/fs", "admin", a, &ok); err == nil {
			t.Error("must be refused", a)
		}
	}
	do := func(method, path string, head map[string]string) int {
		req, _ := http.NewRequest(method, x.url+path, strings.NewReader("x"))
		req.SetBasicAuth("me", "admin")
		if strings.HasPrefix(path, "/storage") {
			req.Header.Set("Authorization", "Bearer admin")
		}
		for k, v := range head {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	folder := "/dav/" + url.PathEscape("Архив")
	if c := do("POST", "/storage/upload?name="+url.QueryEscape("Архив/new.txt"), nil); c != 400 {
		t.Error("upload", c)
	}
	for _, m := range []string{"PUT", "DELETE"} {
		if c := do(m, folder+"/readme.txt", nil); c != 403 {
			t.Error("WebDAV", m, c)
		}
	}
	if c := do("DELETE", folder, nil); c != 403 {
		t.Error("WebDAV folder", c)
	}
	if c := do("MOVE", folder+"/readme.txt", map[string]string{"Destination": "/dav/out.txt"}); c != 403 {
		t.Error("WebDAV move", c)
	}
	if c := do("GET", folder+"/readme.txt", nil); c != 200 {
		t.Error("WebDAV read", c)
	}
	// Whatever the way, the state itself refuses.
	x.q.Lock()
	db := x.q.database
	x.q.commitFile(&db, StoredFile{ID: randomID(), Name: "Архив/sneaked", Created: 1})
	err1 := x.q.save(db)
	db = x.q.database
	x.q.removeFiles(&db, func(f StoredFile) bool { return f.Remote != nil })
	err2 := x.q.save(db)
	_, err3 := x.q.submit(request{Task: Task{Kind: "program", Command: "x", File: "m.py", OutputDir: "Архив/out", Resources: Resources{1, 64}}, Binary: []byte("x")}, time.Now())
	x.q.Unlock()
	if err1 == nil || err2 == nil || err3 == nil {
		t.Fatal(err1, err2, err3)
	}
	if x.writes.Load() != 0 {
		t.Fatal("something was written to the bucket")
	}
	// Other files and folders work as before.
	putRaw(t, x.url, "admin", "Мои/a.txt", []byte("a"))
	if err := call(x.url, "storage/s3-target-delete", "admin", fsRequest{Name: x.id}, &ok); err != nil {
		t.Fatal(err)
	}
	if len(x.files()) != 0 {
		t.Fatal("files of the source stay")
	}
	x.far.Lock()
	defer x.far.Unlock()
	if len(x.far.Files) != 3 {
		t.Fatal("the bucket itself must stay as it was")
	}
}

// The list follows the bucket: new, changed and deleted objects. A changed
// object is a new file, for caches trust the ID.
func TestSourceFollowsBucket(t *testing.T) {
	x := newBucket(t, map[string][]byte{"a.txt": []byte("one"), "b.txt": []byte("two")})
	a, b := x.file(t, "Архив/a.txt"), x.file(t, "Архив/b.txt")
	putRaw(t, x.fars.URL, "far", "data/a.txt", []byte("changed"))
	putRaw(t, x.fars.URL, "far", "data/c.txt", []byte("three"))
	if _, err := io.ReadAll(x.q.openFile(a)); err == nil || !strings.Contains(err.Error(), "изменён") {
		t.Fatal("a changed object is not the listed one", err)
	}
	if err := x.q.refreshSource(x.id, time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(x.files()) != 3 || x.file(t, "Архив/a.txt").ID == a.ID || x.file(t, "Архив/b.txt").ID != b.ID {
		t.Fatal(x.files())
	}
	x.far.Lock()
	db := x.far.database
	x.far.removeFiles(&db, func(f StoredFile) bool { return f.Name == "data/b.txt" })
	err := x.far.save(db)
	x.far.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := x.q.refreshSource(x.id, time.Now()); err != nil || len(x.files()) != 2 {
		t.Fatal(err, x.files())
	}
	// The service is away: the list stays, the reason is told.
	x.fars.Close()
	if err := x.q.refreshSource(x.id, time.Now()); err == nil {
		t.Fatal("must fail")
	}
	x.q.Lock()
	s, _ := x.q.source(x.id)
	x.q.Unlock()
	if len(x.files()) != 2 || s.ListError == "" {
		t.Fatal("the list is kept", s)
	}
}

// Every line is read by exactly one part, wherever the cuts fall.
func TestSourceLines(t *testing.T) {
	texts := []string{"", "\n", "a", "a\nbb\nccc\n", "\n\n\nx\n", strings.Repeat("long line without an end ", 40), "one\n" + strings.Repeat("z", 300) + "\ntwo\nthree"}
	for _, text := range texts {
		for piece := int64(1); piece <= int64(len(text))+1; piece++ {
			got := ""
			for _, s := range slicesOf(StoredFile{Size: int64(len(text))}, piece) {
				r, err := newLineReader(strings.NewReader(text), s.Size, s.From, s.To)
				if err != nil {
					t.Fatal(err)
				}
				b, err := io.ReadAll(r)
				if err != nil {
					t.Fatal(err)
				}
				if len(b) > 0 && s.From > 0 && text[s.From-1] != '\n' && !strings.Contains(text[s.From:s.To], "\n") {
					t.Fatalf("a part without a beginning of a line read %q", b)
				}
				got += string(b)
			}
			if got != text {
				t.Fatalf("piece %d: %q instead of %q", piece, got, text)
			}
		}
	}
}

// An agent reads objects straight from the bucket with a signed address, and
// through Main when it cannot.
func TestSourceDirectAndFallback(t *testing.T) {
	data := make([]byte, 5<<20+123)
	for i := range data {
		data[i] = byte(i * 7 >> 3)
	}
	x := newBucket(t, map[string][]byte{"big.bin": data})
	f := x.file(t, "Архив/big.bin")
	workRoot = t.TempDir()
	x.q.Lock()
	s, _ := x.q.source(x.id)
	u, err := s.fileRemote(x.q.seal.open(s.Secret)).presign("GET", f.Remote.Key, nil, time.Hour, time.Now())
	x.q.Unlock()
	if err != nil || strings.Contains(u, x.q.seal.open(s.Secret)) {
		t.Fatal(err)
	}
	for _, way := range []string{"direct", "expired", "main"} {
		var net moved
		viaMain := 0
		part := func(off, n int64) []byte { viaMain++; return data[off : off+n] }
		r := &rangeFile{ctx: context.Background(), id: f.ID + way, size: f.Size, net: &net,
			call: func(context.Context, url.Values) (*http.Response, error) {
				list := `[{"Size":` + fmt.Sprint(f.Size) + `,"URL":"` + strings.ReplaceAll(map[string]string{"direct": u, "expired": u + "0"}[way], "&", `\u0026`) + `","ETag":"` + f.Remote.ETag + `"}]`
				if way == "main" {
					list = "[]"
				}
				return &http.Response{Body: io.NopCloser(strings.NewReader(list))}, nil
			},
			whole: func(_ context.Context, off, n int64) ([]byte, error) { return part(off, n), nil },
			open: func(_ context.Context, off int64) (io.ReadCloser, error) {
				// It breaks after a mebibyte and must be continued.
				return io.NopCloser(bytes.NewReader(part(off, min(1<<20, f.Size-off)))), nil
			}}
		got, err := io.ReadAll(io.NewSectionReader(r, 0, f.Size))
		if err != nil || sha256.Sum256(got) != sha256.Sum256(data) {
			t.Fatal(way, err, len(got))
		}
		if (viaMain == 0) != (way == "direct") {
			t.Fatal(way, "through Main:", viaMain)
		}
		viaMain, r.rest = 0, time.Time{}
		var out bytes.Buffer
		if err := r.download(&out); err != nil || sha256.Sum256(out.Bytes()) != sha256.Sum256(data) {
			t.Fatal(way, err, out.Len())
		}
		if (viaMain == 0) != (way == "direct") {
			t.Fatal(way, "download through Main:", viaMain)
		}
	}
}

// Real tasks: a large text by lines, a folder file by file, attached and
// streamed files.
func TestSourceInTasks(t *testing.T) {
	a := newRealAgent(t)
	var text strings.Builder
	want := 0
	for i := range 900000 {
		fmt.Fprintf(&text, "row %d\n", i)
		if strings.Contains(fmt.Sprint(i), "77") {
			want++
		}
	}
	old := defaultChunkMiB.Swap(4)
	defer defaultChunkMiB.Store(old)
	x := connectBucket(t, a.q, a.url, map[string][]byte{"log.txt": []byte(text.String()), "in/a.txt": []byte("aaa"), "in/b.txt": []byte("bb")})
	finish := func(id string) (Job, string) {
		for range 30 {
			if a.job(id).State != "pending" {
				break
			}
			a.run(t.Context())
		}
		j := a.job(id)
		a.q.Lock()
		defer a.q.Unlock()
		if j.State != "done" {
			t.Fatal(j.State, j.Error)
		}
		return j, strings.TrimSpace(a.q.output(j))
	}
	j := a.launch(`orbita: 1
name: Строки
task:
  program: {search: {text: "77"}}
  input: {files: ["Архив/log.txt"]}
  resources: {cpu: 2, memory_mib: 512}
`)
	if j.Plan == nil || j.Plan.Parts < 2 {
		t.Fatal("the file must be cut", j.Plan)
	}
	if _, out := finish(j.ID); out != fmt.Sprint(want) {
		t.Fatal("lines counted", out, "instead of", want)
	}
	j = a.launch(`orbita: 1
name: Файлы
task:
  program:
    code: |
      import os, sys, urllib.request
      name = sys.stdin.read().strip()
      whole = open(name, "rb").read()
      extra = open("log.txt", "rb").read()
      print(name, len(whole), len(extra))
  input: {files: ["folder:Архив/in"], per_file: true}
  environment: {files: ["Архив/log.txt"]}
  distribute: {merge: lines}
  resources: {memory_mib: 256}
`)
	if _, out := finish(j.ID); out != fmt.Sprintf("a.txt 3 %d\nb.txt 2 %d", text.Len(), text.Len()) {
		t.Fatalf("%q", out)
	}
	j = a.launch(`orbita: 1
name: Поток
task:
  program:
    code: |
      import os, urllib.request
      r = urllib.request.Request(os.environ["CLUSTER_STREAM"], headers={"Range": "bytes=4000000-4000009"})
      print(urllib.request.urlopen(r).read().hex())
  environment: {streams: ["Архив/log.txt"]}
  resources: {memory_mib: 256}
`)
	if _, out := finish(j.ID); out != fmt.Sprintf("%x", text.String()[4000000:4000010]) {
		t.Fatalf("%q", out)
	}
	// Mounted where there is FUSE, prepared as a copy elsewhere.
	j = a.launch(`orbita: 1
name: Папка
task:
  program:
    code: |
      import os
      d = os.environ["CLUSTER_MOUNT"]
      print(sorted((n, open(os.path.join(d, n)).read()) for n in os.listdir(d)))
      try:
          open(os.path.join(d, "new.txt"), "w").write("x")
      except OSError:
          pass
  environment: {mounts: [{folder: Архив/in}]}
  resources: {memory_mib: 256}
`)
	if _, out := finish(j.ID); out != "[('a.txt', 'aaa'), ('b.txt', 'bb')]" {
		t.Fatalf("%q", out)
	}
	if err := work(a.url, "admin", workRequest{Action: "launch", Text: "orbita: 1\nname: x\ntask:\n  program: {code: 'print(1)'}\n  environment: {mounts: [{folder: Архив/in, write: true}]}\n"}, new(started)); err == nil {
		t.Fatal("a mount for writing must be refused")
	}
	if n := x.writes.Load(); n != 0 {
		t.Fatal("written to the bucket", n)
	}
	// Results of tasks go anywhere but there.
	var s started
	if err := work(a.url, "admin", workRequest{Action: "launch", Text: "orbita: 1\nname: x\ntask:\n  program: {code: 'print(1)'}\n  result: {folder: Архив}\n"}, &s); err == nil {
		t.Fatal("results into the bucket must be refused")
	}
}
