package main

// Updates reach the agents in waves. One device of a platform goes first;
// when the new build has worked there for a while, the others follow a few at
// a time, so the sites they host do not all restart at once. If the first
// ones do not come back, the rest keep the agent they have.

import (
	"time"
)

const (
	updateProof = 5 * time.Minute  // the new build must work this long
	updateGrant = 10 * time.Minute // a device may take this long to update
	updateFails = 2
)

type updateWave struct {
	want    string
	seen    map[string]time.Time // on the new build since
	granted map[string]time.Time
	failed  map[string]bool
	stopped bool
}

// updateFor is the agent an agent should run, "" without updates or while it
// has to wait. Called with q locked.
func (q *queue) updateFor(n Node, now time.Time) string {
	if q.Settings.NoAgentUpdates || n.Arch == "" && n.OS != "windows" && n.OS != "linux" {
		return ""
	}
	platform := n.platform()
	want := agentDigest(platform)
	if len(want) < 12 || n.Build == "" { // agents before builds were told
		return want
	}
	w := q.waves[platform]
	if w == nil || w.want != want {
		w = &updateWave{want: want, seen: map[string]time.Time{}, granted: map[string]time.Time{}, failed: map[string]bool{}}
		if q.waves == nil {
			q.waves = map[string]*updateWave{}
		}
		q.waves[platform] = w
	}
	if n.Build == want[:12] {
		if _, ok := w.seen[n.Name]; !ok {
			w.seen[n.Name] = now
		}
		delete(w.granted, n.Name)
		delete(w.failed, n.Name)
		return want
	}
	delete(w.seen, n.Name)
	if n.NoUpdate != "" {
		if _, ok := w.granted[n.Name]; ok { // it tried and went back
			delete(w.granted, n.Name)
			w.failed[n.Name] = true
		}
		return want
	}
	at, had := w.granted[n.Name]
	if had && now.Sub(at) < updateGrant {
		return want
	}
	online, total := map[string]bool{}, 0
	for _, p := range q.nodes {
		if p.platform() == platform {
			online[p.Name] = true
			total++
		}
	}
	proven, trying := 0, 0
	for name, since := range w.seen {
		switch {
		case !online[name]:
			delete(w.seen, name)
		case now.Sub(since) >= updateProof:
			proven++
		default:
			trying++
		}
	}
	for name, since := range w.granted {
		switch {
		case now.Sub(since) < updateGrant:
			trying++
		case !online[name]:
			w.failed[name] = true
		}
	}
	if proven == 0 && len(w.failed) >= updateFails {
		if !w.stopped {
			w.stopped = true
			q.tellCluster("agents-update-stopped", "обновление агентов "+platform+" остановлено: первые устройства не вернулись в сеть с новой версией")
		}
		return ""
	}
	most := 1
	if proven > 0 {
		most = max(1, total/5)
	}
	if trying >= most {
		return ""
	}
	if had && now.Sub(at) < 2*updateGrant && total > 1 {
		return "" // it was busy all the time: let another one go first
	}
	w.granted[n.Name] = now
	return want
}
