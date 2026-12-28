package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type fsEnv struct {
	t    *testing.T
	q    *queue
	s    *httptest.Server
	dirs map[string]string
}

// newFS starts Main with two storage devices on different computers.
func newFS(t *testing.T) *fsEnv {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	t.Cleanup(s.Close)
	e := &fsEnv{t: t, q: q, s: s, dirs: map[string]string{}}
	for _, name := range []string{"a", "b"} {
		n := storageNode(name)
		n.HWIDs = []string{"pc-" + name}
		stop := keepOnline(t, s.URL, n)
		t.Cleanup(func() { close(stop) })
		e.dirs[name] = t.TempDir()
		st := startStorage(s.URL, "worker", n, e.dirs[name])
		t.Cleanup(st.stop)
	}
	waitStores(t, q, "a", "b")
	return e
}

func (e *fsEnv) put(path, body, extra string) StoredFile {
	req, _ := http.NewRequest("POST", e.s.URL+"/storage/upload?name="+path+extra, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var f StoredFile
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		e.t.Fatal(resp.Status, string(b))
	}
	json.NewDecoder(resp.Body).Decode(&f)
	return f
}

func (e *fsEnv) fs(a fsRequest) {
	e.t.Helper()
	var ok any
	if err := call(e.s.URL, "storage/fs", "admin", a, &ok); err != nil {
		e.t.Fatal(a.Action, err)
	}
}

func (e *fsEnv) names() []string {
	e.q.Lock()
	defer e.q.Unlock()
	var out []string
	for _, f := range e.q.Files {
		if f.live() {
			out = append(out, f.Name)
		}
	}
	slices.Sort(out)
	return out
}

func (e *fsEnv) fetch(url string) (int, string) {
	resp, err := http.Get(e.s.URL + url)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestFolders(t *testing.T) {
	e := newFS(t)
	a := e.put("logs/2026/a.txt", "one\n", "")
	e.put("logs/b.txt", "two\n", "")
	e.fs(fsRequest{Action: "mkdir", Path: "empty/inner"})
	e.fs(fsRequest{Action: "move", IDs: []string{a.ID}, To: "archive"})
	e.fs(fsRequest{Action: "rename", Folders: []string{"logs"}, Name: "journal"})
	e.fs(fsRequest{Action: "copy", Folders: []string{"journal"}, To: "backup"})
	want := []string{"archive/a.txt", "backup/journal/b.txt", "journal/b.txt"}
	if got := e.names(); !slices.Equal(got, want) {
		t.Fatal(got)
	}
	e.q.Lock()
	empty := slices.ContainsFunc(e.q.Folders, func(f Folder) bool { return f.Path == "empty/inner" })
	shared := 0
	for _, f := range e.q.Files {
		if f.Name == "journal/b.txt" || f.Name == "backup/journal/b.txt" {
			shared += len(f.Chunks)
		}
	}
	e.q.Unlock()
	if !empty || shared != 2 {
		t.Fatal("an empty folder is kept; a copy shares chunks", empty, shared)
	}
	// Folder settings: copies of new files there.
	e.fs(fsRequest{Action: "folder-settings", Path: "single", Replicas: 1})
	one := e.put("single/x.txt", "x\n", "")
	if one.Replicas != 1 {
		t.Fatal("a folder's copies apply to new files", one.Replicas)
	}
}

func TestTrashAndVersions(t *testing.T) {
	e := newFS(t)
	first := e.put("doc.txt", "v1\n", "")
	second := e.put("doc.txt", "v2\n", "")
	if got := e.names(); !slices.Equal(got, []string{"doc.txt"}) {
		t.Fatal("one live file per path", got)
	}
	var d map[string]any
	call(e.s.URL, "storage/file", "admin", fsRequest{IDs: []string{second.ID}}, &d)
	if v, _ := d["Versions"].([]any); len(v) != 1 {
		t.Fatal("the earlier version is kept", d["Versions"])
	}
	e.fs(fsRequest{Action: "version-restore", IDs: []string{first.ID}})
	if _, body := e.linkBody(first.ID); body != "v1\n" {
		t.Fatal("restored version", body)
	}
	e.fs(fsRequest{Action: "delete", IDs: []string{first.ID}})
	if len(e.names()) != 0 {
		t.Fatal("deleted file is in the trash")
	}
	e.fs(fsRequest{Action: "restore", IDs: []string{first.ID}})
	if len(e.names()) != 1 {
		t.Fatal("restored from the trash")
	}
	e.fs(fsRequest{Action: "delete", IDs: []string{first.ID}})
	e.fs(fsRequest{Action: "empty-trash"})
	e.q.Lock()
	gone := e.q.storedFile(first.ID) == nil
	e.q.Unlock()
	if !gone {
		t.Fatal("emptied trash")
	}
}

func (e *fsEnv) linkBody(id string) (int, string) {
	var link map[string]string
	if err := call(e.s.URL, "storage/link", "admin", fsRequest{IDs: []string{id}}, &link); err != nil {
		e.t.Fatal(err)
	}
	return e.fetch(link["URL"])
}

func TestResumeRangeAndZip(t *testing.T) {
	e := newFS(t)
	var lines bytes.Buffer
	for i := 0; lines.Len() < 3<<20; i++ {
		lines.WriteString(strings.Repeat("x", 99) + "\n")
	}
	data := lines.Bytes()
	var sess map[string]any
	if err := call(e.s.URL, "storage/session", "admin", fsRequest{Path: "big/data.txt", Size: int64(len(data))}, &sess); err != nil {
		t.Fatal(err)
	}
	id := sess["ID"].(string)
	// The first attempt breaks after 1.5 MiB.
	broken := io.MultiReader(bytes.NewReader(data[:3<<19]), &failingReader{})
	req, _ := http.NewRequest("POST", e.s.URL+"/storage/upload?chunk=1&session="+id+"&offset=0", broken)
	req.Header.Set("Authorization", "Bearer admin")
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
	}
	var state map[string]any
	waitFor(t, "a stored chunk", func() bool {
		call(e.s.URL, "storage/session-state", "admin", fsRequest{Name: id}, &state)
		return state["Committed"].(float64) > 0
	})
	done := int64(state["Committed"].(float64))
	req, _ = http.NewRequest("POST", e.s.URL+"/storage/upload?chunk=1&session="+id+"&offset="+itoa(done), bytes.NewReader(data[done:]))
	req.Header.Set("Authorization", "Bearer admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatal(err, resp.Status)
	}
	resp.Body.Close()
	e.q.Lock()
	i := e.q.liveFile(e.q.Files, "", "big/data.txt")
	f := e.q.Files[i]
	e.q.Unlock()
	if f.Size != int64(len(data)) {
		t.Fatal("resumed upload size", f.Size)
	}
	var link map[string]string
	call(e.s.URL, "storage/link", "admin", fsRequest{IDs: []string{f.ID}}, &link)
	req, _ = http.NewRequest("GET", e.s.URL+link["URL"], nil)
	req.Header.Set("Range", "bytes=1048570-1048589")
	resp, _ = http.DefaultClient.Do(req)
	part, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 206 || string(part) != string(data[1048570:1048590]) {
		t.Fatal("a range across chunks", resp.StatusCode, len(part))
	}
	e.put("big/small.txt", "small\n", "")
	call(e.s.URL, "storage/link", "admin", fsRequest{Folder: "big"}, &link)
	_, body := e.fetch(link["URL"])
	zr, err := zip.NewReader(strings.NewReader(body), int64(len(body)))
	if err != nil || len(zr.File) != 2 {
		t.Fatal("a folder as a zip", err)
	}
}

type failingReader struct{}

func (*failingReader) Read([]byte) (int, error) {
	time.Sleep(500 * time.Millisecond)
	return 0, io.ErrUnexpectedEOF
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestShareLinksAndGrants(t *testing.T) {
	e := newFS(t)
	f := e.put("pub/report.txt", "secret report\n", "")
	var link map[string]string
	call(e.s.URL, "storage/share-create", "admin", fsRequest{Folder: "pub", Name: "pw"}, &link)
	if _, body := e.fetch(link["URL"]); !strings.Contains(body, "паролем") {
		t.Fatal("a password is asked")
	}
	if _, body := e.fetch(link["URL"] + "?p=pw"); !strings.Contains(body, "report.txt") {
		t.Fatal("the folder listing", body)
	}
	if _, body := e.fetch(link["URL"] + "/f/" + f.ID + "?p=pw"); body != "secret report\n" {
		t.Fatal("a file of the folder", body)
	}
	// A folder shared with a user for reading.
	e.q.Lock()
	computeUser(e.q, "u1", "user-key-0123456789", Quota{Access: []string{accessCompute, accessStorage}, CPU: 1, MiB: 512, StorageMiB: 100})
	e.q.Unlock()
	var views map[string]any
	call(e.s.URL, "storage/files", "user-key-0123456789", fsRequest{}, &views)
	if len(views["Files"].([]any)) != 0 {
		t.Fatal("nothing is visible before sharing")
	}
	var g any
	if err := call(e.s.URL, "storage/grant", "admin", fsRequest{Folder: "pub", To: "user u1"}, &g); err != nil {
		t.Fatal(err)
	}
	call(e.s.URL, "storage/files", "user-key-0123456789", fsRequest{}, &views)
	if len(views["Files"].([]any)) != 1 {
		t.Fatal("the shared folder is visible")
	}
	var ok any
	if call(e.s.URL, "storage/fs", "user-key-0123456789", fsRequest{Action: "delete", IDs: []string{f.ID}}, &ok) == nil {
		t.Fatal("reading access does not allow deleting")
	}
}

func TestEncryptedFile(t *testing.T) {
	e := newFS(t)
	text := "GET /me 1\nGET /x 2\nGET /me 3\n"
	f := e.put("enc/log.txt", text, "&encrypt=1")
	for _, c := range f.Chunks {
		raw, err := os.ReadFile(filepath.Join(e.dirs["a"], c))
		if err != nil || bytes.Contains(raw, []byte("GET")) {
			t.Fatal("a device keeps only ciphertext", err)
		}
	}
	if _, body := e.linkBody(f.ID); body != text {
		t.Fatal("a download is decrypted", body)
	}
	// A task over the encrypted file decrypts its chunk on the device. The
	// other one is online too and must not take it first.
	var root Job
	if err := call(e.s.URL, "submit", "admin", request{Task: Task{Kind: "grep", Target: "a", Pattern: "/me", Dataset: f.ID, Resources: Resources{1, 256}, Timeout: 60}}, &root); err != nil {
		t.Fatal(err)
	}
	n := storageNode("a")
	n.HWIDs = []string{"pc-a"}
	var jobs []Job
	call(e.s.URL, "poll", "worker", Poll{Node: n}, &jobs)
	blobDir = e.dirs["a"]
	defer func() { blobDir = "" }()
	results := map[string]Result{}
	for _, j := range jobs {
		results[j.ID] = execute(context.Background(), j, nil, e.s.URL, "worker", n)
	}
	call(e.s.URL, "poll", "worker", Poll{Node: n, Results: results}, &jobs)
	var done Job
	call(e.s.URL, "action", "admin", request{Action: "detail", ID: root.ID}, &done)
	if strings.TrimSpace(done.Output) != "2" {
		t.Fatal("search over an encrypted file", done.State, done.Output, done.Error)
	}
}

func TestScrubAndDrain(t *testing.T) {
	e := newFS(t)
	f := e.put("data.txt", "payload\n", "")
	c := f.Chunks[0]
	os.WriteFile(filepath.Join(e.dirs["a"], c), []byte("damaged"), 0o644)
	e.q.scrub(time.Now(), 100)
	e.q.Lock()
	h := slices.Clone(e.q.Blobs[c].Holders)
	e.q.Unlock()
	if slices.Contains(h, "a") {
		t.Fatal("a damaged copy is dropped", h)
	}
	e.q.repairStorage(time.Now())
	e.q.Lock()
	h = slices.Clone(e.q.Blobs[c].Holders)
	e.q.Unlock()
	if !slices.Contains(h, "a") {
		t.Fatal("and restored from the good copy", h)
	}
	// A third computer; device b is freed: its copies leave.
	n := storageNode("c")
	n.HWIDs = []string{"pc-c"}
	stop := keepOnline(t, e.s.URL, n)
	defer close(stop)
	st := startStorage(e.s.URL, "worker", n, t.TempDir())
	defer st.stop()
	waitStores(t, e.q, "c")
	var ok any
	call(e.s.URL, "storage/drain", "admin", fsRequest{Name: "b", Replicas: 1}, &ok)
	e.q.repairStorage(time.Now())
	e.q.repairStorage(time.Now())
	e.q.Lock()
	h = slices.Clone(e.q.Blobs[c].Holders)
	e.q.Unlock()
	if slices.Contains(h, "b") || !slices.Contains(h, "c") || len(h) != 2 {
		t.Fatal("copies leave a drained device", h)
	}
}

func TestImportFromURL(t *testing.T) {
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.Repeat("line of data\n", 1000))
	}))
	defer src.Close()
	e := newFS(t)
	var job Job
	if err := call(e.s.URL, "storage/import", "admin", fsRequest{Name: src.URL + "/dataset.txt", To: "imports"}, &job); err != nil {
		t.Fatal(err)
	}
	// Both devices poll in the background as well, and either may have taken
	// the import by now: Main repeats a task to the device that holds it.
	var n Node
	var jobs []Job
	for _, name := range []string{"a", "b"} {
		n = storageNode(name)
		n.HWIDs = []string{"pc-" + name}
		if call(e.s.URL, "poll", "worker", Poll{Node: n}, &jobs); len(jobs) > 0 {
			break
		}
	}
	if len(jobs) != 1 || jobs[0].Kind != "fetch" {
		t.Fatal("a storage device takes the import", jobs)
	}
	blobDir = e.dirs[n.Name]
	r := execute(context.Background(), jobs[0], nil, e.s.URL, "worker", n)
	blobDir = ""
	if r.Error != "" {
		t.Fatal(r.Error)
	}
	if got := e.names(); !slices.Equal(got, []string{"imports/dataset.txt"}) {
		t.Fatal(got)
	}
	e.q.Lock()
	f := e.q.Files[0]
	e.q.Unlock()
	if f.Size != int64(len("line of data\n")*1000) {
		t.Fatal("imported size", f.Size)
	}
	// The device wrote ciphertext with keys Main issued per chunk.
	e.q.Lock()
	for _, c := range f.Chunks {
		if b := e.q.Blobs[c]; !b.PerChunk || !f.Encrypted {
			e.q.Unlock()
			t.Fatal("an imported chunk is not encrypted with its own key", b)
		}
	}
	e.q.Unlock()
	if raw, _ := os.ReadFile(filepath.Join(e.dirs["a"], f.Chunks[0])); bytes.Contains(raw, []byte("line of data")) {
		t.Fatal("an imported chunk is kept in the clear")
	}
	rd := e.q.openFile(f)
	got, _ := io.ReadAll(rd)
	rd.Close()
	if string(got) != strings.Repeat("line of data\n", 1000) {
		t.Fatal("imported content")
	}
}
