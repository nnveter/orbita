package main

import (
	"slices"
	"sort"
)

// jobIndex speeds up walks over the tasks: agents poll and tasks are looked
// up far more often than the list changes. It belongs to one q.Jobs slice.
// Published slices are never changed in place, so another slice is the sign
// that the index is out of date.
type jobIndex struct {
	of []Job
	// pos may be older than of: a hit is checked against the list, and a
	// miss rebuilds it once for a list.
	pos     map[string]int
	posOf   []Job
	pending []int // positions of unfinished tasks, parts and groups, in order
	groups  bool  // some pending task is a group
	// begun are pending groups with a finished part.
	begun map[string]bool
}

// index returns an up to date index. Called with q locked.
func (q *queue) index() *jobIndex {
	x := &q.jobs
	if x.pending != nil && sameSlice(x.of, q.Jobs) {
		return x
	}
	x.of, x.pending, x.groups, x.begun = q.Jobs, []int{}, false, map[string]bool{}
	for i := range q.Jobs {
		if j := &q.Jobs[i]; j.State == "pending" {
			x.pending = append(x.pending, i)
			if j.Plan != nil {
				x.groups = true
				x.begun[j.ID] = false
			}
		}
	}
	if x.groups {
		for i := range q.Jobs {
			if j := &q.Jobs[i]; j.Parent != "" && j.State == "done" {
				if _, ok := x.begun[j.Parent]; ok {
					x.begun[j.Parent] = true
				}
			}
		}
	}
	return x
}

// position finds a job, including parts, by ID; -1 if there is none. Called
// with q locked.
func (q *queue) position(id string) int {
	x := &q.jobs
	if i, ok := x.pos[id]; ok && i < len(q.Jobs) && q.Jobs[i].ID == id {
		return i
	}
	if x.pos != nil && sameSlice(x.posOf, q.Jobs) {
		return -1
	}
	x.pos, x.posOf = make(map[string]int, len(q.Jobs)), q.Jobs
	for i := range q.Jobs {
		x.pos[q.Jobs[i].ID] = i
	}
	if i, ok := x.pos[id]; ok {
		return i
	}
	return -1
}

// find returns any job, including parts, by ID. Called with q locked.
func (q *queue) find(id string) (Job, bool) {
	if i := q.position(id); i >= 0 {
		return q.Jobs[i], true
	}
	return Job{}, false
}

// leased lists positions of the pending jobs that hold a lease of session,
// "" for any, in the order of the queue. Called with q locked.
func (q *queue) leased(session string) []int {
	var out []int
	for id, l := range q.leases {
		if session != "" && l.Owner != session {
			continue
		}
		if i := q.position(id); i >= 0 && q.Jobs[i].State == "pending" {
			out = append(out, i)
		}
	}
	sort.Ints(out)
	return out
}

// pendingGroups tells whether slow parts are worth a look.
func (q *queue) pendingGroups() bool {
	x := q.index()
	return x.groups || slices.ContainsFunc(x.pending, func(i int) bool { return q.Jobs[i].Spec != "" })
}
