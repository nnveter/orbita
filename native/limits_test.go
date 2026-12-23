package main

import (
	"testing"
	"time"
)

func limitDevice(t *testing.T, q *queue, name string, s AgentSettings) {
	t.Helper()
	next, err := q.Agents[name].configure(s, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if q.Agents == nil {
		q.Agents = map[string]AgentSettings{}
	}
	q.Agents[name] = next
}

func TestDeviceTaskLimit(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	n := Node{Resources: Resources{8, 8192}, Name: "pc", OS: "linux", Session: "pc-session-0000000"}
	for range 4 {
		add(t, q, Task{Resources: Resources{1, 128}, Steps: 1000})
	}
	limitDevice(t, q, "pc", AgentSettings{MaxTasks: 2})
	got, err := q.poll(Poll{Node: n}, now, "k")
	if err != nil || len(got) != 2 {
		t.Fatal("two tasks at once:", len(got), err)
	}
	active := []string{got[0].ID, got[1].ID}
	if got, _ = q.poll(Poll{Node: n, Active: active}, now, "k"); len(got) != 2 {
		t.Fatal("running tasks count towards the limit:", len(got))
	}
	// A lower limit lets running tasks finish and starts nothing new.
	limitDevice(t, q, "pc", AgentSettings{MaxTasks: 1})
	if got, _ = q.poll(Poll{Node: n, Active: active}, now, "k"); len(got) != 2 {
		t.Fatal("running tasks must not be taken away:", len(got))
	}
	if got, _ = q.poll(Poll{Node: n, Active: active[1:], Results: map[string]Result{active[0]: {Output: "3"}}}, now, "k"); len(got) != 1 || got[0].ID != active[1] {
		t.Fatal("nothing new above the limit:", got)
	}
	limitDevice(t, q, "pc", AgentSettings{})
	if got, _ = q.poll(Poll{Node: n, Active: active[1:]}, now, "k"); len(got) != 3 {
		t.Fatal("without a limit all start:", len(got))
	}
}

func TestDeviceVideoMemoryLimit(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	n := Node{Resources: Resources{16, 32768}, Name: "gpu", OS: "linux", Session: "gpu-session-000000", Profiles: []string{"p"}, GPU: "RTX", GPUName: "RTX", GPUMiB: 12000}
	gpu := func(mib int) Task {
		return Task{Kind: "local", Profile: "p", Resources: Resources{1, 256}, GPU: true, GPUMiB: mib, Timeout: 60}
	}
	limitDevice(t, q, "gpu", AgentSettings{GPUMiB: 6000})
	add(t, q, gpu(4000))
	add(t, q, gpu(4000))
	if got, _ := q.poll(Poll{Node: n}, now, "k"); len(got) != 1 {
		t.Fatal("6 GB hold one task of 4 GB:", len(got))
	}
	if q.eligible(Job{Task: gpu(8000)}, n) || q.eligible(Job{Task: gpu(0)}, n) {
		t.Fatal("neither 8 GB nor the whole card fit the limit")
	}
	limitDevice(t, q, "gpu", AgentSettings{GPUMiB: 50000})
	if !q.eligible(Job{Task: gpu(8000)}, n) || !q.eligible(Job{Task: gpu(0)}, n) || q.eligible(Job{Task: gpu(13000)}, n) {
		t.Fatal("a limit above the card changes nothing")
	}
}

func TestDeviceStorageLimit(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	n := diskNode("pc", 100000, 100000)
	n.Storage = true
	q.nodes[n.Session] = presence{Node: n, Seen: now}
	room := func(mib int) bool { return len(q.storageHolders("", mib, nil)) == 1 }
	if !room(50000) {
		t.Fatal("the whole disk is offered")
	}
	limitDevice(t, q, "pc", AgentSettings{StorageMiB: 1000})
	if !room(900) || room(1100) {
		t.Fatal("chunks must stay within the limit of the storage")
	}
	if !q.diskFits(&Service{DiskMiB: 50000}, n.Session, 0) {
		t.Fatal("the limit of the storage must not take disk from projects")
	}
	limitDevice(t, q, "pc", AgentSettings{StorageMiB: 1 << 29})
	if room(100001) {
		t.Fatal("the offered disk stays the upper bound")
	}
}

func TestDeviceLimitsAreChecked(t *testing.T) {
	for _, s := range []AgentSettings{{GPUMiB: -1}, {StorageMiB: -1}, {MaxTasks: -1}, {MaxTasks: maxAssigned + 1}} {
		if _, err := (AgentSettings{}).configure(s, time.Now()); err == nil {
			t.Error("must be refused:", s)
		}
	}
	// A group change of one switch keeps the limits.
	q, _ := newQueue(t)
	limitDevice(t, q, "pc", AgentSettings{GPUMiB: 100, StorageMiB: 200, MaxTasks: 3})
	off := "off"
	if _, err := q.groupAction(&groupRequest{Names: []string{"pc"}, Op: "configure", Hosting: &off}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if a := q.Agents["pc"]; a.GPUMiB != 100 || a.StorageMiB != 200 || a.MaxTasks != 3 || a.Hosting != "off" {
		t.Fatal("limits lost", a)
	}
}
