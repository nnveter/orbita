package main

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

func manyFiles(q *queue, n int) {
	files := make([]StoredFile, 0, n)
	for i := range n {
		files = append(files, StoredFile{ID: fmt.Sprintf("f%07d", i), Name: fmt.Sprintf("Данные/%03d/ф%07d.jpg", i%200, i), Size: int64(i + 1), Created: int64(1000 + i)})
	}
	rand.Shuffle(n, func(i, j int) { files[i], files[j] = files[j], files[i] })
	q.Lock()
	defer q.Unlock()
	db := q.database
	db.Files = files
	if err := q.save(db); err != nil {
		panic(err)
	}
}

// A page of a list agrees with the whole of it, whatever is asked.
func TestFilesInPages(t *testing.T) {
	q, _ := newQueue(t)
	manyFiles(q, 5000)
	ask := func(a listRequest) fileList {
		t.Helper()
		out, err := q.listFiles(a, nil)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	root := ask(listRequest{})
	if len(root.Folders) != 1 || root.Total != 0 || root.Folders[0] != (folderStat{Path: "Данные", Size: 5000 * 5001 / 2, Count: 5000}) {
		t.Fatal(root.Folders)
	}
	if d := ask(listRequest{Folder: "Данные", Limit: 150}); d.TotalFolders != 200 || len(d.Folders) != 150 || d.Folders[0].Path != "Данные/000" || d.Folders[0].Count != 25 {
		t.Fatal(d.TotalFolders, len(d.Folders))
	}
	if d := ask(listRequest{Folder: "Данные/007", Offset: 20, Limit: 10}); d.Total != 25 || len(d.Files) != 5 || d.Files[0].ID != "f0004007" {
		t.Fatal(d.Total, len(d.Files))
	}
	var all []string
	for at := 0; ; at += 700 {
		d := ask(listRequest{Folder: "Данные", Deep: true, Only: "files", Sort: "path", Offset: at, Limit: 700})
		if len(d.Files) == 0 {
			break
		}
		for _, f := range d.Files {
			all = append(all, f.Name)
		}
	}
	if len(all) != 5000 || !slices.IsSorted(all) || len(slices.Compact(slices.Clone(all))) != 5000 {
		t.Fatal(len(all))
	}
	d := ask(listRequest{Query: "Ф00000", Exts: []string{"png"}, Other: true, Sort: "size", Back: true, Limit: 3, Pick: "folder:Данные/001", Section: "all"})
	if d.Total != 100 || d.Files[0].ID != "f0000000" || d.Files[2].Size != 3 {
		t.Fatal(d.Total, d.Files)
	}
	d = ask(listRequest{Section: "all", Deep: true, Data: true, Query: "данные/19", Pick: "folder:Данные/001"})
	if d.TotalFolders != 10 || d.Total != 250 || d.Picked == nil || d.Picked.Count != 25 {
		t.Fatal(d.TotalFolders, d.Total, d.Picked)
	}
	if d = ask(listRequest{IDs: []string{"f0000003", "no"}}); len(d.Files) != 1 {
		t.Fatal(d.Files)
	}
	// The mark changes with the list.
	q.Lock()
	db := q.database
	db.Files = slices.Clone(q.Files)
	db.Files[0].Deleted = time.Now().Unix()
	q.save(db)
	sum := q.totals(nil, time.Now())
	q.Unlock()
	if sum.Trash != 1 || sum.Files != 4999 || sum.Rev == root.Rev {
		t.Fatal(sum)
	}
	if d = ask(listRequest{Section: "trash"}); d.Total != 1 {
		t.Fatal(d.Total)
	}
	if _, err := q.listFiles(listRequest{Limit: maxPage + 1}, nil); err == nil {
		t.Fatal("too much at once")
	}
}

// A device reads a folder of any size, also from a Main that knows no pages.
func TestFolderPagesForDevices(t *testing.T) {
	var files []remoteFile
	for i := range 35_000 {
		files = append(files, remoteFile{Path: fmt.Sprintf("%06d", i)})
	}
	rand.Shuffle(len(files), func(i, j int) { files[i], files[j] = files[j], files[i] })
	asked := 0
	got, err := allPages(func(after string) ([]remoteFile, error) {
		asked++
		return pageOf(after, agentPage, slices.Values(files)), nil
	})
	if err != nil || len(got) != 35_000 || asked != 4 || !slices.IsSortedFunc(got, func(a, b remoteFile) int { return strings.Compare(a.Path, b.Path) }) {
		t.Fatal(len(got), asked, err)
	}
	if got, _ = allPages(func(string) ([]remoteFile, error) { return files, nil }); len(got) != 35_000 {
		t.Fatal(len(got))
	}
}

func BenchmarkFilesPage(b *testing.B) {
	q, err := openQueue(b.TempDir() + "/q.json")
	if err != nil {
		b.Fatal(err)
	}
	manyFiles(q, 1_000_000)
	b.Run("page", func(b *testing.B) {
		for b.Loop() {
			q.listFiles(listRequest{Folder: "Данные/007"}, nil)
		}
	})
	b.Run("search", func(b *testing.B) {
		for b.Loop() {
			q.listFiles(listRequest{Query: "77"}, nil)
		}
	})
	b.Run("device", func(b *testing.B) {
		for b.Loop() {
			pageOf("Данные/100", agentPage, func(yield func(remoteFile) bool) {
				for i := range q.Files {
					if !yield(remoteFile{Path: q.Files[i].Name}) {
						return
					}
				}
			})
		}
	})
	b.Run("totals", func(b *testing.B) {
		for b.Loop() {
			q.Lock()
			q.storeStat = nil
			q.totals(nil, time.Now())
			q.Unlock()
		}
	})
}

// A large group comes in pieces that add up to all of its parts.
func TestLargeGroupInPieces(t *testing.T) {
	q, _ := newQueue(t)
	n := 5000
	root := Job{ID: "root", State: "pending", Task: Task{Name: "big", Kind: "program", Resources: Resources{CPU: 1, MiB: 100}}, Plan: &Plan{Parts: n, PartMiB: 100, Merge: "json"}}
	jobs := []Job{root}
	for i := 1; i <= n; i++ {
		p := Job{ID: fmt.Sprintf("p%d", i), Parent: "root", Index: i, State: "pending"}
		if i <= 1000 {
			p.State, p.Worker = "done", "pc"
		}
		if i == 700 {
			p.State, p.Error = "failed", "bad"
		}
		jobs = append(jobs, p)
	}
	q.Lock()
	db := q.database
	db.Jobs = jobs
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	r, _ := q.find("root")
	v := q.groupDetail(r, request{Brief: true, From: 4001, To: 4010})
	whole := q.groupDetail(r, request{})
	q.Unlock()
	total, done := 0, 0
	for _, p := range v.Pieces {
		total, done = total+p.Count, done+p.Done
	}
	if len(v.Pieces) > partPieces || total != n || done != 999 || v.Completed != 999 || v.Failed != 1 || v.ByWorker["pc"].Done != 999 {
		t.Fatal(len(v.Pieces), total, done, v.ByWorker)
	}
	if len(v.Items) != 11 || v.Items[0].Index != 700 || v.Items[10].Index != 4010 || len(whole.Items) != n || whole.Pieces != nil {
		t.Fatal(len(v.Items), len(whole.Items))
	}
}

// A user sees only own files and folders others share, however asked.
func TestPagesKeepFilesPrivate(t *testing.T) {
	q, _ := newQueue(t)
	q.Lock()
	db := q.database
	db.S3Targets = []S3Target{{ID: "b", Name: "b", NoStore: true, Folder: "Бакет", Write: true, Read: true}}
	db.Files = []StoredFile{
		{ID: "own", Name: "мой.txt", Owner: "ann", Size: 1}, {ID: "admins", Name: "тайна/план.txt", Size: 2}, {ID: "bobs", Name: "дом/b.txt", Owner: "bob", Size: 3},
		{ID: "shared", Name: "общая/x.txt", Size: 4}, {ID: "trash", Name: "тайна/старое.txt", Size: 5, Deleted: 9},
		{ID: "s3", Name: "Бакет/ann/1.jpg", Size: 6, Remote: &RemoteObject{Source: "b", Key: "ann/1.jpg"}}, {ID: "s3other", Name: "Бакет/2.jpg", Size: 7, Remote: &RemoteObject{Source: "b", Key: "2.jpg"}},
	}
	db.Folders = []Folder{{Path: "тайна"}, {Path: "общая"}}
	db.Grants = []Grant{{ID: "1", Owner: "", Path: "общая", To: "ann"}, {ID: "2", Owner: "", Path: "Бакет/ann", To: "ann", Write: true}}
	db.listing = true
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	ann := "ann"
	sum, buckets := *q.totals(&ann, time.Now()), q.bucketFolders(&ann)
	q.Unlock()
	if sum.Files != 1 || sum.S3Files != 0 || !sum.Shared || sum.Trash != 0 {
		t.Fatal(sum)
	}
	if len(buckets) != 1 || buckets[0] != (bucketFolder{Folder: "Бакет/ann", AddOnly: true}) {
		t.Fatal(buckets)
	}
	allowed := map[string]bool{"own": true, "shared": true, "s3": true}
	everything := []string{"own", "admins", "bobs", "shared", "trash", "s3", "s3other"}
	for _, a := range []listRequest{{}, {Section: "shared"}, {Section: "trash"}, {Section: "lost"}, {Section: "all"}, {Section: "all", Deep: true}, {Section: "all", Deep: true, Data: true}, {Section: "shared", Deep: true},
		{Section: "all", Query: "t"}, {Section: "all", Folder: "тайна"}, {Section: "shared", Folder: "Бакет"}, {Section: "nonsense", Query: "т"}, {Section: "all", Exts: []string{"zip"}, Other: true}, {IDs: everything},
		{Pick: "admins"}, {Section: "all", Deep: true, Pick: "folder:тайна"}, {Section: "all", Deep: true, Pick: "folder:дом"}} {
		out, err := q.listFiles(a, &ann)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range out.Files {
			if !allowed[f.ID] {
				t.Errorf("%+v shows %s", a, f.Name)
			}
		}
		for _, d := range out.Folders {
			if !strings.HasPrefix(d.Path, "общая") && !strings.HasPrefix(d.Path, "Бакет") || d.Count > 1 {
				t.Errorf("%+v shows the folder %+v", a, d)
			}
		}
		if out.Picked != nil || out.PickedFile != nil {
			t.Errorf("%+v picks what is not shared", a)
		}
	}
	if out, _ := q.listFiles(listRequest{IDs: everything}, &ann); len(out.Files) != 3 {
		t.Fatal(len(out.Files))
	}
	if out, _ := q.listFiles(listRequest{Section: "all", Deep: true, Only: "files"}, &ann); len(out.Files) != 3 {
		t.Fatal(len(out.Files))
	}
}
