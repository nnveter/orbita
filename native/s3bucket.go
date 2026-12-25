package main

// Writing into the folder of a bucket. Everything that lands there goes to
// the service and nowhere else: uploads, results of tasks, copies. Large
// files are sent in parts, spooled on the disk of Main, so an upload goes on
// after a break. Copies, moves and deletions of files wait in a queue that
// outlives a restart.

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	bucketPart  = 16 << 20 // at least 5 MiB for S3
	bucketParts = 9000     // S3 takes 10 000
	s3OpTries   = 8
	s3OpsAtOnce = 4
	copyAtOnce  = 5 << 30 // S3 copies larger objects only in parts
)

// partFor is the size of parts of a file, the same for all of them: some
// services insist on that.
func partFor(size int64) int64 {
	return max(bucketPart, (size/bucketParts+1<<20)>>20<<20)
}

/* The service */

func (c s3Remote) at(key string, v url.Values) (*url.URL, error) {
	u, err := c.objectURL(key)
	if err == nil {
		u.RawQuery = canonicalQuery(v)
	}
	return u, err
}

// call sends a request about an object and reads a small answer.
func (c s3Remote) call(ctx context.Context, method, key string, v url.Values, body io.Reader, size int64, head map[string]string, out any) (http.Header, error) {
	u, err := c.at(key, v)
	if err != nil {
		return nil, err
	}
	resp, err := c.send(ctx, method, u, body, size, head)
	// A service that refused the request before closes the connection after
	// it, which the next request finds out. PUT is repeated by its callers.
	for try := 0; try < 3 && method != "PUT" && hungUp(err) && ctx.Err() == nil; try++ {
		if again, ok := body.(io.Seeker); ok {
			again.Seek(0, io.SeekStart)
		}
		resp, err = c.send(ctx, method, u, body, size, head)
	}
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	// Long operations answer 200 first and may still fail in the body.
	if bytes.Contains(b, []byte("<Error>")) {
		msg := s3Message(string(b))
		if strings.HasPrefix(msg, "PreconditionFailed") {
			return nil, remoteError{http.StatusPreconditionFailed, "S3: " + msg}
		}
		return nil, fmt.Errorf("S3: %s", msg)
	}
	if out != nil {
		if err := xml.Unmarshal(b, out); err != nil {
			return nil, fmt.Errorf("Ответ S3 не распознан: %w", err)
		}
	}
	return resp.Header, nil
}

// hungUp: the other side closed the connection without an answer.
func hungUp(err error) bool {
	var code syscall.Errno
	if errors.As(err, &code) && (code == 10053 || code == 10054) { // Windows has numbers of its own
		return true
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) ||
		err != nil && strings.Contains(err.Error(), "server closed idle connection")
}

func (c s3Remote) startParts(ctx context.Context, key string) (string, error) {
	var out struct{ UploadId string }
	if _, err := c.call(ctx, "POST", key, url.Values{"uploads": {""}}, http.NoBody, 0, nil, &out); err != nil {
		return "", err
	}
	if out.UploadId == "" {
		return "", errors.New("S3 не начал загрузку частями")
	}
	return out.UploadId, nil
}

func (c s3Remote) dropParts(key, upload string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c.call(ctx, "DELETE", key, url.Values{"uploadId": {upload}}, nil, 0, nil, nil) // gone already is fine
}

// finishParts joins the parts into an object; with fresh only if there is none
// under this key yet.
func (c s3Remote) finishParts(ctx context.Context, key, upload string, tags []string, fresh bool) (string, error) {
	type part struct {
		PartNumber int
		ETag       string
	}
	doc := struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		Part    []part
	}{}
	for i, t := range tags {
		doc.Part = append(doc.Part, part{i + 1, `"` + t + `"`})
	}
	b, _ := xml.Marshal(doc)
	var out struct{ ETag string }
	var head map[string]string
	if fresh {
		head = onlyNew
	}
	_, err := c.call(ctx, "POST", key, url.Values{"uploadId": {upload}}, bytes.NewReader(b), int64(len(b)), head, &out)
	if err == nil && cleanETag(out.ETag) == "" {
		err = errors.New("S3 не подтвердил загрузку файла")
	}
	return cleanETag(out.ETag), err
}

// putFile sends a piece that lies on the disk: a whole object, or a part of
// one. A broken connection is tried again; the service checks the MD5. With
// fresh an object that is already there stays, and the answer is errTaken.
func (c s3Remote) putFile(ctx context.Context, key string, v url.Values, f io.ReaderAt, size int64, fresh bool) (string, error) {
	h := md5.New()
	if _, err := io.Copy(h, io.NewSectionReader(f, 0, size)); err != nil {
		return "", err
	}
	sum := h.Sum(nil)
	head := map[string]string{"Content-Md5": base64.StdEncoding.EncodeToString(sum)}
	if fresh {
		maps.Copy(head, onlyNew)
	}
	var err error
	for try := range 5 {
		if try > 0 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(time.Duration(try*try) * time.Second):
			}
		}
		var body io.Reader = io.NewSectionReader(f, 0, size)
		if size == 0 {
			body = http.NoBody
		}
		var got http.Header
		if got, err = c.call(ctx, "PUT", key, v, body, size, head, nil); err == nil {
			if tag := cleanETag(got.Get("ETag")); tag != "" {
				return tag, nil
			}
			return "", errors.New("S3 не вернул ETag")
		}
		if fresh && isTaken(err) {
			// The object may be ours, from a try whose answer was lost.
			if tag, n, ok, e := c.stat(ctx, key); try > 0 && e == nil && ok && n == size && tag == fmt.Sprintf("%x", sum) {
				return tag, nil
			}
			return "", errTaken
		}
		var e remoteError
		if errors.As(err, &e) && e.code < 500 && e.code != http.StatusRequestTimeout && e.code != http.StatusTooManyRequests && e.code != http.StatusConflict {
			break
		}
	}
	return "", err
}

// stat asks about an object; ok is false when there is none.
func (c s3Remote) stat(ctx context.Context, key string) (etag string, size int64, ok bool, err error) {
	u, err := c.at(key, nil)
	if err != nil {
		return "", 0, false, err
	}
	resp, err := c.send(ctx, "HEAD", u, nil, 0, nil)
	if err != nil {
		var e remoteError
		if errors.As(err, &e) && e.code == http.StatusNotFound {
			return "", 0, false, nil
		}
		return "", 0, false, err
	}
	resp.Body.Close()
	return cleanETag(resp.Header.Get("ETag")), resp.ContentLength, true, nil
}

// checkWrite proves the right to write without leaving an object: an upload
// in parts is begun and given up.
func (c s3Remote) checkWrite(ctx context.Context, prefix string) error {
	key := prefix + "orbita-check-" + strings.ToLower(rand.Text()[:10])
	id, err := c.startParts(ctx, key)
	if err != nil {
		return err
	}
	_, err = c.call(ctx, "DELETE", key, url.Values{"uploadId": {id}}, nil, 0, nil, nil)
	return err
}

/* Writing without replacing */

// onlyNew asks a service to store an object only where there is none: it
// decides itself, so nobody can come in between.
var onlyNew = map[string]string{"If-None-Match": "*"}

var (
	errTaken = errors.New("объект с таким именем уже есть в S3")
	// errAppeared: the name was taken while the parts were being sent. They
	// belong to that name, so the file is sent once more, under a free one.
	errAppeared  = bad("Файл с таким именем появился в S3 во время загрузки и сохранён без изменений. Повторите загрузку: файл получит свободное имя")
	errNoAddOnly = bad("Сервис S3 не поддерживает запись без замены (условие If-None-Match), поэтому существующие объекты могли бы быть перезаписаны. Ничего не записано. Разрешите замену объектов в подключении или используйте другой сервис")
)

func isTaken(err error) bool {
	var e remoteError
	return errors.Is(err, errTaken) || errors.As(err, &e) && e.code == http.StatusPreconditionFailed
}

// addOnlyCheck is an object of our own that shows what a service does with a
// second one under the same key.
const addOnlyCheck = "orbita-check-add-only"

// proveAddOnly makes sure that the service refuses to overwrite: some ignore
// the condition and replace the object as if nothing was said. The object of
// the check is deleted where the key may do so, and else is left, once.
func (c s3Remote) proveAddOnly(ctx context.Context, prefix string) error {
	key, body := prefix+addOnlyCheck, "orbita\n"
	put := func() (err error) {
		for try := 0; try == 0 || try < 4 && hungUp(err); try++ {
			_, err = c.call(ctx, "PUT", key, nil, strings.NewReader(body), int64(len(body)), onlyNew, nil)
		}
		return err
	}
	unknown := func(err error) error { // the condition itself is refused
		var e remoteError
		if errors.As(err, &e) && (e.code == http.StatusBadRequest || e.code == http.StatusNotImplemented) {
			return errNoAddOnly
		}
		return err
	}
	err := put()
	if made := err == nil; made {
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			c.del(ctx, key)
		}()
		err = put()
	}
	if err == nil {
		return errNoAddOnly
	} else if !isTaken(err) {
		return unknown(err)
	}
	// Large files are joined from parts, which is a request of its own.
	upload, err := c.startParts(ctx, key)
	if err != nil {
		return err
	}
	defer c.dropParts(key, upload)
	tag, err := c.putFile(ctx, key, url.Values{"partNumber": {"1"}, "uploadId": {upload}}, strings.NewReader(body), int64(len(body)), false)
	if err != nil {
		return err
	}
	if _, err = c.finishParts(ctx, key, upload, []string{tag}, true); err == nil {
		return errNoAddOnly
	} else if !isTaken(err) {
		return unknown(err)
	}
	return nil
}

// addsOnly proves it once for every connection while Main runs.
func (q *queue) addsOnly(ctx context.Context, t S3Target, c s3Remote) error {
	id := strings.Join([]string{t.Endpoint, t.Bucket, t.FilePrefix, t.AccessKey}, "\x00")
	defer lockEntry("s3-add-only " + id)()
	q.Lock()
	ok := q.s3AddOnly[id]
	q.Unlock()
	if ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := c.proveAddOnly(ctx, t.keys()); err != nil {
		if isBad(err) {
			return err
		}
		return detailed{bad("Не удалось проверить запись без замены. " + s3Trouble(err)), s3Detail(err)}
	}
	q.Lock()
	defer q.Unlock()
	if q.s3AddOnly == nil {
		q.s3AddOnly = map[string]bool{}
	}
	q.s3AddOnly[id] = true
	return nil
}

/* Uploads */

// keyOf is the object a file of the folder is, or will be. Called with q
// locked.
func (q *queue) keyOf(t S3Target, name string) (key string, exists bool) {
	if i := q.liveFile(q.Files, "", name); i >= 0 && q.Files[i].Remote != nil {
		return q.Files[i].Remote.Key, true
	}
	return t.keys() + strings.TrimPrefix(name, t.Folder+"/"), false
}

func errExists(name string) error {
	return bad("Файл " + path.Base(name) + " уже есть в S3, а замена файлов в этом подключении не разрешена")
}

// bucketSlot is a place for a new object.
type bucketSlot struct {
	t      S3Target
	remote s3Remote
	key    string
	name   string // in the storage; another than asked for when that is taken
	fresh  bool   // never replaces an object
}

func (s bucketSlot) id() string { return s.t.ID + "\x00" + s.key }

// release lets the name go again. Called without the lock.
func (q *queue) releaseSlot(s bucketSlot) {
	if s.fresh {
		q.Lock()
		delete(q.s3Claims, s.id())
		q.Unlock()
	}
}

// slotTaken remembers a name the service has refused: a key that only writes
// cannot ask what is there. Called without the lock.
func (q *queue) slotTaken(s bucketSlot) {
	q.Lock()
	defer q.Unlock()
	if q.s3Taken == nil || len(q.s3Taken) > 100000 {
		q.s3Taken = map[string]time.Time{}
	}
	q.s3Taken[s.id()] = time.Now()
}

// slotFor finds where a file goes and whether it may go there. Where nothing
// may be replaced it takes the first free name, or none at all when the file
// must keep its own (f.exact). The slot is released when the upload ends.
// Called without the lock.
func (q *queue) slotFor(ctx context.Context, f StoredFile) (bucketSlot, error) {
	name := f.Name
	q.Lock()
	t, ok := q.bucketAt("", name)
	s := bucketSlot{t: t, name: name}
	if ok {
		s.key, _ = q.keyOf(t, name)
		s.remote = t.fileRemote(q.seal.open(t.Secret))
	}
	q.Unlock()
	switch {
	case !ok:
		return s, bad("Папка S3 не найдена")
	case !t.Write:
		return s, errReadOnly
	case name == t.Folder:
		return s, bad("Укажите имя файла в папке S3")
	case t.keepsChunk(s.key):
		return s, bad("Имя занято данными кластера")
	case t.Replace && !f.fresh:
		return s, nil
	}
	if err := q.addsOnly(ctx, t, s.remote); err != nil {
		return s, err
	}
	s.fresh = true
	stem, ext := strings.TrimSuffix(name, path.Ext(name)), path.Ext(name)
	for i := 1; ; i++ {
		if i > 1 {
			s.name = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		q.Lock()
		var taken bool
		s.key, taken = q.keyOf(t, s.name)
		at, refused := q.s3Taken[s.id()]
		if taken = taken || q.s3Claims[s.id()] || refused && time.Since(at) < 24*time.Hour; !taken {
			if q.s3Claims == nil {
				q.s3Claims = map[string]bool{}
			}
			q.s3Claims[s.id()] = true
		}
		q.Unlock()
		if !taken {
			// The list may be older than the bucket. Without the right to look
			// the service still refuses to replace.
			if _, _, there, err := s.remote.stat(ctx, s.key); err != nil || !there {
				return s, nil
			}
			q.releaseSlot(s)
		}
		if f.exact || f.fresh {
			return s, errExists(name)
		}
		if ctx.Err() != nil {
			return s, ctx.Err()
		}
	}
}

func (q *queue) spool() (*os.File, error) {
	return os.CreateTemp(filepath.Dir(q.file), filepath.Base(q.file)+".s3-*")
}

func dropSpool(f *os.File) { f.Close(); os.Remove(f.Name()) }

// bucketUpload stores a whole body as an object. size is -1 when unknown.
func (q *queue) bucketUpload(ctx context.Context, body io.Reader, f StoredFile, size int64) (StoredFile, error) {
	s, err := q.slotFor(ctx, f)
	if err != nil {
		return f, err
	}
	defer func() { q.releaseSlot(s) }()
	if f.sum != nil {
		body = io.TeeReader(body, f.sum)
	}
	tmp, err := q.spool()
	if err != nil {
		return f, err
	}
	defer dropSpool(tmp)
	part := partFor(max(size, 300<<30)) // unknown: room for 300 GiB
	if size >= 0 {
		part = partFor(size)
	}
	upload, total := "", int64(0)
	var tags []string
	fail := func(err error) (StoredFile, error) {
		if upload != "" {
			go s.remote.dropParts(s.key, upload)
		}
		return f, err
	}
	for {
		tmp.Seek(0, io.SeekStart)
		n, err := io.Copy(tmp, io.LimitReader(body, part))
		if err != nil {
			return fail(fmt.Errorf("загрузка прервана: %w", err))
		}
		last := n < part || size >= 0 && total+n >= size
		if f.want != "" && last && fmt.Sprintf("%x", f.sum.Sum(nil)) != f.want {
			return fail(errSyncChanged)
		}
		if total += n; size >= 0 && last && total != size {
			return fail(fmt.Errorf("загрузка прервана: %w", io.ErrUnexpectedEOF))
		}
		if upload == "" && last {
			tag, err := q.putNew(ctx, &s, f, tmp, n)
			if err != nil {
				return fail(err)
			}
			return q.commitObject(f, s, tag, total)
		}
		if upload == "" {
			if upload, err = s.remote.startParts(ctx, s.key); err != nil {
				return fail(q.noteWrite(s.t, err))
			}
		}
		if n > 0 {
			tag, err := s.remote.putFile(ctx, s.key, url.Values{"partNumber": {fmt.Sprint(len(tags) + 1)}, "uploadId": {upload}}, tmp, n, false)
			if err != nil {
				return fail(q.noteWrite(s.t, err))
			}
			tags = append(tags, tag)
		}
		if last {
			tag, err := s.remote.finishParts(ctx, s.key, upload, tags, s.fresh)
			if err != nil {
				return fail(q.noteSlot(s, err))
			}
			return q.commitObject(f, s, tag, total)
		}
	}
}

// putNew stores a whole object. When its name turns out to be taken it goes
// to the next free one, for the bytes are still here.
func (q *queue) putNew(ctx context.Context, s *bucketSlot, f StoredFile, body io.ReaderAt, size int64) (string, error) {
	for {
		tag, err := s.remote.putFile(ctx, s.key, nil, body, size, s.fresh)
		if err == nil {
			return tag, nil
		}
		if !s.fresh || !isTaken(err) {
			return "", q.noteWrite(s.t, err)
		}
		q.slotTaken(*s)
		q.releaseSlot(*s)
		next, err := q.slotFor(ctx, f)
		if err != nil {
			return "", err
		}
		*s = next
	}
}

// noteSlot tells a name taken meanwhile from trouble with the service.
func (q *queue) noteSlot(s bucketSlot, err error) error {
	if s.fresh && isTaken(err) {
		q.slotTaken(s)
		return errAppeared
	}
	return q.noteWrite(s.t, err)
}

// noteWrite remembers a refusal of the service for the panel.
func (q *queue) noteWrite(t S3Target, err error) error {
	q.noteS3(t.ID, err)
	return bad(s3Trouble(err))
}

// commitObject puts a stored object into the list of files.
func (q *queue) commitObject(f StoredFile, s bucketSlot, tag string, size int64) (StoredFile, error) {
	if s.name != "" {
		f.Name = s.name
	}
	o := s3Object{Key: s.key, ETag: tag, Size: size}
	f.ID, f.Owner, f.Size, f.ETag, f.Replicas = o.fileID(s.t), "", size, tag, 1
	f.Chunks, f.Sizes, f.sum, f.want = nil, nil, nil, ""
	f.Remote = &RemoteObject{Source: s.t.ID, Key: s.key, ETag: tag}
	f.Created = time.Now().Unix()
	q.Lock()
	defer q.Unlock()
	if _, ok := q.source(s.t.ID); !ok {
		return f, bad("Подключение S3 удалено во время записи")
	}
	db := q.database
	if f.trial {
		db.TrialFiles = append(slices.Clone(q.TrialFiles), f.ID)
		f.trial = false
	}
	db.listing = true
	same := false // the very same contents again
	db.Files = slices.DeleteFunc(slices.Clone(q.Files), func(x StoredFile) bool {
		same = same || x.ID == f.ID
		return x.ID != f.ID && x.live() && x.Owner == "" && x.Name == f.Name
	})
	if !same {
		db.Files = append(db.Files, f)
	}
	return f, q.save(db)
}

/* Resumable uploads of the panel and the command line */

// bucketSession takes the rest of a file whose parts are already there.
func (q *queue) bucketSession(ctx context.Context, body io.Reader, u UploadSession, f StoredFile) (StoredFile, error) {
	var s bucketSlot
	var err error
	if u.S3Upload != "" {
		s, err = q.slotOf(ctx, u) // the parts lie under a name already
	} else {
		s, err = q.slotFor(ctx, f)
	}
	if err != nil {
		return f, err
	}
	defer func() { q.releaseSlot(s) }()
	part := partFor(u.Size)
	tmp, err := q.spool()
	if err != nil {
		return f, err
	}
	defer dropSpool(tmp)
	keep := func() error {
		q.Lock()
		defer q.Unlock()
		db := q.database
		db.Uploads = slices.Clone(q.Uploads)
		i := slices.IndexFunc(db.Uploads, func(x UploadSession) bool { return x.ID == u.ID })
		if i < 0 {
			return bad("Загрузка отменена")
		}
		db.Uploads[i] = u
		return q.save(db)
	}
	for {
		done := u.committed()
		want := min(part, u.Size-done)
		tmp.Seek(0, io.SeekStart)
		if n, err := io.Copy(tmp, io.LimitReader(body, want)); err != nil || n < want {
			return f, errors.New("загрузка прервана")
		}
		if u.Size <= part {
			tag, err := q.putNew(ctx, &s, f, tmp, want)
			if err != nil {
				return f, err
			}
			return q.commitObject(f, s, tag, u.Size)
		}
		if u.S3Upload == "" {
			if u.S3Upload, err = s.remote.startParts(ctx, s.key); err != nil {
				return f, q.noteWrite(s.t, err)
			}
			u.S3Key, u.S3Target, u.S3Name = s.key, s.t.ID, s.name
			if err := keep(); err != nil {
				return f, err
			}
		}
		tag, err := s.remote.putFile(ctx, u.S3Key, url.Values{"partNumber": {fmt.Sprint(len(u.S3Tags) + 1)}, "uploadId": {u.S3Upload}}, tmp, want, false)
		if err != nil {
			return f, q.noteWrite(s.t, err)
		}
		u.S3Tags, u.Sizes = append(slices.Clone(u.S3Tags), tag), append(slices.Clone(u.Sizes), want)
		if err := keep(); err != nil {
			return f, err
		}
		if done+want == u.Size {
			tag, err := s.remote.finishParts(ctx, u.S3Key, u.S3Upload, u.S3Tags, s.fresh)
			if err != nil {
				if err = q.noteSlot(s, err); errors.Is(err, errAppeared) {
					go s.remote.dropParts(u.S3Key, u.S3Upload)
					u.S3Upload, u.S3Key, u.S3Name, u.S3Tags, u.Sizes = "", "", "", nil, nil
					if e := keep(); e != nil { // the session begins anew
						return f, e
					}
				}
				return f, err
			}
			return q.commitObject(f, s, tag, u.Size)
		}
	}
}

// slotOf is the place where the parts of an upload lie. Whether it may
// replace is asked again: the connection may have been changed meanwhile.
func (q *queue) slotOf(ctx context.Context, u UploadSession) (bucketSlot, error) {
	q.Lock()
	t, ok := q.source(u.S3Target)
	s := bucketSlot{t: t, key: u.S3Key, name: u.S3Name, fresh: !t.Replace}
	if ok {
		s.remote = t.fileRemote(q.seal.open(t.Secret))
	}
	q.Unlock()
	if s.name == "" {
		s.name = u.Name
	}
	if !ok {
		return s, bad("Папка S3 не найдена")
	}
	if !t.Write {
		return s, errReadOnly
	}
	if s.fresh {
		return s, q.addsOnly(ctx, t, s.remote)
	}
	return s, nil
}

// abandonParts tells services to forget the parts of uploads that ended.
// Called with q locked.
func (q *queue) abandonParts(before, after []UploadSession) {
	for _, u := range before {
		if u.S3Upload == "" || slices.ContainsFunc(after, func(x UploadSession) bool { return x.ID == u.ID }) {
			continue
		}
		if t, ok := q.source(u.S3Target); ok {
			go t.fileRemote(q.seal.open(t.Secret)).dropParts(u.S3Key, u.S3Upload)
		}
	}
}

/* Copies, moves and deletions */

// s3Op is a change of a bucket still to be made.
type s3Op struct {
	ID, Target string
	Do         string // copy, move or delete
	Key        string `json:",omitempty"` // of the object to delete
	File       string `json:",omitempty"` // the file to copy or move
	To         string `json:",omitempty"` // its new path
	Created    int64
	Next       int64  `json:",omitempty"`
	Tries      int    `json:",omitempty"`
	Error      string `json:",omitempty"`
}

// transfer is one file on its way to a new path.
type transfer struct {
	file StoredFile
	to   string
}

// sendToBuckets plans copies or moves into folders of buckets. Called with q
// locked; the caller saves db.
func (q *queue) sendToBuckets(db *database, list []transfer, move bool, now time.Time) error {
	db.S3Ops = slices.Clone(db.S3Ops)
	taken := map[string]bool{}
	for _, x := range list {
		t, ok := db.bucketAt("", x.to)
		if !ok || !t.Write {
			return errReadOnly
		}
		if x.file.Remote != nil {
			if from, _ := db.source(x.file.Remote.Source); !from.Read {
				return bad("Чтение файлов этого бакета не разрешено в подключении S3")
			} else if move && !from.Replace {
				return bad("Перемещение удаляет файл из S3, а удаление в подключении «" + from.Name + "» не разрешено. Файл можно скопировать")
			}
		}
		to := x.to
		if !t.Replace || taken[to] {
			for ext, i := path.Ext(to), 2; taken[to] || q.liveFile(q.Files, "", to) >= 0; i++ {
				to = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(x.to, ext), i, ext)
			}
		}
		taken[to] = true
		op := s3Op{ID: rand.Text(), Target: t.ID, Do: "copy", File: x.file.ID, To: to, Created: now.Unix()}
		if move {
			op.Do = "move"
		}
		db.S3Ops = append(db.S3Ops, op)
	}
	return nil
}

// deleteObjects takes files out of the list at once and out of their bucket
// soon. Called with q locked; the caller saves db.
func (q *queue) deleteObjects(db *database, list []StoredFile, now time.Time) error {
	gone := map[string]bool{}
	db.S3Ops = slices.Clone(db.S3Ops)
	for _, f := range list {
		t, ok := db.source(f.Remote.Source)
		if !ok || !t.Write {
			return errReadOnly
		}
		if !t.Replace {
			return bad("Удаление файлов в подключении «" + t.Name + "» не разрешено")
		}
		gone[f.ID] = true
		db.S3Ops = append(db.S3Ops, s3Op{ID: rand.Text(), Target: t.ID, Do: "delete", Key: f.Remote.Key, Created: now.Unix()})
	}
	db.listing = true
	db.Files = slices.DeleteFunc(slices.Clone(db.Files), func(f StoredFile) bool { return gone[f.ID] })
	return nil
}

// runS3Ops makes the changes that wait, a few at a time.
func (q *queue) runS3Ops(now time.Time) {
	q.Lock()
	defer q.Unlock()
	if q.s3Working == nil {
		q.s3Working = map[string]bool{}
	}
	for _, o := range q.S3Ops {
		if len(q.s3Working) >= s3OpsAtOnce {
			return
		}
		if q.s3Working[o.ID] || o.Tries >= s3OpTries || o.Next > now.Unix() {
			continue
		}
		q.s3Working[o.ID] = true
		go func() {
			err := q.doS3Op(o)
			q.Lock()
			delete(q.s3Working, o.ID)
			db := q.database
			db.S3Ops = slices.Clone(q.S3Ops)
			if i := slices.IndexFunc(db.S3Ops, func(x s3Op) bool { return x.ID == o.ID }); i >= 0 {
				if err == nil {
					db.S3Ops = slices.Delete(db.S3Ops, i, i+1)
				} else {
					x := &db.S3Ops[i]
					x.Tries++
					x.Next = time.Now().Unix() + int64(min(3600, 5<<x.Tries))
					x.Error = s3Trouble(err)
					if isBad(err) {
						x.Tries = s3OpTries // another try would end the same
					}
					log.Printf("S3 %s %s%s: %v", o.Do, o.Key, o.To, err)
				}
				q.logErr(q.save(db))
			}
			q.Unlock()
			q.kickStorage()
		}()
	}
}

func (q *queue) doS3Op(o s3Op) error {
	ctx, cancel := context.WithTimeout(context.Background(), 24*time.Hour)
	defer cancel()
	q.Lock()
	t, ok := q.source(o.Target)
	remote := t.fileRemote(q.seal.open(t.Secret))
	var f StoredFile
	if x := q.storedFile(o.File); x != nil {
		f = *x
	}
	q.Unlock()
	if !ok {
		return nil // the connection is gone, and its plans with it
	}
	if o.Do == "delete" {
		return remote.del(ctx, o.Key)
	}
	if f.ID == "" {
		return bad("Исходный файл удалён")
	}
	into := StoredFile{Name: o.To, Modified: f.modTime().Unix()}
	var err error
	if f.Remote != nil && f.Remote.Source == t.ID && f.Size <= copyAtOnce && t.Replace {
		// Within a bucket the service copies by itself.
		var s bucketSlot
		if s, err = q.slotFor(ctx, into); err != nil {
			return err
		}
		var out struct{ ETag string }
		if _, err = remote.call(ctx, "PUT", s.key, nil, http.NoBody, 0, map[string]string{
			"X-Amz-Copy-Source": "/" + t.Bucket + "/" + awsEncode(f.Remote.Key, false), "X-Amz-Copy-Source-If-Match": `"` + f.Remote.ETag + `"`}, &out); err != nil {
			return err
		}
		_, err = q.commitObject(into, s, cleanETag(out.ETag), f.Size)
	} else if copied, e := q.copyNew(ctx, t, remote, f, into); copied || e != nil {
		err = e
	} else {
		rd := q.openFile(f)
		_, err = q.bucketUpload(ctx, rd, into, f.Size)
		rd.Close()
		if errors.Is(err, errAppeared) {
			err = errTaken // the next try finds a free name
		}
	}
	if err != nil || o.Do != "move" {
		return err
	}
	q.Lock()
	defer q.Unlock()
	db := q.database
	if f.Remote != nil {
		if err := q.deleteObjects(&db, []StoredFile{f}, time.Now()); err != nil {
			return err
		}
		return q.save(db)
	}
	_, err = q.fsAction(fsRequest{Action: "delete", IDs: []string{f.ID}}, nil, time.Now())
	return err
}

// copyNew copies an object within a bucket that lets nothing be replaced. A
// plain copy has no such condition with most services, but an upload whose
// only part is the other object has one. done is false when the bytes must go
// through Main instead.
func (q *queue) copyNew(ctx context.Context, t S3Target, remote s3Remote, f, into StoredFile) (done bool, err error) {
	if f.Remote == nil || f.Remote.Source != t.ID || f.Size == 0 || f.Size > copyAtOnce {
		return false, nil
	}
	s, err := q.slotFor(ctx, into)
	if err != nil {
		return false, err
	}
	defer q.releaseSlot(s)
	upload, err := remote.startParts(ctx, s.key)
	if err != nil {
		return false, err
	}
	var out struct {
		XMLName xml.Name `xml:"CopyPartResult"`
		ETag    string
	}
	_, err = remote.call(ctx, "PUT", s.key, url.Values{"partNumber": {"1"}, "uploadId": {upload}}, http.NoBody, 0, map[string]string{
		"X-Amz-Copy-Source": "/" + t.Bucket + "/" + awsEncode(f.Remote.Key, false), "X-Amz-Copy-Source-If-Match": `"` + f.Remote.ETag + `"`}, &out)
	if err != nil || cleanETag(out.ETag) == "" {
		remote.dropParts(s.key, upload)
		return false, nil // the service cannot do that
	}
	tag, err := remote.finishParts(ctx, s.key, upload, []string{cleanETag(out.ETag)}, true)
	if err != nil {
		remote.dropParts(s.key, upload)
		if isTaken(err) {
			q.slotTaken(s)
			return false, errTaken
		}
		return false, err
	}
	_, err = q.commitObject(into, s, tag, f.Size)
	return true, err
}

// settleS3Ops tries failed changes of a bucket again, or forgets them.
// Called with q locked.
func (q *queue) settleS3Ops(target string, retry bool) error {
	db := q.database
	db.S3Ops = nil
	for _, o := range q.S3Ops {
		if o.Target == target && o.Tries >= s3OpTries && !q.s3Working[o.ID] {
			if !retry {
				continue
			}
			o.Tries, o.Next = 0, 0
		}
		db.S3Ops = append(db.S3Ops, o)
	}
	q.kickStorage()
	return q.save(db)
}

/* Actions of the file manager */

// sourceAction handles files that lie in buckets or go there; done tells
// that nothing is left to do. Called with q locked.
func (q *queue) sourceAction(a fsRequest, dest string, owner *string, me string, now time.Time) (out any, done bool, err error) {
	if !slices.ContainsFunc(q.S3Targets, func(t S3Target) bool { return t.Folder != "" }) {
		return nil, false, nil
	}
	switch a.Action {
	case "mkdir":
		if p, _ := cleanStorePath(a.Path); q.readOnly(me, p) {
			return nil, false, errReadOnly
		}
		return nil, false, nil
	case "folder-settings":
		if p, _ := cleanStorePath(a.Path); p != "" {
			if _, ok := q.bucketAt(me, p); ok {
				return nil, false, bad("Число копий файлов S3 определяет сам сервис")
			}
		}
		return nil, false, nil
	case "move", "copy", "rename", "delete":
	default:
		return nil, false, nil
	}
	// Every file that is meant, with its path from the item chosen.
	type item struct {
		f    StoredFile
		rest string
	}
	var files []item
	remote, local := 0, 0
	add := func(f StoredFile, rest string) {
		if f.Remote != nil {
			remote++
		} else {
			local++
		}
		files = append(files, item{f, rest})
	}
	for _, id := range a.IDs {
		if f := q.storedFile(id); f != nil && f.live() && q.visible(*f, owner) {
			if a.Action != "copy" && !q.manages(f.Owner, f.Name, owner) {
				return nil, false, bad("Файл не найден")
			}
			add(*f, path.Base(f.Name))
		}
	}
	for _, p := range a.Folders {
		p, ok := cleanStorePath(p)
		if !ok || p == "" {
			continue
		}
		if _, inside := q.bucketAt(me, p); a.Action != "copy" && q.holdsSource(me, p) &&
			(!inside || slices.ContainsFunc(q.S3Targets, func(t S3Target) bool { return t.Folder == p })) {
			return nil, false, bad("В папке подключён бакет S3. Отключить его можно в разделе «Хранилище → Размещение»")
		}
		for i := range q.Files {
			if f := &q.Files[i]; f.live() && under(f.Name, p) && f.Owner == me {
				add(*f, path.Base(p)+strings.TrimPrefix(f.Name, p))
			}
		}
	}
	_, into := q.bucketAt(me, dest)
	into = into && (a.Action == "move" || a.Action == "copy")
	if remote == 0 && !into {
		return nil, false, nil
	}
	db := q.database
	forget := func() { // folders exist only in the list
		db.Folders = slices.DeleteFunc(slices.Clone(db.Folders), func(f Folder) bool {
			return f.Owner == me && slices.ContainsFunc(a.Folders, func(p string) bool { return under(f.Path, strings.Trim(p, "/")) })
		})
	}
	var list []transfer
	switch {
	case a.Action == "delete":
		if local > 0 {
			return nil, false, bad("Файлы S3 удаляются отдельно от остальных")
		}
		var gone []StoredFile
		for _, x := range files {
			if slices.ContainsFunc(q.Jobs, func(j Job) bool {
				return j.State == "pending" && slices.ContainsFunc(j.Attach, func(a Attachment) bool { return a.File == x.f.ID })
			}) {
				return nil, false, bad("Файл используется выполняющейся задачей")
			}
			gone = append(gone, x.f)
		}
		if err := q.deleteObjects(&db, gone, now); err != nil {
			return nil, false, err
		}
		forget()
	case a.Action == "rename":
		name := strings.TrimSpace(a.Name)
		if name == "" || strings.ContainsAny(name, "/\\\x00\n\r") || len(name) > 200 {
			return nil, false, bad("Имя до 200 символов без косой черты")
		}
		for _, x := range files {
			to := parentOf(x.f.Name) + "/" + name
			if len(a.Folders) == 1 {
				p := strings.Trim(a.Folders[0], "/")
				to = parentOf(p) + "/" + name + strings.TrimPrefix(x.f.Name, p)
			}
			list = append(list, transfer{x.f, to})
		}
		if err := q.sendToBuckets(&db, list, true, now); err != nil {
			return nil, false, err
		}
		forget()
	case into:
		for _, x := range files {
			list = append(list, transfer{x.f, dest + "/" + x.rest})
		}
		if err := q.sendToBuckets(&db, list, a.Action == "move", now); err != nil {
			return nil, false, err
		}
		if a.Action == "move" {
			forget()
		}
	case a.Action == "move":
		return nil, false, bad("Файлы S3 в кластер копируются, а не перемещаются")
	default:
		if local > 0 {
			return nil, false, bad("Файлы S3 копируются в кластер отдельно от остальных")
		}
		for _, x := range files {
			list = append(list, transfer{x.f, strings.TrimPrefix(dest+"/"+x.rest, "/")})
		}
		return true, true, q.takeIn(list, owner, now)
	}
	q.kickStorage()
	return true, true, q.save(db)
}
