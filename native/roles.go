package main

// Roles of invited users. A role is a named set of permissions; a user may
// have several. The order of roles is their rank, the first is the highest:
// a user manages only roles and users below their own highest role, and
// never hands out a permission they do not have. The owner of the admin key
// is above all roles. Without roles a user has just their own section with
// limits, as before.

import (
	"context"
	"crypto/rand"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// permAdmin gives everything but the owner's login security and roles
	// of the same rank or higher.
	permAdmin            = "administrator"
	permDevicesView      = "devices.view"
	permDevicesConnect   = "devices.connect" // issue device keys
	permDevicesRevoke    = "devices.revoke"
	permDevicesPause     = "devices.pause"
	permDevicesConfigure = "devices.configure"
	permStorageManage    = "storage.manage" // devices and buckets that store data
	permStorageFiles     = "storage.files"  // files of everyone
	permTasksView        = "tasks.view"
	permTasksManage      = "tasks.manage"
	permHostingView      = "hosting.view"
	permHostingManage    = "hosting.manage"
	permUsersView        = "users.view"
	permUsersInvite      = "users.invite"
	permUsersManage      = "users.manage"
	permRolesManage      = "roles.manage"
	permAuditView        = "audit.view"
	permSettings         = "settings.manage"
	permBackup           = "cluster.backup"
	permTemplates        = "templates.approve" // code others may run
	permPluginsView      = "plugins.view"
	permPluginsManage    = "plugins.manage" // install code others may run

	// accessNone marks a user with roles but without own resources.
	accessNone = "none"
)

// permissions lists all permissions with those each one includes: whoever
// manages something also sees it.
var permissions = map[string][]string{
	permAdmin: nil, permDevicesView: nil, permTasksView: nil, permHostingView: nil, permUsersView: nil,
	permDevicesConnect: {permDevicesView}, permDevicesRevoke: {permDevicesView}, permDevicesPause: {permDevicesView}, permDevicesConfigure: {permDevicesView},
	permStorageManage: {permDevicesView}, permStorageFiles: nil,
	permTasksManage: {permTasksView}, permHostingManage: {permHostingView},
	permUsersInvite: {permUsersView}, permUsersManage: {permUsersView}, permRolesManage: {permUsersView},
	permAuditView: nil, permSettings: nil, permBackup: nil, permTemplates: nil,
	permPluginsView: nil, permPluginsManage: {permPluginsView},
}

// Role is a named set of permissions.
type Role struct {
	ID, Name string
	// Hue colours the role in the panel, 0 to 359.
	Hue     int
	Perms   []string
	Created int64
}

type permSet map[string]bool

func (p permSet) add(perms []string) {
	for _, x := range perms {
		p[x] = true
		for _, inner := range permissions[x] {
			p[inner] = true
		}
	}
}
func (p permSet) may(perm string) bool { return p[permAdmin] || p[perm] }
func (p permSet) list() []string       { return slices.Sorted(maps.Keys(p)) }

// lacksCode: the owner asked for two-step login and the user has roles but
// no second factor yet, so the roles do not count.
func (q *queue) lacksCode(t *Tenant) bool {
	return q.Settings.StaffTwoFactor && t.Security.TOTP == "" && len(t.Roles) > 0
}

// permsOf is what the roles of a user allow. Called with q locked.
func (q *queue) permsOf(t *Tenant) permSet {
	p := permSet{}
	if t == nil || t.Suspended || q.lacksCode(t) {
		return p
	}
	for _, r := range q.Roles {
		if slices.Contains(t.Roles, r.ID) {
			p.add(r.Perms)
		}
	}
	return p
}

// rank is the place of the user's highest role; without roles it is below
// all of them. Called with q locked.
func (q *queue) rank(t *Tenant) int {
	for i, r := range q.Roles {
		if slices.Contains(t.Roles, r.ID) {
			return i
		}
	}
	return len(q.Roles)
}

// boss returns a user who is an administrator by role, or nil. Called with
// q locked.
func (q *queue) boss(id string) *Tenant {
	if t := q.tenant(id); t != nil && q.permsOf(t)[permAdmin] {
		return t
	}
	return nil
}

// role is who makes a request: the owner (admin, no actor), an administrator
// by role (admin and actor) or a user, maybe with permissions.
type role struct {
	admin  bool
	tenant *Tenant
	actor  *Tenant
	perms  permSet
}

func (w role) may(perm string) bool { return w.admin || w.perms.may(perm) }

// elevated lets a user with permissions act on what belongs to others.
func (w role) elevated() role { return role{admin: true, actor: w.actor} }

// permits checks a permission of the request's sender. It takes the lock.
func (q *queue) permits(r *http.Request, admin, perm string) bool {
	if q.admits(bearer(r), admin) {
		return true
	}
	q.Lock()
	defer q.Unlock()
	return q.who(r, admin).may(perm)
}

/* Who did it, for the audit log */

type actorKey struct{}

// actor is filled in when the sender of a request becomes known.
type actor struct {
	name string
	// needsCode: the key is right, but two-step login is on.
	needsCode bool
}

func withActor(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), actorKey{}, new(actor)))
}

func setActor(r *http.Request, name string) {
	if p, ok := r.Context().Value(actorKey{}).(*actor); ok {
		p.name = name
	}
}

func actorOf(r *http.Request) string {
	if p, ok := r.Context().Value(actorKey{}).(*actor); ok {
		return p.name
	}
	return ""
}

func markCode(r *http.Request, needs bool) {
	if p, ok := r.Context().Value(actorKey{}).(*actor); ok {
		p.needsCode = needs
	}
}

func codeMissing(r *http.Request) bool {
	p, ok := r.Context().Value(actorKey{}).(*actor)
	return ok && p.needsCode
}

// actionPerm is the permission an action over the cluster needs; empty for
// actions over tasks, which users also have for their own.
func actionPerm(a request) string {
	switch a.Action {
	case "pause", "resume":
		return permDevicesPause
	case "configure", "configure-reset", "reload-profiles", "device-rules", "bench":
		return permDevicesConfigure
	case "issue", "join-issue", "connect-qr":
		return permDevicesConnect
	case "revoke", "join-revoke", "revoke-check":
		return permDevicesRevoke
	case "audit":
		return permAuditView
	case "trust", "untrust", "cluster-settings", "notify-test", "gateway-issue", "gateway-revoke", "gateway-device", "gateway-check", "peer-check":
		return permSettings
	case "group":
		if a.Group != nil {
			switch a.Group.Op {
			case "pause", "resume":
				return permDevicesPause
			case "maintenance", "drain", "return":
				return permStorageManage
			}
		}
		return permDevicesConfigure
	}
	return ""
}

var errNoPerm = bad("Недостаточно прав для этого действия")

// adminRequest checks rights and rank before a change of users, invites,
// roles or shared devices. Called with q locked.
func (q *queue) adminRequest(who role, a hostingAdmin, now time.Time) (any, error) {
	need := map[string]string{"invite": permUsersInvite, "revoke-invite": permUsersInvite, "tenant": permUsersManage, "delete-tenant": permUsersManage,
		"require-disk-crypt": permSettings, "share": permDevicesConfigure,
		"role-save": permRolesManage, "role-delete": permRolesManage, "role-move": permRolesManage, "tenant-roles": permRolesManage,
		"tenant-2fa-off": permUsersManage, "require-staff-2fa": permAdmin}[a.Action]
	if need == "" {
		return nil, bad("Неизвестное действие")
	}
	if !who.may(need) {
		return nil, errNoPerm
	}
	top := -1 // the owner is above all roles
	if who.actor != nil {
		top = q.rank(who.actor)
	}
	below := func(id string) (*Tenant, error) {
		t := q.tenant(id)
		if t == nil {
			return nil, bad("Пользователь не найден")
		}
		if q.rank(t) <= top {
			return nil, bad("Роль этого пользователя не ниже вашей")
		}
		return t, nil
	}
	// grantable checks roles to hand out or take away.
	grantable := func(ids []string, give bool) error {
		for _, id := range ids {
			i := slices.IndexFunc(q.Roles, func(r Role) bool { return r.ID == id })
			if i < 0 {
				return bad("Роль не найдена")
			}
			if i <= top {
				return bad("Роль «" + q.Roles[i].Name + "» не ниже вашей")
			}
			if give && !who.holds(q.Roles[i].Perms) {
				return bad("Роль «" + q.Roles[i].Name + "» даёт права, которых у вас нет")
			}
		}
		return nil
	}
	db := q.database
	db.Roles = slices.Clone(q.Roles)
	switch a.Action {
	case "require-staff-2fa":
		if who.actor != nil {
			return nil, bad("Это правило меняет только владелец ключа администратора")
		}
		db.Settings.StaffTwoFactor = a.Shared
		return true, q.save(db)
	case "tenant-2fa-off":
		// For someone who lost the phone and the recovery codes. The key is
		// still needed to log in; sessions opened before end.
		t, err := below(a.ID)
		if err != nil {
			return nil, err
		}
		sec := t.Security
		sec.TOTP, sec.Since, sec.LastStep, sec.Recovery = "", 0, 0, nil
		sec.Epoch++
		return true, q.saveSecurity(t, sec)
	case "tenant", "delete-tenant":
		if _, err := below(a.ID); err != nil {
			return nil, err
		}
	case "invite":
		if len(a.Roles) > 0 {
			if !who.may(permRolesManage) {
				return nil, errNoPerm
			}
			if err := grantable(a.Roles, true); err != nil {
				return nil, err
			}
		}
	case "tenant-roles":
		t, err := below(a.ID)
		if err != nil {
			return nil, err
		}
		var add, drop []string
		for _, id := range a.Roles {
			if !slices.Contains(t.Roles, id) {
				add = append(add, id)
			}
		}
		for _, id := range t.Roles {
			if !slices.Contains(a.Roles, id) {
				drop = append(drop, id)
			}
		}
		if err := grantable(add, true); err != nil {
			return nil, err
		}
		if err := grantable(drop, false); err != nil {
			return nil, err
		}
		db.Tenants = slices.Clone(q.Tenants)
		for i := range db.Tenants {
			if db.Tenants[i].ID == a.ID {
				db.Tenants[i].Roles = slices.Compact(slices.Sorted(slices.Values(a.Roles)))
			}
		}
		return true, q.save(db)
	case "role-save":
		if a.Role == nil {
			return nil, bad("Укажите роль")
		}
		r := *a.Role
		r.Name = strings.TrimSpace(r.Name)
		if n := utf8.RuneCountInString(r.Name); n < 1 || n > 40 || strings.ContainsAny(r.Name, "<>\"'&\x00\n\r") {
			return nil, bad("Название роли — от 1 до 40 символов")
		}
		if r.Hue < 0 || r.Hue > 359 {
			return nil, bad("Некорректный цвет роли")
		}
		r.Perms = slices.Compact(slices.Sorted(slices.Values(r.Perms)))
		for _, p := range r.Perms {
			if _, ok := permissions[p]; !ok {
				return nil, bad("Неизвестное право " + clip(p, 40))
			}
		}
		if slices.ContainsFunc(q.Roles, func(x Role) bool { return x.ID != r.ID && strings.EqualFold(x.Name, r.Name) }) {
			return nil, bad("Роль с таким названием уже есть")
		}
		var before []string
		i := -1
		if r.ID != "" {
			if err := grantable([]string{r.ID}, false); err != nil {
				return nil, err
			}
			i = slices.IndexFunc(q.Roles, func(x Role) bool { return x.ID == r.ID })
			before, r.Created = q.Roles[i].Perms, q.Roles[i].Created
		}
		// Only permissions the author has can be switched on or off.
		var changed []string
		for p := range permissions {
			if slices.Contains(before, p) != slices.Contains(r.Perms, p) {
				changed = append(changed, p)
			}
		}
		if !who.holds(changed) {
			return nil, bad("Нельзя выдать или снять право, которого нет у вас")
		}
		if i >= 0 {
			db.Roles[i] = r
		} else {
			r.ID, r.Created = rand.Text(), now.Unix()
			db.Roles = append(db.Roles, r)
		}
		return map[string]string{"ID": r.ID}, q.save(db)
	case "role-delete":
		if err := grantable([]string{a.ID}, false); err != nil {
			return nil, err
		}
		other := func(id string) bool { return id == a.ID }
		db.Roles = slices.DeleteFunc(db.Roles, func(r Role) bool { return r.ID == a.ID })
		db.Tenants, db.Invites = slices.Clone(q.Tenants), slices.Clone(q.Invites)
		for i := range db.Tenants {
			db.Tenants[i].Roles = slices.DeleteFunc(slices.Clone(db.Tenants[i].Roles), other)
		}
		for i := range db.Invites {
			db.Invites[i].Roles = slices.DeleteFunc(slices.Clone(db.Invites[i].Roles), other)
		}
		return true, q.save(db)
	case "role-move":
		if err := grantable([]string{a.ID}, false); err != nil {
			return nil, err
		}
		if a.Index <= top || a.Index >= len(q.Roles) {
			return nil, bad("Роль нельзя поставить на это место")
		}
		i := slices.IndexFunc(db.Roles, func(r Role) bool { return r.ID == a.ID })
		r := db.Roles[i]
		db.Roles = slices.Insert(slices.Delete(db.Roles, i, i+1), a.Index, r)
		return true, q.save(db)
	}
	return q.hostingAdmin(a, now)
}

func (w role) holds(perms []string) bool {
	for _, p := range perms {
		if !w.may(p) {
			return false
		}
	}
	return true
}

/* State for the panel */

// me describes the viewer: nil is the owner. Called with q locked.
func (q *queue) me(t *Tenant) map[string]any {
	if t == nil {
		return map[string]any{"Owner": true, "Role": "admin", "Rank": -1, "StaffTwoFactor": q.Settings.StaffTwoFactor}
	}
	p := q.permsOf(t)
	out := map[string]any{"ID": t.ID, "Name": t.Name, "Role": "tenant", "Rank": q.rank(t), "Perms": p.list(), "Roles": t.Roles, "Security": securityView(t.Security)}
	if q.lacksCode(t) {
		out["NeedsCode"] = true
	}
	if p[permAdmin] {
		out["Role"] = "admin"
	}
	return out
}

// bossStatus is the state for an administrator by role: everything except
// the owner's login security. Called with q locked.
func (q *queue) bossStatus(t *Tenant) map[string]any {
	out := q.status().(map[string]any)
	out["Me"] = q.me(t)
	s := maps.Clone(out["Settings"].(map[string]any))
	delete(s, "Security")
	out["Settings"] = s
	out["Storage"].(map[string]any)["S3Keys"] = q.s3Keys(t.ID)
	return out
}

// addStaffStatus adds to a user's state what their roles open. Called with
// q locked.
func (q *queue) addStaffStatus(t *Tenant, out, full map[string]any) {
	p := q.permsOf(t)
	out["Me"] = q.me(t)
	if p.may(permTasksView) {
		out["Jobs"], out["Schedules"], out["Chains"] = full["Jobs"], full["Schedules"], full["Chains"]
	}
	if p.may(permDevicesView) {
		nodes := full["Nodes"].([]*nodeStatus)
		for _, n := range nodes {
			for i := range n.Tasks {
				j, ok := q.find(n.Tasks[i].ID)
				if !p.may(permTasksView) && !(ok && j.Owner == t.ID) {
					n.Tasks[i].ID, n.Tasks[i].Name = "", "Задача"
				}
			}
		}
		out["Nodes"] = nodes
		for _, k := range []string{"Keys", "JoinTokens", "Agents", "AgentBuilds", "AgentLevel", "InDocker", "RequireDiskCrypt"} {
			out[k] = full[k]
		}
	}
	all := full["Settings"].(map[string]any)
	settings := map[string]any{"Name": all["Name"], "PublicURL": all["PublicURL"], "AgentUpdates": all["AgentUpdates"], "SetupDone": true}
	if p.may(permSettings) {
		settings = maps.Clone(all)
		delete(settings, "Security")
		out["MainDisk"], out["InDocker"], out["RequireDiskCrypt"], out["Control"] = full["MainDisk"], full["InDocker"], full["RequireDiskCrypt"], full["Control"]
	}
	if len(p) > 0 {
		out["Settings"] = settings
	}
	everyone := full["Hosting"].(hostingView)
	h, own := out["Hosting"].(hostingView)
	if p.may(permHostingView) {
		h.Domain, h.Projects, h.Services, h.Hosts = everyone.Domain, everyone.Projects, everyone.Services, everyone.Hosts
		if !p.may(permHostingManage) {
			// Values of variables are secrets of the project.
			for i := range h.Projects {
				if x := &h.Projects[i]; x.Owner != t.ID {
					x.Env, x.PreviewEnv = hideValues(x.Env), hideValues(x.PreviewEnv)
				}
			}
		}
		own = true
	}
	if p.may(permUsersView) {
		h.Tenants, h.Invites = everyone.Tenants, everyone.Invites
		out["Roles"] = q.Roles
		own = true
	}
	if own {
		if h.Projects == nil {
			h.Projects, h.Services, h.Hosts = []projectView{}, []serviceView{}, []hostView{}
		}
		out["Hosting"] = h
	}
	everything := full["Storage"].(map[string]any)
	if p.may(permStorageFiles) {
		s := maps.Clone(everything)
		s["S3Keys"] = q.s3Keys(t.ID)
		out["Storage"] = s
	} else if p.may(permStorageManage) && out["Storage"] == nil {
		out["Storage"] = map[string]any{"Totals": &storeTotals{LostFiles: []fileView{}}, "Buckets": []bucketFolder{}, "Folders": []folderView{}, "Grants": []grantView{}, "Shares": []shareView{}, "MaxCopies": maxCount}
	}
	if s, ok := out["Storage"].(map[string]any); ok {
		for _, k := range []string{"Devices", "OnMainMiB", "Scrub", "Repair", "S3Targets"} {
			if p.may(permStorageManage) {
				s[k] = everything[k]
			} else {
				delete(s, k)
			}
		}
	}
	// Names of own roles are shown to everyone who has them.
	if out["Roles"] == nil && len(t.Roles) > 0 {
		out["Roles"] = slices.DeleteFunc(slices.Clone(q.Roles), func(r Role) bool { return !slices.Contains(t.Roles, r.ID) })
	}
}

func hideValues(env map[string]string) map[string]string {
	out := map[string]string{}
	for k := range env {
		out[k] = "•••"
	}
	return out
}
