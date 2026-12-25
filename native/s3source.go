package main

// Files of a bucket, read in place. Data that would not fit into the cluster
// stays in any S3-compatible service: Main keeps only a list of its objects,
// shown as a folder of the storage. Tasks read the objects in ranges. A device gets an address of one object, signed for an hour, and
// reads it straight from the service; when it cannot, the bytes come through
// Main. The keys of the bucket never leave Main.

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"
)

const (
	sourceURLTime  = time.Hour
	sourceListTime = 15 * time.Minute
)

// RemoteObject says where the contents of a file are when no device keeps
// them.
type RemoteObject struct {
	Source, Key, ETag string
}

var errReadOnly = bad("Папка S3 доступна только для чтения: изменить её содержимое нельзя")

// fileRemote reaches the files of the bucket by their full keys.
func (s S3Target) fileRemote(secret string) s3Remote {
	s.Prefix = ""
	return s3Remote{s, secret}
}

// direct: devices may reach the address of the service themselves. One on
// the loopback of Main means another computer to them.
func (s S3Target) direct() bool {
	u, err := url.Parse(s.Endpoint)
	if err != nil || s.ViaMain {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return loopbackIsFar || u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback())
}

// loopbackIsFar lets the tests reach a service on this computer directly.
var loopbackIsFar bool

func (db *database) source(id string) (S3Target, bool) {
	i := slices.IndexFunc(db.S3Targets, func(s S3Target) bool { return s.ID == id && s.Folder != "" })
	if i < 0 {
		return S3Target{}, false
	}
	return db.S3Targets[i], true
}

// bucketAt finds the bucket whose files lie at p of an owner.
func (db *database) bucketAt(owner, p string) (S3Target, bool) {
	if owner == "" {
		for _, t := range db.S3Targets {
			if t.Folder != "" && under(p, t.Folder) {
				return t, true
			}
		}
	}
	return S3Target{}, false
}

// readOnly tells whether p of an owner lies in a bucket that is only read.
func (db *database) readOnly(owner, p string) bool {
	t, ok := db.bucketAt(owner, p)
	return ok && !t.Write
}

// holdsSource also counts folders above a connected bucket: they cannot be
// moved or deleted with it.
func (db *database) holdsSource(owner, p string) bool {
	if _, ok := db.bucketAt(owner, p); ok {
		return true
	}
	return owner == "" && slices.ContainsFunc(db.S3Targets, func(t S3Target) bool { return t.Folder != "" && under(t.Folder, p) })
}

// guardSources is the last word on every change of the files: what lies in a
// bucket changes only together with the bucket itself (db.listing). Called
// with q locked.
func (q *queue) guardSources(db *database, files map[string]*StoredFile) error {
	if db.listing || !slices.ContainsFunc(db.S3Targets, func(t S3Target) bool { return t.Folder != "" }) {
		return nil
	}
	for id, f := range files {
		var old *StoredFile
		if i, ok := q.catalog.files[id]; ok {
			old = &q.Files[i]
		}
		if old != nil && old.Remote != nil || f != nil && f.Remote != nil {
			return errReadOnly
		}
		if f != nil && f.live() {
			if _, ok := db.bucketAt(f.Owner, f.Name); ok {
				return errReadOnly
			}
		}
	}
	return nil
}

/* Reading */

// openRemote reads a range of an object. If-Match makes sure that it is
// still the object the file was listed as.
func (q *queue) openRemote(f StoredFile, off, n int64) (io.ReadCloser, error) {
	q.Lock()
	s, ok := q.source(f.Remote.Source)
	secret := q.seal.open(s.Secret)
	q.Unlock()
	if !ok {
		return nil, bad("Подключение S3 удалено")
	}
	if !s.Read {
		return nil, bad("Чтение файлов этого бакета не разрешено в подключении S3")
	}
	return s.fileRemote(secret).getObject(context.Background(), f.Remote.Key, f.Remote.ETag, off, n)
}

func (c s3Remote) getObject(ctx context.Context, key, etag string, off, n int64) (io.ReadCloser, error) {
	resp, err := c.do(ctx, "GET", key, nil, 0, map[string]string{"Range": fmt.Sprintf("bytes=%d-%d", off, off+n-1), "If-Match": `"` + etag + `"`})
	if err != nil {
		var e remoteError
		if errors.As(err, &e) && (e.code == http.StatusPreconditionFailed || e.code == http.StatusNotFound) {
			return nil, bad("Объект изменён или удалён в S3; обновите список файлов")
		}
		return nil, err
	}
	if err := rangeAnswer(resp, etag, off, n); err != nil {
		resp.Body.Close()
		return nil, err
	}
	return resp.Body, nil
}

// rangeAnswer checks that a service sent the range asked for of the object
// asked for: some ignore Range or If-Match.
func rangeAnswer(resp *http.Response, etag string, off, n int64) error {
	if got := cleanETag(resp.Header.Get("ETag")); got != "" && got != etag {
		return bad("Объект изменён в S3; обновите список файлов")
	}
	if resp.StatusCode == http.StatusPartialContent && strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-%d/", off, off+n-1)) ||
		resp.StatusCode == http.StatusOK && off == 0 && resp.ContentLength == n {
		return nil
	}
	return fmt.Errorf("S3 не выдал запрошенный диапазон: %s", resp.Status)
}

func cleanETag(s string) string { return strings.Trim(strings.TrimPrefix(s, "W/"), `"`) }

// presign makes an address that does one thing with one object until it
// expires: reads it, or writes it or a part of it.
func (c s3Remote) presign(method, key string, extra url.Values, life time.Duration, now time.Time) (string, error) {
	u, err := c.objectURL(key)
	if err != nil {
		return "", err
	}
	if c.t.AccessKey == "" {
		return u.String(), nil
	}
	now = now.UTC()
	date := now.Format("20060102T150405Z")
	scope := date[:8] + "/" + c.region() + "/s3/aws4_request"
	v := url.Values{
		"X-Amz-Algorithm": {"AWS4-HMAC-SHA256"}, "X-Amz-Credential": {c.t.AccessKey + "/" + scope}, "X-Amz-Date": {date},
		"X-Amz-Expires": {fmt.Sprint(int(life.Seconds()))}, "X-Amz-SignedHeaders": {"host"}}
	for k, x := range extra {
		v[k] = x
	}
	u.RawQuery = canonicalQuery(v)
	request := strings.Join([]string{method, awsEncode(u.Path, false), u.RawQuery, "host:" + u.Host + "\n", "host", "UNSIGNED-PAYLOAD"}, "\n")
	u.RawQuery += "&X-Amz-Signature=" + hex.EncodeToString(hmacSHA(c.signingKey(date), "AWS4-HMAC-SHA256\n"+date+"\n"+scope+"\n"+sha256Hex([]byte(request))))
	return u.String(), nil
}

// remoteChunk is how an agent finds a file that is read in place. Called
// with q locked.
func (q *queue) remoteChunk(f *StoredFile, now time.Time) []rangeChunk {
	s, ok := q.source(f.Remote.Source)
	if !ok || !s.Read || !s.direct() {
		return nil
	}
	u, err := s.fileRemote(q.seal.open(s.Secret)).presign("GET", f.Remote.Key, nil, sourceURLTime, now)
	if err != nil {
		return nil
	}
	return []rangeChunk{{Size: f.Size, URL: u, ETag: f.Remote.ETag}}
}

/* Lists of objects */

type s3Object struct {
	Key, ETag, LastModified, StorageClass string
	Size                                  int64
}

// list returns a page of objects and the token of the next one.
func (c s3Remote) list(ctx context.Context, prefix, token string, limit int) ([]s3Object, string, error) {
	u, err := c.objectURL("")
	if err != nil {
		return nil, "", err
	}
	if c.t.PathStyle {
		u.Path = "/" + c.t.Bucket
	}
	u.RawPath = awsEncode(u.Path, false)
	v := url.Values{"list-type": {"2"}, "max-keys": {fmt.Sprint(limit)}, "prefix": {prefix}}
	if token != "" {
		v.Set("continuation-token", token)
	}
	u.RawQuery = canonicalQuery(v)
	resp, err := c.send(ctx, "GET", u, nil, 0, nil)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	var page struct {
		XMLName               xml.Name `xml:"ListBucketResult"`
		IsTruncated           bool
		NextContinuationToken string
		Contents              []s3Object
	}
	if err := xml.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&page); err != nil {
		return nil, "", fmt.Errorf("сервис не вернул список объектов S3: %w", err)
	}
	if !page.IsTruncated {
		page.NextContinuationToken = ""
	} else if page.NextContinuationToken == "" || page.NextContinuationToken == token {
		return nil, "", errors.New("S3 вернул неполный список объектов без продолжения")
	}
	return page.Contents, page.NextContinuationToken, nil
}

func canonicalQuery(v url.Values) string {
	var parts []string
	for k, list := range v {
		for _, x := range list {
			parts = append(parts, awsEncode(k, true)+"="+awsEncode(x, true))
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, "&")
}

// archived objects must be ordered back first, which takes hours and money.
func (o s3Object) archived() bool {
	return o.StorageClass == "GLACIER" || o.StorageClass == "DEEP_ARCHIVE"
}

// fileID stands for one state of an object: caches of devices rely on the
// contents of an ID never changing, and a source connected again is the same.
func (o s3Object) fileID(s S3Target) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s\x00%s\x00%d", s.ID, s.Bucket, o.Key, cleanETag(o.ETag), o.Size))
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:])[:26]
}

// prefix of the keys that belong to the source: a whole folder.
func (s S3Target) keys() string {
	if s.FilePrefix == "" {
		return ""
	}
	return s.FilePrefix + "/"
}

// refreshSource brings the list of files to what the bucket holds. It takes
// the lock itself.
func (q *queue) refreshSource(id string, now time.Time) error {
	q.Lock()
	s, ok := q.source(id)
	if !ok || !s.Read || q.listingNow[id] {
		q.Unlock()
		return nil
	}
	if q.listingNow == nil {
		q.listingNow = map[string]bool{}
	}
	q.listingNow[id] = true
	remote := s.fileRemote(q.seal.open(s.Secret))
	known := map[string]bool{} // what is written meanwhile is not lost
	for i := range q.Files {
		if r := q.Files[i].Remote; r != nil && r.Source == id {
			known[q.Files[i].ID] = true
		}
	}
	q.notify()
	q.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), sourceListTime)
	defer cancel()
	var objects []s3Object
	skipped, token := 0, ""
	var err error
	for {
		var page []s3Object
		if page, token, err = remote.list(ctx, s.keys(), token, 1000); err != nil {
			break
		}
		for _, o := range page {
			if strings.HasSuffix(o.Key, "/") || !strings.HasPrefix(o.Key, s.keys()) || o.Size < 0 {
				continue // folder markers
			}
			if s.keepsChunk(o.Key) || o.Key == s.keys()+addOnlyCheck {
				continue // parts of the cluster's own files
			}
			if o.archived() {
				skipped++
				continue
			}
			objects = append(objects, o)
		}
		if token == "" {
			break
		}
	}

	ready := s.prepare(objects) // takes a while for a large bucket
	q.Lock()
	defer q.Unlock()
	delete(q.listingNow, id)
	db := q.database
	db.S3Targets = slices.Clone(q.S3Targets)
	i := slices.IndexFunc(db.S3Targets, func(x S3Target) bool { return x.ID == id })
	if i < 0 {
		return nil // disconnected meanwhile
	}
	x := &db.S3Targets[i]
	if err != nil {
		// The list stays: the service may only be away for a while.
		x.ListError, x.ListErrorAt = s3Trouble(err), time.Now().Unix()
		q.logErr(q.save(db))
		return detailed{bad("Список объектов не получен. " + x.ListError), s3Detail(err)}
	}
	first := x.Listed == 0
	x.Listed, x.Skipped, x.ListError, x.ListErrorAt = now.Unix(), skipped, "", 0
	q.listSource(&db, *x, objects, ready, known, first, now)
	return q.save(db)
}

// sourceRow is what an object tells about its file.
type sourceRow struct {
	id, name string
	modified int64 // 0 when not told
}

// sourceRows belong to one state of a connection.
type sourceRows struct {
	of   string
	rows []sourceRow
}

// rowsOf names everything the rows depend on.
func (s S3Target) rowsOf() string {
	return strings.Join([]string{s.ID, s.Bucket, s.Folder, s.keys()}, "\x00")
}

func (s S3Target) prepare(objects []s3Object) sourceRows {
	out := sourceRows{s.rowsOf(), make([]sourceRow, len(objects))}
	for i, o := range objects {
		r := sourceRow{id: o.fileID(s), name: fixStorePath(s.Folder + "/" + fixStorePath(strings.TrimPrefix(o.Key, s.keys())))}
		if t, err := time.Parse(time.RFC3339, o.LastModified); err == nil {
			r.modified = t.Unix()
		}
		out.rows[i] = r
	}
	return out
}

// listSource replaces the files of a source by the objects found; ready is
// what prepare made of them. The files stay the same list when nothing has
// changed. Called with q locked.
func (q *queue) listSource(db *database, s S3Target, objects []s3Object, ready sourceRows, known map[string]bool, first bool, now time.Time) {
	if ready.of != s.rowsOf() {
		ready = s.prepare(objects) // the connection was changed meanwhile
	}
	names := make(pathSet, len(objects))
	gone := map[string]bool{} // deleted here, not there yet
	for _, o := range db.S3Ops {
		if o.Target == s.ID && o.Do == "delete" {
			gone[o.Key] = true
		}
	}
	found := make(map[string]int, len(objects)) // rows by ID
	for i := range ready.rows {
		r := &ready.rows[i]
		if _, twice := found[r.id]; twice || len(gone) > 0 && gone[objects[i].Key] {
			continue
		}
		found[r.id] = i
		ready.rows[i].name = names.take("", r.name)
	}
	db.listing = true
	kept, taken := make([]bool, len(objects)), map[string]bool{}
	left := len(found)
	same := true
	for i := range db.Files {
		f := &db.Files[i]
		if f.Remote == nil || f.Remote.Source != s.ID {
			continue
		}
		if n, ok := found[f.ID]; ok {
			kept[n] = true
			left--
			same = same && f.Name == ready.rows[n].name && f.Modified == ready.rows[n].modified
		} else if known != nil && !known[f.ID] {
			taken[f.Name] = true
		} else {
			same = false
		}
	}
	if !same || left > 0 {
		files := make([]StoredFile, 0, len(db.Files)+left)
		for _, f := range db.Files {
			if f.Remote != nil && f.Remote.Source == s.ID {
				if n, ok := found[f.ID]; !ok {
					if known == nil || known[f.ID] {
						continue
					}
				} else if r := &ready.rows[n]; f.Name != r.name || f.Modified != r.modified {
					f.Name, f.Modified = r.name, r.modified
				}
			}
			files = append(files, f)
		}
		for i, o := range objects {
			r := &ready.rows[i]
			if n, ok := found[r.id]; !ok || n != i || kept[i] || taken[r.name] {
				continue
			}
			etag := cleanETag(o.ETag)
			f := StoredFile{ID: r.id, Name: r.name, Size: o.Size, Replicas: 1, Created: now.Unix(), Modified: r.modified, ETag: etag, Remote: &RemoteObject{Source: s.ID, Key: o.Key, ETag: etag}}
			if first && r.modified != 0 {
				f.Created = r.modified // rules react to objects that come later
			}
			files = append(files, f)
		}
		db.Files = files
	}
	if !slices.ContainsFunc(db.Folders, func(f Folder) bool { return f.Owner == "" && f.Path == s.Folder }) {
		db.Folders = append(slices.Clone(db.Folders), Folder{Path: s.Folder, Created: s.Created})
	}
}

// refreshSources looks at the buckets whose time has come.
func (q *queue) refreshSources(now time.Time) {
	q.Lock()
	var due []string
	for _, s := range q.S3Targets {
		if s.Read && s.Every > 0 && now.Unix()-max(s.Listed, s.ListErrorAt) >= int64(s.Every)*60-30 {
			due = append(due, s.ID)
		}
	}
	q.Unlock()
	for _, id := range due {
		go func() {
			if err := q.refreshSource(id, now); err != nil {
				log.Printf("S3 source %s: %v", id, err)
			}
		}()
	}
}

// keepsChunk: the key is that of a part the cluster keeps in this bucket.
func (s S3Target) keepsChunk(key string) bool {
	if s.Prefix != "" {
		var ok bool
		if key, ok = strings.CutPrefix(key, s.Prefix+"/"); !ok {
			return false
		}
	}
	return !s.NoStore && blobName.MatchString(key)
}

// freeForSource: files of the cluster and of a bucket do not mix in one
// folder. Called with q locked.
func (q *queue) freeForSource(folder, self string) error {
	if slices.ContainsFunc(q.S3Targets, func(t S3Target) bool {
		return t.ID != self && t.Folder != "" && (under(t.Folder, folder) || under(folder, t.Folder))
	}) {
		return badAt("Folder", "В этой папке уже подключён другой бакет S3")
	}
	if slices.ContainsFunc(q.Files, func(f StoredFile) bool {
		return f.Owner == "" && f.live() && under(f.Name, folder) && (f.Remote == nil || f.Remote.Source != self)
	}) {
		return badAt("Folder", "В папке уже есть файлы; укажите новую или пустую папку")
	}
	return nil
}

// check lists the bucket and reads a byte of an object.
func (c s3Remote) check(prefix string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	list, _, err := c.list(ctx, prefix, "", 20)
	if err != nil {
		return err
	}
	for _, o := range list {
		if o.Size > 0 && !o.archived() {
			rd, err := c.getObject(ctx, o.Key, cleanETag(o.ETag), 0, 1)
			if err != nil {
				return fmt.Errorf("list works, reading does not: %w", err)
			}
			rd.Close()
			break
		}
	}
	return nil
}

// sourceBusy names a task at work with the files of a bucket. Called with q
// locked.
func (q *queue) sourceBusy(s S3Target) string {
	if s.Folder == "" {
		return ""
	}
	mine := func(f StoredFile) bool { return f.Remote != nil && f.Remote.Source == s.ID }
	for _, at := range q.index().pending {
		j := &q.Jobs[at]
		if slices.ContainsFunc(j.Mounts, func(m MountSpec) bool { return under(m.Folder, s.Folder) || under(s.Folder, m.Folder) }) || j.OutputDir != "" && under(j.OutputDir, s.Folder) ||
			j.Slice != nil && q.isOf(j.Slice.File, mine) || slices.ContainsFunc(j.Attach, func(a Attachment) bool { return q.isOf(a.File, mine) }) {
			return jobTitle(*j)
		}
	}
	return ""
}

// forgetFiles takes the files of a bucket out of the storage; the objects
// stay where they are.
func (q *queue) forgetFiles(db *database, s S3Target) {
	db.listing = true
	db.Files = slices.DeleteFunc(slices.Clone(db.Files), func(f StoredFile) bool { return f.Remote != nil && f.Remote.Source == s.ID })
	db.Folders = slices.DeleteFunc(slices.Clone(db.Folders), func(f Folder) bool { return f.Owner == "" && under(f.Path, s.Folder) })
}

func (q *queue) isOf(id string, what func(StoredFile) bool) bool {
	f := q.storedFile(id)
	return f != nil && what(*f)
}

// takeIn copies objects into the cluster: a device downloads each by a signed
// address like any other file from the internet. Called with q locked.
func (q *queue) takeIn(list []transfer, owner *string, now time.Time) error {
	if err := q.roomFor(len(list)); err != nil {
		return err
	}
	for _, x := range list {
		s, _ := q.source(x.file.Remote.Source)
		if !s.Read {
			return bad("Чтение файлов этого бакета не разрешено в подключении S3")
		}
		u, err := s.fileRemote(q.seal.open(s.Secret)).presign("GET", x.file.Remote.Key, nil, 7*24*time.Hour, now)
		if err != nil {
			return err
		}
		if len(u) > 2000 {
			return bad("Путь объекта превышает допустимую длину: " + clipName(path.Base(x.file.Name), 80))
		}
		to, _ := q.ownerFor(x.to, owner)
		if _, err := q.importURL(fsRequest{Name: u, Path: uniqueName(q.Files, to, x.to)}, owner, now); err != nil {
			return err
		}
	}
	return nil
}
