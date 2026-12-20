package main

import (
	"strings"
	"testing"
	"time"
)

// A project that follows load gets copies when traffic per copy exceeds the
// target, takes room from copies that only fill free space, and gives the
// copies back after the cooldown.
func TestAutoscaleFollowsLoad(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	for _, n := range []string{"a", "b", "c"} {
		hostNode(q, n, 128, now) // room for two copies of 64 MiB each
	}
	api := addService(t, q, "api", 64, 1, 3, false)
	blog := addService(t, q, "blog", 64, 1, 3, false)
	site := addService(t, q, "site", 64, 1, 3, false)
	q.Services[0].Scale = Scale{Mode: "load", Concurrency: 10, CooldownMin: 1}
	tick := func() {
		now = now.Add(5 * time.Second)
		q.autoscale(now)
		q.placeServices(now)
		for _, r := range q.replicas {
			r.State = "running" // no agents here: copies start at once
		}
	}
	count := func(id string) (n int) {
		for _, c := range placed(q, id) {
			n += c
		}
		return n
	}
	tick()
	if count(api) != 1 || count(blog)+count(site) != 5 {
		t.Fatal("idle: the load project keeps its minimum, the others fill all six slots", placed(q, api), placed(q, blog), placed(q, site))
	}
	// 25 simultaneous requests against a target of 10 per copy.
	q.traffic[api].Active = 25
	for range 8 {
		tick()
	}
	if count(api) != 3 || count(blog)+count(site) != 3 || count(blog) < 1 || count(site) < 1 {
		t.Fatal("copies requested by load replace copies that only fill room, minimums stay", placed(q, api), placed(q, blog), placed(q, site), q.traffic[api].Desired)
	}
	// Traffic stops: copies stay for the cooldown, then go one per minute.
	q.traffic[api].Active = 0
	for range 6 {
		tick()
	}
	if count(api) != 3 {
		t.Fatal("scaling down must wait for the cooldown", placed(q, api))
	}
	for range 36 {
		tick()
	}
	if count(api) != 1 {
		t.Fatal("after the cooldown the project returns to its minimum", placed(q, api), q.traffic[api].Desired)
	}
	v := q.serviceView(q.Services[0])
	if v.Desired != 1 || v.Load > 1 {
		t.Fatal("view", v.Desired, v.Load)
	}
}

func TestScaleSettings(t *testing.T) {
	c := Scale{Mode: "load"}
	if validScale(&c) != nil || c.Concurrency != 10 || c.CooldownMin != 5 {
		t.Fatal("defaults", c)
	}
	c = Scale{RPS: 5}
	if validScale(&c) != nil || c != (Scale{}) {
		t.Fatal("fill mode keeps no targets", c)
	}
	for _, bad := range []Scale{{Mode: "magic"}, {Mode: "load", RPS: -1}, {Mode: "load", CooldownMin: 5000}} {
		if validScale(&bad) == nil {
			t.Error("accepted", bad)
		}
	}
}

func TestBuildLogFiles(t *testing.T) {
	q, _ := newQueue(t)
	q.appendLog("DEP1", "image-r2", []byte("образ\n"))
	time.Sleep(20 * time.Millisecond)
	q.appendLog("DEP1", "build", []byte("сборка\n"))
	q.appendLog("DEP2", "build", []byte("другое\n"))
	text, size, ok := q.readLog("DEP1", 0)
	if !ok || !strings.HasPrefix(text, "сборка") || !strings.Contains(text, "образ") || strings.Contains(text, "другое") || size == 0 {
		t.Fatal("the build comes first, then images", text)
	}
	q.appendLog("DEP1", "build", []byte(strings.Repeat("x\n", 300000)))
	if text, _, _ := q.readLog("DEP1", 1000); len(text) > 1200 || !strings.HasPrefix(text, "[показана последняя часть") {
		t.Fatal("tail limit", len(text))
	}
	q.appendLog("DEP1", "build", make([]byte, maxLogFile))
	if _, size, _ := q.readLog("DEP1", 0); size > maxLogFile+1<<20 {
		t.Fatal("a log source is capped", size)
	}
	q.removeLogs("DEP1")
	if _, _, ok := q.readLog("DEP1", 0); ok {
		t.Fatal("logs of removed deployments are deleted")
	}
	if _, _, ok := q.readLog("DEP2", 0); !ok {
		t.Fatal("other deployments keep their logs")
	}
	// Only the device that holds the build may write to its log.
	now := time.Now()
	q.nodes["s1"] = presence{Node: Node{Name: "pc", Session: "s1"}, Seen: now, Key: "k"}
	q.leases["JOB"] = lease{Owner: "s1", Until: now.Add(time.Minute)}
	q.Deployments = append(q.Deployments, Deployment{ID: "DEP3", Job: "JOB"})
	if dep, src := q.buildLogTarget("s1", "k", "JOB", "", ""); dep != "DEP3" || src != "build" {
		t.Fatal(dep, src)
	}
	if dep, _ := q.buildLogTarget("s1", "other", "JOB", "", ""); dep != "" {
		t.Fatal("wrong key accepted")
	}
	q.leases["JOB"] = lease{Owner: "s2"}
	if dep, _ := q.buildLogTarget("s1", "k", "JOB", "", ""); dep != "" {
		t.Fatal("a device without the lease accepted")
	}
}
