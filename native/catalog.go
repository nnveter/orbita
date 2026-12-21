package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"time"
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
}

func (q *queue) initStorage() {
	c := &storageCatalog{holders: map[string]*chunkIndex{}, stored: map[string]int{}, legacy: map[string]bool{}}
	q.catalog = c
	c.indexFiles(q.Files)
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
	c.usage[f.Owner] += f.Size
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
	changed := map[string]*StoredFile{}
	var added []string
	// Bulk edits keep the relative order of existing files. Compare by ID
	// so that a deletion doesn't rewrite every row that followed it.
	prev := -1
	for i := range db.Files {
		f := &db.Files[i]
		j, ok := q.catalog.files[f.ID]
		if !ok {
			if _, dup := changed[f.ID]; dup {
				return nil, nil, fmt.Errorf("duplicate file ID")
			}
			added = append(added, f.ID)
			changed[f.ID] = f
			continue
		}
		if j <= prev {
			return nil, nil, fmt.Errorf("duplicate or reordered file ID")
		}
		for k := prev + 1; k < j; k++ {
			changed[q.Files[k].ID] = nil
		}
		prev = j
		if !reflect.DeepEqual(f, &q.Files[j]) {
			changed[f.ID] = f
		}
	}
	for k := prev + 1; k < len(q.Files); k++ {
		changed[q.Files[k].ID] = nil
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
func (q *queue) save(db database) error { return q.commit(db, false) }
func (q *queue) commit(db database, onlyChunks bool) error {
	start := time.Now()
	if q.catalog == nil {
		q.initStorage()
	}
	files, order, err := q.fileChanges(db)
	if err != nil {
		return err
	}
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
		if !onlyChunks {
			core := db
			core.Blobs, core.Files = nil, nil
			if data, err = json.Marshal(core); err != nil {
				return err
			}
		}
		if err = q.pg.save(data, files, writes, order...); err != nil {
			return err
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
	for id, f := range files {
		if i, ok := c.files[id]; ok {
			for _, d := range q.Files[i].Chunks {
				q.markChunkLocked(d)
			}
		}
		if f != nil {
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
	if !onlyChunks {
		q.refreshReferencesLocked()
		q.syncTopologyLocked(time.Now())
	}
	q.stats.Saves++
	q.stats.SavedBytes = len(data)
	q.stats.SaveSeconds += time.Since(start).Seconds()
	if q.changed != nil {
		q.notify()
	}
	return nil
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
