package main

import (
	"net/http/httptest"
	"slices"
	"testing"
)

func TestGroupActions(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	do := func(g groupRequest) error {
		if g.Names == nil {
			g.Names = []string{"a", "b"}
		}
		var out any
		return call(s.URL, "action", "admin", request{Action: "group", Group: &g}, &out)
	}
	must := func(g groupRequest) {
		t.Helper()
		if err := do(g); err != nil {
			t.Fatal(err)
		}
	}
	var out any
	if err := call(s.URL, "action", "admin", request{Action: "configure", Task: Task{Name: "a"}, Agent: &AgentSettings{CPU: 3, MiB: 512, Code: "off", Labels: []string{"ssd", "old"}}}, &out); err != nil {
		t.Fatal(err)
	}
	name, on := "Сервер", "on"
	must(groupRequest{Op: "configure", Machine: &name, Hosting: &on, AddLabels: []string{"rack", "ssd"}, DropLabels: []string{"old"}})
	a, b := q.Agents["a"], q.Agents["b"]
	if a.CPU != 3 || a.MiB != 512 || a.Code != "off" || a.Hosting != "on" || a.Machine != name || !slices.Equal(a.Labels, []string{"ssd", "rack"}) || a.Rev != 2 {
		t.Fatal("only what was given may change", a)
	}
	if b.Machine != name || b.Code != "" || !slices.Equal(b.Labels, []string{"rack", "ssd"}) {
		t.Fatal("second device", b)
	}
	must(groupRequest{Op: "pause"})
	must(groupRequest{Op: "share"})
	must(groupRequest{Op: "maintenance", Hours: 4})
	if !q.Paused["a"] || !q.Paused["b"] || !q.Shared["a"] || !q.Shared["b"] || !q.Agents["b"].Maintenance || q.Agents["b"].MaintenanceUntil == 0 {
		t.Fatal("pause, share, maintenance")
	}
	must(groupRequest{Op: "resume"})
	must(groupRequest{Op: "unshare"})
	must(groupRequest{Op: "drain"})
	if len(q.Paused) != 0 || len(q.Shared) != 0 || !q.Agents["a"].Drain || q.Agents["a"].Maintenance {
		t.Fatal("resume, unshare, drain")
	}
	must(groupRequest{Op: "return"})
	if q.Agents["a"].Drain || q.Agents["a"].Machine != name {
		t.Fatal("return")
	}
	// One bad device or value leaves the others untouched.
	if do(groupRequest{Op: "pause", Names: []string{"a", "../b"}}) == nil || q.Paused["a"] {
		t.Fatal("a failed action must change nothing")
	}
	wrong := "<b>"
	if do(groupRequest{Op: "configure", Machine: &wrong}) == nil || do(groupRequest{Op: "explode"}) == nil || do(groupRequest{Op: "pause", Names: []string{}}) == nil {
		t.Fatal("bad requests")
	}
	if call(s.URL, "action", "worker", request{Action: "group", Group: &groupRequest{Names: []string{"a"}, Op: "pause"}}, &out) == nil {
		t.Fatal("a device key must not manage devices")
	}
}
