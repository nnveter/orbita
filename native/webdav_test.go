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
	if code, _, h := dav("LOCK", "/dav/papers/copy.txt", "<lockinfo/>", nil); code != 200 || !strings.HasPrefix(h.Get("Lock-Token"), "<opaquelocktoken:") {
		t.Fatal("lock", code)
	}
	if code, _, _ := dav("PROPPATCH", "/dav/papers/copy.txt", `<?xml version="1.0"?><D:propertyupdate xmlns:D="DAV:" xmlns:Z="urn:schemas-microsoft-com:"><D:set><D:prop><Z:Win32LastModifiedTime>x</Z:Win32LastModifiedTime></D:prop></D:set></D:propertyupdate>`, nil); code != 207 {
		t.Fatal("proppatch", code)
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
	// Two files in the trash; the first write of the note is a version.
	if live != 0 || trashed != 2 || len(q.Folders) != 0 {
		t.Fatal("after delete", live, trashed, q.Folders)
	}
}
