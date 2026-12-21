package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A bucket of an S3 service keeps copies of chunks: they move there from
// Main, are read back, checked and deleted there; the provider sees
// ciphertext only.
func TestExternalS3(t *testing.T) {
	// The provider: another Orbita with its S3 API.
	p, _ := newQueue(t)
	ps := httptest.NewServer(p.api("padmin", "pworker"))
	defer ps.Close()
	var key map[string]string
	if err := call(ps.URL, "storage/s3-key-create", "padmin", map[string]string{"Name": "cluster"}, &key); err != nil {
		t.Fatal(err)
	}
	var ok any
	if err := call(ps.URL, "storage/fs", "padmin", fsRequest{Action: "mkdir", Path: "chunks"}, &ok); err != nil {
		t.Fatal(err)
	}

	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	target := S3Target{Name: "cloud", Endpoint: ps.URL, Bucket: "chunks", Prefix: "orbita", AccessKey: key["ID"], Secret: key["Secret"], PathStyle: true}
	var saved s3TargetView
	if err := call(s.URL, "storage/s3-target-save", "admin", fsRequest{Target: &target}, &saved); err != nil {
		t.Fatal(err)
	}
	bad := target
	bad.Name, bad.Secret = "wrong", "nope"
	if err := call(s.URL, "storage/s3-target-save", "admin", fsRequest{Target: &bad}, &saved); err == nil || !strings.Contains(err.Error(), "Проверка не прошла") {
		t.Fatal("a wrong secret is refused", err)
	}

	text := strings.Repeat("secret line of the dataset\n", 4000)
	req, _ := http.NewRequest("POST", s.URL+"/storage/upload?name=data.txt&replicas=1", strings.NewReader(text))
	req.Header.Set("Authorization", "Bearer admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatal(err, resp.Status)
	}
	resp.Body.Close()
	q.repairStorage(time.Now())
	q.repairStorage(time.Now())
	q.Lock()
	f := q.Files[0]
	h := q.Blobs[f.Chunks[0]].Holders
	secret := q.S3Targets[0].Secret
	q.Unlock()
	if len(h) != 1 || h[0] != "s3:cloud" {
		t.Fatal("the chunk moved to the bucket", h)
	}
	if secret == "" || secret == key["Secret"] {
		t.Fatal("the secret is sealed")
	}
	rd := q.openFile(f)
	got, _ := io.ReadAll(rd)
	rd.Close()
	if string(got) != text {
		t.Fatal("read back from the bucket", len(got))
	}
	// The provider has the object, as ciphertext.
	p.Lock()
	var obj StoredFile
	for _, x := range p.Files {
		if x.live() && x.Name == "chunks/orbita/"+f.Chunks[0] {
			obj = x
		}
	}
	p.Unlock()
	if obj.ID == "" {
		t.Fatal("no object at the provider")
	}
	prd := p.openFile(obj)
	raw, _ := io.ReadAll(prd)
	prd.Close()
	if bytes.Contains(raw, []byte("secret line")) {
		t.Fatal("the provider sees plain data")
	}

	// Integrity check reads the copy from the bucket.
	q.scrub(time.Now(), 1<<30)
	q.Lock()
	sc := q.scrubState
	q.Unlock()
	if sc.Total != 1 || sc.Done != 1 || sc.Found != 0 || sc.Running {
		t.Fatal("scrub of the bucket", sc)
	}

	// Deleting the file deletes the object.
	if err := call(s.URL, "storage/fs", "admin", fsRequest{Action: "delete", IDs: []string{f.ID}}, &ok); err != nil {
		t.Fatal(err)
	}
	if err := call(s.URL, "storage/fs", "admin", fsRequest{Action: "purge", IDs: []string{f.ID}}, &ok); err != nil {
		t.Fatal(err)
	}
	q.repairStorage(time.Now())
	p.Lock()
	left := 0
	for _, x := range p.Files {
		if x.live() && strings.HasPrefix(x.Name, "chunks/orbita/") {
			left++
		}
	}
	p.Unlock()
	if left != 0 {
		t.Fatal("the object stays at the provider")
	}
	// An empty bucket may be removed.
	if err := call(s.URL, "storage/s3-target-delete", "admin", fsRequest{Name: saved.ID}, &ok); err != nil {
		t.Fatal(err)
	}
}
