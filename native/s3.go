package main

// An S3-compatible API over the storage, so that aws, rclone, s3cmd, boto3,
// minio-go and backup tools work with Orbita. Path-style addressing:
// http://main/BUCKET/KEY; a request is told by its signature. A bucket is a top-level
// folder of the key's owner. Requests are signed with AWS Signature V4 by
// keys made in the panel.

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// S3Key is an access key for the S3 API; Owner "" is the administrator.
type S3Key struct {
	ID, Secret, Owner, Name string
	Created                 int64
}

// S3Upload is a multipart upload in progress.
type S3Upload struct {
	ID, Owner, Name string
	Encrypted       bool `json:",omitempty"`
	Created         int64
	Parts           []S3Part `json:",omitempty"`
}

type S3Part struct {
	N      int
	Chunks []string
	Sizes  []int64
	Size   int64
	ETag   string
}

const (
	s3NS        = "http://s3.amazonaws.com/doc/2006-03-01/"
	s3UploadAge = 7 * 24 * time.Hour
	s3Skew      = 15 * time.Minute
)

// isS3 tells S3 requests from the panel's: they carry a SigV4 signature.
func isS3(r *http.Request) bool {
	q := r.URL.Query()
	return strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") || q.Get("X-Amz-Algorithm") == "AWS4-HMAC-SHA256" ||
		q.Has("AWSAccessKeyId") && q.Has("Signature") && q.Has("Expires")
}

type s3Error struct {
	status        int
	Code, Message string
}

func (e s3Error) Error() string { return e.Message }

var (
	errS3Denied   = s3Error{403, "AccessDenied", "Access denied"}
	errS3NoKey    = s3Error{404, "NoSuchKey", "The specified key does not exist."}
	errS3NoBucket = s3Error{404, "NoSuchBucket", "The specified bucket does not exist."}
	errS3NoUpload = s3Error{404, "NoSuchUpload", "The specified multipart upload does not exist."}
)

func s3Bad(msg string) s3Error { return s3Error{400, "InvalidRequest", msg} }

func s3Fail(w http.ResponseWriter, r *http.Request, err error) {
	var e s3Error
	if !errors.As(err, &e) {
		var b bad
		if errors.As(err, &b) {
			e = s3Error{400, "InvalidRequest", string(b)}
			if strings.Contains(string(b), "лимит") {
				e = s3Error{403, "QuotaExceeded", string(b)}
			}
		} else {
			e = s3Error{500, "InternalError", err.Error()}
		}
	}
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(e.status)
	if r.Method == "HEAD" {
		return
	}
	xml.NewEncoder(w).Encode(struct {
		XMLName       xml.Name `xml:"Error"`
		Code, Message string
		Resource      string
		RequestId     string
	}{Code: e.Code, Message: e.Message, Resource: r.URL.Path, RequestId: rand.Text()[:16]})
}

func s3XML(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/xml")
	io.WriteString(w, xml.Header)
	xml.NewEncoder(w).Encode(v)
}

/* Signature V4 */

// awsEncode escapes like AWS: everything but unreserved characters.
func awsEncode(s string, slash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~' || c == '/' && !slash {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func hmacSHA(key []byte, s string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(s))
	return m.Sum(nil)
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// s3Signed is what a verified request carries on: who signed it and how
// its body is protected.
type s3Signed struct {
	key        S3Key
	payload    string // the x-amz-content-sha256 value
	signingKey []byte
	date       string // yyyymmddThhmmssZ
	scope      string
	signature  string
}

// s3VerifyV2 checks a presigned URL of the older Signature V2, which some
// tools still make by default; only reading is allowed with it. Called with
// q locked.
func (q *queue) s3VerifyV2(r *http.Request, now time.Time) (s3Signed, error) {
	query := r.URL.Query()
	exp, err := strconv.ParseInt(query.Get("Expires"), 10, 64)
	if err != nil || now.Unix() > exp || exp > now.Add(7*24*time.Hour).Unix() {
		return s3Signed{}, s3Error{403, "AccessDenied", "Request has expired"}
	}
	if r.Method != "GET" && r.Method != "HEAD" {
		return s3Signed{}, s3Error{403, "AccessDenied", "Signature V2 links may only read"}
	}
	i := slices.IndexFunc(q.S3Keys, func(k S3Key) bool {
		return subtle.ConstantTimeCompare([]byte(k.ID), []byte(query.Get("AWSAccessKeyId"))) == 1
	})
	if i < 0 {
		return s3Signed{}, s3Error{403, "InvalidAccessKeyId", "The access key does not exist."}
	}
	key := q.S3Keys[i]
	if key.Owner != "" {
		if t := q.tenant(key.Owner); t == nil || t.Suspended || !t.can(accessStorage) {
			return s3Signed{}, errS3Denied
		}
	}
	resource := awsEncode(r.URL.Path, false)
	var subs []string
	for _, k := range []string{"response-cache-control", "response-content-disposition", "response-content-encoding", "response-content-language", "response-content-type", "response-expires", "versionId"} {
		if query.Has(k) {
			subs = append(subs, k+"="+query.Get(k))
		}
	}
	if len(subs) > 0 {
		resource += "?" + strings.Join(subs, "&")
	}
	toSign := r.Method + "\n\n\n" + query.Get("Expires") + "\n" + resource
	m := hmac.New(sha1.New, []byte(key.Secret))
	m.Write([]byte(toSign))
	if subtle.ConstantTimeCompare([]byte(base64.StdEncoding.EncodeToString(m.Sum(nil))), []byte(query.Get("Signature"))) != 1 {
		return s3Signed{}, s3Error{403, "SignatureDoesNotMatch", "The request signature we calculated does not match the signature you provided."}
	}
	return s3Signed{key: key, payload: "UNSIGNED-PAYLOAD"}, nil
}

// s3Verify checks a SigV4 signature in the Authorization header or in the
// query (presigned URLs). Called with q locked.
func (q *queue) s3Verify(r *http.Request, now time.Time) (s3Signed, error) {
	var cred, signed, sig, date string
	query := r.URL.Query()
	presigned := query.Get("X-Amz-Algorithm") != ""
	if presigned {
		cred, signed, sig, date = query.Get("X-Amz-Credential"), query.Get("X-Amz-SignedHeaders"), query.Get("X-Amz-Signature"), query.Get("X-Amz-Date")
	} else {
		auth, ok := strings.CutPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ")
		if !ok {
			return s3Signed{}, s3Error{403, "AccessDenied", "Requests must be signed with AWS Signature Version 4"}
		}
		for _, part := range strings.Split(auth, ",") {
			k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
			switch k {
			case "Credential":
				cred = v
			case "SignedHeaders":
				signed = v
			case "Signature":
				sig = v
			}
		}
		date = r.Header.Get("X-Amz-Date")
		if date == "" {
			if t, err := http.ParseTime(r.Header.Get("Date")); err == nil {
				date = t.UTC().Format("20060102T150405Z")
			}
		}
	}
	scopeParts := strings.Split(cred, "/")
	if len(scopeParts) != 5 || scopeParts[4] != "aws4_request" || sig == "" || signed == "" {
		return s3Signed{}, s3Error{403, "AuthorizationHeaderMalformed", "Malformed credential"}
	}
	t, err := time.Parse("20060102T150405Z", date)
	if err != nil || !strings.HasPrefix(date, scopeParts[1]) {
		return s3Signed{}, s3Error{403, "AccessDenied", "Bad request date"}
	}
	if presigned {
		exp, _ := strconv.Atoi(query.Get("X-Amz-Expires"))
		if exp <= 0 || exp > 7*86400 || now.After(t.Add(time.Duration(exp)*time.Second)) || t.After(now.Add(s3Skew)) {
			return s3Signed{}, s3Error{403, "AccessDenied", "Request has expired"}
		}
	} else if d := now.Sub(t); d > s3Skew || d < -s3Skew {
		return s3Signed{}, s3Error{403, "RequestTimeTooSkewed", "The difference between the request time and the server's time is too large."}
	}
	i := slices.IndexFunc(q.S3Keys, func(k S3Key) bool { return subtle.ConstantTimeCompare([]byte(k.ID), []byte(scopeParts[0])) == 1 })
	if i < 0 {
		return s3Signed{}, s3Error{403, "InvalidAccessKeyId", "The access key does not exist."}
	}
	key := q.S3Keys[i]
	if key.Owner != "" {
		if t := q.tenant(key.Owner); t == nil || t.Suspended || !t.can(accessStorage) {
			return s3Signed{}, errS3Denied
		}
	}

	payload := r.Header.Get("X-Amz-Content-Sha256")
	if presigned || payload == "" {
		payload = "UNSIGNED-PAYLOAD"
	}
	// The canonical request.
	var qs []string
	for k, vs := range query {
		if presigned && k == "X-Amz-Signature" {
			continue
		}
		for _, v := range vs {
			qs = append(qs, awsEncode(k, true)+"="+awsEncode(v, true))
		}
	}
	sort.Strings(qs)
	var headers strings.Builder
	for _, h := range strings.Split(signed, ";") {
		var v string
		if h == "host" {
			v = r.Host
		} else {
			vals := r.Header.Values(h)
			for i := range vals {
				vals[i] = strings.Join(strings.Fields(vals[i]), " ")
			}
			v = strings.Join(vals, ",")
		}
		headers.WriteString(h + ":" + v + "\n")
	}
	canonical := strings.Join([]string{r.Method, awsEncode(r.URL.Path, false), strings.Join(qs, "&"), headers.String(), signed, payload}, "\n")
	scope := strings.Join(scopeParts[1:], "/")
	toSign := "AWS4-HMAC-SHA256\n" + date + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
	k := hmacSHA([]byte("AWS4"+key.Secret), scopeParts[1])
	for _, p := range scopeParts[2:] {
		k = hmacSHA(k, p)
	}
	want := hex.EncodeToString(hmacSHA(k, toSign))
	if subtle.ConstantTimeCompare([]byte(want), []byte(sig)) != 1 {
		return s3Signed{}, s3Error{403, "SignatureDoesNotMatch", "The request signature we calculated does not match the signature you provided."}
	}
	return s3Signed{key: key, payload: payload, signingKey: k, date: date, scope: scope, signature: sig}, nil
}

// s3Body returns the object bytes of a request: aws-chunked bodies are
// unwrapped with their chunk signatures checked, and a declared SHA-256 of
// the body is checked at its end, failing the upload before it commits.
func s3Body(r *http.Request, s s3Signed) (io.Reader, int64, error) {
	size := r.ContentLength
	if strings.HasPrefix(s.payload, "STREAMING-") {
		n, err := strconv.ParseInt(r.Header.Get("X-Amz-Decoded-Content-Length"), 10, 64)
		if err != nil {
			n = -1
		}
		c := &awsChunked{br: bufio.NewReaderSize(r.Body, 64<<10), signed: strings.HasPrefix(s.payload, "STREAMING-AWS4-HMAC-SHA256-PAYLOAD"), s: s, prev: s.signature}
		return c, n, nil
	}
	if s.payload == "UNSIGNED-PAYLOAD" {
		return r.Body, size, nil
	}
	want, err := hex.DecodeString(s.payload)
	if err != nil || len(want) != 32 {
		return nil, 0, s3Error{400, "InvalidArgument", "Bad x-amz-content-sha256"}
	}
	return &hashCheck{r: r.Body, h: sha256.New(), want: want}, size, nil
}

type hashCheck struct {
	r    io.Reader
	h    hash.Hash
	want []byte
}

func (c *hashCheck) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.h.Write(p[:n])
	if err == io.EOF && !bytes.Equal(c.h.Sum(nil), c.want) {
		return n, s3Error{400, "XAmzContentSHA256Mismatch", "The provided 'x-amz-content-sha256' header does not match what was computed."}
	}
	return n, err
}

// awsChunked decodes "size;chunk-signature=sig\r\ndata\r\n" frames ending
// with a zero frame and optional trailers.
type awsChunked struct {
	br     *bufio.Reader
	signed bool
	s      s3Signed
	prev   string
	left   []byte
	done   bool
}

func (c *awsChunked) Read(p []byte) (int, error) {
	for len(c.left) == 0 {
		if c.done {
			return 0, io.EOF
		}
		line, err := c.br.ReadString('\n')
		if err != nil {
			return 0, s3Bad("truncated aws-chunked body")
		}
		head, ext, _ := strings.Cut(strings.TrimRight(line, "\r\n"), ";")
		n, err := strconv.ParseInt(head, 16, 64)
		if err != nil || n < 0 || n > 64<<20 {
			return 0, s3Bad("bad aws-chunked frame")
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(c.br, data); err != nil {
			return 0, s3Bad("truncated aws-chunked body")
		}
		if c.signed {
			sig, _ := strings.CutPrefix(ext, "chunk-signature=")
			toSign := "AWS4-HMAC-SHA256-PAYLOAD\n" + c.s.date + "\n" + c.s.scope + "\n" + c.prev + "\n" + sha256Hex(nil) + "\n" + sha256Hex(data)
			want := hex.EncodeToString(hmacSHA(c.s.signingKey, toSign))
			if subtle.ConstantTimeCompare([]byte(want), []byte(sig)) != 1 {
				return 0, s3Error{403, "SignatureDoesNotMatch", "Chunk signature mismatch"}
			}
			c.prev = sig
		}
		if n == 0 {
			c.done = true
			// Trailers (checksums) up to an empty line or the end.
			for {
				l, err := c.br.ReadString('\n')
				if err != nil || strings.TrimSpace(l) == "" {
					break
				}
			}
			return 0, io.EOF
		}
		// CRLF after the data.
		c.br.ReadString('\n')
		c.left = data
	}
	n := copy(p, c.left)
	c.left = c.left[n:]
	return n, nil
}

/* Requests */

type s3Req struct {
	owner       string // the key's owner; "" is the administrator
	bucket, key string
	signed      s3Signed
	query       url.Values
}

// path is the storage path of the request's object.
func (s s3Req) path() string {
	if s.key == "" {
		return s.bucket
	}
	return s.bucket + "/" + strings.TrimSuffix(s.key, "/")
}

func (q *queue) s3API(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Amz-Request-Id", rand.Text()[:16])
	now := time.Now()
	q.Lock()
	var signed s3Signed
	var err error
	if r.URL.Query().Has("AWSAccessKeyId") {
		signed, err = q.s3VerifyV2(r, now)
	} else {
		signed, err = q.s3Verify(r, now)
	}
	q.Unlock()
	if err != nil {
		s3Fail(w, r, err)
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/")
	bucket, key, _ := strings.Cut(p, "/")
	s := s3Req{owner: signed.key.Owner, bucket: bucket, key: key, signed: signed, query: r.URL.Query()}
	if bucket != "" {
		if b, ok := cleanStorePath(bucket); !ok || b != bucket {
			s3Fail(w, r, s3Error{400, "InvalidBucketName", "The specified bucket is not valid."})
			return
		}
	}
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Time{})
	rc.SetWriteDeadline(time.Time{})
	switch {
	case bucket == "" && r.Method == "GET":
		err = q.s3ListBuckets(w, s)
	case bucket == "":
		err = s3Error{405, "MethodNotAllowed", "Method not allowed"}
	case key == "":
		err = q.s3Bucket(w, r, s, now)
	default:
		err = q.s3Object(w, r, s, now)
	}
	if err != nil {
		s3Fail(w, r, err)
	}
}

func s3Time(unix int64) string { return time.Unix(unix, 0).UTC().Format("2006-01-02T15:04:05.000Z") }

// buckets lists the top-level folders of owner with their creation time.
// Called with q locked.
func (q *queue) buckets(owner string) map[string]int64 {
	out := map[string]int64{}
	add := func(p string, t int64) {
		top, _, _ := strings.Cut(p, "/")
		if top == "" {
			return
		}
		if c, ok := out[top]; !ok || t < c {
			out[top] = t
		}
	}
	for _, f := range q.Files {
		if f.live() && f.Owner == owner && strings.Contains(f.Name, "/") {
			add(f.Name, f.Created)
		}
	}
	for _, d := range q.Folders {
		if d.Owner == owner {
			add(d.Path, d.Created)
		}
	}
	return out
}

func (q *queue) s3ListBuckets(w http.ResponseWriter, s s3Req) error {
	type bucket struct {
		Name, CreationDate string
	}
	q.Lock()
	bs := q.buckets(s.owner)
	q.Unlock()
	var list []bucket
	for _, name := range slices.Sorted(mapsKeys(bs)) {
		list = append(list, bucket{name, s3Time(bs[name])})
	}
	s3XML(w, struct {
		XMLName xml.Name `xml:"ListAllMyBucketsResult"`
		NS      string   `xml:"xmlns,attr"`
		Owner   struct{ ID, DisplayName string }
		Buckets []bucket `xml:"Buckets>Bucket"`
	}{NS: s3NS, Owner: struct{ ID, DisplayName string }{s.owner + "orbita", "orbita"}, Buckets: list})
	return nil
}

func mapsKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func (q *queue) s3Bucket(w http.ResponseWriter, r *http.Request, s s3Req, now time.Time) error {
	q.Lock()
	_, exists := q.buckets(s.owner)[s.bucket]
	q.Unlock()
	switch r.Method {
	case "HEAD":
		if !exists {
			return errS3NoBucket
		}
		return nil
	case "PUT":
		if exists {
			return s3Error{409, "BucketAlreadyOwnedByYou", "Your previous request to create the named bucket succeeded and you already own it."}
		}
		q.Lock()
		defer q.Unlock()
		db := q.database
		db.Folders = append(slices.Clone(q.Folders), Folder{Path: s.bucket, Owner: s.owner, Created: now.Unix()})
		w.Header().Set("Location", "/"+s.bucket)
		return q.save(db)
	case "DELETE":
		if !exists {
			return errS3NoBucket
		}
		q.Lock()
		defer q.Unlock()
		if slices.ContainsFunc(q.Files, func(f StoredFile) bool { return f.live() && f.Owner == s.owner && under(f.Name, s.bucket) }) {
			return s3Error{409, "BucketNotEmpty", "The bucket you tried to delete is not empty."}
		}
		db := q.database
		db.Folders = slices.DeleteFunc(slices.Clone(q.Folders), func(d Folder) bool { return d.Owner == s.owner && under(d.Path, s.bucket) })
		w.WriteHeader(http.StatusNoContent)
		return q.save(db)
	case "POST":
		if s.query.Has("delete") {
			return q.s3DeleteMany(w, r, s, now)
		}
	case "GET":
		if !exists {
			return errS3NoBucket
		}
		switch {
		case s.query.Has("location"):
			s3XML(w, struct {
				XMLName xml.Name `xml:"LocationConstraint"`
				NS      string   `xml:"xmlns,attr"`
			}{NS: s3NS})
			return nil
		case s.query.Has("versioning"):
			s3XML(w, struct {
				XMLName xml.Name `xml:"VersioningConfiguration"`
				NS      string   `xml:"xmlns,attr"`
			}{NS: s3NS})
			return nil
		case s.query.Has("uploads"):
			return q.s3ListUploads(w, s)
		case s.query.Has("acl") || s.query.Has("policy") || s.query.Has("lifecycle") || s.query.Has("cors") || s.query.Has("tagging") || s.query.Has("encryption"):
			return s3Error{501, "NotImplemented", "This bucket setting is not supported"}
		}
		return q.s3List(w, s)
	}
	return s3Error{405, "MethodNotAllowed", "Method not allowed"}
}

// s3List answers ListObjects (v1) and ListObjectsV2.
func (q *queue) s3List(w http.ResponseWriter, s s3Req) error {
	type object struct {
		Key, LastModified, ETag string
		Size                    int64
		StorageClass            string
	}
	type prefix struct{ Prefix string }
	v2 := s.query.Get("list-type") == "2"
	pre, delim := s.query.Get("prefix"), s.query.Get("delimiter")
	maxKeys := 1000
	if m, err := strconv.Atoi(s.query.Get("max-keys")); err == nil && m >= 0 && m < 1000 {
		maxKeys = m
	}
	after := s.query.Get("marker")
	if v2 {
		after = s.query.Get("start-after")
		if t := s.query.Get("continuation-token"); t != "" {
			b, _ := base64.RawURLEncoding.DecodeString(t)
			after = string(b)
		}
	}
	type entry struct {
		key  string
		f    *StoredFile
		size int64
	}
	var all []entry
	q.Lock()
	for i, f := range q.Files {
		if f.live() && f.Owner == s.owner && strings.HasPrefix(f.Name, s.bucket+"/") {
			all = append(all, entry{key: strings.TrimPrefix(f.Name, s.bucket+"/"), f: &q.Files[i]})
		}
	}
	for _, d := range q.Folders {
		if d.Owner == s.owner && strings.HasPrefix(d.Path, s.bucket+"/") {
			all = append(all, entry{key: strings.TrimPrefix(d.Path, s.bucket+"/") + "/"})
		}
	}
	objects := make([]object, 0)
	var prefixes []prefix
	seen := map[string]bool{}
	sort.Slice(all, func(i, j int) bool { return all[i].key < all[j].key })
	truncated, last := false, ""
	count := 0
	for _, e := range all {
		if !strings.HasPrefix(e.key, pre) || e.key <= after {
			continue
		}
		if delim != "" {
			if i := strings.Index(e.key[len(pre):], delim); i >= 0 {
				cp := e.key[:len(pre)+i+len(delim)]
				if seen[cp] || cp <= after {
					continue
				}
				if count >= maxKeys {
					truncated = true
					break
				}
				seen[cp] = true
				prefixes = append(prefixes, prefix{cp})
				count++
				last = cp
				continue
			}
		}
		if e.f == nil {
			continue // a folder seen without a delimiter
		}
		if count >= maxKeys {
			truncated = true
			break
		}
		objects = append(objects, object{e.key, s3Time(e.f.Created), s3ETag(*e.f), e.f.Size, "STANDARD"})
		count++
		last = e.key
	}
	q.Unlock()
	res := struct {
		XMLName               xml.Name `xml:"ListBucketResult"`
		NS                    string   `xml:"xmlns,attr"`
		Name, Prefix          string
		Delimiter             string `xml:",omitempty"`
		Marker                string `xml:",omitempty"`
		NextMarker            string `xml:",omitempty"`
		StartAfter            string `xml:",omitempty"`
		ContinuationToken     string `xml:",omitempty"`
		NextContinuationToken string `xml:",omitempty"`
		KeyCount              *int   `xml:",omitempty"`
		MaxKeys               int
		IsTruncated           bool
		Contents              []object
		CommonPrefixes        []prefix
	}{NS: s3NS, Name: s.bucket, Prefix: pre, Delimiter: delim, MaxKeys: maxKeys, IsTruncated: truncated, Contents: objects, CommonPrefixes: prefixes}
	if v2 {
		res.KeyCount = &count
		res.StartAfter = s.query.Get("start-after")
		res.ContinuationToken = s.query.Get("continuation-token")
		if truncated {
			res.NextContinuationToken = base64.RawURLEncoding.EncodeToString([]byte(last))
		}
	} else {
		res.Marker = s.query.Get("marker")
		if truncated {
			res.NextMarker = last
		}
	}
	s3XML(w, res)
	return nil
}

// s3ETag is the MD5 of an object uploaded through S3, or a stable tag
// derived from the chunks otherwise.
func s3ETag(f StoredFile) string {
	if f.ETag != "" {
		return `"` + f.ETag + `"`
	}
	h := md5.New()
	for _, c := range f.Chunks {
		io.WriteString(h, c)
	}
	return `"` + hex.EncodeToString(h.Sum(nil)) + `"`
}

func (q *queue) s3Find(s s3Req) (StoredFile, error) {
	q.Lock()
	defer q.Unlock()
	i := q.liveFile(q.Files, s.owner, s.path())
	if i < 0 {
		if _, ok := q.buckets(s.owner)[s.bucket]; !ok {
			return StoredFile{}, errS3NoBucket
		}
		return StoredFile{}, errS3NoKey
	}
	return q.Files[i], nil
}

func (q *queue) s3Object(w http.ResponseWriter, r *http.Request, s s3Req, now time.Time) error {
	if p, ok := cleanStorePath(s.path()); !ok || p != s.path() {
		return s3Error{400, "InvalidArgument", "Keys may not contain empty parts, \".\" or \"..\""}
	}
	if r.Method != "GET" && r.Method != "HEAD" {
		q.Lock()
		fixed := q.readOnly(s.owner, s.path())
		q.Unlock()
		if fixed {
			return errS3Fixed
		}
	}
	switch r.Method {
	case "GET", "HEAD":
		if id := s.query.Get("uploadId"); id != "" {
			return q.s3ListParts(w, s, id)
		}
		if s.query.Has("tagging") || s.query.Has("acl") {
			return s3Error{501, "NotImplemented", "Object tags and ACLs are not supported"}
		}
		f, err := q.s3Find(s)
		if err != nil {
			return err
		}
		w.Header().Set("ETag", s3ETag(f))
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("X-Amz-Server-Side-Encryption", "AES256")
		rd := q.openFile(f)
		defer rd.Close()
		http.ServeContent(w, r, "", f.modTime(), rd)
		return nil
	case "PUT":
		if s.query.Has("partNumber") && s.query.Has("uploadId") {
			return q.s3PutPart(w, r, s)
		}
		if src := r.Header.Get("X-Amz-Copy-Source"); src != "" {
			return q.s3Copy(w, s, src, now)
		}
		return q.s3Put(w, r, s, now)
	case "DELETE":
		if id := s.query.Get("uploadId"); id != "" {
			q.Lock()
			defer q.Unlock()
			db := q.database
			db.S3Uploads = slices.DeleteFunc(slices.Clone(q.S3Uploads), func(u S3Upload) bool { return u.ID == id && u.Owner == s.owner })
			w.WriteHeader(http.StatusNoContent)
			return q.save(db)
		}
		q.Lock()
		err := q.s3Delete(s.owner, s.path(), strings.HasSuffix(s.key, "/"), now)
		q.Unlock()
		if err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	case "POST":
		if s.query.Has("uploads") {
			q.Lock()
			defer q.Unlock()
			if _, ok := q.bucketAt(s.owner, s.path()); ok {
				return s3Error{501, "NotImplemented", "Large objects of this folder are uploaded to its own service"}
			}
			db := q.database
			u := S3Upload{ID: rand.Text(), Owner: s.owner, Name: s.path(), Created: now.Unix(), Encrypted: r.Header.Get("X-Amz-Server-Side-Encryption") != ""}
			db.S3Uploads = append(slices.Clone(q.S3Uploads), u)
			if err := q.save(db); err != nil {
				return err
			}
			s3XML(w, struct {
				XMLName               xml.Name `xml:"InitiateMultipartUploadResult"`
				NS                    string   `xml:"xmlns,attr"`
				Bucket, Key, UploadId string
			}{NS: s3NS, Bucket: s.bucket, Key: s.key, UploadId: u.ID})
			return nil
		}
		if id := s.query.Get("uploadId"); id != "" {
			return q.s3Complete(w, r, s, id, now)
		}
	}
	return s3Error{405, "MethodNotAllowed", "Method not allowed"}
}

var errS3Fixed = s3Error{403, "AccessDenied", "This folder is connected from another bucket and can only be read"}

// s3Delete moves an object to the trash: S3 has no undo, the panel has.
// Deleting a missing key succeeds, as in S3. Called with q locked.
func (q *queue) s3Delete(owner, p string, folder bool, now time.Time) error {
	if q.readOnly(owner, p) {
		return errS3Fixed
	}
	if _, ok := q.bucketAt(owner, p); ok && !folder {
		if i := q.liveFile(q.Files, owner, p); i >= 0 {
			if _, err := q.fsAction(fsRequest{Action: "delete", IDs: []string{q.Files[i].ID}}, nil, now); err != nil {
				return s3Error{403, "AccessDenied", err.Error()}
			}
		}
		return nil
	}
	db := q.database
	if folder {
		db.Folders = slices.DeleteFunc(slices.Clone(q.Folders), func(d Folder) bool { return d.Owner == owner && d.Path == p })
		return q.save(db)
	}
	i := q.liveFile(q.Files, owner, p)
	if i < 0 {
		return nil
	}
	db.Files = slices.Clone(q.Files)
	db.Files[i].Deleted = now.Unix()
	return q.save(db)
}

func (q *queue) s3DeleteMany(w http.ResponseWriter, r *http.Request, s s3Req, now time.Time) error {
	var req struct {
		Quiet  bool
		Object []struct{ Key string }
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil || xml.Unmarshal(body, &req) != nil || len(req.Object) > 1000 {
		return s3Error{400, "MalformedXML", "The XML you provided was not well-formed."}
	}
	type deleted struct{ Key string }
	type failed struct{ Key, Code, Message string }
	var ok []deleted
	var bad []failed
	q.Lock()
	for _, o := range req.Object {
		p := s3Req{bucket: s.bucket, key: o.Key}.path()
		if c, valid := cleanStorePath(p); !valid || c != p {
			bad = append(bad, failed{o.Key, "InvalidArgument", "Invalid key"})
			continue
		}
		if err := q.s3Delete(s.owner, p, strings.HasSuffix(o.Key, "/"), now); err != nil {
			bad = append(bad, failed{o.Key, "InternalError", err.Error()})
			continue
		}
		if !req.Quiet {
			ok = append(ok, deleted{o.Key})
		}
	}
	q.Unlock()
	s3XML(w, struct {
		XMLName xml.Name `xml:"DeleteResult"`
		NS      string   `xml:"xmlns,attr"`
		Deleted []deleted
		Error   []failed
	}{NS: s3NS, Deleted: ok, Error: bad})
	return nil
}

// s3Store uploads a body as chunks without adding a file; parts and whole
// objects alike. It returns the chunks and the body's MD5.
func (q *queue) s3Store(r *http.Request, s s3Req, f StoredFile, chunk int64) (StoredFile, string, error) {
	body, size, err := s3Body(r, s.signed)
	if err != nil {
		return f, "", err
	}
	q.Lock()
	limit := q.storageLimit(f.Owner)
	q.Unlock()
	if limit <= 0 || size > limit {
		return f, "", s3Error{403, "QuotaExceeded", "Превышен лимит хранилища учётной записи"}
	}
	if chunk == 0 {
		chunk = chunkSize(size, 0)
	}
	sum := md5.New()
	out, err := q.uploadWith(r.Context(), io.TeeReader(body, sum), f, chunk, limit, func(StoredFile) error { return nil })
	if err != nil {
		var e s3Error
		if errors.As(err, &e) {
			return f, "", e
		}
		return f, "", err
	}
	if want := r.Header.Get("Content-Md5"); want != "" && want != base64.StdEncoding.EncodeToString(sum.Sum(nil)) {
		return f, "", s3Error{400, "BadDigest", "The Content-MD5 you specified did not match what we received."}
	}
	return out, hex.EncodeToString(sum.Sum(nil)), nil
}

var errS3Taken = s3Error{412, "PreconditionFailed", "At least one of the pre-conditions you specified did not hold"}

// onlyIfNew: the object must not exist yet.
func onlyIfNew(r *http.Request) bool { return strings.TrimSpace(r.Header.Get("If-None-Match")) == "*" }

func (q *queue) s3Put(w http.ResponseWriter, r *http.Request, s s3Req, now time.Time) error {
	if strings.HasSuffix(s.key, "/") {
		// A folder marker.
		io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
		q.Lock()
		defer q.Unlock()
		if !slices.ContainsFunc(q.Folders, func(d Folder) bool { return d.Owner == s.owner && d.Path == s.path() }) {
			db := q.database
			db.Folders = append(slices.Clone(q.Folders), Folder{Path: s.path(), Owner: s.owner, Created: now.Unix()})
			if err := q.save(db); err != nil {
				return err
			}
		}
		w.Header().Set("ETag", `"d41d8cd98f00b204e9800998ecf8427e"`)
		return nil
	}
	fresh := onlyIfNew(r)
	q.Lock()
	_, bucket := q.bucketAt(s.owner, s.path())
	taken := fresh && q.liveFile(q.Files, s.owner, s.path()) >= 0
	q.Unlock()
	if taken {
		drainBody(r)
		return errS3Taken
	}
	if bucket { // of another service: the bytes go straight there
		body, size, err := s3Body(r, s.signed)
		if err != nil {
			return err
		}
		out, err := q.bucketUpload(r.Context(), body, StoredFile{Name: s.path(), exact: true, fresh: fresh}, size)
		if err != nil {
			return s3Error{403, "AccessDenied", err.Error()}
		}
		w.Header().Set("ETag", s3ETag(out))
		return nil
	}
	q.Lock()
	f := StoredFile{ID: rand.Text(), Name: s.path(), Owner: s.owner, Replicas: q.folderReplicas(s.owner, s.path()), Created: now.Unix(),
		Encrypted: r.Header.Get("X-Amz-Server-Side-Encryption") != ""}
	q.Unlock()
	out, etag, err := q.s3Store(r, s, f, 0)
	if err != nil {
		return err
	}
	err = func() error {
		q.Lock()
		defer q.Unlock()
		if fresh && q.liveFile(q.Files, s.owner, out.Name) >= 0 {
			return errS3Taken // it came while the body was read
		}
		db := q.database
		out.ETag = etag
		q.commitFile(&db, out)
		return q.save(db)
	}()
	if err != nil {
		return err
	}
	q.kickStorage()
	w.Header().Set("ETag", `"`+etag+`"`)
	w.Header().Set("X-Amz-Server-Side-Encryption", "AES256")
	return nil
}

func (q *queue) s3Copy(w http.ResponseWriter, s s3Req, src string, now time.Time) error {
	src, _, _ = strings.Cut(src, "?")
	src, err := url.PathUnescape(strings.TrimPrefix(src, "/"))
	if err != nil {
		return s3Bad("Bad x-amz-copy-source")
	}
	b, k, _ := strings.Cut(src, "/")
	from, err := q.s3Find(s3Req{owner: s.owner, bucket: b, key: k})
	if err != nil {
		return err
	}
	if from.Remote != nil {
		return s3Error{501, "NotImplemented", "Objects of a connected bucket are copied in the panel"}
	}
	q.Lock()
	defer q.Unlock()
	if _, ok := q.bucketAt(s.owner, s.path()); ok {
		return s3Error{501, "NotImplemented", "Files are copied into this folder in the panel"}
	}
	if from.Size > q.storageLimit(s.owner) {
		return s3Error{403, "QuotaExceeded", "Превышен лимит хранилища учётной записи"}
	}
	f := from
	f.ID, f.Name, f.Created, f.Deleted, f.Superseded = rand.Text(), s.path(), now.Unix(), 0, 0
	f.Modified = 0
	f.Chunks, f.Sizes = slices.Clone(from.Chunks), slices.Clone(from.Sizes)
	f.Replicas = q.folderReplicas(s.owner, f.Name)
	f.ETag = strings.Trim(s3ETag(from), `"`)
	db := q.database
	q.commitFile(&db, f)
	if err := q.save(db); err != nil {
		return err
	}
	s3XML(w, struct {
		XMLName            xml.Name `xml:"CopyObjectResult"`
		LastModified, ETag string
	}{LastModified: s3Time(f.Created), ETag: s3ETag(f)})
	return nil
}

/* Multipart uploads */

func (q *queue) s3Upload(s s3Req, id string) (S3Upload, error) {
	i := slices.IndexFunc(q.S3Uploads, func(u S3Upload) bool { return u.ID == id && u.Owner == s.owner && u.Name == s.path() })
	if i < 0 {
		return S3Upload{}, errS3NoUpload
	}
	return q.S3Uploads[i], nil
}

func (q *queue) s3PutPart(w http.ResponseWriter, r *http.Request, s s3Req) error {
	n, err := strconv.Atoi(s.query.Get("partNumber"))
	if err != nil || n < 1 || n > 10000 {
		return s3Error{400, "InvalidArgument", "Part number must be an integer between 1 and 10000"}
	}
	id := s.query.Get("uploadId")
	q.Lock()
	u, err := q.s3Upload(s, id)
	q.Unlock()
	if err != nil {
		return err
	}
	// A part is kept as one chunk: parts are joined byte for byte.
	chunk := int64(5 << 30)
	if size, _ := strconv.ParseInt(r.Header.Get("X-Amz-Decoded-Content-Length"), 10, 64); size > 0 {
		chunk = size + 1
	} else if r.ContentLength > 0 {
		chunk = r.ContentLength + 1
	}
	out, etag, err := q.s3Store(r, s, StoredFile{Name: u.Name, Owner: u.Owner, Replicas: 1, Encrypted: u.Encrypted}, chunk)
	if err != nil {
		return err
	}
	q.Lock()
	defer q.Unlock()
	db := q.database
	db.S3Uploads = slices.Clone(q.S3Uploads)
	i := slices.IndexFunc(db.S3Uploads, func(x S3Upload) bool { return x.ID == id })
	if i < 0 {
		return errS3NoUpload
	}
	up := db.S3Uploads[i]
	up.Parts = slices.DeleteFunc(slices.Clone(up.Parts), func(p S3Part) bool { return p.N == n })
	up.Parts = append(up.Parts, S3Part{N: n, Chunks: out.Chunks, Sizes: out.Sizes, Size: out.Size, ETag: etag})
	db.S3Uploads[i] = up
	if err := q.save(db); err != nil {
		return err
	}
	w.Header().Set("ETag", `"`+etag+`"`)
	return nil
}

func (q *queue) s3Complete(w http.ResponseWriter, r *http.Request, s s3Req, id string, now time.Time) error {
	var req struct {
		Part []struct {
			PartNumber int
			ETag       string
		}
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil || xml.Unmarshal(body, &req) != nil || len(req.Part) == 0 {
		return s3Error{400, "MalformedXML", "The XML you provided was not well-formed."}
	}
	q.Lock()
	defer q.Unlock()
	u, err := q.s3Upload(s, id)
	if err != nil {
		return err
	}
	if onlyIfNew(r) && q.liveFile(q.Files, u.Owner, u.Name) >= 0 {
		return errS3Taken
	}
	f := StoredFile{ID: rand.Text(), Name: u.Name, Owner: u.Owner, Replicas: q.folderReplicas(u.Owner, u.Name), Created: now.Unix(), Encrypted: u.Encrypted, Raw: true}
	sum := md5.New()
	prev := 0
	for _, want := range req.Part {
		if want.PartNumber <= prev {
			return s3Error{400, "InvalidPartOrder", "The list of parts was not in ascending order."}
		}
		prev = want.PartNumber
		i := slices.IndexFunc(u.Parts, func(p S3Part) bool { return p.N == want.PartNumber })
		if i < 0 || strings.Trim(want.ETag, `"`) != u.Parts[i].ETag {
			return s3Error{400, "InvalidPart", "One or more of the specified parts could not be found."}
		}
		p := u.Parts[i]
		raw, _ := hex.DecodeString(p.ETag)
		sum.Write(raw)
		f.Chunks = append(f.Chunks, p.Chunks...)
		f.Sizes = append(f.Sizes, p.Sizes...)
		f.Size += p.Size
	}
	if f.Size > q.storageLimit(u.Owner) {
		return s3Error{403, "QuotaExceeded", "Превышен лимит хранилища учётной записи"}
	}
	f.ETag = fmt.Sprintf("%s-%d", hex.EncodeToString(sum.Sum(nil)), len(req.Part))
	db := q.database
	db.S3Uploads = slices.DeleteFunc(slices.Clone(q.S3Uploads), func(x S3Upload) bool { return x.ID == id })
	q.commitFile(&db, f)
	if err := q.save(db); err != nil {
		return err
	}
	q.kickStorage()
	s3XML(w, struct {
		XMLName                     xml.Name `xml:"CompleteMultipartUploadResult"`
		NS                          string   `xml:"xmlns,attr"`
		Location, Bucket, Key, ETag string
	}{NS: s3NS, Location: "/" + s.bucket + "/" + s.key, Bucket: s.bucket, Key: s.key, ETag: s3ETag(f)})
	return nil
}

func (q *queue) s3ListParts(w http.ResponseWriter, s s3Req, id string) error {
	type part struct {
		PartNumber   int
		ETag         string
		Size         int64
		LastModified string
	}
	q.Lock()
	u, err := q.s3Upload(s, id)
	q.Unlock()
	if err != nil {
		return err
	}
	parts := slices.Clone(u.Parts)
	sort.Slice(parts, func(i, j int) bool { return parts[i].N < parts[j].N })
	var list []part
	for _, p := range parts {
		list = append(list, part{p.N, `"` + p.ETag + `"`, p.Size, s3Time(u.Created)})
	}
	s3XML(w, struct {
		XMLName               xml.Name `xml:"ListPartsResult"`
		NS                    string   `xml:"xmlns,attr"`
		Bucket, Key, UploadId string
		IsTruncated           bool
		Part                  []part
	}{NS: s3NS, Bucket: s.bucket, Key: s.key, UploadId: id, Part: list})
	return nil
}

func (q *queue) s3ListUploads(w http.ResponseWriter, s s3Req) error {
	type upload struct{ Key, UploadId, Initiated string }
	var list []upload
	q.Lock()
	for _, u := range q.S3Uploads {
		if u.Owner == s.owner && strings.HasPrefix(u.Name, s.bucket+"/") {
			list = append(list, upload{strings.TrimPrefix(u.Name, s.bucket+"/"), u.ID, s3Time(u.Created)})
		}
	}
	q.Unlock()
	s3XML(w, struct {
		XMLName     xml.Name `xml:"ListMultipartUploadsResult"`
		NS          string   `xml:"xmlns,attr"`
		Bucket      string
		IsTruncated bool
		Upload      []upload
	}{NS: s3NS, Bucket: s.bucket, Upload: list})
	return nil
}

/* Keys */

type s3KeyView struct {
	ID, Name string
	Created  int64
}

// s3Keys lists the keys of a viewer without secrets. Called with q locked.
func (q *queue) s3Keys(owner string) []s3KeyView {
	out := []s3KeyView{}
	for _, k := range q.S3Keys {
		if k.Owner == owner {
			out = append(out, s3KeyView{k.ID, k.Name, k.Created})
		}
	}
	return out
}

// createS3Key makes a key; the secret is shown once. Called with q locked.
func (q *queue) createS3Key(owner, name string, now time.Time) (any, error) {
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > 64 || strings.ContainsAny(name, "<>\"'&\x00\n\r") {
		return nil, bad("Название ключа — до 64 символов")
	}
	if len(q.s3Keys(owner)) >= 20 {
		return nil, bad("Не больше 20 ключей S3 на учётную запись")
	}
	k := S3Key{ID: "ORB" + rand.Text()[:17], Secret: rand.Text() + rand.Text()[:14], Owner: owner, Name: name, Created: now.Unix()}
	db := q.database
	db.S3Keys = append(slices.Clone(q.S3Keys), k)
	return map[string]string{"ID": k.ID, "Secret": k.Secret}, q.save(db)
}

func (q *queue) deleteS3Key(owner, id string) (any, error) {
	db := q.database
	db.S3Keys = slices.DeleteFunc(slices.Clone(q.S3Keys), func(k S3Key) bool { return k.ID == id && k.Owner == owner })
	return true, q.save(db)
}
