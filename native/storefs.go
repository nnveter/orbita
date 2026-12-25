package main

// The storage as a file system: folders are path prefixes (an empty folder
// is kept explicitly), files move, get renamed and copied by changing
// metadata only, deleted files rest in a trash for a week, a new upload
// under the same name keeps the earlier version. Uploads may resume after
// a break from the last stored chunk.

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	trashKeep   = 7 * 24 * time.Hour
	maxVersions = 10
	sessionKeep = 24 * time.Hour
)

// Folder is an explicit folder: an empty one, or one with settings.
type Folder struct {
	Path, Owner string
	// Replicas is the number of copies for files uploaded into the folder
	// and its subfolders; 0 inherits.
	Replicas int `json:",omitempty"`
	Created  int64
}

// UploadSession is an upload that can resume from its last chunk.
type UploadSession struct {
	ID, Name, Owner string
	Size            int64
	Replicas        int
	Chunks          []string
	Sizes           []int64
	Created         int64
	// Sum is the SHA-256 of the whole file as its sender announced it, Hash
	// the state of the running hash after the stored chunks. A session goes
	// on only with the same Sum, and the file appears only if it matches.
	Sum  string `json:",omitempty"`
	Hash []byte `json:",omitempty"`
	// An upload into a bucket keeps the parts there (s3bucket.go).
	S3Target, S3Key, S3Upload string   `json:",omitempty"`
	S3Tags                    []string `json:",omitempty"`
	S3Name                    string   `json:",omitempty"` // when the name asked for was taken
}

// resumable: the stored chunks belong to these contents.
func (s UploadSession) resumable(sum string) bool {
	return sum != "" && s.Sum == sum && (len(s.Chunks) == 0 || len(s.Hash) > 0)
}

func (s UploadSession) committed() int64 {
	var n int64
	for _, x := range s.Sizes {
		n += x
	}
	return n
}

// cleanStorePath normalises a path of a file or folder: no leading or
// trailing slash, no empty, "." or ".." parts.
func cleanStorePath(p string) (string, bool) {
	p = strings.Trim(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/"), "/")
	if p == "" {
		return "", true
	}
	if len(p) > 500 {
		return "", false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." || strings.TrimSpace(part) != part || strings.ContainsAny(part, "\x00\n\r") || len(part) > 200 {
			return "", false
		}
	}
	return p, true
}

func parentOf(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i]
	}
	return ""
}

func under(p, folder string) bool {
	return folder == "" || p == folder || strings.HasPrefix(p, folder+"/")
}

// modTime is when the contents changed, as the client that stored them says.
func (f StoredFile) modTime() time.Time {
	if f.Modified > 0 {
		return time.Unix(f.Modified, 0)
	}
	return time.Unix(f.Created, 0)
}

func (f StoredFile) live() bool { return f.Deleted == 0 && f.Superseded == 0 }

// visible reports whether the viewer (nil: the administrator) may read the
// file. Called with q locked.
func (q *queue) visible(f StoredFile, owner *string) bool {
	return owner == nil || f.Owner == *owner || q.granted(f.Owner, f.Name, *owner, false)
}

// writable reports whether the viewer may change files of owner under p.
func (q *queue) writable(fileOwner, p string, owner *string) bool {
	return !q.readOnly(fileOwner, p) && q.manages(fileOwner, p, owner)
}

// manages also covers folders that are only read.
func (q *queue) manages(fileOwner, p string, owner *string) bool {
	return owner == nil || fileOwner == *owner || q.granted(fileOwner, p, *owner, true)
}

// liveFile finds the current file at a path of an owner. Called with q locked.
func (q *queue) liveFile(files []StoredFile, owner, name string) int {
	if q.catalog != nil && sameSlice(files, q.Files) {
		if i, ok := q.catalog.live[filePath{owner, name}]; ok {
			return i
		}
		return -1
	}
	return slices.IndexFunc(files, func(f StoredFile) bool { return f.live() && f.Owner == owner && f.Name == name })
}

// folderReplicas is the copies a new file under p gets. Called with q locked.
func (q *queue) folderReplicas(owner, p string) int {
	for dir := parentOf(p); ; dir = parentOf(dir) {
		for _, f := range q.Folders {
			if f.Owner == owner && f.Path == dir && f.Replicas > 0 {
				return f.Replicas
			}
		}
		if dir == "" {
			return q.defaultCopies()
		}
	}
}

// commitFile adds a stored file; a live file with the same path becomes an
// earlier version. Called with q locked.
func (q *queue) commitFile(db *database, f StoredFile) {
	if f.trial {
		// Noted in the same save as the file itself: rules never see it unmarked.
		f.trial = false
		ids := []string{f.ID}
		for _, id := range db.TrialFiles {
			if q.storedFile(id) != nil {
				ids = append(ids, id)
			}
		}
		db.TrialFiles = ids
	}
	if sameSlice(db.Files, q.Files) && q.liveFile(db.Files, f.Owner, f.Name) < 0 {
		db.newFile = &f
		return
	}
	db.Files = slices.Clone(db.Files)
	now := time.Now().Unix()
	if i := q.liveFile(db.Files, f.Owner, f.Name); i >= 0 {
		if db.Files[i].Size == 0 {
			// Network drives create an empty file and then write it: an
			// empty file is not worth a version.
			db.Files = slices.Delete(db.Files, i, i+1)
		} else {
			db.Files[i].Superseded = now
		}
	}
	db.Files = append(db.Files, f)
	// Keep at most maxVersions earlier versions.
	var old []int
	for i, x := range db.Files {
		if x.Superseded > 0 && x.Owner == f.Owner && x.Name == f.Name {
			old = append(old, i)
		}
	}
	if keep := q.maxVersions(); len(old) > keep {
		sort.Slice(old, func(a, b int) bool { return db.Files[old[a]].Superseded < db.Files[old[b]].Superseded })
		drop := map[string]bool{}
		for _, i := range old[:len(old)-keep] {
			drop[db.Files[i].ID] = true
		}
		q.removeFiles(db, func(x StoredFile) bool { return drop[x.ID] })
	}
}

// removeFiles deletes files for good; chunks nothing else uses are freed at
// once. Called with q locked.
func (q *queue) removeFiles(db *database, gone func(StoredFile) bool) int {
	var chunks []string
	n := 0
	db.Files = slices.DeleteFunc(slices.Clone(db.Files), func(f StoredFile) bool {
		if gone(f) {
			chunks = append(chunks, f.Chunks...)
			n++
			return true
		}
		return false
	})
	if len(chunks) == 0 {
		return n
	}
	used := map[string]bool{}
	for _, f := range db.Files {
		for _, c := range f.Chunks {
			used[c] = true
		}
	}
	for _, c := range chunks {
		if b, ok := db.Blobs[c]; ok && !used[c] {
			b.Freed = true
			db.stageBlob(c, &b)
		}
	}
	return n
}

// purgeFiles deletes files for good together with their earlier versions,
// unless another file of that name is left: nothing would show them.
func (q *queue) purgeFiles(db *database, gone func(StoredFile) bool) int {
	names, left := map[filePath]bool{}, map[filePath]bool{}
	for _, f := range db.Files {
		switch k := (filePath{f.Owner, f.Name}); {
		case gone(f):
			names[k] = true
		case f.Superseded == 0:
			left[k] = true
		}
	}
	return q.removeFiles(db, func(f StoredFile) bool {
		k := filePath{f.Owner, f.Name}
		return gone(f) || f.Superseded > 0 && names[k] && !left[k]
	})
}

// fixStorePath turns any text into a path the file manager can open: names
// of tasks become folders, and those may hold "//", dots or spaces.
func fixStorePath(p string) string {
	var parts []string
	for _, part := range strings.Split(strings.ReplaceAll(p, "\\", "/"), "/") {
		part = strings.TrimSpace(strings.Map(func(r rune) rune {
			if r < 32 || r == 127 {
				return -1
			}
			return r
		}, part))
		if part == "" || part == "." || part == ".." {
			continue
		}
		for len(part) > 200 {
			part = strings.TrimSpace(strings.ToValidUTF8(part[:200], ""))
		}
		parts = append(parts, part)
	}
	// Too long: the last parts tell the most, the first ones group files.
	for len(strings.Join(parts, "/")) > 500 && len(parts) > 1 {
		parts = slices.Delete(parts, len(parts)/2, len(parts)/2+1)
	}
	if len(parts) == 0 {
		return "file"
	}
	return strings.Join(parts, "/")
}

// repairNames gives a proper path to files that earlier versions stored
// under one the file manager could not open. Called when the queue opens.
func (q *queue) repairNames() error {
	broken := func(p string) bool { c, ok := cleanStorePath(p); return !ok || c != p || p == "" }
	if !slices.ContainsFunc(q.Files, func(f StoredFile) bool { return broken(f.Name) }) &&
		!slices.ContainsFunc(q.Folders, func(f Folder) bool { return broken(f.Path) }) {
		return nil
	}
	db := q.database
	db.Files, db.Folders = slices.Clone(q.Files), slices.Clone(q.Folders)
	names := newNames(db.Files)
	for i, f := range db.Files {
		if broken(f.Name) {
			db.Files[i].Name = names.take(f.Owner, fixStorePath(f.Name))
		}
	}
	for i, f := range db.Folders {
		if broken(f.Path) {
			db.Folders[i].Path = fixStorePath(f.Path)
		}
	}
	return q.save(db)
}

// pathSet finds free names without scanning all files for each one.
type pathSet map[filePath]bool

func newNames(files []StoredFile) pathSet {
	s := pathSet{}
	for _, f := range files {
		if f.live() {
			s[filePath{f.Owner, f.Name}] = true
		}
	}
	return s
}

func (s pathSet) take(owner, p string) string {
	ext := path.Ext(p)
	stem, name := strings.TrimSuffix(p, ext), p
	for i := 2; s[filePath{owner, name}]; i++ {
		name = fmt.Sprintf("%s (%d)%s", stem, i, ext)
	}
	s[filePath{owner, name}] = true
	return name
}

// expireStorage empties the trash after a week and drops stale upload
// sessions. Called with q locked.
func (q *queue) expireStorage(now time.Time) {
	old := func(f StoredFile) bool { return f.Deleted > 0 && now.Sub(time.Unix(f.Deleted, 0)) > q.trashKeep() }
	stale := func(s UploadSession) bool { return now.Sub(time.Unix(s.Created, 0)) > sessionKeep }
	staleS3 := func(u S3Upload) bool { return now.Sub(time.Unix(u.Created, 0)) > s3UploadAge }
	if (q.catalog.oldestTrash == 0 || now.Sub(time.Unix(q.catalog.oldestTrash, 0)) <= q.trashKeep()) && !slices.ContainsFunc(q.Uploads, stale) && !slices.ContainsFunc(q.S3Uploads, staleS3) {
		return
	}
	db := q.database
	q.purgeFiles(&db, old)
	db.Uploads = slices.DeleteFunc(slices.Clone(q.Uploads), stale)
	db.S3Uploads = slices.DeleteFunc(slices.Clone(q.S3Uploads), staleS3)
	q.save(db)
}

// fsRequest is a file system action from the panel or the CLI.
type fsRequest struct {
	Action   string
	ID       string   // one file (older clients)
	IDs      []string // files
	Folders  []string // folder paths
	Path, To string
	Name     string
	Replicas int
	Size     int64
	Folder   string
	Offset   int64
	sum      string       // SHA-256 of the file, from a device that syncs
	Target   *S3Target    `json:",omitempty"` // an external bucket to save
	List     *listRequest `json:",omitempty"` // a page of files
}

// moveFile gives the file i a new path; its earlier versions follow.
func moveFile(files []StoredFile, i int, name string) {
	owner, old := files[i].Owner, files[i].Name
	files[i].Name = name
	for k := range files {
		if files[k].Superseded > 0 && files[k].Owner == owner && files[k].Name == old {
			files[k].Name = name
		}
	}
}

func uniqueName(files []StoredFile, owner, p string) string {
	taken := func(x string) bool {
		return slices.ContainsFunc(files, func(f StoredFile) bool { return f.live() && f.Owner == owner && f.Name == x })
	}
	if !taken(p) {
		return p
	}
	ext := path.Ext(p)
	stem := strings.TrimSuffix(p, ext)
	for i := 2; ; i++ {
		if c := fmt.Sprintf("%s (%d)%s", stem, i, ext); !taken(c) {
			return c
		}
	}
}

// fsAction changes the file tree. owner is the viewer (nil: administrator).
// Called with q locked.
func (q *queue) fsAction(a fsRequest, owner *string, now time.Time) (any, error) {
	db := q.database
	db.Files = slices.Clone(q.Files)
	db.Folders = slices.Clone(q.Folders)
	me := ""
	if owner != nil {
		me = *owner
	}
	find := func(id string) (int, error) {
		i := slices.IndexFunc(db.Files, func(f StoredFile) bool { return f.ID == id })
		if i < 0 || !q.writable(db.Files[i].Owner, db.Files[i].Name, owner) {
			return -1, bad("Файл не найден")
		}
		return i, nil
	}
	dest, ok := cleanStorePath(a.To)
	if !ok {
		return nil, bad("Некорректный путь папки")
	}
	if out, done, err := q.sourceAction(a, dest, owner, me, now); done || err != nil {
		return out, err
	}
	switch a.Action {
	case "mkdir":
		p, ok := cleanStorePath(a.Path)
		if !ok || p == "" {
			return nil, bad("Укажите имя папки без символов / в начале и конце, без .. и пустых частей")
		}
		if !q.writable(me, p, owner) {
			return nil, bad("Нет доступа к папке")
		}
		if !slices.ContainsFunc(db.Folders, func(f Folder) bool { return f.Owner == me && f.Path == p }) {
			db.Folders = append(db.Folders, Folder{Path: p, Owner: me, Created: now.Unix()})
		}
	case "folder-settings":
		p, ok := cleanStorePath(a.Path)
		if !ok || p == "" || a.Replicas < 0 || a.Replicas > maxCount {
			return nil, bad("Копий — от 1; 0 — как у родительской папки")
		}
		i := slices.IndexFunc(db.Folders, func(f Folder) bool { return f.Owner == me && f.Path == p })
		if i < 0 {
			db.Folders = append(db.Folders, Folder{Path: p, Owner: me, Created: now.Unix()})
			i = len(db.Folders) - 1
		}
		db.Folders[i].Replicas = a.Replicas
		// Files already there follow the new setting.
		if a.Replicas > 0 {
			for k := range db.Files {
				if db.Files[k].Owner == me && under(db.Files[k].Name, p) {
					db.Files[k].Replicas = a.Replicas
				}
			}
		}
	case "move", "copy":
		if !q.writable(me, dest, owner) {
			return nil, bad("Нет доступа к папке назначения")
		}
		for _, id := range a.IDs {
			i, err := find(id)
			if err != nil {
				return nil, err
			}
			target := uniqueName(db.Files, db.Files[i].Owner, strings.TrimPrefix(dest+"/"+path.Base(db.Files[i].Name), "/"))
			if a.Action == "move" {
				moveFile(db.Files, i, target)
			} else {
				c := db.Files[i]
				c.ID, c.Name, c.Created = rand.Text(), target, now.Unix()
				c.Chunks, c.Sizes = slices.Clone(c.Chunks), slices.Clone(c.Sizes)
				db.Files = append(db.Files, c)
			}
		}
		for _, folder := range a.Folders {
			src, ok := cleanStorePath(folder)
			if !ok || src == "" || under(dest, src) {
				return nil, bad("Папку нельзя переместить в неё саму")
			}
			to := strings.TrimPrefix(dest+"/"+path.Base(src), "/")
			if to == src && a.Action == "move" {
				continue
			}
			names := newNames(db.Files)
			for k := range slices.Clone(db.Files) {
				f := db.Files[k]
				if !f.live() || !under(f.Name, src) || !q.writable(f.Owner, f.Name, owner) {
					continue
				}
				// A file already there keeps its name; two files under one
				// name would hide each other.
				name := names.take(f.Owner, to+strings.TrimPrefix(f.Name, src))
				if a.Action == "move" {
					moveFile(db.Files, k, name)
				} else {
					c := f
					c.ID, c.Name, c.Created = rand.Text(), name, now.Unix()
					db.Files = append(db.Files, c)
				}
			}
			for k := range slices.Clone(db.Folders) {
				f := db.Folders[k]
				if f.Owner == me && under(f.Path, src) {
					if a.Action == "move" {
						db.Folders[k].Path = to + strings.TrimPrefix(f.Path, src)
					} else {
						f.Path = to + strings.TrimPrefix(f.Path, src)
						db.Folders = append(db.Folders, f)
					}
				}
			}
		}
	case "rename":
		name := strings.TrimSpace(a.Name)
		if name == "" || strings.ContainsAny(name, "/\\\x00\n\r") || len(name) > 200 {
			return nil, bad("Имя до 200 символов без косой черты")
		}
		if len(a.IDs) == 1 {
			i, err := find(a.IDs[0])
			if err != nil {
				return nil, err
			}
			target := strings.TrimPrefix(parentOf(db.Files[i].Name)+"/"+name, "/")
			if q.liveFile(db.Files, db.Files[i].Owner, target) >= 0 {
				return nil, bad("Файл с таким именем уже есть")
			}
			moveFile(db.Files, i, target)
		} else if len(a.Folders) == 1 {
			src, ok := cleanStorePath(a.Folders[0])
			if !ok || src == "" {
				return nil, bad("Папка не найдена")
			}
			to := strings.TrimPrefix(parentOf(src)+"/"+name, "/")
			if to == src {
				break
			}
			names := newNames(db.Files)
			for k, f := range db.Files {
				if f.live() && under(f.Name, src) && q.writable(f.Owner, f.Name, owner) {
					moveFile(db.Files, k, names.take(f.Owner, to+strings.TrimPrefix(f.Name, src)))
				}
			}
			for k, f := range db.Folders {
				if f.Owner == me && under(f.Path, src) {
					db.Folders[k].Path = to + strings.TrimPrefix(f.Path, src)
				}
			}
		}
	case "delete", "restore", "purge":
		ids := map[string]bool{}
		for _, id := range a.IDs {
			if _, err := find(id); err != nil {
				return nil, err
			}
			ids[id] = true
		}
		for _, folder := range a.Folders {
			src, ok := cleanStorePath(folder)
			if !ok || src == "" {
				continue
			}
			for _, f := range db.Files {
				if under(f.Name, src) && q.writable(f.Owner, f.Name, owner) && (f.live() || a.Action != "delete" && f.Deleted > 0) {
					ids[f.ID] = true
				}
			}
			if a.Action != "restore" {
				db.Folders = slices.DeleteFunc(db.Folders, func(x Folder) bool { return x.Owner == me && under(x.Path, src) })
			}
		}
		if a.Action != "purge" && slices.ContainsFunc(q.Jobs, func(j Job) bool {
			return j.State == "pending" && (ids[j.Dataset] || slices.ContainsFunc(j.Attach, func(a Attachment) bool { return ids[a.File] }))
		}) {
			return nil, bad("Файл используется выполняющейся задачей")
		}
		switch a.Action {
		case "delete":
			for k := range db.Files {
				if ids[db.Files[k].ID] && db.Files[k].live() {
					db.Files[k].Deleted = now.Unix()
				}
			}
		case "restore":
			for k := range db.Files {
				f := db.Files[k]
				if ids[f.ID] && f.Deleted > 0 {
					db.Files[k].Deleted = 0
					if q.liveFile(db.Files, f.Owner, f.Name) != k && q.liveFile(db.Files, f.Owner, f.Name) >= 0 {
						db.Files[k].Name = uniqueName(db.Files, f.Owner, f.Name)
					}
				}
			}
		case "purge":
			q.purgeFiles(&db, func(f StoredFile) bool { return ids[f.ID] && f.Deleted > 0 })
		}
	case "empty-trash":
		q.purgeFiles(&db, func(f StoredFile) bool { return f.Deleted > 0 && q.writable(f.Owner, f.Name, owner) })
	case "version-delete":
		// Earlier versions leave for good, one by one or all at once.
		ids := map[string]bool{}
		for _, id := range a.IDs {
			if _, err := find(id); err != nil {
				return nil, err
			}
			ids[id] = true
		}
		q.removeFiles(&db, func(f StoredFile) bool {
			return f.Superseded > 0 && (ids[f.ID] || len(ids) == 0 && a.Name == "all" && q.writable(f.Owner, f.Name, owner))
		})
	case "version-restore":
		if len(a.IDs) == 0 {
			return nil, bad("Версия не найдена")
		}
		i, err := find(a.IDs[0])
		if err != nil || db.Files[i].Superseded == 0 {
			return nil, bad("Версия не найдена")
		}
		v := db.Files[i]
		if cur := q.liveFile(db.Files, v.Owner, v.Name); cur >= 0 {
			db.Files[cur].Superseded = now.Unix()
		}
		db.Files[i].Superseded = 0
	default:
		return nil, bad("Неизвестное действие")
	}
	return true, q.save(db)
}

/* Reading a file at any offset: downloads with ranges, previews, WebDAV */

// fileReader reads a stored file across its chunks and can seek.
type fileReader struct {
	open   func(int, int64, int64) (io.ReadCloser, int64, error)
	f      StoredFile
	pos    int64
	cur    io.ReadCloser
	curEnd int64
}

func (q *queue) openFile(f StoredFile) *fileReader {
	if f.Remote != nil {
		f.Sizes = []int64{f.Size}
		return &fileReader{f: f, open: func(_ int, offset, length int64) (io.ReadCloser, int64, error) {
			rd, err := q.openRemote(f, offset, length)
			return rd, length, err
		}}
	}
	return &fileReader{f: f, open: func(i int, offset, length int64) (io.ReadCloser, int64, error) {
		return q.openChunk(f, i, offset, length)
	}}
}

func (r *fileReader) Read(b []byte) (int, error) {
	if r.pos >= r.f.Size {
		return 0, io.EOF
	}
	if r.cur == nil {
		var start int64
		for i, size := range r.f.Sizes {
			if r.pos < start+size {
				rd, _, err := r.open(i, r.pos-start, size-(r.pos-start))
				if err != nil {
					return 0, err
				}
				r.cur, r.curEnd = rd, start+size
				break
			}
			start += size
		}
		if r.cur == nil {
			return 0, io.EOF
		}
	}
	n, err := r.cur.Read(b)
	r.pos += int64(n)
	if err == io.EOF || r.pos >= r.curEnd {
		r.cur.Close()
		r.cur = nil
		if err == io.EOF && n > 0 {
			err = nil
		}
		if err == io.EOF && r.pos < r.f.Size {
			return n, io.ErrUnexpectedEOF
		}
	}
	return n, err
}

func (r *fileReader) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += r.pos
	case io.SeekEnd:
		offset += r.f.Size
	}
	if offset < 0 {
		return 0, errors.New("отрицательное смещение")
	}
	if offset != r.pos && r.cur != nil {
		r.cur.Close()
		r.cur = nil
	}
	r.pos = offset
	return offset, nil
}

func (r *fileReader) Close() error {
	if r.cur != nil {
		return r.cur.Close()
	}
	return nil
}

// openChunk reads part of chunk i of a file, decrypting it if needed.
func (q *queue) openChunk(f StoredFile, i int, offset, length int64) (io.ReadCloser, int64, error) {
	rd, n, err := q.openBlob(f.Chunks[i], "", offset, length)
	if err != nil {
		return rd, n, err
	}
	// Whether a chunk is encrypted is its own: older files may mix.
	return q.decryptor(f.Chunks[i], rd, offset), n, nil
}

// serveStored answers a download with ranges; inline shows the file in the
// browser (images, video, text).
func (q *queue) serveStored(w http.ResponseWriter, r *http.Request, f StoredFile, inline bool) {
	q.Lock()
	_, missing := q.awayOf(f, q.reachable)
	q.Unlock()
	// A range may lie in the parts at hand; a whole file would break off.
	if missing && r.Header.Get("Range") == "" {
		w.Header().Set("Retry-After", "60")
		http.Error(w, fileAway, http.StatusServiceUnavailable)
		return
	}
	serveStoredReader(w, r, f, inline, q.openFile(f))
}

func serveStoredReader(w http.ResponseWriter, r *http.Request, f StoredFile, inline bool, rd *fileReader) {
	http.NewResponseController(w).SetWriteDeadline(time.Time{})
	kind := mime.TypeByExtension(path.Ext(f.Name))
	if kind == "" || !inline {
		kind = "application/octet-stream"
	}
	if strings.HasPrefix(kind, "text/") && !strings.Contains(kind, "charset") {
		kind += "; charset=utf-8"
	}
	w.Header().Set("Content-Type", kind)
	disposition := "attachment"
	if inline {
		disposition = "inline"
		w.Header().Set("Content-Security-Policy", "sandbox")
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("%s; filename*=UTF-8''%s", disposition, urlPathEscape(path.Base(f.Name))))
	defer rd.Close()
	http.ServeContent(w, r, "", f.modTime(), rd)
}

// serveFolderZip streams the files of a folder as a zip archive without
// compression, so it starts at once and needs no space on Main.
func (q *queue) serveFolderZip(w http.ResponseWriter, folder string, owner *string) {
	q.Lock()
	var files []StoredFile
	for _, f := range q.Files {
		if f.live() && under(f.Name, folder) && q.visible(f, owner) {
			files = append(files, f)
		}
	}
	q.Unlock()
	http.NewResponseController(w).SetWriteDeadline(time.Time{})
	zipHeaders(w, folder)
	entries := make([]zipEntry, len(files))
	for i, f := range files {
		entries[i] = zipEntry{strings.TrimPrefix(strings.TrimPrefix(f.Name, folder), "/"), f}
	}
	q.writeZip(w, entries)
}

// serveSelectionZip sends chosen files and folders as one archive; a folder
// keeps its name inside the archive.
func (q *queue) serveSelectionZip(w http.ResponseWriter, ids, folders []string, owner *string) {
	var files []zipEntry
	seen := map[string]bool{}
	q.Lock()
	for _, id := range ids {
		if f := q.storedFile(id); f != nil && f.live() && q.visible(*f, owner) && !seen[f.ID] {
			seen[f.ID] = true
			files = append(files, zipEntry{path.Base(f.Name), *f})
		}
	}
	for _, dir := range folders {
		dir, _ = cleanStorePath(dir)
		for _, f := range q.Files {
			if f.live() && under(f.Name, dir) && q.visible(f, owner) && !seen[f.ID] {
				seen[f.ID] = true
				files = append(files, zipEntry{strings.TrimPrefix(strings.TrimPrefix(f.Name, parentOf(dir)), "/"), f})
			}
		}
	}
	q.Unlock()
	http.NewResponseController(w).SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename=orbita.zip")
	q.writeZip(w, files)
}

// previewText returns up to 64 KiB of a file from offset.
func (q *queue) previewText(f StoredFile, offset int64) (string, bool, error) {
	rd := q.openFile(f)
	defer rd.Close()
	rd.Seek(offset, io.SeekStart)
	b, err := io.ReadAll(io.LimitReader(rd, 64<<10))
	if err != nil {
		return "", false, err
	}
	return strings.ToValidUTF8(string(b), "�"), looksBinary(b), nil
}
