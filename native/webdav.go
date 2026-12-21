package main

// WebDAV at /dav/: the storage as a network drive in Windows Explorer,
// macOS Finder, Linux file managers, rclone, WinSCP and Cyberduck. Sign in
// with any user name and the panel key as the password, or with an S3
// access key and its secret. Each account sees its own files.

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"slices"
	"sort"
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
	if subtle.ConstantTimeCompare([]byte(pass), []byte(admin)) == 1 {
		return "", true
	}
	for _, k := range q.S3Keys {
		if subtle.ConstantTimeCompare([]byte(k.ID), []byte(user)) == 1 && subtle.ConstantTimeCompare([]byte(k.Secret), []byte(pass)) == 1 {
			if k.Owner == "" {
				return "", true
			}
			t := q.tenant(k.Owner)
			return k.Owner, t != nil && !t.Suspended && t.can(accessCompute)
		}
	}
	h := digest([]byte(pass))
	for _, t := range q.Tenants {
		if subtle.ConstantTimeCompare([]byte(t.Key), []byte(h)) == 1 {
			return t.ID, !t.Suspended && t.can(accessCompute)
		}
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
		return davEntry{folder: true, created: time.Now().Unix()}, true
	}
	if i := q.liveFile(q.Files, owner, p); i >= 0 {
		f := q.Files[i]
		return davEntry{name: p, size: f.Size, created: f.Created, file: f}, true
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
				out = append(out, davEntry{name: f.Name, size: f.Size, created: f.Created, file: f})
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
	p, valid := davPath(r.URL.Path)
	if !valid {
		http.Error(w, "Некорректный путь", http.StatusBadRequest)
		return
	}
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Time{})
	rc.SetWriteDeadline(time.Time{})
	now := time.Now()
	switch r.Method {
	case "OPTIONS":
		w.Header().Set("DAV", "1, 2")
		w.Header().Set("MS-Author-Via", "DAV")
		w.Header().Set("Allow", "OPTIONS, GET, HEAD, PUT, DELETE, MKCOL, MOVE, COPY, PROPFIND, PROPPATCH, LOCK, UNLOCK")
	case "PROPFIND":
		q.davPropfind(w, r, owner, p)
	case "PROPPATCH":
		q.Lock()
		_, exists := q.davStat(owner, p)
		q.Unlock()
		if !exists {
			http.NotFound(w, r)
			return
		}
		davProppatch(w, r, p)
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
		w.Header().Set("ETag", s3ETag(e.file))
		rd := q.openFile(e.file)
		defer rd.Close()
		http.ServeContent(w, r, path.Base(p), time.Unix(e.created, 0), rd)
	case "PUT":
		q.davPut(w, r, owner, p, now)
	case "MKCOL":
		q.Lock()
		defer q.Unlock()
		if _, exists := q.davStat(owner, p); exists || p == "" {
			http.Error(w, "Уже существует", http.StatusMethodNotAllowed)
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
		db := q.database
		q.davTrash(&db, owner, p, e.folder, now)
		if err := q.save(db); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case "MOVE", "COPY":
		q.davRelocate(w, r, owner, p, r.Method == "COPY", now)
	case "LOCK":
		davLock(w, r, p)
	case "UNLOCK":
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "Метод не поддерживается", http.StatusMethodNotAllowed)
	}
}

// davTrash moves a file or a folder's files to the trash and forgets the
// folder. Called with q locked.
func (q *queue) davTrash(db *database, owner, p string, folder bool, now time.Time) {
	db.Files = slices.Clone(db.Files)
	for k, f := range db.Files {
		if f.live() && f.Owner == owner && (f.Name == p || folder && under(f.Name, p)) {
			db.Files[k].Deleted = now.Unix()
		}
	}
	if folder {
		db.Folders = slices.DeleteFunc(slices.Clone(db.Folders), func(d Folder) bool { return d.Owner == owner && under(d.Path, p) })
	}
}

func (q *queue) davPropfind(w http.ResponseWriter, r *http.Request, owner, p string) {
	io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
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
		if free >= 1<<61 {
			free = -1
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
		b.WriteString(`<D:supportedlock><D:lockentry><D:lockscope><D:exclusive/></D:lockscope><D:locktype><D:write/></D:locktype></D:lockentry></D:supportedlock>`)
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

// davProppatch accepts property changes (Windows sets file times) without
// keeping them: the storage keeps its own times.
func davProppatch(w http.ResponseWriter, r *http.Request, p string) {
	dec := xml.NewDecoder(io.LimitReader(r.Body, 1<<20))
	var props []string
	depth, inProp := 0, -1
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
				props = append(props, fmt.Sprintf(`<x:%s xmlns:x="%s"/>`, t.Name.Local, html.EscapeString(t.Name.Space)))
			}
		case xml.EndElement:
			if depth == inProp {
				inProp = -1
			}
			depth--
		}
	}
	w.Header().Set("Content-Type", `application/xml; charset="utf-8"`)
	w.WriteHeader(207)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?>`+"\n"+`<D:multistatus xmlns:D="DAV:"><D:response><D:href>%s</D:href><D:propstat><D:prop>%s</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response></D:multistatus>`,
		html.EscapeString(davHref(p, false)), strings.Join(props, ""))
}

// davLock grants a lock without enforcing it: clients that insist on
// locking before writing can write; the last write wins, older contents
// stay as versions.
func davLock(w http.ResponseWriter, r *http.Request, p string) {
	io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
	token := "opaquelocktoken:" + strings.ToLower(rand.Text())
	if t := r.Header.Get("If"); t != "" && r.ContentLength == 0 {
		// A refresh: keep the token the client has.
		if i, j := strings.Index(t, "<"), strings.Index(t, ">"); i >= 0 && j > i {
			token = t[i+1 : j]
		}
	}
	w.Header().Set("Lock-Token", "<"+token+">")
	w.Header().Set("Content-Type", `application/xml; charset="utf-8"`)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?>`+"\n"+`<D:prop xmlns:D="DAV:"><D:lockdiscovery><D:activelock><D:locktype><D:write/></D:locktype><D:lockscope><D:exclusive/></D:lockscope><D:depth>0</D:depth><D:timeout>Second-3600</D:timeout><D:locktoken><D:href>%s</D:href></D:locktoken><D:lockroot><D:href>%s</D:href></D:lockroot></D:activelock></D:lockdiscovery></D:prop>`,
		html.EscapeString(token), html.EscapeString(davHref(p, false)))
}

func (q *queue) davPut(w http.ResponseWriter, r *http.Request, owner, p string, now time.Time) {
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
	f := StoredFile{ID: rand.Text(), Name: p, Owner: owner, Replicas: q.folderReplicas(owner, p), Created: now.Unix()}
	q.Unlock()
	if limit <= 0 || r.ContentLength > limit {
		http.Error(w, "Превышен лимит хранилища учётной записи", http.StatusInsufficientStorage)
		return
	}
	out, err := q.upload(r.Context(), r.Body, f, chunkSize(r.ContentLength, 0), limit)
	if err != nil {
		code := 500
		if _, ok := err.(bad); ok {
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
	_, taken := q.davStat(owner, dst)
	if taken && r.Header.Get("Overwrite") == "F" {
		http.Error(w, "Назначение занято", http.StatusPreconditionFailed)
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
			db.Files[k].Name = rename(f.Name)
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
