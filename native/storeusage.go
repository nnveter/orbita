package main

// What fills the storage, including everything the file list does not show:
// earlier versions, unfinished uploads, code and results of tasks and
// projects, and chunks on devices that Main knows nothing about (left by an
// interrupted import or an earlier Main).

import (
	"errors"
	"log"
	"slices"
	"sort"
	"time"
)

// unknownAge protects a chunk written a moment ago: it reaches the disk of a
// device before Main records it.
const unknownAge = 10 * time.Minute

type unknownChunk struct {
	size  int64
	first time.Time
}

type usageItem struct {
	ID, Name, Owner, Kind string `json:",omitempty"`
	Size                  int64
	Time                  int64 `json:",omitempty"`
	// Lost: a version whose file is gone, so the file list has no way to it.
	Lost bool `json:",omitempty"`
	// Code: the chunk, everything that refers to it, and why it may not go.
	Digest string    `json:",omitempty"`
	Uses   []codeUse `json:",omitempty"`
	Keep   string    `json:",omitempty"`
}

// usageGroup is one reason data is kept: Size counts contents once, Stored
// all their copies on devices.
type usageGroup struct {
	Count        int
	Size, Stored int64
	Items        []usageItem `json:",omitempty"`
	// Free of them nothing needs any more.
	Free     int   `json:",omitempty"`
	FreeSize int64 `json:",omitempty"`
}

type unknownView struct {
	Device string
	Count  int
	Size   int64
	Online bool
}

type storageUsageView struct {
	Files, Versions, Trash, Uploads, Code, Loose usageGroup
	Unknown                                      []unknownView
	// Away are devices out of reach with copies of deleted data.
	Away []unknownView
}

const usageItems = 200

// noteUnknown remembers chunks a complete inventory found and Main does not
// know, keeping when each was first seen.
func (q *queue) noteUnknown(name string, found map[string]int64, now time.Time) {
	q.Lock()
	defer q.Unlock()
	old := q.unknown[name]
	next := map[string]unknownChunk{}
	for d, size := range found {
		if _, known := q.Blobs[d]; known || q.uploading[d] > 0 {
			continue
		}
		if _, just := q.repair.forgotten[d]; just {
			continue // deleted while the device was listing its files
		}
		c := unknownChunk{size, now}
		if o, ok := old[d]; ok {
			c.first = o.first
		}
		next[d] = c
	}
	if q.unknown == nil {
		q.unknown = map[string]map[string]unknownChunk{}
	}
	if q.unknown[name] = next; len(next) == 0 {
		delete(q.unknown, name)
	}
	if q.surveyed == nil {
		q.surveyed = map[string]time.Time{}
	}
	q.surveyed[name] = now
}

// survey compares a connected device with the catalogue again.
func (q *queue) survey(name string) error {
	q.Lock()
	var s inventorySession
	for session, p := range q.nodes {
		if p.Name == name && p.Storage {
			s = inventorySession{session, name, q.storePool(session)}
		}
	}
	busy := q.checking[s.session]
	q.Unlock()
	if s.pool == nil {
		return bad("Устройство не в сети")
	}
	if busy {
		return nil // the first inventory after connecting is still running
	}
	c, err := q.storeConn(s.session, 5*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	return q.checkInventory(s, c)
}

// dropUnknown deletes chunks without an owner from a device. Only chunks two
// inventories saw at least unknownAge apart go, and none while the device
// imports a file: its chunks are recorded at the end.
func (q *queue) dropUnknown(name string, now time.Time) (int, int64, error) {
	if err := q.survey(name); err != nil {
		return 0, 0, err
	}
	q.Lock()
	for id, l := range q.leases {
		if j, ok := q.find(id); ok && j.Kind == "fetch" && q.nodes[l.Owner].Name == name {
			q.Unlock()
			return 0, 0, bad("Устройство загружает файл по ссылке; повторите после завершения")
		}
	}
	var list []string
	for d, c := range q.unknown[name] {
		if now.Sub(c.first) >= unknownAge {
			list = append(list, d)
		}
	}
	q.Unlock()
	n, size := 0, int64(0)
	for _, d := range list {
		q.Lock()
		c := q.unknown[name][d]
		_, known := q.Blobs[d]
		busy := q.uploading[d] > 0
		q.Unlock()
		if known || busy {
			continue
		}
		if err := q.deleteOn(name, d); err != nil {
			return n, size, err
		}
		n++
		size += c.size
		q.Lock()
		delete(q.unknown[name], d)
		q.Unlock()
	}
	if n > 0 {
		log.Printf("storage: %d chunks without an owner (%d MiB) removed from %s", n, size>>20, name)
	}
	return n, size, nil
}

// surveyDevices runs every minute: devices being cleared lose chunks without
// an owner too, so the disk really becomes empty; the others are compared
// with the catalogue every six hours.
func (q *queue) surveyDevices(now time.Time) {
	type task struct {
		name  string
		drain bool
	}
	var todo []task
	q.Lock()
	for name, v := range q.repair.devices {
		if !v.online || v.session == "" || q.checking[v.session] {
			continue
		}
		since := now.Sub(q.surveyed[name])
		if v.drain && (since > unknownAge || len(q.unknown[name]) > 0 && since > time.Minute) || since > 6*time.Hour {
			todo = append(todo, task{name, v.drain})
		}
	}
	q.Unlock()
	for _, t := range todo {
		var err error
		if t.drain {
			_, _, err = q.dropUnknown(t.name, now)
		} else {
			err = q.survey(t.name)
		}
		var refused bad
		if err != nil && !errors.As(err, &refused) {
			log.Printf("storage: survey of %s: %v", t.name, err)
		}
	}
}

func (q *queue) unknownSize(name string) (n int, size int64) {
	for _, c := range q.unknown[name] {
		n++
		size += c.size
	}
	return
}

// drainBlocked tells that a device being cleared holds data no other device
// can take. Called with q locked.
func (q *queue) drainBlocked(name string) bool {
	if !q.Agents[name].Drain || q.catalog.stored[name] == 0 {
		return false
	}
	own := q.repair.devices[name].machine
	for m := range q.repair.targets[0] {
		if m != own {
			return false
		}
	}
	return true
}

// usageView sums what the storage keeps. Each chunk counts once, for the
// first reason in the order: files, versions, trash, uploads, code. viewer
// nil is the administrator. Called with q locked.
func (q *queue) usageView(viewer *string) storageUsageView {
	var v storageUsageView
	seen := map[string]bool{}
	add := func(g *usageGroup, d string) {
		if b, ok := q.Blobs[d]; ok && !seen[d] {
			seen[d] = true
			g.Stored += b.Size * int64(len(b.Holders))
		}
	}
	mine := func(owner string) bool { return viewer == nil || owner == *viewer }
	exists := map[filePath]bool{}
	for _, f := range q.Files {
		if f.Superseded == 0 {
			exists[filePath{f.Owner, f.Name}] = true
		}
	}
	for pass, g := range []*usageGroup{&v.Files, &v.Versions, &v.Trash} {
		for _, f := range q.Files {
			kind := 0
			if f.Superseded > 0 {
				kind = 1
			} else if f.Deleted > 0 {
				kind = 2
			}
			if kind != pass || !mine(f.Owner) || f.Remote != nil {
				continue
			}
			g.Count++
			g.Size += f.Size
			for _, c := range f.Chunks {
				add(g, c)
			}
			if pass == 1 {
				g.Items = append(g.Items, usageItem{ID: f.ID, Name: f.Name, Owner: q.ownerLabel(f.Owner), Size: f.Size, Time: f.Superseded, Lost: !exists[filePath{f.Owner, f.Name}]})
			}
		}
	}
	for _, u := range q.Uploads {
		if !mine(u.Owner) {
			continue
		}
		v.Uploads.Count++
		v.Uploads.Size += u.committed()
		for _, c := range u.Chunks {
			add(&v.Uploads, c)
		}
		v.Uploads.Items = append(v.Uploads.Items, usageItem{ID: u.ID, Name: u.Name, Owner: q.ownerLabel(u.Owner), Kind: "session", Size: u.committed(), Time: u.Created})
	}
	for _, u := range q.S3Uploads {
		if !mine(u.Owner) {
			continue
		}
		size := int64(0)
		for _, p := range u.Parts {
			for _, c := range p.Chunks {
				size += q.Blobs[c].Size
				add(&v.Uploads, c)
			}
		}
		v.Uploads.Count++
		v.Uploads.Size += size
		v.Uploads.Items = append(v.Uploads.Items, usageItem{ID: u.ID, Name: u.Name, Owner: q.ownerLabel(u.Owner), Kind: "s3", Size: size, Time: u.Created})
	}
	// Programs, sources and builds (storecode.go).
	for d, uses := range q.codeUses() {
		b, ok := q.Blobs[d]
		first := slices.IndexFunc(uses, func(u codeUse) bool { return mine(u.owner) })
		if !ok || seen[d] || first < 0 {
			continue
		}
		x := usageItem{Name: uses[first].Name, Owner: q.ownerLabel(uses[first].owner), Kind: uses[first].Kind, ID: uses[first].ID, Digest: d, Size: b.Size, Keep: keptBy(uses)}
		for _, u := range uses {
			if !mine(u.owner) {
				x.Keep = "используется другим пользователем"
				continue
			}
			x.Time = max(x.Time, u.time)
			if len(x.Uses) < 20 && !slices.ContainsFunc(x.Uses, func(o codeUse) bool { return o.Kind == u.Kind && o.ID == u.ID }) {
				x.Uses = append(x.Uses, u)
			}
		}
		if x.Keep == "" {
			v.Code.Free++
			v.Code.FreeSize += b.Size
		}
		v.Code.Count++
		v.Code.Size += b.Size
		add(&v.Code, d)
		v.Code.Items = append(v.Code.Items, x)
	}
	if viewer == nil {
		away := map[string]unknownView{}
		for d, b := range q.Blobs {
			if !seen[d] {
				v.Loose.Count++
				v.Loose.Size += b.Size
				add(&v.Loose, d)
				for _, h := range b.Holders {
					if h != mainHolder && !q.repair.devices[h].online {
						w := away[h]
						away[h] = unknownView{Device: h, Count: w.Count + 1, Size: w.Size + b.Size}
					}
				}
			}
		}
		for _, w := range away {
			v.Away = append(v.Away, w)
		}
		sort.Slice(v.Away, func(i, j int) bool { return v.Away[i].Device < v.Away[j].Device })
		for name := range q.unknown {
			n, size := q.unknownSize(name)
			v.Unknown = append(v.Unknown, unknownView{Device: name, Count: n, Size: size, Online: q.repair.devices[name].online})
		}
		sort.Slice(v.Unknown, func(i, j int) bool { return v.Unknown[i].Size > v.Unknown[j].Size })
	}
	for _, g := range []*usageGroup{&v.Versions, &v.Uploads, &v.Code} {
		sort.SliceStable(g.Items, func(i, j int) bool {
			if g.Items[i].Lost != g.Items[j].Lost {
				return g.Items[i].Lost
			}
			return g.Items[i].Size > g.Items[j].Size
		})
		g.Items = g.Items[:min(usageItems, len(g.Items))]
	}
	return v
}

func (q *queue) ownerLabel(id string) string {
	if id == "" {
		return ""
	}
	return q.tenantName0(id)
}

// dropUploads forgets unfinished uploads; their chunks are freed. Called
// with q locked.
func (q *queue) dropUploads(ids []string, owner *string) error {
	gone := func(id, who string) bool {
		return (owner == nil || who == *owner) && slices.Contains(ids, id)
	}
	db := q.database
	db.Uploads = slices.DeleteFunc(slices.Clone(q.Uploads), func(u UploadSession) bool { return gone(u.ID, u.Owner) })
	db.S3Uploads = slices.DeleteFunc(slices.Clone(q.S3Uploads), func(u S3Upload) bool { return gone(u.ID, u.Owner) })
	return q.save(db)
}
