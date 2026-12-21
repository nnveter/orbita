package main

// Every chunk of a stored file is encrypted with its own key. The key of a
// chunk is HMAC-SHA256(storage key, "orbita chunk key" + IV) with the
// chunk's random IV: a task gets the key of its chunk only, and that key
// opens no other chunk and does not reveal the storage key. Chunks written
// before this scheme (plain, or encrypted with the storage key itself) are
// re-encrypted in the background; until then Main decrypts them for tasks.

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"
)

// chunkKey derives the key of the chunk with the given IV.
func chunkKey(storageKey, iv []byte) []byte {
	m := hmac.New(sha256.New, storageKey)
	m.Write([]byte("orbita chunk key\x00"))
	m.Write(iv)
	return m.Sum(nil)
}

// blobCipher returns the key and IV that decrypt a chunk; nil for a plain
// chunk. Called with q locked.
func (q *queue) blobCipher(digest string) (key, iv []byte) {
	b, ok := q.Blobs[digest]
	if !ok || b.IV == "" {
		return nil, nil
	}
	iv, _ = hex.DecodeString(b.IV)
	if b.PerChunk {
		return chunkKey(q.storageKey(), iv), iv
	}
	return q.storageKey(), iv
}

// partCipher sets what a task part needs to read its chunk: the key of that
// chunk alone, or, for a chunk of the older scheme, reading through Main.
// Called with q locked.
func (q *queue) partCipher(part *Task, digest string) {
	part.BlobKey, part.BlobIV, part.BlobRelay = "", "", false
	b := q.Blobs[digest]
	switch {
	case b.IV == "":
	case b.PerChunk:
		key, _ := q.blobCipher(digest)
		part.BlobKey, part.BlobIV = hex.EncodeToString(key), b.IV
	default:
		part.BlobRelay = true
	}
}

// relayPlain reports whether Main decrypts a chunk it relays to a task.
// Called with q locked.
func (q *queue) relayPlain(digest string) bool {
	b := q.Blobs[digest]
	return b.IV != "" && !b.PerChunk
}

// fileChunks lists chunks of files, versions, the trash and uploads in
// progress with what they need; code and builds are not files. Called
// with q locked.
func (q *queue) fileChunks() map[string]blobNeed {
	out := map[string]blobNeed{}
	add := func(c string, replicas int, owner string) {
		n := out[c]
		n.replicas = max(n.replicas, replicas)
		if owner != "" {
			n.owner = owner
		}
		out[c] = n
	}
	for _, f := range q.Files {
		for _, c := range f.Chunks {
			add(c, f.Replicas, f.Owner)
		}
	}
	for _, s := range q.Uploads {
		for _, c := range s.Chunks {
			add(c, s.Replicas, s.Owner)
		}
	}
	for _, u := range q.S3Uploads {
		for _, p := range u.Parts {
			for _, c := range p.Chunks {
				add(c, 1, u.Owner)
			}
		}
	}
	return out
}

// resealSome re-encrypts up to limit chunks of the older schemes with keys
// of their own. It returns how many were done.
func (q *queue) resealSome(limit int) int {
	q.Lock()
	busy := map[string]bool{}
	for id := range q.leases {
		if j, ok := q.find(id); ok && j.Blob != "" {
			busy[j.Blob] = true
		}
	}
	need := q.fileChunks()
	var todo []string
	for _, d := range slices.Sorted(maps.Keys(need)) {
		b, ok := q.Blobs[d]
		if ok && !b.PerChunk && b.Size > 0 && !busy[d] && q.uploading[d] == 0 {
			todo = append(todo, d)
			if len(todo) >= limit {
				break
			}
		}
	}
	q.Unlock()
	done := 0
	for _, d := range todo {
		if err := q.reseal(d, need[d]); err != nil {
			log.Printf("storage: re-encrypting %s…: %v", d[:12], err)
			continue
		}
		done++
	}
	if done > 0 {
		q.kickStorage()
	}
	return done
}

// reseal writes a chunk again under a key of its own and points files,
// uploads and waiting task parts at the new copy; the old chunk is freed.
func (q *queue) reseal(old string, need blobNeed) error {
	q.Lock()
	b := q.Blobs[old]
	q.Unlock()
	rd, _, err := q.openBlob(old, "", 0, 0)
	if err != nil {
		return err
	}
	q.Lock()
	key, iv := q.blobCipher(old)
	q.Unlock()
	var src io.ReadCloser = rd
	if key != nil {
		src = &cryptReader{rd, ctrAt(key, iv, 0)}
	}
	// One chunk in, one chunk out: the chunk size is past the end.
	f := StoredFile{Owner: need.owner, Replicas: max(1, need.replicas)}
	out, err := q.uploadWith(context.Background(), src, f, b.Size+1, 1<<62, func(StoredFile) error { return nil })
	src.Close()
	if err != nil {
		return err
	}
	if len(out.Chunks) != 1 || out.Sizes[0] != b.Size {
		return bad("размер куска изменился")
	}
	nd := out.Chunks[0]
	q.Lock()
	defer q.Unlock()
	for id := range q.leases {
		if j, ok := q.find(id); ok && j.Blob == old {
			return bad("кусок читает задача; повторю позже")
		}
	}
	swap := func(chunks []string) ([]string, bool) {
		if !slices.Contains(chunks, old) {
			return chunks, false
		}
		c := slices.Clone(chunks)
		for i := range c {
			if c[i] == old {
				c[i] = nd
			}
		}
		return c, true
	}
	db := q.database
	db.Files = slices.Clone(q.Files)
	for i := range db.Files {
		if c, ok := swap(db.Files[i].Chunks); ok {
			db.Files[i].Chunks = c
			db.Files[i].Encrypted = q.allSealed(c, nd)
		}
	}
	db.Uploads = slices.Clone(q.Uploads)
	for i := range db.Uploads {
		db.Uploads[i].Chunks, _ = swap(db.Uploads[i].Chunks)
	}
	db.S3Uploads = slices.Clone(q.S3Uploads)
	for i := range db.S3Uploads {
		parts := slices.Clone(db.S3Uploads[i].Parts)
		for k := range parts {
			parts[k].Chunks, _ = swap(parts[k].Chunks)
		}
		db.S3Uploads[i].Parts = parts
	}
	db.Jobs = slices.Clone(q.Jobs)
	for i := range db.Jobs {
		if db.Jobs[i].Blob == old && db.Jobs[i].State == "pending" {
			db.Jobs[i].Blob = nd
			q.partCipher(&db.Jobs[i].Task, nd)
		}
	}
	db.Blobs = maps.Clone(q.Blobs)
	if ob, ok := db.Blobs[old]; ok {
		ob.Freed = true
		db.Blobs[old] = ob
	}
	return q.save(db)
}

// allSealed reports whether every chunk has a key of its own; fresh is
// the chunk just written. Called with q locked.
func (q *queue) allSealed(chunks []string, fresh string) bool {
	for _, c := range chunks {
		if c != fresh && !q.Blobs[c].PerChunk {
			return false
		}
	}
	return true
}

/* Keys for chunks that agents write themselves (import from a URL) */

var issuedIVs sync.Map // IV hex -> job ID

// issueChunkKey gives an agent fetching a file the key for one new chunk.
func (q *queue) issueChunkKey(w http.ResponseWriter, r *http.Request, key string) {
	session := r.Header.Get("X-Orbita-Session")
	q.Lock()
	j, ok := q.find(r.URL.Query().Get("job"))
	p := q.nodes[session]
	if !ok || j.Kind != "fetch" || j.State != "pending" || q.leases[j.ID].Owner != session || p.Key != key {
		q.Unlock()
		http.Error(w, "Нет такой задачи", http.StatusForbidden)
		return
	}
	iv := make([]byte, 16)
	rand.Read(iv)
	k := chunkKey(q.storageKey(), iv)
	q.Unlock()
	issuedIVs.Store(hex.EncodeToString(iv), j.ID)
	time.AfterFunc(48*time.Hour, func() { issuedIVs.Delete(hex.EncodeToString(iv)) })
	writeReply(w, map[string]string{"IV": hex.EncodeToString(iv), "Key": hex.EncodeToString(k)}, nil)
}

// fetchChunkKey asks Main for the key of the next chunk of an import.
func fetchChunkKey(ctx context.Context, base, key string, node Node, j Job) (k, iv []byte, err error) {
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/storage/chunk-key?job="+j.ID, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("X-Orbita-Name", node.Name)
	req.Header.Set("X-Orbita-Session", node.Session)
	resp, err := streamClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return nil, nil, bad("ключ куска не выдан: " + string(msg))
	}
	var out struct{ IV, Key string }
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, nil, err
	}
	k, _ = hex.DecodeString(out.Key)
	iv, _ = hex.DecodeString(out.IV)
	if len(k) != 32 || len(iv) != 16 {
		return nil, nil, bad("некорректный ключ куска")
	}
	return k, iv, nil
}
