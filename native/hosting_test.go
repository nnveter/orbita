package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func hostingCall(t *testing.T, base, key, path string, in, out any) error {
	t.Helper()
	return call(base, "hosting/"+path, key, in, out)
}

func keepOnline(t *testing.T, base string, nodes ...Node) chan struct{} {
	stop := make(chan struct{})
	go func() {
		for {
			for _, n := range nodes {
				var jobs []Job
				call(base, "poll", "worker", Poll{Node: n}, &jobs)
			}
			select {
			case <-stop:
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
	}()
	return stop
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	start := time.Now()
	defer func() { t.Logf("%s: %s", what, time.Since(start).Round(time.Millisecond)) }()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("timed out waiting for " + what)
}

func TestHostingTunnelDirectAndFailover(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	a := Node{Resources: Resources{2, 1024}, Name: "alpha", OS: "linux", Session: "alphaalphaalpha1", Hosting: true}
	b := Node{Resources: Resources{2, 1024}, Name: "beta", OS: "linux", Session: "betabetabetabeta", Hosting: true}
	stopA := keepOnline(t, s.URL, a)
	// beta comes online later: until then the site can only go to alpha,
	// whose tunnel is checked first.

	site := zipOf(t, map[string]string{"site/index.html": "hello from orbita", "site/app.js": "console.log(1)"})
	var created serviceView
	err := hostingCall(t, s.URL, "admin", "service", serviceRequest{Action: "create", Name: "demo", Kind: "static", File: "site.zip",
		Resources: Resources{0, 64}, Replicas: 1, Binary: site}, &created)
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := get(t, s.URL+"/s/demo/"); code != http.StatusServiceUnavailable {
		t.Fatal("service without a running replica must answer 503, got", code)
	}
	if code, _ := get(t, s.URL+"/s/nothing/"); code != http.StatusNotFound {
		t.Fatal("unknown service must answer 404")
	}

	// alpha has no open port: traffic goes through its tunnel.
	ha, err := startHosting(s.URL, "worker", a, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer ha.stopAll()
	waitFor(t, "the site through the tunnel", func() bool {
		code, body := get(t, s.URL+"/s/demo/")
		return code == 200 && body == "hello from orbita"
	})
	if code, _ := get(t, s.URL+"/s/demo/app.js"); code != 200 {
		t.Fatal("nested file", code)
	}
	if resp, err := http.Get(s.URL + "/s/demo"); err != nil || resp.Request.URL.Path != "/s/demo/" {
		t.Fatal("prefix without slash must redirect", err)
	}

	// beta listens locally, so Main can reach it directly.
	stopB := keepOnline(t, s.URL, b)
	defer close(stopB)
	hb, err := startHosting(s.URL, "worker", b, "127.0.0.1:0", "")
	if err != nil {
		t.Fatal(err)
	}
	defer hb.stopAll()
	waitFor(t, "direct access check of beta", func() bool {
		q.Lock()
		defer q.Unlock()
		h := q.hosts[b.Session]
		return h != nil && h.Direct != ""
	})
	var ok bool
	if err := hostingCall(t, s.URL, "admin", "service", serviceRequest{Action: "scale", ID: created.ID, Replicas: 2}, &ok); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "two running replicas", func() bool {
		var v hostingView
		hostingCall(t, s.URL, "admin", "state", nil, &v)
		return len(v.Services) == 1 && v.Services[0].Running == 2
	})

	// alpha disappears: its replica must move and the site keep working.
	// Let the last poll of alpha finish, so it cannot bring alpha back.
	close(stopA)
	ha.stopAll()
	time.Sleep(700 * time.Millisecond)
	q.Lock()
	delete(q.nodes, a.Session)
	q.dropHost(a.Session)
	q.Unlock()
	if err := hostingCall(t, s.URL, "admin", "service", serviceRequest{Action: "scale", ID: created.ID, Replicas: 1}, &ok); err != nil {
		t.Fatal(err)
	}
	q.Lock()
	q.placeServices(time.Now())
	for _, r := range q.replicas {
		if r.Session == a.Session {
			t.Error("replica left on a lost device")
		}
	}
	q.Unlock()
	waitFor(t, "the site through beta only", func() bool {
		code, body := get(t, s.URL+"/s/demo/")
		return code == 200 && body == "hello from orbita"
	})
	var v hostingView
	hostingCall(t, s.URL, "admin", "state", nil, &v)
	if len(v.Services[0].Items) != 1 || v.Services[0].Items[0].Device != "beta" || v.Services[0].Items[0].Route != "direct" {
		t.Fatalf("%+v", v.Services[0].Items)
	}
}

func TestInvitesQuotasAndIsolation(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	n := Node{Resources: Resources{4, 4096}, Name: "shared-pc", OS: "linux", Session: "sharedsharedshar", Hosting: true}
	defer close(keepOnline(t, s.URL, n))

	var inv map[string]string
	if err := hostingCall(t, s.URL, "admin", "admin", hostingAdmin{Action: "invite", Note: "друг", Quota: Quota{Access: []string{"hosting"}, Services: 1, Replicas: 1, CPU: 1, MiB: 512}, Days: 7, MaxUses: 1}, &inv); err != nil {
		t.Fatal(err)
	}
	var joined map[string]string
	join := func(name string) error {
		b, _ := json.Marshal(map[string]string{"Code": inv["Code"], "Name": name})
		resp, err := http.Post(s.URL+"/hosting/join", "application/json", bytes.NewReader(b))
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			msg, _ := io.ReadAll(resp.Body)
			return &httpError{string(msg)}
		}
		return json.NewDecoder(resp.Body).Decode(&joined)
	}
	if err := join("Аня"); err != nil {
		t.Fatal(err)
	}
	if join("Боря") == nil {
		t.Fatal("a single-use invite worked twice")
	}
	user := joined["Token"]
	var who map[string]any
	if hostingCall(t, s.URL, user, "whoami", nil, &who) != nil || who["Role"] != "tenant" {
		t.Fatal("tenant login", who)
	}
	var st struct {
		Keys    []string
		Nodes   []nodeStatus
		Account *tenantAccount
	}
	if err := call(s.URL, "status", user, nil, &st); err != nil || len(st.Keys) != 0 || st.Account == nil || st.Account.Name != "Аня" {
		t.Fatal("a user sees a filtered status", err, st)
	}
	if call(s.URL, "action", user, request{Action: "issue"}, &who) == nil {
		t.Fatal("a tenant reached the admin API")
	}
	if call(s.URL, "action", user, request{Action: "purge"}, &who) == nil {
		t.Fatal("a hosting-only user used computation")
	}
	var ok bool
	if hostingCall(t, s.URL, user, "admin", hostingAdmin{Action: "share", Name: "shared-pc", Shared: true}, &ok) == nil {
		t.Fatal("a tenant used an admin action")
	}

	app := zipOf(t, map[string]string{"index.html": "tenant site"})
	var mine serviceView
	if err := hostingCall(t, s.URL, user, "service", serviceRequest{Action: "create", Name: "anya", Kind: "static", File: "a.zip", Resources: Resources{0, 256}, Replicas: 1, Binary: app}, &mine); err != nil {
		t.Fatal(err)
	}
	err := hostingCall(t, s.URL, user, "service", serviceRequest{Action: "create", Name: "anya2", Kind: "static", File: "a.zip", Resources: Resources{0, 128}, Replicas: 1, Binary: app}, &mine)
	if err == nil || !strings.Contains(err.Error(), "квота") && !strings.Contains(err.Error(), "квот") {
		t.Fatal("quota not enforced:", err)
	}
	if hostingCall(t, s.URL, user, "service", serviceRequest{Action: "scale", ID: mine.ID, Replicas: 2}, &ok) == nil {
		t.Fatal("scale beyond the replica quota")
	}

	// The admin's own service is invisible and untouchable for the tenant.
	var adminSvc serviceView
	if err := hostingCall(t, s.URL, "admin", "service", serviceRequest{Action: "create", Name: "admin-site", Kind: "static", File: "a.zip", Resources: Resources{0, 64}, Replicas: 1, Binary: app}, &adminSvc); err != nil {
		t.Fatal(err)
	}
	if hostingCall(t, s.URL, user, "service", serviceRequest{Action: "delete", ID: adminSvc.ID}, &ok) == nil {
		t.Fatal("tenant deleted the admin's service")
	}
	var view hostingView
	hostingCall(t, s.URL, user, "state", nil, &view)
	if len(view.Services) != 1 || view.Services[0].Name != "anya" || view.Usage.Services != 1 || len(view.Tenants) != 0 {
		t.Fatalf("tenant view leaks: %+v", view)
	}

	// Tenant services wait until the admin opens a device to them.
	q.Lock()
	q.placeServices(time.Now())
	placed := 0
	for _, r := range q.replicas {
		if r.Service == mine.ID {
			placed++
		}
	}
	q.Unlock()
	if placed != 0 {
		t.Fatal("tenant service placed on a device that is not shared")
	}
	if err := hostingCall(t, s.URL, "admin", "admin", hostingAdmin{Action: "share", Name: "shared-pc", Shared: true}, &ok); err != nil {
		t.Fatal(err)
	}
	q.Lock()
	for _, r := range q.replicas {
		if r.Service == mine.ID {
			placed++
		}
	}
	q.Unlock()
	if placed != 1 {
		t.Fatal("tenant service not placed after sharing")
	}

	// Suspending the user stops the service.
	var full hostingView
	hostingCall(t, s.URL, "admin", "state", nil, &full)
	tid := full.Tenants[0].ID
	if err := hostingCall(t, s.URL, "admin", "admin", hostingAdmin{Action: "tenant", ID: tid, Quota: full.Tenants[0].Quota, Suspended: true}, &ok); err != nil {
		t.Fatal(err)
	}
	q.Lock()
	for _, r := range q.replicas {
		if r.Service == mine.ID {
			t.Error("suspended user still runs a replica")
		}
	}
	q.Unlock()
	if hostingCall(t, s.URL, user, "service", serviceRequest{Action: "start", ID: mine.ID}, &ok) == nil {
		t.Fatal("suspended user changed a service")
	}
}

type httpError struct{ msg string }

func (e *httpError) Error() string { return e.msg }

func TestServiceValidation(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	admin := role{admin: true}
	bin := []byte("print(1)")
	cases := []serviceRequest{
		{Action: "create", Name: "Bad_Name", Kind: "app", File: "a.py", Resources: Resources{0, 128}, Replicas: 1, Binary: bin},
		{Action: "create", Name: "ok", Kind: "docker", File: "a.py", Resources: Resources{0, 128}, Replicas: 1, Binary: bin},
		{Action: "create", Name: "ok", Kind: "app", File: "a.zip", Resources: Resources{0, 128}, Replicas: 1, Binary: bin},
		{Action: "create", Name: "ok", Kind: "app", File: "a.py", Resources: Resources{0, 128}, Replicas: 0, Binary: bin},
		{Action: "create", Name: "ok", Kind: "app", File: "a.py", Resources: Resources{0, 128}, Replicas: 1, Binary: bin, Env: map[string]string{"BAD-KEY": "x"}},
		{Action: "create", Name: "ok", Kind: "app", File: "a.py", Resources: Resources{0, 128}, Replicas: 1},
	}
	for i, c := range cases {
		if _, err := lockedChange(q, admin, c, now); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
	if _, err := lockedChange(q, admin, serviceRequest{Action: "create", Name: "ok", Kind: "app", File: "a.py", Resources: Resources{0, 128}, Replicas: 1, Binary: bin, Env: map[string]string{"MODE": "prod"}}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := lockedChange(q, admin, serviceRequest{Action: "create", Name: "ok", Kind: "app", File: "a.py", Resources: Resources{0, 128}, Replicas: 1, Binary: bin}, now); err == nil {
		t.Fatal("duplicate name accepted")
	}
}

func TestHostedAppGetsPortAndRestartsInPlace(t *testing.T) {
	py := python()
	if _, err := exec.LookPath(py); err != nil {
		t.Skip("python is not installed")
	}
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	n := Node{Resources: Resources{2, 1024}, Name: "app-host", OS: "linux", Session: "apphostapphost01", Hosting: true}
	defer close(keepOnline(t, s.URL, n))
	app := zipOf(t, map[string]string{"app.py": `import os, http.server, socketserver
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        body = (os.environ["GREETING"] + " " + self.headers.get("X-Forwarded-Prefix", "")).encode()
        self.send_response(200); self.end_headers(); self.wfile.write(body)
    def log_message(self, *a): pass
socketserver.TCPServer.allow_reuse_address = True
socketserver.TCPServer(("127.0.0.1", int(os.environ["PORT"])), H).serve_forever()
`})
	var svc serviceView
	if err := hostingCall(t, s.URL, "admin", "service", serviceRequest{Action: "create", Name: "api", Kind: "app", File: "app.zip", Command: py + " app.py --port $PORT",
		Env: map[string]string{"GREETING": "привет"}, Resources: Resources{0, 128}, Replicas: 1, Binary: app}, &svc); err != nil {
		t.Fatal(err)
	}
	h, err := startHosting(s.URL, "worker", n, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer h.stopAll()
	waitFor(t, "the app", func() bool {
		code, body := get(t, s.URL+"/s/api/hello")
		return code == 200 && body == "привет /s/api"
	})
	var ok bool
	if err := hostingCall(t, s.URL, "admin", "service", serviceRequest{Action: "update", ID: svc.ID, Kind: "app", Command: py + " app.py", Env: map[string]string{"GREETING": "hello"}, Resources: Resources{0, 128}, Replicas: 1}, &ok); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "new settings after an in-place restart", func() bool {
		code, body := get(t, s.URL+"/s/api/")
		return code == 200 && strings.HasPrefix(body, "hello")
	})
}

func TestFailedReplicaMovesAway(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	for _, name := range []string{"one", "two"} {
		q.nodes[name+"-session-xyz"] = presence{Node: Node{Name: name, Resources: Resources{2, 1024}, Hosting: true, Session: name + "-session-xyz"}, Seen: now}
	}
	if _, err := lockedChange(q, role{admin: true}, serviceRequest{Action: "create", Name: "x", Kind: "static", File: "i.html", Resources: Resources{0, 64}, Replicas: 1, Binary: []byte("hi")}, now); err != nil {
		t.Fatal(err)
	}
	var first *replica
	for _, r := range q.replicas {
		first = r
	}
	first.State = "failed"
	q.placeServices(now)
	for _, r := range q.replicas {
		if r.Session == first.Session || r.ID == first.ID {
			t.Fatal("failed replica was not moved to the other device")
		}
	}
}

// lockedChange calls changeService as the API does, with q locked.
func lockedChange(q *queue, who role, a serviceRequest, now time.Time) (any, error) {
	q.Lock()
	defer q.Unlock()
	return q.changeService(who, a, now)
}
