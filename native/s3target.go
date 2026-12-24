package main

// External S3 buckets as storage devices. Main keeps copies of chunks in a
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
	"encoding/hex"
	"errors"
	"fmt"
	"io"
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
}

const s3HolderPrefix = "s3:"

func (t S3Target) holder() string { return s3HolderPrefix + t.Name }

// s3TargetOf finds the bucket behind a holder name. Called with q locked.
func (q *queue) s3TargetOf(holder string) (S3Target, bool) {
	if !strings.HasPrefix(holder, s3HolderPrefix) {
		return S3Target{}, false
	}
	i := slices.IndexFunc(q.S3Targets, func(t S3Target) bool { return t.holder() == holder })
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
	return u, nil
}

func (c s3Remote) do(ctx context.Context, method, key string, body io.Reader, size int64, headers map[string]string) (*http.Response, error) {
	u, err := c.objectURL(key)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.ContentLength = size
	}
	region := c.t.Region
	if region == "" {
		region = "us-east-1"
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
	request := strings.Join([]string{method, awsEncode(req.URL.Path, false), "", canon.String(), signed, "UNSIGNED-PAYLOAD"}, "\n")
	scope := date[:8] + "/" + region + "/s3/aws4_request"
	k := hmacSHA([]byte("AWS4"+c.secret), date[:8])
	for _, p := range []string{region, "s3", "aws4_request"} {
		k = hmacSHA(k, p)
	}
	sig := hex.EncodeToString(hmacSHA(k, "AWS4-HMAC-SHA256\n"+date+"\n"+scope+"\n"+sha256Hex([]byte(request))))
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s", c.t.AccessKey, scope, signed, sig))
	resp, err := s3HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 600))
		resp.Body.Close()
		return nil, fmt.Errorf("S3 ответил %s: %s", resp.Status, s3Message(string(msg)))
	}
	return resp, nil
}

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
	for _, t := range q.S3Targets {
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
		t.LastError, t.LastErrorAt = oneLine(err.Error()), now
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
	ID, Name, Endpoint, Region, Bucket, Prefix, AccessKey string
	PathStyle, Shared, Drain, Maintenance                 bool
	MaintenanceUntil                                      int64
	DiskMiB, StoredMiB, Chunks                            int
	LastError                                             string
	LastErrorAt, LastOK                                   int64
}

// s3TargetViews lists buckets without secrets. Called with q locked.
func (q *queue) s3TargetViews() []s3TargetView {
	stored := q.storedBy()
	out := []s3TargetView{}
	for _, t := range q.S3Targets {
		n := 0
		if idx := q.catalog.holders[t.holder()]; idx != nil {
			n = len(idx.pos)
		}
		out = append(out, s3TargetView{ID: t.ID, Name: t.Name, Endpoint: t.Endpoint, Region: t.Region, Bucket: t.Bucket, Prefix: t.Prefix, AccessKey: t.AccessKey,
			PathStyle: t.PathStyle, Shared: t.Shared, Drain: t.Drain, Maintenance: q.resting(t.holder()), MaintenanceUntil: t.MaintenanceUntil,
			DiskMiB: t.DiskMiB, StoredMiB: stored[t.holder()], Chunks: n, LastError: t.LastError, LastErrorAt: t.LastErrorAt, LastOK: t.LastOK})
	}
	return out
}

// saveS3Target checks a bucket by writing to it and saves it. An empty
// secret on an existing bucket keeps the old one.
func (q *queue) saveS3Target(in S3Target) (any, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.Endpoint = strings.TrimRight(strings.TrimSpace(in.Endpoint), "/")
	in.Bucket, in.Region, in.AccessKey = strings.TrimSpace(in.Bucket), strings.TrimSpace(in.Region), strings.TrimSpace(in.AccessKey)
	in.Prefix = strings.Trim(strings.TrimSpace(in.Prefix), "/")
	if !safeName.MatchString(in.Name) {
		return nil, bad("Название: латинские буквы, цифры, точки, дефисы и подчёркивания")
	}
	if in.Bucket == "" || in.AccessKey == "" || in.DiskMiB < 0 {
		return nil, bad("Укажите адрес, бакет и ключ доступа")
	}
	q.Lock()
	var old *S3Target
	for i := range q.S3Targets {
		t := &q.S3Targets[i]
		if t.ID == in.ID {
			old = t
		} else if t.Name == in.Name {
			q.Unlock()
			return nil, bad("Хранилище с таким названием уже есть")
		}
	}
	secret := in.Secret
	if secret == "" && old != nil {
		secret = q.seal.open(old.Secret)
	}
	if old != nil && old.Name != in.Name && q.storedBy()[old.holder()] > 0 {
		q.Unlock()
		return nil, bad("Нельзя переименовать хранилище, в котором есть данные")
	}
	q.Unlock()
	if secret == "" {
		return nil, bad("Укажите секретный ключ")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := (s3Remote{in, secret}).probe(ctx); err != nil {
		return nil, bad("Проверка не прошла: " + err.Error())
	}
	q.Lock()
	defer q.Unlock()
	in.Secret = q.seal.seal(secret)
	in.LastOK, in.LastError = time.Now().Unix(), ""
	db := q.database
	db.S3Targets = slices.Clone(q.S3Targets)
	if old == nil {
		in.ID, in.Created = rand.Text(), time.Now().Unix()
		db.S3Targets = append(db.S3Targets, in)
	} else {
		in.Created, in.Drain, in.Maintenance, in.MaintenanceUntil = old.Created, old.Drain, old.Maintenance, old.MaintenanceUntil
		for i := range db.S3Targets {
			if db.S3Targets[i].ID == in.ID {
				db.S3Targets[i] = in
			}
		}
	}
	err := q.save(db)
	q.kickStorage()
	return s3TargetView{ID: in.ID, Name: in.Name}, err
}

// s3TargetAction drains, returns or removes a bucket; a bucket that still
// keeps chunks must be freed first. Called with q locked.
func (q *queue) s3TargetAction(id, action string) (any, error) {
	i := slices.IndexFunc(q.S3Targets, func(t S3Target) bool { return t.ID == id })
	if i < 0 {
		return nil, bad("Хранилище S3 не найдено")
	}
	db := q.database
	db.S3Targets = slices.Clone(q.S3Targets)
	switch action {
	case "drain", "undrain":
		db.S3Targets[i].Drain = action == "drain"
	case "delete":
		if q.storedBy()[q.S3Targets[i].holder()] > 0 {
			return nil, bad("В хранилище остались данные: сначала освободите его и дождитесь переноса")
		}
		db.S3Targets = slices.Delete(db.S3Targets, i, i+1)
	}
	err := q.save(db)
	q.kickStorage()
	return true, err
}
