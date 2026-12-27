package main

// Life cycle of files: rules move, archive or delete old files of a folder.
// Whatever tasks, chains or rules still need stays; every step is logged, and
// deleted files rest in the trash like any others.

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"log"
	"path"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxLifeFiles = 2000 // of one pass
)

type LifeRule struct {
	ID, Name, Owner string
	Folder          string
	Exts            []string `json:",omitempty"`
	// Match is a part of the name.
	Match string `json:",omitempty"`
	Days  int
	// Do: move, archive or delete; To is a folder for the first two.
	Do string
	To string `json:",omitempty"`
	// KeepResults leaves files that finished tasks list as their results.
	KeepResults bool `json:",omitempty"`
	Disabled    bool `json:",omitempty"`
	// Confirmed: someone has seen what the rule would do.
	Confirmed bool `json:",omitempty"`
	Created   int64
	Last      int64     `json:",omitempty"`
	Log       []lifeLog `json:",omitempty"`
}

type lifeLog struct {
	At      int64
	Do      string
	Files   int
	Bytes   int64
	Skipped int      `json:",omitempty"`
	Names   []string `json:",omitempty"` // the first of them
	Archive string   `json:",omitempty"`
	Error   string   `json:",omitempty"`
}

// lifeItem is a file a rule would take, or why it would not.
type lifeItem struct {
	ID, Name string
	Size     int64
	Age      int    // days
	Keep     string `json:",omitempty"`
}

// filesInUse are files something still refers to, with the reason. Called
// with q locked.
func (q *queue) filesInUse(results bool) map[string]string {
	out := map[string]string{}
	add := func(ref, owner, why string) {
		if ref == "" || hasPlaceholder(ref) {
			return
		}
		files, err := q.datasetFiles(q.fileRef(ref, owner), owner)
		if err != nil {
			return
		}
		for _, f := range files {
			if out[f.ID] == "" {
				out[f.ID] = why
			}
		}
	}
	patterns := map[string]bool{}
	for _, s := range q.Schedules {
		for _, id := range s.jobs() {
			patterns[id] = true
		}
	}
	for i := range q.Jobs {
		j := &q.Jobs[i]
		if j.Checkpoint != nil {
			out[j.Checkpoint.File] = "контрольная точка"
		}
		if results {
			for _, o := range j.Outputs {
				if out[o.File] == "" {
					out[o.File] = "результат задачи «" + jobTitle(*j) + "»"
				}
			}
		}
		if j.State != "pending" && !patterns[j.ID] && !patterns[j.Parent] {
			continue
		}
		for _, a := range j.Attach {
			out[a.File] = "входные данные задачи «" + jobTitle(*j) + "»"
		}
		if j.Dataset != "" && j.Parent == "" {
			add(j.Dataset, j.Owner, "входные данные задачи «"+jobTitle(*j)+"»")
		}
		for _, m := range j.Mounts {
			add("folder:"+m.Folder, j.Owner, "папка подключена к задаче «"+jobTitle(*j)+"»")
		}
	}
	for _, c := range q.Chains {
		if c.State != "running" {
			continue
		}
		for _, s := range c.Stages {
			for _, f := range s.Files {
				out[f.File] = "файл выполняющейся цепочки «" + c.Name + "»"
			}
		}
		for _, v := range c.Params {
			if s, ok := v.(string); ok && (strings.HasPrefix(s, "folder:") || q.storedFile(s) != nil) {
				add(s, c.Owner, "входные данные цепочки «"+c.Name+"»")
			}
		}
	}
	launches := func(l *Launch, owner, why string) {
		if l == nil {
			return
		}
		for _, v := range l.Params {
			if s, ok := v.(string); ok && s != "" && (strings.HasPrefix(s, "folder:") || q.storedFile(s) != nil) {
				add(s, owner, why)
			}
		}
	}
	for i := range q.Rules {
		launches(&q.Rules[i].Launch, q.Rules[i].Owner, "используется правилом «"+q.Rules[i].Name+"»")
	}
	for _, s := range q.Schedules {
		launches(s.Launch, s.Owner, "используется расписанием")
	}
	return out
}

// lifePlan lists what a rule would do now. Called with q locked.
func (q *queue) lifePlan(r LifeRule, now time.Time) []lifeItem {
	used := q.filesInUse(r.KeepResults)
	to, _ := cleanStorePath(r.To)
	var out []lifeItem
	for i := range q.Files {
		f := &q.Files[i]
		if !f.live() || f.Remote != nil || f.Owner != r.Owner || !under(f.Name, r.Folder) || !matchExt(f.Name, r.Exts) || r.Match != "" && !strings.Contains(strings.ToLower(path.Base(f.Name)), strings.ToLower(r.Match)) {
			continue
		}
		if r.Do != "delete" && to != "" && to != r.Folder && under(f.Name, to) {
			continue // where the rule itself puts files
		}
		if inOwnFolder(f.Name, checkpointFolder) && !inOwnFolder(r.Folder, checkpointFolder) {
			continue
		}
		// A copied file keeps the date of its contents, so the later of the
		// two dates counts: a file just stored is not old.
		age := int(now.Sub(time.Unix(max(f.Created, min(f.Modified, now.Unix())), 0)).Hours() / 24)
		if age < r.Days {
			continue
		}
		out = append(out, lifeItem{f.ID, f.Name, f.Size, age, used[f.ID]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// runLife applies the rules once an hour. It takes the lock itself.
func (q *queue) runLife(now time.Time) {
	q.Lock()
	var due []LifeRule
	for _, r := range q.LifeRules {
		if !r.Disabled && r.Confirmed && now.Unix()-r.Last >= 3600 {
			due = append(due, r)
		}
	}
	q.Unlock()
	for _, r := range due {
		if _, err := q.applyLife(r.ID, now); err != nil {
			log.Printf("life cycle rule %s: %v", r.ID, err)
		}
	}
}

func (q *queue) applyLife(id string, now time.Time) (lifeLog, error) {
	q.lifeMu.Lock()
	defer q.lifeMu.Unlock()
	q.Lock()
	i := slices.IndexFunc(q.LifeRules, func(r LifeRule) bool { return r.ID == id })
	if i < 0 {
		q.Unlock()
		return lifeLog{}, bad("Правило не найдено")
	}
	r := q.LifeRules[i]
	plan := q.lifePlan(r, now)
	q.Unlock()
	entry := lifeLog{At: now.Unix(), Do: r.Do}
	var list []lifeItem
	for _, x := range plan {
		if x.Keep != "" {
			entry.Skipped++
		} else if len(list) < maxLifeFiles {
			list = append(list, x)
		}
	}
	var err error
	if len(list) > 0 {
		if r.Do == "archive" {
			list, entry.Archive, err = q.archiveFiles(r, list, now)
		}
		if err == nil {
			err = q.lifeApplyLocked(r, list, now)
		}
		if err == nil {
			for _, x := range list {
				entry.Files++
				entry.Bytes += x.Size
				if len(entry.Names) < 20 {
					entry.Names = append(entry.Names, x.Name)
				}
			}
		}
	}
	if err != nil {
		entry.Error = clipName(err.Error(), 500)
	}
	q.Lock()
	defer q.Unlock()
	db := q.database
	db.LifeRules = slices.Clone(q.LifeRules)
	for i := range db.LifeRules {
		if x := &db.LifeRules[i]; x.ID == id {
			x.Last = now.Unix()
			if entry.Files > 0 || entry.Error != "" {
				x.Log = append(slices.Clone(x.Log), entry)
				if n := len(x.Log); n > 50 {
					x.Log = x.Log[n-50:]
				}
			}
		}
	}
	if e := q.save(db); err == nil {
		err = e
	}
	q.kickStorage()
	return entry, err
}

// lifeApplyLocked moves or deletes files that are still what the plan saw.
func (q *queue) lifeApplyLocked(r LifeRule, list []lifeItem, now time.Time) error {
	q.Lock()
	defer q.Unlock()
	used := q.filesInUse(r.KeepResults)
	db := q.database
	db.Files = slices.Clone(q.Files)
	names := newNames(db.Files)
	want := map[string]bool{}
	for _, x := range list {
		if used[x.ID] == "" { // a task may have started meanwhile
			want[x.ID] = true
		}
	}
	for i := range db.Files {
		f := &db.Files[i]
		if !want[f.ID] || !f.live() {
			continue
		}
		if r.Do == "move" {
			rel := strings.TrimPrefix(strings.TrimPrefix(f.Name, r.Folder), "/")
			moveFile(db.Files, i, names.take(f.Owner, strings.TrimPrefix(r.To+"/"+rel, "/")))
		} else {
			f.Deleted = now.Unix()
		}
	}
	return q.save(db)
}

// archiveFiles packs files into one zip and checks that it can be read back
// before the originals go.
func (q *queue) archiveFiles(r LifeRule, list []lifeItem, now time.Time) ([]lifeItem, string, error) {
	total := int64(0)
	for i, x := range list {
		if total += x.Size; total > bytesOf(limits().ArchiveMiB) {
			list = list[:i]
			break
		}
	}
	if len(list) == 0 {
		return nil, "", tooLarge("Файл для архива", limits().ArchiveMiB)
	}
	q.Lock()
	var files []StoredFile
	for _, x := range list {
		if f := q.storedFile(x.ID); f != nil && f.live() {
			files = append(files, *f)
		}
	}
	name := uniqueName(q.Files, r.Owner, strings.TrimPrefix(r.To+"/"+strings.ReplaceAll(clipName(r.Name, 60), "/", "-")+" "+now.Format("2006-01-02")+".zip", "/"))
	copies, limit := q.folderReplicas(r.Owner, name), q.storageLimit(r.Owner)
	q.Unlock()
	pr, pw := io.Pipe()
	go func() {
		z := zip.NewWriter(pw)
		err := func() error {
			for _, f := range files {
				rel := strings.TrimPrefix(strings.TrimPrefix(f.Name, r.Folder), "/")
				w, err := z.CreateHeader(&zip.FileHeader{Name: rel, Method: zip.Deflate, Modified: f.modTime()})
				if err != nil {
					return err
				}
				rd := q.openFile(f)
				n, err := io.Copy(w, rd)
				rd.Close()
				if err == nil && n != f.Size {
					err = fmt.Errorf("файл %s прочитан не целиком", f.Name)
				}
				if err != nil {
					return err
				}
			}
			return z.Close()
		}()
		pw.CloseWithError(err)
	}()
	out, err := q.upload(context.Background(), pr, StoredFile{ID: randomID(), Name: name, Owner: r.Owner, Replicas: copies, Created: now.Unix()}, 0, limit)
	if err != nil {
		pr.CloseWithError(err)
		return nil, "", err
	}
	rd := q.openFile(out)
	defer rd.Close()
	z, err := zip.NewReader(&readerAt{rd}, out.Size)
	if err != nil || len(z.File) != len(files) {
		return nil, "", fmt.Errorf("архив не читается, исходные файлы оставлены: %v", err)
	}
	for _, e := range z.File {
		in, err := e.Open()
		if err == nil {
			_, err = io.Copy(io.Discard, in) // checks the sums
			in.Close()
		}
		if err != nil {
			return nil, "", fmt.Errorf("архив повреждён, исходные файлы оставлены: %w", err)
		}
	}
	return list, name, nil
}

// readerAt lets the zip reader jump in a stored file; one reader at a time.
type readerAt struct{ r *fileReader }

func (r *readerAt) ReadAt(b []byte, off int64) (int, error) {
	if _, err := r.r.Seek(off, io.SeekStart); err != nil {
		return 0, err
	}
	return io.ReadFull(r.r, b)
}

// lifeAction changes rules, previews and runs them. It takes the lock itself.
func (q *queue) lifeAction(action, id string, in *LifeRule, t *Tenant, now time.Time) (any, error) {
	owner := ""
	if t != nil {
		if owner = t.ID; !t.can(accessStorage) {
			return nil, errNoPerm
		}
	}
	q.Lock()
	at := slices.IndexFunc(q.LifeRules, func(r LifeRule) bool { return r.ID == id && (t == nil || r.Owner == owner) })
	if id != "" && at < 0 {
		q.Unlock()
		return nil, bad("Правило не найдено")
	}
	if action == "life-run" {
		r := q.LifeRules[max(0, at)]
		q.Unlock()
		if at < 0 {
			return nil, bad("Правило не найдено")
		}
		if !r.Confirmed {
			return nil, bad("Сначала просмотрите, какие файлы затронет правило, и подтвердите его")
		}
		return q.applyLife(id, now)
	}
	defer q.Unlock()
	db := q.database
	db.LifeRules = slices.Clone(q.LifeRules)
	switch action {
	case "life":
		out := []LifeRule{}
		for _, r := range q.LifeRules {
			if t == nil || r.Owner == owner {
				out = append(out, r)
			}
		}
		return out, nil
	case "life-save", "life-preview":
		if in == nil {
			return nil, bad("Укажите правило")
		}
		r := *in
		r.ID, r.Owner, r.Created, r.Last, r.Log = rand.Text(), owner, now.Unix(), 0, nil
		if at >= 0 {
			old := db.LifeRules[at]
			r.ID, r.Owner, r.Created, r.Last, r.Log = old.ID, old.Owner, old.Created, old.Last, old.Log
		}
		if err := r.check(); err != nil {
			return nil, err
		}
		if r.Do != "delete" && q.readOnly(owner, strings.Trim(r.To, "/")) || q.readOnly(owner, strings.Trim(r.Folder, "/")) {
			return nil, errReadOnly
		}
		plan := q.lifePlan(r, now)
		if action == "life-preview" {
			var bytes int64
			kept := 0
			for _, x := range plan {
				if x.Keep != "" {
					kept++
				} else {
					bytes += x.Size
				}
			}
			items := plan
			if items == nil {
				items = []lifeItem{}
			}
			return map[string]any{"Items": items[:min(len(items), 500)], "Files": len(plan) - kept, "Kept": kept, "Bytes": bytes}, nil
		}
		if at >= 0 {
			db.LifeRules[at] = r
		} else {
			db.LifeRules = append(db.LifeRules, r)
		}
		return map[string]string{"ID": r.ID}, q.save(db)
	case "life-on", "life-off":
		if at < 0 {
			return nil, bad("Правило не найдено")
		}
		db.LifeRules[at].Disabled = action == "life-off"
		return true, q.save(db)
	case "life-delete":
		if at < 0 {
			return nil, bad("Правило не найдено")
		}
		db.LifeRules = slices.Delete(db.LifeRules, at, at+1)
		return true, q.save(db)
	}
	return nil, bad("Неизвестное действие")
}

func (r *LifeRule) check() error {
	var ok bool
	if r.Name = strings.TrimSpace(r.Name); r.Name == "" || utf8.RuneCountInString(r.Name) > 100 {
		return badAt("Name", "Название правила — до 100 символов")
	}
	if r.Folder, ok = cleanStorePath(strings.TrimPrefix(r.Folder, "folder:")); !ok {
		return badAt("Folder", "Некорректная папка")
	}
	if r.To, ok = cleanStorePath(strings.TrimPrefix(r.To, "folder:")); !ok {
		return badAt("To", "Некорректная папка назначения")
	}
	switch r.Do {
	case "move", "archive":
		if r.To == "" {
			return badAt("To", "Укажите папку назначения")
		}
		if r.Do == "move" && under(r.To, r.Folder) && r.Folder == r.To {
			return badAt("To", "Папка назначения совпадает с исходной")
		}
	case "delete":
		if r.Folder == "" && len(r.Exts) == 0 && r.Match == "" {
			return badAt("Folder", "Удаление всего хранилища по возрасту запрещено: укажите папку, расширение или часть имени")
		}
	default:
		return badAt("Do", "Действие — move, archive или delete")
	}
	if r.Days < 0 || r.Days > 36500 || r.Do == "delete" && r.Days < 1 {
		return badAt("Days", "Возраст — от 1 дня")
	}
	if len(r.Exts) > 30 || len(r.Match) > 200 {
		return badAt("Exts", "Расширений — до 30")
	}
	return nil
}
