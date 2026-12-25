package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

/* Findings of the acceptance of 1.9.1 (25.12.2026), one test for each. */

func (x *bucketFixture) setFilter(f func(http.ResponseWriter, *http.Request) bool) {
	x.filter.Store(&f)
}

// blind makes the key of the bucket one that only writes: it cannot ask what
// is there.
func (x *bucketFixture) blind() {
	x.setFilter(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "HEAD" || r.Method == "GET" {
			http.Error(w, "", http.StatusForbidden)
			return true
		}
		return false
	})
}

func (x *bucketFixture) send(t *testing.T, query string, b []byte) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", x.url+"/storage/upload?"+query, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	text, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(text)
}

// No 1 and 5: a key that only writes, and objects Main knows nothing of. All
// the ways into the bucket leave them alone.
func TestAddOnlyKeepsUnseenObjects(t *testing.T) {
	a := newRealAgent(t)
	x := connectBucket(t, a.q, a.url, map[string][]byte{"seen.txt": []byte("seen")}, func(t *S3Target) { t.Write = true })
	big := make([]byte, 20<<20+1)
	rand.Read(big)
	for _, n := range []string{"small.txt", "big.bin", "session.bin", "out.txt", "out.bin", "copy.txt"} {
		putRaw(t, x.fars.URL, "far", "data/"+n, []byte("old "+n))
	}
	x.blind()
	x.q.Lock()
	x.q.S3Targets[0].Read = false
	x.q.Unlock()
	name := func(n string) string { return "name=" + url.QueryEscape("Архив/"+n) }
	if c, s := x.send(t, name("small.txt"), []byte("new")); c != 200 || !strings.Contains(s, "small (2).txt") || x.inFar("data/small (2).txt") != "new" {
		t.Error("a small file:", c, s)
	}
	if c, s := x.send(t, name("big.bin"), big); c != 400 || !strings.Contains(s, "появился в S3") {
		t.Error("a large one is refused first:", c, s)
	}
	if c, s := x.send(t, name("big.bin"), big); c != 200 || x.inFar("data/big (2).bin") != string(big) {
		t.Error("and then finds a free name:", c, s)
	}
	// The panel and the command line go on with the session by themselves.
	var s struct {
		ID        string
		Committed int64
	}
	if err := call(x.url, "storage/session", "admin", fsRequest{Path: "Архив/session.bin", Size: int64(len(big))}, &s); err != nil {
		t.Fatal(err)
	}
	if c, m := x.send(t, "offset=0&session="+s.ID, big); c != http.StatusConflict {
		t.Error("the session must begin anew:", c, m)
	}
	if err := call(x.url, "storage/session-state", "admin", fsRequest{Name: s.ID}, &s); err != nil || s.Committed != 0 {
		t.Error(err, s)
	}
	if c, m := x.send(t, "offset=0&session="+s.ID, big); c != 200 || x.inFar("data/session (2).bin") != string(big) {
		t.Error("the session under a free name:", c, m)
	}
	// Results: through Main, then straight from the device.
	for i, direct := range []bool{false, true} {
		loopbackIsFar = direct
		j := a.launch(`orbita: 1
name: Результат
task:
  program:
    code: |
      import os
      d = os.environ["CLUSTER_OUTPUT"]
      open(os.path.join(d, "out.txt"), "w").write("new")
      open(os.path.join(d, "out.bin"), "wb").write(b"x" * (20 << 20))
  result: {folder: Архив}
  resources: {memory_mib: 256}
`)
		for range 3 {
			if a.job(j.ID).State == "pending" {
				a.run(t.Context())
			}
		}
		if j = a.job(j.ID); j.State != "done" || len(j.Outputs) != 2 {
			t.Error(direct, j.State, j.Error, j.Outputs)
		}
		if n := fmt.Sprintf("data/out (%d).txt", i+2); x.inFar(n) != "new" {
			t.Error("no", n)
		}
	}
	loopbackIsFar = false
	for _, n := range []string{"small.txt", "big.bin", "session.bin", "out.txt", "out.bin", "copy.txt"} {
		if got := x.inFar("data/" + n); got != "old "+n {
			t.Errorf("%s was replaced: %d bytes", n, len(got))
		}
	}
	if x.inFar("data/"+addOnlyCheck) != "" {
		t.Error("the check left an object")
	}
}

// The same with a real service: ORBITA_TEST_S3 is "address bucket", with the
// keys "owner secret" of one who may do everything and "writer secret" of one
// who may only write there.
func TestAddOnlyOnRealService(t *testing.T) {
	v := strings.Fields(os.Getenv("ORBITA_TEST_S3"))
	if len(v) != 6 {
		t.Skip("ORBITA_TEST_S3 is not set")
	}
	owner := s3Remote{S3Target{Endpoint: v[0], Bucket: v[1], PathStyle: true, AccessKey: v[2]}, v[3]}
	big := bytes.Repeat([]byte("0123456789abcdef"), 41<<16)
	read := func(key string) string {
		resp, err := owner.do(t.Context(), "GET", key, nil, 0, nil)
		if err != nil {
			return ""
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	for _, who := range []int{4, 2} { // the writer, then the owner
		dir := "run-" + strings.ToLower(rand.Text()[:8])
		for _, n := range []string{"a.txt", "big.bin", "s.bin"} {
			if err := owner.put(t.Context(), dir+"/"+n, strings.NewReader("old"), 3); err != nil {
				t.Fatal(err)
			}
		}
		q, addr := newMain(t)
		x := &bucketFixture{q: q, url: addr}
		in := S3Target{Name: "x", Folder: "X", NoStore: true, Write: true, Read: who == 2, Endpoint: v[0], Bucket: v[1], FilePrefix: dir, AccessKey: v[who], Secret: v[who+1], PathStyle: true}
		var out S3Target
		if err := call(addr, "storage/s3-target-save", "admin", fsRequest{Target: &in}, &out); err != nil {
			t.Fatal(err)
		}
		for i := range 2 {
			if c, m := x.send(t, "name=X/a.txt", []byte("new")); c != 200 || read(fmt.Sprintf("%s/a (%d).txt", dir, i+2)) != "new" {
				t.Error("small", c, m)
			}
		}
		c, m := x.send(t, "name=X/big.bin", big)
		if who == 4 && c == 400 { // it could not know
			c, m = x.send(t, "name=X/big.bin", big)
		}
		if c != 200 || read(dir+"/big (2).bin") != string(big) {
			t.Error("large", c, m)
		}
		var s struct{ ID string }
		if err := call(addr, "storage/session", "admin", fsRequest{Path: "X/s.bin", Size: int64(len(big))}, &s); err != nil {
			t.Fatal(err)
		}
		if c, m = x.send(t, "offset=0&session="+s.ID, big); c == http.StatusConflict {
			c, m = x.send(t, "offset=0&session="+s.ID, big)
		}
		if c != 200 || read(dir+"/s (2).bin") != string(big) {
			t.Error("a session", c, m)
		}
		if who == 2 {
			var ok any
			if err := owner.put(t.Context(), dir+"/to/big (2).bin", strings.NewReader("old"), 3); err != nil {
				t.Fatal(err)
			}
			q.Lock()
			id := q.Files[q.liveFile(q.Files, "", "X/big (2).bin")].ID
			q.Unlock()
			if err := call(addr, "storage/fs", "admin", fsRequest{Action: "copy", IDs: []string{id}, To: "X/to"}, &ok); err != nil {
				t.Fatal(err)
			}
			x.settle(t)
			if read(dir+"/to/big (2) (2).bin") != string(big) || read(dir+"/to/big (2).bin") != "old" {
				t.Error("a copy within the bucket")
			}
		}
		for _, n := range []string{"a.txt", "big.bin", "s.bin"} {
			if got := read(dir + "/" + n); got != "old" {
				t.Errorf("%s was replaced: %d bytes", n, len(got))
			}
		}
	}
}

// Copies within a bucket replace nothing either.
func TestAddOnlyCopies(t *testing.T) {
	q, addr := newMain(t)
	x := connectBucket(t, q, addr, map[string][]byte{"in/a.txt": []byte("a")}, func(t *S3Target) { t.Write = true })
	putRaw(t, x.fars.URL, "far", "data/out/a.txt", []byte("unseen"))
	var ok any
	if err := call(x.url, "storage/fs", "admin", fsRequest{Action: "copy", IDs: []string{x.file(t, "Архив/in/a.txt").ID}, To: "Архив/out"}, &ok); err != nil {
		t.Fatal(err)
	}
	x.settle(t)
	if x.inFar("data/out/a.txt") != "unseen" || x.inFar("data/out/a (2).txt") != "a" {
		t.Fatal(x.inFar("data/out/a.txt"), x.inFar("data/out/a (2).txt"))
	}
}

// plainS3 is a service that keeps objects in memory. It heeds If-None-Match
// only in the requests named: whole objects (PUT), or those joined (POST).
type plainS3 struct {
	heeds   string
	refuses int // the answer to the condition itself, 0 to ignore it
	mu      sync.Mutex
	objects map[string]string
}

func (s *plainS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, _ := io.ReadAll(r.Body)
	v := r.URL.Query()
	put := func(what string) {
		_, there := s.objects[r.URL.Path]
		if r.Header.Get("If-None-Match") != "" {
			if !strings.Contains(s.heeds, r.Method) && s.refuses > 0 {
				w.WriteHeader(s.refuses)
				return
			}
			if there && strings.Contains(s.heeds, r.Method) {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
		}
		s.objects[r.URL.Path] = what
		w.Header().Set("ETag", `"tag"`)
		if r.Method == "POST" {
			io.WriteString(w, "<CompleteMultipartUploadResult><ETag>tag</ETag></CompleteMultipartUploadResult>")
		}
	}
	switch {
	case r.Method == "POST" && v.Has("uploads"):
		io.WriteString(w, "<InitiateMultipartUploadResult><UploadId>u</UploadId></InitiateMultipartUploadResult>")
	case r.Method == "POST":
		put("joined")
	case r.Method == "PUT" && v.Has("partNumber"):
		w.Header().Set("ETag", `"tag"`)
	case r.Method == "PUT":
		put(string(b))
	case r.Method == "DELETE" && !v.Has("uploadId"):
		delete(s.objects, r.URL.Path)
	case r.Method == "HEAD":
		if _, ok := s.objects[r.URL.Path]; !ok {
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

// A service that ignores the condition would replace silently: such a
// connection is refused, and one made before writes nothing.
func TestAddOnlyNeedsProof(t *testing.T) {
	for _, c := range []struct {
		heeds   string
		refuses int
		ok      bool
	}{{"PUT POST", 0, true}, {"PUT", 0, false}, {"POST", 0, false}, {"", 0, false}, {"", 501, false}} {
		far := &plainS3{heeds: c.heeds, refuses: c.refuses, objects: map[string]string{"/b/a.txt": "old"}}
		s := httptest.NewServer(far)
		q, addr := newMain(t)
		in := S3Target{Name: "x", Folder: "X", NoStore: true, Write: true, Endpoint: s.URL, Bucket: "b", AccessKey: "k", Secret: "s", PathStyle: true}
		var out S3Target
		err := call(addr, "storage/s3-target-save", "admin", fsRequest{Target: &in}, &out)
		if (err == nil) != c.ok || err != nil && !strings.Contains(err.Error(), "If-None-Match") {
			t.Error(c, err)
		}
		if err != nil { // as if it was connected by an earlier version
			in.ID, in.Secret = "old", q.seal.seal("s")
			q.Lock()
			db := q.database
			db.S3Targets = []S3Target{in}
			if err := q.save(db); err != nil {
				t.Fatal(err)
			}
			q.Unlock()
		}
		_, err = q.bucketUpload(t.Context(), strings.NewReader("new"), StoredFile{Name: "X/a.txt"}, 3)
		if (err == nil) != c.ok || len(far.objects) != map[bool]int{true: 2, false: 1}[c.ok] || far.objects["/b/a.txt"] != "old" {
			t.Error(c, err, far.objects)
		}
		s.Close()
	}
}

// A service may close the connection after a refusal: the next request over
// it is sent again.
func TestS3GoesOnAfterHangUp(t *testing.T) {
	var asked atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if asked.Add(1) == 1 {
			c, _, _ := w.(http.Hijacker).Hijack()
			c.Close()
			return
		}
		b, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "<R><ETag>%d</ETag></R>", len(b))
	}))
	defer s.Close()
	c := s3Remote{S3Target{Endpoint: s.URL, Bucket: "b", PathStyle: true}, ""}
	if tag, err := c.finishParts(t.Context(), "k", "u", []string{"t"}, true); err != nil || tag == "0" || asked.Load() != 2 {
		t.Error(tag, err, asked.Load())
	}
}

// The S3 door of Orbita itself keeps the condition.
func TestS3APIOnlyIfNew(t *testing.T) {
	x := newBucket(t, map[string][]byte{"a.txt": []byte("old")})
	c := s3Remote{S3Target{Endpoint: x.fars.URL, Bucket: "data", PathStyle: true, AccessKey: x.key["ID"]}, x.key["Secret"]}
	if _, err := c.putFile(t.Context(), "a.txt", nil, strings.NewReader("new"), 3, true); !errors.Is(err, errTaken) {
		t.Error(err)
	}
	if _, err := c.putFile(t.Context(), "b.txt", nil, strings.NewReader("new"), 3, true); err != nil {
		t.Error(err)
	}
	if err := c.proveAddOnly(t.Context(), ""); err != nil {
		t.Error(err)
	}
	if x.inFar("data/a.txt") != "old" || x.inFar("data/b.txt") != "new" {
		t.Error("contents")
	}
}

// No 2: a folder of a bucket is that of the bucket, whoever else has files
// under the same path.
func TestFolderHasOneOwner(t *testing.T) {
	x := newBucket(t, map[string][]byte{"batch/1.txt": []byte("1"), "batch/2.txt": []byte("2")})
	guest, other := addUser(t, x.q, "u", true), addUser(t, x.q, "v", true)
	putRaw(t, x.url, guest, "Архив/batch/mine.txt", []byte("private"))
	putRaw(t, x.url, guest, "Общая/u.txt", []byte("u"))
	putRaw(t, x.url, guest, "Своя/u.txt", []byte("u"))
	putRaw(t, x.url, other, "Общая/v.txt", []byte("v"))
	putRaw(t, x.url, "admin", "Дом/admin.txt", []byte("a"))
	putRaw(t, x.url, guest, "Дом/u.txt", []byte("u"))
	x.q.Lock()
	defer x.q.Unlock()
	x.q.Grants = append(x.q.Grants, Grant{ID: "g", To: "u", Path: "Архив/batch"})
	names := func(p, who string) string {
		list, err := x.q.datasetFiles("folder:"+p, who)
		if err != nil {
			return err.Error()
		}
		var out []string
		for _, f := range list {
			out = append(out, strings.TrimPrefix(f.Name, p+"/"))
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct{ folder, who, want string }{
		{"Архив/batch", "", "1.txt 2.txt"}, {"Архив/batch", "u", "1.txt 2.txt"}, {"Архив", "", "batch/1.txt batch/2.txt"},
		{"Дом", "", "admin.txt"}, {"Дом", "u", "u.txt"}, {"Своя", "", "u.txt"}, {"Своя", "v", ""},
	} {
		if got := names(c.folder, c.who); got != c.want {
			t.Errorf("%s for %q: %s", c.folder, c.who, got)
		}
	}
	if got := names("Общая", ""); !strings.Contains(got, "нескольких владельцев") {
		t.Error(got)
	}
	inputs, _, err := x.q.fileRuns("folder:Архив/batch", "")
	if err != nil || len(inputs) != 2 {
		t.Error(inputs, err)
	}
	x.q.Unlock()
	l, err := x.q.listFiles(listRequest{Section: "all", Deep: true, Data: true, Only: "folders", Pick: "folder:Архив/batch", Limit: 1}, nil)
	x.q.Lock()
	if err != nil || l.Picked == nil || l.Picked.Count != 2 {
		t.Error("the form must show what the task gets", l.Picked, err)
	}
}

// No 9: the sender hears why it was refused even when it sends everything
// before it listens, as browsers do.
func TestRefusalReachesTheSender(t *testing.T) {
	q, addr := newMain(t)
	q.Lock()
	l := limits()
	l.ProgramMiB = 1
	currentLimits.Store(&l)
	q.Unlock()
	defer currentLimits.Store(nil)
	host := strings.TrimPrefix(addr, "http://")
	c, err := net.Dial("tcp", host)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	size := 16 << 20
	fmt.Fprintf(c, "POST /work/program?file=a.py&offset=0&done=1 HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer admin\r\nContent-Length: %d\r\n\r\n", host, size)
	if _, err := c.Write(make([]byte, size)); err != nil {
		t.Fatal("the connection was closed on the sender:", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 400 || !strings.Contains(string(b), "больше 1 МиБ") {
		t.Fatal(resp.Status, string(b))
	}
	if left, _ := filepath.Glob(q.file + ".program-*"); len(left) > 0 {
		t.Error("parts of a refused program stay", left)
	}
}

// No 3: the text for people comes from the error of the system.
func TestFullDiskIsNamed(t *testing.T) {
	if isDiskFull(errors.New("x")) || isDiskFull(os.ErrNotExist) || isDiskFull(nil) {
		t.Error("not every error is a full disk")
	}
}

// No 6: a part goes only where its file fits, and a device that refuses for
// want of room does not end the task.
func TestFilesNeedRoom(t *testing.T) {
	q, _ := newMain(t)
	mk := func(name string, free int) Node {
		n := node(name, 4)
		n.Level, n.Code, n.ReadsBlobs, n.DiskMiB, n.FreeDiskMiB, n.TellsFiles = agentLevel, true, true, free, free, true
		return n
	}
	little, large := mk("little", 32), mk("large", 100_000)
	q.Lock()
	defer q.Unlock()
	job := Job{ID: "part", Task: Task{Kind: "program", File: "a.py", Resources: Resources{1, 128}, Attach: []Attachment{{File: "f", Name: "f", Size: 8}}}}
	if no := q.refusal(job, little); no.Code != "disk-files" || !strings.Contains(no.Text, "512 МиБ") {
		t.Error(no)
	}
	if no := q.refusal(job, large); no.Code != "" {
		t.Error(no)
	}
	little.KeptFiles = []string{"f"}
	if no := q.refusal(job, little); no.Code != "" {
		t.Error("the file is there already:", no)
	}
	little.KeptFiles, little.TellsFiles = nil, false
	if no := q.refusal(job, little); no.Code != "" {
		t.Error("an older agent may have it:", no)
	}
	// Such an agent fails; the task goes to the other one.
	job.State = "pending"
	db := q.database
	db.Jobs = append(slices.Clone(db.Jobs), job)
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	q.nodes["1"], q.nodes["2"] = presence{Node: little, Seen: time.Now()}, presence{Node: large, Seen: time.Now()}
	fail := func(worker string) Job {
		db := q.edit()
		q.settle(&db, q.position("part"), Result{Error: "для файла f " + noRoomText}, worker, time.Now())
		if err := q.save(db); err != nil {
			t.Fatal(err)
		}
		j, _ := q.find("part")
		return j
	}
	if j := fail("little"); j.State != "pending" || j.Attempts != 0 || !slices.Contains(j.Avoid, "little") {
		t.Error(j.State, j.Attempts, j.Avoid)
	}
	if j := fail("large"); j.State != "failed" {
		t.Error("nobody else is left:", j.State)
	}
}

// What the program said counts more than the last trouble of the device.
func TestFirstReasonIsKept(t *testing.T) {
	q, _ := newMain(t)
	q.Lock()
	defer q.Unlock()
	db := q.database
	db.Jobs = append(slices.Clone(db.Jobs), Job{ID: "j", State: "pending", Task: Task{Kind: "program", File: "a.py", Resources: Resources{1, 128}, Retries: 1}})
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	for _, r := range []Result{{Error: "видео неполное", Fail: "program"}, {Error: "OSError: [WinError 1455] Файл подкачки слишком мал"}} {
		db := q.edit()
		q.settle(&db, q.position("j"), r, "pc", time.Now())
		q.save(db)
	}
	if j, _ := q.find("j"); j.State != "failed" || j.Fail != "resources" || !strings.Contains(j.Error, "1455") || !strings.Contains(j.Error, "видео неполное") {
		t.Error(j.State, j.Fail, j.Error)
	}
}

// No 13 and 14: reasons in plain words, the technical one apart, and no whole
// identifier of a key.
func TestS3TroubleIsReadable(t *testing.T) {
	x := newBucket(t, map[string][]byte{"a.txt": []byte("a")})
	x.q.Lock()
	view := x.q.storageView(nil)["S3Targets"].([]s3TargetView)[0].S3Target
	saved := x.q.S3Targets[0]
	x.q.Unlock()
	if view.AccessKey == saved.AccessKey || strings.Contains(view.AccessKey, saved.AccessKey[4:len(saved.AccessKey)-4]) {
		t.Error("the identifier is shown whole:", view.AccessKey)
	}
	save := func(change func(*S3Target)) (string, string) {
		in := view
		change(&in)
		b := jsonOf(fsRequest{Target: &in})
		req, _ := http.NewRequest("POST", x.url+"/storage/s3-target-save", strings.NewReader(b))
		req.Header.Set("Authorization", "Bearer admin")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		text, _ := io.ReadAll(resp.Body)
		detail, _ := url.QueryUnescape(resp.Header.Get("X-Orbita-Detail"))
		if resp.StatusCode == 200 {
			return "", ""
		}
		return string(text), detail
	}
	if text, _ := save(func(t *S3Target) { t.Every = 60 }); text != "" {
		t.Error("the masked identifier must keep the key:", text)
	}
	x.q.Lock()
	if now := x.q.S3Targets[0]; now.AccessKey != saved.AccessKey || now.Every != 60 {
		t.Error("the key was lost")
	}
	x.q.Unlock()
	for want, change := range map[string]func(*S3Target){
		"Не удалось подключиться к S3": func(t *S3Target) { t.Endpoint = "http://127.0.0.1:1" },
		"S3 не принял ключ":            func(t *S3Target) { t.Secret = "wrong" },
	} {
		text, detail := save(change)
		if !strings.Contains(text, want) || detail == "" || strings.Contains(text+detail, "list-type") || strings.ContainsAny(strings.ReplaceAll(text, "S3", ""), "=&") {
			t.Errorf("%q, detail %q", text, detail)
		}
	}
}

func jsonOf(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// No 15: what goes between the parts counts as well.
func TestMergedOutputLimit(t *testing.T) {
	w := &shortWriter{left: 1}
	if _, err := io.WriteString(w, "ab"); !errors.Is(err, errLong) {
		t.Error("strings go past the limit")
	}
	for _, how := range []string{"lines", "json"} {
		for _, size := range []int{65536, 65535, 65534} {
			root := Job{ID: "g", Plan: &Plan{Merge: how, Parts: 64}}
			parts := make([]Job, 64)
			for i := range parts {
				parts[i] = Job{Index: i + 1, State: "done", Result: Result{Output: strings.Repeat("x", size)}}
			}
			var whole bytes.Buffer
			if _, err := writeMerged(&whole, root, parts, func(j Job) io.ReadSeekCloser { return nopSeekCloser{strings.NewReader(j.Output)} }); err != nil {
				t.Fatal(err)
			}
			r, err := mergeParts(root, parts, func(j Job) string { return j.Output })
			if long := whole.Len() > inlineMerge; long != errors.Is(err, errLong) || !long && r.Output != whole.String() {
				t.Error(how, size, whole.Len(), err)
			}
		}
	}
}

// The log of a large group: the last lines without reading all the files.
func TestLogsOfLargeGroup(t *testing.T) {
	q, _ := newMain(t)
	var list []logSource
	const n = 1000
	for i := range n {
		at := int64(1_700_000_000 + 100*i)
		s := logSource{job: fmt.Sprintf("J%d", i), Part: i + 1, Attempt: 1, Started: at, ended: at + 1}
		os.MkdirAll(filepath.Dir(q.runLogPrefix(s.job)), 0o755)
		if err := os.WriteFile(q.runLogPrefix(s.job)+fmt.Sprint(at), fmt.Appendf(nil, `{"t":%d,"s":"out","m":"line %d"}`+"\n", at*1000, i), 0o644); err != nil {
			t.Fatal(err)
		}
		list = append(list, s)
	}
	read := 0
	seen := make(chan struct{}, n)
	all := func(logSource, logLine) bool { seen <- struct{}{}; return true }
	out, more, unread := q.readRunLogs(list, all, 100)
	read = len(seen)
	if len(out) != 100 || !more || unread != 0 || out[0].M != "line 900" || out[99].M != "line 999" || read > 256 {
		t.Error(len(out), more, unread, "read", read)
	}
	if out, more, _ = q.readRunLogs(list, func(logSource, logLine) bool { return true }, 0); len(out) != n || more || out[0].M != "line 0" {
		t.Error("the whole log", len(out), more)
	}
}

// No 7: a source the decoder complains of is named in the result.
func TestVideoTellsOfDamage(t *testing.T) {
	f := newFarm(t)
	src := sampleVideo(t, "in.ts", 12, "25", "-c:v", "libx264", "-preset", "veryfast", "-crf", "18", "-pix_fmt", "yuv420p", "-g", "25", "-map", "-0:v", "-map", "0:v", "-an")
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	cut := filepath.Join(t.TempDir(), "cut.ts")
	for share := 84; ; share-- { // until the end falls inside a frame
		os.WriteFile(cut, b[:len(b)*share/100], 0o644)
		if exec.Command("ffmpeg", "-nostdin", "-v", "error", "-xerror", "-i", cut, "-map", "0:v", "-f", "null", "-").Run() != nil {
			break
		}
		if share < 60 {
			t.Fatal("no damaged sample")
		}
	}
	whole, broken := f.store("in.ts", src), f.store("cut.ts", cut)
	f.start(f.node("a"))
	notes := func(id string, more map[string]any) string {
		c := f.wait(f.launch(with(map[string]any{"source": id, "segment": 3}, more)), 2*time.Minute)
		if c.State != "done" {
			return c.Error // a refusal must name the damage too
		}
		_, report := f.fetch(c)
		return fmt.Sprint(report["notes"])
	}
	if s := notes(whole.ID, nil); strings.Contains(s, "видео повреждено") {
		t.Error("a sound file:", s)
	}
	for _, split := range []string{"copy", "virtual"} {
		if s := notes(broken.ID, map[string]any{"split": split}); !strings.Contains(s, "исходное видео повреждено") {
			t.Error(split, s)
		}
	}
}

// Names are counted in letters: a Russian one takes two bytes for each.
func TestLongRussianName(t *testing.T) {
	q, addr := newMain(t)
	var inv struct{ Code string }
	quota := Quota{Access: []string{accessStorage}, StorageMiB: 1}
	if err := call(addr, "hosting/admin", "admin", hostingAdmin{Action: "invite", Days: 1, MaxUses: 1, Quota: quota}, &inv); err != nil {
		t.Fatal(err)
	}
	name := "Константин Александрович Верхнеуральский"
	var out any
	if err := call(addr, "hosting/join", "", map[string]string{"Code": inv.Code, "Name": name}, &out); err != nil {
		t.Fatal(err)
	}
	q.Lock()
	defer q.Unlock()
	if q.Tenants[0].Name != name {
		t.Error(q.Tenants[0].Name)
	}
}

// 1.9 takes every connection for a place of chunks unless it is drained: one
// that only shows files is kept so, and is free again when its use changes.
func TestSourceIsSafeForOlderMain(t *testing.T) {
	x := newBucket(t, map[string][]byte{"a.txt": []byte("a")})
	state := func() (drain, shown bool) {
		x.q.Lock()
		defer x.q.Unlock()
		return x.q.S3Targets[0].Drain, x.q.s3TargetViews()[0].Drain
	}
	if drain, shown := state(); !drain || shown {
		t.Error("a source of files:", drain, shown)
	}
	x.q.Lock()
	in := x.q.S3Targets[0]
	x.q.Unlock()
	in.NoStore, in.Secret, in.Prefix = false, "", "orbita"
	var out S3Target
	if err := call(x.url, "storage/s3-target-save", "admin", fsRequest{Target: &in}, &out); err != nil {
		t.Fatal(err)
	}
	if drain, _ := state(); drain {
		t.Error("a place of chunks must take them")
	}
}
