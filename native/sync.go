package main

// Local folders of devices kept in step with the storage. The owner of a
// device names the folders it may use (-sync-dir name=path); the panel says
// where they go in the storage. The device compares both sides with what it
// saw last time, so a change, a deletion and a conflict are told apart, and a
// broken transfer goes on from the last stored part. The first time nothing
// is deleted: files that differ are kept side by side.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	syncSession = 32 << 20 // larger files are sent in resumable sessions
	syncTrash   = ".orbita-trash"
)

type SyncRule struct {
	ID, Owner   string
	Device, Dir string
	Folder      string
	// Way: both, up (device to storage) or down.
	Way     string
	Exclude []string `json:",omitempty"` // *.tmp, cache/, name
	// Deletes carries deletions over; deleted files rest in a trash on both
	// sides.
	Deletes bool `json:",omitempty"`
	Paused  bool `json:",omitempty"`
	// Confirmed: the plan of the first run was looked at.
	Confirmed bool `json:",omitempty"`
	// Allow grows to accept one unusually large deletion.
	Allow   int `json:",omitempty"`
	Rev     int
	Created int64
}

// syncItem is one planned or done step.
type syncItem struct {
	Path string
	Do   string // upload, download, delete-remote, delete-local, conflict, same
	Size int64  `json:",omitempty"`
	Note string `json:",omitempty"`
}

type syncReport struct {
	At       int64
	Rev      int
	State    string // preview, ok, working, error or hold
	Counts   map[string]int
	Bytes    int64
	Items    []syncItem `json:",omitempty"`
	Error    string     `json:",omitempty"`
	Progress string     `json:",omitempty"`
}

type remoteFile struct {
	Path     string
	ID       string
	Size     int64
	Modified int64
}

func excluded(rel string, patterns []string) bool {
	if rel == syncTrash || strings.HasPrefix(rel, syncTrash+"/") || strings.HasSuffix(rel, ".orbita-part") {
		return true
	}
	for _, p := range patterns {
		p = strings.TrimSpace(p)
		if dir, ok := strings.CutSuffix(p, "/"); ok {
			if under(rel, dir) || slices.Contains(strings.Split(path.Dir(rel), "/"), dir) {
				return true
			}
			continue
		}
		if ok, _ := path.Match(p, rel); ok {
			return true
		}
		if ok, _ := path.Match(p, path.Base(rel)); ok {
			return true
		}
	}
	return false
}

/* Main */

func (q *queue) syncOf(id, device string) (SyncRule, bool) {
	i := slices.IndexFunc(q.SyncRules, func(r SyncRule) bool { return r.ID == id && r.Device == device })
	if i < 0 {
		return SyncRule{}, false
	}
	return q.SyncRules[i], true
}

// syncOrders are the rules of a device. Called with q locked.
func (q *queue) syncOrders(device string) []SyncRule {
	var out []SyncRule
	for _, r := range q.SyncRules {
		if t := q.tenant(r.Owner); r.Device == device && (r.Owner == "" || t != nil && !t.Suspended && t.can(accessStorage)) {
			out = append(out, r)
		}
	}
	return out
}

// syncAgent serves a device working on a rule. It takes the lock itself.
func (q *queue) syncAgent(w http.ResponseWriter, r *http.Request, what, device, key string) {
	query := r.URL.Query()
	q.Lock()
	session := r.Header.Get("X-Orbita-Session")
	rule, ok := q.syncOf(query.Get("rule"), device)
	ok = ok && q.nodes[session].Key == key && q.nodes[session].Name == device
	q.Unlock()
	if !ok || rule.Paused {
		http.Error(w, "Нет такого правила синхронизации", http.StatusForbidden)
		return
	}
	rc := http.NewResponseController(w)
	full := func(rel string) (string, bool) {
		p, ok := cleanStorePath(rel)
		return strings.TrimPrefix(rule.Folder+"/"+p, "/"), ok && p != ""
	}
	switch what {
	case "sync-list":
		q.Lock()
		files := q.Files // replaced, never changed in place
		q.Unlock()
		limit, _ := strconv.Atoi(query.Get("limit"))
		out := q.folderPage("sync\x00"+session+"\x00"+rule.ID+"\x00"+rule.Owner+"\x00"+rule.Folder, query.Get("after"), limit, func(yield func(remoteFile) bool) {
			for i := range files {
				f := &files[i]
				if f.live() && f.Owner == rule.Owner && under(f.Name, rule.Folder) && f.Name != rule.Folder &&
					!yield(remoteFile{strings.TrimPrefix(strings.TrimPrefix(f.Name, rule.Folder), "/"), f.ID, f.Size, f.modTime().Unix()}) {
					return
				}
			}
		})
		rc.SetWriteDeadline(time.Now().Add(5 * time.Minute))
		writeReply(w, out, nil)
	case "sync-get":
		q.Lock()
		f := q.storedFile(query.Get("file"))
		var file StoredFile
		if f != nil && f.Owner == rule.Owner && under(f.Name, rule.Folder) {
			file = *f
		}
		q.Unlock()
		if file.ID == "" {
			http.NotFound(w, r)
			return
		}
		rc.SetWriteDeadline(time.Time{})
		rd := q.openFile(file)
		defer rd.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, "", time.Time{}, rd)
	case "sync-sum": // of the first bytes of a file, to go on with a download
		q.Lock()
		f := q.storedFile(query.Get("file"))
		var file StoredFile
		if f != nil && f.Owner == rule.Owner && under(f.Name, rule.Folder) {
			file = *f
		}
		q.Unlock()
		n, err := strconv.ParseInt(query.Get("size"), 10, 64)
		if file.ID == "" || err != nil || n < 0 || n > file.Size {
			http.NotFound(w, r)
			return
		}
		rc.SetWriteDeadline(time.Time{})
		rd := q.openFile(file)
		defer rd.Close()
		h := sha256.New()
		if _, err := io.CopyN(h, rd, n); err != nil {
			http.Error(w, "Данные файла недоступны", http.StatusServiceUnavailable)
			return
		}
		writeReply(w, map[string]string{"Sum": hex.EncodeToString(h.Sum(nil))}, nil)
	case "sync-put":
		name, ok := full(query.Get("path"))
		if !ok || rule.Way == "down" || !rule.Confirmed {
			http.Error(w, "Отправка этого файла не разрешена правилом", http.StatusForbidden)
			return
		}
		// A file changed in the storage meanwhile must not be replaced.
		q.Lock()
		cur := ""
		if i := q.liveFile(q.Files, rule.Owner, name); i >= 0 {
			cur = q.Files[i].ID
		}
		var err error
		if cur != query.Get("base") {
			err = errSyncChanged
		} else if size, _ := strconv.ParseInt(query.Get("size"), 10, 64); query.Get("start") == "1" {
			viewer := &rule.Owner
			var out any
			i := slices.IndexFunc(q.Uploads, func(u UploadSession) bool {
				return u.Name == name && u.Owner == rule.Owner && u.ID == query.Get("resume")
			})
			// Chunks of another version of the file must not become its start.
			if i >= 0 && (q.Uploads[i].Size != size || !q.Uploads[i].resumable(query.Get("sum"))) {
				if err = q.dropSession(q.Uploads[i].ID); err != nil {
					q.Unlock()
					writeReply(w, nil, err)
					return
				}
				i = -1
			}
			if i >= 0 {
				out = map[string]any{"ID": q.Uploads[i].ID, "Committed": q.Uploads[i].committed()}
			} else {
				out, err = q.startSession(fsRequest{Path: name, Size: size, sum: query.Get("sum")}, viewer, time.Now())
			}
			q.Unlock()
			writeReply(w, out, err)
			return
		}
		q.Unlock()
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		u := *r.URL
		v := url.Values{}
		if s := query.Get("session"); s != "" {
			v.Set("session", s)
			v.Set("offset", query.Get("offset"))
		} else {
			v.Set("name", name)
			v.Set("sum", query.Get("sum"))
		}
		u.RawQuery = v.Encode()
		x := r.Clone(r.Context())
		x.URL = &u
		q.receiveUpload(w, x, &rule.Owner)
	case "sync-delete":
		if rule.Way == "down" || !rule.Deletes || !rule.Confirmed {
			http.Error(w, "Удаление не разрешено правилом", http.StatusForbidden)
			return
		}
		q.Lock()
		defer q.Unlock()
		f := q.storedFile(query.Get("file"))
		if f == nil || !f.live() || f.Owner != rule.Owner || !under(f.Name, rule.Folder) {
			http.Error(w, errSyncChanged.Error(), http.StatusConflict)
			return
		}
		_, err := q.fsAction(fsRequest{Action: "delete", IDs: []string{f.ID}}, &rule.Owner, time.Now())
		writeReply(w, true, err)
	case "sync-report":
		var x syncReport
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&x) != nil || len(x.Items) > 1000 {
			http.Error(w, "Некорректный отчёт", http.StatusBadRequest)
			return
		}
		x.At = time.Now().Unix()
		q.Lock()
		if q.syncStates == nil {
			q.syncStates = map[string]syncReport{}
		}
		q.syncStates[rule.ID] = x
		q.notify()
		q.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}
}

var errSyncChanged = bad("Файл в хранилище изменился")

type syncView struct {
	SyncRule
	Report *syncReport `json:",omitempty"`
	Online bool
}

// syncAction changes the rules. Called with q locked.
func (q *queue) syncAction(action, id string, in *SyncRule, t *Tenant, now time.Time) (any, error) {
	owner := ""
	if t != nil {
		if owner = t.ID; !t.can(accessStorage) {
			return nil, errNoPerm
		}
	}
	dirs := func(device string) []string {
		for _, p := range q.nodes {
			if p.Name == device && (t == nil || q.Shared[device]) {
				return p.SyncDirs
			}
		}
		return nil
	}
	db := q.database
	db.SyncRules = slices.Clone(q.SyncRules)
	at := slices.IndexFunc(db.SyncRules, func(r SyncRule) bool { return r.ID == id && (t == nil || r.Owner == owner) })
	if id != "" && at < 0 {
		return nil, bad("Синхронизация не найдена")
	}
	switch action {
	case "syncs":
		out := []syncView{}
		for _, r := range q.SyncRules {
			if t != nil && r.Owner != owner {
				continue
			}
			v := syncView{SyncRule: r}
			if s, ok := q.syncStates[r.ID]; ok {
				v.Report = &s
			}
			for _, p := range q.nodes {
				v.Online = v.Online || p.Name == r.Device
			}
			out = append(out, v)
		}
		places := map[string][]string{}
		for _, p := range q.nodes {
			if len(p.SyncDirs) > 0 && (t == nil || q.Shared[p.Name]) {
				places[p.Name] = p.SyncDirs
			}
		}
		return map[string]any{"Rules": out, "Dirs": places}, nil
	case "sync-save":
		if in == nil {
			return nil, bad("Укажите папку устройства и папку хранилища")
		}
		r := *in
		var ok bool
		if r.Folder, ok = cleanStorePath(strings.TrimPrefix(r.Folder, "folder:")); !ok || r.Folder == "" {
			return nil, badAt("Folder", "Укажите папку хранилища")
		}
		if r.Way != "down" && q.holdsSource(owner, r.Folder) {
			return nil, badAt("Folder", "Папка подключена из S3 только для чтения: доступно направление «из хранилища на устройство»")
		}
		if !slices.Contains([]string{"both", "up", "down"}, r.Way) {
			return nil, badAt("Way", "Направление — both, up или down")
		}
		if len(r.Exclude) > 100 {
			return nil, badAt("Exclude", "Исключений — до 100")
		}
		for _, p := range r.Exclude {
			if _, err := path.Match(p, "x"); err != nil || len(p) > 200 {
				return nil, badAt("Exclude", "Некорректное исключение "+clipName(p, 60))
			}
		}
		r.ID, r.Owner, r.Created, r.Rev, r.Confirmed, r.Allow = rand.Text(), owner, now.Unix(), 1, false, 0
		if at >= 0 {
			old := db.SyncRules[at]
			r.ID, r.Owner, r.Created, r.Rev, r.Allow = old.ID, old.Owner, old.Created, old.Rev+1, old.Allow
			// Another pair of folders begins anew, with a look at the plan.
			r.Confirmed = old.Confirmed && old.Device == r.Device && old.Dir == r.Dir && old.Folder == r.Folder && old.Way == r.Way && (old.Deletes || !r.Deletes)
		}
		if at < 0 || db.SyncRules[at].Device != r.Device || db.SyncRules[at].Dir != r.Dir {
			if !slices.Contains(dirs(r.Device), r.Dir) {
				return nil, badAt("Dir", "Владелец устройства не открыл эту папку: запустите агент с параметром -sync-dir имя=путь")
			}
		}
		for _, x := range db.SyncRules {
			if x.ID == r.ID {
				continue
			}
			if x.Device == r.Device && x.Dir == r.Dir {
				return nil, badAt("Dir", "Эта папка устройства уже синхронизируется")
			}
		}
		if at >= 0 {
			db.SyncRules[at] = r
		} else {
			db.SyncRules = append(db.SyncRules, r)
		}
		return map[string]string{"ID": r.ID}, q.save(db)
	case "sync-confirm", "sync-pause", "sync-resume", "sync-allow", "sync-delete":
		if at < 0 {
			return nil, bad("Синхронизация не найдена")
		}
		r := &db.SyncRules[at]
		r.Rev++
		switch action {
		case "sync-confirm":
			if s, ok := q.syncStates[r.ID]; !ok || s.State != "preview" || s.Rev != r.Rev-1 {
				return nil, bad("Предпросмотр ещё готовится. Дождитесь списка изменений")
			}
			r.Confirmed = true
		case "sync-allow":
			r.Allow++
		case "sync-pause", "sync-resume":
			r.Paused = action == "sync-pause"
		case "sync-delete": // files stay on both sides
			delete(q.syncStates, r.ID)
			db.SyncRules = slices.Delete(db.SyncRules, at, at+1)
		}
		return true, q.save(db)
	}
	return nil, bad("Неизвестное действие")
}

/* Agent */

// syncDirs reads -sync-dir name=path flags.
type syncDirs map[string]string

func (s syncDirs) String() string { return "" }
func (s syncDirs) Set(v string) error {
	name, dir, ok := strings.Cut(v, "=")
	if !ok || !safeName.MatchString(name) || dir == "" {
		return errors.New("expected name=path")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if info, err := os.Stat(abs); err != nil || !info.IsDir() {
		return fmt.Errorf("%s is not a folder", dir)
	}
	s[name] = abs
	return nil
}

func (s syncDirs) names() []string {
	var out []string
	for n := range s {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// syncer works on the rules of one device.
type syncer struct {
	base, key string
	node      Node
	dirs      syncDirs
	mu        sync.Mutex
	rules     []SyncRule
	running   map[string]context.CancelFunc
	revs      map[string]int
	every     time.Duration
}

func newSyncer(base, key string, node Node, dirs syncDirs) *syncer {
	return &syncer{base: base, key: key, node: node, dirs: dirs, running: map[string]context.CancelFunc{}, revs: map[string]int{}, every: 20 * time.Second}
}

// follow starts and stops work after the rules changed.
func (s *syncer) follow(rules []SyncRule) {
	s.mu.Lock()
	defer s.mu.Unlock()
	keep := map[string]bool{}
	for _, r := range rules {
		dir, ok := s.dirs[r.Dir]
		if !ok || r.Paused {
			continue
		}
		keep[r.ID] = true
		if s.revs[r.ID] == r.Rev && s.running[r.ID] != nil {
			continue
		}
		if stop := s.running[r.ID]; stop != nil {
			stop()
		}
		ctx, cancel := context.WithCancel(context.Background())
		s.running[r.ID], s.revs[r.ID] = cancel, r.Rev
		go s.work(ctx, r, dir)
	}
	for id, stop := range s.running {
		if !keep[id] {
			stop()
			delete(s.running, id)
			delete(s.revs, id)
		}
	}
}

func (s *syncer) work(ctx context.Context, r SyncRule, dir string) {
	defer lockEntry("sync-" + r.ID)() // the previous round must end first
	for ctx.Err() == nil {
		rep := s.round(ctx, r, dir)
		if ctx.Err() == nil {
			s.report(r, rep)
		}
		wait := s.every
		if rep.State == "error" {
			wait *= 2
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

func (s *syncer) call(ctx context.Context, method, what string, r SyncRule, q url.Values, body io.Reader, size int64) (*http.Response, error) {
	if q == nil {
		q = url.Values{}
	}
	q.Set("rule", r.ID)
	req, err := http.NewRequestWithContext(ctx, method, s.base+"/sync/"+what+"?"+q.Encode(), body)
	if err != nil {
		return nil, err
	}
	if size >= 0 {
		req.ContentLength = size
	}
	req.Header.Set("Authorization", "Bearer "+s.key)
	req.Header.Set("X-Orbita-Name", s.node.Name)
	req.Header.Set("X-Orbita-Session", s.node.Session)
	resp, err := streamClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		resp.Body.Close()
		if resp.StatusCode == http.StatusConflict {
			return nil, errSyncChanged
		}
		return nil, errors.New(strings.TrimSpace(string(msg)))
	}
	return resp, nil
}

func (s *syncer) report(r SyncRule, x syncReport) {
	x.Rev = r.Rev
	b, _ := json.Marshal(x)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if resp, err := s.call(ctx, "POST", "report", r, nil, bytes.NewReader(b), int64(len(b))); err == nil {
		resp.Body.Close()
	}
}

// syncMemo is what both sides were like after the last step of a file.
type syncMemo struct {
	Remote   string // ID of the stored file, "" when it is not there
	Size     int64
	Modified int64 // nanoseconds, of the local file
	Sum      string
	// Gone: deleted on one side while deletions are not carried over.
	Gone    string `json:",omitempty"`
	Session string `json:",omitempty"` // an upload to go on with
}

type localFile struct {
	size, mod int64
}

func (s *syncer) memoPath(r SyncRule) string {
	return filepath.Join(workDir("sync"), r.ID+".json")
}

func (s *syncer) loadMemo(r SyncRule) (map[string]syncMemo, bool) {
	var x struct {
		Pair  string
		Files map[string]syncMemo
	}
	b, err := os.ReadFile(s.memoPath(r))
	if err != nil || json.Unmarshal(b, &x) != nil || x.Pair != r.Dir+"\n"+r.Folder || x.Files == nil {
		return map[string]syncMemo{}, false
	}
	return x.Files, true
}

func (s *syncer) saveMemo(r SyncRule, files map[string]syncMemo) error {
	b, err := json.Marshal(map[string]any{"Pair": r.Dir + "\n" + r.Folder, "Files": files})
	if err != nil {
		return err
	}
	return atomicWrite(s.memoPath(r), b)
}

func scanLocal(dir string, exclude []string) (map[string]localFile, []string, error) {
	out := map[string]localFile{}
	var skipped []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err // an unreadable folder must not look like deleted files
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if excluded(rel, exclude) || d.IsDir() && excluded(rel+"/x", exclude) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		if clean, ok := cleanStorePath(rel); !ok || clean != rel {
			skipped = append(skipped, rel)
			return nil
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		out[rel] = localFile{info.Size(), info.ModTime().UnixNano()}
		return nil
	})
	return out, skipped, err
}

func fileSum(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), err
}

func (s *syncer) remoteSum(ctx context.Context, r SyncRule, f remoteFile) (string, error) {
	resp, err := s.call(ctx, "GET", "get", r, url.Values{"file": {f.ID}}, nil, 0)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	h := sha256.New()
	n, err := io.Copy(h, resp.Body)
	if err == nil && n != f.Size {
		err = io.ErrUnexpectedEOF
	}
	return hex.EncodeToString(h.Sum(nil)), err
}

// round compares both sides once and carries the changes over, or only tells
// what it would do until the rule is confirmed.
func (s *syncer) round(ctx context.Context, r SyncRule, dir string) (rep syncReport) {
	rep = syncReport{State: "ok", Counts: map[string]int{}}
	fail := func(err error) syncReport {
		rep.State, rep.Error = "error", clipName(err.Error(), 500)
		return rep
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return fail(errors.New("папка устройства недоступна"))
	}
	local, skipped, err := scanLocal(dir, r.Exclude)
	if err != nil {
		return fail(err)
	}
	list, err := allPages(func(after string) ([]remoteFile, error) {
		resp, err := s.call(ctx, "GET", "list", r, url.Values{"after": {after}, "limit": {fmt.Sprint(agentPage)}}, nil, 0)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		var out []remoteFile
		return out, json.NewDecoder(resp.Body).Decode(&out)
	})
	if err != nil {
		return fail(err)
	}
	remote := map[string]remoteFile{}
	folded := map[string]string{}
	for _, f := range list {
		if excluded(f.Path, r.Exclude) {
			continue
		}
		// Names that differ only in case would overwrite each other here.
		if other := folded[strings.ToLower(f.Path)]; other != "" && s.node.OS != "linux" && s.node.OS != "android" {
			rep.Items = append(rep.Items, syncItem{f.Path, "skip", f.Size, "отличается от «" + other + "» только регистром букв"})
			continue
		}
		folded[strings.ToLower(f.Path)] = f.Path
		remote[f.Path] = f
	}
	for _, p := range skipped {
		rep.Items = append(rep.Items, syncItem{p, "skip", 0, "недопустимое для хранилища имя"})
	}
	memo, known := s.loadMemo(r)
	if len(local) == 0 && len(memo) > 20 && len(remote) > 0 {
		return fail(errors.New("папка устройства пуста, хотя раньше в ней были файлы. Возможно, диск не подключён; синхронизация приостановлена"))
	}
	paths := map[string]bool{}
	for p := range local {
		paths[p] = true
	}
	for p := range remote {
		paths[p] = true
	}
	order := make([]string, 0, len(paths))
	for p := range paths {
		order = append(order, p)
	}
	sort.Strings(order)
	for p := range memo {
		if !paths[p] {
			delete(memo, p) // gone on both sides
		}
	}

	up, down := r.Way != "down", r.Way != "up"
	var plan []syncItem
	for _, p := range order {
		if ctx.Err() != nil {
			return rep
		}
		l, here := local[p]
		f, there := remote[p]
		m, seen := memo[p]
		changedL := here && (!seen || l.size != m.Size || l.mod != m.Modified)
		if changedL && seen && l.size == m.Size && m.Sum != "" {
			// Only touched, not changed?
			if sum, err := fileSum(filepath.Join(dir, filepath.FromSlash(p))); err == nil && sum == m.Sum {
				m.Modified, changedL = l.mod, false
				memo[p] = m
			}
		}
		changedR := there && (!seen || f.ID != m.Remote)
		do, note := "", ""
		switch {
		case here && there && !changedL && !changedR:
			do = "same"
		case here && there && seen && changedL && !changedR:
			if do = "upload"; !up {
				do, note = "conflict", "изменён на устройстве, а правило только загружает из хранилища"
			}
		case here && there && seen && !changedL && changedR:
			if do = "download"; !down {
				do, note = "conflict", "изменён в хранилище, а правило только отправляет туда"
			}
		case here && there:
			// Both changed, or the first meeting. Equal contents are no
			// conflict.
			do, note = "conflict", "изменён с обеих сторон"
			if !seen {
				note = "отличается на устройстве и в хранилище"
			}
			if l.size == f.Size {
				a, err := fileSum(filepath.Join(dir, filepath.FromSlash(p)))
				if err != nil {
					continue
				}
				b, err := s.remoteSum(ctx, r, f)
				if err != nil {
					return fail(err)
				}
				if a == b {
					memo[p] = syncMemo{Remote: f.ID, Size: l.size, Modified: l.mod, Sum: a}
					do, note = "same", ""
				}
			}
		case here && !there:
			switch {
			case !seen || m.Remote == "" && m.Gone == "" || changedL:
				if do = "upload"; !up {
					do = "local-only"
				}
			case m.Gone == "remote":
				do = "local-only"
			case r.Deletes && down:
				do = "delete-local"
			default: // deleted in the storage; the copy here stays
				m.Gone, m.Remote = "remote", ""
				memo[p] = m
				do = "local-only"
			}
		case there && !here:
			switch {
			case !seen || changedR:
				if do = "download"; !down {
					do = "remote-only"
				}
			case m.Gone == "local":
				do = "remote-only"
			case r.Deletes && up:
				do = "delete-remote"
			default:
				m.Gone = "local"
				memo[p] = m
				do = "remote-only"
			}
		}
		size := l.size
		if !here || do == "download" {
			size = f.Size
		}
		rep.Counts[do]++
		if do == "same" || do == "local-only" || do == "remote-only" {
			continue
		}
		plan = append(plan, syncItem{p, do, size, note})
		rep.Bytes += size
	}
	rep.Items = append(rep.Items, plan...)
	if len(rep.Items) > 500 {
		rep.Items = rep.Items[:500]
	}
	if !r.Confirmed {
		rep.State = "preview"
		return rep
	}
	// A sudden wave of deletions is more often an accident than a wish.
	gone := rep.Counts["delete-local"] + rep.Counts["delete-remote"]
	if known && gone > 10 && gone*2 > len(memo) && s.allowed(r) >= r.Allow {
		rep.State = "hold"
		rep.Error = fmt.Sprintf("Нужно удалить файлов: %d из %d. Подтвердите удаление", gone, len(memo))
		return rep
	}
	var broken error
	conflicts := 0
	for i, x := range plan {
		if ctx.Err() != nil {
			break
		}
		if i%20 == 19 {
			progress := rep
			progress.State, progress.Progress = "working", fmt.Sprintf("%d из %d", i, len(plan))
			progress.Items = nil
			s.report(r, progress)
		}
		var err error
		if x.Do == "conflict" && note(x.Note) {
			conflicts++
			continue // one-way rules never overwrite the other side
		}
		switch x.Do {
		case "upload":
			err = s.send(ctx, r, dir, x.Path, remote[x.Path].ID, memo)
		case "download":
			err = s.fetch(ctx, r, dir, remote[x.Path], local[x.Path], memo)
		case "conflict":
			conflicts++
			err = s.keepBoth(ctx, r, dir, remote[x.Path], local[x.Path], memo)
		case "delete-remote":
			var resp *http.Response
			if resp, err = s.call(ctx, "POST", "delete", r, url.Values{"file": {remote[x.Path].ID}}, nil, 0); err == nil {
				resp.Body.Close()
				delete(memo, x.Path)
			}
		case "delete-local":
			if err = s.discard(dir, x.Path, local[x.Path]); err == nil {
				delete(memo, x.Path)
			}
		}
		if errors.Is(err, errSyncChanged) || errors.Is(err, fs.ErrNotExist) {
			continue // the next round sees the new state
		}
		if err != nil && broken == nil {
			broken = fmt.Errorf("%s: %w", x.Path, err)
		}
		if err := s.saveMemo(r, memo); err != nil {
			return fail(err)
		}
	}
	if gone > 0 {
		s.setAllowed(r)
	}
	if err := s.saveMemo(r, memo); err != nil {
		return fail(err)
	}
	if broken != nil {
		return fail(broken)
	}
	return rep
}

// note tells the conflicts a one-way rule cannot settle.
func note(s string) bool { return strings.Contains(s, "а правило только") }

func (s *syncer) allowedPath(r SyncRule) string { return s.memoPath(r) + ".allow" }
func (s *syncer) allowed(r SyncRule) int {
	b, _ := os.ReadFile(s.allowedPath(r))
	n, _ := strconv.Atoi(string(b))
	return n
}
func (s *syncer) setAllowed(r SyncRule) {
	os.WriteFile(s.allowedPath(r), []byte(strconv.Itoa(r.Allow)), 0o600)
}

func (s *syncer) send(ctx context.Context, r SyncRule, dir, rel, base string, memo map[string]syncMemo) error {
	p := filepath.Join(dir, filepath.FromSlash(rel))
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return err
	}
	size := before.Size()
	// Main publishes the file only if it gets exactly these contents, and
	// goes on with an unfinished upload only if it was of the same ones.
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	q := url.Values{"path": {rel}, "base": {base}, "size": {strconv.FormatInt(size, 10)}, "sum": {sum}}
	var out StoredFile
	if size > syncSession {
		q.Set("start", "1")
		q.Set("resume", memo[rel].Session)
		resp, err := s.call(ctx, "POST", "put", r, q, nil, 0)
		if err != nil {
			return err
		}
		var ses struct {
			ID        string
			Committed int64
		}
		err = json.NewDecoder(resp.Body).Decode(&ses)
		resp.Body.Close()
		if err != nil {
			return err
		}
		m := memo[rel]
		m.Session = ses.ID
		memo[rel] = m
		if err := s.saveMemo(r, memo); err != nil {
			return err
		}
		if _, err := f.Seek(ses.Committed, io.SeekStart); err != nil {
			return err
		}
		q.Del("start")
		q.Set("session", ses.ID)
		q.Set("offset", strconv.FormatInt(ses.Committed, 10))
		size -= ses.Committed
	}
	resp, err := s.call(ctx, "POST", "put", r, q, io.LimitReader(f, size), size)
	if err != nil {
		return err
	}
	err = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if err != nil {
		return err
	}
	x := syncMemo{Remote: out.ID, Size: before.Size(), Modified: before.ModTime().UnixNano(), Sum: sum}
	if after, err := os.Stat(p); err != nil || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		x.Modified, x.Sum = 0, "" // written during the transfer: send it again
	}
	memo[rel] = x
	return nil
}

// fetch downloads next to the target and goes on with a partial download.
func (s *syncer) fetch(ctx context.Context, r SyncRule, dir string, f remoteFile, was localFile, memo map[string]syncMemo) error {
	dest := filepath.Join(dir, filepath.FromSlash(f.Path))
	if s.node.OS == "windows" && strings.ContainsAny(f.Path, `:*?"<>|`) {
		return errors.New("имя файла недопустимо в Windows")
	}
	// A folder that leads elsewhere must not take the file out of dir.
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if real, err := filepath.EvalSymlinks(filepath.Dir(dest)); err != nil {
		return err
	} else if root, err := filepath.EvalSymlinks(dir); err != nil || !under(filepath.ToSlash(real), filepath.ToSlash(root)) {
		return errors.New("папка назначения ведёт за пределы синхронизируемой")
	}
	part := dest + "." + clipName(f.ID, 12) + ".orbita-part"
	out, err := os.OpenFile(part, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer out.Close()
	h := sha256.New()
	have, err := io.Copy(h, out)
	if err != nil {
		return err
	}
	if have > 0 {
		// The bytes kept from the last time may be damaged: they stay only if
		// Main has the same ones.
		good := false
		if have <= f.Size {
			resp, err := s.call(ctx, "GET", "sum", r, url.Values{"file": {f.ID}, "size": {strconv.FormatInt(have, 10)}}, nil, 0)
			if err != nil {
				return err
			}
			var x struct{ Sum string }
			err = json.NewDecoder(resp.Body).Decode(&x)
			resp.Body.Close()
			if err != nil {
				return err
			}
			good = x.Sum == hex.EncodeToString(h.Sum(nil))
		}
		if !good {
			if err := out.Truncate(0); err != nil {
				return err
			}
			out.Seek(0, 0)
			h.Reset()
			have = 0
		}
	}
	if have < f.Size {
		if free, _ := freeDiskMiB(dir); int64(free) < (f.Size-have)>>20+256 {
			return errors.New("не хватает места на диске устройства")
		}
		req, err := http.NewRequestWithContext(ctx, "GET", s.base+"/sync/get?"+url.Values{"rule": {r.ID}, "file": {f.ID}}.Encode(), nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+s.key)
		req.Header.Set("X-Orbita-Name", s.node.Name)
		req.Header.Set("X-Orbita-Session", s.node.Session)
		if have > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
		}
		resp, err := streamClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 && resp.StatusCode != 206 {
			return fmt.Errorf("файл недоступен: %s", resp.Status)
		}
		if resp.StatusCode == 200 && have > 0 {
			out.Truncate(0)
			out.Seek(0, 0)
			h.Reset()
			have = 0
		}
		n, err := io.Copy(io.MultiWriter(out, h), resp.Body)
		if err != nil {
			return err
		}
		have += n
	}
	if have != f.Size {
		return io.ErrUnexpectedEOF
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	mod := time.Unix(f.Modified, 0)
	os.Chtimes(part, mod, mod)
	// The file here must still be what the comparison saw.
	now, err := os.Stat(dest)
	if err == nil && (now.Size() != was.size || now.ModTime().UnixNano() != was.mod) || err != nil && was != (localFile{}) {
		os.Remove(part)
		return errSyncChanged
	}
	if err := os.Rename(part, dest); err != nil {
		return err
	}
	info, err := os.Stat(dest)
	if err != nil {
		return err
	}
	memo[f.Path] = syncMemo{Remote: f.ID, Size: info.Size(), Modified: info.ModTime().UnixNano(), Sum: hex.EncodeToString(h.Sum(nil))}
	return nil
}

// keepBoth renames the local file and brings the stored one next to it; the
// renamed file goes up as a new one in the next round.
func (s *syncer) keepBoth(ctx context.Context, r SyncRule, dir string, f remoteFile, was localFile, memo map[string]syncMemo) error {
	if r.Way != "both" {
		return nil // reported, not touched
	}
	src := filepath.Join(dir, filepath.FromSlash(f.Path))
	ext := path.Ext(f.Path)
	stem := strings.TrimSuffix(f.Path, ext)
	name := ""
	for i := 1; ; i++ {
		name = fmt.Sprintf("%s (конфликт, %s, %s)%s", stem, s.node.Name, time.Now().Format("2006-01-02 15-04"), ext)
		if i > 1 {
			name = fmt.Sprintf("%s (конфликт %d, %s, %s)%s", stem, i, s.node.Name, time.Now().Format("2006-01-02 15-04"), ext)
		}
		if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(name))); errors.Is(err, fs.ErrNotExist) {
			break
		}
	}
	now, err := os.Stat(src)
	if err != nil || now.Size() != was.size || now.ModTime().UnixNano() != was.mod {
		return errSyncChanged
	}
	if err := os.Rename(src, filepath.Join(dir, filepath.FromSlash(name))); err != nil {
		return err
	}
	delete(memo, f.Path)
	return s.fetch(ctx, r, dir, f, localFile{}, memo)
}

// discard moves a file into the trash of the folder.
func (s *syncer) discard(dir, rel string, was localFile) error {
	src := filepath.Join(dir, filepath.FromSlash(rel))
	now, err := os.Stat(src)
	if err != nil {
		return err
	}
	if now.Size() != was.size || now.ModTime().UnixNano() != was.mod {
		return errSyncChanged
	}
	dest := filepath.Join(dir, syncTrash, time.Now().Format("2006-01-02 15-04-05"), filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	return os.Rename(src, dest)
}
