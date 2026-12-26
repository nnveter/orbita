package main

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type testPage struct {
	Session, URL string
	Context      struct {
		Files []uiFile
		Tools []struct{ ID string }
	}
}

func openTestPage(t *testing.T, link, key string, files ...string) testPage {
	t.Helper()
	var p testPage
	if err := work(link, key, workRequest{Action: "plugin-ui-open", ID: "com.example.tiny", Plugin: &pluginRequest{uiRequest: uiRequest{Page: "main", Files: files}}}, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func (p testPage) call(link, key, method string, args any, out any) error {
	b, _ := json.Marshal(args)
	return work(link, key, workRequest{Action: "plugin-ui-call", ID: "com.example.tiny", Plugin: &pluginRequest{uiRequest: uiRequest{Session: p.Session, Method: method, Args: b}}}, out)
}

func fetch(t *testing.T, link string) (int, http.Header, string) {
	t.Helper()
	resp, err := http.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

func TestPluginPageFiles(t *testing.T) {
	r := newRobot(t, "a").trusted()
	installFiles(t, r.url, tinyFiles())
	p := openTestPage(t, r.url, "admin")
	code, h, text := fetch(t, r.url+p.URL)
	policy := h.Get("Content-Security-Policy")
	if code != 200 || !strings.Contains(text, `<head><script src="`+strings.TrimSuffix(p.URL, "ui/index.html")+`_orbita/v1.js">`) {
		t.Fatal(code, text)
	}
	for _, x := range []string{"sandbox allow-scripts;", "default-src 'none'", "connect-src 'none'", "form-action 'none'", "base-uri 'none'", "frame-ancestors 'self'"} {
		if !strings.Contains(policy, x) {
			t.Error("no", x, "in", policy)
		}
	}
	if strings.Contains(policy, "allow-same-origin") || strings.Contains(policy, "'unsafe-eval'") || strings.Contains(strings.Split(policy, "style-src")[0], "unsafe-inline") {
		t.Error(policy)
	}
	base := r.url + strings.TrimSuffix(p.URL, "ui/index.html")
	if code, h, _ := fetch(t, base+"ui/app.js"); code != 200 || !strings.HasPrefix(h.Get("Content-Type"), "text/javascript") {
		t.Fatal(code, h)
	}
	if code, _, text := fetch(t, base+"_orbita/v1.js"); code != 200 || !strings.Contains(text, "window.orbita") {
		t.Fatal(code)
	}
	for _, x := range []string{"scripts/echo.py", "templates/echo.yaml", "plugin.yaml", "../../../etc/passwd", "ui/%2e%2e/scripts/echo.py", "none.js"} {
		if code, _, text := fetch(t, base+x); code == 200 && !strings.Contains(text, "<title>Орбита") {
			t.Error("served", x, text)
		}
	}
	if code, _, _ := fetch(t, r.url+uiPrefix+strings.Repeat("A", 52)+"/a/ui/index.html"); code != 404 {
		t.Fatal(code)
	}
	// The panel itself may show only these frames.
	_, h, _ = fetch(t, r.url+"/")
	if x := h.Get("Content-Security-Policy"); !strings.Contains(x, "frame-src 127.0.0.1") || !strings.Contains(x, uiPrefix+" ") {
		t.Fatal(x)
	}
}

func TestPluginPageCalls(t *testing.T) {
	r := newRobot(t, "a").trusted()
	installFiles(t, r.url, tinyFiles())
	mine, other := r.put("a/mine.txt", "0123456789"), r.put("b/other.txt", "secret")
	p := openTestPage(t, r.url, "admin", mine.ID)
	do := func(method string, args, out any) error { return p.call(r.url, "admin", method, args, out) }
	type m = map[string]any
	if len(p.Context.Files) != 1 || p.Context.Files[0].Name != "mine.txt" || len(p.Context.Tools) != 3 {
		t.Fatalf("%+v", p.Context)
	}
	var got struct {
		Data string
		Size int64
	}
	if err := do("files.read", m{"id": mine.ID, "offset": 2, "length": 3}, &got); err != nil {
		t.Fatal(err)
	}
	if b, _ := base64.StdEncoding.DecodeString(got.Data); string(b) != "234" || got.Size != 10 {
		t.Fatalf("%s %d", b, got.Size)
	}
	for _, x := range []string{"files.read", "files.url"} {
		refusedWith(t, do(x, m{"id": other.ID}, nil), "не выбран")
	}
	refusedWith(t, do("files.info", m{"ids": []string{other.ID}}, nil), "не выбран")
	refusedWith(t, do("files.list", m{"id": "folder:b"}, nil), "не выбрана")
	var link string
	if err := do("files.url", m{"id": mine.ID}, &link); err != nil {
		t.Fatal(err)
	}
	if code, h, text := fetch(t, r.url+link); code != 200 || text != "0123456789" || !strings.Contains(h.Get("Content-Security-Policy"), "sandbox") {
		t.Fatal(code, text)
	}
	if code, _, _ := fetch(t, r.url+strings.Replace(link, mine.ID, other.ID, 1)); code != 404 {
		t.Fatal("a file nobody chose is served", code)
	}

	// Only tools of the plugin, only with files that were chosen.
	refusedWith(t, do("tools.run", m{"tool": "video"}, nil), "не найден")
	refusedWith(t, do("tools.run", m{"tool": "echo", "params": m{"file": other.ID}}, nil), "не выбран")
	refusedWith(t, do("tools.run", m{"tool": "echo", "params": m{"file": "folder:"}}, nil), "не выбран")
	refusedWith(t, do("tools.run", m{"tool": "echo", "params": m{"none": 1}}, nil), "нет параметра")
	refusedWith(t, do("tools.run", m{"tool": "echo", "template": "orbita-video"}, nil), "Некорректные аргументы")
	refusedWith(t, do("action", m{}, nil), "Неизвестный вызов")
	refusedWith(t, do("runs.cancel", m{"id": "x"}, nil), "не разрешено")
	var run struct{ ID, Kind string }
	if err := do("tools.run", m{"tool": "echo", "params": m{"file": mine.ID}, "requestId": "one"}, &run); err != nil || run.Kind != "task" {
		t.Fatal(err, run)
	}
	again := run
	if err := do("tools.run", m{"tool": "echo", "params": m{"file": mine.ID}, "requestId": "one"}, &again); err != nil || again.ID != run.ID {
		t.Fatal("a repeated call started another task", err)
	}
	r.files = func(Job) map[string]string { return map[string]string{"out.json": "{}"} }
	r.until("the run", func() bool { j, _ := r.q.find(run.ID); return j.State == "done" })
	var res uiRun
	if err := do("runs.get", m{"id": run.ID}, &res); err != nil || res.State != "done" || res.Output != "ok" || len(res.Files) != 1 {
		t.Fatalf("%v %+v", err, res)
	}
	if err := do("files.read", m{"id": res.Files[0].ID}, &got); err != nil {
		t.Fatal("no access to its own result", err)
	}
	foreign := r.launch(workRequest{Text: "orbita: 1\nname: x\ntask: {program: {code: 'print(1)'}, resources: {memory_mib: 256}}\n"})
	refusedWith(t, do("runs.get", m{"id": foreign.ID}, nil), "не найден")
	refusedWith(t, do("runs.log", m{"id": foreign.ID}, nil), "не найден")
	var list []uiRun
	if err := do("runs.list", m{}, &list); err != nil || len(list) != 1 {
		t.Fatal(err, list)
	}
	var saved uiFile
	if err := do("files.save", m{"name": "../../evil.txt", "text": "x"}, &saved); err != nil || saved.Path != "Плагины/Малый плагин/evil.txt" {
		t.Fatal(err, saved)
	}

	// Values are kept by person, within limits, and outlive Main.
	if err := do("store.set", m{"key": "a", "value": m{"n": 1}}, nil); err != nil {
		t.Fatal(err)
	}
	refusedWith(t, do("store.set", m{"key": "b", "value": strings.Repeat("x", maxDataValue)}, nil), "64 КиБ")
	bob := addUser(t, r.q, "bob", false)
	if err := work(r.url, "admin", workRequest{Action: "plugin-access", ID: "com.example.tiny", Plugin: &pluginRequest{Access: map[string][]string{"bob": {"run"}}}}, nil); err != nil {
		t.Fatal(err)
	}
	// Rights have changed, so pages opened before are closed.
	refusedWith(t, do("store.keys", m{}, nil), "устарела")
	p = openTestPage(t, r.url, "admin")
	b := openTestPage(t, r.url, bob)
	var v any
	if err := b.call(r.url, bob, "store.get", m{"key": "a"}, &v); err != nil || v != nil {
		t.Fatal("values of another person", err, v)
	}
	if err := do("store.get", m{"key": "a"}, &v); err != nil || v.(m)["n"] != 1.0 {
		t.Fatal(err, v)
	}
	// A session is of one person; files of others stay theirs.
	refusedWith(t, p.call(r.url, bob, "store.get", m{"key": "a"}, nil), "устарела")
	refusedWith(t, b.call(r.url, bob, "runs.get", m{"id": run.ID}, nil), "не найден")
	refusedWith(t, work(r.url, bob, workRequest{Action: "plugin-ui-grant", ID: "com.example.tiny", Plugin: &pluginRequest{uiRequest: uiRequest{Session: b.Session, Files: []string{mine.ID}}}}, nil), "не найден")
	resp, _ := http.Post(r.url+"/work", "application/json", strings.NewReader(`{"Action":"plugin-ui-call","Plugin":{"Session":"`+p.Session+`","Method":"store.keys"}}`))
	if resp.StatusCode != 401 {
		t.Fatal("a session works without a key", resp.StatusCode)
	}

	// Too many calls are held back.
	var err error
	for range uiCallsBurst * 3 {
		if err = do("store.keys", m{}, nil); err != nil {
			break
		}
	}
	refusedWith(t, err, "слишком много")

	// Switching off closes pages at once, with their files.
	p = openTestPage(t, r.url, "admin", mine.ID)
	if err := work(r.url, "admin", workRequest{Action: "plugin-disable", ID: "com.example.tiny"}, nil); err != nil {
		t.Fatal(err)
	}
	refusedWith(t, do("files.info", m{"ids": []string{mine.ID}}, nil), "устарела")
	if code, _, _ := fetch(t, r.url+p.URL); code == 200 {
		t.Fatal("a page of a plugin that is off")
	}
	r.q.dropUISessions(time.Now().Add(24 * time.Hour))
}
