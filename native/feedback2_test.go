package main

import (
	"archive/tar"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ulikunitz/xz"
)

func TestUntarXZ(t *testing.T) {
	at := filepath.Join(t.TempDir(), "a.tar.xz")
	f, err := os.Create(at)
	if err != nil {
		t.Fatal(err)
	}
	z, err := xz.NewWriter(f)
	if err != nil {
		t.Fatal(err)
	}
	w := tar.NewWriter(z)
	text := strings.Repeat("code", 1000)
	w.WriteHeader(&tar.Header{Name: "x/bin/ffmpeg", Mode: 0o755, Size: int64(len(text)), Typeflag: tar.TypeReg})
	io.WriteString(w, text)
	w.Close()
	z.Close()
	f.Close()
	dir := t.TempDir()
	if err := untarXZ(at, dir, 1<<20); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "x/bin/ffmpeg")); string(b) != text {
		t.Fatal("other contents")
	}
	if untarXZ(at, t.TempDir(), 100) == nil {
		t.Fatal("no limit")
	}
	if b, _ := os.ReadFile(at); os.WriteFile(at, b[:len(b)/2], 0o600) != nil || untarXZ(at, t.TempDir(), 1<<20) == nil {
		t.Fatal("half an archive is taken")
	}
}

func buildsPlugin(t *testing.T, change ...string) map[string]string {
	t.Helper()
	sum := func(s string) string { return strings.Repeat(s, 32) }
	m := strings.ReplaceAll(toolPlugin, "SUM", sum("ab"))
	for i := 0; i+1 < len(change); i += 2 {
		if !strings.Contains(m, change[i]) {
			t.Fatal("no", change[i])
		}
		m = strings.Replace(m, change[i], change[i+1], 1)
	}
	return map[string]string{pluginFile: m, "x.py": "", "t.yaml": "orbita: 1\nname: x\ntask: {program: {file: x.py}, environment: {tools: [mytool>=2]}, resources: {memory_mib: 256}}\n"}
}

// Several builds for one platform: a device is offered those made for it, and
// gets the one somebody agreed to.
func TestToolVariants(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	cuda, amd := strings.Repeat("cd", 32), strings.Repeat("ef", 32)
	variants := "sha256: " + sum + ", variants: [{title: CUDA, gpu: nvidia, tools: [cuda>=12], url: 'https://example.com/c.zip', sha256: " + cuda + "}, {title: ROCm, gpu: amd, url: 'https://example.com/r.zip', sha256: " + amd + "}]"
	r := newRobot(t, "a", "b").trusted()
	files := buildsPlugin(t, `sha256: "`+sum+`"`, variants)
	installFiles(t, r.url, files)
	for i := range r.nodes {
		r.nodes[i].OS, r.nodes[i].Arch = "linux", "amd64"
	}
	r.nodes[0].GPUs = []gpuCard{{Name: "RTX", Vendor: nvidia}}
	r.nodes[0].Tools["cuda"] = []string{"12.4"}
	r.step()
	needs := func() pluginDependView {
		var d struct{ Needs []pluginDependView }
		if err := work(r.url, "admin", workRequest{Action: "plugin", ID: "com.example.tools"}, &d); err != nil {
			t.Fatal(err)
		}
		return d.Needs[0]
	}
	if x := needs(); len(x.Choices["a"]) != 2 || x.Choices["a"][0].SHA256 != cuda || len(x.Choices["b"]) != 1 || x.Choices["b"][0].SHA256 != sum {
		t.Fatalf("%+v", x.Choices)
	}
	install := func(device, hash string) error {
		return work(r.url, "admin", workRequest{Action: "plugin-tool-install", ID: "com.example.tools", Plugin: &pluginRequest{Tool: "mytool", Device: device, Hash: hash}}, nil)
	}
	given := func(i int) string {
		var cfg agentConfig
		if err := call(r.url, "config", "worker", Poll{Node: r.nodes[i]}, &cfg); err != nil {
			t.Fatal(err)
		}
		if x := cfg.Programs[0].Install; x != nil {
			return x.SHA256
		}
		return ""
	}
	refusedWith(t, install("b", cuda), "контрольную сумму")
	refusedWith(t, install("a", amd), "контрольную сумму")
	for _, hash := range []string{cuda, sum} { // the second takes the place of the first
		if err := install("a", hash); err != nil {
			t.Fatal(err)
		}
		if x := given(0); x != hash || len(r.q.ToolOrders) != 1 {
			t.Fatal(x, r.q.ToolOrders)
		}
	}
	r.q.Lock()
	r.q.tidyToolOrders()
	r.q.Unlock()
	if given(0) != sum || given(1) != "" {
		t.Fatal("orders are lost")
	}

	for _, bad := range []string{
		"sha256: " + sum + ", gpu: nvidia", "sha256: " + sum + ", variants: [{title: X, url: 'https://example.com/c', sha256: " + cuda + "}]",
		"sha256: " + sum + ", variants: [{title: X, gpu: voodoo, url: 'https://example.com/c', sha256: " + cuda + "}]",
		"sha256: " + sum + ", variants: [{title: X, gpu: amd, url: 'https://example.com/c', sha256: " + sum + "}]",
		"sha256: " + sum + ", variants: [{title: X, tools: [other], url: 'https://example.com/c', sha256: " + cuda + "}]",
	} {
		if _, err := readTestPlugin(t, zipOf(t, buildsPlugin(t, `sha256: "`+sum+`"`, bad))); err == nil {
			t.Error("accepted", bad)
		}
	}
	for change, ok := range map[string]bool{"optional: true, purpose: Экспорт, hint: {linux: apt install x}": true, "optional: true": false, "hint: {beos: x}": false} {
		lines := "tool: mytool\n    " + strings.Join(strings.Split(change, ", "), "\n    ")
		if _, err := readTestPlugin(t, zipOf(t, buildsPlugin(t, "tool: mytool", lines))); (err == nil) != ok {
			t.Error(change, err)
		}
	}
}

// The file of parameters takes the place of variables: any number of them.
func TestParamsFile(t *testing.T) {
	files := tinyFiles()
	var ask strings.Builder
	for i := range 90 {
		fmt.Fprintf(&ask, "  - {name: p%d, type: number, default: %d}\n", i, i)
	}
	files["templates/echo.yaml"] = strings.Replace(files["templates/echo.yaml"], "task:\n", ask.String()+"task:\n", 1)
	if _, err := readTestPlugin(t, zipOf(t, files)); err != nil {
		t.Fatal(err)
	}
	files["templates/echo.yaml"] = strings.Replace(files["templates/echo.yaml"], "environment: {", "environment: {params_file: true, ", 1)
	r := newRobot(t, "a").trusted()
	installFiles(t, r.url, files)
	s := r.launch(workRequest{Template: tinyEcho, Params: map[string]any{"p7": 70, "text": "«да»"}})
	j, _ := r.q.find(s.ID)
	var got map[string]any
	if err := json.Unmarshal([]byte(j.ParamFile), &got); err != nil || got["p7"] != 70.0 || got["p89"] != 89.0 || got["text"] != "«да»" {
		t.Fatal(err, j.ParamFile)
	}
	for k := range j.Env {
		if strings.HasPrefix(k, "PARAM_") {
			t.Fatal("a variable as well", k)
		}
	}
	old := r.nodes[0]
	old.Level = paramFileLevel - 1
	if why := r.q.refusal(j, old); why.Code != "agent" {
		t.Fatalf("an old agent takes it: %+v", why)
	}

	was := workRoot
	workRoot = t.TempDir()
	t.Cleanup(func() { workRoot = was })
	os.MkdirAll(workDir("tmp"), 0o755)
	run, err := startRunner(r.url, "worker", r.nodes[0], j, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { close(run.stop); run.wg.Wait() }()
	for _, e := range run.env(run.dir) {
		if at, ok := strings.CutPrefix(e, "CLUSTER_PARAMS="); ok {
			if b, err := os.ReadFile(at); err != nil || string(b) != j.ParamFile {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatal("the run is not told of the file")
}

func TestPageManyRuns(t *testing.T) {
	r := newRobot(t, "a").trusted()
	installFiles(t, r.url, tinyFiles())
	mine, other := r.put("a/mine.txt", "1"), r.put("b/other.txt", "2")
	p := openTestPage(t, r.url, "admin", mine.ID)
	type m = map[string]any
	many := func(n int, yes bool, out any) error {
		var items []m
		for i := range n {
			items = append(items, m{"tool": "echo", "params": m{"file": mine.ID}, "name": fmt.Sprint("run ", i), "requestId": fmt.Sprint("r", i)})
		}
		if n > 2 {
			items[1]["params"] = m{"file": other.ID}
			items[2]["tool"] = "none"
		}
		b, _ := json.Marshal(m{"items": items})
		return work(r.url, "admin", workRequest{Action: "plugin-ui-call", ID: "com.example.tiny", Plugin: &pluginRequest{uiRequest: uiRequest{Session: p.Session, Method: "tools.runMany", Args: b, Confirmed: yes}}}, out)
	}
	refusedWith(t, many(60, false, nil), "Эхо — 58.")
	refusedWith(t, many(uiRunsAtOnce+1, true, nil), "от 1 до 100")
	if len(r.q.Jobs) != 0 {
		t.Fatal("started without a consent")
	}
	var out []struct {
		ID    string
		Error *struct{ Message string }
	}
	if err := many(60, true, &out); err != nil || len(out) != 60 {
		t.Fatal(err, len(out))
	}
	seen := map[string]bool{}
	for i, x := range out {
		if bad := i == 1 || i == 2; bad != (x.Error != nil) || bad == (x.ID != "") {
			t.Fatalf("%d %+v", i, x)
		}
		if x.ID != "" {
			seen[x.ID] = true
		}
	}
	// Asked again after a lost answer, nothing starts twice.
	if err := many(60, true, &out); err != nil || !seen[out[0].ID] || len(r.q.Jobs) != 58 {
		t.Fatal(err, len(r.q.Jobs))
	}

	// All of them, page by page, the newest first.
	var got []uiRun
	args := m{"limit": 25}
	for range 5 {
		var list []uiRun
		if err := p.call(r.url, "admin", "runs.list", args, &list); err != nil {
			t.Fatal(err)
		}
		if len(list) == 0 {
			break
		}
		got = append(got, list...)
		last := list[len(list)-1]
		args["before"] = m{"id": last.ID, "created": last.Created}
	}
	if len(got) != 58 || got[0].Name != "run 59" || got[57].Name != "run 0" {
		t.Fatal(len(got))
	}
	for _, x := range got {
		if !seen[x.ID] {
			t.Fatal("a run came twice")
		}
		delete(seen, x.ID)
	}
	var list []uiRun
	if err := p.call(r.url, "admin", "runs.list", m{"before": m{"id": "gone", "created": 1}}, &list); err != nil || len(list) != 0 {
		t.Fatal(err, len(list))
	}
	if err := p.call(r.url, "admin", "runs.list", m{}, &list); err != nil || len(list) != 50 {
		t.Fatal(err, len(list))
	}
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		at := filepath.Join(dir, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(at), 0o755)
		if err := os.WriteFile(at, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPluginDevServer(t *testing.T) {
	dir, samples := t.TempDir(), t.TempDir()
	writeFiles(t, dir, tinyFiles())
	writeFiles(t, samples, map[string]string{"v/a.txt": "0123", devRuns: `{"echo": {"seconds": 0}}`})
	s := httptest.NewUnstartedServer(nil)
	d, err := newPluginDev(dir, samples, s.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d.temp) })
	s.Config.Handler = d
	s.Start()
	defer s.Close()
	step := func() {
		p, err := d.load()
		if err == nil {
			p.drop()
		}
	}
	step()
	get := func(path, host string, own bool) (int, http.Header, string) {
		req, _ := http.NewRequest("GET", s.URL+path, nil)
		if req.Host = host; own {
			req.Header.Set("X-Orbita-Dev", "1")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(b)
	}
	if code, _, text := get("/dev/state", "", true); code != 200 || !strings.Contains(text, `"Малый плагин"`) || !strings.Contains(text, `"tools.runMany"`) {
		t.Fatal(code, text)
	}
	a := uiPrefix + d.token + "/a/"
	if code, h, text := get(a+"ui/index.html", "", false); code != 200 || !strings.Contains(text, "_orbita/v1.js") || !strings.Contains(h.Get("Content-Security-Policy"), "connect-src 'none'") {
		t.Fatal(code, h, text)
	}
	if code, _, text := get(uiPrefix+d.token+"/f/own/v/a.txt", "", false); code != 200 || text != "0123" {
		t.Fatal(code, text)
	}
	if code, _, text := get("/dev/files", "", true); code != 200 || !strings.Contains(text, "own/v/a.txt") || strings.Contains(text, devRuns) {
		t.Fatal(code, text)
	}
	os.WriteFile(filepath.Join(filepath.Dir(samples), "secret.txt"), []byte("s"), 0o600)
	for _, x := range []string{a + "scripts/echo.py", a + "plugin.yaml", uiPrefix + d.token + "/f/own/%2e%2e/secret.txt", uiPrefix + "x/a/ui/index.html"} {
		if code, _, _ := get(x, "", true); code == 200 {
			t.Error("served", x)
		}
	}
	// Other sites open in the browser of the author.
	if code, _, _ := get("/dev/files", "", false); code != 403 {
		t.Error("without the header", code)
	}
	if code, _, _ := get("/dev/files", "evil.example", true); code != 403 {
		t.Error("under another name", code)
	}
	// A mistake is told, and the last good state stays.
	mark := folderMark(dir)
	writeFiles(t, dir, map[string]string{pluginFile: "plugin_api: 1\nid: 5\n"})
	if folderMark(dir) == mark {
		t.Fatal("a change is not noticed")
	}
	step()
	if _, _, text := get("/dev/state?after=1", "", true); !strings.Contains(text, `"turn":2`) || !strings.Contains(text, "plugin.yaml: id") || !strings.Contains(text, "Малый плагин") {
		t.Fatal(text)
	}
}

// Versions of a plugin its author works on take each other's place.
func TestPluginDevInstall(t *testing.T) {
	r := newRobot(t, "a").trusted()
	installFiles(t, r.url, tinyFiles())
	dir := t.TempDir()
	c := &runClient{r.url, "admin"}
	var agreed []string
	put := func(text string, yes bool) error {
		files := tinyFiles()
		files["ui/app.js"] = text
		writeFiles(t, dir, files)
		p, err := localPlugin(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer p.drop()
		agreed, err = devInstall(c, p, agreed, yes)
		return err
	}
	for i := range 4 {
		if err := put(fmt.Sprint("// ", i), i == 0); err != nil {
			t.Fatal(i, err)
		}
	}
	p := r.q.plugin("com.example.tiny")
	if len(p.Versions) != 2 || p.Versions[0].Dev || !p.Versions[1].Dev || p.Current != p.Versions[1].N {
		t.Fatalf("%d versions", len(p.Versions))
	}
	// One that accepted work runs on stays.
	r.launch(workRequest{Template: tinyEcho})
	if err := put("// next", false); err != nil {
		t.Fatal(err)
	}
	if p := r.q.plugin("com.example.tiny"); len(p.Versions) != 3 {
		t.Fatalf("%d versions", len(p.Versions))
	}
}

func TestAppImageEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell script stands for the program")
	}
	exe := filepath.Join(t.TempDir(), "mytool")
	os.WriteFile(exe, []byte("#!/bin/sh\n[ \"$APPIMAGE_EXTRACT_AND_RUN\" = 1 ] && echo mytool 3.1\n"), 0o755)
	time.Sleep(10 * time.Millisecond)
	if got := findTools([]probe{{name: "mytool", commands: [][]string{{exe, "--version"}}}})["mytool"]; len(got) != 1 {
		t.Fatal("not found")
	}
	if env := strings.Join(toolEnv([]string{"PATH=/bin"}, map[string]string{"mytool": exe}), "\n"); !strings.Contains(env, bareAppImage) {
		t.Fatal(env)
	}
}
