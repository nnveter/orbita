package main

// Speculative execution. When most parts of a distributed task are done and
// a part runs much longer than the others (a slow or overloaded device), a
// copy of it starts on another device; the first result counts, the other
// run is stopped. Copies use spare capacity and never count as parts.

import (
	"crypto/rand"
	"slices"
	"sort"
	"time"
)

const (
	specShare   = 0.75             // parts done before copies are made
	specMinimum = 30 * time.Second // a part runs at least this long first
)

// settle records a result. The result of a copy goes to the part it copies;
// a finished part stops its copies.
func (q *queue) settle(db *database, i int, r Result, worker string, now time.Time) {
	j := db.Jobs[i]
	if j.Spec != "" {
		k := slices.IndexFunc(db.Jobs, func(x Job) bool { return x.ID == j.Spec })
		if r.Error == "" && k >= 0 && db.Jobs[k].State == "pending" {
			q.settleOne(db, k, r, worker, now)
		}
		db.Jobs[i].State, db.Jobs[i].Finished = "cancelled", now.Unix()
		return
	}
	q.settleOne(db, i, r, worker, now)
	if db.Jobs[i].State != "pending" {
		for c := range db.Jobs {
			if db.Jobs[c].Spec == j.ID && db.Jobs[c].State == "pending" {
				db.Jobs[c].State, db.Jobs[c].Finished = "cancelled", now.Unix()
			}
		}
	}
}

// straggler makes a copy of a slow part for the device n, if one is due.
// Called with q locked.
func (q *queue) straggler(n Node, free Resources, gpu *gpuRoom, now time.Time) (Job, bool) {
	groups := byGroup(q.Jobs)
	copied := map[string]bool{}
	stale := false
	for _, j := range q.Jobs {
		if j.Spec != "" && j.State == "pending" {
			copied[j.Spec] = true
			if o, ok := q.find(j.Spec); !ok || o.State != "pending" {
				stale = true
			}
		}
	}
	var budgets map[string]*budget
	for _, root := range q.Jobs {
		if root.Plan == nil || root.State != "pending" || root.Plan.NoSpec {
			continue
		}
		parts := groups[root.ID]
		var durations []int64
		for _, p := range parts {
			if p.State == "done" {
				durations = append(durations, p.DurationMS)
			}
		}
		if len(parts) < 2 || float64(len(durations)) < specShare*float64(len(parts)) {
			continue
		}
		sort.Slice(durations, func(a, b int) bool { return durations[a] < durations[b] })
		limit := max(specMinimum, 2*time.Duration(durations[len(durations)/2])*time.Millisecond)
		for _, p := range parts {
			l, ok := q.leases[p.ID]
			if p.State != "pending" || !ok || l.Owner == "" || l.Owner == n.Session || copied[p.ID] || now.Sub(l.Started) < limit {
				continue
			}
			if !q.eligible(p, n) || !p.Resources.fits(free) || !gpu.fits(p) {
				continue
			}
			if p.Owner != "" {
				if budgets == nil {
					budgets = q.taskBudgets(now)
				}
				if b := budgets[p.Owner]; b == nil || p.CPU > b.cpu || p.MiB > b.mib {
					continue
				}
			}
			c := Job{Task: p.Task, ID: rand.Text(), Parent: p.Parent, Index: p.Index, State: "pending", Created: now.Unix(), Spec: p.ID}
			db := q.database
			db.Jobs = append(slices.Clone(q.Jobs), c)
			if stale {
				q.dropStaleCopies(&db, now)
			}
			if q.save(db) != nil {
				return Job{}, false
			}
			q.stats.Speculated++
			return c, true
		}
	}
	if stale {
		db := q.database
		db.Jobs = slices.Clone(q.Jobs)
		q.dropStaleCopies(&db, now)
		q.save(db)
	}
	return Job{}, false
}

// dropStaleCopies stops copies whose part already finished.
func (q *queue) dropStaleCopies(db *database, now time.Time) {
	state := map[string]string{}
	for _, j := range db.Jobs {
		state[j.ID] = j.State
	}
	for i, j := range db.Jobs {
		if j.Spec != "" && j.State == "pending" && state[j.Spec] != "pending" {
			db.Jobs[i].State, db.Jobs[i].Finished = "cancelled", now.Unix()
		}
	}
}
