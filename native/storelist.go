package main

// Lists of files in portions. The storage may hold millions of them, so the
// state of the panel carries only totals and a mark that changes with the
// list; pages are asked for when they are shown. Devices read the lists of
// folders the same way.

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"fmt"
	"hash/maphash"
	"maps"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxPage   = 50_000 // rows of the panel in one answer
	agentPage = 10_000 // files of a folder in one answer to a device
)

/* Totals */

// storeStats is what the views of files share. It is counted at most every
// few seconds: with millions of files that takes a while.
type storeStats struct {
	files     []StoredFile
	at        time.Time
	cost      time.Duration
	online    map[string]bool // holders within reach
	versions  map[filePath]int
	perDevice map[string]int // files with parts there
	views     map[string]*storeTotals
}

// storeTotals describe the files one viewer sees.
type storeTotals struct {
	Rev            string // changes with the list
	Files, S3Files int
	Bytes, S3Bytes int64
	Trash, Lost    int
	LostBytes      int64
	Shared         bool     // others share folders with the viewer
	Away           []string `json:",omitempty"` // devices the lost files wait for
	LostFiles      []fileView
	lost           []string
}

var revSeed = maphash.MakeSeed()

func (q *queue) holdersUp() map[string]bool {
	online := map[string]bool{mainHolder: true}
	for _, p := range q.nodes {
		if p.Storage {
			online[p.Name] = true
		}
	}
	for _, t := range q.chunkBuckets() {
		online[t.holder()] = true
	}
	return online
}

// fileStats counts the files. Called with q locked.
func (q *queue) fileStats(now time.Time) *storeStats {
	online := q.holdersUp()
	if s := q.storeStat; s != nil {
		age := now.Sub(s.at)
		if s.cost > 50*time.Millisecond && age < 20*s.cost || age < 2*time.Second && sameSlice(s.files, q.Files) && maps.Equal(s.online, online) {
			return s
		}
	}
	s := &storeStats{files: q.Files, at: now, online: online, versions: map[filePath]int{}, perDevice: map[string]int{}, views: map[string]*storeTotals{}}
	begin := time.Now()
	var on []string
	for i := range q.Files {
		f := &q.Files[i]
		if f.Superseded > 0 {
			s.versions[filePath{f.Owner, f.Name}]++
		}
		on = on[:0]
		for _, c := range f.Chunks {
			for _, h := range q.Blobs[c].Holders {
				if !slices.Contains(on, h) {
					on = append(on, h)
				}
			}
		}
		for _, h := range on {
			s.perDevice[h]++
		}
	}
	s.cost = time.Since(begin)
	q.storeStat = s
	return s
}

// totals are the totals of a viewer, nil for the administrator. Called with
// q locked.
func (q *queue) totals(owner *string, now time.Time) *storeTotals {
	s := q.fileStats(now)
	who := "\x00"
	if owner != nil {
		who = *owner
	}
	if t := s.views[who]; t != nil {
		return t
	}
	begin := time.Now()
	t := &storeTotals{LostFiles: []fileView{}}
	var h maphash.Hash
	h.SetSeed(revSeed)
	var nums [6 * 8]byte
	mark := func(id, name string, n ...int64) {
		h.WriteString(id)
		h.WriteByte(0)
		h.WriteString(name)
		h.WriteByte(0)
		for i, x := range n {
			binary.LittleEndian.PutUint64(nums[i*8:], uint64(x))
		}
		h.Write(nums[:len(n)*8])
	}
	away := map[string]bool{}
	for i := range s.files {
		f := &s.files[i]
		if f.Superseded > 0 || !q.visible(*f, owner) {
			continue
		}
		have, copies, onMain := q.reach(f, s.online)
		mark(f.ID, f.Name, f.Size, f.Deleted, int64(f.Replicas), int64(have), int64(copies), int64(onMain))
		if f.Deleted > 0 {
			t.Trash++
			continue
		}
		if have < len(f.Chunks) {
			t.Lost++
			t.LostBytes += f.Size
			t.lost = append(t.lost, f.ID)
			if len(t.LostFiles) < 5 {
				t.LostFiles = append(t.LostFiles, q.fileView(*f, owner, s))
			}
			if owner == nil {
				list, _ := q.awayOf(*f, func(h string) bool { return s.online[h] })
				for _, d := range list {
					away[d] = true
				}
			}
		}
		switch {
		case owner != nil && f.Owner != *owner:
			t.Shared = true
		case f.Remote != nil:
			t.S3Files++
			t.S3Bytes += f.Size
		default:
			t.Files++
			t.Bytes += f.Size
		}
	}
	if owner != nil && slices.ContainsFunc(q.Grants, func(g Grant) bool { return g.To == *owner }) {
		t.Shared = true
	}
	for _, f := range q.Folders {
		mark(f.Owner, f.Path, int64(f.Replicas))
	}
	t.Rev = fmt.Sprintf("%x", h.Sum64())
	t.Away = slices.Sorted(maps.Keys(away))
	s.cost += time.Since(begin)
	s.views[who] = t
	return t
}

// reach counts the parts of a file with a copy within reach, and the copies
// of the rarest one.
func (q *queue) reach(f *StoredFile, online map[string]bool) (have, copies, onMain int) {
	if len(f.Chunks) == 0 {
		return 0, f.Replicas, 0
	}
	copies = 1 << 30
	for _, c := range f.Chunks {
		live := 0
		for _, h := range q.Blobs[c].Holders {
			if online[h] {
				live++
			}
			if h == mainHolder {
				onMain++
			}
		}
		if live > 0 {
			have++
		}
		copies = min(copies, live)
	}
	return have, copies, onMain
}

func (q *queue) fileView(f StoredFile, owner *string, s *storeStats) fileView {
	v := fileView{ID: f.ID, Name: f.Name, Owner: f.Owner, Size: f.Size, Chunks: len(f.Chunks), Replicas: f.Replicas, Created: f.modTime().Unix(), Available: 1,
		Deleted: f.Deleted, Encrypted: f.Encrypted, Raw: f.Raw, Shared: owner != nil && f.Owner != *owner, Version: s.versions[filePath{f.Owner, f.Name}]}
	if f.Remote != nil {
		v.Source = f.Remote.Source
	}
	if t := q.tenant(f.Owner); t != nil {
		v.OwnerName = t.Name
	}
	have := 0
	have, v.Copies, v.OnMain = q.reach(&f, s.online)
	if n := len(f.Chunks); n > 0 {
		if v.Available = float64(have) / float64(n); have < n && owner == nil {
			v.Away, _ = q.awayOf(f, func(h string) bool { return s.online[h] })
		}
	}
	return v
}

// fileViews lists everything a viewer sees, the latest first: for clients
// without a panel. Called with q locked.
func (q *queue) fileViews(owner *string) []fileView {
	q.storeStat = nil
	s := q.fileStats(time.Now())
	out := []fileView{}
	for _, f := range q.Files {
		if f.Superseded == 0 && q.visible(f, owner) {
			out = append(out, q.fileView(f, owner, s))
		}
	}
	slices.SortStableFunc(out, func(a, b fileView) int { return cmp.Compare(b.Created, a.Created) })
	return out
}

// bucketFolder is a folder of the viewer whose files lie in a bucket.
type bucketFolder struct {
	Folder string
	ID     string `json:",omitempty"` // for those who manage the storage
	Name   string `json:",omitempty"`
	// ReadOnly: nothing may be written; AddOnly: new files may.
	ReadOnly, AddOnly, Busy bool `json:",omitempty"`
}

func (q *queue) bucketFolders(owner *string) []bucketFolder {
	out := []bucketFolder{}
	for _, t := range q.S3Targets {
		if t.Folder == "" {
			continue
		}
		b := bucketFolder{Folder: t.Folder, ReadOnly: !t.Write, AddOnly: t.Write && !t.Replace, Busy: q.listingNow[t.ID]}
		if owner == nil {
			b.ID, b.Name = t.ID, t.Name
			out = append(out, b)
			continue
		}
		for _, g := range q.Grants {
			if g.Owner != "" || g.To != *owner || !under(g.Path, t.Folder) && !under(t.Folder, g.Path) {
				continue
			}
			x := b
			if under(g.Path, t.Folder) {
				x.Folder = g.Path
			}
			x.ReadOnly = x.ReadOnly || !g.Write
			out = append(out, x)
		}
	}
	return out
}

/* Pages */

type listRequest struct {
	// Section is mine, shared, trash, lost or all (what tasks may read).
	Section, Folder, Query string
	Exts                   []string // endings of names; Other: all but those
	Other                  bool
	Sort                   string // name, size, new, path
	Back                   bool
	// Deep lists files and folders at any depth, not only right in Folder.
	Deep bool
	// Only is files or folders; Data leaves out empty files and service
	// folders.
	Only          string
	Data          bool
	Offset, Limit int
	// Pick is an item to return in any case: a file or folder:PATH. IDs asks
	// only for files by their IDs.
	Pick string
	IDs  []string
}

type folderStat struct {
	Path          string
	Size          int64
	Count, Chunks int
	Replicas      int `json:",omitempty"`
}

type fileList struct {
	Rev                 string
	Folders             []folderStat
	Files               []fileView
	TotalFolders, Total int
	Picked              *folderStat `json:",omitempty"`
	PickedFile          *fileView   `json:",omitempty"`
}

// nameSearch tells whether a name contains lowered words in any case. A search
// goes through every name there is, so it makes no copies of them.
func nameSearch(query string) func(name string) bool {
	want := []byte(query)
	var low []byte
	return func(name string) bool {
		low = low[:0]
		for i := 0; i < len(name); i++ {
			c := name[i]
			if c >= utf8.RuneSelf {
				for _, r := range name[i:] {
					low = utf8.AppendRune(low, unicode.ToLower(r))
				}
				break
			}
			if 'A' <= c && c <= 'Z' {
				c += 'a' - 'A'
			}
			low = append(low, c)
		}
		return bytes.Contains(low, want)
	}
}

func lowerName(s string) string { return strings.ReplaceAll(strings.ToLower(s), "ё", "е") }

// listFiles answers a page. It takes the lock itself: sorting a long list
// must not hold the others.
func (q *queue) listFiles(a listRequest, owner *string) (fileList, error) {
	if a.Limit <= 0 {
		a.Limit = 300
	}
	if a.Limit > maxPage || a.Offset < 0 || len(a.IDs) > maxPage {
		return fileList{}, bad(fmt.Sprintf("За один запрос выдаётся не более %d строк", maxPage))
	}
	q.Lock()
	now := time.Now()
	total := q.totals(owner, now)
	out := fileList{Rev: total.Rev, Folders: []folderStat{}, Files: []fileView{}}
	files := q.Files // replaced, never changed in place
	var grants []Grant
	for _, g := range q.Grants {
		if owner != nil && g.To == *owner {
			grants = append(grants, g)
		}
	}
	explicit := []Folder{}
	for _, f := range q.Folders {
		if owner == nil || f.Owner == *owner || q.granted(f.Owner, f.Path, *owner, false) {
			explicit = append(explicit, f)
		}
	}
	lost := map[string]bool{}
	if a.Section == "lost" {
		for _, id := range total.lost {
			lost[id] = true
		}
	}
	view := func(list []*StoredFile) {
		s := q.fileStats(now)
		for _, f := range list {
			if x := q.storedFile(f.ID); x != nil {
				f = x
			}
			out.Files = append(out.Files, q.fileView(*f, owner, s))
		}
	}
	if a.IDs != nil {
		defer q.Unlock()
		for _, id := range a.IDs {
			if f := q.storedFile(id); f != nil && q.visible(*f, owner) {
				view([]*StoredFile{f})
			}
		}
		return out, nil
	}
	if f := q.storedFile(a.Pick); f != nil && q.visible(*f, owner) {
		v := q.fileView(*f, owner, q.fileStats(now))
		out.PickedFile = &v
	}
	var picked []StoredFile
	pick, pickFolder := strings.CutPrefix(a.Pick, "folder:")
	if pickFolder {
		picked, _ = q.folderFiles(pick, owner) // what a task would get
	}
	// A search looks everywhere; the trash and the lost files are flat.
	// A folder as it is shown in the panel comes from the index of folders.
	flat := strings.TrimSpace(a.Query) != "" && !a.Deep || len(a.Exts) > 0 || a.Section == "trash" || a.Section == "lost"
	ready := !flat && !a.Deep && !a.Data
	folders := map[string]*folderStat{}
	type row struct {
		f   *StoredFile
		key string
	}
	var rows []row
	if ready {
		files = nil
		q.folderIndex().list(a.Folder, foldersSeen(a.Section, owner, grants), func(name string, n *folderNode) {
			if a.Only == "files" {
				return
			}
			p := joinStore(a.Folder, name)
			d := folders[p]
			if d == nil {
				d = &folderStat{Path: p}
				folders[p] = d
			}
			d.Size += n.size
			d.Count += n.count
			d.Chunks += n.chunks
		}, func(id string) {
			if a.Only != "folders" {
				rows = append(rows, row{f: q.storedFile(id)})
			}
		}, func(owner, name string) *StoredFile {
			if i, ok := q.catalog.live[filePath{owner, name}]; ok {
				return &q.Files[i]
			}
			return nil
		})
	}
	q.Unlock()

	mine := func(o string) bool { return owner == nil || o == *owner }
	inSection := func(f *StoredFile) bool {
		if f.Superseded > 0 || (f.Deleted > 0) != (a.Section == "trash") {
			return false
		}
		own := mine(f.Owner)
		switch a.Section {
		case "shared":
			if own {
				return false
			}
		case "", "mine":
			return own
		case "lost":
			return lost[f.ID]
		}
		return own || slices.ContainsFunc(grants, func(g Grant) bool { return g.Owner == f.Owner && under(f.Name, g.Path) })
	}
	query := strings.TrimSpace(strings.ToLower(a.Query))
	found := nameSearch(query)
	fits := func(name string) bool { return query == "" || found(name) }
	typed := func(name string) bool {
		if len(a.Exts) == 0 {
			return true
		}
		return slices.Contains(a.Exts, strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))) != a.Other
	}
	folder := func(p string) *folderStat {
		d := folders[p]
		if d == nil {
			d = &folderStat{Path: p}
			folders[p] = d
		}
		return d
	}
	// top is the folder right below the current one that a path lies in.
	top := func(p string) string {
		rest := p
		if a.Folder != "" {
			rest = strings.TrimPrefix(p, a.Folder+"/")
		}
		first, _, _ := strings.Cut(rest, "/")
		return joinStore(a.Folder, first)
	}
	for i := range files {
		f := &files[i]
		if !inSection(f) || !flat && a.Folder != "" && !under(f.Name, a.Folder) {
			continue
		}
		if a.Data && (f.Size == 0 || strings.HasPrefix(f.Name, checkpointFolder+"/") || strings.HasPrefix(f.Name, fullFolder+"/")) {
			continue
		}
		dir := parentOf(f.Name)
		if !flat && a.Only != "files" {
			for d := dir; d != a.Folder && d != ""; d = parentOf(d) {
				if !a.Deep {
					d = top(d)
				}
				x := folder(d)
				x.Size += f.Size
				x.Count++
				x.Chunks += len(f.Chunks)
				if !a.Deep {
					break
				}
			}
		}
		if a.Only == "folders" || !flat && !a.Deep && dir != a.Folder || !fits(f.Name) || !typed(f.Name) {
			continue
		}
		rows = append(rows, row{f: f})
	}
	if !flat && a.Only != "files" && !a.Data {
		for _, e := range explicit {
			own := mine(e.Owner)
			if a.Section != "all" && (a.Section == "shared") == own || a.Folder != "" && !under(e.Path, a.Folder) || e.Path == a.Folder {
				continue
			}
			p := e.Path
			if !a.Deep {
				p = top(p)
			}
			if d := folder(p); p == e.Path {
				d.Replicas = e.Replicas
			}
		}
	}
	if d := folders[pick]; d != nil && pickFolder {
		out.Picked = &folderStat{Path: d.Path, Replicas: d.Replicas}
		for i := range picked {
			if f := &picked[i]; !a.Data || f.Size > 0 {
				out.Picked.Size += f.Size
				out.Picked.Count++
				out.Picked.Chunks += len(f.Chunks)
			}
		}
	}
	list := slices.Collect(maps.Values(folders))
	if a.Deep {
		list = slices.DeleteFunc(list, func(d *folderStat) bool { return !fits(d.Path) })
	}
	slices.SortFunc(list, func(x, y *folderStat) int {
		if a.Sort == "size" && x.Size != y.Size {
			return cmp.Compare(y.Size, x.Size)
		}
		return cmp.Or(cmp.Compare(lowerName(x.Path), lowerName(y.Path)), cmp.Compare(x.Path, y.Path))
	})
	when := func(f *StoredFile) int64 {
		if f.Deleted > 0 {
			return f.Deleted
		}
		return f.modTime().Unix()
	}
	if a.Sort == "name" || a.Sort == "" {
		for i := range rows {
			rows[i].key = lowerName(rows[i].f.Name)
		}
	}
	slices.SortFunc(rows, func(x, y row) int {
		by := 0
		switch a.Sort {
		case "size":
			by = cmp.Compare(y.f.Size, x.f.Size)
		case "new":
			by = cmp.Compare(when(y.f), when(x.f))
		case "path":
		default:
			by = cmp.Compare(x.key, y.key)
		}
		return cmp.Or(by, cmp.Compare(x.f.Name, y.f.Name), cmp.Compare(x.f.ID, y.f.ID))
	})
	if a.Back {
		slices.Reverse(list)
		slices.Reverse(rows)
	}
	out.TotalFolders, out.Total = len(list), len(rows)
	from, left := a.Offset, a.Limit
	for _, d := range list[min(from, len(list)):min(from+left, len(list))] {
		out.Folders = append(out.Folders, *d)
	}
	left -= len(out.Folders)
	from = max(0, from-len(list))
	var page []*StoredFile
	for _, r := range rows[min(from, len(rows)):min(from+left, len(rows))] {
		page = append(page, r.f)
	}
	q.Lock()
	view(page)
	q.Unlock()
	return out, nil
}

func joinStore(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

/* Lists for devices */

// pageLimit: a device that names no limit is older and wants all.
func pageLimit(n int) int {
	if n <= 0 {
		return 1 << 29
	}
	return n
}

// pageOf returns the first files after a path, in the order of paths. next
// gives the files one by one.
func pageOf(after string, limit int, next func(yield func(remoteFile) bool)) []remoteFile {
	byPath := func(a, b remoteFile) int { return strings.Compare(a.Path, b.Path) }
	out := []remoteFile{}
	last := ""
	for f := range next {
		if after != "" && f.Path <= after || last != "" && f.Path > last {
			continue
		}
		if out = append(out, f); len(out) >= 2*limit {
			slices.SortFunc(out, byPath)
			out = out[:limit]
			last = out[limit-1].Path
		}
	}
	slices.SortFunc(out, byPath)
	return out[:min(limit, len(out))]
}

// folderList is a long list one device reads page by page, kept as it was at
// the first page: every page of a list found anew would go through all files.
// The device compares the whole list with its folder only when it has it.
type folderList struct {
	files []remoteFile // by path
	used  time.Time
}

const (
	folderLists    = 16              // kept at once
	folderListTime = 2 * time.Minute // between two pages
)

// folderPage is pageOf for a device; who names the device and its folder.
// The caller has checked the rights to the folder.
func (q *queue) folderPage(who, after string, limit int, next func(yield func(remoteFile) bool)) []remoteFile {
	if limit <= 0 {
		return pageOf(after, pageLimit(limit), next)
	}
	now := time.Now()
	q.folderMu.Lock()
	for k, l := range q.folderLists {
		if now.Sub(l.used) > folderListTime {
			delete(q.folderLists, k)
		}
	}
	list := q.folderLists[who]
	if after == "" {
		list = nil
		delete(q.folderLists, who)
	}
	if list != nil {
		list.used = now
	}
	q.folderMu.Unlock()
	if after != "" && list == nil {
		return pageOf(after, limit, next) // Main was restarted meanwhile
	}
	if list == nil {
		all := slices.Collect(next)
		slices.SortFunc(all, func(a, b remoteFile) int { return strings.Compare(a.Path, b.Path) })
		if len(all) < limit { // a full page is followed by another question
			return append([]remoteFile{}, all...)
		}
		list = &folderList{files: slices.Clip(all), used: now}
		q.folderMu.Lock()
		if q.folderLists == nil {
			q.folderLists = map[string]*folderList{}
		}
		if len(q.folderLists) >= folderLists {
			oldest := ""
			for k, l := range q.folderLists {
				if oldest == "" || l.used.Before(q.folderLists[oldest].used) {
					oldest = k
				}
			}
			delete(q.folderLists, oldest)
		}
		q.folderLists[who] = list
		q.folderMu.Unlock()
	}
	from, found := slices.BinarySearchFunc(list.files, after, func(f remoteFile, path string) int { return strings.Compare(f.Path, path) })
	for ; found && from < len(list.files) && list.files[from].Path == after; from++ {
	}
	to := min(from+limit, len(list.files))
	if to-from < limit { // the last page
		q.folderMu.Lock()
		if q.folderLists[who] == list {
			delete(q.folderLists, who)
		}
		q.folderMu.Unlock()
	}
	return append([]remoteFile{}, list.files[from:to]...)
}

func (q *queue) dropFolderList(who string) {
	q.folderMu.Lock()
	delete(q.folderLists, who)
	q.folderMu.Unlock()
}

// allPages collects a list a device asks for page by page. An older Main
// ignores the page and answers with everything at once.
func allPages(ask func(after string) ([]remoteFile, error)) ([]remoteFile, error) {
	var out []remoteFile
	seen := map[string]bool{}
	for after := ""; ; {
		page, err := ask(after)
		if err != nil {
			return nil, err
		}
		fresh := 0
		for _, f := range page {
			if !seen[f.Path] {
				seen[f.Path] = true
				out = append(out, f)
				fresh++
			}
			after = max(after, f.Path)
		}
		if fresh == 0 || len(page) < agentPage {
			return out, nil
		}
	}
}
