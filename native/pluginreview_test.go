package main

// Cases found by the review of the first version of plugins.

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const tinyID = "com.example.tiny"

func must(t *testing.T, url string, req workRequest) {
	t.Helper()
	if err := work(url, "admin", req, nil); err != nil {
		t.Fatal(err)
	}
}

func TestPluginPinnedChainAfterPurge(t *testing.T) {
	r := newRobot(t, "a").trusted()
	first := installFiles(t, r.url, tinyFiles())
	run := r.launch(workRequest{Text: "orbita: 1\nname: Outer\nstages: [{id: step, template: '" + tinyEcho + "'}]\n"})
	done := func(id string) Job {
		r.until("outer finished", func() bool { return r.q.chain(id).State != "running" })
		c := r.q.chain(id)
		if c.State != "done" {
			t.Fatal(c.State, c.Error)
		}
		j, ok := r.q.find(c.stage("step").Job)
		if !ok || j.Plugin == nil {
			t.Fatal("missing plugin job")
		}
		return j
	}
	old := done(run.Chain)
	if old.Module != first.Hash {
		t.Fatal("bad fixture")
	}
	must(t, r.url, workRequest{Action: "plugin-remove", ID: tinyID, Plugin: &pluginRequest{Data: true}})
	v2 := tinyFiles("version: 1.0.0", "version: 2.0.0")
	v2["scripts/echo.py"] = "print(2)\n"
	newest := installFiles(t, r.url, v2)
	if newest.Hash == first.Hash {
		t.Fatal("expected a different package")
	}
	var repeated started
	if err := work(r.url, "admin", workRequest{Action: "relaunch", ID: run.Chain, Latest: false}, &repeated); err != nil {
		t.Log("exact repeat refused:", err)
		return
	}
	got := done(repeated.Chain)
	if got.Module != old.Module {
		t.Fatalf("exact repeat switched packages: %s (#%d, %s) -> %s (#%d, %s)", old.Plugin.Version, old.Plugin.N, old.Module[:12], got.Plugin.Version, got.Plugin.N, got.Module[:12])
	}
}

func TestPluginPendingDependency(t *testing.T) {
	for _, action := range []string{"disable", "update", "remove"} {
		t.Run(action, func(t *testing.T) {
			r := newRobot(t, "a").trusted()
			files := map[string]string{pluginFile: strings.NewReplacer("SUM", strings.Repeat("ab", 32), "command: mytool", "command: git", "pattern: 'mytool ", "pattern: 'git version ").Replace(toolPlugin), "t.yaml": "orbita: 1\nname: x\ntask: {program: {file: x.py}, environment: {tools: [mytool>=2]}, resources: {memory_mib: 256}}\n", "x.py": ""}
			installFiles(t, r.url, files)
			n := &r.nodes[0]
			n.Arch = "amd64"
			config := func() agentConfig {
				var cfg agentConfig
				if err := call(r.url, "config", "worker", Poll{Node: *n}, &cfg); err != nil {
					t.Fatal(err)
				}
				return cfg
			}
			before := config()
			if len(before.Programs) != 1 {
				t.Fatalf("setup: %v", before.Programs)
			}
			key := before.Programs[0].Name
			// Run the agent's real probes for custom dependencies. Preserve ordinary tools of the robot.
			inventory := func(cfg agentConfig) []string {
				var list []probe
				var wanted []string
				for _, o := range cfg.Programs {
					list = append(list, o.probe())
					wanted = append(wanted, o.Name)
				}
				c := &toolChest{found: findTools(list), at: time.Now()}
				report, _ := c.report()
				delete(n.Tools, key)
				for _, name := range wanted {
					if len(report[name]) == 0 {
						t.Fatalf("fixture needs Git >= 2.37 on PATH, probe %s", name)
					}
					n.Tools[name] = report[name]
					t.Logf("agent found %v as %s", report[name], name)
				}
				return wanted
			}
			inventory(before)
			run := r.launch(workRequest{Template: "com.example.tools:use"})
			j, _ := r.q.find(run.ID)
			if j.State != "pending" || lacksTool(j, *n) != "" || r.q.refusal(j, *n).Code != "" {
				t.Fatal("fixture not runnable", j.State, j.Tools, r.q.refusal(j, *n))
			}
			if action == "update" {
				files[pluginFile] = strings.NewReplacer("version: 1.0.0", "version: 1.1.0", "arg: --version", "arg: -v").Replace(files[pluginFile])
				installFiles(t, r.url, files)
			} else {
				must(t, r.url, workRequest{Action: "plugin-" + action, ID: "com.example.tools"})
			}
			wanted := inventory(config())
			if why := r.q.refusal(j, *n); why.Code != "" {
				t.Fatalf("accepted version %s needs %v; /config now requests %v; refusal=%+v", j.Plugin.Version, j.Tools, wanted, why)
			}
		})
	}
}

func TestPluginReleasePolicy(t *testing.T) {
	for _, version := range []string{"0.9.0", "1.1.0-rc.1", "1.0.0"} {
		t.Run(version, func(t *testing.T) {
			q, url := newMain(t)
			h := newHub(t, q)
			h.add("me/tiny", 7, false)
			h.release("me/tiny", tinyFiles(), "v1.0.0")
			p, err := install(t, url, "admin", PluginSource{Repo: "me/tiny"})
			if err != nil {
				t.Fatal(err)
			}
			yes := true
			must(t, url, workRequest{Action: "plugin-settings", ID: tinyID, Plugin: &pluginRequest{AutoUpdate: &yes}})
			files := tinyFiles("version: 1.0.0", "version: "+version)
			files["scripts/echo.py"] = "print('changed')\n"
			h.release("me/tiny", files, "v1.1.0")
			must(t, url, workRequest{Action: "plugin-check", ID: tinyID})
			q.autoUpdatePlugin(tinyID)
			cur := q.plugin(tinyID).version(0)
			if cur.Hash != p.Hash {
				t.Fatalf("stable tag v1.1.0 auto-installed manifest %s over 1.0.0 (previews disabled)", cur.Manifest.Version)
			}
		})
	}
}

func TestPluginSettingsUpdate(t *testing.T) {
	r := newRobot(t, "a").trusted()
	installFiles(t, r.url, tinyFiles())
	set := func(values map[string]any) {
		must(t, r.url, workRequest{Action: "plugin-settings", ID: tinyID, Plugin: &pluginRequest{Settings: values}})
	}
	set(map[string]any{"greeting": "before"})
	installFiles(t, r.url, tinyFiles("version: 1.0.0", "version: 1.1.0", "tools:\n", "  - {name: tenant, type: string, required: true}\ntools:\n"))
	var got started
	err := work(r.url, "admin", workRequest{Action: "launch", Template: tinyEcho}, &got)
	if err != nil {
		t.Log("missing setting rejected", err)
		return
	}
	j, _ := r.q.find(got.ID)
	if j.Env["PLUGIN_GREETING"] != "before" || j.Env["PLUGIN_TENANT"] == "" {
		t.Fatalf("accepted incomplete configuration and lost existing value: PLUGIN_GREETING=%q PLUGIN_TENANT=%q", j.Env["PLUGIN_GREETING"], j.Env["PLUGIN_TENANT"])
	}
}

// Pause the local GitHub fixture at the download. No live GitHub access.
func TestPluginAutoUpdateInterleaving(t *testing.T) {
	for _, op := range []string{"remove", "rollback", "cancelAuto"} {
		t.Run(op, func(t *testing.T) {
			q, url := newMain(t)
			h := newHub(t, q)
			const repo = "me/tiny"
			h.add(repo, 7, false)
			h.release(repo, tinyFiles(), "v1.0.0")
			if _, err := install(t, url, "admin", PluginSource{Repo: repo}); err != nil {
				t.Fatal(err)
			}
			h.release(repo, tinyFiles("version: 1.0.0", "version: 1.1.0"), "v1.1.0")
			if _, err := install(t, url, "admin", PluginSource{Repo: repo}); err != nil {
				t.Fatal(err)
			}
			h.release(repo, tinyFiles("version: 1.0.0", "version: 1.2.0"), "v1.2.0")
			setAuto := func(b bool) {
				must(t, url, workRequest{Action: "plugin-settings", ID: tinyID, Plugin: &pluginRequest{AutoUpdate: &b}})
			}
			setAuto(true)
			must(t, url, workRequest{Action: "plugin-check", ID: tinyID})
			zipStarted, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			pause := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "/zipball/") {
					close(zipStarted)
					select {
					case <-release:
					case <-time.After(12 * time.Second):
						http.Error(w, "test timed out", 500)
						return
					}
				}
				h.serve(w, r)
			}))
			defer pause.Close()
			q.gh = newGitHub(pause.URL)
			go func() { defer close(done); q.autoUpdatePlugin(tinyID) }()
			select {
			case <-zipStarted:
			case <-time.After(8 * time.Second):
				t.Fatal("did not fetch available update")
			}
			switch op {
			case "remove":
				must(t, url, workRequest{Action: "plugin-remove", ID: tinyID})
			case "rollback":
				must(t, url, workRequest{Action: "plugin-rollback", ID: tinyID, Version: 1})
			case "cancelAuto":
				setAuto(false)
			}
			close(release)
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("update blocked")
			}
			p := q.plugin(tinyID)
			if op == "remove" && (p == nil || p.Removed > 0) {
				return
			}
			if p == nil {
				t.Fatal("record disappeared")
			}
			if p.Current == 3 || op == "remove" || op == "rollback" && p.Current != 1 || op == "cancelAuto" && p.Current != 2 {
				t.Fatalf("after %s a stale download committed: current=%d, removed=%v, auto=%v", op, p.Current, p.Removed != 0, p.AutoUpdate)
			}
		})
	}
}

func TestPluginStaleDeviceOrder(t *testing.T) {
	r := newRobot(t, "a").trusted()
	n := &r.nodes[0]
	n.Arch = "amd64"
	const plugin = "com.example.tools"
	sum1, sum2 := strings.Repeat("ab", 32), strings.Repeat("cd", 32)
	files := map[string]string{pluginFile: strings.Replace(toolPlugin, "SUM", sum1, 1), "t.yaml": "orbita: 1\nname: x\ntask: {program: {file: x.py}, environment: {tools: [mytool>=2]}, resources: {memory_mib: 256}}\n", "x.py": ""}
	installFiles(t, r.url, files)
	r.step()
	must(t, r.url, workRequest{Action: "plugin-tool-install", ID: plugin, Plugin: &pluginRequest{Tool: "mytool", Device: "a", Hash: sum1}})
	files[pluginFile] = strings.NewReplacer("version: 1.0.0", "version: 1.1.0", sum1, sum2).Replace(files[pluginFile])
	installFiles(t, r.url, files)
	var cfg agentConfig
	if err := call(r.url, "config", "worker", Poll{Node: *n}, &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Programs) != 1 || cfg.Programs[0].Install != nil {
		t.Fatal("expected new package to await consent")
	}
	var d struct{ Needs []pluginDependView }
	if err := work(r.url, "admin", workRequest{Action: "plugin", ID: plugin}, &d); err != nil {
		t.Fatal(err)
	}
	if len(d.Needs) != 1 || d.Needs[0].Lack["a"] == "" || d.Needs[0].Install["linux-amd64"].SHA256 != sum2 {
		t.Fatalf("bad setup: %+v", d.Needs)
	}
	if status, ok := d.Needs[0].Orders["a"]; ok {
		t.Fatalf("new hash awaits consent but panel hides Prepare: orders[a]=%q, install sent to agent=false", status)
	}
}

func TestPluginChainRetryAfterRevoke(t *testing.T) {
	r := newRobot(t, "a").trusted()
	const plugin = "com.example.tiny"
	files := tinyFiles()
	files["templates/flow.yaml"] = "orbita: 1\nname: Simple\nstages: [{id: step, template: echo}]\n"
	installFiles(t, r.url, files)
	r.q.Shared["a"] = true
	key := addUser(t, r.q, "bob", false)
	access := func(rights []string) {
		must(t, r.url, workRequest{Action: "plugin-access", ID: plugin, Plugin: &pluginRequest{Access: map[string][]string{"bob": rights}}})
	}
	access([]string{"run:flow"})
	var start started
	launch := workRequest{Action: "launch", Template: plugin + ":flow"}
	if err := work(r.url, key, launch, &start); err != nil {
		t.Fatal(err)
	}
	r.until("first complete", func() bool { return r.q.chain(start.Chain).State != "running" })
	if c := r.q.chain(start.Chain); c.State != "done" {
		t.Fatal(c.Error)
	}
	access(nil)
	if err := work(r.url, key, launch, nil); err == nil {
		t.Fatal("fixture: grant was not cleared")
	}
	// A user-initiated retry should follow the same policy as a new launch.
	if err := work(r.url, key, workRequest{Action: "chain-retry", ID: start.Chain, Stage: "step"}, nil); err != nil {
		return
	}
	r.until("retry complete", func() bool { return r.q.chain(start.Chain).State != "running" })
	if c := r.q.chain(start.Chain); c.State == "done" && r.count("step") == 2 {
		t.Fatal("manual repeat ran again after the plugin grant was cleared; fresh launch was refused")
	}
}

// Use ordinary compressible CSV. The Main is the local httptest fixture.
func TestPluginPluginPackRoundTrip(t *testing.T) {
	_, url := newMain(t)
	dir := t.TempDir()
	write := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for path, data := range tinyFiles() {
		target := filepath.Join(dir, path)
		write(os.MkdirAll(filepath.Dir(target), 0700))
		write(os.WriteFile(target, []byte(data), 0600))
	}
	file, err := os.Create(filepath.Join(dir, "values.csv"))
	write(err)
	w := bufio.NewWriter(file)
	for i, size := 0, 0; size < 65<<20; i++ {
		n, err := w.WriteString(strconv.Itoa(i) + ",example,approved,2026-01-01,115\n")
		write(err)
		size += n
	}
	write(w.Flush())
	write(file.Close())
	packed := filepath.Join(t.TempDir(), "source.zip")
	raw, err := os.Create(packed)
	write(err)
	_, err = packProject(dir, raw)
	write(err)
	write(raw.Close())
	client := runClient{base: url, key: "admin"}
	preview := func(path string) (pluginPreview, error) {
		k, err := client.program("sample.zip", path)
		if err != nil {
			return pluginPreview{}, err
		}
		var p pluginPreview
		err = work(url, "admin", workRequest{Action: "plugin-preview", Plugin: &pluginRequest{Module: k.Module}}, &p)
		if err == nil {
			write(work(url, "admin", workRequest{Action: "plugin-cancel", Plugin: &pluginRequest{Token: p.Token}}, nil))
		}
		return p, err
	}
	orig, err := preview(packed)
	write(err)
	p, err := localPlugin(dir)
	write(err)
	defer p.drop()
	p.close()
	if orig.Hash != p.hash {
		t.Fatal("different package")
	}
	info, err := os.Stat(packed)
	write(err)
	out, err := os.Stat(p.file)
	write(err)
	t.Logf("compressed ZIP %d B accepted by Main; CLI archive %d B; same package %s; limit %d B", info.Size(), out.Size(), p.hash[:12], maxPluginZip)
	if _, err := preview(p.file); err != nil {
		t.Fatalf("plugin pack/check succeeded, preview of output failed: %v", err)
	}
}

// A pinned number of a package that is gone is refused, also in a schedule,
// and a new installation gets numbers of its own.
func TestPluginNumbersAreNotReused(t *testing.T) {
	r := newRobot(t, "a").trusted()
	installFiles(t, r.url, tinyFiles())
	must(t, r.url, workRequest{Action: "schedule", Schedule: &workSchedule{Launch: Launch{Template: tinyEcho, Version: 1}, Cron: "0 0 1 1 *"}})
	must(t, r.url, workRequest{Action: "plugin-remove", ID: tinyID, Plugin: &pluginRequest{Data: true}})
	if r.q.plugin(tinyID) != nil {
		t.Fatal("the record stays")
	}
	r.reopen()
	installFiles(t, r.url, tinyFiles("version: 1.0.0", "version: 2.0.0"))
	if n := r.q.plugin(tinyID).Current; n != 2 {
		t.Fatal("number", n)
	}
	r.q.Lock()
	sched := r.q.Schedules[0]
	r.q.Unlock()
	r.q.startLater(sched, time.Now())
	if e := r.q.Schedules[0].Error; !strings.Contains(e, "больше не хранится") {
		t.Fatal(e)
	}
}

// The right is asked of the one who retries, not of the plugin's author; the
// inner tools of the chain need none.
func TestPluginChainRetryRight(t *testing.T) {
	r := newRobot(t, "a").trusted()
	files := tinyFiles()
	files["templates/flow.yaml"] = "orbita: 1\nname: Simple\nstages: [{id: step, template: echo}]\n"
	installFiles(t, r.url, files)
	r.q.Shared["a"] = true
	key := addUser(t, r.q, "bob", false)
	access := func(rights ...string) {
		must(t, r.url, workRequest{Action: "plugin-access", ID: tinyID, Plugin: &pluginRequest{Access: map[string][]string{"bob": rights}}})
	}
	access("run:flow")
	var run started
	if err := work(r.url, key, workRequest{Action: "launch", Template: tinyID + ":flow"}, &run); err != nil {
		t.Fatal(err)
	}
	over := func() { r.until("the end", func() bool { return r.q.chain(run.Chain).State != "running" }) }
	over()
	retry := func(action string) error {
		return work(r.url, key, workRequest{Action: action, ID: run.Chain, Stage: "step"}, nil)
	}
	if err := retry("chain-retry"); err != nil {
		t.Fatal(err)
	}
	over()
	access()
	refusedWith(t, retry("chain-retry"), "недоступен")
	refusedWith(t, retry("chain-redo"), "недоступен")
}

// Only named rights move, whatever else the plugin has been given meanwhile.
func TestPluginAccessChanges(t *testing.T) {
	q, url := newMain(t)
	installFiles(t, url, tinyFiles())
	addUser(t, q, "bob", false)
	addUser(t, q, "eva", false)
	set := func(r pluginRequest) {
		must(t, url, workRequest{Action: "plugin-access", ID: tinyID, Plugin: &r})
	}
	set(pluginRequest{Access: map[string][]string{"bob": {"run:echo", "run:gone"}, "eva": {"configure"}}})
	set(pluginRequest{Changed: map[string]map[string]bool{}})
	set(pluginRequest{Changed: map[string]map[string]bool{"bob": {"run:echo": false, "view": true}, "*": {"run": true}}})
	got := q.plugin(tinyID).Access
	if len(got) != 3 || !slices.Equal(got["bob"], []string{"run:gone", "view"}) || !slices.Equal(got["eva"], []string{"configure"}) || !slices.Equal(got["*"], []string{"run"}) {
		t.Fatal(got)
	}
}

func TestPluginSettingsMerge(t *testing.T) {
	q, url := newMain(t)
	installFiles(t, url, tinyFiles("tools:\n", "  - {name: mode, type: string, default: normal}\ntools:\n"))
	set := func(merge bool, values map[string]any) map[string]any {
		must(t, url, workRequest{Action: "plugin-settings", ID: tinyID, Plugin: &pluginRequest{Settings: values, Merge: merge}})
		return q.plugin(tinyID).Settings
	}
	set(false, map[string]any{"greeting": "first", "mode": "custom"})
	if got := set(true, map[string]any{"greeting": "second"}); got["mode"] != "custom" || got["greeting"] != "second" {
		t.Fatal(got)
	}
	if got := set(true, map[string]any{"mode": ""}); got["mode"] != "normal" {
		t.Fatal(got)
	}
	if got := set(false, map[string]any{"greeting": "third"}); got["mode"] != "normal" {
		t.Fatal(got)
	}
}

// A user who may only look after the settings has the card and nothing more.
func TestPluginConfigureOnly(t *testing.T) {
	q, url := newMain(t)
	installFiles(t, url, tinyFiles("tools:\n", "  - {name: tenant, type: string, required: true}\ntools:\n"))
	eva := addUser(t, q, "eva", false)
	must(t, url, workRequest{Action: "plugin-access", ID: tinyID, Plugin: &pluginRequest{Access: map[string][]string{"eva": {"configure"}}}})
	links := func() []pluginLink { q.Lock(); defer q.Unlock(); return q.pluginLinks("eva") }
	if l := links(); len(l) != 1 || len(l[0].Tools)+len(l[0].Pages) != 0 {
		t.Fatalf("%+v", l)
	}
	refusedWith(t, work(url, eva, workRequest{Action: "launch", Template: tinyEcho}, nil), "недоступен")
	refusedWith(t, work(url, "admin", workRequest{Action: "launch", Template: tinyEcho}, nil), "требует настройки")
	refusedWith(t, work(url, "admin", workRequest{Action: "plugin-ui-open", ID: tinyID, Plugin: &pluginRequest{uiRequest: uiRequest{Page: "main"}}}, nil), "требует настройки")
	if err := work(url, eva, workRequest{Action: "plugin-settings", ID: tinyID, Plugin: &pluginRequest{Settings: map[string]any{"tenant": "x"}}}, nil); err != nil {
		t.Fatal(err)
	}
	must(t, url, workRequest{Action: "launch", Template: tinyEcho})
	// Without computing the card is still theirs, other work is not.
	q.Lock()
	q.tenant("eva").Access = []string{accessStorage}
	q.Unlock()
	if err := work(url, eva, workRequest{Action: "plugin", ID: tinyID}, nil); err != nil {
		t.Fatal(err)
	}
	if work(url, eva, workRequest{Action: "templates"}, nil) == nil {
		t.Fatal("work without the right to it")
	}
}

func TestPluginPreviewsMakeRoom(t *testing.T) {
	q, url := newMain(t)
	var last pluginPreview
	for range keptPreviews + 3 {
		p, err := previewZip(t, url, "admin", zipOf(t, tinyFiles()))
		if err != nil {
			t.Fatal(err)
		}
		last = p
	}
	n := 0
	q.staged.Range(func(any, any) bool { n++; return true })
	if n != keptPreviews {
		t.Fatal("previews kept:", n)
	}
	must(t, url, workRequest{Action: "plugin-install", Plugin: agree(last)})
	q.tidyPlugins(time.Now().Add(48 * time.Hour))
}

// The last script starts the panel, so everything it calls must be there.
func TestPanelStartsLast(t *testing.T) {
	b, err := assets.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	if all := strings.Split(string(b), "<script defer src=\""); !strings.HasPrefix(all[len(all)-1], "/hosting.js\"") {
		t.Fatal("hosting.js must be the last script")
	}
}
