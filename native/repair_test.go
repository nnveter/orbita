package main

import (
	"context"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Simulate a real session timeout. No direct repair calls: the storage
// loop has to wake up, honour grace, then restore a replica via the tunnels.
func TestPostgresEventRecovery(t *testing.T) {
	dsn := postgresTestURL(t)
	file := filepath.Join(t.TempDir(), "jobs.json")
	q, err := openQueueWithDatabase(file, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer q.pg.close()
	server := httptest.NewServer(q.api("admin", "worker"))
	defer server.Close()
	dirs := map[string]string{}
	nodes := map[string]Node{}
	start := func(name string) func() {
		n := storageNode(name)
		nodes[name] = n
		n.HWIDs = []string{"pc-" + name}
		if dirs[name] == "" {
			dirs[name] = t.TempDir()
		}
		stop := keepOnline(t, server.URL, n)
		st := startStorage(server.URL, "worker", n, dirs[name])
		waitStores(t, q, name)
		return func() { close(stop); st.stop() }
	}
	defer start("a")()
	stopB := start("b")
	ctx, cancel := context.WithCancel(t.Context())
	exited := make(chan struct{})
	go func() { defer close(exited); q.runStorage(ctx) }()
	defer func() { cancel(); <-exited }()
	const body = "three independent machines\n"
	f, err := q.upload(ctx, strings.NewReader(body), StoredFile{ID: "first", Name: "test", Replicas: 2}, 1<<20, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Chunks) != 1 {
		t.Fatal(f)
	}
	d := f.Chunks[0]
	defer start("c")()
	stopB()
	time.Sleep(600 * time.Millisecond)
	now := time.Now()
	q.Lock()
	id := nodes["b"].Session
	p := q.nodes[id]
	p.Seen = now.Add(-leaseTTL)
	q.nodes[id] = p
	q.expire(now)
	until := q.repair.grace["b"]
	before := q.planLocked(d, until.Add(-time.Millisecond))
	q.Unlock()
	if !until.Equal(now.Add(disconnectGrace)) || before.actionable() {
		t.Fatalf("grace: %v %+v", until, before)
	}
	q.Lock()
	q.syncTopologyLocked(until.Add(time.Second))
	q.Unlock()
	has := func(h string) bool { q.Lock(); defer q.Unlock(); return slices.Contains(q.Blobs[d].Holders, h) }
	waitFor(t, "repair after grace", func() bool { return has("c") })
	raw, err := os.ReadFile(filepath.Join(dirs["c"], d))
	if err != nil || string(plainChunk(q, d, raw)) != body {
		t.Fatal("failed to restore file on c", err)
	}
	defer start("b")()
	waitFor(t, "remove surplus after inventory", func() bool {
		q.Lock()
		defer q.Unlock()
		return !q.checking[id] && len(q.Blobs[d].Holders) == 2 && !slices.Contains(q.Blobs[d].Holders, "c")
	})
	if !has("a") || !has("b") {
		t.Fatal("wrong surviving replicas")
	}
	cancel()
	<-exited
	q.pg.close()
	again, err := openQueueWithDatabase(file, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer again.pg.close()
	if got := again.Blobs[d].Holders; !slices.Equal(got, []string{"a", "b"}) || len(again.Files) != 1 {
		t.Fatal("persisted replicas", got)
	}
}

func TestRepairRate(t *testing.T) {
	q, _ := newQueue(t)
	src := strings.NewReader(strings.Repeat("x", 64<<10))
	if q.limitRepair(src) != src {
		t.Fatal("unlimited reader was wrapped")
	}
	q.repair.bytesPerSecond = 1 << 20
	start := time.Now()
	n, err := io.Copy(io.Discard, q.limitRepair(src))
	if err != nil || n != 64<<10 || time.Since(start) < 50*time.Millisecond {
		t.Fatal("repair bandwidth limit", n, time.Since(start), err)
	}
}

func TestRepairIndexAndPriority(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	for _, h := range []string{"a", "b", "c", "destination"} {
		n := storageNode(h)
		q.nodes[n.Session] = presence{Node: n, Seen: now}
	}
	q.syncTopologyLocked(now)
	db := q.database
	db.Blobs = map[string]Blob{}
	for i := range 1600 {
		id := strconv.Itoa(i)
		holders := []string{"b", "c"}
		replicas := 2
		switch i {
		case 0:
			holders = []string{"a", "b", "c"}
			replicas = 3
		case 1:
			holders = []string{"a", "b"}
		}
		db.Blobs[id] = Blob{Holders: holders, Size: 123, PerChunk: true}
		db.Files = append(db.Files, StoredFile{ID: id, Name: id, Chunks: []string{id}, Replicas: replicas})
	}
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	q.repair.pending = nil
	clear(q.repair.dirty)
	q.disconnectNodeLocked(storageNode("a").Session, now)
	if len(q.repair.scans) != 1 || q.repair.scans["a"].through != 2 {
		t.Fatal("unrelated device scheduled", q.repair.scans)
	}
	q.planPageLocked(now)
	if q.repair.more() {
		t.Fatal("unnecessary work during grace")
	}
	// A brief outage and a reconnect must cancel the original deadline.
	a := storageNode("a")
	if _, err := q.poll(Poll{Node: a}, now.Add(time.Minute), ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := q.repair.grace["a"]; ok {
		t.Fatal("reconnect did not cancel deadline")
	}
	q.disconnectNodeLocked(a.Session, now.Add(time.Minute))
	later := now.Add(7 * time.Minute)
	q.syncTopologyLocked(later)
	q.planPageLocked(later)
	if n := len(q.repair.queued); n != 2 || q.repair.pop() != "1" || q.repair.pop() != "0" {
		t.Fatal("expected only affected chunks, single copy first", n)
	}
	if q.catalog.stored["a"] != 2 || q.catalog.stored["b"] != 1600 {
		t.Fatal(q.catalog.stored)
	}
}

func TestRepairSharedReferences(t *testing.T) {
	q, _ := newQueue(t)
	db := q.database
	db.Files = []StoredFile{{ID: "one", Name: "one", Chunks: []string{"d"}, Replicas: 3}, {ID: "two", Name: "two", Chunks: []string{"d"}, Replicas: 2}}
	db.Blobs = map[string]Blob{"d": {Holders: []string{"a"}, PerChunk: true}}
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	if q.catalog.needs["d"].replicas != 3 {
		t.Fatal("highest request missing")
	}
	db = q.database
	q.removeFiles(&db, func(f StoredFile) bool { return f.ID == "one" })
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	if q.catalog.needs["d"].replicas != 2 || q.Blobs["d"].Freed {
		t.Fatal("shared chunk incorrectly freed")
	}
	db = q.database
	db.Uploads = []UploadSession{{ID: "upload", Chunks: []string{"d"}, Replicas: 1}}
	q.removeFiles(&db, func(f StoredFile) bool { return true })
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	if p := q.planLocked("d", time.Now()); p.forget {
		t.Fatal("upload did not protect chunk")
	}
}

// The measured event includes scheduling and planning every affected
// entry. Catalogue construction and actual transfers are deliberately
// outside the timed section.
func BenchmarkRepairDevice(b *testing.B) {
	for _, size := range []int{10000, 1000000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			q := &queue{database: database{Blobs: make(map[string]Blob, size), Files: make([]StoredFile, size)}}
			for i := range size {
				id := digest([]byte(strconv.Itoa(i)))
				h := "other"
				if i < 1000 {
					h = "offline"
				}
				q.Blobs[id] = Blob{Size: 1, Holders: []string{h, "live"}, PerChunk: true}
				q.Files[i] = StoredFile{ID: id, Name: id, Replicas: 2, Chunks: []string{id}}
			}
			q.initStorage()
			q.repair.audit = repairScan{}
			q.repair.devices["live"] = deviceState{online: true, machine: "pc"}
			q.repair.targets[0]["destination"] = true
			now := time.Now()
			b.ReportAllocs()
			for b.Loop() {
				q.holderChangedLocked("offline")
				n := 0
				for q.repair.more() {
					q.planPageLocked(now)
					for q.repair.pop() != "" {
						n++
					}
				}
				if n != 1000 {
					b.Fatal(n)
				}
			}
		})
	}
}

func TestNoTargetWaitsForSuitableDevice(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	a, b := storageNode("a"), storageNode("b")
	a.HWIDs, b.HWIDs = []string{"same"}, []string{"same"}
	for _, n := range []Node{a, b} {
		q.nodes[n.Session] = presence{Node: n, Seen: now}
	}
	db := q.database
	db.Files = []StoredFile{{ID: "f", Name: "f", Chunks: []string{"d"}, Replicas: 2}}
	db.Blobs = map[string]Blob{"d": {Size: 1, Holders: []string{"a"}}}
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	q.planPageLocked(now)
	if q.repair.more() || len(q.repair.unplaced.pos) != 1 || len(q.repair.blocked.pos) != 0 {
		t.Fatal("busy loop with no independent target")
	}
	b.HWIDs = []string{"new"}
	if _, err := q.poll(Poll{Node: b}, now, ""); err != nil {
		t.Fatal(err)
	}
	q.planPageLocked(now)
	if q.repair.pop() != "d" || len(q.repair.unplaced.pos) != 0 {
		t.Fatal("new machine did not unblock missing replica")
	}
	if err := q.applyInventoryLocked("a", nil, []string{"d"}); err != nil {
		t.Fatal(err)
	}
	q.planPageLocked(now)
	if !q.repair.unavailable["d"] {
		t.Fatal("lost last copy was not reported")
	}
	if err := q.applyInventoryLocked("b", []string{"d"}, nil); err != nil {
		t.Fatal(err)
	}
	q.planPageLocked(now)
	if q.repair.unavailable["d"] || q.repair.pop() != "d" {
		t.Fatal("returned copy was not scheduled for replication")
	}
}

func TestImportRefusesMissingStorageKey(t *testing.T) {
	file := filepath.Join(t.TempDir(), "jobs.json")
	raw := "{\"Keys\":{},\"Paused\":{},\"Blobs\":{\"abc\":{\"IV\":\"1234\"}}}"
	if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := openQueue(file); err == nil {
		t.Fatal("a new key would make encrypted data unreadable")
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != raw {
		t.Fatal("source was changed", err)
	}
}
