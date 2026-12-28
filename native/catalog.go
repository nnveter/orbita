package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"reflect"
	"slices"
	"sort"
	"time"
	"unsafe"
)

// Positions never get reused, even after compaction. This lets a worker
// resume after releasing q.Lock and distinguish a new copy from an old one.
type indexedChunk struct {
	seq    uint64
	digest string
}
type chunkIndex struct {
	items []indexedChunk
	pos   map[string]uint64
	last  uint64
}

func (x *chunkIndex) add(d string) {
	if x.pos == nil {
		x.pos = make(map[string]uint64)
	}
	if x.pos[d] != 0 {
		return
	}
	x.last++
	x.pos[d] = x.last
	x.items = append(x.items, indexedChunk{x.last, d})
}

func (x *chunkIndex) remove(d string) {
	delete(x.pos, d)
	if len(x.items) > 2*len(x.pos)+256 {
		live := make([]indexedChunk, 0, len(x.pos))
		for _, e := range x.items {
			if x.pos[e.digest] == e.seq {
				live = append(live, e)
			}
		}
		x.items = live
	}
}

func (x *chunkIndex) page(after, through uint64, limit int) ([]string, uint64) {
	if x == nil || limit <= 0 {
		return nil, 0
	}
	i := sort.Search(len(x.items), func(i int) bool { return x.items[i].seq > after })
	var ds []string
	// Bound work even if many old entries have become tombstones.
	for scanned := 0; i < len(x.items); i++ {
		e := x.items[i]
		if through != 0 && e.seq > through {
			break
		}
		if x.pos[e.digest] == e.seq {
			ds = append(ds, e.digest)
		}
		scanned++
		if len(ds) == limit || scanned >= limit*4 {
			return ds, e.seq
		}
	}
	return ds, 0
}

type filePath struct{ owner, name string }
type storageCatalog struct {
	holders     map[string]*chunkIndex
	all         chunkIndex
	legacy      map[string]bool
	stored      map[string]int
	usage       map[string]int64
	files       map[string]int
	live        map[filePath]int
	needs       map[string]blobNeed // max requested by files, including all versions and trash
	extra       map[string]blobNeed // code, artifacts and unfinished uploads
	oldestTrash int64
	folders     *folderIndex
}

func (q *queue) initStorage() {
	c := &storageCatalog{holders: map[string]*chunkIndex{}, stored: map[string]int{}, legacy: map[string]bool{}}
	q.catalog = c
	c.indexFiles(q.Files)
	c.folders = newFolderIndex(q.Files)
	for d, b := range q.Blobs {
		c.indexBlob(d, Blob{}, &b)
	}
	c.extra = q.otherReferences()
	q.initRepair()
}

func (c *storageCatalog) indexFiles(files []StoredFile) {
	c.files = make(map[string]int, len(files))
	c.live = make(map[filePath]int, len(files))
	c.usage = map[string]int64{}
	c.oldestTrash = 0
	c.needs = make(map[string]blobNeed, len(files))
	for i, f := range files {
		c.addFile(i, f)
	}
}

func (c *storageCatalog) addFile(i int, f StoredFile) {
	c.files[f.ID] = i
	if f.live() {
		c.live[filePath{f.Owner, f.Name}] = i
	}
	if f.Deleted != 0 && (c.oldestTrash == 0 || f.Deleted < c.oldestTrash) {
		c.oldestTrash = f.Deleted
	}
	if f.Remote == nil {
		c.usage[f.Owner] += f.Size
	}
	for _, d := range f.Chunks {
		n := c.needs[d]
		n.replicas = max(n.replicas, f.Replicas)
		if f.Owner != "" {
			n.owner = f.Owner
		}
		c.needs[d] = n
	}
}

func (c *storageCatalog) need(d string) (blobNeed, bool) {
	n, file := c.needs[d]
	x, extra := c.extra[d]
	n.replicas = max(n.replicas, x.replicas)
	if x.owner != "" {
		n.owner = x.owner
	}
	return n, file || extra
}

func (c *storageCatalog) indexBlob(d string, old Blob, b *Blob) {
	for _, h := range old.Holders {
		c.stored[h] -= int((old.Size + (1 << 20) - 1) >> 20)
		if b == nil || !slices.Contains(b.Holders, h) {
			c.holders[h].remove(d)
		}
	}
	delete(c.legacy, d)
	if b == nil {
		c.all.remove(d)
		return
	}
	c.all.add(d)
	if !b.PerChunk && b.Size > 0 {
		c.legacy[d] = true
	}
	for _, h := range b.Holders {
		if c.holders[h] == nil {
			c.holders[h] = &chunkIndex{}
		}
		c.holders[h].add(d)
		c.stored[h] += int((b.Size + (1 << 20) - 1) >> 20)
	}
}

func (q *queue) holderPageLocked(name string, after, through uint64, limit int) ([]string, uint64) {
	return q.catalog.holders[name].page(after, through, limit)
}
func (q *queue) holderWatermarkLocked(name string) uint64 {
	if x := q.catalog.holders[name]; x != nil {
		return x.last
	}
	return 0
}
func (q *queue) holderPositionLocked(name, d string) uint64 {
	if x := q.catalog.holders[name]; x != nil {
		return x.pos[d]
	}
	return 0
}

func (db *database) stageBlob(d string, b *Blob) {
	if db.blobWrites == nil {
		db.blobWrites = map[string]*Blob{}
	}
	db.blobWrites[d] = b
}

func (db *database) pendingBlob(d string) Blob {
	if b := db.blobWrites[d]; b != nil {
		return *b
	}
	return db.Blobs[d]
}

func sameSlice[T any](a, b []T) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

func (q *queue) fileChanges(db database) (map[string]*StoredFile, []string, error) {
	if db.newFile != nil {
		if _, ok := q.catalog.files[db.newFile.ID]; ok {
			return nil, nil, fmt.Errorf("duplicate file ID")
		}
		return map[string]*StoredFile{db.newFile.ID: db.newFile}, nil, nil
	}
	if sameSlice(q.Files, db.Files) {
		return nil, nil, nil
	}
	return rowChanges(q.Files, db.Files, func(f *StoredFile) string { return f.ID }, func(id string) int {
		if i, ok := q.catalog.files[id]; ok {
			return i
		}
		return -1
	}, sameFile)
}

// sameFile compares memory first, as sameJob does.
func sameFile(a, b *StoredFile) bool {
	const size = unsafe.Sizeof(StoredFile{})
	return *(*[size]byte)(unsafe.Pointer(a)) == *(*[size]byte)(unsafe.Pointer(b)) || reflect.DeepEqual(a, b)
}

func (q *queue) jobChanges(db database) (map[string]*Job, []string, error) {
	if sameSlice(q.Jobs, db.Jobs) {
		return nil, nil, nil
	}
	return rowChanges(q.Jobs, db.Jobs, func(j *Job) string { return j.ID }, q.position, sameJob)
}

// outputChanges tells which files of results to write, and takes tasks that
// differ in nothing else out of the changed ones.
func outputChanges(jobs map[string]*Job, before func(string) *Job) map[string]outputsChange {
	out := map[string]outputsChange{}
	for id, j := range jobs {
		if j == nil {
			continue // its files go with it
		}
		var was []OutputFile
		old := before(id)
		if old != nil {
			was = old.Outputs
		}
		if sameSlice(was, j.Outputs) {
			continue
		}
		same := 0
		if len(was) > 0 && len(j.Outputs) >= len(was) && &was[0] == &j.Outputs[0] {
			same = len(was) // one list that has grown
		}
		for same < min(len(was), len(j.Outputs)) && was[same] == j.Outputs[same] {
			same++
		}
		if same == len(was) && same == len(j.Outputs) {
			continue
		}
		out[id] = outputsChange{same, j.Outputs[same:]}
		if old != nil {
			a, b := *old, *j
			a.Outputs, b.Outputs = nil, nil
			if sameJob(&a, &b) {
				delete(jobs, id)
			}
		}
	}
	return out
}

// sameJob compares memory first: most tasks of a new list are plain copies
// of the old ones, and comparing them field by field would take longer than
// writing them. Different memory may still hold equal values.
func sameJob(a, b *Job) bool {
	const size = unsafe.Sizeof(Job{})
	return *(*[size]byte)(unsafe.Pointer(a)) == *(*[size]byte)(unsafe.Pointer(b)) || reflect.DeepEqual(a, b)
}

// rowChanges compares two versions of a table by ID: changed rows, nil for
// deleted ones, and the IDs of added rows in order. Bulk edits keep the
// relative order of existing rows and add new ones, so a deletion doesn't
// rewrite every row that followed it. find gives a position in old or -1.
func rowChanges[T any](old, next []T, id func(*T) string, find func(string) int, same func(a, b *T) bool) (map[string]*T, []string, error) {
	changed := map[string]*T{}
	var added []string
	prev := -1
	for i := range next {
		row := &next[i]
		key := id(row)
		j := find(key)
		if j < 0 {
			if _, dup := changed[key]; dup {
				return nil, nil, fmt.Errorf("duplicate ID %q", key)
			}
			added = append(added, key)
			changed[key] = row
			continue
		}
		if j <= prev {
			return nil, nil, fmt.Errorf("duplicate or reordered ID %q", key)
		}
		for k := prev + 1; k < j; k++ {
			changed[id(&old[k])] = nil
		}
		prev = j
		if !same(row, &old[j]) {
			changed[key] = row
		}
	}
	for k := prev + 1; k < len(old); k++ {
		changed[id(&old[k])] = nil
	}
	return changed, added, nil
}

func applyBlobs(blobs map[string]Blob, writes map[string]*Blob) map[string]Blob {
	if blobs == nil && len(writes) > 0 {
		blobs = map[string]Blob{}
	}
	for d, b := range writes {
		if b == nil {
			delete(blobs, d)
		} else {
			blobs[d] = *b
		}
	}
	return blobs
}

// commit with onlyChunks skips the serialized control plane entirely during
// replica movement. All callers hold q.Lock. Do not publish speculative state.
// slowSave is worth a line in the journal: requests wait for the queue.
const slowSave = 2.0

func (q *queue) save(db database) error { return q.commit(db, false) }
func (q *queue) commit(db database, onlyChunks bool) error {
	e := db.edit
	if e == nil {
		return q.commitAll(db, onlyChunks)
	}
	err := errors.New("a list of tasks was replaced while it changed in place")
	if sameSlice(db.Jobs, q.Jobs) {
		err = q.commitAll(db, onlyChunks)
	}
	if err != nil {
		e.undo(q.Jobs)
		return err
	}
	q.jobs.apply(e, q.Jobs)
	if e.before != nil {
		e.verify(q)
	}
	return nil
}

func (q *queue) commitAll(db database, onlyChunks bool) error {
	start := time.Now()
	if q.catalog == nil {
		q.initStorage()
	}
	files, order, err := q.fileChanges(db)
	if err != nil {
		return err
	}
	if err := q.guardSources(&db, files); err != nil {
		return err
	}
	db.listing = false
	edit := db.edit
	if len(q.Uploads) > 0 && !sameSlice(q.Uploads, db.Uploads) {
		q.abandonParts(q.Uploads, db.Uploads)
	}
	defer func() { q.database.edit = nil }()
	// A wholesale replacement (legacy imports or bulk edits) is uncommon.
	// Normal uploads and repairs supply explicit writes without cloning a map.
	if reflect.ValueOf(db.Blobs).Pointer() != reflect.ValueOf(q.Blobs).Pointer() {
		for d, b := range db.Blobs {
			if _, staged := db.blobWrites[d]; staged {
				continue
			}
			if old, ok := q.Blobs[d]; !ok || !reflect.DeepEqual(old, b) {
				db.stageBlob(d, &b)
			}
		}
		for d := range q.Blobs {
			if _, ok := db.Blobs[d]; !ok {
				db.stageBlob(d, nil)
			}
		}
	}
	writes, added := db.blobWrites, db.newFile
	db.blobWrites, db.newFile = nil, nil
	var data []byte
	if q.pg != nil {
		change := postgresChange{files: files, fileOrder: order, blobs: writes}
		if !onlyChunks {
			if data, err = q.coreOf(db); err != nil {
				return err
			}
			before := func(id string) *Job {
				if i := q.position(id); i >= 0 {
					return &q.Jobs[i]
				}
				return nil
			}
			if db.edit != nil {
				change.jobs = db.edit.changes(db.Jobs)
				before = func(id string) *Job { was := db.edit.was[q.position(id)]; return &was }
			} else if change.jobs, change.jobOrder, err = q.jobChanges(db); err != nil {
				return err
			}
			for id, j := range change.jobs {
				if q.claims != nil {
					if _, held := q.claims[id]; held && (j == nil || j.State != "pending" || j.Attempts != before(id).Attempts) {
						change.release = append(change.release, id)
					}
				}
			}
			change.outputs = outputChanges(change.jobs, before)
			if !sameSlice(data, q.savedCore) && !bytes.Equal(data, q.savedCore) {
				change.core = data
			}
		}
		if err = q.pg.save(change); err != nil {
			return err
		}
		for _, id := range change.release {
			delete(q.claims, id)
		}
		if change.core != nil {
			q.savedCore = change.core
		}
	} else {
		if len(writes) > 0 {
			db.Blobs = applyBlobs(maps.Clone(q.Blobs), writes)
		}
		if added != nil {
			db.Files = append(db.Files, *added)
		}
		if data, err = json.Marshal(db); err != nil {
			return err
		}
		if err = atomicWrite(q.file, data); err != nil {
			return err
		}
	}

	c := q.catalog
	for d, b := range writes {
		c.indexBlob(d, q.Blobs[d], b)
		q.markChunkLocked(d)
	}
	if q.pg != nil {
		db.Blobs = applyBlobs(q.Blobs, writes)
		if added != nil {
			db.Files = append(db.Files, *added)
		}
	}
	tree := q.folderIndex() // of the files before the change
	for id, f := range files {
		if i, ok := c.files[id]; ok {
			tree.remove(&q.Files[i])
			for _, d := range q.Files[i].Chunks {
				q.markChunkLocked(d)
			}
		}
		if f != nil {
			tree.add(f)
			for _, d := range f.Chunks {
				q.markChunkLocked(d)
			}
		}
	}
	if added != nil {
		c.addFile(len(db.Files)-1, *added)
	} else if len(files) > 0 {
		c.indexFiles(db.Files)
	}
	q.database = db
	tree.of = db.Files
	if selfCheck && len(files) > 0 && len(db.Files) < 3000 {
		tree.verify()
	}
	if !onlyChunks {
		if edit == nil { // results do not change what programs are in use
			q.refreshReferencesLocked()
		}
		q.syncTopologyLocked(time.Now())
	}
	q.stats.Saves++
	q.stats.SavedBytes = len(data)
	took := time.Since(start).Seconds()
	q.stats.SaveSeconds += took
	q.stats.SaveMax = max(q.stats.SaveMax, took)
	if took > slowSave {
		log.Printf("saving the state took %.1f s: everything waited, check PostgreSQL and its disk", took)
	}
	if q.changed != nil {
		q.notify()
	}
	return nil
}

// coreOf is the state without the tables. Results come all the time and most
// touch only tasks, while a long history of chains takes a while to write
// down: when a change in place left everything else as it was, the core that
// is already saved will do. Only memory is compared, so anything new in the
// state, even if equal, is written down in full. Tests check every such case.
func (q *queue) coreOf(db database) ([]byte, error) {
	if db.edit != nil && len(q.savedCore) > 0 && sameCore(db, q.database) {
		if selfCheck {
			if b, err := packCore(db); err != nil || !bytes.Equal(b, q.savedCore) {
				panic(fmt.Sprint("the state was changed in place without a save: ", err))
			}
		}
		return q.savedCore, nil
	}
	return packCore(db)
}

func sameCore(a, b database) bool {
	for _, db := range []*database{&a, &b} {
		db.Blobs, db.Files, db.Jobs = nil, nil, nil
		db.edit, db.blobWrites, db.newFile, db.listing = nil, nil, nil, false
	}
	const size = unsafe.Sizeof(database{})
	return *(*[size]byte)(unsafe.Pointer(&a)) == *(*[size]byte)(unsafe.Pointer(&b))
}

func (q *queue) refreshReferencesLocked() {
	prev := q.catalog.extra
	next := q.otherReferences()
	for d, n := range prev {
		if next[d] != n {
			q.markChunkLocked(d)
		}
	}
	for d, n := range next {
		if prev[d] != n {
			q.markChunkLocked(d)
		}
	}
	q.catalog.extra = next
}

func (q *queue) applyInventoryLocked(name string, found, gone []string) error {
	db := q.database
	for _, d := range found {
		if b, ok := q.Blobs[d]; ok && !slices.Contains(b.Holders, name) {
			b.Holders = append(slices.Clone(b.Holders), name)
			db.stageBlob(d, &b)
		}
	}
	for _, d := range gone {
		if b, ok := q.Blobs[d]; ok && slices.Contains(b.Holders, name) {
			b.Holders = slices.DeleteFunc(slices.Clone(b.Holders), func(h string) bool { return h == name })
			db.stageBlob(d, &b)
		}
	}
	if len(db.blobWrites) == 0 {
		return nil
	}
	return q.commit(db, true)
}
