package main

// Secrets: values kept sealed on Main. Tasks, templates and descriptions hold
// only a reference. A value leaves Main in two cases: with the first
// assignment of an allowed task to a trusted device, and to reach a private
// repository. It is never shown again, not even to its owner.

import (
	"crypto/rand"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	maxSecrets     = 500
	maxSecretBytes = 32 << 10
)

type Secret struct {
	ID, Name, Owner string
	// Value is sealed with the key derived from the administrator's key.
	Value string
	Note  string `json:",omitempty"`
	// Users may use the secret in their tasks without seeing it; "*" is all.
	Users            []string `json:",omitempty"`
	Version          int
	Created, Updated int64
}

type secretView struct {
	ID, Name, Owner, Note string
	Users                 []string `json:",omitempty"`
	Version               int
	Created, Updated      int64
	Mine                  bool
}

type secretRequest struct {
	Name, Value, Note string
	Users             []string
}

func (s Secret) usable(user string) bool {
	return s.Owner == user || slices.Contains(s.Users, "*") || slices.Contains(s.Users, user)
}

// secretFor finds a secret by name or ID for a user, own ones first. Called
// with q locked.
func (q *queue) secretFor(ref, user string) *Secret {
	var found *Secret
	for i := range q.Secrets {
		s := &q.Secrets[i]
		if (s.Name == ref || s.ID == ref) && s.usable(user) {
			if s.Owner == user {
				return s
			}
			if found == nil {
				found = s
			}
		}
	}
	return found
}

func (q *queue) secretByID(id string) *Secret {
	i := slices.IndexFunc(q.Secrets, func(s Secret) bool { return s.ID == id })
	if i < 0 {
		return nil
	}
	return &q.Secrets[i]
}

// secretViews lists what a user may use, all for an administrator (nil).
// Called with q locked.
func (q *queue) secretViews(t *Tenant) []secretView {
	out := []secretView{}
	me := ""
	if t != nil {
		me = t.ID
	}
	for _, s := range q.Secrets {
		if t != nil && !s.usable(me) {
			continue
		}
		v := secretView{ID: s.ID, Name: s.Name, Owner: s.Owner, Note: s.Note, Version: s.Version, Created: s.Created, Updated: s.Updated, Mine: s.Owner == me}
		if v.Mine || t == nil {
			v.Users = s.Users
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// secretAction saves, replaces or revokes a secret. Called with q locked.
func (q *queue) secretAction(action, id string, r secretRequest, t *Tenant, now time.Time) (any, error) {
	owner := ""
	if t != nil {
		owner = t.ID
	}
	db := q.database
	db.Secrets = slices.Clone(q.Secrets)
	i := slices.IndexFunc(db.Secrets, func(s Secret) bool { return s.ID == id })
	if id != "" && (i < 0 || db.Secrets[i].Owner != owner && t != nil) {
		return nil, bad("Секрет не найден")
	}
	switch action {
	case "secret-save":
		r.Name = strings.TrimSpace(r.Name)
		if !safeName.MatchString(r.Name) {
			return nil, badAt("Name", "Имя секрета — от 1 до 64 букв, цифр, точек, дефисов или подчёркиваний")
		}
		if len(r.Value) > maxSecretBytes || strings.ContainsRune(r.Value, 0) {
			return nil, badAt("Value", "Значение секрета — до 32 КиБ текста")
		}
		if len(r.Note) > 300 {
			return nil, badAt("Note", "Примечание — до 300 символов")
		}
		for _, u := range r.Users {
			if u != "*" && q.tenant(u) == nil {
				return nil, badAt("Users", "Пользователь не найден")
			}
		}
		if i < 0 {
			if r.Value == "" {
				return nil, badAt("Value", "Введите значение секрета")
			}
			if len(db.Secrets) >= maxSecrets {
				return nil, bad("Слишком много секретов")
			}
			db.Secrets = append(db.Secrets, Secret{ID: rand.Text(), Owner: owner, Created: now.Unix()})
			i = len(db.Secrets) - 1
		}
		s := &db.Secrets[i]
		if slices.ContainsFunc(db.Secrets, func(x Secret) bool { return x.ID != s.ID && x.Owner == s.Owner && x.Name == r.Name }) {
			return nil, badAt("Name", "Секрет с таким именем уже есть")
		}
		s.Name, s.Note, s.Users, s.Updated = r.Name, r.Note, r.Users, now.Unix()
		if r.Value != "" { // empty keeps the value
			s.Value = q.seal.seal(r.Value)
			s.Version++
		}
		return map[string]any{"ID": s.ID, "Version": s.Version}, q.save(db)
	case "secret-delete":
		if i < 0 {
			return nil, bad("Секрет не найден")
		}
		db.Secrets = slices.Delete(db.Secrets, i, i+1)
		return true, q.save(db)
	}
	return nil, bad("Неизвестное действие")
}

// deliverSecrets adds the values to a task on its way to a trusted device.
// Called with q locked.
func (q *queue) deliverSecrets(j *Job) {
	if len(j.Secrets) == 0 {
		return
	}
	j.SecretEnv = map[string]string{}
	for name, id := range j.Secrets {
		if s := q.secretByID(id); s != nil {
			j.SecretEnv[name] = q.seal.open(s.Value)
		}
	}
}

// missingSecret names a secret of the task that was revoked, or that its
// owner may no longer use. Called with q locked.
func (q *queue) missingSecret(j Job) string {
	for name, id := range j.Secrets {
		s := q.secretByID(id)
		if s == nil || s.Value != "" && q.seal.open(s.Value) == "" {
			return name
		}
		if j.Template == "" && !s.usable(j.Owner) {
			return name // a template may use the secrets of its author
		}
	}
	return ""
}

// maskSecrets hides values a program printed. Short ones are left alone:
// hiding every "1" would ruin the output and protect nothing.
type maskWriter struct {
	old  *strings.Replacer
	keep int // bytes held back, as a value may be split between writes
	tail []byte
	out  func([]byte)
}

const secretMask = "••••••"

func secretReplacer(values map[string]string) (*strings.Replacer, int) {
	var pairs []string
	longest := 0
	list := []string{}
	for _, v := range values {
		list = append(list, v)
		for _, line := range strings.Split(v, "\n") { // keys of several lines
			if line = strings.TrimSpace(line); line != v {
				list = append(list, line)
			}
		}
	}
	sort.Slice(list, func(i, j int) bool { return len(list[i]) > len(list[j]) })
	for _, v := range list {
		if len(v) >= 6 {
			pairs = append(pairs, v, secretMask)
			longest = max(longest, len(v))
		}
	}
	return strings.NewReplacer(pairs...), longest
}

func newMask(values map[string]string, out func([]byte)) *maskWriter {
	r, longest := secretReplacer(values)
	return &maskWriter{old: r, keep: max(0, longest-1), out: out}
}

func (m *maskWriter) Write(b []byte) (int, error) {
	m.tail = append(m.tail, b...)
	text := []byte(m.old.Replace(string(m.tail)))
	// Only the end can hold the start of a value.
	if cut := len(text) - m.keep; cut > 0 {
		m.out(text[:cut])
		m.tail = append([]byte{}, text[cut:]...)
	} else {
		m.tail = text
	}
	return len(b), nil
}

func (m *maskWriter) flush() {
	if len(m.tail) > 0 {
		m.out([]byte(m.old.Replace(string(m.tail))))
		m.tail = nil
	}
}
