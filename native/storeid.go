package main

// Copies belong to a folder, not to the name of the agent that serves it. The
// folder carries a random number of its own; when it comes back under another
// name (a new key, a renamed or moved device), the records of its copies move
// to that name instead of waiting for the old one for ever. Names stay what
// keys and settings go by. Agents without the number work as before.

import (
	"crypto/rand"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	storeIDFile = ".store-id"
	// storeClone marks a number of which another device is the bearer: the
	// folder was copied, or two agents share it.
	storeClone = "copy:"
)

var storeIDPattern = regexp.MustCompile(`^[A-Z2-7]{26}$`)

// folderID reads the number of a folder with chunks, giving it one if needed;
// "" when it cannot be kept.
func folderID(dir string) string {
	file := filepath.Join(dir, storeIDFile)
	if b, err := os.ReadFile(file); err == nil {
		if id := strings.TrimSpace(string(b)); storeIDPattern.MatchString(id) {
			return id
		}
	} else if !os.IsNotExist(err) {
		return "" // there is one, but not for now: do not replace it
	}
	os.MkdirAll(dir, 0o700)
	id := rand.Text()
	if err := atomicWrite(file, []byte(id+"\n")); err != nil {
		log.Printf("storage: the folder gets no number: %v", err)
		return ""
	}
	return id
}

// adoptStore notes which folder a device serves and takes over the copies
// recorded under the name it had before. Called with q locked, on every poll:
// a device renamed a moment ago waits until its old session has expired.
func (q *queue) adoptStore(session string, now time.Time) {
	p := q.nodes[session]
	id, name := p.StoreID, p.Name
	if !p.Storage || !storeIDPattern.MatchString(id) || q.StoreIDs[name] == id || q.StoreIDs[name] == storeClone+id {
		delete(q.storeClash, name)
		return
	}
	set := func(value string, olds []string) bool {
		db := q.database
		db.StoreIDs = maps.Clone(q.StoreIDs)
		if db.StoreIDs == nil {
			db.StoreIDs = map[string]string{}
		}
		db.StoreIDs[name] = value
		// Until its first inventory the device is taken to have everything the
		// folder had; the inventory then strikes out what is missing. After it
		// the records are right already, and the old ones only go.
		take := q.stores[session] == nil
		n := 0
		for _, old := range olds {
			delete(db.StoreIDs, old)
			x := q.catalog.holders[old]
			if x == nil {
				continue
			}
			for d := range x.pos {
				b := db.pendingBlob(d)
				b.Holders = slices.DeleteFunc(slices.Clone(b.Holders), func(h string) bool { return h == old })
				if take && !slices.Contains(b.Holders, name) {
					b.Holders = append(b.Holders, name)
				}
				db.stageBlob(d, &b)
				n++
			}
		}
		if err := q.save(db); err != nil {
			log.Printf("storage: folder of %s: %v", name, err)
			return false
		}
		for _, old := range olds {
			delete(q.repair.grace, old)
			delete(q.unknown, old)
			log.Printf("storage: %s serves the folder of %s now, %d chunks", name, old, n)
		}
		q.holderChangedLocked(name)
		return true
	}
	for s, o := range q.nodes {
		if s == session || o.StoreID != id || !o.Storage {
			continue
		}
		// Either the same agent under its old name, about to expire, or a
		// second device with the same folder.
		first, ok := q.storeClash[name]
		if !ok {
			if q.storeClash == nil {
				q.storeClash = map[string]time.Time{}
			}
			q.storeClash[name] = now
		} else if now.Sub(first) > 2*leaseTTL {
			log.Printf("storage: %s and %s have the same folder number; their copies are counted apart", name, o.Name)
			set(storeClone+id, nil)
		}
		return
	}
	if q.stores[session] != nil && q.checking[session] {
		return // the inventory under way decides what is there
	}
	var olds []string
	for old, v := range q.StoreIDs {
		if v == id && old != name {
			olds = append(olds, old)
		}
	}
	if set(id, olds) {
		delete(q.storeClash, name)
	}
}
