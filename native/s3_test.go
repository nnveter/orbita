package main

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// s3Client signs requests with Signature V4 like AWS SDKs do.
type s3Client struct {
	t          *testing.T
	base       string
	id, secret string
}

func (c s3Client) key(date string) []byte {
	k := hmacSHA([]byte("AWS4"+c.secret), date[:8])
	for _, p := range []string{"us-east-1", "s3", "aws4_request"} {
		k = hmacSHA(k, p)
	}
	return k
}

// do sends a request; payload is the x-amz-content-sha256 value.
func (c s3Client) do(method, path string, body io.Reader, payload string, extra map[string]string) (int, string) {
	req, _ := http.NewRequest(method, c.base+path, body)
	now := time.Now().UTC()
	date := now.Format("20060102T150405Z")
	req.Header.Set("X-Amz-Date", date)
	req.Header.Set("X-Amz-Content-Sha256", payload)
	names := []string{"host", "x-amz-content-sha256", "x-amz-date"}
	for k, v := range extra {
		req.Header.Set(k, v)
		names = append(names, strings.ToLower(k))
	}
	sortStrings(names)
	var headers strings.Builder
	for _, h := range names {
		v := req.Header.Get(h)
		if h == "host" {
			v = req.URL.Host
		}
		headers.WriteString(h + ":" + v + "\n")
	}
	signed := strings.Join(names, ";")
	canonical := strings.Join([]string{method, awsEncode(req.URL.Path, false), "", headers.String(), signed, payload}, "\n")
	scope := date[:8] + "/us-east-1/s3/aws4_request"
	sig := hex.EncodeToString(hmacSHA(c.key(date), "AWS4-HMAC-SHA256\n"+date+"\n"+scope+"\n"+sha256Hex([]byte(canonical))))
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s", c.id, scope, signed, sig))
	if b, ok := body.(*chunkedBody); ok {
		b.seed, b.key, b.date, b.scope = sig, c.key(date), date, scope
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

func sortStrings(s []string) {
	for i := range s {
		for j := i + 1; j < len(s); j++ {
			if s[j] < s[i] {
				s[i], s[j] = s[j], s[i]
			}
		}
	}
}

// chunkedBody frames data as aws-chunked with chunk signatures, signed once
// the seed signature is known.
type chunkedBody struct {
	data              []byte
	size              int
	tamper            bool
	seed, date, scope string
	key               []byte
	out               *bytes.Reader
}

func (b *chunkedBody) Read(p []byte) (int, error) {
	if b.out == nil {
		var buf bytes.Buffer
		prev := b.seed
		for off := 0; ; off += b.size {
			off = min(off, len(b.data))
			end := min(off+b.size, len(b.data))
			chunk := b.data[off:end]
			sig := hex.EncodeToString(hmacSHA(b.key, "AWS4-HMAC-SHA256-PAYLOAD\n"+b.date+"\n"+b.scope+"\n"+prev+"\n"+sha256Hex(nil)+"\n"+sha256Hex(chunk)))
			prev = sig
			if b.tamper && off > 0 && len(chunk) > 0 {
				chunk = bytes.ToUpper(chunk)
			}
			fmt.Fprintf(&buf, "%x;chunk-signature=%s\r\n", len(chunk), sig)
			buf.Write(chunk)
			buf.WriteString("\r\n")
			if len(chunk) == 0 {
				break
			}
		}
		b.out = bytes.NewReader(buf.Bytes())
	}
	return b.out.Read(p)
}

func TestS3Signatures(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	var k map[string]string
	if err := call(s.URL, "storage/s3-key-create", "admin", map[string]string{"Name": "test"}, &k); err != nil {
		t.Fatal(err)
	}
	c := s3Client{t, s.URL, k["ID"], k["Secret"]}
	if code, out := c.do("PUT", "/data", nil, sha256Hex(nil), nil); code != 200 {
		t.Fatal("create bucket", code, out)
	}
	body := []byte(strings.Repeat("GET /me HTTP/1.1\n", 9000))

	// A body with its SHA-256 declared.
	if code, out := c.do("PUT", "/data/a.log", bytes.NewReader(body), sha256Hex(body), nil); code != 200 {
		t.Fatal("put", code, out)
	}
	if code, out := c.do("GET", "/data/a.log", nil, "UNSIGNED-PAYLOAD", nil); code != 200 || out != string(body) {
		t.Fatal("get", code, len(out))
	}
	// A wrong hash fails the upload before the object appears.
	if code, out := c.do("PUT", "/data/b.log", bytes.NewReader(body), sha256Hex([]byte("other")), nil); code != 400 || !strings.Contains(out, "XAmzContentSHA256Mismatch") {
		t.Fatal("hash mismatch", code, out)
	}
	if code, _ := c.do("GET", "/data/b.log", nil, "UNSIGNED-PAYLOAD", nil); code != 404 {
		t.Fatal("an object with a wrong hash was stored", code)
	}

	// aws-chunked with chunk signatures, as SDKs stream large bodies.
	streaming := map[string]string{"Content-Encoding": "aws-chunked", "X-Amz-Decoded-Content-Length": fmt.Sprint(len(body))}
	if code, out := c.do("PUT", "/data/c.log", &chunkedBody{data: body, size: 64 << 10}, "STREAMING-AWS4-HMAC-SHA256-PAYLOAD", streaming); code != 200 {
		t.Fatal("streaming put", code, out)
	}
	if code, out := c.do("GET", "/data/c.log", nil, "UNSIGNED-PAYLOAD", nil); code != 200 || out != string(body) {
		t.Fatal("streaming get", code, len(out))
	}
	// A changed chunk breaks the chain of signatures.
	if code, out := c.do("PUT", "/data/d.log", &chunkedBody{data: body, size: 64 << 10, tamper: true}, "STREAMING-AWS4-HMAC-SHA256-PAYLOAD", streaming); code != 403 || !strings.Contains(out, "SignatureDoesNotMatch") {
		t.Fatal("tampered chunk", code, out)
	}
	if code, _ := c.do("GET", "/data/d.log", nil, "UNSIGNED-PAYLOAD", nil); code != 404 {
		t.Fatal("a tampered object was stored", code)
	}

	// Objects are ordinary files: the panel and tasks see them.
	q.Lock()
	names := []string{}
	for _, f := range q.Files {
		if f.live() {
			names = append(names, f.Name)
		}
	}
	q.Unlock()
	if strings.Join(names, ",") != "data/a.log,data/c.log" {
		t.Fatal("files", names)
	}

	// Wrong secret.
	bad := s3Client{t, s.URL, k["ID"], "nope"}
	if code, out := bad.do("GET", "/", nil, "UNSIGNED-PAYLOAD", nil); code != 403 || !strings.Contains(out, "SignatureDoesNotMatch") {
		t.Fatal("wrong secret", code, out)
	}
}
