package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestFolderIDStays(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "blobs")
	id := folderID(dir)
	if !storeIDPattern.MatchString(id) || folderID(dir) != id {
		t.Fatal("the number changed", id)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if again := folderID(dir); again == id || again == "" {
		t.Fatal("a new folder has a number of its own", again)
	}
}

// folderDevice starts a device that says which folder it serves.
func (c *awayCluster) folder(name, dir string) (Node, func()) {
	n := pc(name)
	c.dirs[name] = dir
	n.StoreID = folderID(dir)
	return n, c.start(n)
}

// The folder returns under another name: copies move over, what was lost or
// deleted meanwhile is dealt with, and nothing waits for the old name.
func TestFolderUnderNewName(t *testing.T) {
	c := newAway(t)
	dir := t.TempDir()
	_, leave := c.folder("old", dir)
	d := c.upload(1)
	c.q.Lock()
	db := c.q.database
	for _, x := range []string{"missing", "deleted"} {
		db.stageBlob(digest([]byte(x)), &Blob{Size: 1, Holders: []string{"old"}, PerChunk: true, Freed: x == "deleted"})
	}
	db.Files = append(slices.Clone(db.Files), StoredFile{ID: "m", Name: "m", Size: 1, Chunks: []string{digest([]byte("missing"))}, Sizes: []int64{1}, Replicas: 1})
	err := c.q.save(db)
	c.q.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	leave()
	if err := os.WriteFile(filepath.Join(dir, digest([]byte("deleted"))), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.folder("new", dir)
	c.q.repairStorage(time.Now())
	c.q.Lock()
	defer c.q.Unlock()
	if h := c.q.Blobs[d].Holders; !slices.Equal(h, []string{"new"}) {
		t.Fatal("the copy did not move", h)
	}
	if h := c.q.Blobs[digest([]byte("missing"))].Holders; len(h) != 0 {
		t.Fatal("a copy that is not there was taken over", h)
	}
	if _, ok := c.q.Blobs[digest([]byte("deleted"))]; ok || fileExists(filepath.Join(dir, digest([]byte("deleted")))) {
		t.Fatal("deleted data came back")
	}
	if _, ok := c.q.StoreIDs["old"]; ok || c.q.catalog.stored["old"] != 0 || len(c.q.usageView(nil).Away) != 0 {
		t.Fatal("the old name is still waited for", c.q.StoreIDs)
	}
}

// Renamed and restarted at once: the old session has not expired yet.
func TestFolderRenamedAtOnce(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	id := "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	old, next := storageNode("old"), storageNode("new")
	old.StoreID, next.StoreID = id, id
	poll := func(n Node, at time.Time) {
		t.Helper()
		if _, err := q.poll(Poll{Node: n}, at, ""); err != nil {
			t.Fatal(err)
		}
	}
	poll(old, now)
	db := q.database
	db.Files = []StoredFile{{ID: "f", Name: "f", Size: 1, Chunks: []string{"c"}, Sizes: []int64{1}, Replicas: 1}}
	db.stageBlob("c", &Blob{Size: 1, Holders: []string{"old"}, PerChunk: true})
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	poll(next, now.Add(time.Second))
	if q.Blobs["c"].Holders[0] != "old" || q.StoreIDs["new"] != "" {
		t.Fatal("taken from a device that may be alive")
	}
	q.disconnectNodeLocked(old.Session, now.Add(leaseTTL))
	poll(next, now.Add(leaseTTL+time.Second))
	if h := q.Blobs["c"].Holders; !slices.Equal(h, []string{"new"}) || q.StoreIDs["new"] != id {
		t.Fatal(h, q.StoreIDs)
	}
}

// A copied folder: both devices are alive, neither takes the other's records,
// also when one of them goes away later.
func TestCopiedFolder(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	id := "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	a, b := storageNode("a"), storageNode("b")
	a.StoreID, b.StoreID = id, id
	for i := range 12 {
		for _, n := range []Node{a, b} {
			if _, err := q.poll(Poll{Node: n}, now.Add(time.Duration(i)*10*time.Second), ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	if q.StoreIDs["a"] != id || q.StoreIDs["b"] != storeClone+id {
		t.Fatal(q.StoreIDs)
	}
	db := q.database
	db.stageBlob("c", &Blob{Size: 1, Holders: []string{"a", "b"}, PerChunk: true})
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	q.disconnectNodeLocked(a.Session, now)
	q.disconnectNodeLocked(b.Session, now)
	if _, err := q.poll(Poll{Node: b}, now.Add(3*time.Minute), ""); err != nil {
		t.Fatal(err)
	}
	if h := q.Blobs["c"].Holders; len(h) != 2 {
		t.Fatal("the copy on the other device was written off", h)
	}
}

// An agent restarted under another name at once: for half a minute both names
// look connected, on one computer, each with "a copy" in the same folder.
// Neither may be deleted as a spare one.
func TestRenamedAgentKeepsItsOnlyCopy(t *testing.T) {
	for _, numbered := range []bool{true, false} {
		c := newAway(t)
		dir := t.TempDir()
		old := pc("old")
		next := pc("new")
		next.HWIDs = old.HWIDs
		if numbered {
			old.StoreID = folderID(dir)
			next.StoreID = old.StoreID
		}
		c.dirs["old"], c.dirs["new"] = dir, dir
		stop := keepOnline(t, c.url, old) // goes on: Main has not noticed yet
		st := startStorage(c.url, "worker", old, dir)
		waitStores(t, c.q, "old")
		waitFor(t, "inventory", func() bool { c.q.Lock(); defer c.q.Unlock(); return len(c.q.checking) == 0 })
		d := c.upload(1)
		st.stop()
		c.start(next)
		c.q.repairStorage(time.Now())
		c.q.repairStorage(time.Now())
		if !fileExists(filepath.Join(dir, d)) {
			t.Fatal("the only copy was deleted; folder with a number:", numbered)
		}
		close(stop)
		time.Sleep(600 * time.Millisecond)
		c.q.Lock()
		c.q.disconnectNodeLocked(old.Session, time.Now())
		if !slices.Contains(c.q.Blobs[d].Holders, "new") {
			t.Error("the copy is not recorded", c.q.Blobs[d].Holders)
		}
		c.q.Unlock()
	}
}
