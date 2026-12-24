package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func storageNode(name string) Node {
	return Node{Resources: Resources{4, 4096}, Name: name, OS: "linux", Session: name + "-storage-session", Storage: true, ReadsBlobs: true, DiskMiB: 20000, FreeDiskMiB: 20000}
}

// plainChunk decrypts a chunk as kept on a device.
func plainChunk(q *queue, digest string, raw []byte) []byte {
	q.Lock()
	key, iv := q.blobCipher(digest)
	q.Unlock()
	out := make([]byte, len(raw))
	ctrAt(key, iv, 0).XORKeyStream(out, raw)
	return out
}

func waitStores(t *testing.T, q *queue, names ...string) {
	waitFor(t, "storage connections", func() bool {
		q.Lock()
		defer q.Unlock()
		for _, n := range names {
			if p := q.stores[n+"-storage-session"]; p == nil || len(p) == 0 {
				return false
			}
		}
		return true
	})
}

// A log is split at line breaks and kept on devices, not on Main; a
// distributed search runs where the chunks are; lost copies are restored.
func TestDistributedStorage(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	a, b := storageNode("a"), storageNode("b")
	stop := keepOnline(t, s.URL, a)
	defer close(stop)
	stopB := keepOnline(t, s.URL, b)
	dirA, dirB := t.TempDir(), t.TempDir()
	sa := startStorage(s.URL, "worker", a, dirA)
	sb := startStorage(s.URL, "worker", b, dirB)
	defer sa.stop()
	waitStores(t, q, "a", "b")

	var log bytes.Buffer
	want := 0
	for i := 0; log.Len() < 3<<20+12345; i++ {
		if i%7 == 0 {
			fmt.Fprintf(&log, "GET /me HTTP/1.1 %d\n", i)
			want++
		} else {
			fmt.Fprintf(&log, "GET /index.html?q=%d HTTP/1.1\n", i)
		}
	}
	req, _ := http.NewRequest("POST", s.URL+"/storage/upload?name=access.log&replicas=2&chunk=1", bytes.NewReader(log.Bytes()))
	req.Header.Set("Authorization", "Bearer admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatal(resp.Status, string(body))
	}
	q.Lock()
	f := q.Files[0]
	blobs := q.Blobs
	q.Unlock()
	if len(f.Chunks) < 3 || f.Size != int64(log.Len()) {
		t.Fatal("chunks", len(f.Chunks), f.Size)
	}
	for _, c := range f.Chunks {
		if h := blobs[c].Holders; len(h) != 2 || !slices.Contains(h, "a") || !slices.Contains(h, "b") {
			t.Fatal("every chunk has two copies on devices", h)
		}
		raw, err := os.ReadFile(filepath.Join(dirA, c))
		if err != nil || bytes.Contains(raw, []byte("GET /")) {
			t.Fatal("a device keeps only ciphertext", err)
		}
		if data := plainChunk(q, c, raw); !bytes.HasSuffix(data, []byte("\n")) {
			t.Fatal("a chunk ends at a line break")
		}
	}
	if entries, _ := os.ReadDir(q.file + ".blobs"); len(entries) != 0 {
		t.Fatal("Main kept file data", len(entries))
	}

	// Download through a short-lived link.
	var link map[string]string
	if err := call(s.URL, "storage/link", "admin", map[string]string{"ID": f.ID}, &link); err != nil {
		t.Fatal(err)
	}
	if code, got := get(t, s.URL+link["URL"]); code != 200 || got != log.String() {
		i := 0
		for i < len(got) && i < log.Len() && got[i] == log.String()[i] {
			i++
		}
		t.Fatal("download differs", code, len(got), log.Len(), "first difference at", i)
	}

	// Count lines with /me, one part per chunk, on the devices.
	// Only a runs tasks here: b just reports in and would keep a part for good.
	var root Job
	if err := call(s.URL, "submit", "admin", request{Task: Task{Kind: "grep", Pattern: "/me", Dataset: f.ID, Target: "a", Resources: Resources{2, 512}, Timeout: 60}}, &root); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		var jobs []Job
		call(s.URL, "poll", "worker", Poll{Node: a}, &jobs)
		if len(jobs) == 0 {
			break
		}
		results := map[string]Result{}
		blobDir = dirA
		for _, j := range jobs {
			results[j.ID] = execute(context.Background(), j, nil, s.URL, "worker", a)
		}
		call(s.URL, "poll", "worker", Poll{Node: a, Results: results}, &jobs)
	}
	blobDir = ""
	var done Job
	call(s.URL, "action", "admin", request{Action: "detail", ID: root.ID}, &done)
	if done.State != "done" || strings.TrimSpace(done.Output) != fmt.Sprint(want) {
		t.Fatalf("search: %s %q %s, want %d", done.State, done.Output, done.Error, want)
	}

	// Device b disappears: its copies are restored on a new device c.
	sb.stop()
	close(stopB)
	time.Sleep(600 * time.Millisecond)
	q.Lock()
	delete(q.nodes, b.Session)
	delete(q.stores, b.Session)
	q.Unlock()
	c := storageNode("c")
	stopC := keepOnline(t, s.URL, c)
	defer close(stopC)
	dirC := t.TempDir()
	sc := startStorage(s.URL, "worker", c, dirC)
	defer sc.stop()
	waitStores(t, q, "a", "c")
	q.repairStorage(time.Now())
	q.Lock()
	for _, ch := range f.Chunks {
		if !slices.Contains(q.Blobs[ch].Holders, "c") {
			q.Unlock()
			t.Fatal("a lost copy was not restored", q.Blobs[ch].Holders)
		}
	}
	q.Unlock()

	// Deleting the file deletes its chunks from devices.
	var ok bool
	if err := call(s.URL, "storage/delete", "admin", map[string]string{"ID": f.ID}, &ok); err != nil {
		t.Fatal(err)
	}
	q.repairStorage(time.Now()) // at once, without the grace period of uploads
	if entries, _ := os.ReadDir(dirA); len(entries) != 0 {
		t.Fatal("chunks of a deleted file stay on a device", len(entries))
	}
}

// Without devices that keep data Main holds chunks, and moves them to a
// device once one appears.
func TestStorageMovesOffMain(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	req, _ := http.NewRequest("POST", s.URL+"/storage/upload?name=small.txt&replicas=1", strings.NewReader("one\ntwo\n"))
	req.Header.Set("Authorization", "Bearer admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatal(err, resp.Status)
	}
	resp.Body.Close()
	q.Lock()
	digest := q.Files[0].Chunks[0]
	q.Unlock()
	if _, err := os.Stat(q.mainBlob(digest)); err != nil {
		t.Fatal("Main keeps data while no device can", err)
	}
	a := storageNode("a")
	stop := keepOnline(t, s.URL, a)
	defer close(stop)
	dir := t.TempDir()
	sa := startStorage(s.URL, "worker", a, dir)
	defer sa.stop()
	waitStores(t, q, "a")
	q.repairStorage(time.Now())
	q.repairStorage(time.Now())
	if _, err := os.Stat(q.mainBlob(digest)); err == nil {
		t.Fatal("the chunk stays on Main")
	}
	if data, err := os.ReadFile(filepath.Join(dir, digest)); err != nil || string(plainChunk(q, digest, data)) != "one\ntwo\n" {
		t.Fatal("the chunk did not reach the device", err)
	}
	// Code of a task follows the same way and is read back from the device.
	code := []byte("print('hi')")
	sum := sha256.Sum256(code)
	codeID := hex.EncodeToString(sum[:])
	q.Lock()
	q.Jobs = append(q.Jobs, Job{Task: Task{Kind: "program", Module: codeID}, ID: "CODEJOB", State: "done"})
	q.Unlock()
	q.keepModule(code)
	q.repairStorage(time.Now())
	q.repairStorage(time.Now())
	if _, err := os.Stat(q.mainBlob(codeID)); err == nil {
		t.Fatal("code stays on Main")
	}
	rd, _, err := q.openModule(codeID)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rd)
	rd.Close()
	if string(got) != string(code) {
		t.Fatal("code read back", string(got))
	}
}

func TestSearchCountsLinesAndMatches(t *testing.T) {
	in := "a /me b /me\nnothing\n/me\n" + strings.Repeat("x", 3<<20) + "/me\n"
	if n, _ := search(context.Background(), strings.NewReader(in), "/me", false); n != 3 {
		t.Fatal("lines", n)
	}
	if n, _ := search(context.Background(), strings.NewReader(in), "/me", true); n != 4 {
		t.Fatal("matches", n)
	}
}

// Agents on one computer never keep two copies of a chunk; fewer copies
// wanted are trimmed.
func TestCopiesGoToDifferentComputers(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	a, b, c := storageNode("a"), storageNode("b"), storageNode("c")
	a.HWIDs, b.HWIDs, c.HWIDs = []string{"pc1"}, []string{"pc1", "vm1"}, []string{"pc2"}
	stop := keepOnline(t, s.URL, a, b, c)
	defer close(stop)
	for _, n := range []Node{a, b, c} {
		st := startStorage(s.URL, "worker", n, t.TempDir())
		defer st.stop()
	}
	waitStores(t, q, "a", "b", "c")
	req, _ := http.NewRequest("POST", s.URL+"/storage/upload?name=x.txt&replicas=3", strings.NewReader("line\n"))
	req.Header.Set("Authorization", "Bearer admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatal(err, resp.Status)
	}
	resp.Body.Close()
	q.Lock()
	f := q.Files[0]
	h := q.Blobs[f.Chunks[0]].Holders
	m := q.machines()
	q.Unlock()
	if len(h) != 2 || m[h[0]] == m[h[1]] || !slices.Contains(h, "c") {
		t.Fatal("three copies wanted, but only two computers exist: one copy each", h, m)
	}
	var ok bool
	if err := call(s.URL, "storage/update", "admin", map[string]any{"ID": f.ID, "Name": "renamed.txt", "Replicas": 1}, &ok); err != nil {
		t.Fatal(err)
	}
	q.repairStorage(time.Now())
	q.Lock()
	defer q.Unlock()
	if n := len(q.Blobs[f.Chunks[0]].Holders); n != 1 || q.Files[0].Name != "renamed.txt" {
		t.Fatal("settings of a stored file", n, q.Files[0].Name)
	}
}
