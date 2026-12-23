package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPeerCandidates(t *testing.T) {
	q, _ := newQueue(t)
	n := presence{Node: node("pc", 1), IP: "203.0.113.7"}
	n.Peer, n.PeerPort = true, 8791
	n.PeerAddrs = []string{"192.168.1.5", "127.0.0.1", "169.254.1.1", "224.0.0.1", "fe80::1", "nonsense", "172.17.0.1", "0.0.0.0"}
	want := []string{"192.168.1.5:8791", "203.0.113.7:8791", "172.17.0.1:8791"}
	if got := q.peerAddrs(n); !slices.Equal(got, want) {
		t.Fatal(got)
	}
	q.peers = map[string]string{"pc": "10.0.0.1:1"}
	if got := q.peerAddrs(n); !slices.Equal(got, []string{"10.0.0.1:1"}) {
		t.Fatal("the administrator's address is final", got)
	}
	q.peers, q.Settings.Peer = nil, "off"
	if q.peerAddrs(n) != nil || q.peerOn() {
		t.Fatal("switched off")
	}
	q.Settings.Peer = "on"
	q.Agents = map[string]AgentSettings{"other": {Peer: "off"}}
	if q.peerMode("pc") != "on" || q.peerMode("other") != "off" {
		t.Fatal("the device's own setting")
	}
}

// The agent follows the panel, but not against its owner.
func TestExchangeSwitch(t *testing.T) {
	old := workRoot
	workRoot = t.TempDir()
	defer func() { workRoot = old }()
	st := startStorage("http://127.0.0.1:1", "k", node("pc", 1), t.TempDir())
	defer st.stop()
	a := &agent{node: node("pc", 1), storer: st, mesh: &meshWorker{}}
	if a.applyPeer(""); a.node.Peer || a.node.PeerPort != 0 {
		t.Fatal("on without asking")
	}
	a.applyPeer("on")
	first := st.peer.Load()
	if first == nil || !a.node.Peer || a.node.PeerPort == 0 || a.node.PeerPin != first.pin || !a.node.PeerRelay || !a.node.MeshAuto {
		t.Fatal("not on", a.node)
	}
	if a.applyPeer("on"); st.peer.Load() != first {
		t.Fatal("reopened for nothing")
	}
	r := peerRoute{Addr: "127.0.0.1:1", More: []string{first.Addr().String()}, Pin: first.pin}
	r.More[0] = "127.0.0.1" + r.More[0][strings.LastIndex(r.More[0], ":"):]
	if got := r.check(t.Context()); !strings.HasPrefix(got, "OK ") {
		t.Fatal("second address not used:", got)
	}
	r.Pin = digest([]byte("other"))
	if got := r.check(t.Context()); got != "FAIL" {
		t.Fatal("wrong certificate:", got)
	}
	if a.applyPeer("off"); st.peer.Load() != nil || a.node.Peer || a.node.PeerPort != 0 {
		t.Fatal("not off")
	}
	a.peerLaunch.denied = true
	if a.applyPeer("on"); a.node.Peer || st.peer.Load() != nil {
		t.Fatal("against the owner of the device")
	}
}

// Programs talk to their agent; the message goes over the pinned connection
// or, when the leader cannot be reached, through Main and its tunnel.
func TestMeshWithoutSetup(t *testing.T) {
	old := workRoot
	workRoot = t.TempDir()
	defer func() { workRoot = old }()
	q, _ := newQueue(t)
	main := httptest.NewServer(q.api("admin", "worker"))
	defer main.Close()
	lead := storageNode("lead")
	lead.Profiles = []string{"p"}
	m := &meshWorker{base: main.URL, key: "worker", node: lead}
	p, err := listenPeer("127.0.0.1:0", t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	p.mesh.Store(m)
	q.peers = map[string]string{"lead": p.Addr().String()}
	lead.Peer, lead.MeshAuto, lead.PeerPin, lead.PeerPort = true, true, p.pin, 1
	stop := keepOnline(t, main.URL, lead)
	defer close(stop)
	st := startStorageWithPeer(main.URL, "worker", lead, t.TempDir(), p)
	st.mesh.Store(m)
	defer st.stop()
	waitStores(t, q, "lead")
	if root := meshGroupFor(t, q, 2); root.MeshSite != nil {
		t.Fatal("a port nobody tried leads a group")
	}
	q.Lock()
	q.peerLinks = map[string]peerLink{"lead": {Tried: 1, OK: 1}}
	q.Unlock()
	root := meshGroupFor(t, q, 2)
	if root.MeshSite == nil || root.MeshSite.Origin != "" || root.MeshSite.Name != "lead" {
		t.Fatal(root.MeshSite)
	}
	put := func(base, body string) int {
		req, _ := http.NewRequest("PUT", base+"/mesh/"+root.ID+"/kv/k", strings.NewReader(body))
		req.Header.Set("X-Mesh-Token", root.MeshToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	stored := func() string {
		m.mu.Lock()
		defer m.mu.Unlock()
		g := m.groups[root.ID]
		if g == nil {
			return ""
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		return string(g.kv["k"])
	}
	part := Job{Parent: root.ID, MeshSite: root.MeshSite}
	n := node("part", 1)
	n.Peer = true
	gate, closeGate, err := openMeshGate(main.URL, n, part)
	if err != nil {
		t.Fatal(err)
	}
	before := q.mainBytes.Load()
	if code := put(gate, "direct"); code != 204 || stored() != "direct" || q.mainBytes.Load() != before {
		t.Fatal("direct", code, stored())
	}
	if code := put(gate, strings.Repeat("x", meshMaxBody+1)); code != 413 {
		t.Fatal("limit", code)
	}
	closeGate()
	if code := put(gate, "late"); code != 404 {
		t.Fatal("the gate stays open after the part", code)
	}
	p.Listener.Close() // the port is shut, the tunnel to Main works
	gate, closeGate, err = openMeshGate(main.URL, n, part)
	if err != nil {
		t.Fatal(err)
	}
	defer closeGate()
	if code := put(gate, "through Main"); code != 204 || stored() != "through Main" {
		t.Fatal("tunnel", code, stored())
	}
	// Agents of earlier versions know Main's address only.
	if code := put(main.URL, "old agent"); code != 204 || stored() != "old agent" {
		t.Fatal("old agent", code, stored())
	}
	unreachable.Lock()
	clear(unreachable.until)
	unreachable.Unlock()
}

func TestMeshRepeatsItself(t *testing.T) {
	q, _ := newQueue(t)
	mesh, w := node("mesh", 1), node("w", 4)
	mesh.MeshHost, w.Profiles = true, []string{"p"}
	q.meshPeers = map[string]string{"mesh": "https://mesh.example"}
	now := time.Now()
	q.poll(Poll{Node: mesh}, now, "k")
	root := meshGroupFor(t, q, 2)
	for i := range q.Jobs {
		q.Jobs[i].Retries = 1
	}
	if jobs, _ := q.poll(Poll{Node: w}, now, "k"); len(jobs) != 2 {
		t.Fatal(len(jobs))
	}
	delete(q.nodes, mesh.Session)
	q.failLostMesh(now)
	q.failLostMesh(now.Add(meshPatience + time.Second))
	var again []Job
	for _, j := range q.Jobs {
		if j.Plan != nil && j.ID != root.ID {
			again = append(again, j)
		}
	}
	if len(again) != 1 || again[0].Retries != 0 || again[0].MeshToken == root.MeshToken || again[0].State != "pending" {
		t.Fatal("no repeat", again)
	}
}

func TestMeshRepeatsAfterErrors(t *testing.T) {
	q, _ := newQueue(t)
	q.started = time.Now().Add(-time.Hour)
	now := time.Now()
	site := &meshSite{Binding: "gone", Name: "lead"}
	q.Jobs = []Job{
		{ID: "r", State: "failed", Finished: now.Unix(), Plan: &Plan{Mesh: true, Parts: 1}, MeshSite: site, Task: Task{Kind: "local", Profile: "p", Retries: 1}},
		{ID: "p", Parent: "r", Index: 1, State: "failed", Task: Task{Kind: "local", Profile: "p", Retries: 1}},
	}
	q.failLostMesh(now)
	q.failLostMesh(now)
	n := 0
	for _, j := range q.Jobs {
		if j.Plan != nil && j.State == "pending" {
			n++
		}
	}
	if n != 1 {
		t.Fatal("repeats", n)
	}
}

func TestGatewayKeys(t *testing.T) {
	q, _ := newQueue(t)
	q.chunkMaster = []byte("master")
	out, err := q.action(request{Action: "gateway-issue", Task: Task{Name: "gw"}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	k := out.(map[string]string)["Token"]
	if name, ok := q.gatewayName(k); !ok || name != "gw" {
		t.Fatal(name, ok)
	}
	for _, bad := range []string{"", "x", q.GatewayKeys[0].Hash} {
		if _, ok := q.gatewayName(bad); ok {
			t.Fatal("accepted", bad)
		}
	}
	if _, err := q.action(request{Action: "gateway-issue", Task: Task{Name: "gw"}}, time.Now()); err == nil {
		t.Fatal("same name twice")
	}
	table := q.gatewayTable(gatewayReport{Gateway: "1", Name: "gw", URL: "https://gw.example", Direct: 5})
	g := newGateway([]string{"http://127.0.0.1:1"}, k, time.Minute)
	table.Controllers = []string{"https://main-b.example", "https://main-b.example", "javascript:1"}
	g.install("", table, time.Now())
	if len(g.mains) != 2 || g.mains[1] != "https://main-b.example" {
		t.Fatal(g.mains)
	}
	// One sign in to a closed site is enough for Main and every gateway.
	if g.edge.gateToken("p", "x") != q.gateToken("p", "x") {
		t.Fatal("cookies differ")
	}
	if urls := q.gatewayURLs(); len(urls) != 1 || q.controlView(time.Now()).Flow.Direct != 5 {
		t.Fatal(urls, q.flow)
	}
	now := time.Now()
	q.gateways["https://gw.example"].Seen = now.Add(-gatewayQuiet - time.Second)
	q.watchNetwork(now)
	if v := q.controlView(now); !v.Gateways[0].Lost {
		t.Fatal("silence not noticed")
	}
	q.gatewayTable(gatewayReport{Gateway: "2", Name: "gw", URL: "https://gw.example"})
	if v := q.controlView(now); len(v.Gateways) != 1 || v.Gateways[0].Lost {
		t.Fatal("a restarted gateway is the same one")
	}
	if _, err := q.action(request{Action: "gateway-revoke", Task: Task{Name: "gw"}}, now); err != nil {
		t.Fatal(err)
	}
	if _, ok := q.gatewayName(k); ok || len(q.gateways) != 0 {
		t.Fatal("not revoked")
	}
	// The journal is written in the background: the loss and the return.
	for range 200 {
		if b, _ := os.ReadFile(q.file + ".audit.log"); bytes.Count(b, []byte("\n")) >= 2 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("events are missing in the journal")
}

func TestPostgresMembers(t *testing.T) {
	dsn := postgresTestURL(t)
	defer func() { self = member{} }()
	file := filepath.Join(t.TempDir(), "jobs.json")
	self = member{ID: "a", Host: "main-a", URL: "https://main-a.example", Version: version}
	a, err := openController(t.Context(), file, dsn, "admin", "worker", true)
	if err != nil || a.tookFrom != "" {
		t.Fatal(err)
	}
	self = member{ID: "b", Host: "main-b", URL: "https://main-b.example", Version: version}
	signStandby(t.Context(), dsn)
	b := self
	self = member{ID: "a", Host: "main-a", URL: "https://main-a.example", Version: version}
	a.listMembers()
	if len(a.members) != 2 || a.standbys() != 1 || a.members[0].State != "leader" || a.members[1].URL != b.URL {
		t.Fatal(a.members)
	}
	if v := a.gatewayTable(gatewayReport{}); len(v.Controllers) != 2 {
		t.Fatal(v.Controllers)
	}
	a.pg.close()
	self = b
	next, err := openController(t.Context(), file, dsn, "admin", "worker", true)
	if err != nil {
		t.Fatal(err)
	}
	defer next.pg.close()
	if next.tookFrom != "main-a" {
		t.Fatal("whom did it replace?", next.tookFrom)
	}
	if next.listMembers(); len(next.members) != 2 || next.members[1].State != "leader" || next.members[0].State != "standby" {
		t.Fatal(next.members)
	}
}
