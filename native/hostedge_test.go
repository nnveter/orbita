package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestEdgeRules(t *testing.T) {
	q, _ := newQueue(t)
	e := Edge{Rules: []EdgeRule{{"/old/*", "/new/*", 301}, {"/away/*", "/*", 302}, {"/api/*", "/v1/*", 200}, {"/x", "https://example.com/", 308}},
		Headers: []HeaderRule{{"/*", "X-Frame-Options", "DENY"}, {"/a/*", "Server", ""}}}
	if err := validEdge(&e); err != nil {
		t.Fatal(err)
	}
	do := func(e *Edge, p string, change func(*http.Request)) (*httptest.ResponseRecorder, *http.Request, bool) {
		r := httptest.NewRequest("GET", "/s/web"+p, nil)
		if change != nil {
			change(r)
		}
		w := httptest.NewRecorder()
		return w, r, q.edge(w, r, e, "proj", "/s/web", false)
	}
	if w, _, ok := do(&e, "/old/a/b?q=1", nil); ok || w.Code != 301 || w.Header().Get("Location") != "/s/web/new/a/b?q=1" {
		t.Fatal(w.Code, w.Header())
	}
	if w, _, _ := do(&e, "/away//evil.com", nil); w.Header().Get("Location") != "/s/web/evil.com" {
		t.Fatal("a redirect must not leave the site:", w.Header().Get("Location"))
	}
	if _, r, ok := do(&e, "/api/users", nil); !ok || r.URL.Path != "/s/web/v1/users" {
		t.Fatal("rewrite", r.URL.Path)
	}
	h := http.Header{"Server": {"x"}}
	if e.setHeaders(h, "/a/b"); h.Get("X-Frame-Options") != "DENY" || h.Get("Server") != "" {
		t.Fatal(h)
	}
	for _, bad := range []EdgeRule{{"a", "/b", 301}, {"/a", "b", 301}, {"/a", "javascript:1", 301}, {"/a", "/a", 200}, {"/a", "/b", 418}, {"/a", "/b\r\nX: 1", 301}} {
		if validEdge(&Edge{Rules: []EdgeRule{bad}}) == nil {
			t.Error("accepted", bad)
		}
	}

	// Addresses.
	if w, _, ok := do(&Edge{Allow: []string{"10.0.0.0/8"}}, "/", nil); ok || w.Code != 403 {
		t.Fatal("address", w.Code)
	}
	if _, _, ok := do(&Edge{Allow: []string{"192.0.2.0/24"}}, "/", nil); !ok {
		t.Fatal("allowed address")
	}
	// Requests a minute.
	limited := &Edge{RPM: 2}
	do(limited, "/", nil)
	do(limited, "/", nil)
	if w, _, ok := do(limited, "/", nil); ok && time.Now().Second() > 0 || !ok && w.Code != 429 {
		t.Fatal("rate", w.Code)
	}
	if w, _, ok := do(&Edge{Maintenance: true, Notice: "<b>x</b>"}, "/", nil); ok || w.Code != 503 || strings.Contains(w.Body.String(), "<b>") {
		t.Fatal("maintenance", w.Code)
	}

	// Password: refused, wrong, right, then the cookie.
	gate := &Edge{Protect: "all", Password: gateHash("proj", "secret")}
	if w, _, ok := do(gate, "/page", nil); ok || w.Code != 401 {
		t.Fatal("no password", w.Code)
	}
	form := func(pass string) (*httptest.ResponseRecorder, bool) {
		r := httptest.NewRequest("POST", "/s/web/page?orbita-gate=1&a=b", strings.NewReader(url.Values{"password": {pass}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		return w, q.edge(w, r, gate, "proj", "/s/web", false)
	}
	if w, ok := form("wrong"); ok || w.Code != 401 {
		t.Fatal("wrong password", w.Code)
	}
	w, _ := form("secret")
	if w.Code != 303 || w.Header().Get("Location") != "/s/web/page?a=b" || len(w.Result().Cookies()) != 1 {
		t.Fatal("right password", w.Code, w.Header())
	}
	if _, _, ok := do(gate, "/page", func(r *http.Request) { r.AddCookie(w.Result().Cookies()[0]) }); !ok {
		t.Fatal("cookie")
	}
	if _, _, ok := do(gate, "/page", func(r *http.Request) { r.Header.Set("X-Orbita-Password", "secret") }); !ok {
		t.Fatal("header")
	}
}

func TestSiteStats(t *testing.T) {
	q, _ := newQueue(t)
	id := addService(t, q, "web", 64, 1, 0, false)
	for i := range 100 {
		w := &countWriter{ResponseWriter: httptest.NewRecorder()}
		code := 200
		if i%10 == 0 {
			code = 500
		}
		w.WriteHeader(code)
		w.Write([]byte("hello"))
		q.countRequest(id, "GET", "/", "1.2.3.4", "ua", "https://search.example/x", "me", false, w, time.Duration(i)*time.Millisecond)
	}
	v := q.statsView(id, time.Now())
	if v["Requests"] != 100 || v["ServerErrors"] != 10 || v["Bytes"] != int64(500) || v["Visitors"] != 1 || v["P50"] != 50 || v["P95"] != 100 {
		t.Fatal(v)
	}
	if p := v["Paths"].([]nameCount); len(p) != 1 || p[0].Count != 90 {
		t.Fatal(p)
	}
	q.saveStats()
	q.sites = nil
	q.loadStats()
	if v := q.statsView(id, time.Now()); v["Requests"] != 100 {
		t.Fatal("statistics lost", v["Requests"])
	}
}

func TestProjectOptions(t *testing.T) {
	if watched([]string{"apps/web"}, []string{"docs/a.md"}) || !watched([]string{"apps/web"}, []string{"apps/web/x.js"}) || !watched(nil, []string{"a"}) || !watched([]string{"a"}, nil) {
		t.Fatal("watched paths")
	}
	if validCrons([]ProjectCron{{Path: "/a", Cron: "* * * * *"}}) != nil || validCrons([]ProjectCron{{Path: "a", Cron: "* * * * *"}}) == nil || validCrons([]ProjectCron{{Path: "/a", Cron: "x"}}) == nil {
		t.Fatal("crons")
	}
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	var out map[string]string
	if err := call(s.URL, "hosting/project", "admin", projectRequest{Action: "create", Name: "web", Kind: "docker", Container: Container{Builder: "image", Image: "nginx:1.27"}, Resources: Resources{0, 64}, Replicas: 1, Env: map[string]string{"A": "1", "B": "1"}}, &out); err != nil {
		t.Fatal(err)
	}
	id := out["ID"]
	var ok any
	env, pass := map[string]string{"B": "2"}, "pw"
	if err := call(s.URL, "hosting/project", "admin", projectRequest{Action: "patch", ID: id, Patch: projectPatch{PreviewEnv: &env, Edge: &Edge{Protect: "all"}, EdgePassword: &pass, Crons: &[]ProjectCron{{Path: "/tick", Cron: "* * * * *"}}}}, &ok); err != nil {
		t.Fatal(err)
	}
	if err := call(s.URL, "hosting/project", "admin", projectRequest{Action: "hook-create", ID: id}, &ok); err != nil {
		t.Fatal(err)
	}
	q.Lock()
	p := *q.project(id)
	v := q.projectView(p)
	q.runCrons(time.Now())
	n := len(q.cronRuns)
	q.Unlock()
	if p.PreviewEnv["B"] != "2" || p.Env["A"] != "1" || v.Edge.Password != "set" || p.Edge.Password == "pw" || len(p.DeployHook) < 32 || n != 1 {
		t.Fatalf("%+v %d", p, n)
	}
	// The rule without a new password keeps the old one.
	if err := call(s.URL, "hosting/project", "admin", projectRequest{Action: "patch", ID: id, Patch: projectPatch{Edge: &Edge{Protect: "preview"}}}, &ok); err != nil {
		t.Fatal(err)
	}
	if q.project(id).Edge.Password != p.Edge.Password {
		t.Fatal("password lost")
	}
	if resp, _ := http.Post(s.URL+"/hosting/deploy/wrong", "", nil); resp.StatusCode != 404 {
		t.Fatal("wrong hook", resp.Status)
	}
	q.Lock()
	for i := range q.Deployments {
		q.Deployments[i].Created -= 60
	}
	before := len(q.Deployments)
	q.Unlock()
	if resp, _ := http.Post(s.URL+"/hosting/deploy/"+p.DeployHook, "", nil); resp.StatusCode != 200 {
		t.Fatal("hook", resp.Status)
	}
	q.Lock()
	defer q.Unlock()
	if len(q.Deployments) != before+1 {
		t.Fatal("no deployment")
	}
}

func TestReuseCodeOfATask(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	out, err := q.submit(request{Task: Task{Kind: "program", File: "a.py", Resources: Resources{1, 256}}, Binary: []byte("print(1)")}, now)
	if err != nil {
		t.Fatal(err)
	}
	first := out.(Job)
	out, err = q.submit(request{Task: Task{Kind: "program", Resources: Resources{1, 256}}, Reuse: first.ID}, now)
	if err != nil || out.(Job).Module != first.Module || out.(Job).File != "a.py" {
		t.Fatal(out, err)
	}
	if _, err = q.submit(request{Task: Task{Kind: "program", Module: first.Module, File: "a.py", Resources: Resources{1, 256}}}, now); err == nil {
		t.Fatal("code by digest alone")
	}
	if _, err = q.submit(request{Task: Task{Kind: "program", Owner: "someone", Resources: Resources{1, 256}}, Reuse: first.ID}, now); err == nil {
		t.Fatal("code of another user")
	}
}
