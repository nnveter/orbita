package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkerMesh(t *testing.T) {
	q, _ := newQueue(t)
	main := httptest.NewServer(q.api("admin", "worker"))
	defer main.Close()
	n := node("mesh", 1)
	n.MeshHost = true
	n.Profiles = []string{"p"}
	m := &meshWorker{base: main.URL, key: "worker", node: n}
	peer := httptest.NewServer(m)
	defer peer.Close()
	q.meshPeers = map[string]string{n.Name: peer.URL}
	var jobs []Job
	if err := call(main.URL, "poll", "worker", Poll{Node: n}, &jobs); err != nil {
		t.Fatal(err)
	}
	root := meshGroupFor(t, q, 2)
	if root.MeshSite == nil || root.MeshSite.Origin != peer.URL {
		t.Fatal("missing worker assignment")
	}
	other := node("other", 1)
	other.Profiles = n.Profiles
	for _, p := range []Node{other, n} {
		if err := call(main.URL, "poll", "worker", Poll{Node: p}, &jobs); err != nil || len(jobs) != 1 || jobs[0].MeshSite == nil || jobs[0].MeshSite.Origin != peer.URL {
			t.Fatal("inconsistent group", err, jobs)
		}
	}
	sendMesh := func(base, method, path, body, key string) string {
		req, _ := http.NewRequest(method, base+"/mesh/"+root.ID+path, strings.NewReader(body))
		req.Header.Set("X-Mesh-Token", key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return "error"
		}
		defer resp.Body.Close()
		if resp.StatusCode == 403 {
			return "forbidden"
		}
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	if sendMesh(peer.URL, "GET", "/kv/test", "", "bad") != "forbidden" {
		t.Fatal("unauthorized")
	}
	if got := sendMesh(main.URL, "PUT", "/kv/test", "through old Main URL", root.MeshToken); got != "" {
		t.Fatal(got)
	}
	// The limit looks the same to agents that go through Main.
	req, _ := http.NewRequest("PUT", main.URL+"/mesh/"+root.ID+"/kv/big", bytes.NewReader(make([]byte, meshMaxBody+1)))
	req.Header.Set("X-Mesh-Token", root.MeshToken)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 413 {
		t.Fatal("limit", resp, err)
	}
	m.refresh(t.Context())
	main.Close()
	if got := sendMesh(peer.URL, "GET", "/kv/test", "", root.MeshToken); got != "through old Main URL" {
		t.Fatal(got)
	}
	done := make(chan string, 2)
	for _, i := range []string{"1", "2"} {
		go func() {
			done <- sendMesh(peer.URL, "POST", "/allreduce?part="+i+"&name=step", "["+i+"]", root.MeshToken)
		}()
	}
	for range 2 {
		select {
		case got := <-done:
			if got != "[3]" {
				t.Fatal(got)
			}
		case <-time.After(4 * time.Second):
			peer.CloseClientConnections()
			t.Fatal("allreduce stalled")
		}
	}
}

func TestGatewayHostingOffline(t *testing.T) {
	q, _ := newQueue(t)
	q.gatewayKey = "edge-test"
	var offline atomic.Bool
	api := q.api("admin", "worker")
	main := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() {
			http.Error(w, "down", 503)
			return
		}
		api.ServeHTTP(w, r)
	}))
	defer main.Close()
	g := newGateway([]string{main.URL}, q.gatewayKey, time.Minute)
	edge := httptest.NewServer(g)
	defer edge.Close()
	t.Setenv("ORBITA_GATEWAYS", edge.URL)
	n := node("server", 2)
	n.Hosting = true
	stop := keepOnline(t, main.URL, n)
	defer close(stop)
	var created serviceView
	err := hostingCall(t, main.URL, "admin", "service", serviceRequest{Action: "create", Name: "demo", Kind: "static", File: "site.zip", Resources: Resources{0, 64}, Replicas: 1, Binary: zipOf(t, map[string]string{"index.html": "edge ok"})}, &created)
	if err != nil {
		t.Fatal(err)
	}
	h, err := startHosting(main.URL, "worker", n, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer h.stopAll()
	waitFor(t, "independent gateway tunnels", func() bool {
		if g.sync(t.Context()) != nil {
			return false
		}
		g.edge.Lock()
		defer g.edge.Unlock()
		info := g.edge.hosts[n.Session]
		return info != nil && len(info.tunnels) > 1 && len(g.edge.replicas) > 0
	})
	if code, _ := get(t, edge.URL+"/gateway/routes"); code != 404 {
		t.Fatal("exposed control API")
	}
	if code, _ := get(t, main.URL+"/gateway/routes"); code != 403 {
		t.Fatal("unprotected control API")
	}
	q.Lock()
	q.Services[0].Env = map[string]string{"secret": "never-export"}
	q.Unlock()
	b, _ := json.Marshal(q.gatewayTable(gatewayReport{}))
	if bytes.Contains(b, []byte("never-export")) || bytes.Contains(b, []byte(h.secret)) {
		t.Fatal("sensitive snapshot")
	}
	offline.Store(true)
	for range 3 { // one missed answer is not an outage
		if g.sync(t.Context()) == nil {
			t.Fatal("controller still available")
		}
	}
	if code, body := get(t, edge.URL+"/s/demo/"); code != 200 || body != "edge ok" {
		t.Fatal(code, body)
	}
	if code, _ := get(t, edge.URL+"/healthz"); code != 503 {
		t.Fatal("API while offline", code)
	}
	g.state.Store(&gatewayState{until: time.Now().Add(-time.Second)})
	if code, _ := get(t, edge.URL+"/s/demo/"); code != 503 {
		t.Fatal("stale routes", code)
	}
}

func TestGatewayStorage(t *testing.T) {
	old := workRoot
	workRoot = t.TempDir()
	defer func() { workRoot = old }()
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
	body := bytes.Repeat([]byte("abcd123\n"), 1<<18)
	f, err := q.upload(t.Context(), bytes.NewReader(body), StoredFile{ID: "first", Name: "data", Replicas: 1}, 1<<20, 4<<20)
	if err != nil {
		t.Fatal(err)
	}
	g := newGateway([]string{main.URL}, q.gatewayKey, time.Minute)
	if err := g.sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	edge := httptest.NewServer(g)
	defer edge.Close()
	var link map[string]string
	if err := call(edge.URL, "storage/link", "admin", map[string]string{"ID": f.ID}, &link); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		before := peerReceived.Load()
		req, _ := http.NewRequest("GET", edge.URL+link["URL"], nil)
		req.Header.Set("Range", "bytes=1048572-1048591")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 206 || !bytes.Equal(got, body[1048572:1048592]) {
			t.Fatal(err, resp.StatusCode, len(got))
		}
		if (peerReceived.Load() > before) != (i == 0) {
			t.Fatal("unexpected download path", i)
		}
		p.Close()
	}
	if code, _ := get(t, edge.URL+"/storage/download?token=bad"); code != 404 {
		t.Fatal("invalid link", code)
	}
}

func TestPostgresControllerSwitch(t *testing.T) {
	dsn := postgresTestURL(t)
	file := filepath.Join(t.TempDir(), "jobs.json")
	a, err := openController(t.Context(), file, dsn, "admin", "worker", true)
	if err != nil {
		t.Fatal(err)
	}
	defer a.pg.close()
	a.gatewayKey = "edge"
	first := httptest.NewServer(a.controllerHandler(a.api("admin", "worker")))
	defer first.Close()
	g := newGateway([]string{first.URL}, "edge", time.Minute)
	if err := g.sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	edge := httptest.NewServer(g)
	defer edge.Close()
	j := add(t, a, Task{Kind: "pi", Steps: 1000, Timeout: 300, Resources: Resources{1, 256}})
	n := node("old", 1)
	var jobs []Job
	if err := call(edge.URL, "poll", "worker", Poll{Node: n}, &jobs); err != nil || len(jobs) != 1 {
		t.Fatal(err, jobs)
	}
	type opening struct {
		q   *queue
		err error
	}
	ready := make(chan opening, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() { q, e := openController(ctx, file, dsn, "admin", "worker", true); ready <- opening{q, e} }()
	select {
	case v := <-ready:
		t.Fatal("standby failed to wait", v.err)
	case <-time.After(300 * time.Millisecond):
	}
	a.pg.close()
	b := <-ready
	if b.err != nil {
		t.Fatal(b.err)
	}
	defer b.q.pg.close()
	b.q.gatewayKey = "edge"
	second := httptest.NewServer(b.q.controllerHandler(b.q.api("admin", "worker")))
	defer second.Close()
	g.mains = append(g.mains, second.URL)
	if err := g.sync(t.Context()); err != nil || g.state.Load().origin != second.URL {
		t.Fatal("gateway did not switch", err)
	}
	if code, _ := get(t, first.URL+"/healthz"); code != 503 {
		t.Fatal("former leader still serving")
	}
	if err := call(edge.URL, "poll", "worker", Poll{Node: node("new", 1)}, &jobs); err != nil || len(jobs) > 0 {
		t.Fatal("duplicated assignment", err, jobs)
	}
	if err := call(edge.URL, "poll", "worker", Poll{Node: n, Active: []string{j.ID}}, &jobs); err != nil || len(jobs) != 1 || jobs[0].ID != j.ID {
		t.Fatal("adoption", err, jobs)
	}
	if err := call(edge.URL, "poll", "worker", Poll{Node: n, Results: map[string]Result{j.ID: {Pi: 3.14}}}, &jobs); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.q.find(j.ID); got.State != "done" || got.Pi != 3.14 {
		t.Fatal("result not recovered", got)
	}
	b.q.pg.close()
	if wrong, err := openController(t.Context(), filepath.Join(t.TempDir(), "jobs.json"), dsn, "admin", "worker", true); err == nil {
		wrong.pg.close()
		t.Fatal("different volume accepted")
	}
}
