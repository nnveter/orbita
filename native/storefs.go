package main

// The storage as a file system: folders are path prefixes (an empty folder
// is kept explicitly), files move, get renamed and copied by changing
// metadata only, deleted files rest in a trash for a week, a new upload
// under the same name keeps the earlier version. Uploads may resume after
// a break from the last stored chunk.

import (
	"archive/zip"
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

func (f StoredFile) live() bool { return f.Deleted == 0 && f.Superseded == 0 }

// visible reports whether the viewer (nil: the administrator) may read the
// file. Called with q locked.
func (q *queue) visible(f StoredFile, owner *string) bool {
	return owner == nil || f.Owner == *owner || q.granted(f.Owner, f.Name, *owner, false)
}

// writable reports whether the viewer may change files of owner under p.
func (q *queue) writable(fileOwner, p string, owner *string) bool {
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
	if sameSlice(db.Files, q.Files) && q.liveFile(db.Files, f.Owner, f.Name) < 0 {
		db.newFile = &f
		return
	}
	db.Files = slices.Clone(db.Files)
	now := time.Now().Unix()
	if i := q.liveFile(db.Files, f.Owner, f.Name); i >= 0 {
		db.Files[i].Superseded = now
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
	q.removeFiles(&db, old)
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
	Target   *S3Target `json:",omitempty"` // an external bucket to save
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
		if !ok || p == "" || a.Replicas < 0 || a.Replicas > maxCopies {
			return nil, bad(fmt.Sprintf("Копий от 1 до %d; 0 — как у родительской папки", maxCopies))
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
				db.Files[i].Name = target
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
			for k := range slices.Clone(db.Files) {
				f := db.Files[k]
				if !f.live() || !under(f.Name, src) || !q.writable(f.Owner, f.Name, owner) {
					continue
				}
				name := to + strings.TrimPrefix(f.Name, src)
				if a.Action == "move" {
					db.Files[k].Name = name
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
			db.Files[i].Name = target
		} else if len(a.Folders) == 1 {
			src, ok := cleanStorePath(a.Folders[0])
			if !ok || src == "" {
				return nil, bad("Папка не найдена")
			}
			to := strings.TrimPrefix(parentOf(src)+"/"+name, "/")
			for k, f := range db.Files {
				if f.live() && under(f.Name, src) && q.writable(f.Owner, f.Name, owner) {
					db.Files[k].Name = to + strings.TrimPrefix(f.Name, src)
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
		if a.Action != "purge" && slices.ContainsFunc(q.Jobs, func(j Job) bool { return ids[j.Dataset] && j.State == "pending" }) {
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
			q.removeFiles(&db, func(f StoredFile) bool { return ids[f.ID] && f.Deleted > 0 })
		}
	case "empty-trash":
		q.removeFiles(&db, func(f StoredFile) bool { return f.Deleted > 0 && q.writable(f.Owner, f.Name, owner) })
	case "version-restore":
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
	q      *queue
	f      StoredFile
	pos    int64
	cur    io.ReadCloser
	curEnd int64
}

func (q *queue) openFile(f StoredFile) *fileReader { return &fileReader{q: q, f: f} }

func (r *fileReader) Read(b []byte) (int, error) {
	if r.pos >= r.f.Size {
		return 0, io.EOF
	}
	if r.cur == nil {
		var start int64
		for i, size := range r.f.Sizes {
			if r.pos < start+size {
				rd, _, err := r.q.openChunk(r.f, i, r.pos-start, size-(r.pos-start))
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
	rd := q.openFile(f)
	defer rd.Close()
	http.ServeContent(w, r, "", time.Unix(f.Created, 0), rd)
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
	name := path.Base(folder)
	if folder == "" {
		name = "storage"
	}
	http.NewResponseController(w).SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s.zip", urlPathEscape(name)))
	zw := zip.NewWriter(w)
	defer zw.Close()
	for _, f := range files {
		rel := strings.TrimPrefix(strings.TrimPrefix(f.Name, folder), "/")
		h := &zip.FileHeader{Name: rel, Method: zip.Store, Modified: time.Unix(f.Created, 0)}
		h.UncompressedSize64 = uint64(f.Size)
		out, err := zw.CreateHeader(h)
		if err != nil {
			return
		}
		rd := q.openFile(f)
		_, err = io.Copy(out, rd)
		rd.Close()
		if err != nil {
			return
		}
	}
}

// serveSelectionZip sends chosen files and folders as one archive; a folder
// keeps its name inside the archive.
func (q *queue) serveSelectionZip(w http.ResponseWriter, ids, folders []string, owner *string) {
	type entry struct {
		name string
		f    StoredFile
	}
	var files []entry
	seen := map[string]bool{}
	q.Lock()
	for _, id := range ids {
		if f := q.storedFile(id); f != nil && f.live() && q.visible(*f, owner) && !seen[f.ID] {
			seen[f.ID] = true
			files = append(files, entry{path.Base(f.Name), *f})
		}
	}
	for _, dir := range folders {
		dir, _ = cleanStorePath(dir)
		for _, f := range q.Files {
			if f.live() && under(f.Name, dir) && q.visible(f, owner) && !seen[f.ID] {
				seen[f.ID] = true
				files = append(files, entry{strings.TrimPrefix(strings.TrimPrefix(f.Name, parentOf(dir)), "/"), f})
			}
		}
	}
	q.Unlock()
	http.NewResponseController(w).SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename=orbita.zip")
	zw := zip.NewWriter(w)
	defer zw.Close()
	for _, e := range files {
		h := &zip.FileHeader{Name: e.name, Method: zip.Store, Modified: time.Unix(e.f.Created, 0)}
		h.UncompressedSize64 = uint64(e.f.Size)
		out, err := zw.CreateHeader(h)
		if err != nil {
			return
		}
		rd := q.openFile(e.f)
		_, err = io.Copy(out, rd)
		rd.Close()
		if err != nil {
			return
		}
	}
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
