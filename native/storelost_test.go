package main

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

// Both devices with the copies are gone: the panel says whose return helps,
// a download fails openly, an archive names what it lacks.
func TestFilesOutOfReach(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	here := putFile(t, q, "d/here.txt", "here\n") // Main itself keeps it
	q.Lock()
	db := q.database
	db.Files = append(slices.Clone(q.Files), StoredFile{ID: "f", Name: "d/lost.txt", Size: 1, Chunks: []string{"c"}, Sizes: []int64{1}, Replicas: 2})
	db.stageBlob("c", &Blob{Size: 1, Holders: []string{"b", "a"}, PerChunk: true})
	db.JoinTokens = []JoinToken{{Name: "office", Devices: []string{"a", "b"}}}
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a", "b"} {
		q.nodes[n] = presence{Node: Node{Name: n, Session: n, Storage: true}, Seen: time.Now()}
	}
	if v := q.revokeStake("a", ""); v.Files != 0 {
		t.Fatal("b has a copy too", v)
	}
	if v := q.revokeStake("", "office"); v.Files != 1 || v.Size != 1 {
		t.Fatal("the token connects both", v)
	}
	delete(q.nodes, "b")
	if v := q.revokeStake("a", ""); v.Files != 1 {
		t.Fatal("the last copy at hand", v)
	}
	delete(q.nodes, "a")
	if v := q.revokeStake("a", ""); v.Files != 0 {
		t.Fatal("nothing more to lose", v)
	}
	files := q.storageView(nil)["Files"].([]fileView)
	q.Unlock()
	i := slices.IndexFunc(files, func(f fileView) bool { return f.ID == "f" })
	if files[i].Available != 0 || !slices.Equal(files[i].Away, []string{"a", "b"}) || len(files[1-i].Away) != 0 {
		t.Fatalf("%+v", files)
	}
	fetch := func(a fsRequest) (int, []byte) {
		var link map[string]string
		if err := call(s.URL, "storage/link", "admin", a, &link); err != nil {
			t.Fatal(err)
		}
		resp, err := http.Get(s.URL + link["URL"])
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, b
	}
	if code, _ := fetch(fsRequest{IDs: []string{"f"}}); code != 503 {
		t.Fatal("a file without data", code)
	}
	if code, b := fetch(fsRequest{IDs: []string{here.ID}}); code != 200 || string(b) != "here\n" {
		t.Fatal(code, string(b))
	}
	for _, a := range []fsRequest{{Folder: "d"}, {Folders: []string{"d"}, IDs: []string{here.ID}}} {
		_, b := fetch(a)
		z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
		if err != nil || len(z.File) != 2 || z.File[0].Name != "НЕ ВОШЛИ В АРХИВ.txt" {
			t.Fatal(err, z)
		}
	}
}

// A bucket is at hand like any device.
func TestFileInBucketIsAvailable(t *testing.T) {
	q, _ := newQueue(t)
	q.Lock()
	defer q.Unlock()
	db := q.database
	db.S3Targets = []S3Target{{ID: "t", Name: "cloud"}}
	db.Files = []StoredFile{{ID: "f", Name: "f", Size: 1, Chunks: []string{"c"}, Sizes: []int64{1}, Replicas: 1}}
	db.stageBlob("c", &Blob{Size: 1, Holders: []string{"s3:cloud"}, PerChunk: true})
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	if f := q.storageView(nil)["Files"].([]fileView)[0]; f.Available != 1 || f.Copies != 1 {
		t.Fatalf("%+v", f)
	}
}
