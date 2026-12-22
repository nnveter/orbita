package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWebDAV(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	dav := func(method, p, body string, headers map[string]string) (int, string, http.Header) {
		req, _ := http.NewRequest(method, s.URL+p, strings.NewReader(body))
		req.SetBasicAuth("me", "admin")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(out), resp.Header
	}

	// Wrong password.
	req, _ := http.NewRequest("PROPFIND", s.URL+"/dav/", nil)
	req.SetBasicAuth("me", "wrong")
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != 401 || resp.Header.Get("WWW-Authenticate") == "" {
		t.Fatal("wrong password", resp.Status)
	}

	if code, _, h := dav("OPTIONS", "/dav/", "", nil); code != 200 || !strings.Contains(h.Get("DAV"), "2") {
		t.Fatal("options", code)
	}
	if code, _, _ := dav("MKCOL", "/dav/docs", "", nil); code != 201 {
		t.Fatal("mkcol", code)
	}
	if code, _, _ := dav("PUT", "/dav/docs/note%20one.txt", "hello world\n", nil); code != 201 {
		t.Fatal("put", code)
	}
	if code, _, _ := dav("PUT", "/dav/docs/note%20one.txt", "hello again\n", nil); code != 204 {
		t.Fatal("overwrite", code)
	}
	code, out, _ := dav("PROPFIND", "/dav/docs/", "", map[string]string{"Depth": "1"})
	if code != 207 || !strings.Contains(out, "<D:href>/dav/docs/</D:href>") || !strings.Contains(out, "/dav/docs/note%20one.txt") ||
		!strings.Contains(out, "<D:getcontentlength>12</D:getcontentlength>") || !strings.Contains(out, "<D:collection/>") {
		t.Fatal("propfind", code, out)
	}
	if code, out, _ := dav("GET", "/dav/docs/note%20one.txt", "", map[string]string{"Range": "bytes=6-10"}); code != 206 || out != "again" {
		t.Fatal("range", code, out)
	}
	// Moving a folder moves its files; copying shares chunks.
	if code, _, _ := dav("MOVE", "/dav/docs/", "", map[string]string{"Destination": s.URL + "/dav/papers/"}); code != 201 {
		t.Fatal("move", code)
	}
	if code, _, _ := dav("COPY", "/dav/papers/note%20one.txt", "", map[string]string{"Destination": "/dav/papers/copy.txt"}); code != 201 {
		t.Fatal("copy", code)
	}
	if code, _, _ := dav("COPY", "/dav/papers/note%20one.txt", "", map[string]string{"Destination": "/dav/papers/copy.txt", "Overwrite": "F"}); code != 412 {
		t.Fatal("overwrite F", code)
	}
	if code, out, _ := dav("GET", "/dav/papers/copy.txt", "", nil); code != 200 || out != "hello again\n" {
		t.Fatal("copied", code, out)
	}
	if code, _, _ := dav("PROPFIND", "/dav/docs", "", map[string]string{"Depth": "0"}); code != 404 {
		t.Fatal("old folder remains", code)
	}
	code, _, h := dav("LOCK", "/dav/papers/copy.txt", "<lockinfo/>", nil)
	token := h.Get("Lock-Token")
	if code != 200 || !strings.HasPrefix(token, "<opaquelocktoken:") {
		t.Fatal("lock", code)
	}
	// Someone else can neither write nor lock it, the holder can.
	if code, _, _ := dav("PUT", "/dav/papers/copy.txt", "x", nil); code != 423 {
		t.Fatal("write past a lock", code)
	}
	if code, _, _ := dav("LOCK", "/dav/papers/copy.txt", "<lockinfo/>", nil); code != 423 {
		t.Fatal("second lock", code)
	}
	if code, _, _ := dav("DELETE", "/dav/papers", "", nil); code != 423 {
		t.Fatal("deleting a folder with a locked file", code)
	}
	if code, _, _ := dav("PUT", "/dav/papers/copy.txt", "hello again\n", map[string]string{"If": "(" + token + ")"}); code != 204 {
		t.Fatal("write by the holder", code)
	}
	if code, _, _ := dav("UNLOCK", "/dav/papers/copy.txt", "", map[string]string{"Lock-Token": "<opaquelocktoken:other>"}); code != 409 {
		t.Fatal("unlock with a wrong token", code)
	}
	if code, _, _ := dav("UNLOCK", "/dav/papers/copy.txt", "", map[string]string{"Lock-Token": token}); code != 204 {
		t.Fatal("unlock", code)
	}
	if code, _, _ := dav("PROPPATCH", "/dav/papers/copy.txt", `<?xml version="1.0"?><D:propertyupdate xmlns:D="DAV:" xmlns:Z="urn:schemas-microsoft-com:"><D:set><D:prop><Z:Win32LastModifiedTime>x</Z:Win32LastModifiedTime></D:prop></D:set></D:propertyupdate>`, nil); code != 207 {
		t.Fatal("proppatch", code)
	}
	// Explorer: an empty file, a lock, the contents, the time.
	if code, _, _ := dav("PUT", "/dav/papers/win.txt", "", nil); code != 201 {
		t.Fatal("empty put", code)
	}
	code, _, h = dav("LOCK", "/dav/papers/win.txt", `<?xml version="1.0"?><D:lockinfo xmlns:D="DAV:"><D:owner><D:href>PC\user</D:href></D:owner></D:lockinfo>`, nil)
	if code != 200 {
		t.Fatal("lock", code)
	}
	win := h.Get("Lock-Token")
	if code, _, _ := dav("PUT", "/dav/papers/win.txt", "data", map[string]string{"If": "(" + win + ")"}); code != 204 {
		t.Fatal("put after an empty file", code)
	}
	dav("PROPPATCH", "/dav/papers/win.txt", `<?xml version="1.0"?><D:propertyupdate xmlns:D="DAV:" xmlns:Z="urn:schemas-microsoft-com:"><D:set><D:prop><Z:Win32LastModifiedTime>Tue, 05 Mar 2024 10:20:30 GMT</Z:Win32LastModifiedTime></D:prop></D:set></D:propertyupdate>`, map[string]string{"If": "(" + win + ")"})
	dav("UNLOCK", "/dav/papers/win.txt", "", map[string]string{"Lock-Token": win})
	if code, out, h := dav("GET", "/dav/papers/win.txt", "", nil); code != 200 || out != "data" || h.Get("Last-Modified") != "Tue, 05 Mar 2024 10:20:30 GMT" {
		t.Fatal("time", code, out, h)
	}
	// Finder: a lock of a new name creates it.
	code, _, h = dav("LOCK", "/dav/papers/mac.txt", "", nil)
	if code != 201 {
		t.Fatal("lock of a new name", code)
	}
	if code, out, _ := dav("GET", "/dav/papers/mac.txt", "", nil); code != 200 || out != "" {
		t.Fatal("empty file", code, out)
	}
	if code, _, _ := dav("DELETE", "/dav/papers/mac.txt", "", map[string]string{"If": "(" + h.Get("Lock-Token") + ")"}); code != 204 {
		t.Fatal("delete empty", code)
	}
	if code, _, _ := dav("MKCOL", "/dav/no/such/parent", "", nil); code != 409 {
		t.Fatal("mkcol without a parent", code)
	}
	if code, out, _ := dav("PROPFIND", "/", "", map[string]string{"Depth": "1"}); code != 207 || !strings.Contains(out, "/dav/") {
		t.Fatal("server root", code, out)
	}
	if code, _, _ := dav("DELETE", "/dav/papers/win.txt", "", nil); code != 204 {
		t.Fatal("delete", code)
	}
	if code, _, _ := dav("DELETE", "/dav/papers", "", nil); code != 204 {
		t.Fatal("delete", code)
	}
	q.Lock()
	defer q.Unlock()
	live, trashed := 0, 0
	for _, f := range q.Files {
		if f.live() {
			live++
		}
		if f.Deleted > 0 {
			trashed++
		}
	}
	// Three files in the trash; empty ones are gone. The first write of the note is a version.
	if live != 0 || trashed != 3 || len(q.Folders) != 0 {
		t.Fatal("after delete", live, trashed, q.Folders)
	}
}
