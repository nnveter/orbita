package main

import (
	"bytes"
	"errors"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// awayCluster is Main with devices that can go away and return.
type awayCluster struct {
	t    *testing.T
	q    *queue
	url  string
	dirs map[string]string
}

func newAway(t *testing.T) *awayCluster {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	t.Cleanup(s.Close)
	return &awayCluster{t, q, s.URL, map[string]string{}}
}

func (c *awayCluster) start(n Node) (leave func()) {
	if c.dirs[n.Name] == "" {
		c.dirs[n.Name] = c.t.TempDir()
	}
	stop := keepOnline(c.t, c.url, n)
	st := startStorage(c.url, "worker", n, c.dirs[n.Name])
	waitStores(c.t, c.q, n.Name)
	waitFor(c.t, "inventory of "+n.Name, func() bool { c.q.Lock(); defer c.q.Unlock(); return !c.q.checking[n.Session] })
	gone := false
	leave = func() {
		if gone {
			return
		}
		gone = true
		close(stop)
		st.stop()
		time.Sleep(600 * time.Millisecond) // the last poll
		c.q.Lock()
		c.q.disconnectNodeLocked(n.Session, time.Now())
		c.q.Unlock()
	}
	c.t.Cleanup(leave)
	return leave
}

func (c *awayCluster) upload(replicas int) string {
	f, err := c.q.upload(c.t.Context(), strings.NewReader("line\n"), StoredFile{ID: "f", Name: "f", Replicas: replicas}, 1<<20, 1<<20)
	if err != nil {
		c.t.Fatal(err)
	}
	return f.Chunks[0]
}

func (c *awayCluster) holders(d string) []string {
	c.q.Lock()
	defer c.q.Unlock()
	return slices.Sorted(slices.Values(c.q.Blobs[d].Holders))
}

func pc(name string) Node {
	n := storageNode(name)
	n.HWIDs = []string{"pc-" + name}
	return n
}

// A file deleted for good while a device with its copy is away: the copy is
// remembered, and goes when the device returns.
func TestDeleteWhileDeviceAway(t *testing.T) {
	c := newAway(t)
	c.start(pc("a"))
	leave := c.start(pc("b"))
	d := c.upload(2)
	if h := c.holders(d); !slices.Equal(h, []string{"a", "b"}) {
		t.Fatal(h)
	}
	leave()
	c.q.Lock()
	db := c.q.database
	c.q.purgeFiles(&db, func(f StoredFile) bool { return true })
	err := c.q.save(db)
	c.q.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	c.q.repairStorage(time.Now())
	if fileExists(filepath.Join(c.dirs["a"], d)) || !slices.Equal(c.holders(d), []string{"b"}) {
		t.Fatal("the reachable copy must go, the other be remembered", c.holders(d))
	}
	// Long after the grace period it neither returns to other devices nor
	// is tried in vain again and again.
	c.q.repairStorage(time.Now().Add(time.Hour))
	c.q.Lock()
	tries := len(c.q.repair.blocked.pos)
	c.q.Unlock()
	if tries != 0 || fileExists(filepath.Join(c.dirs["a"], d)) || !fileExists(filepath.Join(c.dirs["b"], d)) {
		t.Fatal("wrong state while away", tries)
	}
	c.start(pc("b"))
	c.q.repairStorage(time.Now())
	c.q.Lock()
	defer c.q.Unlock()
	if _, ok := c.q.Blobs[d]; ok || fileExists(filepath.Join(c.dirs["b"], d)) || len(c.q.unknown) != 0 {
		t.Fatal("the copy on the returned device was not deleted")
	}
}

// An inventory listed before a deletion does not turn the chunk into waste.
func TestForgottenChunkIsNotUnknown(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	q.repair.forgotten = map[string]time.Time{"gone": now}
	q.noteUnknown("a", map[string]int64{"gone": 1, "other": 1}, now)
	if len(q.unknown["a"]) != 1 || q.unknown["a"]["other"].size != 1 {
		t.Fatal(q.unknown)
	}
}

func TestDeleteReportsFailure(t *testing.T) {
	s := storer{dir: t.TempDir()}
	d := digest([]byte("x"))
	var out bytes.Buffer
	if s.serve("DEL "+d, nil, &out); out.String() != "OK\n" {
		t.Fatal("a missing copy is deleted already", out.String())
	}
	// A folder with contents stands in for a file the system won't delete.
	if err := os.MkdirAll(filepath.Join(s.dir, d, "in"), 0o700); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if s.serve("DEL "+d, nil, &out); !strings.HasPrefix(out.String(), "ERR ") {
		t.Fatal("a failed deletion was confirmed", out.String())
	}
}

// The emptiest device cannot write: the copy goes to the next one.
func TestCopyPassesBrokenDevice(t *testing.T) {
	c := newAway(t)
	c.start(pc("a"))
	d := c.upload(2)
	broken := pc("broken")
	broken.DiskMiB, broken.FreeDiskMiB = 90000, 90000
	c.start(broken)
	c.start(pc("c"))
	if err := os.RemoveAll(c.dirs["broken"]); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.dirs["broken"], nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c.q.repairStorage(time.Now())
	if h := c.holders(d); !slices.Equal(h, []string{"a", "c"}) {
		t.Fatal("a broken device held up the copy", h)
	}
}

// The agent of a computer was installed anew under another name. Its old name
// is gone for good and must not keep the computer from taking copies.
func TestComputerReturnsUnderNewName(t *testing.T) {
	c := newAway(t)
	c.start(pc("a"))
	leave := c.start(pc("old"))
	d := c.upload(2)
	leave()
	renamed := pc("new")
	renamed.HWIDs = []string{"pc-old"}
	c.start(renamed)
	later := time.Now().Add(disconnectGrace + time.Minute)
	c.q.Lock()
	c.q.repair.grace["old"] = time.Now().Add(-time.Second) // it has been away long enough
	c.q.Unlock()
	c.q.repairStorage(later)
	if h := c.holders(d); !slices.Contains(h, "new") {
		t.Fatal("the computer takes no copies", h)
	}
}

// A restart measures the free space next to the chunks already kept: they
// must not be taken off the offer, Main counts them itself.
func TestDiskOfferAfterRestart(t *testing.T) {
	const total = 1000 << 10
	all := &amount{max: true}
	first := diskOffer(all, 500<<10, 0, total)
	if again := diskOffer(all, 200<<10, 300<<10, total); first != 480<<10 || again != first {
		t.Fatal("the offer shrank by the chunks kept", first, again)
	}
	if n := diskOffer(all, total, 0, total); n != total-20<<10 {
		t.Fatal("reserve", n)
	}
	if n := diskOffer(&amount{v: 5000}, 200<<10, 0, total); n != 5000 {
		t.Fatal("a fixed offer", n)
	}
	old := workRoot
	workRoot = t.TempDir()
	defer func() { workRoot = old }()
	if err := os.WriteFile(filepath.Join(workDir("blobs"), digest(nil)), make([]byte, 3<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := heldMiB(); n != 3 {
		t.Fatal("held", n)
	}
}

type brokenListener struct{ net.Listener }

func (brokenListener) Accept() (net.Conn, error) { return nil, errors.New("network is down") }

// The panel shows what the exchange does, not what was asked for.
func TestExchangeShowsRealState(t *testing.T) {
	old := workRoot
	workRoot = t.TempDir()
	defer func() { workRoot = old }()
	st := startStorage("http://127.0.0.1:1", "k", node("pc", 1), t.TempDir())
	defer st.stop()
	a := &agent{node: node("pc", 1), storer: st, mesh: &meshWorker{}}
	a.applyPeer("on")
	first := st.peer.Load()
	if first == nil || a.node.NoPeer != "" {
		t.Fatal("not on", a.node.NoPeer)
	}
	// A listener that broke is opened anew.
	first.Close()
	waitFor(t, "listener to stop", first.dead.Load)
	if a.applyPeer("on"); st.peer.Load() == first || st.peer.Load() == nil || a.node.PeerPin == first.pin {
		t.Fatal("a dead listener is still reported")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &peerListener{Listener: brokenListener{ln}, meshQ: &connQueue{addr: ln.Addr(), conns: make(chan net.Conn), done: make(chan struct{})}}
	go p.accept()
	waitFor(t, "broken listener to give up", p.dead.Load)

	q, _ := newQueue(t)
	q.Agents = map[string]AgentSettings{"pc": {Peer: "on"}}
	n := a.node
	if _, err := q.poll(Poll{Node: n}, time.Now(), ""); err != nil {
		t.Fatal(err)
	}
	if q.peerOff(n) != "" {
		t.Fatal(q.peerOff(n))
	}
	// The owner of the device forbids it.
	q.peerLinks = map[string]peerLink{"pc": {Tried: 1, OK: 1}}
	a.peerLaunch.denied = true
	a.applyPeer("on")
	if _, err := q.poll(Poll{Node: a.node}, time.Now(), ""); err != nil {
		t.Fatal(err)
	}
	if a.node.Peer || !strings.Contains(q.peerOff(a.node), "-peer=false") {
		t.Fatal("no reason", q.peerOff(a.node))
	}
	if _, ok := q.peerLinks["pc"]; ok {
		t.Fatal("the old check of the port is still shown")
	}
	// Off in the cluster wins over the device's own setting.
	q.Settings.Peer = "off"
	if q.peerMode("pc") != "off" || q.peerOff(n) == "" {
		t.Fatal("the cluster's switch")
	}
}
