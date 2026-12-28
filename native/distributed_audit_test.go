package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The documented layout: Main behind an HTTPS proxy that speaks HTTP/2 and
// serves only Main's own name; agents and visitors know the gateway alone.
func TestGatewayBehindHTTP2Proxy(t *testing.T) {
	q, _ := newQueue(t)
	q.gatewayKey = "edge-test"
	api := q.api("admin", "worker")
	var own string
	var leaked atomic.Bool
	main := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != own {
			return // Caddy answers an unknown name with an empty 200
		}
		api.ServeHTTP(w, r)
		if r.Header.Get(gatewayKeyHeader) != "" {
			leaked.Store(true)
		}
	}))
	main.EnableHTTP2 = true
	main.StartTLS()
	defer main.Close()
	own = main.Listener.Addr().String()
	// A copy: connections of the old one may still be opening at the end.
	oldMain, oldClient := toMain, client.Transport
	toMain = toMain.Clone()
	toMain.TLSClientConfig = main.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	toMain.TLSClientConfig.NextProtos = nil
	client.Transport = main.Client().Transport
	defer func() { toMain, client.Transport = oldMain, oldClient }()

	g := newGateway([]string{main.URL}, q.gatewayKey, time.Minute)
	if err := g.sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	edge := httptest.NewServer(g)
	defer edge.Close()
	n := storageNode("disk")
	stop := keepOnline(t, edge.URL, n)
	defer close(stop)
	st := startStorage(edge.URL, "worker", n, t.TempDir())
	defer st.stop()
	waitStores(t, q, "disk")
	// A visitor cannot pass for a gateway.
	req, _ := http.NewRequest("GET", main.URL+"/healthz", nil)
	req.Header.Set(gatewayKeyHeader, "guess")
	req.Header.Set(gatewayHostHeader, "victim.example")
	q.fromGateway(req)
	if req.Host == "victim.example" || req.Header.Get(gatewayHostHeader) != "" {
		t.Fatal("trusted a forged gateway header")
	}
	if leaked.Load() {
		t.Fatal("the gateway key travels past Main's entry")
	}
}

func TestGatewayReportsVisitors(t *testing.T) {
	q, _ := newQueue(t)
	id := addService(t, q, "web", 64, 1, 0, false)
	g := newGateway([]string{"http://127.0.0.1:1"}, "key", time.Minute)
	g.install("", q.gatewayTable(gatewayReport{}), time.Now())
	e := g.edge
	e.Lock()
	e.traffic[id] = &serviceTraffic{Requests: 3, Active: 2, Peak: 5}
	e.Unlock()
	w := &countWriter{ResponseWriter: httptest.NewRecorder()}
	w.WriteHeader(404)
	e.countRequest(id, "GET", "/x", "192.0.2.1", "ua", "", "h", false, w, time.Millisecond)
	if g.sync(t.Context()) == nil { // unreachable: nothing may be lost
		t.Fatal("synced")
	}
	rep, _ := g.report()
	if n := rep.Load[id]; n.Requests != 3 || n.Peak != 5 || len(rep.Hits) != 1 {
		t.Fatal("lost a report", rep)
	}
	other := rep
	other.Gateway, other.Hits = "second", nil
	q.gatewayTable(rep)
	q.gatewayTable(other)
	q.Lock()
	defer q.Unlock()
	if q.site(id).Buckets[0].C4 != 1 || q.traffic[id].Requests != 6 || q.lastHit[id].IsZero() {
		t.Fatal("statistics", q.site(id).Buckets, q.traffic[id])
	}
	now := time.Now()
	q.traffic[id].at = now.Add(-5 * time.Second)
	q.autoscale(now)
	if q.traffic[id].Load != 5 { // half of 5+5: the smoothing weight
		t.Fatal("gateways must add up", q.traffic[id].Load)
	}
	// A request still open keeps counting.
	if rep, _ := g.report(); rep.Load[id].Peak != 2 {
		t.Fatal("open requests", rep.Load[id])
	}
}

func TestGatewayBurst(t *testing.T) {
	q := newGateway(nil, "k", time.Minute).edge
	q.Services = []Service{{ID: "s", Name: "s"}}
	h := &hostInfo{tunnels: make(chan net.Conn, 1)}
	q.hosts["x"], q.replicas["r"] = h, &replica{ID: "r", Service: "s", Session: "x", State: "running"}
	if len(q.routes(&q.Services[0])) != 0 {
		t.Fatal("a device that never came has a route")
	}
	h.tunnelAt.Store(time.Now().Unix())
	if len(q.routes(&q.Services[0])) != 1 {
		t.Fatal("an empty pool during a burst hides a working device")
	}
}

func TestFileLinks(t *testing.T) {
	a, _ := newQueue(t)
	b, _ := newQueue(t)
	now := time.Now()
	link := a.fileToken("file", now.Add(time.Minute))
	if d, ok := a.findDownload(link, now); !ok || d.file != "file" {
		t.Fatal("own link")
	}
	if _, ok := b.findDownload(link, now); ok {
		t.Fatal("a link of another cluster")
	}
	b.chunkMaster = a.chunkMaster // another controller of the same cluster
	if _, ok := b.findDownload(link, now); !ok {
		t.Fatal("the link does not outlive a controller")
	}
	body, sign, _ := strings.Cut(strings.TrimPrefix(link, "f."), ".")
	for _, bad := range []string{"", "f.", "f." + body, "f." + body + ".x", "f." + body[:len(body)-2] + "AA." + sign} {
		if _, ok := a.findDownload(bad, now); ok {
			t.Fatal("accepted", bad)
		}
	}
	if _, ok := a.findDownload(link, now.Add(2*time.Minute)); ok {
		t.Fatal("expired link")
	}
}

// The gateway streams a chunk, continues through Main when the device goes
// away and never completes a damaged one.
func TestGatewayChunkFailures(t *testing.T) {
	q, _ := newQueue(t)
	q.gatewayKey = "edge"
	dir := t.TempDir()
	p, err := listenPeer("127.0.0.1:0", dir, false)
	if err != nil {
		t.Fatal(err)
	}
	n := storageNode("source")
	n.Peer = true
	q.peers = map[string]string{n.Name: p.Addr().String()}
	main := httptest.NewServer(q.api("admin", "worker"))
	defer main.Close()
	stop := keepOnline(t, main.URL, n)
	defer close(stop)
	st := startStorageWithPeer(main.URL, "worker", n, dir, p)
	defer st.stop()
	waitStores(t, q, n.Name)
	plain := bytes.Repeat([]byte("0123456789abcde\n"), 4<<20/16)
	f, err := q.upload(t.Context(), bytes.NewReader(plain), StoredFile{ID: "one", Name: "data", Replicas: 1}, 8<<20, 8<<20)
	if err != nil || len(f.Chunks) != 1 {
		t.Fatal(err)
	}
	g := newGateway([]string{main.URL}, q.gatewayKey, time.Minute)
	if err := g.sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	open := func() *gatewayChunk {
		// Links expire, downloads in progress do not.
		c := (&gatewayFetch{g: g, ctx: t.Context(), token: q.fileToken(f.ID, time.Now().Add(time.Minute))}).chunk(f, 0, 0)
		if c == nil {
			t.Fatal("no direct chunk")
		}
		return c
	}
	c := open()
	if d, _ := q.findDownload(c.f.token, time.Now().Add(50*time.Minute)); d.file != f.ID {
		t.Fatal("a long download loses its permission")
	}
	head := make([]byte, 100<<10)
	if _, err := io.ReadFull(c, head); err != nil {
		t.Fatal(err)
	}
	c.src.(peerStream).Conn.Close() // the device is gone
	rest, err := io.ReadAll(c)
	if got := plainChunk(q, f.Chunks[0], append(head, rest...)); err != nil || !c.rest || !bytes.Equal(got, plain) {
		t.Fatal("not continued through Main", err, len(got))
	}
	c.Close()
	path := filepath.Join(dir, f.Chunks[0])
	raw, _ := os.ReadFile(path)
	raw[1000] ^= 1
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	c = open()
	defer c.Close()
	if got, err := io.ReadAll(c); err != errPeerChecksum || len(got) >= len(raw) {
		t.Fatal("damaged chunk completed", len(got), err)
	}
}

func TestPeerCooldown(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	r := peerRoute{Addr: addr, Ticket: digest([]byte("x"))}
	if _, err := r.dial(t.Context()); err == nil || err == errPeerUnreachable {
		t.Fatal(err)
	}
	if _, err := r.dial(t.Context()); err != errPeerUnreachable {
		t.Fatal("every chunk waits for a dead address again", err)
	}
	// Giving up on a task says nothing about the address.
	r.Addr = "127.0.0.1:9"
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r.dial(ctx)
	unreachable.Lock()
	defer unreachable.Unlock()
	if _, ok := unreachable.until[r.Addr]; ok {
		t.Fatal("cancelled dial blamed the address")
	}
	delete(unreachable.until, addr)
}

// One of two holders, and the emptiest destination, hang.
func TestRepairSkipsSilentDevices(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	q.peers = map[string]string{}
	dirs := map[string]string{}
	add := func(name string, free int) {
		n := storageNode(name)
		n.Peer, n.FreeDiskMiB = true, free
		dirs[name] = t.TempDir()
		p, err := listenPeer("127.0.0.1:0", dirs[name], false)
		if err != nil {
			t.Fatal(err)
		}
		q.peers[name] = p.Addr().String()
		t.Cleanup(func() { p.Close() })
		stop := keepOnline(t, s.URL, n)
		t.Cleanup(func() { close(stop) })
		if name != "silent" && name != "empty" {
			st := startStorageWithPeer(s.URL, "worker", n, dirs[name], p)
			t.Cleanup(st.stop)
			waitStores(t, q, name)
		}
	}
	add("source", 50000)
	f, err := q.upload(t.Context(), strings.NewReader(strings.Repeat("a line\n", 1000)), StoredFile{ID: "f", Name: "f", Replicas: 1}, 1<<20, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	d := f.Chunks[0]
	add("silent", 50000)
	add("empty", 90000)
	add("good", 60000)
	if err := q.addHolder(d, "silent"); err != nil {
		t.Fatal(err)
	}
	if err := q.copyBlob(d, ""); err != nil {
		t.Fatal("no copy although a device works:", err)
	}
	q.Lock()
	defer q.Unlock()
	if !slices.Contains(q.Blobs[d].Holders, "good") {
		t.Fatal(q.Blobs[d].Holders)
	}
}

func TestMeshCoordinatorBeforeStart(t *testing.T) {
	q, _ := newQueue(t)
	mesh, w := node("mesh", 1), node("w", 4)
	mesh.MeshHost, w.Profiles = true, []string{"p"} // mesh cannot run the task itself
	q.meshPeers = map[string]string{"mesh": "https://mesh.example"}
	start := time.Now()
	if _, err := q.poll(Poll{Node: mesh}, start, "k"); err != nil {
		t.Fatal(err)
	}
	root := meshGroupFor(t, q, 2)
	if root.MeshSite == nil {
		t.Fatal("a dedicated coordinator was not chosen")
	}
	delete(q.nodes, mesh.Session)
	// Right after a start of Main the coordinator may still be on its way.
	if jobs, err := q.poll(Poll{Node: w}, start, "k"); err != nil || len(jobs) != 0 {
		t.Fatal("started without its coordinator", err, len(jobs))
	}
	q.started = start.Add(-time.Hour)
	jobs, err := q.poll(Poll{Node: w}, start, "k")
	if err != nil || len(jobs) != 2 || jobs[0].MeshSite != nil {
		t.Fatal("the group keeps a dead coordinator", err, jobs)
	}
	if r, _ := q.find(root.ID); r.MeshSite != nil {
		t.Fatal("the choice was not saved")
	}
}

func TestMeshCoordinatorLostWhileRunning(t *testing.T) {
	q, _ := newQueue(t)
	mesh, w := node("mesh", 1), node("w", 4)
	mesh.MeshHost, w.Profiles = true, []string{"p"}
	q.meshPeers = map[string]string{"mesh": "https://mesh.example"}
	now := time.Now()
	if _, err := q.poll(Poll{Node: mesh}, now, "k"); err != nil {
		t.Fatal(err)
	}
	root := meshGroupFor(t, q, 2)
	if jobs, err := q.poll(Poll{Node: w}, now, "k"); err != nil || len(jobs) != 2 {
		t.Fatal(err, len(jobs))
	}
	state := func() string { r, _ := q.find(root.ID); return r.State }
	back := q.nodes[mesh.Session]
	delete(q.nodes, mesh.Session)
	q.failLostMesh(now)
	q.nodes[mesh.Session] = back
	q.failLostMesh(now.Add(meshPatience)) // it came back: the count starts over
	delete(q.nodes, mesh.Session)
	q.failLostMesh(now.Add(meshPatience + time.Second))
	if state() != "pending" {
		t.Fatal("ended a group too early")
	}
	q.failLostMesh(now.Add(2*meshPatience + time.Second))
	if r, _ := q.find(root.ID); r.State != "failed" || !strings.Contains(r.Error, "Mesh") {
		t.Fatal("the group hangs", r.State, r.Error)
	}
}

func pgExec(t *testing.T, dsn, sql string, args ...any) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresLeaderLoss(t *testing.T) {
	dsn := postgresTestURL(t)
	file := filepath.Join(t.TempDir(), "jobs.json")
	a, err := openController(t.Context(), file, dsn, "admin", "worker", true)
	if err != nil {
		t.Fatal(err)
	}
	defer a.pg.close()
	var idle string
	if err := a.pg.conn.QueryRow(t.Context(), "SHOW idle_session_timeout").Scan(&idle); err != nil || idle != "10s" {
		t.Fatal("PostgreSQL keeps the lock of a leader that vanished", idle, err)
	}
	if leaderLease >= leaderSession || leaderBeat >= leaderPause {
		t.Fatal("roles may overlap")
	}
	// The lease ends by itself, without an answer from anyone.
	old := time.Now().Add(-leaderLease)
	a.pg.verified.Store(&old)
	if a.leading() {
		t.Fatal("acts on an old answer")
	}
	if err := a.deleteOn("device", digest([]byte("x"))); err == nil || !strings.Contains(err.Error(), "не управляет") {
		t.Fatal("a former leader deletes copies:", err)
	}
	j := add(t, a, Task{Kind: "pi", Steps: 1000, Timeout: 300, Resources: Resources{1, 256}})
	if jobs, err := a.poll(Poll{Node: node("one", 1)}, time.Now(), "k"); err != nil || len(jobs) != 1 {
		t.Fatal(err, jobs)
	}
	written(a)
	if !a.leading() {
		t.Fatal("a saved change proves the role")
	}
	lost := make(chan error, 1)
	go func() { lost <- a.lead(t.Context()) }()
	type opening struct {
		q   *queue
		err error
	}
	next := make(chan opening, 1)
	go func() { q, e := openController(t.Context(), file, dsn, "admin", "worker", true); next <- opening{q, e} }()
	time.Sleep(300 * time.Millisecond)
	pgExec(t, dsn, "SELECT pg_terminate_backend($1)", a.pg.conn.PgConn().PID())
	b := <-next
	if b.err != nil {
		t.Fatal(b.err)
	}
	defer b.q.pg.close()
	if a.leading() {
		t.Fatal("two leaders")
	}
	select {
	case <-lost:
	case <-time.After(3 * time.Second):
		t.Fatal("the former leader keeps running")
	}
	// The clock of the next controller may be behind.
	b.q.started = time.Now().Add(-time.Hour)
	if jobs, err := b.q.poll(Poll{Node: node("two", 1)}, time.Now(), "k"); err != nil || len(jobs) != 0 {
		t.Fatal("the task runs twice", err, jobs)
	}
	if !b.q.heldForRecovery(j.ID, time.Now()) {
		t.Fatal("not held")
	}
	b.q.pg.close()
	// The identity file belongs to the shared folder.
	if err := os.Remove(file + ".controller"); err != nil {
		t.Fatal(err)
	}
	if q, err := openController(t.Context(), file, dsn, "admin", "worker", true); err == nil {
		q.pg.close()
		t.Fatal("accepted a folder without the identity")
	}
	if fileExists(file + ".controller") {
		t.Fatal("invented an identity")
	}
}

// A standby outlives the database, but reports a wrong setting at once.
func TestStandbyWithoutDatabase(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2500*time.Millisecond)
	defer cancel()
	file := filepath.Join(t.TempDir(), "jobs.json")
	if _, err := openController(ctx, file, "postgres://u:p@"+addr+"/db?sslmode=disable&connect_timeout=1", "admin", "worker", true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("standby gave up:", err)
	}
	if _, err := openController(t.Context(), file, "postgres://u:p@localhost:invalid/db", "admin", "worker", true); err == nil || strings.Contains(err.Error(), "u:p") {
		t.Fatal(err)
	}
}
