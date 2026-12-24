package main

import (
	"bytes"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Code of tasks is encrypted at rest on Main and on devices and is read
// back as it was; code kept plain by an earlier version is re-encrypted.
func TestCodeEncryptedAtRest(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	code := []byte("print('the secret algorithm')\n")
	id := digest(code)
	if err := q.keepModule(code); err != nil {
		t.Fatal(err)
	}
	q.Lock()
	q.Jobs = append(q.Jobs, Job{Task: Task{Kind: "program", Module: id}, ID: "J1", State: "pending"})
	q.Unlock()
	// In Main's buffer: ciphertext only.
	entries, _ := os.ReadDir(q.file + ".blobs")
	for _, e := range entries {
		raw, _ := os.ReadFile(filepath.Join(q.file+".blobs", e.Name()))
		if bytes.Contains(raw, []byte("secret algorithm")) {
			t.Fatal("code kept in the clear on Main", e.Name())
		}
	}
	read := func() []byte {
		rd, _, err := q.openModule(id)
		if err != nil {
			t.Fatal(err)
		}
		defer rd.Close()
		b, _ := io.ReadAll(rd)
		return b
	}
	if !bytes.Equal(read(), code) {
		t.Fatal("code before it reaches a device")
	}

	// A device takes it: still ciphertext, still readable.
	a := storageNode("a")
	stop := keepOnline(t, s.URL, a)
	defer close(stop)
	dir := t.TempDir()
	st := startStorage(s.URL, "worker", a, dir)
	defer st.stop()
	waitStores(t, q, "a")
	q.repairStorage(time.Now())
	q.repairStorage(time.Now())
	q.Lock()
	name := q.Sealed[id]
	b := q.Blobs[name]
	q.Unlock()
	if name == "" || !b.PerChunk || len(b.Holders) != 1 || b.Holders[0] != "a" {
		t.Fatal("sealed code on the device", name, b)
	}
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil || bytes.Contains(raw, []byte("secret algorithm")) {
		t.Fatal("code on the device", err)
	}
	if !bytes.Equal(read(), code) {
		t.Fatal("code read back from the device")
	}

	// Code an earlier version kept plain is re-encrypted.
	old := []byte("old plain code\n")
	oid := digest(old)
	os.WriteFile(q.mainBlob(oid), old, 0o600)
	q.Lock()
	q.Jobs = append(q.Jobs, Job{Task: Task{Kind: "program", Module: oid}, ID: "J2", State: "pending"})
	q.Unlock()
	q.repairStorage(time.Now()) // registers the plain chunk
	if n := q.resealModules(10); n != 1 {
		t.Fatal("re-encrypted", n)
	}
	q.repairStorage(time.Now())
	q.repairStorage(time.Now())
	q.Lock()
	sealed := q.Sealed[oid]
	_, plainLeft := q.Blobs[oid]
	q.Unlock()
	if sealed == "" || plainLeft || fileExists(filepath.Join(dir, oid)) || fileExists(q.mainBlob(oid)) {
		t.Fatal("plain code remains", sealed, plainLeft)
	}
	rd, _, err := q.openModule(oid)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rd)
	rd.Close()
	if !bytes.Equal(got, old) {
		t.Fatal("old code read back", string(got))
	}
}

// Code in the buffer of one Main is not taken for code of another.
func TestBufferedCodeBelongsToItsMain(t *testing.T) {
	a, _ := newQueue(t)
	b, _ := newQueue(t)
	code := []byte("print(1)")
	for _, q := range []*queue{a, b} {
		if err := q.keepModule(code); err != nil {
			t.Fatal(err)
		}
		rd, _, err := q.openModule(digest(code))
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(rd)
		rd.Close()
		if string(got) != string(code) {
			t.Fatalf("got %q", got)
		}
	}
}
