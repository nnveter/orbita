package main

// Speculative execution. When most parts of a distributed task are done and
// a part runs much longer than the others (a slow or overloaded device), a
// copy of it starts on another device; the first result counts, the other
// run is stopped. Copies use spare capacity and never count as parts.

import (
	"crypto/rand"
	"slices"
	"time"
)

const (
	specShare   = 0.75             // parts done before copies are made
	specMinimum = 30 * time.Second // a part runs at least this long first
)

// settle records a result. The result of a copy goes to the part it copies;
// a finished part stops its copies.
func (q *queue) settle(db *database, i int, r Result, worker string, now time.Time) {
	j := *db.touch(i)
	if j.Spec != "" {
		if r.Use != nil && r.Error != "" {
			q.addMoved(db, &j, *r.Use) // the winner is counted with its part
		}
		k := q.at(db, j.Spec)
		if r.Error == "" && k >= 0 && db.Jobs[k].State == "pending" {
			q.settleOne(db, k, r, worker, now)
			q.keepOutputs(db, db.Jobs[k], runMark(j))
		}
		db.Jobs[i].State, db.Jobs[i].Finished = "cancelled", now.Unix()
		return
	}
	mark := runMark(j)
	q.settleOne(db, i, r, worker, now)
	if db.Jobs[i].State == "done" {
		q.keepOutputs(db, db.Jobs[i], mark)
	}
	if db.Jobs[i].State != "pending" && q.index().specs > 0 {
		for _, c := range q.index().pending {
			if db.Jobs[c].Spec == j.ID && db.Jobs[c].State == "pending" {
				x := db.touch(c)
				x.State, x.Finished = "cancelled", now.Unix()
			}
		}
	}
}

// addMoved counts the traffic of an attempt on the task it belongs to.
func (q *queue) addMoved(db *database, j *Job, u runUse) {
	n := u.NetInMiB + u.NetOutMiB
	if n <= 0 {
		return
	}
	if j.Parent == "" {
		j.MovedMiB += n
		return
	}
	if i := q.at(db, j.Parent); i >= 0 {
		db.touch(i).MovedMiB += n
	}
}

// lateAfter is how long a part of a group nearly done may take before it
// gets a copy; 0 for groups that make none now. Called with q locked.
func (q *queue) lateAfter(id string) time.Duration {
	i := q.position(id)
	if i < 0 {
		return 0
	}
	root, g := &q.Jobs[i], q.index().parts[id]
	if g == nil || root.Plan == nil || root.State != "pending" || root.Plan.NoSpec || len(g.at) < 2 || float64(g.done) < specShare*float64(len(g.at)) {
		return 0
	}
	if g.median == 0 || g.done-g.medianOf > g.done/50 {
		var durations []int64
		for _, k := range g.at {
			if p := &q.Jobs[k]; p.State == "done" {
				durations = append(durations, p.DurationMS)
			}
		}
		slices.Sort(durations)
		g.median, g.medianOf = max(1, durations[len(durations)/2]), g.done
	}
	return max(specMinimum, 2*time.Duration(g.median)*time.Millisecond)
}

// straggler makes a copy of a slow part for the device n, if one is due.
// Called with q locked.
func (q *queue) straggler(n Node, free Resources, gpu *gpuRoom, now time.Time) (Job, bool) {
	idx := q.index()
	copied := map[string]bool{}
	stale := false
	if idx.specs > 0 {
		for _, i := range idx.pending {
			j := &q.Jobs[i]
			if j.Spec == "" {
				continue
			}
			copied[j.Spec] = true
			if o := q.position(j.Spec); o < 0 || q.Jobs[o].State != "pending" {
				stale = true
			}
		}
	}
	var budgets map[string]*budget
	limits := map[string]time.Duration{} // of groups near their end, 0: others
	for _, i := range q.leased("") {
		p := &q.Jobs[i]
		if p.Parent == "" || p.Spec != "" || copied[p.ID] {
			continue
		}
		limit, known := limits[p.Parent]
		if !known {
			limit = q.lateAfter(p.Parent)
			limits[p.Parent] = limit
		}
		{
			l := q.leases[p.ID]
			if limit == 0 || l.Owner == "" || l.Owner == n.Session || now.Sub(l.Started) < limit {
				continue
			}
			if !q.eligible(*p, n) || !p.Resources.fits(free) || !gpu.fits(*p) {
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
