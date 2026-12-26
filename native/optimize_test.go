package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// largeGroup is a queue with one group of n parts, done of them finished.
func largeGroup(t testing.TB, n, done int) *queue {
	q, err := openQueue(t.TempDir() + "/jobs.json")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	jobs := make([]Job, n+1)
	jobs[0] = Job{ID: "root", State: "pending", Created: now - 100, Task: Task{Kind: "pi", Resources: Resources{8, 1024}, Timeout: 900}, Plan: &Plan{Parts: n, PartCPU: 1, PartMiB: 128, Mode: "pi", NoSpec: true}}
	for i := 1; i <= n; i++ {
		j := &jobs[i]
		*j = Job{ID: fmt.Sprintf("part-%d", i), Parent: "root", Index: i, State: "pending", Created: now - 100, Task: Task{Kind: "pi", Steps: 1000, Resources: Resources{1, 128}, Timeout: 900}}
		if i <= done {
			j.State, j.Worker, j.Finished = "done", fmt.Sprintf("w%d", i%4), now-2
			j.Tries = []attempt{{Worker: j.Worker, Started: now - 3, Finished: now - 2, MS: 1000}}
		}
	}
	q.Jobs = jobs
	return q
}

// The summary counted from the index is the one counted part by part.
func TestGroupSummaryIsExact(t *testing.T) {
	q := largeGroup(t, 300, 120)
	q.Lock()
	defer q.Unlock()
	half := 0.5
	q.nodes["s1"], q.nodes["s2"] = presence{Node: Node{Name: "w1"}}, presence{Node: Node{Name: "other"}}
	q.live = map[string]liveRun{}
	for i := 1; i <= 300; i++ {
		q.Jobs[i].Weight = float64(i % 7)
		if i > 280 {
			q.leases[q.Jobs[i].ID] = lease{Owner: []string{"s1", "s2"}[i%2], Started: time.Now()}
		}
	}
	q.live["part-290"] = liveRun{runReport: runReport{Progress: &half}}
	check := func() {
		t.Helper()
		root, _ := q.find("root")
		a, b := q.groupView(root, q.partsOf("root"), false), q.groupSummary(root, q.busyParts()["root"])
		if a.Share == nil || b.Share == nil || *a.Share-*b.Share > 1e-9 || *b.Share-*a.Share > 1e-9 {
			t.Fatal("share", a.Share, b.Share)
		}
		a.Share, b.Share = nil, nil
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("\n%+v\n%+v", a.Progress, b.Progress)
		}
		if x, y := q.groupLive(q.partsOf("root")), q.groupLive(q.busyParts()["root"]); !reflect.DeepEqual(x, y) {
			t.Fatal(x, y)
		}
	}
	check()
	// A change in place must not leave the old sums.
	db := q.edit()
	for _, i := range []int{130, 131} {
		j := db.touch(i)
		j.State, j.Worker = []string{"done", "failed"}[i%2], "new"
	}
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	check()
	if v := q.groupSummary(q.Jobs[0], nil); !slices.Contains(v.Workers, "new") || v.Completed != 121 || v.Failed != 1 {
		t.Fatal(v.Progress)
	}
}

// Results are taken and leases go on when there is no room for more work.
func TestBusyDevicePoll(t *testing.T) {
	for _, osName := range []string{"", "linux"} {
		q := largeGroup(t, 200, 0)
		for i := range q.Jobs[1:] {
			q.Jobs[i+1].OS = osName
		}
		p := Poll{Node: Node{Resources: Resources{2, 1024}, Name: "a", OS: "linux", Level: agentLevel, Session: strings.Repeat("a", 16), Code: true}}
		now := time.Now()
		q.Lock()
		first, err := q.poll(p, now, "")
		if err != nil || len(first) != 2 {
			t.Fatal(len(first), err)
		}
		p.Active = []string{first[0].ID, first[1].ID}
		again, err := q.poll(p, now.Add(10*time.Second), "")
		if err != nil || len(again) != 2 || q.leases[first[0].ID].Until != now.Add(10*time.Second+leaseTTL) {
			t.Fatal("the lease must go on", len(again), err)
		}
		p.Active, p.Results = p.Active[1:], map[string]Result{first[0].ID: {Pi: 3.14, DurationMS: 5}}
		next, err := q.poll(p, now.Add(11*time.Second), "")
		if err != nil || len(next) != 2 || slices.ContainsFunc(next, func(j Job) bool { return j.ID == first[0].ID }) {
			t.Fatal("a free place must be taken", len(next), err)
		}
		if j, _ := q.find(first[0].ID); j.State != "done" {
			t.Fatal(j.State)
		}
		q.Unlock()
	}
}

// Parts that differ in what they need are not taken for each other.
func TestPartsOfSeveralKinds(t *testing.T) {
	q := largeGroup(t, 400, 0)
	for i := 1; i <= 400; i++ {
		if j := &q.Jobs[i]; i <= 300 {
			j.OS = "windows"
		} else if i <= 390 {
			j.Labels = []string{"ssd"}
		}
	}
	q.Lock()
	defer q.Unlock()
	p := Poll{Node: Node{Resources: Resources{4, 1024}, Name: "a", OS: "linux", Level: agentLevel, Session: strings.Repeat("a", 16)}}
	got, err := q.poll(p, time.Now(), "")
	if err != nil || len(got) != 4 || got[0].Index != 391 {
		t.Fatal(len(got), err)
	}
}

// Whatever parts need, a free device gets one if it can run any: parts it must
// refuse do not stand for those it can take.
func TestMixedPartsReachEveryDevice(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	mixed := 0
	for round := range 3000 {
		q := &queue{leases: map[string]lease{}, nodes: map[string]presence{}, catalog: &storageCatalog{stored: map[string]int{}}, changed: make(chan struct{})}
		q.Agents = map[string]AgentSettings{"a": {MaxTasks: 1, Trusted: r.IntN(2) == 0}}
		q.Jobs = []Job{{ID: "root", State: "pending", Created: 1, Task: Task{Kind: "pi", Resources: Resources{64, 65536}}, Plan: &Plan{Parts: 40, PartCPU: 1, PartMiB: 128}}}
		for i := range 40 {
			j := Job{ID: fmt.Sprint("p", i), Parent: "root", Index: i + 1, State: "pending", Created: 1, Task: Task{Kind: "pi", Resources: Resources{1, 128}, Timeout: 60}}
			for _, k := range []int{r.IntN(16), r.IntN(16)} {
				switch k {
				case 0:
					j.Stream = &source{}
				case 1:
					j.Slice = &FileSlice{}
				case 2:
					j.InputFrom = "x"
				case 3:
					j.Timeout = 90_000
				case 4:
					j.PerFile = true
				case 5:
					j.Packages = []string{"numpy"}
				case 6:
					j.Attach = []Attachment{{File: "f", Name: "f", Size: 1 << 30, Stream: r.IntN(2) == 0}}
				case 7:
					j.Attach = []Attachment{{File: "g", Name: "g", Size: 1}}
				case 8:
					j.Tools = []string{[]string{"git", "python"}[r.IntN(2)]}
				case 9:
					j.Checkpoints = true
				case 10:
					j.Secrets = map[string]string{"A": "a"}
				case 11:
					j.Mounts = []MountSpec{{Folder: "x", Mode: "mount"}}
				case 12:
					j.OS, j.CPU = "linux", 1+r.IntN(3)
				case 13:
					j.Labels, j.DiskMiB = []string{"ssd"}, 100
				}
			}
			q.Jobs = append(q.Jobs, j)
		}
		n := Node{Name: "a", Session: strings.Repeat("a", 16), OS: []string{"linux", "windows"}[r.IntN(2)], Resources: Resources{2, 4096}, Level: []int{6, 10, 12, 13, agentLevel}[r.IntN(5)], InputStream: r.IntN(2) == 0, ReadsBlobs: r.IntN(2) == 0,
			CanMount: r.IntN(2) == 0, TellsFiles: r.IntN(2) == 0, FreeDiskMiB: []int{10, 100_000}[r.IntN(2)], DiskMiB: 1000 * r.IntN(2), KeptFiles: []string{"g"}, Tools: map[string][]string{"git": {"2"}}}
		if r.IntN(2) == 0 {
			n.Labels = []string{"ssd"}
		}
		can := 0
		for _, j := range q.Jobs[1:] {
			if q.eligible(j, n) && (j.DiskMiB == 0 || j.DiskMiB <= n.FreeDiskMiB) {
				can++
			}
		}
		got, err := q.poll(Poll{Node: n}, time.Now(), "")
		if err != nil || (len(got) > 0) != (can > 0) || len(got) > 0 && !q.eligible(q.Jobs[got[0].Index], n) {
			t.Fatalf("round %d: %d parts fit, given %d, %v; %+v", round, can, len(got), err, n)
		}
		if can > 0 && can < 40 {
			mixed++
		}
	}
	if mixed < 1000 {
		t.Error("too few rounds told anything", mixed)
	}
}

func TestRunLogsOfDeletedTasks(t *testing.T) {
	q, err := openQueue(t.TempDir() + "/jobs.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "a.b", "ab", "c"} {
		for _, at := range []string{"1700000000", "1700000001"} {
			if err := os.WriteFile(q.runLogPrefix(id)+at, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	q.removeRunLogs("a", "c")
	for id, stays := range map[string]bool{"a": false, "a.b": true, "ab": true, "c": false} {
		if fileExists(q.runLogPrefix(id)+"1700000001") != stays || fileExists(q.runLogPrefix(id)+"1700000000") != stays {
			t.Error(id, "stays:", stays)
		}
	}
}

func TestNameSearch(t *testing.T) {
	names := []string{"", "Отчёт/Мир ABC.TXT", "ABCабв", "İstanbul", "a\xffБ", "ПРИВЕТ", "Kelvin K", "x/ДЛИННОЕ имя"}
	for _, query := range []string{"abc", "мир", "отчёт/м", "i", "б", "привет", "k", "нет", "\ufffd", "е и"} {
		found := nameSearch(query)
		for _, name := range names {
			if want := strings.Contains(strings.ToLower(name), query); found(name) != want {
				t.Errorf("%q in %q: %v", query, name, !want)
			}
		}
	}
}

// Pages of one walk are parts of one list, whatever happens meanwhile.
func TestFolderListKeptBetweenPages(t *testing.T) {
	var files []remoteFile
	for i := range 25_000 {
		files = append(files, remoteFile{Path: fmt.Sprintf("%06d", i)})
	}
	rand.Shuffle(len(files), func(i, j int) { files[i], files[j] = files[j], files[i] })
	q, walks := &queue{}, 0
	next := func(yield func(remoteFile) bool) {
		walks++
		for _, f := range files {
			if !yield(f) {
				return
			}
		}
	}
	read := func(who string) []remoteFile {
		got, err := allPages(func(after string) ([]remoteFile, error) { return q.folderPage(who, after, agentPage, next), nil })
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := read("a"); len(got) != 25_000 || walks != 1 || len(q.folderLists) != 0 || !slices.IsSortedFunc(got, func(a, b remoteFile) int { return strings.Compare(a.Path, b.Path) }) {
		t.Fatal(len(got), walks, len(q.folderLists))
	}
	// Exactly full pages end with an empty one.
	files = files[:20_000]
	if got := read("a"); len(got) != 20_000 || len(q.folderLists) != 0 {
		t.Fatal(len(got), len(q.folderLists))
	}
	// One full page is asked about once more: the answer is of the same list.
	files, walks = files[:agentPage], 0
	one, _ := allPages(func(after string) ([]remoteFile, error) {
		page := q.folderPage("one", after, agentPage, next)
		if after == "" {
			files = append(files, remoteFile{Path: "z-new"})
		}
		return page, nil
	})
	if len(one) != agentPage || walks != 1 {
		t.Fatal(len(one), walks)
	}
	files = files[:20_000]
	// Without the list, as after a restart of Main, the walk goes on.
	first := q.folderPage("b", "", agentPage, next)
	q.dropFolderList("b")
	if second := q.folderPage("b", first[agentPage-1].Path, agentPage, next); len(second) != agentPage || second[0].Path <= first[agentPage-1].Path {
		t.Fatal(len(second))
	}
	for i := range 3 * folderLists {
		q.folderPage(fmt.Sprint("many", i), "", agentPage, next)
	}
	if len(q.folderLists) > folderLists {
		t.Fatal(len(q.folderLists))
	}
}

// A bucket that did not change leaves the list of files as it is.
func TestUnchangedBucketKeepsList(t *testing.T) {
	q, err := openQueue(t.TempDir() + "/jobs.json")
	if err != nil {
		t.Fatal(err)
	}
	s := S3Target{ID: "s", Bucket: "b", Folder: "Бакет", Read: true}
	objects := []s3Object{{Key: "a.txt", ETag: `"1"`, Size: 1, LastModified: "2026-01-02T03:04:05Z"}, {Key: "x/A.txt", ETag: `"2"`, Size: 2}, {Key: "x//A.txt", ETag: `"3"`, Size: 2}}
	list := func(objects []s3Object, known map[string]bool, ready sourceRows) []StoredFile {
		q.Lock()
		defer q.Unlock()
		db := q.database
		q.listSource(&db, s, objects, ready, known, false, time.Now())
		if err := q.save(db); err != nil {
			t.Fatal(err)
		}
		return q.Files
	}
	first := list(objects, nil, s.prepare(objects))
	if len(first) != 3 || first[1].Name != "Бакет/x/A.txt" || first[2].Name != "Бакет/x/A (2).txt" || first[0].Modified == 0 {
		t.Fatalf("%+v", first)
	}
	// A list prepared for the connection as it was before is made anew.
	if again := list(objects, nil, sourceRows{}); !sameSlice(first, again) {
		t.Fatal("the list was replaced")
	}
	objects[1].ETag = `"new"`
	if next := list(objects[:2], nil, s.prepare(objects[:2])); len(next) != 2 || next[0].ID != first[0].ID || next[1].ETag != "new" || next[1].Name != "Бакет/x/A.txt" {
		t.Fatalf("%+v", next)
	}
	// What was written while the bucket was listed is not lost.
	if next := list(objects[:1], map[string]bool{first[0].ID: true}, s.prepare(objects[:1])); len(next) != 2 {
		t.Fatalf("%+v", next)
	}
}

// Browsers keep the files of the panel until Main brings others.
func TestPanelFilesAreKept(t *testing.T) {
	q, err := openQueue(t.TempDir() + "/jobs.json")
	if err != nil {
		t.Fatal(err)
	}
	h := q.api("admin", "worker")
	get := func(path string, head ...string) *httptest.ResponseRecorder {
		w, r := httptest.NewRecorder(), httptest.NewRequest("GET", path, nil)
		for i := 0; i < len(head); i += 2 {
			r.Header.Set(head[i], head[i+1])
		}
		h.ServeHTTP(w, r)
		return w
	}
	page := get("/")
	links := regexp.MustCompile(`(?:src|href)="(/[^"]+\.(?:js|css)[^"]*)"`).FindAllStringSubmatch(page.Body.String(), -1)
	if page.Header().Get("Cache-Control") != "no-cache" || page.Header().Get("Content-Security-Policy") == "" || len(links) < 15 {
		t.Fatal(page.Header(), len(links))
	}
	for _, l := range links {
		plain, packed := get(l[1]), get(l[1], "Accept-Encoding", "br, gzip")
		if !strings.Contains(plain.Header().Get("Cache-Control"), "immutable") || plain.Header().Get("Content-Encoding") != "" {
			t.Fatal(l[1], plain.Header())
		}
		if packed.Header().Get("Content-Encoding") == "gzip" {
			z, err := gzip.NewReader(packed.Body)
			if err != nil {
				t.Fatal(err)
			}
			if b, _ := io.ReadAll(z); !bytes.Equal(b, plain.Body.Bytes()) {
				t.Fatal(l[1], "differs when compressed")
			}
		}
	}
	tag := get("/app.js").Header().Get("ETag")
	if w := get("/app.js", "If-None-Match", `"x", W/`+tag); w.Code != http.StatusNotModified || w.Body.Len() != 0 {
		t.Fatal(w.Code)
	}
	if w := get("/app.js?v=old"); w.Header().Get("Cache-Control") != "no-cache" || w.Code != 200 {
		t.Fatal(w.Header())
	}
	if w := get("/metrics"); w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("only the panel itself may be kept", w.Header())
	}
	for in, want := range map[string]bool{"": false, "gzip": true, "br, gzip;q=0.5": true, "GZip": true, "gzip ;q=0.5": true, "gzip; Q=0.01": true, "x-gzip": false, "gzip;q=0": false, "gzip; q=0.000": false, "deflate": false} {
		if takesGzip(&http.Request{Header: http.Header{"Accept-Encoding": {in}}}) != want {
			t.Error(in)
		}
	}
}

// A view made from the last one is the view made from nothing.
func TestViewReusesTasks(t *testing.T) {
	q := largeGroup(t, 20, 5)
	for i := range 60 {
		q.Jobs = append(q.Jobs, Job{ID: fmt.Sprint("t", i), State: "done", Task: Task{Kind: "pi", Name: fmt.Sprint(i)}})
	}
	last := q.snapshot("")
	reused := 0
	for _, change := range []func(){
		func() { q.Jobs[25].Name = "другое" },
		func() { q.Jobs = slices.Delete(slices.Clone(q.Jobs), 30, 55) },
		func() { q.Jobs = append(slices.Clone(q.Jobs), Job{ID: "n", State: "done"}) },
	} {
		q.Lock()
		change()
		state := q.status().(map[string]any)
		q.Unlock()
		a, err := newPanelView(state, last)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := newPanelView(state, nil)
		x, _ := a.whole()
		y, _ := b.whole()
		if !bytes.Equal(x, y) {
			t.Fatal("the views differ")
		}
		for id, j := range a.jobs {
			if sameSlice(j, last.jobs[id]) {
				reused++
			}
		}
		if d, err := json.Marshal(a.since(last)); err != nil || len(d) == 0 {
			t.Fatal(err)
		}
		last = a
	}
	if reused < 100 {
		t.Fatal("tasks were written anew", reused)
	}
}

func BenchmarkPoll(b *testing.B) {
	q := largeGroup(b, 100_000, 0)
	p := Poll{Node: Node{Resources: Resources{1, 512}, Name: "a", OS: "linux", Level: agentLevel, Session: strings.Repeat("a", 16)}}
	q.Lock()
	defer q.Unlock()
	jobs, err := q.poll(p, time.Now(), "")
	if err != nil || len(jobs) != 1 {
		b.Fatal(len(jobs), err)
	}
	b.Run("free", func(b *testing.B) {
		for b.Loop() {
			delete(q.leases, jobs[0].ID)
			q.poll(p, time.Now(), "")
		}
	})
	p.Active = []string{jobs[0].ID}
	b.Run("busy", func(b *testing.B) {
		for b.Loop() {
			q.poll(p, time.Now(), "")
		}
	})
	b.Run("status", func(b *testing.B) {
		for b.Loop() {
			q.status()
		}
	})
	b.Run("logs", func(b *testing.B) {
		for b.Loop() {
			q.logSources("root")
		}
	})
}

// A folder from the index is the one found by a walk over all files.
func TestFolderIndex(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 9))
	q, _ := newQueue(t)
	folders := []string{"", "a/", "a/b/", "a/b/c/", "ab/", "d/", "d/e/"}
	name := func() string { return folders[r.IntN(len(folders))] + fmt.Sprint("f", r.IntN(60)) }
	owners := []string{"", "u", "v"}
	u := "u"
	next := 0
	for step := range 60 {
		q.Lock()
		db := q.database
		used := newNames(q.Files)
		fresh := func() StoredFile {
			next++
			owner := owners[r.IntN(3)]
			return StoredFile{ID: fmt.Sprint("i", next), Owner: owner, Name: used.take(owner, name()), Size: r.Int64N(100), Chunks: make([]string, r.IntN(3)), Replicas: 1}
		}
		if step%4 == 0 {
			f := fresh()
			db.newFile = &f
		} else {
			db.Files = slices.Clone(q.Files)
			for range 12 {
				if len(db.Files) == 0 || r.IntN(2) == 0 {
					db.Files = append(db.Files, fresh())
					continue
				}
				i := r.IntN(len(db.Files))
				switch f := &db.Files[i]; r.IntN(4) {
				case 0:
					db.Files = slices.Delete(db.Files, i, i+1)
				case 1:
					f.Deleted = 5
				case 2:
					if f.live() {
						f.Name = used.take(f.Owner, name())
					}
				case 3:
					f.Superseded = 7
				}
			}
		}
		db.Grants = nil
		for range r.IntN(4) {
			p := []string{"a", "a/b", "a/b/c", "d/e", "ab", "a/f1", "f2", "d/e/f3"}[r.IntN(8)]
			db.Grants = append(db.Grants, Grant{Owner: []string{"", "v", "u"}[r.IntN(3)], Path: p, To: "u"})
		}
		if err := q.save(db); err != nil { // checks the index too (verify)
			t.Fatal(err)
		}
		q.Unlock()
		for _, viewer := range []*string{nil, &u} {
			for _, section := range []string{"", "mine", "shared", "all"} {
				for _, dir := range []string{"", "a", "a/b", "ab", "d", "d/e", "none"} {
					got, err := q.listFiles(listRequest{Section: section, Folder: dir, Limit: 1000}, viewer)
					if err != nil {
						t.Fatal(err)
					}
					var files, have []string
					stats := map[string]folderStat{}
					for _, f := range q.Files {
						own := viewer == nil || f.Owner == *viewer
						if !f.live() || !q.visible(f, viewer) || section == "shared" && own || (section == "" || section == "mine") && !own {
							continue
						}
						rest, ok := f.Name, true
						if dir != "" {
							rest, ok = strings.CutPrefix(f.Name, dir+"/")
						}
						if !ok {
							continue
						}
						top, _, deeper := strings.Cut(rest, "/")
						if !deeper {
							files = append(files, f.ID)
							continue
						}
						s := stats[joinStore(dir, top)]
						s.Path, s.Size, s.Count, s.Chunks = joinStore(dir, top), s.Size+f.Size, s.Count+1, s.Chunks+len(f.Chunks)
						stats[s.Path] = s
					}
					for _, f := range got.Files {
						have = append(have, f.ID)
					}
					slices.Sort(files)
					slices.Sort(have)
					same := slices.Equal(files, have) && len(stats) == len(got.Folders)
					for _, d := range got.Folders {
						same = same && stats[d.Path] == d
					}
					if !same {
						t.Fatalf("step %d, %v %q in %q, grants %+v\nwant %v %v\ngot  %v %v", step, viewer != nil, section, dir, q.Grants, files, stats, have, got.Folders)
					}
				}
			}
		}
	}
}

// writeLogs makes logs of n parts and returns the text they make together.
func writeLogs(t testing.TB, q *queue, n, lines int) string {
	r := rand.New(rand.NewPCG(1, 2))
	for i := 1; i <= n; i++ {
		j := &q.Jobs[i]
		var b bytes.Buffer
		for k := range lines {
			x, _ := json.Marshal(logLine{T: 1_700_000_000_000 + r.Int64N(int64(lines)*20), S: []string{"out", "err", "event"}[r.IntN(3)], M: fmt.Sprintf("строка %d \"<&>\" \t %s", k, strings.Repeat("x", r.IntN(200)))})
			b.Write(append(x, '\n'))
		}
		if err := os.WriteFile(q.runLogPrefix(j.ID)+fmt.Sprint(j.Tries[0].Started), b.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	list, _, _ := q.readRunLogs(q.logSources("root"), func(_ logSource, l logLine) bool { return l.S != "event" }, 0)
	var b strings.Builder
	for _, l := range list {
		fmt.Fprintf(&b, "%s часть %d попытка %d %s %s | %s\n", time.UnixMilli(l.T).Format("2006-01-02 15:04:05.000"), l.Part, l.Attempt, l.Worker, l.S, l.M)
	}
	return b.String()
}

// The log sent in pieces is the one put together in memory, line by line.
func TestLogExport(t *testing.T) {
	piece, open := exportPiece, exportOpen
	defer func() { exportPiece, exportOpen = piece, open }()
	q := largeGroup(t, 40, 40)
	want := writeLogs(t, q, 40, 150)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	c := runClient{s.URL, "admin"}
	left := func() int {
		list, _ := os.ReadDir(strings.TrimSuffix(q.file, "/jobs.json"))
		return len(slices.DeleteFunc(list, func(e os.DirEntry) bool { return !strings.HasPrefix(e.Name(), exportMark) }))
	}
	for _, size := range []int{8 << 20, 20_000} { // in memory; many files merged twice
		exportPiece, exportOpen = size, 5
		var old struct{ Text string }
		if err := c.work(workRequest{Action: "log-file", ID: "root"}, &old); err != nil || old.Text != want {
			t.Fatal("the text in JSON differs", err, len(old.Text), len(want))
		}
		var text strings.Builder
		if err := c.work(workRequest{Action: "log-file", ID: "root", Format: "text"}, &text); err != nil || text.String() != want {
			t.Fatal("the text differs", err)
		}
		var link struct{ URL string }
		if err := c.work(workRequest{Action: "log-link", ID: "root"}, &link); err != nil {
			t.Fatal(err)
		}
		resp, err := http.Get(s.URL + link.URL)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || string(b) != want || !strings.Contains(resp.Header.Get("Content-Disposition"), ".log") {
			t.Fatal("the file differs", err, resp.Header)
		}
	}
	waitFor(t, "the pieces to go", func() bool { return left() == 0 })
	if err := c.work(workRequest{Action: "log-link", ID: "none"}, new(any)); err == nil {
		t.Fatal("a link to nothing")
	}
	// A reader that leaves stops the work, and nothing stays on the disk.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	x := &logExport{q: q, list: q.logSources("root"), keep: func(logSource, logLine) bool { return true }}
	runs, err := x.sort(ctx)
	for _, r := range runs {
		r.close()
	}
	if err == nil || left() != 0 {
		t.Fatal(err, left())
	}
	// Logs already tidied away have no lines.
	exportPiece = 8 << 20
	for i := 1; i <= 40; i++ {
		q.removeRunLogs(q.Jobs[i].ID)
	}
	var none strings.Builder
	if err := c.work(workRequest{Action: "log-file", ID: "root", Format: "text"}, &none); err != nil || none.Len() != 0 {
		t.Fatal(err, none.Len())
	}
}
