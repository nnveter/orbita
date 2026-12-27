package main

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func installURL(base, kind string, o installOptions) string {
	b, _ := json.Marshal(o)
	return base + "/agent/" + kind + "?o=" + base64.RawURLEncoding.EncodeToString(b)
}

func TestInstallerNeedsTheKeyOfTheDevice(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", ""))
	defer s.Close()
	issue := func(name string) string {
		var out map[string]string
		if err := call(s.URL, "action", "admin", request{Action: "issue", Task: Task{Name: name}}, &out); err != nil {
			t.Fatal(err)
		}
		return out["Token"]
	}
	pc, other := issue("pc"), issue("other")
	get := func(u, key string) (int, string) {
		r, _ := http.NewRequest("GET", u, nil)
		r.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	o := installOptions{Server: s.URL, Name: "pc", Code: true}
	for _, kind := range []string{"install.sh", "install.ps1", "install-docker.sh", "install-docker.ps1"} {
		code, text := get(installURL(s.URL, kind, o), pc)
		if code != 200 || !strings.Contains(text, pc) || !strings.Contains(text, "-allow-code") || !strings.Contains(text, s.URL) {
			t.Error(kind, code, text)
		}
		for _, mark := range []string{"@KEY@", "@BASE@", "@ARGS@", "@RUN@", "@CMD@", "@IMAGE@", "@CONTAINER@", "@PUBLISH@", "@OTHER@", "@RUN2@", "@ARGS2@"} {
			if strings.Contains(text, mark) {
				t.Error(kind, "left", mark)
			}
		}
		if code, text := get(installURL(s.URL, kind, o), other); code != 401 || strings.Contains(text, other) {
			t.Error(kind, "the key of another device was taken", code)
		}
	}
	if code, _ := get(installURL(s.URL, "install.sh", o), "admin"); code != 401 {
		t.Error("the administrator's key must not end up in a script", code)
	}
	if code, _ := get(s.URL+"/agent/install.sh?o=broken!", pc); code != 400 {
		t.Error("cut command", code)
	}
	for name, change := range map[string]func(*installOptions){
		"http elsewhere": func(o *installOptions) { o.Server = "http://main.example.com" },
		"path":           func(o *installOptions) { o.Server += "/x" },
		"quote in host":  func(o *installOptions) { o.Server = "https://a'b.example" },
		"name":           func(o *installOptions) { o.Name = "pc;reboot" },
		"folder":         func(o *installOptions) { o.Work = `C:\a" & calc "` },
		"substitution":   func(o *installOptions) { o.Work = "/data/$(reboot)" },
		"line break":     func(o *installOptions) { o.Work = "/data\nreboot" },
		"local":          func(o *installOptions) { o.Local = "other" },
		"container":      func(o *installOptions) { o.Container = "orbita-main;reboot" },
		"memory":         func(o *installOptions) { o.MiB = 5 },
	} {
		x := o
		change(&x)
		if x.check() == nil && name != "quote in host" {
			t.Error("accepted:", name)
		}
	}
}

// Whatever a folder is called, it stays one argument of the agent.
func TestInstallerQuoting(t *testing.T) {
	key := strings.Repeat("k", 40)
	o := installOptions{Server: "https://main.example.com", Name: "Дом-1", Work: "/data/it's 100% & more; echo no", MiB: 1024}
	if err := o.check(); err != nil {
		t.Fatal(err)
	}
	text, err := installScript("install.sh", key, "ru", o)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, `-work-dir '/data/it'\''s 100% & more; echo no'`) || !strings.Contains(text, "'-cpu' 'max' '-memory-mib' '1024'") {
		t.Error("sh:", text)
	}
	if text, _ = installScript("install.ps1", key, "ru", o); !strings.Contains(text, `"-work-dir" "/data/it's 100%% & more; echo no" -detach`) {
		t.Error("cmd:", text)
	}
	o.Work = "~/my data"
	if text, _ = installScript("install.sh", key, "ru", o); !strings.Contains(text, `-work-dir "$HOME"/'my data'`) {
		t.Error("home folder:", text)
	}
	o.Shared = true
	if text, _ = installScript("install.sh", key, "ru", o); !strings.Contains(text, "'-name' 'auto'") {
		t.Error("devices of a shared token name themselves")
	}
	o = installOptions{Server: "http://127.0.0.1:18080", Name: "box", CPU: 2, MiB: 2048, GPU: true, Port: 8790, Local: "host", Peer: 18080, Docker: true}
	text, _ = installScript("install-docker.sh", key, "ru", o)
	for _, want := range []string{"'--cpus=2'", "'--memory=2048m'", "'--gpus' 'all'", "'8790:8790'", "'http://host.docker.internal:18080'", "PUBLISH=true", "if false && ! docker inspect"} {
		if !strings.Contains(text, want) {
			t.Error("docker lacks", want)
		}
	}
	if x := o; true {
		x.Name = "main"
		if text, _ := installScript("install-docker.sh", key, "ru", x); !strings.Contains(text, "NAME='orbita-agent-main'") {
			t.Error("a device called main must not replace the container of Main")
		}
		if x.Container = "orbita-main"; x.check() == nil {
			t.Error("the container of Main accepted")
		}
	}
	o.Local = "main"
	if near, _ := installScript("install-docker.sh", key, "ru", o); !strings.Contains(near, "'container:orbita-main'") || !strings.Contains(near, "if true && ! docker inspect orbita-main") || !strings.Contains(near, "host.docker.internal:18080") {
		t.Error("a local Main in Docker:", near)
	}
	if strings.Contains(text, "-allow-docker") {
		t.Error("an agent in a container cannot start containers")
	}
	if containerName("orbita-дом") == containerName("orbita-офис") || containerName("orbita-pc_1") != "orbita-pc_1" {
		t.Error("container names", containerName("orbita-дом"), containerName("orbita-офис"))
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh here")
	}
	for _, kind := range []string{"install.sh", "install-docker.sh"} {
		text, _ := installScript(kind, key, "ru", o)
		file := filepath.Join(t.TempDir(), "x.sh")
		os.WriteFile(file, []byte(text), 0o600)
		if out, err := exec.Command(sh, "-n", file).CombinedOutput(); err != nil {
			t.Error(kind, string(out))
		}
	}
}

func TestDockerContextHoldsTheAgent(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ORBITA_AGENT_DIR", dir)
	os.WriteFile(filepath.Join(dir, "cluster-linux-arm64"), []byte("program"), 0o600)
	w := httptest.NewRecorder()
	serveDockerContext(w, "arm64")
	got := map[string]int64{}
	for tr := tar.NewReader(bytes.NewReader(w.Body.Bytes())); ; {
		h, err := tr.Next()
		if err != nil {
			break
		}
		got[h.Name] = h.Mode
	}
	if got["cluster"] != 0o755 || len(got) != 4 {
		t.Fatal(got)
	}
	w = httptest.NewRecorder()
	if serveDockerContext(w, "riscv64"); w.Code != 404 {
		t.Fatal("unknown processor", w.Code)
	}
}

func TestHostAddressesOfAContainer(t *testing.T) {
	t.Setenv("ORBITA_HOST_ADDRS", "192.168.1.5 127.0.0.1 nonsense 10.0.0.7")
	if a := localAddrs(); len(a) < 2 || a[0] != "192.168.1.5" || a[1] != "10.0.0.7" {
		t.Fatal(a)
	}
	for _, a := range outwardAddrs() {
		if strings.HasPrefix(a, "127.") || a == "" {
			t.Fatal(a)
		}
	}
}
