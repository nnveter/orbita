package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func diskNode(name string, disk, free int) Node {
	return Node{Resources: Resources{8, 8192}, Name: name, OS: "linux", Session: name + "-session-00000", DiskMiB: disk, FreeDiskMiB: free}
}

func TestTasksGoWhereTheDiskIs(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	big := add(t, q, Task{Resources: Resources{1, 256}, Steps: 1000, DiskMiB: 20000})
	small := diskNode("small", 1000, 1000)
	old := Node{Resources: Resources{8, 8192}, Name: "old", OS: "linux", Session: "old-session-000000"}
	if got, _ := q.poll(Poll{Node: small}, now, "k"); len(got) != 0 {
		t.Fatal("20 GB task placed on a 1 GB device")
	}
	if got, _ := q.poll(Poll{Node: old}, now, "k"); len(got) != 0 {
		t.Fatal("an agent that does not report disk must not take disk-hungry work")
	}
	full := diskNode("full", 50000, 5000) // budget is large but the volume is nearly full
	if got, _ := q.poll(Poll{Node: full}, now, "k"); len(got) != 0 {
		t.Fatal("measured free space must also be respected")
	}
	roomy := diskNode("roomy", 50000, 50000)
	if got, _ := q.poll(Poll{Node: roomy}, now, "k"); len(got) != 1 || got[0].ID != big.ID {
		t.Fatal("roomy device should take the task", got)
	}
	// A plain task without a disk request still runs anywhere.
	add(t, q, Task{Resources: Resources{1, 256}, Steps: 1000})
	if got, _ := q.poll(Poll{Node: old}, now, "k"); len(got) != 1 {
		t.Fatal("tasks without disk needs must run on old agents too")
	}
}

func TestPartsShareTheDiskBudget(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now().Add(-time.Minute)
	if _, err := q.submit(request{Task: Task{Kind: "local", Profile: "stats", Resources: Resources{8, 4096}, Timeout: 60, DiskMiB: 10000},
		Plan: Plan{Mode: "distributed", PartMiB: 256}, Batch: []string{"1", "2", "3", "4", "5", "6"}}, now); err != nil {
		t.Fatal(err)
	}
	n := diskNode("node", 30000, 30000)
	n.Profiles = []string{"stats"}
	got, _ := q.poll(Poll{Node: n}, time.Now(), "k")
	if len(got) != 3 {
		t.Fatal("30 GB of disk fits three 10 GB parts, got", len(got))
	}
}

func TestServicesNeedTheirDisk(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	for _, n := range []Node{diskNode("tiny", 100, 100), diskNode("large", 100000, 100000)} {
		n.Hosting = true
		q.nodes[n.Session] = presence{Node: n, Seen: now}
	}
	id := addService(t, q, "db", 64, 1, 0, false)
	q.Services[0].DiskMiB = 5000
	q.placeServices(now)
	if p := placed(q, id); p["large"] != 1 || len(p) != 1 {
		t.Fatal("service with 5 GB of data must go to the large disk", p)
	}
}

func TestAgentSettingsFromThePanel(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	n := Node{Resources: Resources{2, 1024}, Name: "pc", OS: "linux", Session: "pcpcpcpcpcpcpcpc", Code: true, CanCode: true,
		Capacity: Resources{16, 32768}, CapacityDiskMiB: 100000, DiskMiB: 10000, GPU: "RTX", GPUName: "RTX"}
	a := &agent{base: s.URL, key: "worker", node: n, launch: n.Resources, launchDisk: n.DiskMiB}
	var jobs []Job
	call(s.URL, "poll", "worker", Poll{Node: a.node}, &jobs)
	var applied AgentSettings
	set := func(cfg AgentSettings) {
		t.Helper()
		if err := call(s.URL, "action", "admin", request{Action: "configure", Task: Task{Name: "pc"}, Agent: &cfg}, &applied); err != nil {
			t.Fatal(err)
		}
		a.checked = time.Time{}
		a.refresh()
	}
	set(AgentSettings{CPU: 64, MiB: 4096, DiskMiB: 50000, Code: "off", GPU: "off", Hosting: "on"})
	if a.node.CPU != 16 || a.node.MiB != 4096 || a.node.DiskMiB != 50000 {
		t.Fatal("resources should follow the panel within the device capacity", a.node.Resources, a.node.DiskMiB)
	}
	if a.node.Code || a.node.GPU != "" || a.node.Hosting {
		t.Fatal("code and GPU off; hosting must stay off without -allow-hosting", a.node.Code, a.node.GPU, a.node.Hosting)
	}
	if a.node.ConfigRev != applied.Rev {
		t.Fatal("agent should report the applied revision")
	}
	// The changed node keeps its session at Main.
	if err := call(s.URL, "poll", "worker", Poll{Node: a.node}, &jobs); err != nil {
		t.Fatal("changing resources must not break the session:", err)
	}
	if err := call(s.URL, "action", "admin", request{Action: "configure-reset", Task: Task{Name: "pc"}}, &applied); err != nil {
		t.Fatal(err)
	}
	a.checked = time.Time{}
	a.refresh()
	if a.node.CPU != 2 || !a.node.Code || a.node.GPU != "RTX" || a.node.DiskMiB != 10000 {
		t.Fatal("reset should restore the launch settings", a.node)
	}
}

func TestCachePruningKeepsWhatIsInUse(t *testing.T) {
	root := filepath.Join(workRoot, "code")
	old := filepath.Join(root, "old-module")
	busy := filepath.Join(root, "busy-module")
	fresh := filepath.Join(root, "fresh-module")
	for _, d := range []string{old, busy, fresh} {
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, ".ready"), nil, 0o644)
	}
	long := time.Now().Add(-10 * 24 * time.Hour)
	os.Chtimes(filepath.Join(old, ".ready"), long, long)
	os.Chtimes(filepath.Join(busy, ".ready"), long, long)
	active.Store(busy, true)
	defer active.Delete(busy)
	pruneCache(0)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("a week-old unused folder should be removed")
	}
	for _, d := range []string{busy, fresh} {
		if _, err := os.Stat(d); err != nil {
			t.Error("folder in use or recently used was removed:", d)
		}
	}
	if free, total := freeDiskMiB(workRoot); free <= 0 || total < free {
		t.Error("disk space not measured", free, total)
	}
}
