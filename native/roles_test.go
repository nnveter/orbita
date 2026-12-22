package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

type roleEnv struct {
	t *testing.T
	q *queue
	s *httptest.Server
}

func newRoleEnv(t *testing.T) *roleEnv {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	t.Cleanup(s.Close)
	return &roleEnv{t, q, s}
}

func (e *roleEnv) admin(key string, a hostingAdmin) error {
	var out any
	return call(e.s.URL, "hosting/admin", key, a, &out)
}

func (e *roleEnv) action(key string, a request) error {
	var out any
	return call(e.s.URL, "action", key, a, &out)
}

func (e *roleEnv) role(name string, perms ...string) string {
	e.t.Helper()
	var out struct{ ID string }
	if err := call(e.s.URL, "hosting/admin", "admin", hostingAdmin{Action: "role-save", Role: &Role{Name: name, Perms: perms}}, &out); err != nil {
		e.t.Fatal(err)
	}
	return out.ID
}

func (e *roleEnv) user(id string, roles ...string) {
	e.q.Lock()
	defer e.q.Unlock()
	e.q.Tenants = append(e.q.Tenants, Tenant{ID: id, Name: "user " + id, Key: digest([]byte("key-" + id)), Quota: Quota{Access: []string{accessNone}}, Roles: roles})
}

func (e *roleEnv) status(key string) map[string]any {
	e.t.Helper()
	var out map[string]any
	if err := call(e.s.URL, "status", key, struct{}{}, &out); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *roleEnv) get(path, key string) int {
	r, _ := http.NewRequest("GET", e.s.URL+path, nil)
	r.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		e.t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

// Every permission opens its own actions and nothing else.
func TestEachPermissionOpensOnlyItsActions(t *testing.T) {
	e := newRoleEnv(t)
	quiet := func(a hostingAdmin) func(string) error { return func(k string) error { return e.admin(k, a) } }
	act := func(a request) func(string) error { return func(k string) error { return e.action(k, a) } }
	dev := Task{Name: "pc"}
	quota := Quota{Access: []string{accessCompute}}
	storage := func(route string, a fsRequest) func(string) error {
		return func(k string) error { var out any; return call(e.s.URL, "storage/"+route, k, a, &out) }
	}
	actions := []struct {
		name, perm string
		do         func(key string) error
	}{
		{"pause", permDevicesPause, act(request{Action: "pause", Task: dev})},
		{"group pause", permDevicesPause, act(request{Action: "group", Group: &groupRequest{Names: []string{"pc"}, Op: "pause"}})},
		{"group drain", permStorageManage, act(request{Action: "group", Group: &groupRequest{Names: []string{"pc"}, Op: "return"}})},
		{"group share", permDevicesConfigure, act(request{Action: "group", Group: &groupRequest{Names: []string{"pc"}, Op: "share"}})},
		{"configure", permDevicesConfigure, act(request{Action: "configure", Task: dev, Agent: &AgentSettings{CPU: 1}})},
		{"share", permDevicesConfigure, quiet(hostingAdmin{Action: "share", Name: "pc", Shared: true})},
		{"revoke", permDevicesRevoke, act(request{Action: "revoke", Task: dev})},
		{"audit", permAuditView, func(k string) error {
			var out []auditEntry
			return call(e.s.URL, "action", k, request{Action: "audit"}, &out)
		}},
		{"settings", permSettings, act(request{Action: "cluster-settings"})},
		{"disk rule", permSettings, quiet(hostingAdmin{Action: "require-disk-crypt"})},
		{"invite", permUsersInvite, quiet(hostingAdmin{Action: "invite", Days: 1, MaxUses: 1, Quota: quota})},
		{"limits", permUsersManage, quiet(hostingAdmin{Action: "tenant", ID: "target", Quota: quota})},
		{"new role", permRolesManage, func(k string) error {
			return e.admin(k, hostingAdmin{Action: "role-save", Role: &Role{Name: "r" + randID()}})
		}},
		{"maintenance", permStorageManage, storage("maintenance", fsRequest{Name: "pc", Action: "off"})},
		{"drain", permStorageManage, storage("drain", fsRequest{Name: "pc"})},
		{"files", permStorageFiles, storage("files", fsRequest{})},
		{"purge", permTasksManage, act(request{Action: "purge"})},
	}
	e.user("plain")
	e.user("target")
	for p := range permissions {
		id := strings.ReplaceAll(p, ".", "-")
		e.user(id, e.role(p, p))
	}
	for _, a := range actions {
		if a.do("key-plain") == nil {
			t.Error(a.name, "is open without a role")
		}
		for p := range permissions {
			err := a.do("key-" + strings.ReplaceAll(p, ".", "-"))
			if want := p == a.perm || p == permAdmin; want != (err == nil) {
				t.Errorf("%s with %s: allowed %v, want %v (%v)", a.name, p, err == nil, want, err)
			}
		}
	}
	for p := range permissions {
		key := "key-" + strings.ReplaceAll(p, ".", "-")
		var out any
		if err := call(e.s.URL, "action", key, request{Action: "issue", Task: Task{Name: "new-" + strings.ReplaceAll(p, ".", "-")}}, &out); (err == nil) != (p == permDevicesConnect || p == permAdmin) {
			t.Error("issuing device keys with", p, err)
		}
		if ok := e.get("/backup", key) == 200; ok != (p == permBackup || p == permAdmin) {
			t.Error("backup with", p, ok)
		}
		if ok := e.get("/metrics", key) == 200; ok != (p == permAdmin || strings.HasPrefix(p, "devices.") || p == permStorageManage) {
			t.Error("metrics with", p, ok)
		}
		if call(e.s.URL, "auth/token-create", key, map[string]string{"Name": "x"}, &out) != nil || len(e.q.Security.Tokens) != 0 {
			t.Error("tokens are personal, the owner's are closed to", p)
		}
	}
	// The panel names every permission.
	js, _ := os.ReadFile("web/roles.js")
	for p := range permissions {
		if !strings.Contains(string(js), "'"+p+"'") {
			t.Error("the panel does not show", p)
		}
	}
}

func TestRoleRank(t *testing.T) {
	e := newRoleEnv(t)
	boss, lead := e.role("boss", permAdmin), e.role("lead", permRolesManage, permUsersManage, permUsersInvite, permDevicesPause)
	helper, backup := e.role("helper", permDevicesPause), e.role("keeper", permBackup)
	e.user("boss", boss)
	e.user("boss2", boss)
	e.user("lead", lead)
	e.user("lead2", lead)
	e.user("one")
	quota := Quota{Access: []string{accessCompute}}
	no := func(what, key string, a hostingAdmin) {
		t.Helper()
		if e.admin(key, a) == nil {
			t.Error("allowed:", what)
		}
	}
	yes := func(what, key string, a hostingAdmin) {
		t.Helper()
		if err := e.admin(key, a); err != nil {
			t.Error("refused:", what, err)
		}
	}
	yes("give a lower role", "key-lead", hostingAdmin{Action: "tenant-roles", ID: "one", Roles: []string{helper}})
	no("give a role with a right the giver lacks", "key-lead", hostingAdmin{Action: "tenant-roles", ID: "one", Roles: []string{helper, backup}})
	no("give own role", "key-lead", hostingAdmin{Action: "tenant-roles", ID: "one", Roles: []string{lead}})
	no("raise oneself", "key-lead", hostingAdmin{Action: "tenant-roles", ID: "lead", Roles: []string{lead, helper}})
	no("limit an equal", "key-lead", hostingAdmin{Action: "tenant", ID: "lead2", Quota: quota})
	no("delete the administrator", "key-lead", hostingAdmin{Action: "delete-tenant", ID: "boss"})
	no("administrators against each other", "key-boss", hostingAdmin{Action: "delete-tenant", ID: "boss2"})
	no("change own role", "key-lead", hostingAdmin{Action: "role-save", Role: &Role{ID: lead, Name: "lead", Perms: []string{permAdmin}}})
	no("add a missing right to a lower role", "key-lead", hostingAdmin{Action: "role-save", Role: &Role{ID: helper, Name: "helper", Perms: []string{permDevicesPause, permBackup}}})
	no("create an administrator role", "key-lead", hostingAdmin{Action: "role-save", Role: &Role{Name: "x", Perms: []string{permAdmin}}})
	no("invite with a strong role", "key-lead", hostingAdmin{Action: "invite", Days: 1, MaxUses: 1, Quota: quota, Roles: []string{boss}})
	no("move above own role", "key-lead", hostingAdmin{Action: "role-move", ID: helper, Index: 0})
	no("move the own role", "key-lead", hostingAdmin{Action: "role-move", ID: lead, Index: 3})
	no("delete a higher role", "key-lead", hostingAdmin{Action: "role-delete", ID: boss})
	no("unknown right", "admin", hostingAdmin{Action: "role-save", Role: &Role{Name: "y", Perms: []string{"root"}}})
	yes("rename a lower role with a right one lacks", "key-lead", hostingAdmin{Action: "role-save", Role: &Role{ID: backup, Name: "archive", Perms: []string{permBackup}}})
	yes("move below own role", "key-lead", hostingAdmin{Action: "role-move", ID: backup, Index: 2})
	yes("administrator edits a lower role", "key-boss", hostingAdmin{Action: "role-save", Role: &Role{ID: lead, Name: "lead", Perms: []string{permUsersManage}}})
	yes("owner is above all", "admin", hostingAdmin{Action: "tenant-roles", ID: "boss2", Roles: nil})
	if e.q.Roles[2].ID != backup {
		t.Error("order", e.q.Roles)
	}
	yes("delete a role", "admin", hostingAdmin{Action: "role-delete", ID: helper})
	if one := e.q.tenant("one"); len(one.Roles) != 0 {
		t.Error("a deleted role stays with the user", one.Roles)
	}
}

func TestInviteWithRole(t *testing.T) {
	e := newRoleEnv(t)
	boss := e.role("boss", permAdmin)
	var inv struct{ Code string }
	if err := call(e.s.URL, "hosting/admin", "admin", hostingAdmin{Action: "invite", Days: 1, MaxUses: 1, Quota: Quota{Access: []string{accessNone}}, Roles: []string{boss}}, &inv); err != nil {
		t.Fatal(err)
	}
	var joined struct{ Token string }
	if err := call(e.s.URL, "hosting/join", "", map[string]string{"Code": inv.Code, "Name": "Second"}, &joined); err != nil {
		t.Fatal(err)
	}
	key := joined.Token
	st := e.status(key)
	me := st["Me"].(map[string]any)
	if me["Role"] != "admin" || me["Owner"] != nil || st["Settings"].(map[string]any)["Security"] != nil {
		t.Fatal("an administrator by role sees the cluster but not the owner's security", me)
	}
	if e.status("admin")["Settings"].(map[string]any)["Security"] == nil {
		t.Fatal("the owner sees it")
	}
	if err := e.action(key, request{Action: "pause", Task: Task{Name: "pc"}}); err != nil {
		t.Fatal(err)
	}
	log := e.q.readAudit(1)
	if len(log) != 1 || log[0].Action != "pause" || log[0].By != "Second" {
		t.Fatal("the log names who did it", log)
	}
	// Keys made by an administrator are personal and do not outlive the role.
	var out any
	if call(e.s.URL, "storage/s3-key-create", key, fsRequest{Name: "k"}, &out) == nil || len(e.q.S3Keys) != 0 {
		t.Fatal("an S3 key of the cluster would survive the role")
	}
	id := e.q.Tenants[0].ID
	if err := e.admin("admin", hostingAdmin{Action: "tenant", ID: id, Quota: e.q.Tenants[0].Quota, Suspended: true}); err != nil {
		t.Fatal(err)
	}
	if e.action(key, request{Action: "resume", Task: Task{Name: "pc"}}) == nil || e.get("/backup", key) == 200 {
		t.Fatal("a suspended administrator still acts")
	}
	if e.status(key)["Me"].(map[string]any)["Role"] != "tenant" {
		t.Fatal("suspended role in the panel")
	}
}

func TestStaffSeesOnlyWhatRolesOpen(t *testing.T) {
	e := newRoleEnv(t)
	e.user("dev", e.role("devices", permDevicesPause))
	e.user("jobs", e.role("jobs", permTasksView))
	e.user("host", e.role("host", permHostingView))
	e.user("none")
	now := time.Now()
	e.q.Lock()
	e.q.nodes["s"] = presence{Node: Node{Name: "private", Session: "s", Resources: Resources{4, 1024}}, Seen: now}
	e.q.Jobs = append(e.q.Jobs, Job{Task: Task{Kind: "pi", Name: "secret job", Steps: 1, Resources: Resources{1, 128}}, ID: randID(), State: "done", Finished: now.Unix()})
	e.q.Projects = append(e.q.Projects, Project{ID: "p", Name: "site", Env: map[string]string{"TOKEN": "hidden-value"}})
	e.q.Unlock()
	has := func(key, text string) bool {
		b, _ := json.Marshal(e.status(key))
		return strings.Contains(string(b), text)
	}
	for _, c := range []struct {
		key, text string
		want      bool
	}{
		{"key-none", "private", false}, {"key-none", "secret job", false}, {"key-none", "\"site\"", false}, {"key-none", "Invites", false},
		{"key-dev", "private", true}, {"key-dev", "secret job", false},
		{"key-jobs", "secret job", true}, {"key-jobs", "private", false},
		{"key-host", "\"site\"", true}, {"key-host", "TOKEN", true}, {"key-host", "hidden-value", false}, {"key-host", "secret job", false},
	} {
		if has(c.key, c.text) != c.want {
			t.Error(c.key, c.text, "want", c.want)
		}
	}
	e.q.Lock()
	id := e.q.Jobs[0].ID
	e.q.Unlock()
	if e.action("key-jobs", request{Action: "detail", ID: id}) != nil || e.action("key-jobs", request{Action: "delete", ID: id}) == nil {
		t.Error("tasks.view reads and does not change")
	}
	var out any
	if call(e.s.URL, "hosting/project", "key-host", map[string]string{"Action": "delete", "ID": "p"}, &out) == nil {
		t.Error("hosting.view deleted a project")
	}
	if call(e.s.URL, "hosting/project", "key-none", map[string]string{"Action": "delete", "ID": "p"}, &out) == nil {
		t.Error("a stranger deleted a project")
	}
	if !slices.Contains(e.q.permsOf(e.q.tenant("dev")).list(), permDevicesView) {
		t.Error("managing includes seeing")
	}
}

func (e *roleEnv) auth(path, key string, in map[string]string) (int, map[string]any, http.Header) {
	e.t.Helper()
	b, _ := json.Marshal(in)
	r, _ := http.NewRequest("POST", e.s.URL+"/"+path, strings.NewReader(string(b)))
	r.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out, resp.Header
}

func TestUserTwoStep(t *testing.T) {
	e := newRoleEnv(t)
	boss := e.role("boss", permAdmin)
	e.user("a", boss)
	e.user("b", e.role("lead", permUsersManage))
	pause := func(key string) error { return e.action(key, request{Action: "pause", Task: Task{Name: "pc"}}) }
	code := func(secret string, shift int64) string {
		raw, err := b32.DecodeString(strings.ReplaceAll(secret, " ", ""))
		if err != nil {
			t.Fatal(err)
		}
		return totpCode(raw, time.Now().Unix()/totpPeriod+shift)
	}
	if st, _, _ := e.auth("auth/setup", "wrong", nil); st != 401 {
		t.Fatal("a stranger", st)
	}
	_, setup, _ := e.auth("auth/setup", "key-a", nil)
	secret := setup["Secret"].(string)
	if !strings.Contains(setup["URI"].(string), "user%20a") {
		t.Fatal("the app shows whose code it is", setup["URI"])
	}
	// The setup of one person cannot be finished by another.
	if st, _, _ := e.auth("auth/enable", "key-b", map[string]string{"Code": code(secret, 0)}); st == 200 {
		t.Fatal("someone else's setup")
	}
	_, tok, _ := e.auth("auth/token-create", "key-a", map[string]string{"Name": "script"})
	token := tok["Token"].(string)
	st, on, _ := e.auth("auth/enable", "key-a", map[string]string{"Code": code(secret, -1)})
	if st != 200 || len(on["Recovery"].([]any)) != recoveryCount {
		t.Fatal(st, on)
	}
	session := on["Token"].(string)
	if e.q.Security.TOTP != "" || e.q.tenant("b").Security.TOTP != "" {
		t.Fatal("the factor belongs to one person")
	}
	// The key alone opens nothing, and the panel learns why.
	st, _, h := e.auth("hosting/whoami", "key-a", nil)
	if st != 401 || h.Get("X-Orbita-2FA") != "required" {
		t.Fatal("bare key", st, h)
	}
	for _, path := range []string{"status", "action", "storage/files", "auth/state", "submit"} {
		if st, _, _ := e.auth(path, "key-a", nil); st != 401 {
			t.Error("bare key at", path, st)
		}
	}
	if e.get("/backup", "key-a") == 200 || e.get("/metrics", "key-a") == 200 {
		t.Fatal("bare key reads the backup")
	}
	dav := httptest.NewRequest("PROPFIND", "/dav/", nil)
	dav.SetBasicAuth("x", "key-a")
	w := httptest.NewRecorder()
	e.q.api("admin", "worker").ServeHTTP(w, dav)
	if w.Code != 401 {
		t.Fatal("bare key in WebDAV", w.Code)
	}
	if err := pause(session); err != nil {
		t.Fatal("session", err)
	}
	if err := pause(token); err != nil {
		t.Fatal("token", err)
	}
	if st, _, _ := e.auth("auth/disable", token, nil); st != 403 {
		t.Fatal("a token manages security", st)
	}
	// Login takes a fresh code once.
	fresh := code(secret, 0)
	st, in, _ := e.auth("auth/login", "key-a", map[string]string{"Code": fresh})
	if st != 200 || pause(in["Token"].(string)) != nil {
		t.Fatal("login", st)
	}
	if st, _, _ := e.auth("auth/login", "key-a", map[string]string{"Code": fresh}); st == 200 {
		t.Fatal("a code works twice")
	}
	// Sessions are signed: another user's ID or the owner's prefix fails.
	forged := "os_" + strings.TrimPrefix(session, "us_")
	flipped := []byte(session)
	flipped[len("us_")+45] ^= 1
	if pause(forged) == nil || pause(string(flipped)) == nil {
		t.Fatal("a forged session")
	}
	// Wrong codes of one person do not lock out others.
	for range codeAttempts {
		e.auth("auth/login", "key-a", map[string]string{"Code": "000000"})
	}
	recovery := on["Recovery"].([]any)[0].(string)
	if st, _, _ := e.auth("auth/login", "key-a", map[string]string{"Code": recovery}); st != 429 {
		t.Fatal("not throttled", st)
	}
	if st, _, _ := e.auth("auth/login", "key-b", nil); st != 200 {
		t.Fatal("others are locked out", st)
	}
	e.q.Lock()
	e.q.codeFails = nil
	e.q.Unlock()
	if st, _, _ := e.auth("auth/login", "key-a", map[string]string{"Code": recovery}); st != 200 {
		t.Fatal("recovery code", st)
	}
	// Signing out everywhere ends the user's sessions, not tokens.
	if st, _, _ := e.auth("auth/logout-all", session, nil); st != 200 || pause(session) == nil || pause(token) != nil {
		t.Fatal("logout everywhere", st)
	}
	// A lost phone: someone of a higher rank turns the factor off.
	if e.admin("key-b", hostingAdmin{Action: "tenant-2fa-off", ID: "a"}) == nil {
		t.Fatal("a lower role removed the factor of an administrator")
	}
	if err := e.admin("admin", hostingAdmin{Action: "tenant-2fa-off", ID: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := pause("key-a"); err != nil {
		t.Fatal("the key works again", err)
	}
}

func TestRolesMayRequireTwoStep(t *testing.T) {
	e := newRoleEnv(t)
	e.user("a", e.role("boss", permAdmin))
	pause := func() error { return e.action("key-a", request{Action: "pause", Task: Task{Name: "pc"}}) }
	rule := func(key string, on bool) error {
		return e.admin(key, hostingAdmin{Action: "require-staff-2fa", Shared: on})
	}
	if pause() != nil || rule("key-a", true) == nil {
		t.Fatal("only the owner sets the rule")
	}
	if err := rule("admin", true); err != nil {
		t.Fatal(err)
	}
	if pause() == nil || e.get("/backup", "key-a") == 200 {
		t.Fatal("the role acts without a second factor")
	}
	me := e.status("key-a")["Me"].(map[string]any)
	if me["NeedsCode"] != true || me["Role"] != "tenant" {
		t.Fatal("the panel must explain it", me)
	}
	// Saving the cluster settings keeps the rule.
	var out any
	if err := call(e.s.URL, "action", "admin", request{Action: "cluster-settings", Settings: &Settings{Copies: 2, TrashDays: 7}}, &out); err != nil || !e.q.Settings.StaffTwoFactor {
		t.Fatal("the rule was lost", err)
	}
	_, setup, _ := e.auth("auth/setup", "key-a", nil)
	raw, _ := b32.DecodeString(strings.ReplaceAll(setup["Secret"].(string), " ", ""))
	st, on, _ := e.auth("auth/enable", "key-a", map[string]string{"Code": totpCode(raw, time.Now().Unix()/totpPeriod)})
	if st != 200 {
		t.Fatal(st)
	}
	if err := e.action(on["Token"].(string), request{Action: "pause", Task: Task{Name: "pc"}}); err != nil {
		t.Fatal("with the factor the role acts", err)
	}
}
