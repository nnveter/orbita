package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestInventoryProtocols(t *testing.T) {
	s := storer{dir: t.TempDir()}
	d := digest([]byte("abc"))
	for _, file := range []string{d, ".put-123", "unrelated"} {
		if err := os.WriteFile(filepath.Join(s.dir, file), []byte("abc"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(s.dir, digest(nil)), 0700); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"HAS", "HAS STREAM"} {
		var wire bytes.Buffer
		s.serve(cmd, nil, &wire)
		if cmd == "HAS" && wire.String() != "OK 1\n"+d+" 3\n" {
			t.Fatalf("legacy response %q", wire.String())
		}
		var got []inventoryEntry
		err := readInventory(&wire, func(page []inventoryEntry) error {
			got = append(got, page...)
			return nil
		})
		if err != nil || len(got) != 1 || got[0] != (inventoryEntry{d, 3}) {
			t.Fatal(cmd, got, err)
		}
	}
	s.dir = filepath.Join(s.dir, "missing")
	var wire bytes.Buffer
	if err := s.sendInventory(&wire, true); err == nil || strings.Contains(wire.String(), "END ") {
		t.Fatal("an unreadable directory must not be reported as empty")
	}
}

func TestInventoryRejectsIncompleteResponses(t *testing.T) {
	d := digest(nil)
	for _, data := range []string{
		"ERR io\n", "OK -1\n", "OK 1\n", "OK 1\njunk 3\n", "OK 1\n" + d + " 12",
		"OK STREAM\n" + d + " 1\n", "OK STREAM\nEND 1\n", "OK STREAM\n" + d + " -1\nEND 1\n",
	} {
		if readInventory(strings.NewReader(data), func([]inventoryEntry) error { return nil }) == nil {
			t.Fatalf("invalid inventory accepted: %q", data)
		}
	}
	// Legacy agents send the count up front. It must neither cause an
	// allocation of that size nor be rejected because it exceeds a million.
	stop := errors.New("page received")
	data := "OK 1000001\n" + strings.Repeat(d+" 1\n", inventoryBatch)
	if err := readInventory(strings.NewReader(data), func([]inventoryEntry) error { return stop }); err != stop {
		t.Fatal(err)
	}
}

// Generate over one million rows without storing the response in RAM.
func BenchmarkInventoryMillion(b *testing.B) {
	const n = 1 << 20
	block := strings.Repeat(digest(nil)+" 100\n", inventoryBatch)
	b.ReportAllocs()
	b.SetBytes(n / inventoryBatch * int64(len(block)))
	for b.Loop() {
		r := []io.Reader{strings.NewReader("OK STREAM\n")}
		for range n / inventoryBatch {
			r = append(r, strings.NewReader(block))
		}
		r = append(r, strings.NewReader(fmt.Sprintf("END %d\n", n)))
		total := 0
		err := readInventory(io.MultiReader(r...), func(page []inventoryEntry) error {
			total += len(page)
			return nil
		})
		if err != nil || total != n {
			b.Fatal(err, total)
		}
	}
}

func inventoryFixture(t *testing.T, blobs map[string]Blob) (*queue, inventorySession) {
	t.Helper()
	q, _ := newQueue(t)
	db := q.database
	db.Blobs = blobs
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	a := storageNode("a")
	s := inventorySession{a.Session, a.Name, make(chan net.Conn)}
	q.nodes[s.session] = presence{Node: a, Seen: time.Now()}
	q.stores = map[string]chan net.Conn{s.session: s.pool}
	q.checking = map[string]bool{s.session: true}
	return q, s
}

// Run a single inventory request, optionally changing the index/session
// between taking the watermark and reading the response.
func runInventory(t *testing.T, q *queue, s inventorySession, data string, change func()) error {
	t.Helper()
	c, agent := net.Pipe()
	defer agent.Close()
	defer c.Close()
	agent.SetDeadline(time.Now().Add(5 * time.Second))
	done := make(chan error, 1)
	go func() { done <- q.checkInventory(s, c) }()
	if cmd, err := readLine(agent); err != nil || cmd != "HAS STREAM" {
		t.Fatal(cmd, err)
	}
	if change != nil {
		change()
	}
	if _, err := io.WriteString(agent, data); err != nil {
		t.Fatal(err)
	}
	agent.Close()
	return <-done
}

func TestInventoryReconcilesOnlyThisDevice(t *testing.T) {
	blobs := map[string]Blob{}
	// Missing copies cover more than one reverse-index page.
	for i := range inventoryBatch + 10 {
		d := fmt.Sprintf("%064x", i)
		blobs[d] = Blob{Holders: []string{"a", "b"}, Size: 1}
	}
	kept, found, uploading := digest([]byte("kept")), digest([]byte("found")), digest([]byte("uploading"))
	blobs[kept] = Blob{Holders: []string{"a"}, Size: 1}
	blobs[found] = Blob{Holders: []string{"b"}, Size: 1}
	blobs[uploading] = Blob{Holders: []string{"a"}, Size: 1}
	q, s := inventoryFixture(t, blobs)
	q.uploading = map[string]int{uploading: 1}
	data := "OK STREAM\n" + kept + " 1\n" + found + " 1\n" + digest(nil) + " 1\nEND 3\n"
	if err := runInventory(t, q, s, data, nil); err != nil {
		t.Fatal(err)
	}
	if q.checking[s.session] || len(q.Blobs) != inventoryBatch+13 {
		t.Fatal("inventory did not finish cleanly")
	}
	for d, blob := range q.Blobs {
		wantA := d == kept || d == found || d == uploading
		wantB := d != kept && d != uploading
		if slices.Contains(blob.Holders, "a") != wantA || slices.Contains(blob.Holders, "b") != wantB {
			t.Fatal(d, blob.Holders)
		}
	}
}

func TestInventoryKeepsNewCopies(t *testing.T) {
	d := digest(nil)
	q, s := inventoryFixture(t, map[string]Blob{d: {Holders: []string{"a"}, Size: 1}})
	if err := runInventory(t, q, s, "OK STREAM\n", nil); err == nil || !q.checking[s.session] {
		t.Fatal("partial inventory must not be committed")
	}
	if !slices.Contains(q.Blobs[d].Holders, "a") {
		t.Fatal("incomplete response dropped a copy")
	}
	err := runInventory(t, q, s, "OK STREAM\nEND 0\n", func() {
		q.Lock()
		defer q.Unlock()
		if err := q.applyInventoryLocked("a", nil, []string{d}); err != nil {
			t.Fatal(err)
		}
		if err := q.applyInventoryLocked("a", []string{d}, nil); err != nil {
			t.Fatal(err)
		}
	})
	if err != nil || !slices.Contains(q.Blobs[d].Holders, "a") {
		t.Fatal("copy was replaced during the scan", err)
	}
	q.checking[s.session] = true
	err = runInventory(t, q, s, "OK STREAM\nEND 0\n", func() {
		q.Lock()
		q.stores[s.session] = make(chan net.Conn)
		q.Unlock()
	})
	if err != nil || !q.checking[s.session] || !slices.Contains(q.Blobs[d].Holders, "a") {
		t.Fatal("stale connection overwrote the new session", err)
	}
}
