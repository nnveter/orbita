package main

// External S3 buckets. A connection may serve in two ways, alone or together:
// its own files are a folder of the storage (s3source.go, s3bucket.go), and
// it keeps chunks of the cluster like a device. For the latter Main puts them in a
// bucket of any S3-compatible service (AWS, Yandex Object Storage, MinIO,
// Cloudflare R2, Backblaze B2…). Chunks are encrypted with keys of their own
// before they leave Main, so the provider sees ciphertext only. A bucket
// counts as a computer of its own, ranks after devices when copies are
// placed and receives copies from the repair pass, which knows the size and
// digest of a chunk before it streams it.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// S3Target is a bucket that keeps chunks. Secret is sealed with the
// administrator key, like GitHub tokens.
type S3Target struct {
	ID, Name                 string
	Endpoint, Region, Bucket string
	Prefix                   string `json:",omitempty"`
	AccessKey                string
	Secret                   string `json:",omitempty"`
	PathStyle                bool   `json:",omitempty"`
	Shared                   bool   `json:",omitempty"` // may keep users' chunks
	Drain                    bool   `json:",omitempty"`
	Maintenance              bool   `json:",omitempty"`
	MaintenanceUntil         int64  `json:",omitempty"`
	DiskMiB                  int    `json:",omitempty"` // 0: no limit
	Created                  int64
	LastError                string `json:",omitempty"`
	LastErrorAt, LastOK      int64  `json:",omitempty"`
	// NoStore: the bucket keeps no chunks of the cluster.
	NoStore bool `json:",omitempty"`
	// Folder of the administrator's storage where the files of the bucket
	// are, "" for none; FilePrefix is the folder of the bucket shown there.
	Folder     string `json:",omitempty"`
	FilePrefix string `json:",omitempty"`
	// Read, Write: what the cluster may do with those files. Replace also
	// lets it overwrite and delete them.
	Read, Write, Replace bool `json:",omitempty"`
	// ViaMain keeps devices from reaching the bucket themselves.
	ViaMain bool `json:",omitempty"`
	// Every is the minutes between looks at the list; 0: only by hand.
	Every int `json:",omitempty"`
	// Listed is the last full look at the bucket, ListError why the last one
	// failed, Skipped counts archived objects.
	Listed      int64  `json:",omitempty"`
	ListError   string `json:",omitempty"`
	ListErrorAt int64  `json:",omitempty"`
	Skipped     int    `json:",omitempty"`
}

// chunkBuckets are the connections that keep chunks.
func (db *database) chunkBuckets() []S3Target {
	return slices.DeleteFunc(slices.Clone(db.S3Targets), func(t S3Target) bool { return t.NoStore })
}

const s3HolderPrefix = "s3:"

func (t S3Target) holder() string { return s3HolderPrefix + t.Name }

// s3TargetOf finds the bucket behind a holder name. Called with q locked.
func (q *queue) s3TargetOf(holder string) (S3Target, bool) {
	if !strings.HasPrefix(holder, s3HolderPrefix) {
		return S3Target{}, false
	}
	i := slices.IndexFunc(q.S3Targets, func(t S3Target) bool { return !t.NoStore && t.holder() == holder })
	if i < 0 {
		return S3Target{}, false
	}
	return q.S3Targets[i], true
}

/* A small S3 client: path or virtual-host style, Signature V4, payload
   unsigned (HTTPS protects it, and chunks are encrypted anyway). */

type s3Remote struct {
	t      S3Target
	secret string
}

var s3HTTP = &http.Client{Timeout: 0}

func (q *queue) remote(t S3Target) s3Remote { return s3Remote{t, q.seal.open(t.Secret)} }

func (c s3Remote) objectURL(key string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(c.t.Endpoint, "/"))
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
		return nil, errors.New("адрес S3 должен начинаться с https://")
	}
	full := strings.Trim(c.t.Prefix, "/")
	if full != "" {
		full += "/"
	}
	full += key
	if c.t.PathStyle {
		u.Path = "/" + c.t.Bucket + "/" + full
	} else {
		u.Host = c.t.Bucket + "." + u.Host
		u.Path = "/" + full
	}
	u.RawPath = awsEncode(u.Path, false) // sent the way it is signed
	return u, nil
}

func (c s3Remote) region() string {
	if c.t.Region == "" {
		return "us-east-1"
	}
	return c.t.Region
}

func (c s3Remote) signingKey(date string) []byte {
	k := hmacSHA([]byte("AWS4"+c.secret), date[:8])
	for _, p := range []string{c.region(), "s3", "aws4_request"} {
		k = hmacSHA(k, p)
	}
	return k
}

// remoteError is a refusal of an S3 service.
type remoteError struct {
	code int
	text string // with the code of S3 first, e.g. "AccessDenied …"
}

func (e remoteError) Error() string { return e.text }

func (c s3Remote) do(ctx context.Context, method, key string, body io.Reader, size int64, headers map[string]string) (*http.Response, error) {
	u, err := c.objectURL(key)
	if err != nil {
		return nil, err
	}
	return c.send(ctx, method, u, body, size, headers)
}

// send signs a request, whose query must be canonical; without a key it asks
// as anybody may.
func (c s3Remote) send(ctx context.Context, method string, u *url.URL, body io.Reader, size int64, headers map[string]string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.ContentLength = size
	}
	now := time.Now().UTC()
	date := now.Format("20060102T150405Z")
	req.Header.Set("X-Amz-Date", date)
	req.Header.Set("X-Amz-Content-Sha256", "UNSIGNED-PAYLOAD")
	names := []string{"host", "x-amz-content-sha256", "x-amz-date"}
	for k, v := range headers {
		req.Header.Set(k, v)
		names = append(names, strings.ToLower(k))
	}
	slices.Sort(names)
	var canon strings.Builder
	for _, h := range names {
		v := req.Header.Get(h)
		if h == "host" {
			v = req.URL.Host
		}
		canon.WriteString(h + ":" + strings.TrimSpace(v) + "\n")
	}
	signed := strings.Join(names, ";")
	request := strings.Join([]string{method, awsEncode(req.URL.Path, false), u.RawQuery, canon.String(), signed, "UNSIGNED-PAYLOAD"}, "\n")
	scope := date[:8] + "/" + c.region() + "/s3/aws4_request"
	sig := hex.EncodeToString(hmacSHA(c.signingKey(date), "AWS4-HMAC-SHA256\n"+date+"\n"+scope+"\n"+sha256Hex([]byte(request))))
	if c.t.AccessKey != "" {
		req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s", c.t.AccessKey, scope, signed, sig))
	}
	resp, err := s3HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 600))
		resp.Body.Close()
		return nil, remoteError{resp.StatusCode, fmt.Sprintf("S3 ответил %s: %s", resp.Status, s3Message(string(msg)))}
	}
	return resp, nil
}

// s3Trouble says what is wrong with a service and what to do about it. The
// words of the service itself are for s3Detail.
func s3Trouble(err error) string {
	var own bad
	var refusal remoteError
	var name *net.DNSError
	var cert *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	var timeout net.Error
	var link *net.OpError
	var link2 *url.Error
	switch {
	case errors.As(err, &own):
		return string(own)
	case errors.As(err, &refusal):
		has := func(codes ...string) bool {
			return slices.ContainsFunc(codes, func(c string) bool { return strings.Contains(refusal.text, c) })
		}
		switch {
		case has("SignatureDoesNotMatch", "InvalidAccessKeyId", "InvalidSecurity"):
			return "S3 не принял ключ. Проверьте Access Key ID и Secret Access Key"
		case has("RequestTimeTooSkewed"):
			return "Время на сервере Main расходится со временем S3. Синхронизируйте часы сервера"
		case has("QuotaExceeded", "XMinioStorageFull", "InsufficientStorage"):
			return "В S3 закончилось место. Освободите его или увеличьте квоту"
		case has("NoSuchBucket"):
			return "Бакет не найден. Проверьте его имя и адрес сервиса"
		case has("PermanentRedirect", "AuthorizationHeaderMalformed", "IllegalLocationConstraint") || refusal.code/100 == 3:
			return "Бакет находится в другом регионе. Проверьте регион и адрес сервиса"
		case refusal.code == http.StatusForbidden || refusal.code == http.StatusUnauthorized:
			return "Не удалось открыть бакет. Проверьте его имя и права ключа"
		case refusal.code == http.StatusNotFound:
			return "Бакет или объект не найден. Проверьте имя бакета и адрес сервиса"
		case refusal.code == http.StatusTooManyRequests || has("SlowDown"):
			return "S3 временно ограничил число запросов. Повторите позже"
		case refusal.code >= 500:
			return "Сервис S3 временно недоступен. Повторите позже"
		}
		return fmt.Sprintf("S3 отклонил запрос (код %d). Проверьте параметры подключения", refusal.code)
	case errors.As(err, &name):
		return "Адрес S3 не найден. Проверьте имя сервера в адресе сервиса"
	case errors.As(err, &cert), errors.As(err, &record), err != nil && strings.Contains(err.Error(), "server gave HTTP response to HTTPS client"):
		return "Не удалось установить защищённое соединение с S3. Проверьте протокол в адресе и сертификат сервиса"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return "S3 не ответил вовремя. Проверьте адрес сервиса и сетевое подключение Main"
	case errors.As(err, &link), errors.As(err, &link2):
		return "Не удалось подключиться к S3. Проверьте адрес и порт сервиса"
	}
	return clipName(oneLine(err.Error()), 300) // our own words
}

// s3Detail is the technical reason, without addresses of requests: they carry
// parameters nobody needs to see.
func s3Detail(err error) string {
	var request *url.Error
	var refusal remoteError
	switch {
	case errors.As(err, &refusal):
		return clipName(oneLine(refusal.text), 300)
	case errors.As(err, &request):
		return clipName(oneLine(request.Err.Error()), 300)
	case err == nil || s3Trouble(err) == err.Error():
		return ""
	}
	return clipName(oneLine(err.Error()), 300)
}

// detailed is a refusal in plain words with the technical reason beside it.
type detailed struct {
	bad
	Detail string
}

func (d detailed) Unwrap() error { return d.bad }

// s3Message pulls the code and message out of an S3 error document.
func s3Message(doc string) string {
	pick := func(tag string) string {
		_, rest, ok := strings.Cut(doc, "<"+tag+">")
		if !ok {
			return ""
		}
		v, _, _ := strings.Cut(rest, "</"+tag+">")
		return v
	}
	if code := pick("Code"); code != "" {
		return strings.TrimSpace(code + " " + pick("Message"))
	}
	return strings.TrimSpace(oneLine(doc))
}

func (c s3Remote) put(ctx context.Context, key string, body io.Reader, size int64) error {
	resp, err := c.do(ctx, "PUT", key, body, size, nil)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

func (c s3Remote) get(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	resp, err := c.do(ctx, "GET", key, nil, 0, map[string]string{"Range": fmt.Sprintf("bytes=%d-%d", offset, offset+length-1)})
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

func (c s3Remote) del(ctx context.Context, key string) error {
	resp, err := c.do(ctx, "DELETE", key, nil, 0, nil)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// probe writes, reads back and deletes a small object.
func (c s3Remote) probe(ctx context.Context) error {
	key := "orbita-check-" + strings.ToLower(rand.Text()[:10])
	data := []byte("orbita storage check\n")
	if err := c.put(ctx, key, strings.NewReader(string(data)), int64(len(data))); err != nil {
		return err
	}
	rd, err := c.get(ctx, key, 0, int64(len(data)))
	if err != nil {
		return err
	}
	got, _ := io.ReadAll(rd)
	rd.Close()
	if string(got) != string(data) {
		return errors.New("прочитанные данные не совпадают с записанными")
	}
	return c.del(ctx, key)
}

/* Storage operations on a bucket */

// s3Holders lists buckets that may keep chunks of owner. Called with q
// locked.
func (q *queue) s3Holders(owner string, needMiB int, exclude []string, used map[string]bool) []holder {
	stored := q.storedBy()
	var out []holder
	for _, t := range q.chunkBuckets() {
		name := t.holder()
		if t.Drain || q.resting(name) || slices.Contains(exclude, name) || owner != "" && !t.Shared || used[q.machineOf(name)] {
			continue
		}
		free := 1 << 30
		if t.DiskMiB > 0 {
			free = t.DiskMiB - stored[name]
		}
		if free >= needMiB {
			out = append(out, holder{"", name, q.machineOf(name), free})
		}
	}
	return out
}

// copyToS3 streams a chunk into a bucket.
func (q *queue) copyToS3(name, digest string) error {
	q.Lock()
	t, ok := q.s3TargetOf(name)
	q.Unlock()
	if !ok {
		return errors.New("хранилище S3 удалено")
	}
	src, size, err := q.openBlob(digest, "", 0, 0)
	if err != nil {
		return fmt.Errorf("%w: %w", errSource, err)
	}
	defer src.Close()
	h := sha256.New()
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	err = q.remote(t).put(ctx, digest, io.TeeReader(q.limitRepair(src), h), size)
	if err == nil && hex.EncodeToString(h.Sum(nil)) != digest {
		err = fmt.Errorf("%w: данные куска не совпали с контрольной суммой", errSource)
		q.remote(t).del(ctx, digest)
	}
	q.noteS3(t.ID, err)
	if err != nil {
		return err
	}
	return q.addHolder(digest, name)
}

// openFromS3 reads part of a chunk from a bucket.
func (q *queue) openFromS3(name, digest string, offset, length int64) (io.ReadCloser, error) {
	q.Lock()
	t, ok := q.s3TargetOf(name)
	q.Unlock()
	if !ok {
		return nil, errors.New("хранилище S3 удалено")
	}
	rd, err := q.remote(t).get(context.Background(), digest, offset, length)
	q.noteS3(t.ID, err)
	return rd, err
}

func (q *queue) deleteFromS3(name, digest string) error {
	q.Lock()
	t, ok := q.s3TargetOf(name)
	q.Unlock()
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err := q.remote(t).del(ctx, digest)
	q.noteS3(t.ID, err)
	return err
}

// verifyS3 reads a copy back and compares it with its name.
func (q *queue) verifyS3(name, digest string) (bool, error) {
	q.Lock()
	b := q.Blobs[digest]
	q.Unlock()
	rd, err := q.openFromS3(name, digest, 0, b.Size)
	if err != nil {
		if strings.Contains(err.Error(), "NoSuchKey") || strings.Contains(err.Error(), "404") {
			return false, nil
		}
		return false, err
	}
	defer rd.Close()
	h := sha256.New()
	if _, err := io.Copy(h, rd); err != nil {
		return false, err
	}
	return hex.EncodeToString(h.Sum(nil)) == digest, nil
}

// noteS3 remembers the last error of a bucket for the panel; a success
// clears it after a while.
func (q *queue) noteS3(id string, err error) {
	q.Lock()
	defer q.Unlock()
	i := slices.IndexFunc(q.S3Targets, func(t S3Target) bool { return t.ID == id })
	if i < 0 {
		return
	}
	t := q.S3Targets[i]
	now := time.Now().Unix()
	if err != nil {
		if t.LastError != s3Trouble(err) || now-t.LastErrorAt > 600 {
			log.Printf("S3 %s: %s", t.Name, s3Detail(err))
		}
		t.LastError, t.LastErrorAt = s3Trouble(err), now
	} else if now-t.LastOK < 60 && t.LastError == "" {
		return // nothing new worth a save
	} else {
		t.LastOK = now
		if now-t.LastErrorAt > 300 {
			t.LastError = ""
		}
	}
	db := q.database
	db.S3Targets = slices.Clone(q.S3Targets)
	db.S3Targets[i] = t
	q.save(db)
}

/* Administration */

type s3TargetView struct {
	S3Target
	Store             bool // keeps chunks
	StoredMiB, Chunks int
	Files             int
	Bytes             int64
	Busy, Direct      bool   `json:",omitempty"`
	Pending, Failed   int    `json:",omitempty"` // copies and deletions
	FailedText        string `json:",omitempty"`
}

// s3TargetViews lists connections without secrets. Called with q locked.
func (q *queue) s3TargetViews() []s3TargetView {
	stored := q.storedBy()
	out := []s3TargetView{}
	at := map[string]int{}
	files := false
	for i, t := range q.S3Targets {
		n := 0
		if idx := q.catalog.holders[t.holder()]; idx != nil && !t.NoStore {
			n = len(idx.pos)
		}
		t.Secret, t.Maintenance = "", q.resting(t.holder())
		t.AccessKey = maskKey(t.AccessKey)
		t.Drain = t.Drain && !t.NoStore
		at[t.ID] = i
		files = files || t.Folder != ""
		out = append(out, s3TargetView{S3Target: t, Store: !t.NoStore, StoredMiB: stored[t.holder()], Chunks: n, Busy: q.listingNow[t.ID], Direct: t.direct()})
	}
	if files {
		for i := range q.Files {
			if r := q.Files[i].Remote; r != nil {
				if k, ok := at[r.Source]; ok {
					out[k].Files++
					out[k].Bytes += q.Files[i].Size
				}
			}
		}
	}
	for _, o := range q.S3Ops {
		if k, ok := at[o.Target]; ok {
			if out[k].Pending++; o.Error != "" && o.Tries >= s3OpTries {
				out[k].Pending--
				out[k].Failed++
				out[k].FailedText = o.Error
			}
		}
	}
	return out
}

// maskKey shows enough of an identifier to tell it from another.
func maskKey(id string) string {
	switch r := []rune(id); {
	case id == "":
		return ""
	case len(r) < 12:
		return "••••••••"
	default:
		return string(r[:4]) + "••••••••" + string(r[len(r)-4:])
	}
}

// saveS3Target checks a connection for what it is meant to do and saves it.
// An empty secret on an existing one keeps the old, and so does an identifier
// that comes back masked.
func (q *queue) saveS3Target(in S3Target, now time.Time) (any, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.Endpoint = strings.TrimRight(strings.TrimSpace(in.Endpoint), "/")
	in.Bucket, in.Region, in.AccessKey = strings.TrimSpace(in.Bucket), strings.TrimSpace(in.Region), strings.TrimSpace(in.AccessKey)
	in.Prefix, in.FilePrefix = strings.Trim(strings.TrimSpace(in.Prefix), "/"), strings.Trim(strings.TrimSpace(in.FilePrefix), "/")
	files := in.Read || in.Write
	in.Replace = in.Replace && in.Write
	if !safeName.MatchString(in.Name) {
		return nil, badAt("Name", "Название: буквы, цифры, точки, дефисы и подчёркивания")
	}
	if in.Endpoint == "" || in.Bucket == "" || strings.ContainsAny(in.Bucket, "/ ?#") || in.DiskMiB < 0 {
		return nil, badAt("Bucket", "Укажите адрес сервиса и бакет")
	}
	if in.NoStore && !files {
		return nil, bad("Выберите назначение: чтение, запись или хранилище кластера")
	}
	if in.Every < 0 || in.Every > 7*24*60 || in.Every > 0 && in.Every < 5 {
		return nil, badAt("Every", "Обновление списка — от 5 минут до 7 дней; 0 — только вручную")
	}
	if !files {
		in.Folder, in.FilePrefix = "", ""
	} else {
		folder, ok := cleanStorePath(strings.TrimPrefix(in.Folder, "folder:"))
		if !ok || folder == "" {
			return nil, badAt("Folder", "Укажите папку хранилища, в которой появятся файлы бакета")
		}
		in.Folder = folder
	}
	q.Lock()
	var old *S3Target
	for i := range q.S3Targets {
		t := q.S3Targets[i]
		if t.ID == in.ID {
			old = &t
			if in.AccessKey == maskKey(t.AccessKey) {
				in.AccessKey = t.AccessKey
			}
		} else if t.Name == in.Name {
			q.Unlock()
			return nil, badAt("Name", "Подключение с таким названием уже есть")
		}
	}
	err := func() error {
		if in.ID != "" && old == nil {
			return bad("Подключение не найдено")
		}
		if old != nil {
			if !old.NoStore && q.storedBy()[old.holder()] > 0 && (old.Name != in.Name || in.NoStore || old.Bucket != in.Bucket || old.Prefix != in.Prefix) {
				return bad("В бакете хранятся данные кластера: название, бакет и роль хранилища можно изменить после вывода данных")
			}
			if old.Folder != "" && old.Folder == in.Folder && old.Bucket == in.Bucket && old.FilePrefix == in.FilePrefix {
				return nil
			}
			if old.Folder != "" && q.sourceBusy(*old) != "" {
				return bad("Папка бакета используется выполняющейся задачей «" + q.sourceBusy(*old) + "»")
			}
		}
		if in.Folder == "" {
			return nil
		}
		return q.freeForSource(in.Folder, in.ID)
	}()
	secret := in.Secret
	if secret == "" && old != nil && in.AccessKey == old.AccessKey {
		secret = q.seal.open(old.Secret)
	}
	q.Unlock()
	if err != nil {
		return nil, err
	}
	if (in.AccessKey == "") != (secret == "") || in.AccessKey == "" && (in.Write || !in.NoStore) {
		return nil, badAt("Secret", "Укажите оба ключа; без ключей доступно только чтение открытого бакета")
	}
	if err := q.checkS3(in, secret); err != nil {
		log.Printf("S3 %s is not connected: %s", in.Name, s3Detail(err))
		return nil, err
	}
	q.Lock()
	defer q.Unlock()
	if in.Folder != "" && (old == nil || old.Folder != in.Folder) {
		if err := q.freeForSource(in.Folder, in.ID); err != nil { // taken while the bucket was checked
			return nil, err
		}
	}
	in.Secret = ""
	if secret != "" {
		in.Secret = q.seal.seal(secret)
	}
	in.LastOK, in.LastError = now.Unix(), ""
	db := q.database
	db.S3Targets = slices.Clone(q.S3Targets)
	if old == nil {
		in.ID, in.Created = rand.Text(), now.Unix()
		in.Listed, in.ListError, in.ListErrorAt, in.Skipped = 0, "", 0, 0
		db.S3Targets = append(db.S3Targets, in)
	} else {
		in.Created, in.Drain, in.Maintenance, in.MaintenanceUntil = old.Created, old.Drain, old.Maintenance, old.MaintenanceUntil
		in.Listed, in.ListError, in.ListErrorAt, in.Skipped = old.Listed, "", 0, old.Skipped
		if old.Folder != "" && (old.Folder != in.Folder || old.Bucket != in.Bucket || old.FilePrefix != in.FilePrefix) {
			q.forgetFiles(&db, *old)
			in.Listed = 0
		}
		for i := range db.S3Targets {
			if db.S3Targets[i].ID == in.ID {
				db.S3Targets[i] = in
			}
		}
	}
	// 1.9 knows nothing of buckets that keep no chunks: gone back to, it would
	// write into this one. It leaves alone what is marked as drained.
	at := slices.IndexFunc(db.S3Targets, func(t S3Target) bool { return t.ID == in.ID })
	if in.NoStore || old == nil || old.NoStore {
		db.S3Targets[at].Drain = in.NoStore
	}
	if in.Folder != "" && !slices.ContainsFunc(db.Folders, func(f Folder) bool { return f.Owner == "" && f.Path == in.Folder }) {
		db.Folders = append(slices.Clone(db.Folders), Folder{Path: in.Folder, Created: now.Unix()})
	}
	if err := q.save(db); err != nil {
		return nil, err
	}
	q.kickStorage()
	if in.Read {
		go q.refreshSource(in.ID, now)
	}
	in.Secret, in.AccessKey = "", maskKey(in.AccessKey)
	return in, nil
}

// checkS3 tries exactly what the connection will do, and leaves nothing.
func (q *queue) checkS3(t S3Target, secret string) error {
	no := func(what string, err error) error {
		return detailed{bad("Проверка не прошла" + what + ". " + s3Trouble(err)), s3Detail(err)}
	}
	if t.Read {
		if err := t.fileRemote(secret).check(t.keys()); err != nil {
			return no("", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if t.Write {
		if err := t.fileRemote(secret).checkWrite(ctx, t.keys()); err != nil {
			return no(": запись файлов недоступна", err)
		}
		if !t.Replace {
			if err := q.addsOnly(ctx, t, t.fileRemote(secret)); err != nil {
				return err
			}
		}
	}
	if !t.NoStore {
		if err := (s3Remote{t, secret}).probe(ctx); err != nil {
			return no(": хранилище кластера недоступно", err)
		}
	}
	return nil
}

// s3TargetAction drains, returns or removes a connection; one that still
// keeps chunks must be freed first. Its own files stay in the bucket. Called
// with q locked.
func (q *queue) s3TargetAction(id, action string) (any, error) {
	i := slices.IndexFunc(q.S3Targets, func(t S3Target) bool { return t.ID == id })
	if i < 0 {
		return nil, bad("Подключение S3 не найдено")
	}
	t := q.S3Targets[i]
	db := q.database
	db.S3Targets = slices.Clone(q.S3Targets)
	switch action {
	case "drain", "undrain":
		db.S3Targets[i].Drain = action == "drain"
	case "delete":
		if !t.NoStore && q.storedBy()[t.holder()] > 0 {
			return nil, bad("В бакете остались данные кластера: сначала освободите его и дождитесь переноса")
		}
		if name := q.sourceBusy(t); name != "" {
			return nil, bad("Папка бакета используется выполняющейся задачей «" + name + "»")
		}
		if t.Folder != "" {
			q.forgetFiles(&db, t)
		}
		db.S3Ops = slices.DeleteFunc(slices.Clone(q.S3Ops), func(o s3Op) bool { return o.Target == id })
		db.S3Targets = slices.Delete(db.S3Targets, i, i+1)
	}
	err := q.save(db)
	q.kickStorage()
	return true, err
}
