package main

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const demoPlugin = "dev.orbita.media-demo"

func (f *farm) tool(tool string, params map[string]any) started {
	f.t.Helper()
	var out started
	if err := work(f.url, "admin", workRequest{Action: "launch", Template: demoPlugin + ":" + tool, Params: params}, &out); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *farm) task(id string) Job {
	f.t.Helper()
	for end := time.Now().Add(3 * time.Minute); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		f.q.Lock()
		j, _ := f.q.find(id)
		f.q.Unlock()
		if j.State != "pending" {
			if j.State != "done" {
				f.t.Fatal(j.Name, j.State, j.Error)
			}
			return j
		}
	}
	f.t.Fatal("the task does not end")
	return Job{}
}

func (f *farm) read(id string) []byte {
	f.t.Helper()
	f.q.Lock()
	file := *f.q.storedFile(id)
	f.q.Unlock()
	rd := f.q.openFile(file)
	defer rd.Close()
	b, err := io.ReadAll(rd)
	if err != nil {
		f.t.Fatal(err)
	}
	return b
}

// Every tool of the example really runs: Main, two agents, FFmpeg, Python and
// WebAssembly. One part fails on the way and only it is run again.
func TestDemoPlugin(t *testing.T) {
	f := newFarm(t)
	files := folderFiles(t, "examples/plugins/media-demo")
	installFiles(t, f.url, files)
	trust(t, f.url, "a", "b")
	f.start(f.node("a"))
	f.start(f.node("b"))
	video := f.store("Видео/пример.mp4", sampleVideo(t, "s.mp4", 8, "25", x264...))

	frame := f.task(f.tool("frame", map[string]any{"source": video.ID, "at": 2}).ID)
	if len(frame.Outputs) != 1 || !strings.HasPrefix(string(f.read(frame.Outputs[0].File)), "\xff\xd8") {
		t.Fatalf("%+v", frame.Outputs)
	}
	rate := f.task(f.tool("bitrate", map[string]any{"source": video.ID, "step": 1}).ID)
	var r struct {
		Duration, Mean, Peak float64
		Kbps                 []float64
	}
	if err := json.Unmarshal(f.read(rate.Outputs[0].File), &r); err != nil || len(r.Kbps) < 8 || r.Peak <= 0 || r.Duration < 7.9 {
		t.Fatalf("%v %+v", err, r)
	}
	if j := f.task(f.tool("squares", map[string]any{"numbers": "3 4"}).ID); strings.TrimSpace(j.Output) != "9\n16" {
		t.Fatalf("%q", j.Output)
	}

	// Distributed: a part fails twice, so its own retries do not help; the
	// others keep their results.
	f.before = func(agent string, j Job) *Result {
		f.mu.Lock()
		defer f.mu.Unlock()
		if j.Stage == "measure" && j.PartID == "0002" && !slices.Contains(f.ran, "failed") {
			n := 0
			for _, x := range f.ran {
				if strings.HasSuffix(x, " measure 0002") {
					n++
				}
			}
			if n >= 2 {
				f.ran = append(f.ran, "failed")
			}
			return &Result{Error: "сбой"}
		}
		return nil
	}
	c := f.wait(f.tool("brightness", map[string]any{"source": video.ID, "segment": 1}).Chain, 3*time.Minute)
	if c.State != "failed" || !strings.Contains(c.Error, "сбой") {
		t.Fatal(c.State, c.Error)
	}
	// What the parts that had ended have made is kept: the same runs, not new
	// ones. Those that still waited were cancelled with the group and run now.
	parts := func() map[string]Job {
		f.q.Lock()
		defer f.q.Unlock()
		out := map[string]Job{}
		for _, j := range f.q.Jobs {
			if j.Parent == c.stage("measure").Job && j.Spec == "" {
				out[j.PartID] = j
			}
		}
		return out
	}
	before := parts()
	if err := work(f.url, "admin", workRequest{Action: "chain-redo", ID: c.ID, Stage: "measure"}, nil); err != nil {
		t.Fatal(err)
	}
	c = f.done(c.ID)
	after, agents := parts(), map[string]bool{}
	for id, was := range before {
		now := after[id]
		agents[now.Worker] = true
		if now.State != "done" || id == "0002" && was.State != "failed" || was.State == "done" && (was.Finished != now.Finished || was.Worker != now.Worker || len(was.Tries) != len(now.Tries)) {
			t.Errorf("part %s: %s on %s, then %s on %s", id, was.State, was.Worker, now.State, now.Worker)
		}
	}
	if len(agents) != 2 || len(before) != 8 {
		t.Fatal("agents", agents, "parts", len(before))
	}
	var total struct {
		Frames     int
		Brightness float64
	}
	if json.Unmarshal([]byte(c.stage("report").Output), &total); total.Frames < 198 || total.Frames > 202 || total.Brightness <= 0 {
		t.Fatal(c.stage("report").Output)
	}
	f.before = nil

	// The page does the same through its own calls.
	var p testPage
	if err := work(f.url, "admin", workRequest{Action: "plugin-ui-open", ID: demoPlugin, Plugin: &pluginRequest{uiRequest: uiRequest{Page: "analyzer", Files: []string{video.ID}}}}, &p); err != nil {
		t.Fatal(err)
	}
	var run struct{ ID string }
	if err := p.call(f.url, "admin", "tools.run", map[string]any{"tool": "bitrate", "params": map[string]any{"source": video.ID, "step": 0.5}}, &run); err != nil {
		t.Fatal(err)
	}
	f.task(run.ID)
	var res uiRun
	if err := p.call(f.url, "admin", "runs.get", map[string]any{"id": run.ID}, &res); err != nil || len(res.Files) != 1 || res.Files[0].Name != "bitrate.json" {
		t.Fatalf("%v %+v", err, res)
	}

	// Main restarts: everything is still there.
	q, err := openQueue(f.q.file)
	if err != nil {
		t.Fatal(err)
	}
	if x := q.plugin(demoPlugin); x == nil || x.Current != 1 || !slices.Equal(x.version(0).Manifest.Permissions, f.q.plugin(demoPlugin).version(0).Manifest.Permissions) {
		t.Fatal("the plugin is lost")
	}
}

// The library example takes its packages from PyPI.
func TestDemoPluginLibrary(t *testing.T) {
	if os.Getenv("ORBITA_NET_TEST") == "" {
		t.Skip("set ORBITA_NET_TEST=1 to download packages from PyPI")
	}
	f := newFarm(t)
	installFiles(t, f.url, folderFiles(t, "examples/plugins/media-demo"))
	trust(t, f.url, "a")
	f.start(f.node("a"))
	at := filepath.Join(t.TempDir(), "t.csv")
	os.WriteFile(at, []byte("город;цена\nА;1,5\nБ;2,5\n=1+1;3\n"), 0o644)
	csv := f.store("t.csv", at)
	j := f.task(f.tool("table", map[string]any{"source": csv.ID}).ID)
	if !strings.Contains(j.Output, `"sum": 7.0`) || !strings.HasPrefix(string(f.read(j.Outputs[0].File)), "PK") {
		t.Fatal(j.Output)
	}
}

// A container of a plugin has no network, no rights and nothing to write to
// but the result.
func TestPluginSandbox(t *testing.T) {
	if os.Getenv("ORBITA_DOCKER_TEST") == "" {
		t.Skip("set ORBITA_DOCKER_TEST=1 to run containers")
	}
	const image = "alpine"
	if out, err := exec.Command("docker", "pull", "-q", image).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	pin := strings.TrimSpace(output(20*time.Second, "docker", "image", "inspect", "--format", "{{index .RepoDigests 0}}", image))
	f := newFarm(t)
	script := `set -u
id -u
cat $CLUSTER_PLUGIN/data.txt
touch /plugin/x 2>/dev/null && echo "wrote package"
touch /x 2>/dev/null && echo "wrote root"
touch /tmp/x && echo "tmp ok"
ls /var/run/docker.sock 2>/dev/null && echo "docker socket"
wget -T 3 -q -O- http://1.1.1.1 >/dev/null 2>&1 && echo "network"
grep CapEff /proc/self/status
echo made > $CLUSTER_OUTPUT/made.txt
`
	installFiles(t, f.url, map[string]string{
		pluginFile: "plugin_api: 1\nid: com.example.box\nname: Коробка\nversion: 1.0.0\nauthor: a\nlicense: MIT\npermissions: [files.write.outputs]\ntools: [{id: box, name: Коробка, template: t.yaml}]\n",
		"t.yaml":   "orbita: 1\nname: x\ntask:\n  program: {image: '" + pin + "', args: [sh, /plugin/run.sh]}\n  resources: {cpu: 1, memory_mib: 256, timeout: 60}\n",
		"run.sh":   script, "data.txt": "from package\n"})
	n := f.node("a")
	n.Builders = []string{"image"}
	f.start(n) // not trusted: a closed container needs no trust
	var out started
	if err := work(f.url, "admin", workRequest{Action: "launch", Template: "com.example.box:box"}, &out); err != nil {
		t.Fatal(err)
	}
	j := f.task(out.ID)
	t.Log(j.Output)
	for _, bad := range []string{"wrote", "docker socket", "network"} {
		if strings.Contains(j.Output, bad) {
			t.Error(bad)
		}
	}
	for _, good := range []string{"from package", "tmp ok", "CapEff:\t0000000000000000"} {
		if !strings.Contains(j.Output, good) {
			t.Error("no", good)
		}
	}
	if len(j.Outputs) != 1 {
		t.Fatal(j.Outputs)
	}
}
