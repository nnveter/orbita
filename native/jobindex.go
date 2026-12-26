package main

import (
	"maps"
	"slices"
	"sort"
	"strings"
)

// jobIndex speeds up walks over the tasks: agents poll and tasks are looked
// up far more often than the list changes. It belongs to one q.Jobs slice.
// Another slice is the sign that the index is out of date; changes in place
// (jobEdit) bring it up to date themselves.
type jobIndex struct {
	of []Job
	// pos may be older than of: a hit is checked against the list, and a
	// miss rebuilds it once for a list.
	pos     map[string]int
	posOf   []Job
	pending []int // positions of unfinished tasks, parts and groups, in order
	groups  []int // those of pending that are groups
	tops    []int // positions of all tasks that are not parts, in order
	specs   int   // pending copies of slow parts
	// class numbers the pending tasks by position: parts of one number are
	// alike for the choice of a device, 0 are tasks to look at one by one.
	// Those a device has seen enough of are passed over without a look.
	class   []int32
	classes []partClass // by number
	numbers map[partClass]int32
	// parts of every group: copies of slow ones are not among them.
	parts map[string]*groupIndex
}

type groupIndex struct {
	at           []int // positions, in order
	done, failed int
	// median time of finished parts, good until many more are done.
	median   int64
	medianOf int
	// sum is kept until a part changes: a history of large groups must not be
	// counted anew for every look at the panel.
	sum *groupSum
}

// groupSum is what parts that do not run add to the summary of a group.
type groupSum struct {
	workers      []string
	weight, done float64
}

// index returns an up to date index. Called with q locked.
func (q *queue) index() *jobIndex {
	x := &q.jobs
	if x.pending != nil && sameSlice(x.of, q.Jobs) {
		return x
	}
	x.of, x.pending, x.groups, x.tops, x.specs, x.parts = q.Jobs, []int{}, nil, nil, 0, map[string]*groupIndex{}
	x.class, x.classes, x.numbers = make([]int32, len(q.Jobs)), []partClass{{}}, map[partClass]int32{}
	var last string
	var g *groupIndex
	var alike *Job // the last part with a number
	for i := range q.Jobs {
		j := &q.Jobs[i]
		if j.Parent == "" {
			x.tops = append(x.tops, i)
		}
		if j.State == "pending" {
			x.pending = append(x.pending, i)
			if j.Plan != nil {
				x.groups = append(x.groups, i)
			}
			if alike != nil && j.like(alike) {
				x.class[i] = x.class[i-1]
			} else {
				x.class[i] = x.number(j)
			}
			if alike = nil; x.class[i] > 0 {
				alike = j
			}
			if j.Spec != "" {
				x.specs++
			}
		} else {
			alike = nil
		}
		if j.Parent == "" || j.Spec != "" {
			continue
		}
		if g == nil || j.Parent != last {
			if last, g = j.Parent, x.parts[j.Parent]; g == nil {
				g = &groupIndex{}
				x.parts[j.Parent] = g
			}
		}
		g.at = append(g.at, i)
		g.count(j.State, 1)
	}
	return x
}

// partNeeds is what the input and the files of a part ask of an agent: older
// ones lack some of it (refusal), though they can run the other parts.
type partNeeds struct {
	attached                                bool // files of its own: poll looks at these too
	stream, ranged, fromJob, long, features bool
}

func (j *Job) needs() partNeeds {
	return partNeeds{len(j.Attach) > 0, j.Stream != nil, j.Slice != nil || slices.ContainsFunc(j.Attach, func(a Attachment) bool { return a.Stream }),
		j.InputFrom != "", j.PerFile || len(j.Packages) > 0 || j.Timeout > 86400, j.needsNew()}
}

// partClass joins parts that differ in nothing the choice of a device sees.
type partClass struct {
	parent string
	Resources
	disk, priority            int
	needs                     partNeeds
	target, os, labels, tools string
}

// plain parts can stand for each other when a device is chosen.
func (j *Job) plain() bool {
	return j.Parent != "" && j.State == "pending" && j.Plan == nil && j.Spec == "" && j.Blob == "" && len(j.Near)+len(j.Avoid) == 0 && j.NotBefore == 0 && !j.GPU
}

// like: two plain parts are of one class. Most neighbours are.
func (j *Job) like(o *Job) bool {
	return j.plain() && j.Parent == o.Parent && j.Resources == o.Resources && j.DiskMiB == o.DiskMiB && j.Priority == o.Priority && j.needs() == o.needs() && j.Target == o.Target && j.OS == o.OS && slices.Equal(j.Labels, o.Labels) && slices.Equal(j.Tools, o.Tools)
}

func (x *jobIndex) number(j *Job) int32 {
	if !j.plain() {
		return 0
	}
	k := partClass{j.Parent, j.Resources, j.DiskMiB, j.Priority, j.needs(), j.Target, j.OS, strings.Join(j.Labels, "\x00"), strings.Join(j.Tools, "\x00")}
	n, ok := x.numbers[k]
	if !ok {
		n = int32(len(x.classes))
		x.classes = append(x.classes, k)
		x.numbers[k] = n
	}
	return n
}

func (g *groupIndex) count(state string, n int) {
	switch state {
	case "done":
		g.done += n
	case "failed":
		g.failed += n
	}
}

// begun tells whether a group has a finished part.
func (x *jobIndex) begun(id string) bool { g := x.parts[id]; return g != nil && g.done > 0 }

// groupSummary is groupView without the parts; busy are those at work. Called
// with q locked.
func (q *queue) groupSummary(root Job, busy []*Job) GroupView {
	view := GroupView{Job: root}
	view.MeshToken = ""
	if s := root.MeshSite; s != nil && s.Name != "" {
		view.MeshVia, view.MeshGone = s.Name, root.State == "pending" && !q.meshOnline(root)
	}
	g := q.index().parts[root.ID]
	if g == nil {
		g = &groupIndex{}
	}
	if g.sum == nil {
		g.sum = &groupSum{}
		names, last := map[string]bool{}, ""
		for _, i := range g.at {
			p := &q.Jobs[i]
			g.sum.weight += p.Weight
			if p.State == "done" {
				g.sum.done += p.Weight
			}
			if p.State != "pending" && p.Worker != "" && p.Worker != last {
				names[p.Worker], last = true, p.Worker
			}
		}
		g.sum.workers = slices.Sorted(maps.Keys(names))
	}
	view.Completed, view.Failed, view.Running = g.done, g.failed, len(busy)
	view.Workers = slices.Clone(g.sum.workers)
	done := g.sum.done
	for _, p := range busy {
		if w := q.nodes[q.leases[p.ID].Owner].Name; w != "" && !slices.Contains(view.Workers, w) {
			view.Workers = append(view.Workers, w)
		}
		if x, ok := q.live[p.ID]; ok && x.Progress != nil {
			done += p.Weight * *x.Progress
		}
	}
	sort.Strings(view.Workers)
	view.Worker = strings.Join(view.Workers, ", ")
	if g.sum.weight > 0 {
		share := min(1, done/g.sum.weight)
		view.Share = &share
	}
	if root.State == "pending" && view.Running > 0 {
		view.State = "running"
	}
	if q.merging[root.ID] != nil && root.State == "pending" {
		view.Step = "Объединение результатов частей"
	}
	return view
}

// busyParts are the parts at work by group. Called with q locked.
func (q *queue) busyParts() map[string][]*Job {
	out := map[string][]*Job{}
	for _, i := range q.leased("") {
		if j := &q.Jobs[i]; j.Parent != "" && j.Spec == "" {
			out[j.Parent] = append(out[j.Parent], j)
		}
	}
	return out
}

// partsOf are the parts of a group in the published list: to read only.
// Called with q locked.
func (q *queue) partsOf(id string) []*Job {
	g := q.index().parts[id]
	if g == nil {
		return nil
	}
	out := make([]*Job, len(g.at))
	for k, i := range g.at {
		out[k] = &q.Jobs[i]
	}
	return out
}

/* Changes in place */

// jobEdit lets results and other small changes touch only their tasks: with
// a hundred thousand of them, a copy of the list for every result would take
// all the time of Main. The lock is held from edit to save, so nobody sees a
// change that is not saved; a failed save takes the changes back.
type jobEdit struct {
	was map[int]Job
	// before is a copy of all tasks, kept only by the tests (selfCheck).
	before []Job
}

// selfCheck compares every change in place with a full copy: tests turn it on.
var selfCheck bool

// edit begins a change of tasks in place. Every task must be touched before
// it is changed, none may be added, and save must follow. Called with q
// locked.
func (q *queue) edit() database {
	q.index()
	db := q.database
	db.edit = &jobEdit{was: map[int]Job{}}
	if selfCheck {
		db.edit.before = slices.Clone(q.Jobs)
	}
	return db
}

// touch says that task i is about to change. Without edit the list is a copy
// and nothing is to be done.
func (db *database) touch(i int) *Job {
	if db.edit != nil {
		if _, ok := db.edit.was[i]; !ok {
			db.edit.was[i] = db.Jobs[i]
		}
	}
	return &db.Jobs[i]
}

func (e *jobEdit) undo(jobs []Job) {
	for i, j := range e.was {
		jobs[i] = j
	}
}

// changes are the tasks that really differ, by ID.
func (e *jobEdit) changes(jobs []Job) map[string]*Job {
	out := map[string]*Job{}
	for i, was := range e.was {
		if !sameJob(&was, &jobs[i]) {
			out[jobs[i].ID] = &jobs[i]
		}
	}
	return out
}

// verify finds tasks changed without touch, and an index that went astray.
func (e *jobEdit) verify(q *queue) {
	for i := range q.Jobs {
		if _, ok := e.was[i]; !ok && !sameJob(&e.before[i], &q.Jobs[i]) {
			panic("task " + q.Jobs[i].ID + " was changed in place without touch")
		}
	}
	have := q.index()
	fresh := queue{database: database{Jobs: q.Jobs}}
	want := fresh.index()
	same := slices.Equal(have.pending, want.pending) && slices.Equal(have.groups, want.groups) && slices.Equal(have.tops, want.tops) && have.specs == want.specs && len(have.parts) == len(want.parts)
	for id, g := range want.parts {
		h := have.parts[id]
		same = same && h != nil && h.done == g.done && h.failed == g.failed && slices.Equal(h.at, g.at)
	}
	for i := range q.Jobs {
		same = same && have.classes[have.class[i]] == want.classes[want.class[i]]
	}
	if !same {
		panic("the index of tasks went astray")
	}
}

// apply brings the index to the changes just saved.
func (x *jobIndex) apply(e *jobEdit, jobs []Job) {
	for i, was := range e.was {
		j := &jobs[i]
		x.class[i] = x.number(j) // a retry waits and avoids devices
		if g := x.parts[j.Parent]; j.Parent != "" && g != nil {
			g.sum = nil
		}
		if was.State == j.State {
			continue
		}
		if j.Plan != nil {
			x.pending = nil // a group ends or goes on: rare, so all anew
			return
		}
		k, found := slices.BinarySearch(x.pending, i)
		switch {
		case found && j.State != "pending":
			x.pending = slices.Delete(x.pending, k, k+1)
		case !found && j.State == "pending":
			x.pending = slices.Insert(x.pending, k, i)
		}
		if j.Spec != "" {
			if was.State == "pending" {
				x.specs--
			} else if j.State == "pending" {
				x.specs++
			}
			continue
		}
		if g := x.parts[j.Parent]; j.Parent != "" && g != nil {
			g.count(was.State, -1)
			g.count(j.State, 1)
		}
	}
}

// at finds a task in the list being changed.
func (q *queue) at(db *database, id string) int {
	if sameSlice(db.Jobs, q.Jobs) {
		return q.position(id)
	}
	if i := q.position(id); i >= 0 && i < len(db.Jobs) && db.Jobs[i].ID == id {
		return i
	}
	for i := range db.Jobs {
		if db.Jobs[i].ID == id {
			return i
		}
	}
	return -1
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
	return len(x.groups) > 0 || x.specs > 0
}
