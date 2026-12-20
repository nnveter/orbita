package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestContainerSettings(t *testing.T) {
	bad := []Container{
		{Builder: "magic"},
		{Builder: "image"},
		{Builder: "image", Image: "bad image!"},
		{Builder: "dockerfile", Dockerfile: "../Dockerfile"},
		{Builder: "dockerfile", Port: 70000},
		{Builder: "dockerfile", Volume: "relative"},
		{Builder: "dockerfile", Volume: "/data"}, // no device
	}
	for i, c := range bad {
		if validContainer(&c, "docker", 1) == nil {
			t.Errorf("case %d accepted: %+v", i, c)
		}
	}
	c := Container{Builder: "dockerfile", Volume: "/data", Device: "nas"}
	if validContainer(&c, "docker", 2) == nil {
		t.Error("a volume with two copies must be refused")
	}
	if err := validContainer(&c, "docker", 1); err != nil || c.Dockerfile != "Dockerfile" || c.Port != 3000 {
		t.Fatal("defaults", c, err)
	}
	app := Container{Builder: "image", Image: "nginx", Device: "pc"}
	if validContainer(&app, "static", 1) != nil || app.Image != "" || app.Device != "pc" {
		t.Fatal("non-container projects keep only the device pin", app)
	}
}

func TestContainerCommands(t *testing.T) {
	s := replicaSpec{ID: "REPLICA1", Name: "web", Module: strings.Repeat("ab", 32), Prefix: "/s/web",
		Env: map[string]string{"MODE": "prod"}, Resources: Resources{2, 256}, Container: Container{Builder: "dockerfile", Dockerfile: "deploy/Dockerfile", Port: 8080, Volume: "/data"}}
	if cmd := buildCommand(s, "/src"); cmd[0] != "docker" || cmd[1] != "build" || !strings.HasSuffix(cmd[5], "Dockerfile") || cmd[3] != "orbita-web:abababababab-dockerfile" {
		t.Fatal(cmd)
	}
	for builder, tool := range map[string]string{"nixpacks": "nixpacks", "railpack": "railpack", "buildpacks": "pack"} {
		s.Builder = builder
		if cmd := buildCommand(s, "/src"); cmd[0] != tool {
			t.Error(builder, cmd)
		}
	}
	s.Builder = "dockerfile"
	args := strings.Join(runArgs(s, "agent", "orbita-replica1", 41000, "/vol"), " ")
	for _, want := range []string{"-p 127.0.0.1:41000:8080", "--memory 256m", "--cpus 2", "-e PORT=8080", "-e MODE=prod", "-v /vol:/data", "--label orbita.agent=agent"} {
		if !strings.Contains(args, want) {
			t.Errorf("docker run lacks %q: %s", want, args)
		}
	}
	s.Builder, s.Image = "image", "nginx:1.27"
	if imageTag(s) != "nginx:1.27" || buildCommand(s, "")[1] != "pull" {
		t.Error("a registry image is pulled, not built")
	}
}

func TestDockerfileDetectionAndPlacement(t *testing.T) {
	p := detect([]string{"Dockerfile", "package.json"}, func(n string) []byte {
		if n == "Dockerfile" {
			return []byte("FROM node:22\nexpose 8080\n")
		}
		return []byte(`{"dependencies":{"next":"15"}}`)
	})
	if p.Kind != "docker" || p.Builder != "dockerfile" || p.Port != 8080 {
		t.Fatal("a Dockerfile should be used as is", p)
	}
	q, _ := newQueue(t)
	now := time.Now()
	plain := hostNode(q, "plain", 1024, now)
	docker := hostNode(q, "docker", 1024, now)
	pd := q.nodes[docker]
	pd.Builders = []string{"image", "dockerfile"}
	q.nodes[docker] = pd
	_ = plain
	id := addService(t, q, "box", 64, 1, 0, false)
	q.Services[0].Kind, q.Services[0].Builder = "docker", "dockerfile"
	q.placeServices(now)
	if p := placed(q, id); p["docker"] != 1 || len(p) != 1 {
		t.Fatal("containers need a device with Docker", p)
	}
	q.Services[0].Builder = "railpack"
	if w := q.whyWaiting(&q.Services[0]); !strings.Contains(w, "railpack") {
		t.Fatal("missing builder must be explained:", w)
	}
	q.Services[0].Builder, q.Services[0].Device = "dockerfile", "plain"
	q.replicas = map[string]*replica{}
	q.placeServices(now)
	if len(placed(q, id)) != 0 {
		t.Fatal("a pinned project waits for its device")
	}
}

func TestUserSitesAreSandboxedUnderSharedOrigin(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	n := Node{Resources: Resources{2, 1024}, Name: "pc", OS: "linux", Session: "pcpcpcpcpcpc0001", Hosting: true}
	defer close(keepOnline(t, s.URL, n))
	h, err := startHosting(s.URL, "worker", n, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer h.stopAll()
	site := zipOf(t, map[string]string{"index.html": "hi"})
	var v serviceView
	if err := hostingCall(t, s.URL, "admin", "service", serviceRequest{Action: "create", Name: "mine", Kind: "static", File: "s.zip", Resources: Resources{0, 64}, Replicas: 1, Binary: site}, &v); err != nil {
		t.Fatal(err)
	}
	q.Lock()
	q.Services[0].Owner = "someone"
	q.Tenants = append(q.Tenants, Tenant{ID: "someone", Name: "Гость"})
	q.Shared["pc"] = true
	q.Unlock()
	waitFor(t, "the user's site", func() bool { code, _ := get(t, s.URL+"/s/mine/"); return code == 200 })
	resp, err := http.Get(s.URL + "/s/mine/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !slices.ContainsFunc(resp.Header.Values("Content-Security-Policy"), func(v string) bool { return strings.HasPrefix(v, "sandbox") }) {
		t.Fatal("user content on the panel's origin must be sandboxed")
	}
}

// TestDockerEndToEnd builds and runs a real container. It needs Docker and
// ORBITA_DOCKER_TEST=1, as it pulls an image from Docker Hub.
func TestDockerEndToEnd(t *testing.T) {
	if os.Getenv("ORBITA_DOCKER_TEST") != "1" || exec.Command("docker", "version").Run() != nil {
		t.Skip("set ORBITA_DOCKER_TEST=1 with Docker available")
	}
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	n := Node{Resources: Resources{2, 2048}, Name: "dockerhost", OS: "linux", Session: "dockerhostdocker", Hosting: true, Builders: []string{"image", "dockerfile"}}
	defer close(keepOnline(t, s.URL, n))
	h, err := startHosting(s.URL, "worker", n, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer h.stopAll()
	src := zipOf(t, map[string]string{"app/Dockerfile": "FROM busybox:1.36\nRUN mkdir /www && echo container-ok > /www/index.html\nEXPOSE 8080\nCMD [\"httpd\", \"-f\", \"-p\", \"8080\", \"-h\", \"/www\"]\n"})
	var out map[string]string
	err = projectCall(t, s.URL, "admin", projectRequest{Action: "create", Name: "boxed", Kind: "docker", Binary: src, File: "app.zip",
		Container: Container{Builder: "dockerfile", Port: 8080}, Resources: Resources{0, 64}, Replicas: 1}, &out)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		if code, body := get(t, s.URL+"/s/boxed/"); code == 200 && strings.TrimSpace(body) == "container-ok" {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatal("the container did not answer")
}

func TestUnlimitedQuota(t *testing.T) {
	big := Quota{Services: 500, Replicas: 9000, CPU: 4000, MiB: 1 << 29, Domains: 900}
	if !big.fits(Quota{Services: Unlimited, Replicas: Unlimited, CPU: Unlimited, MiB: Unlimited, DiskMiB: Unlimited, Domains: Unlimited}) {
		t.Fatal("unlimited quota must accept any usage")
	}
	if big.fits(Quota{Services: Unlimited, Replicas: Unlimited, CPU: Unlimited, MiB: Unlimited, DiskMiB: Unlimited, Domains: 10}) {
		t.Fatal("a limited field still applies")
	}
	if !validQuota(Quota{Access: []string{"hosting"}, Services: -1, Replicas: -1, CPU: -1, MiB: -1, DiskMiB: -1, Domains: -1, BuildMinutes: -1}) || validQuota(Quota{Access: []string{"hosting"}, Services: -2}) || validQuota(Quota{Services: 1}) {
		t.Fatal("only -1 means unlimited")
	}
	if quotaText(Unlimited) != "∞" {
		t.Fatal(quotaText(Unlimited))
	}
}
