package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func hostNode(q *queue, name string, mib int, now time.Time) string {
	session := name + "-session-0123456"
	q.nodes[session] = presence{Node: Node{Name: name, Resources: Resources{4, mib}, Hosting: true, Session: session, OS: "linux"}, Seen: now}
	return session
}

func placed(q *queue, service string) map[string]int {
	out := map[string]int{}
	for _, r := range q.replicas {
		if r.Service == service && !r.Draining {
			out[q.nodes[r.Session].Name]++
		}
	}
	return out
}

func addService(t *testing.T, q *queue, name string, mib, replicas, maxReplicas int, preview bool) string {
	t.Helper()
	s := Service{ID: "svc-" + name, Name: name, Kind: "static", Module: strings.Repeat("a", 64), Resources: Resources{0, mib},
		Replicas: replicas, MaxReplicas: maxReplicas, Preview: preview, Sleep: preview}
	q.Services = append(q.Services, s)
	q.lastHit[s.ID] = time.Now()
	return s.ID
}

// The example from the brief: two services of 64 MiB, devices of 80 MiB.
func TestPackingSpreadsServicesThatDoNotShareADevice(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	hostNode(q, "a", 80, now)
	hostNode(q, "b", 80, now)
	web := addService(t, q, "web", 64, 1, 2, false)
	api := addService(t, q, "api", 64, 1, 2, false)
	q.placeServices(now)
	pw, pa := placed(q, web), placed(q, api)
	if len(pw) != 1 || len(pa) != 1 {
		t.Fatal("each service needs one replica", pw, pa)
	}
	for n := range pw {
		if pa[n] > 0 {
			t.Fatal("two 64 MiB replicas on one 80 MiB device")
		}
	}
	// A third device gets an optional copy of one of them.
	hostNode(q, "c", 80, now)
	q.placeServices(now)
	if total := len(placed(q, web)) + len(placed(q, api)); total != 3 {
		t.Fatal("spare device should host an optional copy, replicas:", total)
	}
}

func TestMakeRoomMovesWithoutDowntime(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	big := hostNode(q, "big", 128, now)
	hostNode(q, "small", 64, now)
	x := addService(t, q, "x", 64, 1, 0, false)
	q.placeServices(now)
	// Force x onto the big device, as if it was placed there earlier.
	for _, r := range q.replicas {
		r.Session, r.State = big, "running"
	}
	z := addService(t, q, "z", 128, 1, 0, false)
	q.placeServices(now)
	if len(placed(q, z)) != 0 {
		t.Fatal("z cannot fit before x has moved")
	}
	draining, moved := 0, false
	for _, r := range q.replicas {
		if r.Service == x && r.Draining {
			draining++
		}
		if r.Service == x && !r.Draining && q.nodes[r.Session].Name == "small" {
			moved = true
			r.State = "running"
		}
	}
	if draining != 1 || !moved {
		t.Fatal("x should start on the small device while the old copy keeps serving")
	}
	q.placeServices(now)
	if placed(q, z)["big"] != 1 || placed(q, x)["small"] != 1 {
		t.Fatal("after the move z runs on big and x on small", placed(q, z), placed(q, x))
	}
}

func TestPreviewsGiveWayToProduction(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	hostNode(q, "only", 100, now)
	preview := addService(t, q, "preview", 64, 1, 1, true)
	q.placeServices(now)
	if len(placed(q, preview)) != 1 {
		t.Fatal("preview should run while there is room")
	}
	prod := addService(t, q, "prod", 64, 1, 0, false)
	q.placeServices(now)
	if len(placed(q, prod)) != 1 || len(placed(q, preview)) != 0 {
		t.Fatal("production must replace the preview", placed(q, prod), placed(q, preview))
	}
	// Previews sleep after a quiet period.
	q.Services = q.Services[:1]
	q.lastHit[preview] = now.Add(-sleepAfter - time.Minute)
	q.placeServices(now)
	if len(placed(q, preview)) != 0 {
		t.Fatal("idle preview should sleep")
	}
}

func TestDetectFrameworks(t *testing.T) {
	read := func(files map[string]string) func(string) []byte {
		return func(n string) []byte { return []byte(files[n]) }
	}
	cases := []struct {
		files map[string]string
		want  string
		kind  string
	}{
		{map[string]string{"package.json": `{"dependencies":{"next":"15"}}`, "package-lock.json": ""}, "Next.js", "app"},
		{map[string]string{"package.json": `{"devDependencies":{"vite":"6"},"scripts":{"build":"vite build"}}`}, "Vite", "static"},
		{map[string]string{"package.json": `{"scripts":{"start":"node server.js"}}`}, "Node.js", "app"},
		{map[string]string{"requirements.txt": "fastapi\nuvicorn", "main.py": ""}, "FastAPI", "app"},
		{map[string]string{"go.mod": ""}, "Go", "app"},
		{map[string]string{"index.html": ""}, "Static HTML", "static"},
	}
	for _, c := range cases {
		var files []string
		for n := range c.files {
			files = append(files, n)
		}
		p := detect(files, read(c.files))
		if p.Framework != c.want || p.Kind != c.kind {
			t.Errorf("%v: got %s/%s", files, p.Framework, p.Kind)
		}
		if p.Kind == "app" && !strings.Contains(p.Start, "$PORT") && p.Framework != "Node.js" && p.Framework != "Go" {
			t.Errorf("%s start command must use $PORT: %s", p.Framework, p.Start)
		}
	}
	if detect([]string{"package-lock.json", "package.json"}, read(map[string]string{"package.json": `{"devDependencies":{"vite":"6"}}`})).Install != "npm ci" {
		t.Error("lock file should select npm ci")
	}
}

// fakeGitHub serves the few API calls Orbita uses.
type fakeGitHub struct {
	mu       sync.Mutex
	files    map[string]string
	sha      string
	hooks    int
	statuses []string
}

func (g *fakeGitHub) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		p := r.URL.Path
		switch {
		case p == "/repos/acme/site":
			fmt.Fprint(w, `{"default_branch":"main","private":true}`)
		case strings.HasPrefix(p, "/repos/acme/site/commits/"):
			fmt.Fprintf(w, `{"sha":%q,"commit":{"message":"Первый коммит\n\nподробности","author":{"name":"Аня"}}}`, g.sha)
		case strings.HasPrefix(p, "/repos/acme/site/zipball/"):
			files := map[string]string{}
			for n, body := range g.files {
				files["acme-site-"+g.sha[:7]+"/"+n] = body
			}
			w.Write(zipOf(t, files))
		case p == "/repos/acme/site/contents/":
			var list []map[string]string
			for n := range g.files {
				list = append(list, map[string]string{"name": n, "type": "file"})
			}
			json.NewEncoder(w).Encode(list)
		case p == "/repos/acme/site/hooks" && r.Method == "POST":
			g.hooks++
			fmt.Fprint(w, `{"id":42}`)
		case strings.HasPrefix(p, "/repos/acme/site/statuses/"):
			var s map[string]string
			json.NewDecoder(r.Body).Decode(&s)
			g.statuses = append(g.statuses, s["state"])
			fmt.Fprint(w, `{}`)
		default:
			http.NotFound(w, r)
		}
	})
}

func projectCall(t *testing.T, base, key string, in projectRequest, out any) error {
	t.Helper()
	return call(base, "hosting/project", key, in, out)
}

func TestGitHubProjectBuildPreviewRollbackAndDomains(t *testing.T) {
	py := python()
	if _, err := exec.LookPath(py); err != nil {
		t.Skip("python is not installed")
	}
	gh := &fakeGitHub{sha: strings.Repeat("1", 40), files: map[string]string{"build.py": "import os, sys\nos.makedirs('out', exist_ok=True)\nopen('out/index.html','w').write('version ' + open('VERSION').read().strip())\n", "VERSION": "one"}}
	ghServer := httptest.NewServer(gh.handler(t))
	defer ghServer.Close()
	q, _ := newQueue(t)
	q.gh = newGitHub(ghServer.URL)
	q.seal = newSealer("admin")
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	var ok bool
	if err := projectCall(t, s.URL, "admin", projectRequest{Action: "settings", PublicURL: "https://cluster.test"}, &ok); err != nil {
		t.Fatal(err)
	}
	builder := Node{Resources: Resources{2, 2048}, Name: "builder", OS: osName(), Session: "builderbuilder01", Code: true, DiskMiB: 8192, FreeDiskMiB: 8192}
	host := Node{Resources: Resources{2, 512}, Name: "host", OS: osName(), Session: "hosthosthosthost", Hosting: true}
	defer close(keepOnline(t, s.URL, host))
	hs, err := startHosting(s.URL, "worker", host, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer hs.stopAll()

	var created map[string]string
	err = projectCall(t, s.URL, "admin", projectRequest{Action: "create", Name: "site", Repo: "https://github.com/acme/site", Token: "ghp_secret",
		Kind: "static", Build: py + " build.py", Output: "out", Resources: Resources{0, 32}, Replicas: 1}, &created)
	if err != nil {
		t.Fatal(err)
	}
	if gh.hooks != 1 {
		t.Fatal("webhook not created")
	}
	q.Lock()
	if strings.Contains(fmt.Sprint(q.Projects), "ghp_secret") {
		t.Error("token stored in plain text")
	}
	q.Unlock()

	build := func() {
		t.Helper()
		waitFor(t, "a build task", func() bool {
			var jobs []Job
			call(s.URL, "poll", "worker", Poll{Node: builder}, &jobs)
			for _, j := range jobs {
				if j.Kind == "build" {
					r := execute(context.Background(), j, nil, s.URL, "worker", builder)
					if r.Error != "" {
						t.Fatal(r.Error, r.Output)
					}
					call(s.URL, "poll", "worker", Poll{Node: builder, Results: map[string]Result{j.ID: r}}, &jobs)
					return true
				}
			}
			return false
		})
	}
	build()
	waitFor(t, "production site", func() bool {
		code, body := get(t, s.URL+"/s/site/")
		return code == 200 && body == "version one"
	})

	// A push to another branch makes a preview with its own address.
	gh.mu.Lock()
	gh.sha, gh.files["VERSION"] = strings.Repeat("2", 40), "two"
	gh.mu.Unlock()
	var view hostingView
	hostingCall(t, s.URL, "admin", "state", nil, &view)
	secret := ""
	q.Lock()
	secret = q.project(created["ID"]).HookSecret
	q.Unlock()
	push := func(sig string) int {
		body := []byte(`{"ref":"refs/heads/feature","after":"` + strings.Repeat("2", 40) + `","head_commit":{"message":"Новая версия","author":{"name":"Аня"}}}`)
		if sig == "" {
			mac := hmac.New(sha256.New, []byte(secret))
			mac.Write(body)
			sig = "sha256=" + hex.EncodeToString(mac.Sum(nil))
		}
		req, _ := http.NewRequest("POST", s.URL+"/hosting/github/"+created["ID"], bytes.NewReader(body))
		req.Header.Set("X-GitHub-Event", "push")
		req.Header.Set("X-Hub-Signature-256", sig)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	if push("sha256=00") != http.StatusUnauthorized {
		t.Fatal("unsigned webhook accepted")
	}
	if push("") != http.StatusAccepted {
		t.Fatal("signed webhook rejected")
	}
	build()
	var preview deploymentView
	waitFor(t, "preview deployment", func() bool {
		hostingCall(t, s.URL, "admin", "state", nil, &view)
		for _, d := range view.Projects[0].Deployments {
			if d.Target == "preview" && d.State == "ready" {
				preview = d
				return true
			}
		}
		return false
	})
	waitFor(t, "preview site", func() bool {
		code, body := get(t, s.URL+preview.URL)
		return code == 200 && body == "version two"
	})
	if _, body := get(t, s.URL+"/s/site/"); body != "version one" {
		t.Fatal("a preview must not replace production")
	}
	// The agent streamed the build log to Main while building.
	var logs struct {
		Log  string
		Size int
	}
	if err := projectCall(t, s.URL, "admin", projectRequest{Action: "logs", ID: created["ID"], Deployment: preview.ID}, &logs); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.Log, "Сборка на") || !strings.Contains(logs.Log, "ORBITA_ARTIFACT") || logs.Size == 0 {
		t.Fatal("build log was not streamed:", logs.Log)
	}

	// Promote the preview, then roll back to the first deployment.
	first := view.Projects[0].Deployments[len(view.Projects[0].Deployments)-1]
	if err := projectCall(t, s.URL, "admin", projectRequest{Action: "promote", ID: created["ID"], Deployment: preview.ID}, &ok); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "promoted version", func() bool { _, body := get(t, s.URL+"/s/site/"); return body == "version two" })
	if err := projectCall(t, s.URL, "admin", projectRequest{Action: "promote", ID: created["ID"], Deployment: first.ID}, &ok); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "rollback", func() bool { _, body := get(t, s.URL+"/s/site/"); return body == "version one" })

	// A domain sends / and /api to different projects; Main is the gateway.
	api := zipOf(t, map[string]string{"api/index.html": "api home", "api/v1/index.html": "api v1"})
	var apiProject map[string]string
	if err := projectCall(t, s.URL, "admin", projectRequest{Action: "create", Name: "api", Kind: "static", Binary: api, File: "api.zip", Resources: Resources{0, 32}, Replicas: 1}, &apiProject); err != nil {
		t.Fatal(err)
	}
	for _, r := range []projectRequest{
		{Action: "domain-add", ID: created["ID"], Domain: "example.test", Prefix: "/"},
		{Action: "domain-add", ID: apiProject["ID"], Domain: "example.test", Prefix: "/api", Strip: true},
		{Action: "domain-verify", ID: created["ID"], Domain: "example.test", Force: true},
	} {
		if err := projectCall(t, s.URL, "admin", r, &ok); err != nil {
			t.Fatal(err)
		}
	}
	viaDomain := func(p string) string {
		req, _ := http.NewRequest("GET", s.URL+p, nil)
		req.Host = "example.test"
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	waitFor(t, "routes on the shared domain", func() bool {
		return viaDomain("/") == "version one" && viaDomain("/api/") == "api home" && viaDomain("/api/v1/") == "api v1"
	})
	gh.mu.Lock()
	defer gh.mu.Unlock()
	if !strings.Contains(strings.Join(gh.statuses, ","), "success") {
		t.Error("commit statuses were not reported", gh.statuses)
	}
}

func osName() string { return runtime.GOOS }
