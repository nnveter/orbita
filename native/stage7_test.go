package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func keepCall(t *testing.T, url, key string, a keepRequest, out any) error {
	t.Helper()
	if out == nil {
		out = new(any)
	}
	return hostingCall(t, url, key, "keep", a, out)
}

type hostStand struct {
	t   *testing.T
	q   *queue
	url string
	n   Node
	h   *hoster
	k   *keeper
}

// newHostStand is a cluster with a real hosting agent.
func newHostStand(t *testing.T, name string) *hostStand {
	t.Helper()
	old := workRoot
	workRoot = t.TempDir()
	t.Cleanup(func() { workRoot = old })
	q, url := newMain(t)
	s := &hostStand{t: t, q: q, url: url}
	s.join(name)
	return s
}

func (s *hostStand) join(name string) {
	s.t.Helper()
	s.n = Node{Resources: Resources{4, 4096}, Name: name, OS: osName(), Session: strings.Repeat(name, 16)[:16], Hosting: true, Level: agentLevel, DiskMiB: 50000, FreeDiskMiB: 50000, Builders: []string{"image", "dockerfile"}}
	stop := keepOnline(s.t, s.url, s.n)
	h, err := startHosting(s.url, "worker", s.n, "", "")
	if err != nil {
		s.t.Fatal(err)
	}
	s.h = h
	waitFor(s.t, "the device", func() bool {
		s.q.Lock()
		defer s.q.Unlock()
		return s.q.nodes[s.n.Session].Name == name && s.q.hosts[s.n.Session] != nil
	})
	k := newKeeper(s.url, "worker", s.n, func() *hoster { return h })
	s.k = k
	node := s.n
	quit := make(chan struct{})
	go func() {
		for {
			select {
			case <-quit:
				return
			case <-time.After(200 * time.Millisecond):
				var cfg agentConfig
				if call(s.url, "config", "worker", Poll{Node: node}, &cfg) == nil {
					k.follow(cfg.Keep)
				}
			}
		}
	}()
	s.t.Cleanup(func() { close(quit); k.follow(nil); h.stopAll(); close(stop) })
}

func (s *hostStand) project(a projectRequest) string {
	s.t.Helper()
	a.Action = "create"
	var out map[string]string
	if err := projectCall(s.t, s.url, "admin", a, &out); err != nil {
		s.t.Fatal(err)
	}
	return out["ID"]
}

func (s *hostStand) act(a projectRequest) {
	s.t.Helper()
	if err := projectCall(s.t, s.url, "admin", a, new(any)); err != nil {
		s.t.Fatal(a.Action, err)
	}
}

func (s *hostStand) proj(id string) Project {
	s.q.Lock()
	defer s.q.Unlock()
	return *s.q.project(id)
}

func TestGradualPublicationAndRollback(t *testing.T) {
	s := newHostStand(t, "web")
	page := func(text string) []byte { return zipOf(t, map[string]string{"index.html": text}) }
	id := s.project(projectRequest{Name: "site", Kind: "static", Resources: Resources{0, 32}, Replicas: 1, Binary: page("old")})
	url := s.url + "/s/site/"
	body := func(c *http.Client) string {
		resp, err := c.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	waitFor(t, "the first version", func() bool { return body(http.DefaultClient) == "old" })
	good := s.proj(id).Production
	s.act(projectRequest{Action: "rollout", ID: id, Rollout: Rollout{On: true, Steps: []int{25, 50, 100}, StepMinutes: 1, Guard: Guard{On: true, ErrorPct: 10, P95MS: 1000, HealthFails: 3, MinRequests: 20, WindowMin: 5}}})
	s.act(projectRequest{Action: "deploy", ID: id, Binary: page("new")})
	waitFor(t, "the share of the new version", func() bool {
		p := s.proj(id)
		if p.Canary == nil {
			return false
		}
		s.q.Lock()
		defer s.q.Unlock()
		return len(s.q.routes(s.q.service("c-"+id))) > 0
	})
	if p := s.proj(id); p.Production != good || p.Canary.Percent != 25 {
		t.Fatalf("%+v", p.Canary)
	}
	share := 0
	for range 400 {
		if body(http.DefaultClient) == "new" {
			share++
		}
	}
	if share < 60 || share > 145 { // 100 ± 5 sigma
		t.Fatal("a quarter of 400 visitors:", share)
	}
	// One visitor keeps seeing one version.
	for range 5 {
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar}
		first := body(c)
		for range 10 {
			if body(c) != first {
				t.Fatal("a visitor jumps between versions")
			}
		}
	}
	// The step goes on by itself while everything is fine.
	s.q.Lock()
	s.q.watchRollouts(time.Now().Add(61 * time.Second))
	s.q.Unlock()
	if p := s.proj(id); p.Canary == nil || p.Canary.Percent != 50 {
		t.Fatalf("%+v %+v", p.Canary, p.RolloutLog)
	}
	// Errors of the new version return the traffic.
	bad := s.proj(id).Canary.Deployment
	s.q.Lock()
	for range 60 {
		s.q.countVersion("c-"+id, 500, 10, time.Now())
	}
	s.q.watchRollouts(time.Now())
	s.q.Unlock()
	p := s.proj(id)
	last := p.RolloutLog[len(p.RolloutLog)-1]
	if p.Canary != nil || p.Production != good || last.What != "rollback" || last.Deployment != bad || !strings.Contains(last.Reason, "ошибок") {
		t.Fatalf("%+v", p.RolloutLog)
	}
	for range 30 {
		if body(http.DefaultClient) != "old" {
			t.Fatal("visitors still see the bad version")
		}
	}
	// By hand: 5, 100, finish; then slow answers after the switch bring the
	// previous version back.
	s.act(projectRequest{Action: "canary-start", ID: id, Deployment: bad, Percent: 5})
	s.act(projectRequest{Action: "canary-set", ID: id, Percent: 100})
	s.act(projectRequest{Action: "canary-finish", ID: id})
	if p = s.proj(id); p.Production != bad || p.Previous != good {
		t.Fatalf("%+v", p)
	}
	s.q.Lock()
	s.q.versions = nil
	for range 5 { // too few to judge
		s.q.countVersion("p-"+id, 200, 5000, time.Now())
	}
	s.q.watchRollouts(time.Now())
	early := s.q.project(id).Production
	for range 40 {
		s.q.countVersion("p-"+id, 200, 5000, time.Now())
	}
	s.q.watchRollouts(time.Now())
	s.q.Unlock()
	if p = s.proj(id); early != bad || p.Production != good || p.SwitchedAt != 0 {
		t.Fatalf("early %v, %+v", early == bad, p.RolloutLog)
	}
	// Failed health checks count without any visitors.
	s.act(projectRequest{Action: "canary-start", ID: id, Deployment: bad, Percent: 10})
	s.q.Lock()
	for range 3 {
		s.q.countFail("c-"+id, time.Now())
	}
	s.q.watchRollouts(time.Now())
	s.q.Unlock()
	if p = s.proj(id); p.Canary != nil || !strings.Contains(p.RolloutLog[len(p.RolloutLog)-1].Reason, "здоровья") {
		t.Fatalf("%+v", p.RolloutLog)
	}
}

const counterApp = `import os, http.server, socketserver
state = os.path.join(os.environ["DATA_DIR"], "n.txt")
V = "%s"
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        n = int(open(state).read()) if os.path.exists(state) else 0
        if self.path.endswith("/add"):
            n += 1
            with open(state, "w") as f: f.write(str(n))
        body = f"{V}:{n}".encode()
        self.send_response(200); self.end_headers(); self.wfile.write(body)
    def log_message(self, *a): pass
socketserver.TCPServer.allow_reuse_address = True
socketserver.TCPServer(("127.0.0.1", int(os.environ["PORT"])), H).serve_forever()
`

// Files of an application survive new versions, come back from a copy and
// move to another device.
func TestDiskOutlivesVersions(t *testing.T) {
	if _, err := exec.LookPath(python()); err != nil {
		t.Skip("needs Python")
	}
	s := newHostStand(t, "one")
	app := func(v string) []byte { return zipOf(t, map[string]string{"app.py": fmt.Sprintf(counterApp, v)}) }
	var disk struct{ ID string }
	if err := keepCall(t, s.url, "admin", keepRequest{Action: "disk-create", Name: "data", Device: "one", MiB: 100}, &disk); err != nil {
		t.Fatal(err)
	}
	mounts := []DiskMount{{Disk: disk.ID}}
	req := projectRequest{Action: "create", Name: "counter", Kind: "app", Start: python() + " app.py", Resources: Resources{0, 128}, Replicas: 2, Binary: app("v1"), Disks: &mounts}
	if projectCall(t, s.url, "admin", req, new(any)) == nil {
		t.Fatal("two copies may write to one disk")
	}
	req.Replicas = 1
	id := s.project(req)
	if err := keepCall(t, s.url, "admin", keepRequest{Action: "keep-delete", ID: disk.ID}, nil); err == nil {
		t.Fatal("a disk in use was deleted")
	}
	at := func(path string) string {
		_, body := get(t, s.url+"/s/counter/"+path)
		return body
	}
	waitFor(t, "the app", func() bool { return at("") == "v1:0" })
	at("add")
	at("add")
	s.act(projectRequest{Action: "deploy", ID: id, Binary: app("v2")})
	waitFor(t, "the second version with the same data", func() bool { return at("") == "v2:2" })
	if projectCall(t, s.url, "admin", projectRequest{Action: "canary-start", ID: id, Deployment: s.proj(id).Previous, Percent: 5}, new(any)) == nil {
		t.Fatal("two versions may write to one disk")
	}
	kept := func() Disk {
		s.q.Lock()
		defer s.q.Unlock()
		return *s.q.disk(disk.ID)
	}
	ready := func() { waitFor(t, "the operation", func() bool { return kept().Op == nil }) }
	if err := keepCall(t, s.url, "admin", keepRequest{Action: "keep-backup", ID: disk.ID, Note: "до правок"}, nil); err != nil {
		t.Fatal(err)
	}
	ready()
	d := kept()
	if d.Error != "" || len(d.Copies) != 1 || d.Copies[0].Size == 0 {
		t.Fatalf("%+v", d.Kept)
	}
	waitFor(t, "the app after the copy", func() bool { return at("") == "v2:2" })
	at("add")
	if at("") != "v2:3" {
		t.Fatal(at(""))
	}
	if err := keepCall(t, s.url, "admin", keepRequest{Action: "keep-restore", ID: disk.ID, File: d.Copies[0].File}, nil); err != nil {
		t.Fatal(err)
	}
	ready()
	waitFor(t, "the restored state", func() bool { return at("") == "v2:2" })
	// To another device, files included.
	s.join("two")
	waitFor(t, "the second device", func() bool {
		s.q.Lock()
		defer s.q.Unlock()
		return len(s.q.nodes) == 2
	})
	if err := keepCall(t, s.url, "admin", keepRequest{Action: "disk-move", ID: disk.ID, Device: "two"}, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the move", func() bool { d := kept(); return d.Device == "two" && d.Op == nil })
	waitFor(t, "the app at the new place", func() bool {
		s.q.Lock()
		on := ""
		for _, r := range s.q.replicas {
			if r.Service == "p-"+id && r.State == "running" {
				on = s.q.nodes[r.Session].Name
			}
		}
		s.q.Unlock()
		return on == "two" && at("") == "v2:2"
	})
	// By the schedule, with no more copies than asked.
	if err := keepCall(t, s.url, "admin", keepRequest{Action: "keep-plan", ID: disk.ID, Backup: BackupPlan{Cron: "0 4 * * *", Keep: 1, Live: true}}, nil); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s.q.Lock()
		s.q.Disks[0].Next = 1
		s.q.runKept(time.Now())
		s.q.Unlock()
		ready()
	}
	auto := 0
	for _, c := range kept().Copies {
		if c.Auto {
			auto++
		}
	}
	if auto != 1 || kept().Next < time.Now().Unix() {
		t.Fatalf("%+v", kept().Copies)
	}
}

func TestBrokenBackupHarmsNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "disk")
	os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "sub", "a.txt"), []byte("данные"), 0o640)
	var b bytes.Buffer
	if err := packFolder(&b, dir); err != nil {
		t.Fatal(err)
	}
	for _, cut := range []int{0, 20, b.Len() / 2, b.Len() - 4} {
		if restoreFolder(bytes.NewReader(b.Bytes()[:cut]), dir) == nil {
			t.Fatal("half a copy was restored", cut)
		}
		if x, err := os.ReadFile(filepath.Join(dir, "sub", "a.txt")); err != nil || string(x) != "данные" {
			t.Fatal("a broken copy damaged the disk", err)
		}
	}
	os.WriteFile(filepath.Join(dir, "sub", "a.txt"), []byte("другое"), 0o640)
	os.WriteFile(filepath.Join(dir, "new.txt"), nil, 0o640)
	if err := restoreFolder(bytes.NewReader(b.Bytes()), dir); err != nil {
		t.Fatal(err)
	}
	x, _ := os.ReadFile(filepath.Join(dir, "sub", "a.txt"))
	if string(x) != "данные" || fileExists(filepath.Join(dir, "new.txt")) || !fileExists(filepath.Join(dir+".before", "new.txt")) {
		t.Fatal(string(x))
	}
}

const composeText = `
services:
  web:
    image: nginx:${TAG:-1.27}
    ports: ["8080:80"]
    environment:
      GREETING: "привет, $$мир"
      API_URL: ${API_URL}
    healthcheck: {test: ["CMD", "curl", "-f", "http://localhost:80/health"]}
    deploy: {replicas: 2, resources: {limits: {memory: 128M, cpus: "0.5"}}}
    depends_on: [worker]
    restart: always
  worker:
    image: busybox:1.36
    command: ["sh", "-c", "sleep 1000"]
    volumes: ["state:/data"]
    environment: [TOKEN, MODE=x]
  db:
    image: postgres:16-alpine
    environment: {POSTGRES_USER: shop, POSTGRES_DB: shop, POSTGRES_PASSWORD: x}
    volumes: ["pg:/var/lib/postgresql/data"]
volumes: {state: {}, pg: {}}
`

func TestComposePlan(t *testing.T) {
	a := composeRequest{Text: composeText, Name: "Shop", Values: map[string]string{"API_URL": "https://api.example.com"}, Databases: []string{"db"}}
	p, err := readCompose(a)
	if err != nil || len(p.Errors) != 0 {
		t.Fatalf("%v %+v", err, p.Errors)
	}
	var order []string
	for _, s := range p.Services {
		order = append(order, s.Name)
	}
	if slices.Index(order, "web") < slices.Index(order, "worker") {
		t.Fatal("the order of dependencies", order)
	}
	by := func(name string) composeService {
		return p.Services[slices.IndexFunc(p.Services, func(s composeService) bool { return s.Name == name })]
	}
	web, worker, db := by("web"), by("worker"), by("db")
	if web.Image != "nginx:1.27" || web.Port != 80 || web.Env["GREETING"] != "привет, $мир" || web.Health != "/health" || web.MiB != 128 || web.CPU != 0 || web.Replicas != 2 || web.Project != "shop-web" {
		t.Fatalf("%+v", web)
	}
	if !worker.Worker || worker.Command != `sh -c "sleep 1000"` || worker.Disks[0].Path != "/data" || worker.Disks[0].Disk != "shop-state" || worker.Secrets[0] != "TOKEN" || worker.Env["MODE"] != "x" {
		t.Fatalf("%+v", worker)
	}
	if db.Kind != "database" || db.Engine != "postgres" || db.Version != "16" || db.User != "shop" || !p.Device {
		t.Fatalf("%+v", db)
	}
	for what, text := range map[string]string{
		"общая сеть":           "services: {a: {image: x}}\nnetworks: {back: {}}\n",
		"по имени":             "services: {a: {image: x, environment: {DB: 'postgres://u:p@db:5432/x'}}, db: {image: y}}\n",
		"прав хоста":           "services: {a: {image: x, privileged: true}}\n",
		"папка устройства":     "services: {a: {image: x, volumes: ['./etc:/etc']}}\n",
		"папка устройства «/»": "services: {a: {image: x, volumes: ['/:/host']}}\n",
		"два сервиса":          "services: {a: {image: x, volumes: ['v:/a']}, b: {image: x, volumes: ['v:/b']}}\nvolumes: {v: }\n",
		"сетевые режимы":       "services: {a: {image: x, network_mode: host}}\n",
		"не поддерживается":    "services: {a: {image: x, magic: 1}}\n",
		"UDP":                  "services: {a: {image: x, ports: ['53:53/udp']}}\n",
		"приложите архив":      "services: {a: {build: .}}\n",
		"значение переменной":  "services: {a: {image: 'x:${TAG}'}}\n",
	} {
		p, err := readCompose(composeRequest{Text: text})
		if err != nil {
			t.Fatal(what, err)
		}
		if !slices.ContainsFunc(p.Errors, func(e composeIssue) bool { return strings.Contains(e.Text, what) && (e.Line > 0) }) {
			t.Errorf("%s: %+v", what, p.Errors)
		}
	}
	// An explicit address instead of the name settles it.
	text := "services: {a: {image: x, environment: {DB: 'postgres://u:p@db:5432/x'}}, db: {image: y}}\n"
	if p, _ := readCompose(composeRequest{Text: text, Env: map[string]map[string]string{"a": {"DB": "postgres://u:p@10.0.0.5:5432/x"}}}); len(p.Errors) != 0 {
		t.Fatalf("%+v", p.Errors)
	}
}

func dockerTest(t *testing.T) {
	t.Helper()
	if os.Getenv("ORBITA_DOCKER_TEST") != "1" || exec.Command("docker", "version").Run() != nil {
		t.Skip("set ORBITA_DOCKER_TEST=1 with Docker available")
	}
}

// A real server: create, write, copy, break, restore, copy into a new one,
// change the password.
func TestManagedDatabases(t *testing.T) {
	dockerTest(t)
	engines := map[string]struct {
		mib       int
		put, read []string
		env       string
	}{
		"postgres": {256, []string{"psql", "-U", "app", "-d", "app", "-c"}, []string{"psql", "-U", "app", "-d", "app", "-tAc", "SELECT v FROM t"}, "PGPASSWORD"},
		"redis":    {64, nil, []string{"redis-cli", "GET", "k"}, "REDISCLI_AUTH"},
		"mysql":    {768, []string{"mysql", "-uapp", "app", "-e"}, []string{"mysql", "-uapp", "app", "-Ne", "SELECT v FROM t"}, "MYSQL_PWD"},
	}
	for engine, e := range engines {
		t.Run(engine, func(t *testing.T) {
			if engine == "mysql" && os.Getenv("ORBITA_DOCKER_MYSQL") != "1" {
				t.Skip("a large image: set ORBITA_DOCKER_MYSQL=1")
			}
			s := newHostStand(t, "dbhost"+engine[:2])
			create := func(name, from string) ManagedDB {
				t.Helper()
				var made struct{ ID string }
				if err := keepCall(t, s.url, "admin", keepRequest{Action: "db-create", Name: name, Device: s.n.Name, Engine: engine, Version: dbVersions[engine][1], MiB: e.mib, DiskMiB: 512, From: from}, &made); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					exec.Command("docker", "rm", "-f", dbBox(made.ID)).Run()
					exec.Command("docker", "volume", "rm", "-f", dbBox(made.ID), dbBefore(made.ID)).Run()
				})
				return s.db(made.ID)
			}
			box := func(d ManagedDB, args ...string) (string, error) {
				pass := s.q.seal.open(d.Password)
				return dockerRun(t.Context(), []string{e.env + "=" + pass}, append([]string{"exec", "-e", e.env, dbBox(d.ID)}, args...)...)
			}
			set := func(d ManagedDB, v string) {
				t.Helper()
				args := append(slices.Clone(e.put), "DROP TABLE IF EXISTS t; CREATE TABLE t (v varchar(50)); INSERT INTO t VALUES ('"+v+"');")
				if engine == "redis" {
					args = []string{"redis-cli", "SET", "k", v}
				}
				if out, err := box(d, args...); err != nil {
					t.Fatal(out, err)
				}
			}
			read := func(d ManagedDB) string {
				out, err := box(d, e.read...)
				if err != nil {
					return "error: " + out
				}
				return lastLine(out)
			}
			idle := func(id string) {
				t.Helper()
				for range 900 {
					s.q.Lock()
					st := s.q.keepStates[id]
					s.q.Unlock()
					if d := s.db(id); d.Op == nil && st.State == "running" {
						if d.Error != "" {
							t.Fatal(d.Error)
						}
						return
					}
					time.Sleep(200 * time.Millisecond)
				}
				t.Fatalf("%+v %+v", s.db(id).Kept, s.q.keepStates[id])
			}
			d := create("main", "")
			idle(d.ID)
			ports := output(5*time.Second, "docker", "port", dbBox(d.ID))
			if !strings.Contains(ports, "127.0.0.1:") || strings.Contains(ports, "0.0.0.0") {
				t.Fatal("the database is open to the network:", ports)
			}
			set(d, "первая")
			if err := keepCall(t, s.url, "admin", keepRequest{Action: "keep-backup", ID: d.ID}, nil); err != nil {
				t.Fatal(err)
			}
			idle(d.ID)
			set(d, "испорчено")
			file := s.db(d.ID).Copies[0].File
			if err := keepCall(t, s.url, "admin", keepRequest{Action: "keep-restore", ID: d.ID, File: file}, nil); err != nil {
				t.Fatal(err)
			}
			idle(d.ID)
			if v := read(d); v != "первая" {
				t.Fatal("restored:", v)
			}
			second := create("second", file)
			idle(second.ID)
			if v := read(second); v != "первая" {
				t.Fatal("a new database from the copy:", v)
			}
			was := s.q.seal.open(d.Password)
			if err := keepCall(t, s.url, "admin", keepRequest{Action: "db-password", ID: d.ID}, nil); err != nil {
				t.Fatal(err)
			}
			idle(d.ID)
			d = s.db(d.ID)
			now := s.q.seal.open(d.Password)
			s.q.Lock()
			secret := s.q.seal.open(s.q.secretByID(d.Secret).Value)
			s.q.Unlock()
			if now == was || !strings.Contains(secret, now) || !strings.Contains(secret, fmt.Sprint(d.Port)) {
				t.Fatal("the password did not change everywhere")
			}
			waitFor(t, "the new password", func() bool { return read(d) == "первая" })
			if err := keepCall(t, s.url, "admin", keepRequest{Action: "keep-delete", ID: d.ID}, nil); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the deletion", func() bool {
				s.q.Lock()
				defer s.q.Unlock()
				return !slices.ContainsFunc(s.q.DBs, func(x ManagedDB) bool { return x.ID == d.ID })
			})
			if out := output(5*time.Second, "docker", "volume", "ls", "-q", "--filter", "name="+dbBox(d.ID)); out != "" {
				t.Fatal("the volume stays", out)
			}
		})
	}
}

func (s *hostStand) db(id string) ManagedDB {
	s.q.Lock()
	defer s.q.Unlock()
	return s.q.DBs[slices.IndexFunc(s.q.DBs, func(d ManagedDB) bool { return d.ID == id })]
}

// A file of two services becomes two projects without a common network.
func TestComposeDeploy(t *testing.T) {
	dockerTest(t)
	s := newHostStand(t, "composer")
	before := output(5*time.Second, "docker", "network", "ls", "-q")
	text := `
services:
  web:
    image: busybox:1.36
    command: ["sh", "-c", "mkdir -p /www && echo $${WORD} > /www/index.html && httpd -f -p 8000 -h /www"]
    ports: ["8000"]
    environment: {WORD: "слово"}
  worker:
    image: busybox:1.36
    command: ["sh", "-c", "date >> /data/log && sleep 600"]
    volumes: ["log:/data"]
    healthcheck: {test: ["CMD-SHELL", "test -s /data/log"]}
volumes: {log: }
`
	var out struct {
		Made []struct{ Name, Kind, ID string }
	}
	if err := hostingCall(t, s.url, "admin", "compose", composeRequest{Action: "deploy", Text: text, Name: "duo", Device: "composer", DiskMiB: 64}, &out); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, m := range out.Made {
			projectCall(t, s.url, "admin", projectRequest{Action: "delete", ID: m.ID}, new(any))
		}
	})
	waitFor(t, "the page", func() bool { _, b := get(t, s.url+"/s/duo-web/"); return strings.TrimSpace(b) == "слово" })
	waitFor(t, "the worker", func() bool {
		s.q.Lock()
		defer s.q.Unlock()
		for _, r := range s.q.replicas {
			if s.q.service(r.Service).Name == "duo-worker" && r.State == "running" {
				return true
			}
		}
		return false
	})
	if after := output(5*time.Second, "docker", "network", "ls", "-q"); after != before {
		t.Fatal("a network was created")
	}
	ids := strings.Fields(output(5*time.Second, "docker", "ps", "-q", "--filter", "label=orbita.agent=composer"))
	if len(ids) != 2 {
		t.Fatal("containers:", len(ids))
	}
	for _, id := range ids {
		if text, err := dockerRun(t.Context(), nil, "exec", id, "sh", "-c", "ping -c1 -W1 worker || ping -c1 -W1 duo-worker"); err == nil {
			t.Fatal("services find each other by name", text)
		}
	}
	s.act(projectRequest{Action: "delete", ID: out.Made[0].ID})
}
