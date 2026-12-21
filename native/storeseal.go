package main

// Code of tasks, project archives and build results are encrypted at rest
// like files: each is one chunk with a key of its own, on devices and in
// Main's buffer alike. They keep their identity, the SHA-256 of the plain
// bytes, which agents check after download; Sealed maps it to the stored
// chunk, named by the SHA-256 of its ciphertext. Main decrypts on the way
// to the agent that runs the code.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"sync"
)

// sealMeta tells, next to a chunk in Main's buffer, which code it holds.
type sealMeta struct{ Of, IV string }

// pendingSeal holds code sealed into Main's buffer but not yet registered
// by the repair pass: plain digest -> sealMeta with the chunk name in Of.
var pendingSeal sync.Map

func sealSidecar(path string) string { return path + ".seal" }

// sealBytes encrypts data with a fresh IV and its chunk key.
func (q *queue) sealBytes(data []byte) (name string, ct, iv []byte) {
	iv = make([]byte, 16)
	rand.Read(iv)
	ct = make([]byte, len(data))
	ctrAt(chunkKey(q.chunkMaster, iv), iv, 0).XORKeyStream(ct, data)
	return digest(ct), ct, iv
}

// sealedChunk finds the stored chunk of code d with what decrypts it; ""
// for code kept plain by an earlier version. Called with q locked.
func (q *queue) sealedChunk(d string) (name string, key, iv []byte) {
	if c := q.Sealed[d]; c != "" {
		if b, ok := q.Blobs[c]; ok && b.IV != "" {
			iv, _ = hex.DecodeString(b.IV)
			return c, chunkKey(q.storageKey(), iv), iv
		}
	}
	if v, ok := pendingSeal.Load(d); ok {
		m := v.(sealMeta)
		iv, _ = hex.DecodeString(m.IV)
		name = m.Of
		return name, chunkKey(q.storageKey(), iv), iv
	}
	return "", nil, nil
}

// adoptSealed registers a sealed chunk found in Main's buffer: its IV and
// the code it holds. Called with q locked, db being the copy to save.
func (q *queue) adoptSealed(db *database, name string, b *Blob) {
	raw, err := os.ReadFile(sealSidecar(q.mainBlob(name)))
	if err != nil {
		return
	}
	var m sealMeta
	if json.Unmarshal(raw, &m) != nil || !blobName.MatchString(m.Of) {
		return
	}
	b.IV, b.PerChunk = m.IV, true
	sealed := maps.Clone(db.Sealed) // never write into the live map
	if sealed == nil {
		sealed = map[string]string{}
	}
	sealed[m.Of] = name
	db.Sealed = sealed
	if v, ok := pendingSeal.Load(m.Of); ok && v.(sealMeta).Of == name {
		pendingSeal.Delete(m.Of)
	}
}

// forgetSealed drops mappings to a chunk that was deleted. Called with q
// locked, db being the copy to save.
func forgetSealed(db *database, name string) {
	for k, v := range db.Sealed {
		if v == name {
			db.Sealed = maps.Clone(db.Sealed)
			delete(db.Sealed, k)
			return
		}
	}
}

// resealModules moves code kept plain by earlier versions under keys of
// their own. It returns how many were done.
func (q *queue) resealModules(limit int) int {
	q.Lock()
	var todo []string
	owners := map[string]string{}
	seen := map[string]bool{}
	for d, need := range q.moduleDigests() {
		if q.Sealed[d] != "" || seen[d] {
			continue
		}
		if _, plain := q.Blobs[d]; !plain {
			continue
		}
		seen[d] = true
		owners[d] = need
		todo = append(todo, d)
	}
	q.Unlock()
	slices.Sort(todo)
	done := 0
	for _, d := range todo[:min(limit, len(todo))] {
		rd, _, err := q.openModule(d)
		if err != nil {
			continue
		}
		pd, _, err := q.putBlob(rd, owners[d], 1<<40)
		rd.Close()
		if err != nil || pd != d {
			continue
		}
		q.Lock()
		db := q.database
		db.Blobs = maps.Clone(q.Blobs)
		if b, ok := db.Blobs[d]; ok {
			b.Freed = true
			db.Blobs[d] = b
		}
		q.save(db)
		q.Unlock()
		done++
	}
	if done > 0 {
		q.kickStorage()
	}
	return done
}

// moduleDigests lists code in use with its owner. Called with q locked.
func (q *queue) moduleDigests() map[string]string {
	out := map[string]string{}
	add := func(d, owner string) {
		if d != "" {
			if _, ok := out[d]; !ok || owner != "" {
				out[d] = owner
			}
		}
	}
	for _, j := range q.Jobs {
		add(j.Module, j.Owner)
	}
	for _, s := range q.Services {
		add(s.Module, s.Owner)
	}
	for _, d := range q.Deployments {
		add(d.Code, d.Owner)
		add(d.Artifact, d.Owner)
	}
	for _, a := range q.artifacts {
		add(a.digest, "")
	}
	return out
}
