package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Every chunk has a key of its own; a task part gets the key of its chunk
// only, which opens no other chunk and is not the storage key.
func TestChunkKeys(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	a := storageNode("a")
	stop := keepOnline(t, s.URL, a)
	defer close(stop)
	dir := t.TempDir()
	st := startStorage(s.URL, "worker", a, dir)
	defer st.stop()
	waitStores(t, q, "a")

	var log bytes.Buffer
	for i := 0; log.Len() < 3<<20+999; i++ {
		fmt.Fprintf(&log, "GET /page/%d HTTP/1.1\n", i)
	}
	req, _ := http.NewRequest("POST", s.URL+"/storage/upload?name=log.txt&replicas=1&chunk=1", bytes.NewReader(log.Bytes()))
	req.Header.Set("Authorization", "Bearer admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatal(err, resp.Status)
	}
	resp.Body.Close()

	q.Lock()
	f := q.Files[0]
	ivs := map[string]bool{}
	for _, c := range f.Chunks {
		b := q.Blobs[c]
		if !b.PerChunk || b.IV == "" || ivs[b.IV] {
			q.Unlock()
			t.Fatal("every chunk is encrypted with its own key", b)
		}
		ivs[b.IV] = true
	}
	storageKey := q.StorageKey
	q.Unlock()
	if !f.Encrypted || len(f.Chunks) < 3 {
		t.Fatal("file", f.Encrypted, len(f.Chunks))
	}

	var root Job
	if err := call(s.URL, "submit", "admin", request{Task: Task{Kind: "grep", Pattern: "GET", Dataset: f.ID, Resources: Resources{1, 256}, Timeout: 60}}, &root); err != nil {
		t.Fatal(err)
	}
	q.Lock()
	parts := map[string]Job{}
	for _, j := range q.Jobs {
		if j.Parent == root.ID {
			parts[j.Blob] = j
		}
	}
	q.Unlock()
	raw := func(d string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, d))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	open := func(j Job, d string) []byte {
		out, _ := io.ReadAll(agentDecryptor(j, io.NopCloser(bytes.NewReader(raw(d)))))
		return out
	}
	first, second := parts[f.Chunks[0]], parts[f.Chunks[1]]
	if first.BlobKey == "" || first.BlobKey == storageKey || first.BlobKey == second.BlobKey || first.BlobRelay {
		t.Fatal("a part carries the key of its chunk", first.BlobKey != "", first.BlobKey == storageKey)
	}
	if got := open(first, f.Chunks[0]); !bytes.HasPrefix(log.Bytes(), got) {
		t.Fatal("the key of a chunk opens that chunk")
	}
	// The key of the first chunk over the second chunk: noise. The IV is
	// taken too, as an agent would hold both.
	if got := open(first, f.Chunks[1]); bytes.Contains(got, []byte("GET /page/")) {
		t.Fatal("the key of one chunk opened another")
	}
}

// Chunks written plain or with the storage key itself are re-encrypted
// with keys of their own; until then tasks read them through Main.
func TestResealOlderChunks(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	// No devices: chunks stay on Main, which is enough here.
	plain := []byte("plain line one\nplain line two\n")
	sealed := []byte("old secret one\nold secret two\n")
	q.Lock()
	key := q.storageKey()
	q.Unlock()
	iv := make([]byte, 16)
	rand.Read(iv)
	cipherText := make([]byte, len(sealed))
	ctrAt(key, iv, 0).XORKeyStream(cipherText, sealed)
	put := func(data []byte) string {
		sum := sha256.Sum256(data)
		d := hex.EncodeToString(sum[:])
		os.MkdirAll(filepath.Dir(q.mainBlob(d)), 0o755)
		if err := os.WriteFile(q.mainBlob(d), data, 0o644); err != nil {
			t.Fatal(err)
		}
		return d
	}
	dPlain, dOld := put(plain), put(cipherText)
	now := time.Now().Add(-time.Hour).Unix()
	q.Lock()
	db := q.database
	db.Blobs = map[string]Blob{
		dPlain: {Size: int64(len(plain)), Holders: []string{mainHolder}, Created: now},
		dOld:   {Size: int64(len(sealed)), Holders: []string{mainHolder}, Created: now, IV: hex.EncodeToString(iv)},
	}
	db.Files = []StoredFile{
		{ID: "P", Name: "plain.txt", Size: int64(len(plain)), Chunks: []string{dPlain}, Sizes: []int64{int64(len(plain))}, Replicas: 1, Created: now},
		{ID: "S", Name: "old.txt", Size: int64(len(sealed)), Chunks: []string{dOld}, Sizes: []int64{int64(len(sealed))}, Replicas: 1, Created: now, Encrypted: true},
	}
	q.save(db)
	var part Task
	q.partCipher(&part, dOld)
	q.Unlock()
	if !part.BlobRelay || part.BlobKey != "" {
		t.Fatal("the storage key never goes to a task", part.BlobRelay, part.BlobKey != "")
	}

	if n := q.resealSome(10); n != 2 {
		t.Fatal("re-encrypted", n)
	}
	q.Lock()
	files := append([]StoredFile(nil), q.Files...)
	for _, f := range files {
		b := q.Blobs[f.Chunks[0]]
		if !b.PerChunk || !f.Encrypted || f.Chunks[0] == dPlain || f.Chunks[0] == dOld {
			q.Unlock()
			t.Fatal("not re-encrypted", f.Name, b)
		}
	}
	if !q.Blobs[dPlain].Freed || !q.Blobs[dOld].Freed {
		q.Unlock()
		t.Fatal("old chunks are freed")
	}
	q.Unlock()
	for _, f := range files {
		rd := q.openFile(f)
		got, _ := io.ReadAll(rd)
		rd.Close()
		want := map[string][]byte{"plain.txt": plain, "old.txt": sealed}[f.Name]
		if !bytes.Equal(got, want) {
			t.Fatal("content changed", f.Name, string(got))
		}
		q.Lock()
		raw, _ := os.ReadFile(q.mainBlob(f.Chunks[0]))
		q.Unlock()
		if strings.Contains(string(raw), "line") || strings.Contains(string(raw), "secret") {
			t.Fatal("kept in the clear", f.Name)
		}
	}
}
