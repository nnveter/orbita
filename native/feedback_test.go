package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// A file is the same file by its path and by its ID, whoever starts the tool
// and wherever the file is kept.
func TestPluginFileByPath(t *testing.T) {
	files := tinyFiles()
	files["templates/echo.yaml"] = strings.Replace(files["templates/echo.yaml"], "files: [", "streams: [", 1)
	files["templates/flow.yaml"] = strings.Replace(files["templates/flow.yaml"], "files: [", "streams: [", 1)
	flow, echo := "com.example.tiny:flow", tinyEcho
	r := newRobot(t, "a").trusted()
	installFiles(t, r.url, files)
	r.answer = func(j Job) Result { return Result{Output: j.Attach[0].File} }
	bucket := connectBucket(t, r.q, r.url, map[string][]byte{"far.txt": []byte("far")})
	bob := addUser(t, r.q, "bob", true)
	if err := work(r.url, "admin", workRequest{Action: "plugin-access", ID: "com.example.tiny", Plugin: &pluginRequest{Access: map[string][]string{"bob": {"run"}}}}, nil); err != nil {
		t.Fatal(err)
	}
	r.q.Lock()
	r.q.Shared = map[string]bool{"a": true}
	r.q.Unlock()
	near := r.put("in/near.txt", "near")
	own, err := r.q.storeText("bob", "in/near.txt", []byte("bob's"))
	if err != nil {
		t.Fatal(err)
	}
	lone, err := r.q.storeText("bob", "in/lone.txt", []byte("bob's"))
	if err != nil {
		t.Fatal(err)
	}
	// A path to nothing is said to be that, not a file nobody chose.
	refusedWith(t, work(r.url, "admin", workRequest{Action: "launch", Template: echo, Params: map[string]any{"file": "in/none.txt"}}, nil), "не найден: in/none.txt")
	for _, x := range []struct {
		key string
		f   StoredFile
	}{{"admin", near}, {"admin", bucket.file(t, "Архив/far.txt")}, {bob, own}, {bob, lone}} {
		for _, ref := range []string{x.f.ID, x.f.Name, "/" + x.f.Name} {
			for _, tool := range []string{echo, flow} {
				var s started
				if err := work(r.url, x.key, workRequest{Action: "launch", Template: tool, Params: map[string]any{"file": ref}}, &s); err != nil {
					t.Errorf("%s %s %s: %v", x.key[:1], ref, tool, err)
					continue
				}
				if s.Chain == "" {
					if j, _ := r.q.find(s.ID); len(j.Attach) != 1 || j.Attach[0].File != x.f.ID {
						t.Errorf("%s got %+v", ref, j.Attach)
					}
					continue
				}
				over := func() bool { return r.q.chain(s.Chain).State != "running" }
				r.until("the end", over)
				if c := r.q.chain(s.Chain); c.State != "done" {
					t.Errorf("%s %s %s: %s", x.key[:1], ref, tool, c.Error)
				}
			}
		}
	}
}

// Programs that answer with other codes than 0, or only without an argument.
func TestToolCheckCodes(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ORBITA_TEST_ANSWER", "1")
	pattern := regexp.MustCompile(`mytool (\d+\.\d+)`)
	for _, x := range []struct {
		cmd   []string
		codes []int
		found bool
	}{
		{[]string{exe, "-test.run=^TestToolAnswer$"}, nil, false},
		{[]string{exe, "-test.run=^TestToolAnswer$"}, []int{0}, false},
		{[]string{exe, "-test.run=^TestToolAnswer$"}, []int{0, 3}, true},
	} {
		got := findTools([]probe{{"mytool", [][]string{x.cmd}, pattern, x.codes}})["mytool"]
		if (len(got) == 1 && got[0].version == "2.5") != x.found {
			t.Errorf("%v: %+v", x.codes, got)
		}
	}

	// Without an argument only the file somebody agreed to is started.
	old := workRoot
	workRoot = t.TempDir()
	t.Cleanup(func() { workRoot = old })
	in := ToolInstall{URL: "https://example.com/git.exe", SHA256: strings.Repeat("ab", 32)}
	os.MkdirAll(toolDir(in), 0o755)
	os.WriteFile(toolExe(in), nil, 0o755)
	none := ""
	order := toolOrder{Name: "git", Check: ToolCheck{Command: "git", Arg: &none}, Install: &in}
	if p := order.probe(); len(p.commands) != 1 || !slices.Equal(p.commands[0], []string{toolExe(in)}) {
		t.Errorf("%v", p.commands)
	}
	order.Install = nil
	if p := order.probe(); len(p.commands) != 0 {
		t.Errorf("started from PATH without an argument: %v", p.commands)
	}
}

// TestToolAnswer is the program of the test above.
func TestToolAnswer(t *testing.T) {
	if os.Getenv("ORBITA_TEST_ANSWER") != "" {
		os.Stdout.WriteString("mytool 2.5\n")
		os.Exit(3)
	}
}

func TestToolCheckManifest(t *testing.T) {
	files := func(from, to string) map[string]string {
		m := strings.ReplaceAll(toolPlugin, "SUM", strings.Repeat("ab", 32))
		if !strings.Contains(m, from) {
			t.Fatal("no", from)
		}
		return map[string]string{pluginFile: strings.Replace(m, from, to, 1), "x.py": "", "t.yaml": "orbita: 1\nname: x\ntask: {program: {file: x.py}, environment: {tools: [mytool>=2]}, resources: {memory_mib: 256}}\n"}
	}
	for to, ok := range map[string]bool{"arg: --version, codes: [0, 1]": true, `arg: ""`: true, "arg: --version, codes: [-1]": false, "arg: --version, codes: [0, 300]": false} {
		if _, err := readTestPlugin(t, zipOf(t, files("arg: --version", to))); (err == nil) != ok {
			t.Error(to, err)
		}
	}
	// The name agents know a program by stays the same after an update.
	arg := "--version"
	if a, b := (PluginDepend{Tool: "x", Check: &ToolCheck{Command: "x", Arg: &arg}}).reported(), "x.p"+digest([]byte(`{"C":{"command":"x","arg":"--version"},"I":null}`))[:8]; a != b {
		t.Error(a, b)
	}
}

func TestUntarLinks(t *testing.T) {
	type entry struct{ name, link, text string }
	pack := func(list ...entry) string {
		var b bytes.Buffer
		z := gzip.NewWriter(&b)
		w := tar.NewWriter(z)
		for _, e := range list {
			h := &tar.Header{Name: e.name, Mode: 0o755, Size: int64(len(e.text)), Typeflag: tar.TypeReg}
			if e.link != "" {
				h.Typeflag, h.Linkname = tar.TypeSymlink, e.link
				if to, ok := strings.CutPrefix(e.link, "hard:"); ok {
					h.Typeflag, h.Linkname = tar.TypeLink, to
				}
			}
			if err := w.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
			w.Write([]byte(e.text))
		}
		w.Close()
		z.Close()
		p := filepath.Join(t.TempDir(), "a.tar.gz")
		os.WriteFile(p, b.Bytes(), 0o600)
		return p
	}
	dir := t.TempDir()
	if err := untar(pack(entry{"./b/libw.so.1", "libw.so.1.7", ""}, entry{"b/libw.so", "libw.so.1", ""}, entry{"b/libw.so.1.7", "", "code"}, entry{"bin/w", "../b/libw.so", ""}, entry{"hard", "hard:b/libw.so.1.7", ""}, entry{"b/gone", "nothing", ""}), dir, 1<<20); err != nil {
		t.Fatal(err)
	}
	for _, x := range []string{"b/libw.so.1", "b/libw.so", "bin/w", "hard"} {
		if b, err := os.ReadFile(filepath.Join(dir, x)); string(b) != "code" {
			t.Error(x, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, "b/gone")); err == nil {
		t.Error("a link to nothing is left")
	}
	for i, list := range [][]entry{
		{{"a", "../out", ""}}, {{"a", "/etc/passwd", ""}}, {{"d/a", "../../out", ""}}, {{"a", "hard:../out", ""}},
		{{"d", "e", ""}, {"d/x", "f", ""}, {"e/f", "", "1"}},
		{{"x", "", "1"}, {"x", "y", ""}, {"y", "", "2"}},
	} {
		if err := untar(pack(list...), t.TempDir(), 1<<20); err == nil {
			t.Error("accepted", i)
		}
	}
	if runtime.GOOS != "windows" {
		// Within the folder by its text, outside through another link.
		out := t.TempDir()
		in := filepath.Join(out, "in")
		os.MkdirAll(in, 0o755)
		os.WriteFile(filepath.Join(out, "secret"), []byte("s"), 0o600)
		err := untar(pack(entry{"r/f", "", "1"}, entry{"p/q/d", "../../r", ""}, entry{"x", "p/q/d/../../secret", ""}, entry{"p/secret", "", "own"}), in, 1<<20)
		if b, _ := os.ReadFile(filepath.Join(in, "x")); err != nil || string(b) != "own" {
			t.Errorf("a link leads out through another one: %v %q", err, b)
		}
	}
}

func TestPageRequirements(t *testing.T) {
	r := newRobot(t, "a", "b").trusted()
	files := tinyFiles("settings:\n", "dependencies:\n  - {tool: ffmpeg, title: FFmpeg}\n  - {tool: mytool, license: MIT, check: {command: mytool}, install: {linux-amd64: {url: 'https://example.com/m', sha256: "+strings.Repeat("ab", 32)+"}}}\nsettings:\n")
	installFiles(t, r.url, files)
	r.nodes[0].Tools["ffmpeg"] = []string{"7.1"}
	r.nodes[1].OS, r.nodes[1].Arch = "linux", "amd64"
	r.step()
	bob := addUser(t, r.q, "bob", true)
	must(t, r.url, workRequest{Action: "plugin-access", ID: "com.example.tiny", Plugin: &pluginRequest{Access: map[string][]string{"bob": {"run"}}}})
	r.q.Lock()
	r.q.Shared["b"] = true
	r.q.Unlock()
	ask := func(key string) map[string]uiNeed {
		var list []uiNeed
		if err := openTestPage(t, r.url, key).call(r.url, key, "tools.requirements", map[string]any{}, &list); err != nil {
			t.Fatal(err)
		}
		out := map[string]uiNeed{}
		for _, x := range list {
			out[x.Tool] = x
		}
		return out
	}
	if x := ask("admin"); x["ffmpeg"].Devices != 2 || x["ffmpeg"].Found != 1 || x["mytool"].Installable == 0 || !x["mytool"].CanInstall {
		t.Errorf("%+v", x)
	}
	if x := ask(bob); x["ffmpeg"].Devices != 1 || x["ffmpeg"].Found != 0 || x["mytool"].CanInstall {
		t.Errorf("%+v", x)
	}
}
