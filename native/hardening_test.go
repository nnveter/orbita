package main

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func act(t *testing.T, q *queue, r request) error {
	t.Helper()
	q.Lock()
	defer q.Unlock()
	_, err := q.action(r, time.Now())
	return err
}

func named(action, name string) request { return request{Action: action, Task: Task{Name: name}} }

// A name whose key was revoked may come back with another computer.
func TestTrustDiesWithTheKey(t *testing.T) {
	q, _ := newQueue(t)
	full := AgentSettings{Trusted: true, Gateway: "gw.example.com", GatewayForce: true, CPU: 3}
	bare := AgentSettings{CPU: 3}
	q.Keys["own"] = "h"
	q.Agents = map[string]AgentSettings{"own": full, "joined": full, "left": full, "other": full}
	q.JoinTokens = []JoinToken{{Name: "office", Hash: digest([]byte("oj_office")), Devices: []string{"joined"}}, {Name: "home", Hash: digest([]byte("oj_home"))}}
	check := func(step, name string, want AgentSettings) {
		t.Helper()
		if got := q.Agents[name]; got.Trusted != want.Trusted || got.Gateway != want.Gateway || got.GatewayForce != want.GatewayForce || got.CPU != 3 {
			t.Errorf("%s: %s: %+v", step, name, got)
		}
	}
	if err := act(t, q, named("revoke", "own")); err != nil {
		t.Fatal(err)
	}
	check("revoke", "own", bare)
	if err := act(t, q, named("join-revoke", "office")); err != nil {
		t.Fatal(err)
	}
	check("join-revoke", "joined", bare)
	// Trust left behind by an earlier version of Main.
	q.Lock()
	n := node("left", 1)
	_, err := q.poll(Poll{Node: n}, time.Now(), digest([]byte("oj_home")))
	q.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	check("a new device under the name", "left", bare)
	check("not touched", "other", full)
}

func TestUntrustedDeviceIsNoGateway(t *testing.T) {
	q, _ := newQueue(t)
	q.nodes["s"] = presence{Node: Node{Name: "pc", Session: "s", CanGateway: true}, Seen: time.Now()}
	set := request{Action: "gateway-device", Task: Task{Name: "pc", Input: "gw.invalid"}}
	if act(t, q, set) == nil {
		t.Fatal("an untrusted device became a gateway")
	}
	if err := act(t, q, named("trust", "pc")); err != nil {
		t.Fatal(err)
	}
	if err := act(t, q, set); err != nil {
		t.Fatal(err)
	}
	if act(t, q, named("untrust", "pc")) == nil {
		t.Fatal("a gateway lost trust and kept working")
	}
	// A gateway from before the rule may be moved and turned off.
	q.Lock()
	q.Agents["pc"] = AgentSettings{Gateway: "gw.invalid"}
	q.Unlock()
	set.Input = "gw2.invalid"
	if err := act(t, q, set); err != nil {
		t.Fatal(err)
	}
	set.Input = ""
	if err := act(t, q, set); err != nil {
		t.Fatal(err)
	}
}

func TestUntrustMovesSecrets(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	q.seal = newSealer("admin")
	for _, name := range []string{"a", "b"} {
		q.nodes[name] = presence{Node: Node{Name: name, Session: name, Hosting: true, Level: agentLevel, Resources: Resources{4, 4096}}, Seen: now}
		q.hosts[name] = &hostInfo{}
	}
	q.Agents = map[string]AgentSettings{"a": {Trusted: true}}
	q.Secrets = []Secret{{ID: "S", Name: "token", Value: q.seal.seal("top-secret")}}
	q.Services = []Service{
		{ID: "open", Name: "open", Resources: Resources{1, 128}, Replicas: 2},
		{ID: "closed", Name: "closed", Resources: Resources{1, 128}, Replicas: 1, Secrets: map[string]string{"TOKEN": "S"}}}
	where := func(service string) (out []string) {
		for _, r := range q.replicas {
			if r.Service == service {
				out = append(out, r.Session)
			}
		}
		slices.Sort(out)
		return out
	}
	q.Lock()
	q.placeServices(now)
	got := where("closed")
	q.Unlock()
	if !slices.Equal(got, []string{"a"}) {
		t.Fatal(got)
	}
	if err := act(t, q, named("untrust", "a")); err != nil {
		t.Fatal(err)
	}
	q.Lock()
	if got := where("closed"); len(got) != 0 {
		t.Error("the copy stays without trust:", got)
	}
	if got := where("open"); len(got) != 2 {
		t.Error("a project without secrets was touched:", got)
	}
	q.Unlock()
	if err := act(t, q, named("trust", "b")); err != nil {
		t.Fatal(err)
	}
	q.Lock()
	defer q.Unlock()
	if got := where("closed"); !slices.Equal(got, []string{"b"}) {
		t.Error("not moved:", got)
	}
}

func TestGatewayGetsOnlyItsCertificates(t *testing.T) {
	q, _ := newQueue(t)
	q.gatewayKey = strings.Repeat("g", 40)
	q.Keys = map[string]string{"one": "h", "two": "h"}
	q.Agents = map[string]AgentSettings{"one": {Gateway: "gw1.example"}, "two": {Gateway: "gw2.example"}}
	q.Domains = []Domain{{Name: "shop.example", Verified: true, Routes: []Route{{Prefix: "/", Project: "p"}}}, {Name: "later.example"}}
	q.gateways = map[string]*gatewayInfo{"x": {Name: "server", URL: "https://edge.example"}, "y": {Name: "third", URL: "https://third.example"}}
	q.GatewayKeys = []GatewayKey{{Name: "server", Hash: digest([]byte("server-key"))}}
	one := q.deviceGatewayKey("one", "gw1.example")
	for _, c := range []struct {
		key, name string
		want      bool
	}{
		{one, "gw1.example", true}, {one, "gw1.example+rsa", true}, {one, "shop.example", true}, {one, "acme_account+key", true}, {one, "tok+http-01", true},
		{one, "gw2.example", false}, {one, "edge.example", false}, {one, "main.example", false}, {one, "later.example", false},
		{"server-key", "edge.example", true}, {"server-key", "gw1.example", false}, {"server-key", "third.example", false}, {"server-key", "shop.example", true},
		{"stranger", "gw1.example", false},
	} {
		if got := q.mayCertify(c.key, c.name); got != c.want {
			t.Errorf("%.6s %s: %v", c.key, c.name, got)
		}
	}
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	for _, op := range []string{"get", "put", "delete", "lease"} {
		if err := call(s.URL, "gateway/certificate", one, certificateRequest{Op: op, Name: "gw2.example", Data: []byte("x")}, new(certificateReply)); err == nil {
			t.Error("allowed", op)
		}
	}
}

func TestStrangersAreRefusedBeforeTheBody(t *testing.T) {
	q, _ := newQueue(t)
	q.Keys["pc"] = digest([]byte("device-key"))
	h := q.api("admin", "worker")
	ask := func(key string) (int, bool) {
		read := false
		r := httptest.NewRequest("POST", "/poll", readerFunc(func(b []byte) (int, error) { read = true; return 0, io.EOF }))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, read
	}
	if code, read := ask("stranger"); code != 401 || read {
		t.Error(code, read)
	}
	if code, read := ask("device-key"); code != 400 || !read {
		t.Error(code, read)
	}
	if code, read := ask("worker"); code != 400 || !read {
		t.Error(code, read)
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(b []byte) (int, error) { return f(b) }

func TestKeysStayOutOfForeignPrograms(t *testing.T) {
	for _, k := range []string{"CLUSTER_WORKER_TOKEN", "CLUSTER_ADMIN_TOKEN", "ORBITA_DATABASE_URL", "ORBITA_MASTER_KEY"} {
		t.Setenv(k, "hidden-value")
	}
	t.Setenv("DOCKER_HOST_TEST", "kept")
	all := strings.Join(cleanEnviron(), "\n")
	if strings.Contains(all, "hidden-value") || !strings.Contains(all, "DOCKER_HOST_TEST=kept") {
		t.Fatal(all)
	}
}

/* Keys at rest */

func TestAdminKeyChanges(t *testing.T) {
	q, _ := newQueue(t)
	start := func(admin string, env ...string) error {
		t.Helper()
		for _, k := range []string{"CLUSTER_ADMIN_TOKEN_OLD", "ORBITA_MASTER_KEY", "ORBITA_MASTER_KEY_OLD", "ORBITA_RESET_SECRETS"} {
			t.Setenv(k, "")
		}
		for i := 0; i < len(env); i += 2 {
			t.Setenv(env[i], env[i+1])
		}
		q.seal = nil
		return q.openSecrets(admin)
	}
	opens := func(step string) {
		t.Helper()
		if got := q.seal.open(q.Secrets[0].Value); got != "value" {
			t.Fatalf("%s: %q", step, got)
		}
	}
	// A cluster of an earlier version: sealed with the key itself.
	q.Secrets = []Secret{{ID: "S", Value: newSealer("first").seal("value")}}
	if err := start("first"); err != nil || q.DataKey == "" {
		t.Fatal(err)
	}
	opens("upgrade")
	if start("second") == nil {
		t.Fatal("Main would go on with empty secrets")
	}
	if err := start("second", "CLUSTER_ADMIN_TOKEN_OLD", "first"); err != nil {
		t.Fatal(err)
	}
	opens("a new key")
	if err := start("second"); err != nil {
		t.Fatal("the former key is still needed", err)
	}
	opens("without the former one")
	master, next := strings.Repeat("m", 40), strings.Repeat("n", 40)
	if start("second", "ORBITA_MASTER_KEY", "short") == nil {
		t.Error("a short master key")
	}
	if err := start("second", "ORBITA_MASTER_KEY", master); err != nil {
		t.Fatal(err)
	}
	if err := start("third", "ORBITA_MASTER_KEY", master); err != nil {
		t.Fatal("with a master key the administrator's one is free to change", err)
	}
	opens("master")
	if start("third", "ORBITA_MASTER_KEY", next) == nil {
		t.Error("another master key")
	}
	if err := start("third", "ORBITA_MASTER_KEY", next, "ORBITA_MASTER_KEY_OLD", master); err != nil {
		t.Fatal(err)
	}
	opens("a new master")
	if err := start("third", "ORBITA_MASTER_KEY_OLD", next); err != nil {
		t.Fatal("back to the administrator's key", err)
	}
	opens("no master")
	q.Security.TOTP = "x"
	if err := start("lost", "ORBITA_RESET_SECRETS", "yes"); err != nil || q.Security.TOTP != "" || q.seal.open(q.Secrets[0].Value) != "" {
		t.Fatal(err, q.Security)
	}
	if err := start("lost"); err != nil {
		t.Fatal(err)
	}
	// An older cluster that has already lost its secrets keeps working.
	q.DataKey = ""
	if err := start("whatever"); err != nil || q.seal == nil || q.DataKey != "" {
		t.Fatal(err)
	}
}

func TestStorageKeyIsSealed(t *testing.T) {
	key := strings.Repeat("ab", 32)
	master, next := strings.Repeat("m", 40), strings.Repeat("n", 40)
	pack := func() database {
		b, err := packCore(database{StorageKey: key})
		var db database
		if err != nil || json.Unmarshal(b, &db) != nil {
			t.Fatal(err)
		}
		again, _ := packCore(database{StorageKey: key})
		if !bytes.Equal(b, again) {
			t.Fatal("an unchanged state would be written again and again")
		}
		return db
	}
	set := func(now, old string) { t.Setenv("ORBITA_MASTER_KEY", now); t.Setenv("ORBITA_MASTER_KEY_OLD", old) }
	set("", "")
	plain := pack()
	if plain.StorageKey != key || coreVersion() != postgresVersion {
		t.Fatal(plain)
	}
	set(master, "")
	if stale, err := unpackKey(&plain); err != nil || !stale {
		t.Fatal("an open key stays open", err)
	}
	sealed := pack()
	if strings.Contains(sealed.StorageKey, key) || coreVersion() != postgresSealed || validateState(sealed) == nil {
		t.Fatal(sealed.StorageKey)
	}
	open := func(now, old string, wantStale, ok bool) {
		t.Helper()
		set(now, old)
		db := sealed
		stale, err := unpackKey(&db)
		if (err == nil) != ok || ok && (db.StorageKey != key || stale != wantStale) {
			t.Error(stale, err)
		}
	}
	open(master, "", false, true)
	open(next, master, true, true)
	open("", master, true, true)
	open(next, "", false, false)
	open("", "", false, false)
}

/* Backups */

func TestDailyBackup(t *testing.T) {
	q, _ := newQueue(t)
	q.Settings.Name = "Кластер"
	now := time.Now()
	wait := func() {
		t.Helper()
		for range 500 {
			q.Lock()
			busy := q.backups.busy
			q.Unlock()
			if !busy {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("no end")
	}
	q.watchBackups(now, "password-1234")
	wait()
	list := q.backupFiles()
	if len(list) != 1 || q.backups.err != "" {
		t.Fatal(list, q.backups.err)
	}
	raw, _ := os.ReadFile(list[0])
	if bytes.Contains(raw, []byte(q.StorageKey)) {
		t.Fatal("the storage key lies open")
	}
	plain, err := openBackup(raw, "password-1234")
	var db database
	if err != nil || json.Unmarshal(plain, &db) != nil || db.StorageKey != q.StorageKey || db.Settings.Name != "Кластер" {
		t.Fatal(err)
	}
	if _, err := openBackup(raw, "password-123"); err == nil {
		t.Error("a wrong password")
	}
	for _, at := range []int{20, 60, len(raw) - 1} {
		bad := slices.Clone(raw)
		bad[at] ^= 1
		if checkBackup(bad, "password-1234") == nil {
			t.Error("damage unnoticed at", at)
		}
	}
	// Once a day, and seven are kept.
	q.watchBackups(now.Add(time.Hour), "password-1234")
	if wait(); len(q.backupFiles()) != 1 {
		t.Error("too often")
	}
	for d := range 7 {
		if _, err := q.writeBackup(now.Add(time.Duration(d+1)*24*time.Hour), "password-1234"); err != nil {
			t.Fatal(err)
		}
	}
	if got := q.backupFiles(); len(got) != backupsKept || slices.Contains(got, list[0]) {
		t.Error(got)
	}
	// A bucket that is gone is a failure somebody hears about.
	q.Settings.BackupBucket = "gone"
	q.backups = backupState{}
	for _, f := range q.backupFiles() {
		os.Remove(f)
	}
	q.watchBackups(now, "password-1234")
	if wait(); q.backups.err == "" || !q.backups.late || q.backups.done != 0 {
		t.Errorf("%+v", q.backups)
	}
	q.Settings.NoBackups = true
	q.backups = backupState{}
	if q.watchBackups(now, "x"); q.backups.busy {
		t.Error("turned off")
	}
}

func TestBackupDownloadWithPassword(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	get := func(password string) (int, []byte) {
		r, _ := http.NewRequest("GET", s.URL+"/backup", nil)
		r.Header.Set("Authorization", "Bearer admin")
		if password != "" {
			r.Header.Set("X-Orbita-Backup-Password", base64.StdEncoding.EncodeToString([]byte(password)))
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	if code, b := get("пароль из слов"); code != 200 || checkBackup(b, "пароль из слов") != nil {
		t.Error(code)
	}
	if code, _ := get("short"); code != 400 {
		t.Error(code)
	}
	if code, b := get(""); code != 200 || !json.Valid(b) {
		t.Error(code)
	}
}

/* Notifications */

func TestNotificationOutlivesARestart(t *testing.T) {
	q, _ := newQueue(t)
	hold, asked := make(chan bool), make(chan bool, 4)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked <- true; <-hold }))
	defer hook.Close()
	q.Lock()
	q.Jobs = append(q.Jobs, Job{Task: Task{Name: "x", Notify: hook.URL}, ID: "J1", State: "done"})
	q.sendNotifications()
	q.Unlock()
	<-asked
	q.Lock()
	early := q.Jobs[0].Notified
	q.Unlock()
	if early {
		t.Error("marked before it was delivered: a restart now would lose it")
	}
	close(hold)
	for range 200 {
		q.Lock()
		done := q.Jobs[0].Notified && len(q.telling) == 0
		q.Unlock()
		if done {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("never marked")
}

func TestUserNotificationsStayOutside(t *testing.T) {
	inside := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer inside.Close()
	if resp, err := notifier("", inside.URL).Get(inside.URL); err != nil {
		t.Error("the owner may name any address", err)
	} else {
		resp.Body.Close()
	}
	// localhost stands for a name that has begun to lead inside.
	for _, u := range []string{inside.URL, strings.Replace(inside.URL, "127.0.0.1", "localhost", 1)} {
		if resp, err := notifier("user", u).Get(u); err == nil {
			resp.Body.Close()
			t.Error("reached", u)
		}
	}
}

/* Updates of agents */

func TestUpdatesGoInWaves(t *testing.T) {
	q, _ := newQueue(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, agentFiles["linux-arm64"]), []byte("new agent"), 0o600)
	t.Setenv("ORBITA_AGENT_DIR", dir)
	want := digest([]byte("new agent"))
	now := time.Now()
	names := []string{}
	for i := range 10 {
		n := Node{Name: string(rune('a' + i)), OS: "linux", Arch: "arm64", Build: "oldoldoldold"}
		n.Session = n.Name
		q.nodes[n.Name] = presence{Node: n, Seen: now}
		names = append(names, n.Name)
	}
	ask := func(name string) bool { return q.updateFor(q.nodes[name].Node, now) == want }
	allowed := func() (out []string) {
		for _, n := range names {
			if q.nodes[n].Build != want[:12] && ask(n) {
				out = append(out, n)
			}
		}
		return out
	}
	updated := func(name string) {
		p := q.nodes[name]
		p.Build = want[:12]
		q.nodes[name] = p
		ask(name)
	}
	if got := allowed(); !slices.Equal(got, []string{"a"}) {
		t.Fatal("one goes first", got)
	}
	updated("a")
	if got := allowed(); len(got) != 0 {
		t.Fatal("not proven yet", got)
	}
	now = now.Add(updateProof + time.Second)
	if got := allowed(); len(got) != 2 {
		t.Fatal("a fifth at a time", got)
	}
	updated("b")
	updated("c")
	if got := allowed(); len(got) != 0 {
		t.Fatal(got)
	}
	now = now.Add(updateProof + time.Second)
	if got := allowed(); len(got) != 2 {
		t.Fatal(got)
	}
	// Another build that kills the devices: the rest stay as they are.
	q.waves = nil
	for _, n := range names {
		p := q.nodes[n]
		p.Build = "oldoldoldold"
		q.nodes[n] = p
	}
	for _, n := range names[:2] {
		if got := allowed(); !slices.Equal(got, []string{n}) {
			t.Fatal(got)
		}
		delete(q.nodes, n)
		names = names[1:]
		now = now.Add(updateGrant + time.Second)
	}
	if got := allowed(); len(got) != 0 {
		t.Fatal("the update goes on killing devices", got)
	}
	// One that is always busy does not hold the others.
	q.waves = nil
	first := allowed()
	now = now.Add(updateGrant + time.Second)
	if got := allowed(); len(got) != 1 || got[0] == first[0] {
		t.Fatal(first, got)
	}
}

func TestReleaseSignature(t *testing.T) {
	public, private, _ := ed25519.GenerateKey(nil)
	pub := base64.StdEncoding.EncodeToString(public)
	dir := t.TempDir()
	name := agentFiles["linux-arm64"]
	os.WriteFile(filepath.Join(dir, name), []byte("agent"), 0o600)
	if n, err := signAgents(dir, private); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	t.Setenv("ORBITA_AGENT_DIR", dir)
	w := httptest.NewRecorder()
	serveAgent(w, "linux-arm64")
	sig, sum := w.Header().Get(signatureHeader), digest([]byte("agent"))
	if err := checkSignature(pub, "linux-arm64", sum, sig); err != nil {
		t.Fatal(err)
	}
	other, _, _ := ed25519.GenerateKey(nil)
	for _, c := range [][4]string{{pub, "linux-arm64", sum, ""}, {pub, "linux-amd64", sum, sig}, {pub, "linux-arm64", digest([]byte("evil")), sig}, {base64.StdEncoding.EncodeToString(other), "linux-arm64", sum, sig}, {"nonsense", "linux-arm64", sum, sig}} {
		if checkSignature(c[0], c[1], c[2], c[3]) == nil {
			t.Error("accepted", c)
		}
	}
	if checkSignature("", "linux-arm64", sum, "") != nil {
		t.Error("a build without a key takes updates as before")
	}
}

func TestUpdateReturns(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "agent.exe")
	next := exe + ".new"
	os.WriteFile(exe, []byte("old"), 0o755)
	os.WriteFile(next, []byte("new"), 0o755)
	if err := swapAgent(exe, next, "D1"); err != nil {
		t.Fatal(err)
	}
	is := func(want string) {
		t.Helper()
		if b, _ := os.ReadFile(exe); string(b) != want {
			t.Fatalf("%s, want %s", b, want)
		}
	}
	is("new")
	tr, ok := readTrial(exe)
	if !ok || tr.Digest != "D1" {
		t.Fatal(tr)
	}
	if err := returnAgent(exe, tr); err != nil {
		t.Fatal(err)
	}
	is("old")
	if _, ok := readTrial(exe); ok || failedBuild(exe) != "D1" {
		t.Fatal("the failed build would be tried again")
	}
	if tryAgent(exe) == nil {
		t.Error("a file that is no program")
	}
}

/* Crashes and rights */

func TestCrashPause(t *testing.T) {
	for n, want := range map[int]time.Duration{0: 0, 2: 0, 3: 10 * time.Second, 5: 30 * time.Second, 50: time.Minute} {
		if got := crashPause(n); got != want {
			t.Error(n, got)
		}
	}
}

func TestContainersLoseRights(t *testing.T) {
	args := runArgs(replicaSpec{ID: "R", Name: "web", Module: strings.Repeat("a", 20), Resources: Resources{1, 128}}, "agent", "n", 1, "")
	// Behind the image they would be arguments of the program.
	if at := slices.Index(args, "no-new-privileges"); at < 0 || at > len(args)-2 {
		t.Fatal(args)
	}
	t.Setenv("ORBITA_CONTAINER_RIGHTS", "docker")
	if boxRights() != nil {
		t.Error("the exception does not work")
	}
}

/* Parsers of foreign data */

func FuzzExtract(f *testing.F) {
	add := func(names ...string) {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		for _, n := range names {
			w, _ := z.Create(n)
			w.Write([]byte("x"))
		}
		z.Close()
		f.Add(b.Bytes())
	}
	add("a.txt", "dir/b.txt")
	add("../evil", "/abs", `..\evil`, "a/../../evil")
	f.Fuzz(func(t *testing.T, b []byte) {
		r, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
		if err != nil {
			return
		}
		base := t.TempDir()
		extractFiles(r.File, filepath.Join(base, "in"), len(b)%2 == 0, 1)
		list, _ := os.ReadDir(base)
		for _, e := range list {
			if e.Name() != "in" {
				t.Fatal("written outside:", e.Name())
			}
		}
	})
}

func FuzzCompose(f *testing.F) {
	f.Add("services:\n  web:\n    image: nginx\n    ports: ['80:80']\n    environment: {A: b}\n")
	f.Add("services: {db: {image: postgres:17, volumes: ['d:/var/lib/postgresql/data']}}\nvolumes: {d: {}}\n")
	f.Fuzz(func(t *testing.T, text string) { readCompose(composeRequest{Text: text}) })
}

func FuzzBackup(f *testing.F) {
	f.Add([]byte(backupMagic + strings.Repeat("00", 16) + "\nxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"))
	f.Fuzz(func(t *testing.T, b []byte) {
		if _, err := openBackup(b, "p"); err == nil {
			t.Fatal("opened without the password")
		}
	})
}

// The daily copy also goes into a bucket, and old ones leave both places.
func TestBackupGoesToBucket(t *testing.T) {
	b := newBucket(t, map[string][]byte{"a.txt": []byte("a")})
	q := b.q
	q.Lock()
	q.Settings.BackupBucket = q.S3Targets[0].ID
	bucket := q.remote(q.S3Targets[0])
	q.Unlock()
	there := func() (out []string) {
		list, _, err := bucket.list(t.Context(), backupInBucket, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range list {
			out = append(out, o.Key)
		}
		return out
	}
	now := time.Now()
	for d := range backupsKept + 1 {
		if _, err := q.writeBackup(now.Add(time.Duration(d)*24*time.Hour), "password-1234"); err != nil {
			t.Fatal(err)
		}
	}
	list := there()
	if len(list) != backupsKept {
		t.Fatal(list)
	}
	r, err := bucket.get(t.Context(), list[0], 0, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	raw, _ := io.ReadAll(r)
	if err := checkBackup(raw, "password-1234"); err != nil {
		t.Fatal("the copy in the bucket does not open:", err)
	}
	b.setFilter(func(w http.ResponseWriter, r *http.Request) bool { http.Error(w, "", 403); return true })
	if _, err := q.writeBackup(now.Add(30*24*time.Hour), "password-1234"); err == nil {
		t.Error("a refusal of the bucket went unnoticed")
	}
}

func TestPanelSeesIsolation(t *testing.T) {
	q, _ := newQueue(t)
	n := node("pc", 1)
	n.Isolation = "failed"
	q.nodes[n.Session] = presence{Node: n, Seen: time.Now()}
	q.Lock()
	b, err := json.Marshal(q.status())
	q.Unlock()
	if err != nil || !bytes.Contains(b, []byte(`"Isolation":"failed"`)) {
		t.Fatal(err, "the panel does not learn how programs run")
	}
}
