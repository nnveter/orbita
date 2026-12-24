package main

// Rules start work when something happens: a file appears in a folder, a
// branch gets a commit, a task or a chain finishes, or someone with the key
// calls an address. Files and tasks are found by looking at the state, not
// by a signal that a restart could lose. The mark of an event is saved
// together with the work it started, so an event delivered twice counts once.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"
)

// Launch is work to start later: tasks to repeat are kept by schedules
// themselves, this is a template or a description.
type Launch struct {
	Template string         `json:",omitempty"`
	Version  int            `json:",omitempty"`
	Params   map[string]any `json:",omitempty"`
	Text     string         `json:",omitempty"`
	Modules  []string       `json:",omitempty"`
	Name     string         `json:",omitempty"`
	Project  string         `json:",omitempty"`
}

type Rule struct {
	ID, Name, Owner string
	On              string // storage, github, finished or http
	// storage: files of a folder, with these extensions.
	Folder string   `json:",omitempty"`
	Flat   bool     `json:",omitempty"` // not in subfolders
	Exts   []string `json:",omitempty"`
	// github: a branch and folders to watch.
	Repo   string   `json:",omitempty"`
	Branch string   `json:",omitempty"`
	Token  string   `json:",omitempty"` // name of a secret
	Paths  []string `json:",omitempty"`
	SHA    string   `json:",omitempty"` // the last commit seen
	// finished: tasks and chains by name and result.
	Match  string `json:",omitempty"`
	Result string `json:",omitempty"` // done, failed or "" for both
	// Key opens the address of the rule; sealed.
	Key string `json:",omitempty"`

	Launch Launch
	// MaxActive runs at a time and MaxHour starts an hour; more events wait.
	MaxActive int  `json:",omitempty"`
	MaxHour   int  `json:",omitempty"`
	Disabled  bool `json:",omitempty"`

	Created int64
	Cursor  int64          // events before it are settled
	Seen    []seenEvent    `json:",omitempty"`
	Live    []string       `json:",omitempty"`
	Log     []ruleLogEntry `json:",omitempty"`
	Fired   int            `json:",omitempty"`
}

type seenEvent struct {
	K string
	T int64
}

type ruleLogEntry struct {
	At          int64
	What        string
	Run         string `json:",omitempty"`
	Error, Skip string `json:",omitempty"`
}

const (
	maxRules    = 200
	maxRuleLog  = 50
	ruleActive  = 5
	ruleHour    = 120
	maxLineage  = 8
	maxHookBody = 256 << 10
)

// event is one thing that happened.
type event struct {
	key, what string
	at        int64
	data      map[string]any
	lineage   []string // rules that led to it
}

func (r Rule) seen(key string) bool {
	return slices.ContainsFunc(r.Seen, func(s seenEvent) bool { return s.K == key })
}

func (r *Rule) note(e ruleLogEntry) {
	r.Log = append(slices.Clone(r.Log), e)
	if n := len(r.Log); n > maxRuleLog {
		r.Log = r.Log[n-maxRuleLog:]
	}
}

func (r *Rule) mark(ev event, now time.Time) {
	r.Seen = append(slices.Clone(r.Seen), seenEvent{ev.key, now.Unix()})
	// Keys of http calls are remembered for a day, others until the cursor
	// passes them.
	r.Seen = slices.DeleteFunc(r.Seen, func(s seenEvent) bool { return s.T < min(r.Cursor, now.Unix()-86400)-600 })
	if n := len(r.Seen); n > 5000 {
		r.Seen = r.Seen[n-5000:]
	}
}

func (q *queue) rule(id string) *Rule {
	i := slices.IndexFunc(q.Rules, func(r Rule) bool { return r.ID == id })
	if i < 0 {
		return nil
	}
	return &q.Rules[i]
}

func (q *queue) updateRule(id string, f func(*Rule)) error {
	db := q.database
	db.Rules = slices.Clone(q.Rules)
	for i := range db.Rules {
		if db.Rules[i].ID == id {
			f(&db.Rules[i])
			return q.save(db)
		}
	}
	return bad("Правило не найдено")
}

/* Finding events */

// origin of files made by tasks and chains: the rules that started them.
func (q *queue) fileOrigins() map[string][]string {
	out := map[string][]string{}
	for i := range q.Jobs {
		j := &q.Jobs[i]
		if len(j.Lineage) > 0 {
			for _, o := range j.Outputs {
				out[o.File] = j.Lineage
			}
		}
	}
	for i := range q.Chains {
		c := &q.Chains[i]
		if len(c.Lineage) > 0 {
			for _, s := range c.Stages {
				for _, o := range s.Files {
					if out[o.File] == nil {
						out[o.File] = c.Lineage
					}
				}
			}
		}
	}
	return out
}

func matchExt(name string, exts []string) bool {
	if len(exts) == 0 {
		return true
	}
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
	return slices.ContainsFunc(exts, func(e string) bool { return strings.ToLower(strings.TrimLeft(e, "*.")) == ext })
}

func fileEvent(f StoredFile) map[string]any {
	return map[string]any{"type": "file", "file": f.ID, "name": path.Base(f.Name), "path": f.Name, "folder": "folder:" + parentOf(f.Name), "size": f.Size,
		"ext": strings.TrimPrefix(path.Ext(f.Name), "."), "stem": strings.TrimSuffix(path.Base(f.Name), path.Ext(f.Name)), "created": f.Created}
}

// ruleEvents lists events of a rule that are not settled yet, the oldest
// first. Called with q locked.
func (q *queue) ruleEvents(r *Rule, origins func() map[string][]string, now time.Time) []event {
	var out []event
	switch r.On {
	case "storage":
		trial := map[string]bool{}
		for _, id := range q.TrialFiles {
			trial[id] = true
		}
		for i := range q.Files {
			f := &q.Files[i]
			if trial[f.ID] {
				continue // a trial sets nothing else off
			}
			if f.Created < r.Cursor || !f.live() || f.Owner != r.Owner || !under(f.Name, r.Folder) || r.Flat && parentOf(f.Name) != r.Folder || !matchExt(f.Name, r.Exts) {
				continue
			}
			if key := "file:" + f.ID; !r.seen(key) {
				out = append(out, event{key: key, what: f.Name, at: f.Created, data: fileEvent(*f), lineage: origins()[f.ID]})
			}
		}
	case "finished":
		wants := func(name, state string) bool {
			return (state == "done" || state == "failed") && (r.Result == "" || r.Result == state) && (r.Match == "" || strings.Contains(strings.ToLower(name), strings.ToLower(r.Match)))
		}
		for i := range q.Jobs {
			j := &q.Jobs[i]
			if j.Parent != "" || j.Finished < r.Cursor || j.Owner != r.Owner || j.Trial || j.Chain != "" || j.Kind == "build" || j.Kind == "fetch" || !wants(j.Name, j.State) {
				continue
			}
			if key := "job:" + j.ID; !r.seen(key) {
				files := []any{}
				for _, o := range j.Outputs {
					files = append(files, o.File)
				}
				out = append(out, event{key: key, what: jobTitle(*j), at: j.Finished, lineage: j.Lineage,
					data: map[string]any{"type": "task", "id": j.ID, "name": j.Name, "state": j.State, "error": j.Error, "files": files, "output": clipName(q.output(*j), 16<<10)}})
			}
		}
		for i := range q.Chains {
			c := &q.Chains[i]
			if c.Finished < r.Cursor || c.Owner != r.Owner || !wants(c.Name, c.State) {
				continue
			}
			if key := fmt.Sprintf("chain:%s:%d", c.ID, c.Finished); !r.seen(key) {
				out = append(out, event{key: key, what: c.Name, at: c.Finished, lineage: c.Lineage,
					data: map[string]any{"type": "chain", "id": c.ID, "name": c.Name, "state": c.State, "error": c.Error}})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b event) int { return int(a.at - b.at) })
	return out
}

// runRules starts work for what happened. Called with q locked.
func (q *queue) runRules(now time.Time) {
	if len(q.Rules) == 0 {
		return
	}
	var origins map[string][]string
	lazy := func() map[string][]string {
		if origins == nil {
			origins = q.fileOrigins()
		}
		return origins
	}
	for i := range slices.Clone(q.Rules) {
		if i >= len(q.Rules) {
			break
		}
		r := &q.Rules[i]
		if r.Disabled || r.On != "storage" && r.On != "finished" {
			continue
		}
		for _, ev := range q.ruleEvents(r, lazy, now) {
			// A file of a task is saved a moment before the task lists it.
			seen := q.firstSeen[r.ID+ev.key]
			if seen.IsZero() {
				if q.firstSeen == nil || len(q.firstSeen) > 100_000 {
					q.firstSeen = map[string]time.Time{}
				}
				q.firstSeen[r.ID+ev.key] = now
				continue
			}
			if now.Sub(seen) < 2*time.Second && !q.eagerRules {
				continue
			}
			if !q.fireRule(r.ID, ev, now) {
				break // it waits for a free place
			}
		}
	}
}

// room tells whether the rule may start one more run now.
func (q *queue) ruleRoom(r *Rule, now time.Time) error {
	active := 0
	for _, id := range r.Live {
		if !q.finished([]string{id}) {
			active++
		}
	}
	if limit := r.MaxActive; active >= max(1, orDefault(limit, ruleActive)) {
		return limitError(fmt.Sprintf("По правилу уже выполняется запусков: %d", active))
	}
	hour := 0
	for _, e := range r.Log {
		if e.Run != "" && e.At > now.Unix()-3600 {
			hour++
		}
	}
	// The log is short; busy rules are counted by the marks.
	n := 0
	for _, s := range r.Seen {
		if s.T > now.Unix()-3600 {
			n++
		}
	}
	if max(hour, n) >= orDefault(r.MaxHour, ruleHour) {
		return limitError("Правило достигло предела запусков в час")
	}
	return nil
}

func orDefault(v, usual int) int {
	if v > 0 {
		return v
	}
	return usual
}

// fireRule settles an event: it starts work, or notes why not. It reports
// false when the event has to wait. Called with q locked.
func (q *queue) fireRule(id string, ev event, now time.Time) bool {
	r := q.rule(id)
	if r == nil || r.seen(ev.key) || q.firing[id+ev.key] {
		return true
	}
	skip := ""
	switch {
	case slices.Contains(ev.lineage, id):
		skip = "событие вызвано запуском этого же правила"
	case len(ev.lineage) >= maxLineage:
		skip = "слишком длинная последовательность правил"
	}
	if skip != "" {
		q.logErr(q.updateRule(id, func(r *Rule) {
			r.mark(ev, now)
			r.note(ruleLogEntry{At: now.Unix(), What: clipName(ev.what, 200), Skip: skip})
		}))
		return true
	}
	if err := q.ruleRoom(r, now); err != nil {
		return false
	}
	if q.firing == nil {
		q.firing = map[string]bool{}
	}
	q.firing[id+ev.key] = true
	// The place is taken at once, so a burst cannot overtake the limit.
	rule := *r
	placeholderRun := "firing:" + ev.key
	r.Live = append(slices.Clone(r.Live), placeholderRun)
	go func() {
		_, err := q.startRule(rule, ev)
		q.Lock()
		defer q.Unlock()
		delete(q.firing, id+ev.key)
		if r := q.rule(id); r != nil {
			r.Live = slices.DeleteFunc(slices.Clone(r.Live), func(x string) bool { return x == placeholderRun })
		}
		if err != nil {
			var busy limitError
			if errors.As(err, &busy) {
				return // the event stays and comes again
			}
			q.logErr(q.updateRule(id, func(r *Rule) {
				r.mark(ev, now)
				r.note(ruleLogEntry{At: time.Now().Unix(), What: clipName(ev.what, 200), Error: clipName(err.Error(), 500)})
			}))
		}
	}()
	return true
}

// startRule begins the work of a rule for an event, outside the lock.
func (q *queue) startRule(r Rule, ev event) (string, error) {
	q.Lock()
	l, err := q.launchOf(r.Launch, r.Owner, ev.data)
	q.Unlock()
	if err != nil {
		return "", err
	}
	if l.name == "" {
		l.name = clipName(r.Name+": "+path.Base(ev.what), 110)
	}
	l.origin = "rule:" + r.ID
	l.lineage = append(slices.Clone(ev.lineage), r.ID)
	run := ""
	_, err = q.begin(l, func(db *database, ids []string) error {
		db.Rules = slices.Clone(q.Rules)
		i := slices.IndexFunc(db.Rules, func(x Rule) bool { return x.ID == r.ID })
		if i < 0 || db.Rules[i].seen(ev.key) {
			return bad("Событие уже обработано")
		}
		now := time.Now()
		x := &db.Rules[i]
		run = ids[len(ids)-1]
		x.mark(ev, now)
		x.Fired++
		x.Live = append(slices.DeleteFunc(slices.Clone(x.Live), func(id string) bool { return !strings.HasPrefix(id, "firing:") && q.finished([]string{id}) }), ids...)
		x.note(ruleLogEntry{At: now.Unix(), What: clipName(ev.what, 200), Run: run})
		return nil
	})
	return run, err
}

// moveCursors forgets settled events, so the marks stay few. Called with q
// locked, now and then.
func (q *queue) moveCursors(now time.Time) {
	for i := range slices.Clone(q.Rules) {
		r := &q.Rules[i]
		if r.On != "storage" && r.On != "finished" || r.Disabled || now.Unix()-r.Cursor < 3600 {
			continue
		}
		edge := now.Unix() - 600
		for _, ev := range q.ruleEvents(r, func() map[string][]string { return nil }, now) {
			edge = min(edge, ev.at)
		}
		if edge > r.Cursor {
			q.logErr(q.updateRule(r.ID, func(r *Rule) { r.Cursor = edge }))
		}
	}
}

/* GitHub and calls from outside */

// watchRepos looks for new commits. It must be called without the lock.
func (q *queue) watchRepos() {
	q.Lock()
	var list []Rule
	for _, r := range q.Rules {
		if r.On == "github" && !r.Disabled {
			list = append(list, r)
		}
	}
	q.Unlock()
	for _, r := range list {
		q.checkRepo(r)
	}
}

func (q *queue) checkRepo(r Rule) error {
	q.Lock()
	token := ""
	if s := q.secretFor(r.Token, r.Owner); r.Token != "" && s != nil {
		token = q.seal.open(s.Value)
	}
	q.Unlock()
	branch := r.Branch
	if branch == "" {
		info, err := q.gh.repo(r.Repo, token)
		if err != nil {
			return err
		}
		branch = info.DefaultBranch
	}
	c, err := q.gh.commit(r.Repo, branch, token)
	if err != nil || c.SHA == r.SHA {
		return err
	}
	data := map[string]any{"type": "push", "repo": r.Repo, "branch": branch, "sha": c.SHA, "message": c.Commit.Message, "author": c.Commit.Author.Name, "before": r.SHA}
	ev := event{key: "sha:" + c.SHA, what: r.Repo + "@" + clipName(c.SHA, 10), at: time.Now().Unix(), data: data}
	first := r.SHA == ""
	touched := true
	if !first && len(r.Paths) > 0 {
		var diff struct {
			Files []struct{ Filename string }
		}
		if err := q.gh.do("GET", "/repos/"+r.Repo+"/compare/"+r.SHA+"..."+c.SHA, token, nil, &diff); err != nil {
			return err
		}
		var files []string
		for _, f := range diff.Files {
			files = append(files, f.Filename)
		}
		touched = watched(r.Paths, files)
	}
	q.Lock()
	defer q.Unlock()
	now := time.Now()
	if !first && touched && !q.fireRule(r.ID, ev, now) {
		return nil // busy: the commit is looked at again
	}
	return q.updateRule(r.ID, func(r *Rule) {
		r.SHA = c.SHA
		if !first && !touched {
			r.note(ruleLogEntry{At: now.Unix(), What: ev.what, Skip: "изменения вне выбранных папок"})
		}
	})
}

// ruleHook accepts a call to the address of a rule: POST /work/hook/ID with
// "Authorization: Bearer KEY", or signed the way GitHub signs its calls.
func (q *queue) ruleHook(w http.ResponseWriter, r *http.Request, id string) {
	body, err := readAllLimit(r.Body, maxHookBody)
	if err != nil {
		http.Error(w, "Тело запроса больше 256 КиБ", http.StatusRequestEntityTooLarge)
		return
	}
	q.Lock()
	var rule Rule
	if x := q.rule(id); x != nil {
		rule = *x
	}
	key := q.seal.open(rule.Key)
	q.Unlock()
	sign := hmac.New(sha256.New, []byte(key))
	sign.Write(body)
	signed := key != "" && (validSignature(key, body, r.Header.Get("X-Hub-Signature-256")) || hmac.Equal([]byte(hex.EncodeToString(sign.Sum(nil))), []byte(r.Header.Get("X-Orbita-Signature"))))
	if rule.ID == "" || key == "" || !signed && subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(key)) != 1 {
		http.Error(w, "Неверный адрес или ключ правила", http.StatusUnauthorized)
		return
	}
	if rule.Disabled {
		http.Error(w, "Правило отключено", http.StatusConflict)
		return
	}
	if rule.On == "github" {
		go func() {
			if err := q.checkRepo(rule); err != nil {
				log.Print("rule ", rule.ID, ": ", err)
			}
		}()
		w.WriteHeader(http.StatusAccepted)
		return
	}
	var x any
	if len(body) > 0 && json.Unmarshal(body, &x) != nil {
		x = string(body)
	}
	k := r.Header.Get("Idempotency-Key")
	if k == "" {
		k = r.Header.Get("X-GitHub-Delivery")
	}
	if len(k) > 200 {
		http.Error(w, "Idempotency-Key — до 200 символов", http.StatusBadRequest)
		return
	}
	if k == "" {
		k = rand.Text()
	}
	query := map[string]any{}
	for name, v := range r.URL.Query() {
		query[name] = v[0]
	}
	ev := event{key: "http:" + k, what: "HTTP " + clipName(k, 40), at: time.Now().Unix(), data: map[string]any{"type": "http", "body": plainJSON(x), "query": query}}
	q.Lock()
	cur := q.rule(id)
	if cur != nil && (cur.seen(ev.key) || q.firing[id+ev.key]) {
		q.Unlock()
		writeReply(w, map[string]any{"Repeated": true}, nil)
		return
	}
	err = errors.New("gone")
	if cur != nil {
		err = q.ruleRoom(cur, time.Now())
	}
	if err == nil {
		if q.firing == nil {
			q.firing = map[string]bool{}
		}
		q.firing[id+ev.key] = true
	}
	q.Unlock()
	if err != nil {
		w.Header().Set("Retry-After", "60")
		http.Error(w, err.Error(), http.StatusTooManyRequests)
		return
	}
	run, err := q.startRule(rule, ev)
	q.Lock()
	delete(q.firing, id+ev.key)
	if err != nil {
		q.logErr(q.updateRule(id, func(r *Rule) {
			r.note(ruleLogEntry{At: time.Now().Unix(), What: ev.what, Error: clipName(err.Error(), 500)})
		}))
	}
	q.Unlock()
	writeReply(w, map[string]any{"Run": run}, err)
}

// plainJSON turns numbers of a decoded body into plain values.
func plainJSON(v any) any {
	switch x := v.(type) {
	case float64:
		return number(x)
	case []any:
		for i := range x {
			x[i] = plainJSON(x[i])
		}
	case map[string]any:
		for k := range x {
			x[k] = plainJSON(x[k])
		}
	}
	return v
}

/* Changing rules */

type ruleView struct {
	Rule
	Waiting int    `json:",omitempty"`
	HookKey string `json:",omitempty"`
}

func (q *queue) ruleViews(owner *string) []ruleView {
	out := []ruleView{}
	for _, r := range q.Rules {
		if owner != nil && r.Owner != *owner {
			continue
		}
		r.Key, r.Seen, r.Launch.Text = "", nil, map[bool]string{true: "…"}[r.Launch.Text != ""]
		r.Live = nil
		out = append(out, ruleView{Rule: r})
	}
	return out
}

// ruleAction saves, switches and deletes rules. Called with q locked.
func (q *queue) ruleAction(action, id string, in *Rule, t *Tenant, now time.Time) (any, error) {
	owner := ""
	if t != nil {
		owner = t.ID
	}
	old := q.rule(id)
	if id != "" && (old == nil || t != nil && old.Owner != owner) {
		return nil, bad("Правило не найдено")
	}
	db := q.database
	db.Rules = slices.Clone(q.Rules)
	switch action {
	case "rule-save":
		if in == nil {
			return nil, bad("Укажите правило")
		}
		r := *in
		r.ID, r.Owner, r.Created, r.Cursor, r.Key, r.Seen, r.Live, r.Log, r.Fired, r.SHA = rand.Text(), owner, now.Unix(), now.Unix(), "", nil, nil, nil, 0, ""
		if old != nil {
			r.ID, r.Owner, r.Created, r.Cursor, r.Key, r.Seen, r.Live, r.Log, r.Fired = old.ID, old.Owner, old.Created, old.Cursor, old.Key, old.Seen, old.Live, old.Log, old.Fired
			if r.Repo == old.Repo && r.Branch == old.Branch {
				r.SHA = old.SHA
			}
			if r.Launch.Text == "…" {
				r.Launch.Text, r.Launch.Modules = old.Launch.Text, old.Launch.Modules
			}
		} else if len(q.Rules) >= maxRules {
			return nil, bad("Слишком много правил")
		}
		if r.Name = strings.TrimSpace(r.Name); r.Name == "" || len(r.Name) > 100 {
			return nil, badAt("Name", "Название правила — до 100 символов")
		}
		if r.MaxActive < 0 || r.MaxActive > 100 || r.MaxHour < 0 || r.MaxHour > 2000 {
			return nil, badAt("MaxActive", "Одновременно — до 100 запусков, в час — до 2000")
		}
		key := ""
		switch r.On {
		case "storage":
			var ok bool
			if r.Folder, ok = cleanStorePath(strings.TrimPrefix(r.Folder, "folder:")); !ok {
				return nil, badAt("Folder", "Некорректная папка")
			}
			if t != nil && !t.can(accessStorage) {
				return nil, errNoPerm
			}
			if len(r.Exts) > 30 {
				return nil, badAt("Exts", "Расширений — до 30")
			}
		case "github":
			repo, err := parseRepo(r.Repo)
			if err != nil {
				return nil, badAt("Repo", err.Error())
			}
			if r.Repo = repo; r.Token != "" && q.secretFor(r.Token, r.Owner) == nil {
				return nil, badAt("Token", "Секрет с токеном не найден")
			}
		case "finished":
			if r.Result != "" && r.Result != "done" && r.Result != "failed" {
				return nil, badAt("Result", "Результат — done или failed")
			}
		case "http":
		default:
			return nil, badAt("On", "Событие — storage, github, finished или http")
		}
		if (r.On == "http" || r.On == "github") && r.Key == "" {
			key = rand.Text() + rand.Text()
			r.Key = q.seal.seal(key)
		}
		if err := q.checkLaunchLater(&r.Launch, r.Owner); err != nil {
			return nil, err
		}
		if old != nil {
			for i := range db.Rules {
				if db.Rules[i].ID == r.ID {
					db.Rules[i] = r
				}
			}
		} else {
			db.Rules = append(db.Rules, r)
		}
		// The key is shown once.
		return map[string]any{"ID": r.ID, "Key": key}, q.save(db)
	case "rule-key":
		if old == nil {
			return nil, bad("Правило не найдено")
		}
		key := rand.Text() + rand.Text()
		return map[string]any{"ID": id, "Key": key}, q.updateRule(id, func(r *Rule) { r.Key = q.seal.seal(key) })
	case "rule-on", "rule-off":
		if old == nil {
			return nil, bad("Правило не найдено")
		}
		return true, q.updateRule(id, func(r *Rule) {
			r.Disabled = action == "rule-off"
			if !r.Disabled { // what happened meanwhile does not count
				r.Cursor, r.SHA = now.Unix(), ""
			}
		})
	case "rule-delete":
		if old == nil {
			return nil, bad("Правило не найдено")
		}
		mods := old.Launch.Modules
		db.Rules = slices.DeleteFunc(db.Rules, func(r Rule) bool { return r.ID == id })
		if err := q.save(db); err != nil {
			return nil, err
		}
		for _, m := range mods {
			q.removeUnusedModule(m)
		}
		return true, nil
	}
	return nil, bad("Неизвестное действие")
}

// checkLaunchLater checks work that starts later as far as it is possible
// without its event. Called with q locked.
func (q *queue) checkLaunchLater(x *Launch, owner string) error {
	if (x.Template == "") == (x.Text == "") {
		return badAt("Launch", "Выберите шаблон или опишите задачу")
	}
	var params []Param
	if x.Template != "" {
		_, v, err := q.templateForRun(x.Template, x.Version, owner)
		if err != nil {
			return err
		}
		params = templateHead(v.Text).params
	} else {
		if who := q.tenant(owner); owner != "" && (who == nil || !who.Programs) {
			return bad("Собственные описания требуют права на собственный код. Выберите утверждённый шаблон")
		}
		tree, _, err := q.checkTemplate(x.Text, owner)
		if err != nil {
			return err
		}
		x.Modules = modulesOf(tree)
		for _, m := range x.Modules {
			if owner != "" && !q.knowsModule(m, owner) {
				return bad("Программа не найдена: загрузите файл заново")
			}
		}
		params = templateHead(x.Text).params
	}
	// Answers that depend on the event are tried with samples.
	try := map[string]any{}
	for k, v := range x.Params {
		if s, ok := v.(string); ok && hasPlaceholder(s) {
			for _, m := range placeholder.FindAllStringSubmatch(s, -1) {
				if top, _, _ := strings.Cut(m[1], "."); top != "event" {
					return badAt("Params."+k, "Подставлять можно данные события: ${{ event.… }}")
				}
			}
			continue
		}
		try[k] = v
	}
	for _, p := range params {
		if s, ok := x.Params[p.Name].(string); ok && hasPlaceholder(s) {
			if v := samples([]Param{p})[p.Name]; v != nil {
				try[p.Name] = v
			}
		}
	}
	_, err := answers(params, try)
	return err
}

// launchOf makes a launch of stored work, with the data of an event. Called
// with q locked.
func (q *queue) launchOf(x Launch, owner string, data map[string]any) (*launch, error) {
	params := map[string]any{}
	for k, v := range x.Params {
		s, ok := v.(string)
		if !ok || !hasPlaceholder(s) {
			params[k] = v
			continue
		}
		look := func(expr string) any {
			steps := strings.Split(expr, ".")
			if steps[0] != "event" {
				return ""
			}
			return safeValue(dig(any(data), steps[1:]))
		}
		if m := placeholder.FindStringSubmatchIndex(s); m[0] == 0 && m[1] == len(s) {
			params[k] = look(s[m[2]:m[3]])
			continue
		}
		params[k] = placeholder.ReplaceAllStringFunc(s, func(m string) string {
			return plainText(look(placeholder.FindStringSubmatch(m)[1]))
		})
	}
	l, err := q.resolveLaunchWith(workRequest{Template: x.Template, Version: x.Version, Text: x.Text, Params: params, Name: x.Name}, owner, data)
	if err != nil {
		return nil, err
	}
	l.event, l.project = data, x.Project
	l.spec.Schedule = nil
	if x.Text != "" {
		l.approved = false
	}
	return l, nil
}

// webhooks of rules need no session, so they are read before the login.
func isRuleHook(r *http.Request) (string, bool) {
	id, ok := strings.CutPrefix(r.URL.Path, "/work/hook/")
	return id, ok && r.Method == "POST" && safeName.MatchString(id)
}
