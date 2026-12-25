package main

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func readStored(t *testing.T, q *queue, f StoredFile) string {
	t.Helper()
	rd := q.openFile(f)
	defer rd.Close()
	b, err := io.ReadAll(rd)
	if err != nil {
		t.Fatal(f.Name, err)
	}
	return string(b)
}

func names(q *queue) []string {
	var out []string
	for _, f := range q.Files {
		if f.live() {
			out = append(out, f.Name)
		}
	}
	slices.Sort(out)
	return out
}

func TestLifecycleKeepsWhatIsNeeded(t *testing.T) {
	q, url := newMain(t)
	put := func(name string) StoredFile {
		t.Helper()
		f, err := q.storeText("", name, []byte("данные "+name))
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	old, used, result, fresh := put("логи/a.log"), put("логи/b.log"), put("логи/c.log"), put("логи/d.log")
	put("логи/e.txt")
	put("другое/f.log")
	point := put(checkpointFolder + "/x/0001.zip")
	q.Lock()
	db := q.database
	db.Files = slices.Clone(q.Files)
	for i := range db.Files {
		if db.Files[i].ID != fresh.ID {
			db.Files[i].Created = time.Now().Add(-40 * 24 * time.Hour).Unix()
		}
	}
	db.Jobs = []Job{
		{ID: "wait", State: "pending", Task: Task{Kind: "program", Name: "ждёт", Attach: []Attachment{{File: used.ID, Name: "b.log", Size: 1}}}},
		{ID: "past", State: "done", Task: Task{Name: "прошлая"}, Outputs: []OutputFile{{Name: "c.log", File: result.ID}}, Checkpoint: &checkpoint{File: point.ID}},
	}
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	q.Unlock()
	rule := &LifeRule{Name: "Старые логи", Folder: "логи", Exts: []string{"log"}, Days: 30, Do: "archive", To: "архив", KeepResults: true}
	var p struct {
		Items       []lifeItem
		Files, Kept int
	}
	if err := work(url, "admin", workRequest{Action: "life-preview", Life: rule}, &p); err != nil {
		t.Fatal(err)
	}
	if p.Files != 1 || p.Kept != 2 || !strings.Contains(p.Items[1].Keep, "ждёт") || !strings.Contains(p.Items[2].Keep, "прошлая") {
		t.Fatalf("%+v", p)
	}
	var made struct{ ID string }
	if err := work(url, "admin", workRequest{Action: "life-save", Life: rule}, &made); err != nil {
		t.Fatal(err)
	}
	if work(url, "admin", workRequest{Action: "life-run", ID: made.ID}, nil) == nil {
		t.Fatal("a rule nobody looked at ran")
	}
	q.runLife(time.Now())
	if len(names(q)) != 7 {
		t.Fatal("the unconfirmed rule changed files")
	}
	rule.Confirmed = true
	work(url, "admin", workRequest{Action: "life-save", ID: made.ID, Life: rule}, nil)
	var log lifeLog
	if err := work(url, "admin", workRequest{Action: "life-run", ID: made.ID}, &log); err != nil || log.Files != 1 || log.Skipped != 2 || log.Archive == "" {
		t.Fatalf("%v %+v", err, log)
	}
	q.Lock()
	arch := q.Files[q.liveFile(q.Files, "", log.Archive)]
	gone := q.storedFile(old.ID)
	q.Unlock()
	if gone.Deleted == 0 {
		t.Fatal("the original stays next to the archive")
	}
	text := readStored(t, q, arch)
	z, err := zip.NewReader(strings.NewReader(text), int64(len(text)))
	if err != nil || len(z.File) != 1 || z.File[0].Name != "a.log" {
		t.Fatal(err)
	}
	del := &LifeRule{Name: "x", Folder: "", Days: 1, Do: "delete"}
	if work(url, "admin", workRequest{Action: "life-save", Life: del}, nil) == nil {
		t.Fatal("a rule may delete the whole storage")
	}
	q.Lock()
	defer q.Unlock()
	if f := q.storedFile(point.ID); !f.live() {
		t.Fatal("a checkpoint was taken")
	}
}

// placed opens a store of a device at a site.
func siteStand(t *testing.T, spread int, places map[string]string) (*queue, func(name string)) {
	t.Helper()
	q, url := newMain(t)
	db := q.database
	db.Agents = map[string]AgentSettings{}
	for name, site := range places {
		db.Agents[name] = AgentSettings{Site: site}
	}
	db.Settings.SiteSpread, db.Settings.Copies = spread, 2
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	return q, func(name string) { storeOn(t, q, url, name) }
}

func TestCopiesSpreadOverSites(t *testing.T) {
	q, connect := siteStand(t, 2, map[string]string{"home1": "дом", "home2": "дом", "office": "офис"})
	connect("home1")
	connect("home2")
	f, err := q.storeText("", "a.txt", []byte("важное"))
	if err != nil {
		t.Fatal(err)
	}
	holders := func() []string {
		q.Lock()
		defer q.Unlock()
		return slices.Clone(q.Blobs[f.Chunks[0]].Holders)
	}
	settle(t, q, func() bool { return len(holders()) == 2 && !slices.Contains(holders(), mainHolder) })
	q.Lock()
	r := q.spreadState(time.Now())
	q.Unlock()
	if r.Weak != 1 || r.Impossible == "" || r.WeakFiles[0] != "a.txt" {
		t.Fatalf("%+v", r)
	}
	// Another place appears: a copy moves there, the surplus at home goes.
	connect("office")
	settle(t, q, func() bool { return len(holders()) == 2 && slices.Contains(holders(), "office") })
	q.Lock()
	q.spread = nil
	r = q.spreadState(time.Now())
	q.Unlock()
	if r.Weak != 0 || r.Impossible != "" {
		t.Fatalf("%+v", r)
	}
	// New files go to different places at once.
	g, err := q.storeText("", "b.txt", []byte("новое"))
	if err != nil {
		t.Fatal(err)
	}
	q.Lock()
	if h := q.Blobs[g.Chunks[0]].Holders; q.liveSites(h) != 2 {
		t.Fatal(h)
	}
	// The home burns down: every file is still readable.
	for s, p := range q.nodes {
		if strings.HasPrefix(p.Name, "home") {
			q.disconnectNodeLocked(s, time.Now())
		}
	}
	q.Unlock()
	if readStored(t, q, f) != "важное" || readStored(t, q, g) != "новое" {
		t.Fatal("data was lost with one place")
	}
}

func storeOn(t *testing.T, q *queue, url, name string) {
	t.Helper()
	n := storageNode(name)
	stop := keepOnline(t, url, n)
	st := startStorage(url, "worker", n, t.TempDir())
	t.Cleanup(func() { st.stop(); close(stop) })
	waitStores(t, q, name)
}

func settle(t *testing.T, q *queue, ok func() bool) {
	t.Helper()
	for range 200 {
		if ok() {
			return
		}
		q.Lock()
		q.repair.audit = repairScan{through: q.catalog.all.last}
		q.Unlock()
		q.repairStorage(time.Now())
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("copies did not settle")
}

// Two sides of a folder: the agent's and the storage.
func TestFolderSync(t *testing.T) {
	old := workRoot
	workRoot = t.TempDir()
	defer func() { workRoot = old }()
	q, url := newMain(t)
	dir := t.TempDir()
	n := node("laptop", 2)
	n.SyncDirs = []string{"docs"}
	online := func() {
		if err := call(url, "poll", "worker", Poll{Node: n}, new([]Job)); err != nil {
			t.Fatal(err)
		}
	}
	online()
	write := func(name, text string) {
		t.Helper()
		p := filepath.Join(dir, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		// Clocks of file systems are coarse.
		at := time.Now().Add(time.Duration(len(text)) * time.Second)
		os.Chtimes(p, at, at)
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			return "-"
		}
		return string(b)
	}
	stored := func(name string) string {
		q.Lock()
		i := q.liveFile(q.Files, "", "Документы/"+name)
		var f StoredFile
		if i >= 0 {
			f = q.Files[i]
		}
		q.Unlock()
		if i < 0 {
			return "-"
		}
		return readStored(t, q, f)
	}
	put := func(name, text string) {
		t.Helper()
		if _, err := q.storeText("", "Документы/"+name, []byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	if work(url, "admin", workRequest{Action: "sync-save", Sync: &SyncRule{Device: "laptop", Dir: "secret", Folder: "x", Way: "both"}}, nil) == nil {
		t.Fatal("a folder the owner did not open")
	}
	var made struct{ ID string }
	if err := work(url, "admin", workRequest{Action: "sync-save", Sync: &SyncRule{Device: "laptop", Dir: "docs", Folder: "Документы", Way: "both", Deletes: true, Exclude: []string{"*.tmp", "cache/"}}}, &made); err != nil {
		t.Fatal(err)
	}
	s := newSyncer(url, "worker", n, syncDirs{"docs": dir})
	round := func() syncReport {
		t.Helper()
		online()
		q.Lock()
		r := q.syncOrders("laptop")[0]
		q.Unlock()
		rep := s.round(t.Context(), r, dir)
		s.report(r, rep)
		return rep
	}
	write("one.txt", "локальный")
	write("same.txt", "одинаковый")
	write("clash.txt", "моё")
	write("junk.tmp", "x")
	write("cache/a.txt", "x")
	put("two.txt", "удалённый")
	put("same.txt", "одинаковый")
	put("clash.txt", "чужое")
	rep := round()
	if rep.State != "preview" || rep.Counts["upload"] != 1 || rep.Counts["download"] != 1 || rep.Counts["conflict"] != 1 || rep.Counts["same"] != 1 || read("two.txt") != "-" || stored("one.txt") != "-" {
		t.Fatalf("%+v", rep)
	}
	if err := work(url, "admin", workRequest{Action: "sync-confirm", ID: made.ID}, nil); err != nil {
		t.Fatal(err)
	}
	if rep = round(); rep.State != "ok" {
		t.Fatalf("%+v", rep)
	}
	round() // the renamed copy goes up
	if read("two.txt") != "удалённый" || stored("one.txt") != "локальный" || read("clash.txt") != "чужое" || stored("junk.tmp") != "-" || stored("cache/a.txt") != "-" {
		t.Fatal("first exchange", read("two.txt"), stored("one.txt"), read("clash.txt"))
	}
	copies, _ := filepath.Glob(filepath.Join(dir, "clash (*"))
	if len(copies) != 1 || stored(filepath.Base(copies[0])) != "моё" {
		t.Fatal("the local side of the conflict was lost", copies)
	}
	if rep = round(); len(rep.Items) != 0 {
		t.Fatalf("a quiet round has work: %+v", rep.Items)
	}
	// Changes and deletions go both ways; deleted files can be brought back.
	write("one.txt", "локальный 2")
	put("two.txt", "удалённый 2")
	os.Remove(filepath.Join(dir, "same.txt"))
	round()
	if stored("one.txt") != "локальный 2" || read("two.txt") != "удалённый 2" || stored("same.txt") != "-" {
		t.Fatal("second exchange", stored("one.txt"), read("two.txt"), stored("same.txt"))
	}
	q.Lock()
	id := q.Files[q.liveFile(q.Files, "", "Документы/two.txt")].ID
	q.fsAction(fsRequest{Action: "delete", IDs: []string{id}}, nil, time.Now())
	q.Unlock()
	round()
	trash, _ := filepath.Glob(filepath.Join(dir, syncTrash, "*", "two.txt"))
	if read("two.txt") != "-" || len(trash) != 1 {
		t.Fatal("a deletion in the storage", read("two.txt"), trash)
	}
	// Changed here, deleted there: the change wins.
	write("one.txt", "локальный 345")
	q.Lock()
	id = q.Files[q.liveFile(q.Files, "", "Документы/one.txt")].ID
	q.fsAction(fsRequest{Action: "delete", IDs: []string{id}}, nil, time.Now())
	q.Unlock()
	round()
	if stored("one.txt") != "локальный 345" {
		t.Fatal("a changed file was lost")
	}
	// Mass deletion waits for a word.
	for i := range 20 {
		write(fmt.Sprintf("много/%d.txt", i), "x")
	}
	round()
	os.RemoveAll(filepath.Join(dir, "много"))
	if rep = round(); rep.State != "hold" || stored("много/3.txt") != "x" {
		t.Fatalf("%+v", rep)
	}
	work(url, "admin", workRequest{Action: "sync-allow", ID: made.ID}, nil)
	if rep = round(); rep.State != "ok" || stored("много/3.txt") != "-" {
		t.Fatalf("%+v", rep)
	}
	// A disk that is not mounted looks like an empty folder.
	for i := range 25 {
		write(fmt.Sprintf("a%d.txt", i), "x")
	}
	round()
	empty := t.TempDir()
	q.Lock()
	r := q.syncOrders("laptop")[0]
	q.Unlock()
	if rep := s.round(t.Context(), r, empty); rep.State != "error" {
		t.Fatalf("%+v", rep)
	}
}

func TestLargeSyncResumes(t *testing.T) {
	old := workRoot
	workRoot = t.TempDir()
	defer func() { workRoot = old }()
	q, url := newMain(t)
	defaultChunkMiB.Store(16)
	defer defaultChunkMiB.Store(0)
	dir := t.TempDir()
	n := node("pc", 2)
	n.SyncDirs = []string{"d"}
	call(url, "poll", "worker", Poll{Node: n}, new([]Job))
	db := q.database
	db.SyncRules = []SyncRule{{ID: "r", Device: "pc", Dir: "d", Folder: "big", Way: "up", Confirmed: true, Rev: 1}}
	q.save(db)
	data := bytes.Repeat([]byte("0123456789abcde\n"), 3<<20) // 48 MiB
	os.WriteFile(filepath.Join(dir, "big.bin"), data, 0o644)
	s := newSyncer(url, "worker", n, syncDirs{"d": dir})
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for range 400 {
			q.Lock()
			begun := len(q.Uploads) > 0 && len(q.Uploads[0].Chunks) > 0
			q.Unlock()
			if begun {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	s.round(ctx, q.SyncRules[0], dir)
	q.Lock()
	broken := len(q.Uploads) == 1
	q.Unlock()
	call(url, "poll", "worker", Poll{Node: n}, new([]Job))
	if rep := s.round(t.Context(), q.SyncRules[0], dir); rep.State != "ok" {
		t.Fatalf("%+v", rep)
	}
	if !broken {
		t.Log("the first transfer was not interrupted in time")
	}
	q.Lock()
	f := q.Files[q.liveFile(q.Files, "", "big/big.bin")]
	left := len(q.Uploads)
	q.Unlock()
	if left != 0 || digest([]byte(readStored(t, q, f))) != digest(data) {
		t.Fatal("the file is damaged after a break")
	}
}

const mountSpec = `orbita: 1
name: Папка
task:
  program:
    code: |
      import os
      root = os.environ["CLUSTER_MOUNT"]
      total = 0
      for base, dirs, files in os.walk(root):
          for f in sorted(files):
              total += len(open(os.path.join(base, f), encoding="utf-8").read())
      print(total)
      try:
          open(os.path.join(root, "sub", "a.txt"), "a").write("+")
          print("дописано")
      except OSError:
          print("только чтение")
      if os.environ.get("NEW"):
          tmp = os.path.join(root, "out.tmp")
          with open(tmp, "w", encoding="utf-8") as f:
              f.write("новый файл")
          os.replace(tmp, os.path.join(root, "out.txt"))
  environment:
    env: {NEW: "%s"}
    mounts: [{folder: Данные, write: %v, mode: "%s"}]
  resources: {memory_mib: 256}
`

func testMount(t *testing.T, mode string) {
	a := newRealAgent(t)
	a.n.CanMount, a.n.NoMount = canMount(true)
	for name, text := range map[string]string{"Данные/sub/a.txt": "привет", "Данные/b.txt": "12345", "Чужое/c.txt": "нельзя"} {
		if _, err := a.q.storeText("", name, []byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	stored := func(name string) string {
		a.q.Lock()
		i := a.q.liveFile(a.q.Files, "", name)
		if i < 0 {
			a.q.Unlock()
			return "-"
		}
		f := a.q.Files[i]
		a.q.Unlock()
		return readStored(t, a.q, f)
	}
	a.launch(fmt.Sprintf(mountSpec, "", false, mode))
	r := a.run(t.Context())
	// Root may write into any local copy; that copy never leaves the device.
	if len(r) != 1 || !strings.HasPrefix(r[0].Output, "11") || mode == "mount" && !strings.Contains(r[0].Output, "только чтение") {
		t.Fatalf("%+v", r)
	}
	if stored("Данные/sub/a.txt") != "привет" {
		t.Fatal("a file open for reading was changed")
	}
	a.launch(fmt.Sprintf(mountSpec, "1", true, mode))
	if r = a.run(t.Context()); r[0].Error != "" || !strings.Contains(r[0].Output, "дописано") {
		t.Fatalf("%+v", r)
	}
	if stored("Данные/sub/a.txt") != "привет+" || stored("Данные/out.txt") != "новый файл" || stored("Данные/out.tmp") != "-" {
		t.Fatal(stored("Данные/sub/a.txt"), stored("Данные/out.txt"), stored("Данные/out.tmp"))
	}
	left, _ := filepath.Glob(filepath.Join(workRoot, "tmp", "ctl-*"))
	if len(left) != 0 {
		t.Fatal("control folders stay", left)
	}
	// Access ends with the run and never leaves the folder.
	id := a.launch(fmt.Sprintf(mountSpec, "", false, mode)).ID
	a.poll(nil)
	get := func(job, folder, file string) int {
		req, _ := http.NewRequest("GET", a.url+"/run/file?"+url.Values{"job": {job}, "folder": {folder}, "file": {file}}.Encode(), nil)
		req.Header.Set("Authorization", "Bearer worker")
		req.Header.Set("X-Orbita-Name", a.n.Name)
		req.Header.Set("X-Orbita-Session", a.n.Session)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	fid := func(name string) string { return a.q.Files[a.q.liveFile(a.q.Files, "", name)].ID }
	if get(id, "Данные", fid("Данные/b.txt")) != 200 || get(id, "Данные", fid("Чужое/c.txt")) != 404 || get(id, "Чужое", fid("Чужое/c.txt")) != 403 {
		t.Fatal("the task reaches other folders")
	}
	call(a.url, "action", "admin", request{Action: "cancel", ID: id}, new(any))
	if get(id, "Данные", fid("Данные/b.txt")) != 403 {
		t.Fatal("access outlives the run")
	}
}

func TestMountAsCopy(t *testing.T) { testMount(t, "copy") }

func TestMountFUSE(t *testing.T) {
	if ok, why := canMount(true); !ok {
		t.Skip(why)
	}
	testMount(t, "mount")
}

// A rule about one new file may start a template that asks for a folder.
func TestOneFileForFolderParameter(t *testing.T) {
	q, url := newMain(t)
	f := putFile(t, q, "Фото/a.jpg", "one-file-param").ID
	putFile(t, q, "Фото/b.jpg", "two-file-param")
	text := "orbita: 1\nname: x\nparams:\n  - {name: folder, type: folder, required: true}\ntask:\n  program: {language: py, code: 'print(input())'}\n  input: {files: '${{ params.folder }}', per_file: true}\n"
	for value, want := range map[string]int{f: 1, "Фото": 2} {
		var out struct{ Jobs []Job }
		if err := work(url, "admin", workRequest{Action: "launch", Text: text, Params: map[string]any{"folder": value}}, &out); err != nil {
			t.Fatal(value, err)
		}
		q.Lock()
		got := 0
		for _, j := range q.Jobs {
			if j.Plan != nil {
				got = j.Plan.Parts
			}
		}
		q.Unlock()
		if got != want {
			t.Errorf("%s: %d runs, want %d", value, got, want)
		}
	}
}
