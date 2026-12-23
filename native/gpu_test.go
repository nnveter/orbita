package main

import (
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestParseGPU(t *testing.T) {
	n, total, used, err := parseGPU("NVIDIA GeForce RTX 4070, 12282, 1024\n")
	if err != nil || n != "NVIDIA GeForce RTX 4070" || total != 12282 || used != 1024 {
		t.Fatal(n, total, used, err)
	}
	if n, total, _, err = parseGPU("Tesla, [N/A], [N/A]"); err != nil || n != "Tesla" || total != 0 {
		t.Fatal(n, total, err)
	}
}

// Tasks that name their video memory share a card; one that does not takes
// it whole.
func TestTasksShareVideoMemory(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	n := Node{Resources: Resources{16, 32768}, Name: "gpu", OS: "linux", Session: "gpu-session-000000", Profiles: []string{"p"}, GPU: "RTX", GPUMiB: 12000, GPUUsedMiB: 1000}
	gpu := func(mib int) Job {
		return add(t, q, Task{Kind: "local", Profile: "p", Resources: Resources{1, 256}, GPU: true, GPUMiB: mib, Timeout: 60})
	}
	a, b, c := gpu(6000), gpu(4000), gpu(4000)
	if got, _ := q.poll(Poll{Node: n}, now, "k"); len(got) != 2 || got[0].ID != a.ID || got[1].ID != b.ID {
		t.Fatal("two tasks fit 12 GB, the third does not:", len(got))
	}
	whole := gpu(0)
	if got, _ := q.poll(Poll{Node: n, Results: map[string]Result{a.ID: {Output: "1"}, b.ID: {Output: "1"}}, Active: nil}, now, "k"); len(got) != 1 || got[0].ID != c.ID {
		t.Fatal("the whole card is not free yet", got)
	}
	if got, _ := q.poll(Poll{Node: n, Results: map[string]Result{c.ID: {Output: "1"}}}, now, "k"); len(got) != 1 || got[0].ID != whole.ID {
		t.Fatal("whole card", got)
	}
	if q.eligible(Job{Task: Task{Kind: "local", Profile: "p", Resources: Resources{1, 128}, GPU: true, GPUMiB: 24000}}, n) {
		t.Fatal("24 GB do not fit a 12 GB card")
	}
	// Memory other programs hold counts too.
	busy := newGPURoom(Node{GPU: "RTX", GPUMiB: 12000, GPUUsedMiB: 11000}, 12000)
	if busy.fits(Job{Task: Task{GPU: true, GPUMiB: 4000}}) {
		t.Fatal("the card is busy with something else")
	}
	if !q.Settings.Onboarded {
		t.Fatal("a finished task ends the first steps")
	}
	if _, err := q.purge(); err != nil || !q.settingsView()["Onboarded"].(bool) {
		t.Fatal("clearing the history must not bring them back", err)
	}
}

func TestInputInTheCommand(t *testing.T) {
	args := []string{"python", "run.py", "--n={input}"}
	in, err := fillInput(args, strings.NewReader("42\n"))
	if err != nil || args[2] != "--n=42" {
		t.Fatal(args, err)
	}
	if b, _ := io.ReadAll(in); string(b) != "42\n" {
		t.Fatal("stdin is kept", string(b))
	}
}

// A copy that ran keeps its visitors while its checks fail on a busy device.
func TestSlowCopyKeepsServing(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	s := "host-session-000000"
	q.nodes[s] = presence{Node: Node{Resources: Resources{4, 4096}, Name: "host", Session: s, Hosting: true}, Seen: now}
	id := addService(t, q, "web", 64, 1, 0, false)
	q.placeServices(now)
	var rep string
	for r := range q.replicas {
		rep = r
	}
	report := func(state string, restarts int) int {
		q.sync(hostSync{Session: s, Secret: "x", Replicas: []replicaReport{{ID: rep, Service: id, State: state, Port: 1, Restarts: restarts}}}, "", now)
		return len(q.routes(q.service(id)))
	}
	if report("starting", 0) != 0 || report("running", 0) != 1 || report("starting", 0) != 1 {
		t.Fatal("a slow check must not take the site down")
	}
	if report("starting", 1) != 0 {
		t.Fatal("a restarted copy is not ready yet")
	}
}

func TestStalledMainForgivesDevices(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	q.nodes["s"] = presence{Node: Node{Name: "pc", Session: "s"}, Seen: now.Add(-40 * time.Second)}
	q.lastExpire = now.Add(-40 * time.Second)
	q.expire(now)
	if len(q.nodes) != 1 {
		t.Fatal("the device was dropped for Main's own stall")
	}
}

// Agents renew idle connections; a full pool takes the new one and drops the
// oldest, or both sides would reconnect forever.
func TestPoolKeepsNewestConnections(t *testing.T) {
	pool := make(chan net.Conn, 2)
	var far []net.Conn
	for range 5 {
		a, b := net.Pipe()
		far = append(far, b)
		keepNewest(pool, a)
	}
	if len(pool) != 2 {
		t.Fatal(len(pool))
	}
	for i, c := range far {
		c.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
		_, err := c.Read(make([]byte, 1))
		if closed := err == io.EOF; closed != (i < 3) {
			t.Fatal("connection", i, err)
		}
	}
}
