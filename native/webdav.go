package main

// WebDAV at /dav/: the storage as a network drive in Windows Explorer,
// macOS Finder, Linux file managers, rclone, WinSCP and Cyberduck. Sign in
// with any user name and the panel key as the password, or with an S3
// access key and its secret. Each account sees its own files.
//
// Explorer and Finder write a file in several steps: an empty PUT or a LOCK
// of a name that does not exist yet, then the contents, then the times. Each
// step must succeed, or the copy fails.

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const davPrefix = "/dav"

// davOwner checks Basic credentials; it returns the namespace owner ("" is
// the administrator). Called with q locked.
func (q *queue) davOwner(r *http.Request, admin string) (string, bool) {
	user, pass, ok := r.BasicAuth()
	if !ok || pass == "" || len(pass) > 256 {
		return "", false
	}
	if q.admits(pass, admin) {
		return "", true
	}
	for _, k := range q.S3Keys {
		if subtle.ConstantTimeCompare([]byte(k.ID), []byte(user)) == 1 && subtle.ConstantTimeCompare([]byte(k.Secret), []byte(pass)) == 1 {
			if k.Owner == "" {
				return "", true
			}
			t := q.tenant(k.Owner)
			return k.Owner, t != nil && !t.Suspended && t.can(accessStorage)
		}
	}
	if t, how := q.userBy(pass, admin, time.Now()); t != nil && how != byBareKey {
		return t.ID, !t.Suspended && t.can(accessStorage)
	}
	return "", false
}

type davEntry struct {
	name    string // full path; "" is the root
	folder  bool
	size    int64
	created int64
	file    StoredFile
}

// davStat finds a file or folder of owner. Called with q locked.
func (q *queue) davStat(owner, p string) (davEntry, bool) {
	if p == "" {
		return davEntry{folder: true, created: q.started.Unix()}, true
	}
	if i := q.liveFile(q.Files, owner, p); i >= 0 {
		f := q.Files[i]
		return davEntry{name: p, size: f.Size, created: f.modTime().Unix(), file: f}, true
	}
	e := davEntry{name: p, folder: true}
	found := false
	for _, d := range q.Folders {
		if d.Owner == owner && under(d.Path, p) {
			found = true
			if d.Path == p {
				e.created = d.Created
			}
		}
	}
	for _, f := range q.Files {
		if f.live() && f.Owner == owner && strings.HasPrefix(f.Name, p+"/") {
			found = true
			e.created = max(e.created, f.Created)
		}
	}
	return e, found
}

// davChildren lists a folder one level deep. Called with q locked.
func (q *queue) davChildren(owner, dir string) []davEntry {
	seen := map[string]bool{}
	var out []davEntry
	child := func(p string) (string, bool) {
		if dir != "" {
			if !strings.HasPrefix(p, dir+"/") {
				return "", false
			}
			p = p[len(dir)+1:]
		}
		first, rest, _ := strings.Cut(p, "/")
		return first, rest != ""
	}
	addFolder := func(name string, created int64) {
		full := strings.TrimPrefix(dir+"/"+name, "/")
		if !seen[full] {
			seen[full] = true
			out = append(out, davEntry{name: full, folder: true, created: created})
		}
	}
	for _, f := range q.Files {
		if !f.live() || f.Owner != owner {
			continue
		}
		if name, deeper := child(f.Name); name != "" {
			if deeper {
				addFolder(name, f.Created)
			} else {
				out = append(out, davEntry{name: f.Name, size: f.Size, created: f.modTime().Unix(), file: f})
			}
		}
	}
	for _, d := range q.Folders {
		if d.Owner == owner && d.Path != dir {
			if name, _ := child(d.Path); name != "" {
				addFolder(name, d.Created)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

func davHref(p string, folder bool) string {
	parts := strings.Split(p, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	h := davPrefix + "/" + strings.Join(parts, "/")
	if p == "" {
		h = davPrefix + "/"
	} else if folder {
		h += "/"
	}
	return h
}

// davPath turns a request path into a storage path.
func davPath(raw string) (string, bool) {
	p := strings.TrimPrefix(raw, davPrefix)
	return cleanStorePath(p)
}

func (q *queue) davAPI(w http.ResponseWriter, r *http.Request, admin string) {
	w.Header().Set("Cache-Control", "no-store")
	q.Lock()
	owner, ok := q.davOwner(r, admin)
	q.Unlock()
	if !ok {
		if _, _, sent := r.BasicAuth(); sent {
			q.deny(r)
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="Orbita", charset="UTF-8"`)
		http.Error(w, "Войдите: имя пользователя любое, пароль — ключ из панели", http.StatusUnauthorized)
		return
	}
	// Windows asks the root of the server before the folder it connects to.
	if r.URL.Path == "/" {
		davServerRoot(w, r)
		return
	}
	p, valid := davPath(r.URL.Path)
	if !valid {
		http.Error(w, "Некорректный путь", http.StatusBadRequest)
		return
	}
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Time{})
	rc.SetWriteDeadline(time.Time{})
	now := time.Now()
	// Changes respect the locks of others.
	switch r.Method {
	case "PUT", "DELETE", "MKCOL", "PROPPATCH", "MOVE", "COPY":
		paths := []string{p}
		if r.Method == "MOVE" || r.Method == "COPY" {
			if u, err := url.Parse(r.Header.Get("Destination")); err == nil {
				if d, ok := davPath(u.Path); ok {
					paths = append(paths, d)
				}
			}
			if r.Method == "COPY" {
				paths = paths[len(paths)-1:] // the source only gets read
			}
		}
		q.Lock()
		fixed := slices.ContainsFunc(paths, func(x string) bool { return q.readOnly(owner, x) })
		q.Unlock()
		if fixed {
			http.Error(w, string(errReadOnly), http.StatusForbidden)
			return
		}
		q.Lock()
		code := q.davGuard(r, owner, now, r.Method == "DELETE" || r.Method == "MOVE", paths...)
		q.Unlock()
		if code == http.StatusLocked {
			http.Error(w, "Файл редактирует другой пользователь", code)
			return
		}
		if code != 0 {
			http.Error(w, "Условие If не выполнено", code)
			return
		}
	}
	switch r.Method {
	case "OPTIONS":
		davOptions(w)
	case "PROPFIND":
		q.davPropfind(w, r, owner, p)
	case "PROPPATCH":
		q.davProppatch(w, r, owner, p)
	case "GET", "HEAD":
		q.Lock()
		e, exists := q.davStat(owner, p)
		var list []davEntry
		if e.folder {
			list = q.davChildren(owner, p)
		}
		q.Unlock()
		if !exists {
			http.NotFound(w, r)
			return
		}
		if e.folder {
			davListing(w, p, list)
			return
		}
		// Files open in the panel's origin: they must not run scripts there.
		w.Header().Set("Content-Security-Policy", "sandbox")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("ETag", s3ETag(e.file))
		rd := q.openFile(e.file)
		defer rd.Close()
		http.ServeContent(w, r, path.Base(p), time.Unix(e.created, 0), rd)
	case "PUT":
		q.davPut(w, r, owner, p, now)
	case "MKCOL":
		if r.ContentLength > 0 {
			http.Error(w, "Тело запроса не поддерживается", http.StatusUnsupportedMediaType)
			return
		}
		q.Lock()
		defer q.Unlock()
		if _, exists := q.davStat(owner, p); exists || p == "" {
			http.Error(w, "Уже существует", http.StatusMethodNotAllowed)
			return
		}
		if parent, exists := q.davStat(owner, parentOf(p)); !exists || !parent.folder {
			http.Error(w, "Нет родительской папки", http.StatusConflict)
			return
		}
		db := q.database
		db.Folders = append(slices.Clone(q.Folders), Folder{Path: p, Owner: owner, Created: now.Unix()})
		if err := q.save(db); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.WriteHeader(http.StatusCreated)
	case "DELETE":
		q.Lock()
		defer q.Unlock()
		e, exists := q.davStat(owner, p)
		if !exists || p == "" {
			http.NotFound(w, r)
			return
		}
		if q.holdsSource(owner, p) {
			a := fsRequest{Action: "delete", Folders: []string{p}}
			if !e.folder {
				a = fsRequest{Action: "delete", IDs: []string{e.file.ID}}
			}
			if _, err := q.fsAction(a, nil, now); err != nil {
				http.Error(w, err.Error(), http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		db := q.database
		q.davTrash(&db, owner, p, e.folder, now)
		if err := q.save(db); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		q.dropLocks(owner, p)
		w.WriteHeader(http.StatusNoContent)
	case "MOVE", "COPY":
		q.davRelocate(w, r, owner, p, r.Method == "COPY", now)
	case "LOCK":
		q.davLock(w, r, owner, p, now)
	case "UNLOCK":
		token := strings.Trim(r.Header.Get("Lock-Token"), "<> ")
		q.Lock()
		l := q.davLocks[token]
		if l != nil && l.covers(owner, p) {
			delete(q.davLocks, token)
		}
		q.Unlock()
		if l == nil || !l.covers(owner, p) {
			http.Error(w, "Такой блокировки нет", http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "Метод не поддерживается", http.StatusMethodNotAllowed)
	}
}

// davTrash moves a file or a folder's files to the trash and forgets the
// folder. Called with q locked.
func (q *queue) davTrash(db *database, owner, p string, folder bool, now time.Time) {
	inside := func(f StoredFile) bool {
		return f.live() && f.Owner == owner && (f.Name == p || folder && under(f.Name, p))
	}
	// Empty files, such as the placeholders clients create, have nothing to
	// restore.
	db.Files = slices.DeleteFunc(slices.Clone(db.Files), func(f StoredFile) bool { return inside(f) && f.Size == 0 })
	for k, f := range db.Files {
		if inside(f) {
			db.Files[k].Deleted = now.Unix()
		}
	}
	if folder {
		db.Folders = slices.DeleteFunc(slices.Clone(db.Folders), func(d Folder) bool { return d.Owner == owner && under(d.Path, p) })
	}
}

func (q *queue) davPropfind(w http.ResponseWriter, r *http.Request, owner, p string) {
	if body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20)); !validXML(body) {
		http.Error(w, "Некорректный XML", http.StatusBadRequest)
		return
	}
	now := time.Now()
	locks := map[string]string{}
	q.Lock()
	e, exists := q.davStat(owner, p)
	var list []davEntry
	if exists && e.folder && r.Header.Get("Depth") != "0" {
		list = q.davChildren(owner, p)
	}
	var used, free int64 = 0, -1
	if owner != "" {
		used = q.storageUsage(owner)
		free = max(0, q.storageLimit(owner))
	}
	if free < 0 || free >= 1<<61 {
		free, used = q.davSpace(owner)
	}
	if len(q.davLocks) > 0 {
		for _, x := range append([]davEntry{e}, list...) {
			for _, l := range q.locksOn(owner, x.name, false, now) {
				locks[x.name] += l.xml(now)
			}
		}
	}
	q.Unlock()
	if !exists {
		http.NotFound(w, r)
		return
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>` + "\n" + `<D:multistatus xmlns:D="DAV:">`)
	write := func(e davEntry) {
		name := path.Base(e.name)
		if e.name == "" {
			name = "Orbita"
		}
		mod := time.Unix(e.created, 0).UTC()
		b.WriteString("<D:response><D:href>" + html.EscapeString(davHref(e.name, e.folder)) + "</D:href><D:propstat><D:prop>")
		b.WriteString("<D:displayname>" + html.EscapeString(name) + "</D:displayname>")
		b.WriteString("<D:getlastmodified>" + mod.Format(http.TimeFormat) + "</D:getlastmodified>")
		b.WriteString("<D:creationdate>" + mod.Format(time.RFC3339) + "</D:creationdate>")
		if e.folder {
			b.WriteString("<D:resourcetype><D:collection/></D:resourcetype>")
			b.WriteString(fmt.Sprintf("<D:quota-used-bytes>%d</D:quota-used-bytes>", used))
			if free >= 0 {
				b.WriteString(fmt.Sprintf("<D:quota-available-bytes>%d</D:quota-available-bytes>", free))
			}
		} else {
			ct := mime.TypeByExtension(path.Ext(e.name))
			if ct == "" {
				ct = "application/octet-stream"
			}
			b.WriteString("<D:resourcetype/>")
			b.WriteString(fmt.Sprintf("<D:getcontentlength>%d</D:getcontentlength>", e.size))
			b.WriteString("<D:getcontenttype>" + html.EscapeString(ct) + "</D:getcontenttype>")
			b.WriteString("<D:getetag>" + html.EscapeString(s3ETag(e.file)) + "</D:getetag>")
		}
		b.WriteString(`<D:supportedlock><D:lockentry><D:lockscope><D:exclusive/></D:lockscope><D:locktype><D:write/></D:locktype></D:lockentry><D:lockentry><D:lockscope><D:shared/></D:lockscope><D:locktype><D:write/></D:locktype></D:lockentry></D:supportedlock>`)
		b.WriteString("<D:lockdiscovery>" + locks[e.name] + "</D:lockdiscovery>")
		b.WriteString("</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>")
	}
	write(e)
	for _, c := range list {
		write(c)
	}
	b.WriteString("</D:multistatus>")
	w.Header().Set("Content-Type", `application/xml; charset="utf-8"`)
	w.WriteHeader(207)
	io.WriteString(w, b.String())
}

func davOptions(w http.ResponseWriter) {
	w.Header().Set("DAV", "1, 2")
	w.Header().Set("MS-Author-Via", "DAV")
	w.Header().Set("Allow", "OPTIONS, GET, HEAD, PUT, DELETE, MKCOL, MOVE, COPY, PROPFIND, PROPPATCH, LOCK, UNLOCK")
}

// davServerRoot answers WebDAV requests for "/", which holds the panel: a
// folder with /dav/ in it.
func davServerRoot(w http.ResponseWriter, r *http.Request) {
	if r.Method == "OPTIONS" {
		davOptions(w)
		return
	}
	io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
	entry := func(href, name string) string {
		return "<D:response><D:href>" + href + "</D:href><D:propstat><D:prop><D:displayname>" + name +
			"</D:displayname><D:resourcetype><D:collection/></D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>"
	}
	out := entry("/", "Orbita")
	if r.Header.Get("Depth") != "0" {
		out += entry(davPrefix+"/", "dav")
	}
	w.Header().Set("Content-Type", `application/xml; charset="utf-8"`)
	w.WriteHeader(207)
	io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?>`+"\n"+`<D:multistatus xmlns:D="DAV:">`+out+"</D:multistatus>")
}

// isDAVRoot recognises WebDAV requests for the root of the server.
func isDAVRoot(r *http.Request) bool {
	return r.URL.Path == "/" && (r.Method == "OPTIONS" && r.Header.Get("Access-Control-Request-Method") == "" || r.Method == "PROPFIND")
}

// davSpace is the room on devices for one more file and what files take now,
// so a mounted drive shows its real size. Called with q locked.
func (q *queue) davSpace(owner string) (free, used int64) {
	best := map[string]int{}
	for session, p := range q.nodes {
		if p.Storage && !q.Paused[p.Name] && !q.Agents[p.Name].Drain && !q.resting(p.Name) && (owner == "" || q.Shared[p.Name]) {
			m := q.machineOf(p.Name)
			best[m] = max(best[m], q.storageFree(session))
		}
	}
	mib := 0
	for _, n := range best {
		mib += max(0, n)
	}
	copies := max(1, min(q.defaultCopies(), len(best)))
	return int64(mib/copies) << 20, q.storageUsage(owner)
}

// setModified keeps the time a client gives a file. Called with q locked.
func (q *queue) setModified(owner, p string, t time.Time) {
	i := q.liveFile(q.Files, owner, p)
	if i < 0 || t.Unix() <= 0 || q.Files[i].modTime().Unix() == t.Unix() {
		return
	}
	db := q.database
	db.Files = slices.Clone(q.Files)
	db.Files[i].Modified = t.Unix()
	if err := q.save(db); err != nil {
		log.Print(err)
	}
}

// davProppatch keeps the modification time Windows sets after a copy and
// accepts other property changes without keeping them.
func (q *queue) davProppatch(w http.ResponseWriter, r *http.Request, owner, p string) {
	q.Lock()
	e, exists := q.davStat(owner, p)
	q.Unlock()
	if !exists {
		http.NotFound(w, r)
		return
	}
	dec := xml.NewDecoder(io.LimitReader(r.Body, 1<<20))
	var props []string
	depth, inProp := 0, -1
	last, modified := "", ""
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if t.Name.Local == "prop" {
				inProp = depth
			} else if inProp > 0 && depth == inProp+1 {
				last = t.Name.Local
				props = append(props, fmt.Sprintf(`<x:%s xmlns:x="%s"/>`, t.Name.Local, html.EscapeString(t.Name.Space)))
			}
		case xml.CharData:
			if inProp > 0 && depth == inProp+1 && (last == "Win32LastModifiedTime" || last == "getlastmodified") {
				modified += string(t)
			}
		case xml.EndElement:
			if depth == inProp {
				inProp = -1
			}
			depth--
		}
	}
	if t, err := http.ParseTime(strings.TrimSpace(modified)); err == nil && !e.folder {
		q.Lock()
		q.setModified(owner, p, t)
		q.Unlock()
	}
	w.Header().Set("Content-Type", `application/xml; charset="utf-8"`)
	w.WriteHeader(207)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?>`+"\n"+`<D:multistatus xmlns:D="DAV:"><D:response><D:href>%s</D:href><D:propstat><D:prop>%s</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response></D:multistatus>`,
		html.EscapeString(davHref(p, e.folder)), strings.Join(props, ""))
}

// davLock takes or renews a lock. Locking a new name creates an empty file
// (RFC 4918, 7.3).
func (q *queue) davLock(w http.ResponseWriter, r *http.Request, owner, p string, now time.Time) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	var info struct {
		Shared *struct{} `xml:"lockscope>shared"`
		Owner  struct {
			Inner string `xml:",innerxml"`
			Href  string `xml:"href"`
		} `xml:"owner"`
	}
	if !validXML(body) {
		http.Error(w, "Некорректный XML", http.StatusBadRequest)
		return
	}
	xml.Unmarshal(body, &info)
	q.Lock()
	defer q.Unlock()
	var l *davLockInfo
	created := false
	if len(strings.TrimSpace(string(body))) == 0 && r.Header.Get("If") != "" {
		// A renewal names the lock in If.
		lists, _ := parseIf(r.Header.Get("If"))
		for _, x := range lists {
			for _, c := range x.conds {
				if c.token == "" {
					continue
				}
				if old := q.davLocks[c.token]; old != nil && old.covers(owner, p) && now.Before(old.until) {
					l = old
				} else if old == nil && l == nil && strings.HasPrefix(c.token, "opaquelocktoken:") && !strings.ContainsAny(c.token, "<>&") && now.Sub(q.started) < davLockTime {
					l = &davLockInfo{owner: owner, path: p, token: c.token} // forgotten by a restart
				}
			}
		}
		if l == nil {
			http.Error(w, "Блокировка не найдена", http.StatusPreconditionFailed)
			return
		}
	} else {
		deep := r.Header.Get("Depth") != "0"
		for _, x := range q.locksOn(owner, p, deep, now) {
			if !x.shared || info.Shared == nil {
				http.Error(w, "Файл уже редактируют", http.StatusLocked)
				return
			}
		}
		l = &davLockInfo{owner: owner, path: p, token: "opaquelocktoken:" + newUUID(), deep: deep, shared: info.Shared != nil}
		if info.Owner.Href != "" {
			l.who = "<D:owner><D:href>" + xmlText(info.Owner.Href) + "</D:href></D:owner>"
		} else if t := strings.TrimSpace(info.Owner.Inner); t != "" && !strings.ContainsAny(t, "<>") {
			l.who = "<D:owner>" + t + "</D:owner>"
		}
		if _, exists := q.davStat(owner, p); !exists {
			if q.readOnly(owner, p) {
				http.Error(w, string(errReadOnly), http.StatusForbidden)
				return
			}
			if parent, ok := q.davStat(owner, parentOf(p)); !ok || !parent.folder {
				http.Error(w, "Нет родительской папки", http.StatusConflict)
				return
			}
			db := q.database
			if _, bucket := q.bucketAt(owner, p); bucket {
				db.newFile = nil // the object appears with its contents
			} else {
				q.commitFile(&db, StoredFile{ID: rand.Text(), Name: p, Owner: owner, Replicas: q.folderReplicas(owner, p), Created: now.Unix(), Encrypted: true})
			}
			if err := q.save(db); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			created = true
		}
	}
	l.until = now.Add(davTimeout(r.Header.Get("Timeout")))
	if q.davLocks == nil {
		q.davLocks = map[string]*davLockInfo{}
	}
	if len(q.davLocks) > 10000 {
		http.Error(w, "Слишком много блокировок", http.StatusInsufficientStorage)
		return
	}
	q.davLocks[l.token] = l
	w.Header().Set("Lock-Token", "<"+l.token+">")
	w.Header().Set("Content-Type", `application/xml; charset="utf-8"`)
	if created {
		w.WriteHeader(http.StatusCreated)
	}
	io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?>`+"\n"+`<D:prop xmlns:D="DAV:"><D:lockdiscovery>`+l.xml(now)+`</D:lockdiscovery></D:prop>`)
}

func (q *queue) davPut(w http.ResponseWriter, r *http.Request, owner, p string, now time.Time) {
	if r.Header.Get("Content-Range") != "" {
		http.Error(w, "Запись части файла не поддерживается", http.StatusBadRequest)
		return
	}
	if p == "" || strings.HasSuffix(r.URL.Path, "/") {
		http.Error(w, "Нельзя записать в папку", http.StatusMethodNotAllowed)
		return
	}
	q.Lock()
	if e, exists := q.davStat(owner, p); exists && e.folder {
		q.Unlock()
		http.Error(w, "Это папка", http.StatusMethodNotAllowed)
		return
	}
	_, existed := q.davStat(owner, p)
	limit := q.storageLimit(owner)
	f := StoredFile{ID: rand.Text(), Name: p, Owner: owner, Replicas: q.folderReplicas(owner, p), Created: now.Unix(), exact: true}
	if t, err := strconv.ParseInt(r.Header.Get("X-OC-Mtime"), 10, 64); err == nil && t > 0 {
		f.Modified = t
		w.Header().Set("X-OC-Mtime", "accepted")
	}
	q.Unlock()
	if limit <= 0 || r.ContentLength > limit {
		http.Error(w, "Превышен лимит хранилища учётной записи", http.StatusInsufficientStorage)
		return
	}
	size := r.ContentLength
	if n, err := strconv.ParseInt(r.Header.Get("X-Expected-Entity-Length"), 10, 64); err == nil && size < 0 {
		size = n // Finder streams without a length
	}
	out, err := q.upload(r.Context(), r.Body, f, chunkSize(size, 0), limit)
	if err != nil {
		code := 500
		if isBad(err) {
			code = http.StatusInsufficientStorage
		}
		http.Error(w, err.Error(), code)
		return
	}
	q.kickStorage()
	w.Header().Set("ETag", s3ETag(out))
	if existed {
		w.WriteHeader(http.StatusNoContent)
	} else {
		w.WriteHeader(http.StatusCreated)
	}
}

// davRelocate moves or copies a file or folder to the Destination path.
func (q *queue) davRelocate(w http.ResponseWriter, r *http.Request, owner, src string, copying bool, now time.Time) {
	u, err := url.Parse(r.Header.Get("Destination"))
	if err != nil || src == "" {
		http.Error(w, "Укажите Destination", http.StatusBadRequest)
		return
	}
	dst, ok := davPath(u.Path)
	if !ok || dst == "" || !strings.HasPrefix(u.Path, davPrefix+"/") {
		http.Error(w, "Некорректный Destination", http.StatusBadGateway)
		return
	}
	q.Lock()
	defer q.Unlock()
	e, exists := q.davStat(owner, src)
	if !exists {
		http.NotFound(w, r)
		return
	}
	if dst == src || e.folder && under(dst, src) {
		http.Error(w, "Нельзя переместить в себя", http.StatusForbidden)
		return
	}
	if parent, ok := q.davStat(owner, parentOf(dst)); !ok || !parent.folder {
		http.Error(w, "Нет родительской папки", http.StatusConflict)
		return
	}
	_, taken := q.davStat(owner, dst)
	if taken && r.Header.Get("Overwrite") == "F" {
		http.Error(w, "Назначение занято", http.StatusPreconditionFailed)
		return
	}
	if q.holdsSource(owner, src) || q.holdsSource(owner, dst) {
		if err := q.davTransfer(owner, src, dst, e, copying, now); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		w.WriteHeader(map[bool]int{true: http.StatusNoContent, false: http.StatusCreated}[taken])
		return
	}
	db := q.database
	if taken {
		q.davTrash(&db, owner, dst, true, now)
	}
	db.Files = slices.Clone(db.Files)
	db.Folders = slices.Clone(db.Folders)
	rename := func(name string) string { return dst + strings.TrimPrefix(name, src) }
	for k, f := range slices.Clone(db.Files) {
		if !f.live() || f.Owner != owner || !(f.Name == src || e.folder && strings.HasPrefix(f.Name, src+"/")) {
			continue
		}
		if copying {
			c := f
			c.ID, c.Name, c.Created = rand.Text(), rename(f.Name), now.Unix()
			c.Chunks, c.Sizes = slices.Clone(f.Chunks), slices.Clone(f.Sizes)
			db.Files = append(db.Files, c)
		} else {
			moveFile(db.Files, k, rename(f.Name))
		}
	}
	if e.folder {
		for k, d := range slices.Clone(db.Folders) {
			if d.Owner == owner && under(d.Path, src) {
				if copying {
					d.Path = rename(d.Path)
					db.Folders = append(db.Folders, d)
				} else {
					db.Folders[k].Path = rename(d.Path)
				}
			}
		}
		if !slices.ContainsFunc(db.Folders, func(d Folder) bool { return d.Owner == owner && d.Path == dst }) {
			db.Folders = append(db.Folders, Folder{Path: dst, Owner: owner, Created: now.Unix()})
		}
	}
	if err := q.save(db); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	if !copying {
		q.dropLocks(owner, src)
	}
	if taken {
		w.WriteHeader(http.StatusNoContent)
	} else {
		w.WriteHeader(http.StatusCreated)
	}
}

// davListing shows a folder in a browser.
func davListing(w http.ResponseWriter, p string, list []davEntry) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	title := "/" + p
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>%s</title><style>body{font:15px system-ui;margin:32px}a{display:block;padding:4px 0}</style><h1>%s</h1>`, html.EscapeString(title), html.EscapeString(title))
	if p != "" {
		fmt.Fprintf(w, `<a href="%s">..</a>`, html.EscapeString(davHref(parentOf(p), true)))
	}
	for _, e := range list {
		name := path.Base(e.name)
		if e.folder {
			name += "/"
		}
		fmt.Fprintf(w, `<a href="%s">%s</a>`, html.EscapeString(davHref(e.name, e.folder)), html.EscapeString(name))
	}
}

// newUUID makes a random UUID, the form lock tokens must have.
func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6], b[8] = b[6]&15|64, b[8]&63|128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// davTransfer moves or copies files out of or into the folder of a bucket.
// It is done in a moment, not at once. Called with q locked.
func (q *queue) davTransfer(owner, src, dst string, e davEntry, copying bool, now time.Time) error {
	if slices.ContainsFunc(q.S3Targets, func(t S3Target) bool {
		return t.Folder != "" && !copying && under(t.Folder, src) || t.Folder != "" && t.Folder == dst
	}) {
		return bad("Папку подключённого бакета переместить нельзя")
	}
	var list []transfer
	remote := false
	for _, f := range q.Files {
		if f.live() && f.Owner == owner && (f.Name == src || e.folder && strings.HasPrefix(f.Name, src+"/")) {
			list = append(list, transfer{f, dst + strings.TrimPrefix(f.Name, src)})
			remote = remote || f.Remote != nil
		}
	}
	if _, into := q.bucketAt(owner, dst); !into {
		if !copying {
			return bad("Файлы S3 в кластер копируются, а не перемещаются")
		}
		return q.takeIn(list, nil, now)
	}
	db := q.database
	if err := q.sendToBuckets(&db, list, !copying, now); err != nil {
		return err
	}
	if e.folder {
		db.Folders = slices.DeleteFunc(slices.Clone(db.Folders), func(f Folder) bool { return !copying && f.Owner == owner && under(f.Path, src) })
		db.Folders = append(db.Folders, Folder{Path: dst, Owner: owner, Created: now.Unix()})
	}
	q.kickStorage()
	return q.save(db)
}
