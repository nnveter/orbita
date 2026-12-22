package main

import (
	"archive/zip"
	"bytes"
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

func TestSharedToken(t *testing.T) {
	file := filepath.Join(t.TempDir(), "jobs.json")
	q, err := openQueue(file)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(q.api("owner", ""))
	defer s.Close()
	do := func(action, name string, out any) error {
		return call(s.URL, "action", "owner", request{Action: action, Task: Task{Name: name}}, out)
	}
	var a, b, own struct{ Token string }
	for name, k := range map[string]any{"office": &a, "home": &b} {
		if err := do("join-issue", name, k); err != nil {
			t.Fatal(err)
		}
	}
	if do("join-issue", "office", &own) == nil {
		t.Fatal("a second token with the same name")
	}
	if err := do("issue", "own", &own); err != nil {
		t.Fatal(err)
	}
	poll := func(name, key string) error {
		var jobs []Job
		return call(s.URL, "poll", key, Poll{Node: Node{Name: name, Session: name + "-session-0123456789", Resources: Resources{1, 512}}}, &jobs)
	}
	for _, name := range []string{"pc-1", "pc-2", "pc-3"} {
		if err := poll(name, a.Token); err != nil {
			t.Fatal(name, err)
		}
	}
	if poll("own", a.Token) == nil {
		t.Fatal("a shared token took a device with its own key")
	}
	if poll("pc-1", b.Token) == nil {
		t.Fatal("another shared token took the name")
	}
	if do("issue", "pc-1", &own) == nil {
		t.Fatal("a key issued for a name in use")
	}
	// The names survive a restart.
	again, err := openQueue(file)
	if err != nil || len(again.JoinTokens) != 2 || again.joinedBy("pc-3") < 0 {
		t.Fatal(err, again.JoinTokens)
	}
	if err := poll("mac", b.Token); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := do("join-revoke", "office", &ok); err != nil {
		t.Fatal(err)
	}
	if poll("pc-1", a.Token) != unauthorized || poll("pc-9", a.Token) != unauthorized {
		t.Fatal("the revoked token still works")
	}
	if len(q.nodes) != 1 {
		t.Fatalf("%d devices left, want 1", len(q.nodes))
	}
	if err := poll("mac", b.Token); err != nil {
		t.Fatal("another token was hurt:", err)
	}
}

func TestExtensionArchive(t *testing.T) {
	q, err := openQueue(filepath.Join(t.TempDir(), "jobs.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(q.api("owner", ""))
	defer s.Close()
	var k, shared struct{ Token string }
	if err := call(s.URL, "action", "owner", request{Action: "issue", Task: Task{Name: "pc"}}, &k); err != nil {
		t.Fatal(err)
	}
	if err := call(s.URL, "action", "owner", request{Action: "join-issue", Task: Task{Name: "all"}}, &shared); err != nil {
		t.Fatal(err)
	}
	get := func(key, query string) (int, []byte) {
		req, _ := http.NewRequest("GET", s.URL+"/agent/browser?"+query, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		body, _ := io.ReadAll(r.Body)
		return r.StatusCode, body
	}
	for _, c := range []struct {
		key, query string
		want       int
	}{
		{"owner", "name=pc&server=https://main.example", 401},
		{k.Token, "name=other&server=https://main.example", 401},
		{k.Token, "name=pc&server=http://main.example", 400},
		{k.Token, "name=pc&server=https://main.example/x", 400},
	} {
		if code, _ := get(c.key, c.query); code != c.want {
			t.Errorf("%s: %d, want %d", c.query, code, c.want)
		}
	}
	for key, name := range map[string]string{k.Token: "pc", shared.Token: "all"} {
		code, body := get(key, "name="+name+"&server=https://main.example:8443&cpu=2")
		if code != 200 {
			t.Fatal(code, string(body))
		}
		z, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
		if err != nil {
			t.Fatal(err)
		}
		var c extensionConfig
		var m struct {
			Version string
			Hosts   []string `json:"host_permissions"`
		}
		for file, v := range map[string]any{"config.json": &c, "manifest.json": &m} {
			f, err := z.Open(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.NewDecoder(f).Decode(v); err != nil {
				t.Fatal(err)
			}
		}
		if c.Key != key || c.Shared != (name == "all") || c.CPU != 2 || m.Version != version || len(m.Hosts) != 1 || m.Hosts[0] != "https://main.example/*" {
			t.Fatalf("%+v %+v", c, m)
		}
	}
}

func TestExtensionCompute(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	args := []string{"testdata/extension.mjs"}
	for _, c := range [][2]string{{"kernels/pi.wasm", "1000 0 1000"}, {"examples/sum.wasm", "2 3 4.5"}} {
		module, err := os.ReadFile(c[0])
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := wasm(t.Context(), module, Task{Resources: Resources{1, 256}, Input: c[1]}, &out); err != nil {
			t.Fatal(err)
		}
		args = append(args, out.String())
	}
	if out, err := exec.Command(node, args...).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestDeviceName(t *testing.T) {
	for _, host := range []string{"", "localhost", "Мой компьютер.local", "a/b:c"} {
		if n := newDeviceName(host); !safeName.MatchString(n) || len(n) < 7 {
			t.Errorf("%q: %q", host, n)
		}
	}
	old := workRoot
	defer func() { workRoot = old }()
	workRoot = t.TempDir()
	a, err := autoName()
	if b, _ := autoName(); err != nil || a != b {
		t.Fatal(a, b, err)
	}
}

func TestAndroidApp(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ORBITA_AGENT_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "orbita.apk"), []byte("apk"), 0o600); err != nil {
		t.Fatal(err)
	}
	q, err := openQueue(filepath.Join(t.TempDir(), "jobs.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(q.api("owner", ""))
	defer s.Close()
	var k, qr map[string]string
	if err := call(s.URL, "action", "owner", request{Action: "issue", Task: Task{Name: "phone"}}, &k); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]int{k["Token"]: 200, strings.Repeat("x", 52): 401} {
		req, _ := http.NewRequest("GET", s.URL+"/agent/android-apk", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != want || want == 200 && (string(body) != "apk" || r.Header.Get("Content-Type") != "application/vnd.android.package-archive") {
			t.Fatalf("%d %s, want %d", r.StatusCode, body, want)
		}
	}
	link := s.URL + "/connect#1." + k["Token"] + ".cGhvbmU.max.1024.c."
	if err := call(s.URL, "action", "owner", request{Action: "connect-qr", Task: Task{Input: link}}, &qr); err != nil || !strings.HasPrefix(qr["QR"], "<svg") {
		t.Fatal(err, qr)
	}
	for _, bad := range []string{"https://example.com", link + strings.Repeat("x", 200)} {
		if call(s.URL, "action", "owner", request{Action: "connect-qr", Task: Task{Input: bad}}, &qr) == nil {
			t.Error("accepted", bad)
		}
	}
	if call(s.URL, "action", k["Token"], request{Action: "connect-qr", Task: Task{Input: link}}, &qr) == nil {
		t.Error("a device key draws codes")
	}
	r, err := http.Get(s.URL + "/connect")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	if body, _ := io.ReadAll(r.Body); r.StatusCode != 200 || !strings.Contains(string(body), "/connect.js") {
		t.Fatal(r.StatusCode)
	}
}
