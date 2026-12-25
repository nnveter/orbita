package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	disconnectGrace = 5 * time.Minute
	repairPage      = 512
	repairBatchSize = 8
)

type deviceState struct {
	site, machine, session              string
	online, drain, rest, paused, shared bool
}

type repairScan struct{ after, through uint64 }
type repairState struct {
	bytesPerSecond int64
	worker         sync.Mutex
	devices        map[string]deviceState
	grace          map[string]time.Time
	scans          map[string]repairScan
	balance        map[string]uint64
	dirty          map[string]bool
	pending        []string
	unavailable    map[string]bool
	refused        map[string]time.Time // devices that failed to take a copy, until
	forgotten      map[string]time.Time // chunks removed from the catalogue lately
	// Missing targets and transient failures must not cause a busy loop.
	blocked chunkIndex
	// Chunks without an independent destination wait for a topology event.
	unplaced     chunkIndex
	placement    repairScan
	targets      [2]map[string]bool // all machines, and those accepting tenant data
	retry, audit repairScan
	ready        [3][]string
	queued       map[string]bool
}

// All copy jobs run serially. Pace only their data stream, leaving
// foreground uploads, downloads and the queue lock out of the wait.
type repairReader struct {
	io.Reader
	rate  int64
	start time.Time
	bytes int64
}

func (q *queue) limitRepair(src io.Reader) io.Reader {
	if q.repair.bytesPerSecond == 0 {
		return src
	}
	return &repairReader{Reader: src, rate: q.repair.bytesPerSecond, start: time.Now()}
}

func (r *repairReader) Read(buf []byte) (int, error) {
	n, err := r.Reader.Read(buf[:min(len(buf), 1<<20)])
	r.bytes += int64(n)
	elapsed := time.Since(r.start)
	delay := time.Duration(float64(r.bytes)/float64(r.rate)*float64(time.Second)) - elapsed
	if delay >= 5*time.Millisecond {
		time.Sleep(delay)
	}
	// Discard accumulated credit after stalls rather than bursting.
	if delay < -time.Millisecond*50 {
		r.start = time.Now()
		r.bytes = 0
	}
	return n, err
}

func (q *queue) initRepair() {
	r := &q.repair
	r.devices = map[string]deviceState{}
	r.grace = map[string]time.Time{}
	r.scans = map[string]repairScan{}
	r.balance = map[string]uint64{}
	r.dirty = map[string]bool{}
	r.unavailable = map[string]bool{}
	r.queued = map[string]bool{}
	for name := range q.catalog.holders {
		if name != mainHolder {
			r.grace[name] = q.started.Add(disconnectGrace)
		}
	}
	q.syncTopologyLocked(q.started)
	// The catalogue is authoritative after a crash. Recover unfinished work
	// with a bounded cursor instead of persisting an unbounded queue of jobs.
	r.audit = repairScan{through: q.catalog.all.last}
}

func (q *queue) kickStorage() {
	select {
	case q.storageWake <- struct{}{}:
	default:
	}
}
func (q *queue) markChunkLocked(d string) {
	r := &q.repair
	if !r.dirty[d] {
		r.dirty[d] = true
		r.pending = append(r.pending, d)
		q.kickStorage()
	}
}

func (q *queue) holderChangedLocked(name string) {
	if n := q.holderWatermarkLocked(name); n != 0 {
		q.repair.scans[name] = repairScan{through: n}
	}
	q.kickStorage()
}

func (q *queue) dropStoreLocked(session string) {
	pool := q.stores[session]
	delete(q.stores, session)
	delete(q.checking, session)
	for {
		select {
		case c := <-pool:
			c.Close()
		default:
			return
		}
	}
}
func (q *queue) disconnectNodeLocked(session string, now time.Time) {
	p := q.nodes[session]
	delete(q.nodes, session)
	q.dropStoreLocked(session)
	if p.Storage {
		q.repair.grace[p.Name] = now.Add(disconnectGrace)
	}
	q.syncTopologyLocked(now)
}

// Recompute physical machine groups once per topology change. This also
// detects a change to *other* devices via overlapping hardware IDs.
func (q *queue) syncTopologyLocked(now time.Time) {
	r := &q.repair
	if r.devices == nil {
		return
	}
	machines := q.machines()
	next := map[string]deviceState{}
	for h, a := range q.Agents {
		if a.Maintenance || a.Drain || a.Machine != "" {
			next[h] = deviceState{rest: q.resting(h), drain: a.Drain, machine: "label:" + a.Machine}
		}
	}
	for id, p := range q.nodes {
		if p.Storage {
			h := p.Name
			if q.lastMachine == nil {
				q.lastMachine = map[string]string{}
			}
			q.lastMachine[h] = machines[h]
			next[h] = deviceState{session: id, online: true, machine: machines[h], drain: q.Agents[h].Drain, rest: q.resting(h), paused: q.Paused[h], shared: q.Shared[h]}
		}
	}
	for _, t := range q.chunkBuckets() {
		h := t.holder()
		next[h] = deviceState{online: true, machine: "device:" + h, drain: t.Drain, rest: q.resting(h), shared: t.Shared}
	}
	for h, v := range next {
		v.site = q.siteOf(h)
		next[h] = v
	}
	r.targets = [2]map[string]bool{{}, {}}
	for _, v := range next {
		if v.online && !v.drain && !v.rest && !v.paused {
			r.targets[0][v.machine] = true
			if v.shared {
				r.targets[1][v.machine] = true
			}
		}
	}
	for h, old := range r.devices {
		if _, ok := next[h]; !ok || old.online && !next[h].online {
			q.holderChangedLocked(h)
		}
	}
	for h, v := range next {
		if v.online {
			delete(r.grace, h)
		}
		if v != r.devices[h] {
			q.holderChangedLocked(h)
			if v.online && !v.drain && !v.paused && !v.rest {
				r.retry = repairScan{through: r.blocked.last}
				r.placement = repairScan{through: r.unplaced.last}
				q.holderChangedLocked(mainHolder)
			}
		}
	}
	for name, until := range r.grace {
		if !now.Before(until) {
			delete(r.grace, name)
			q.holderChangedLocked(name)
		}
	}
	r.devices = next
}

// planLocked is side-effect free. It is called both while prioritising a
// page and just before acting, as sessions and replica counts may change.
type repairPlan struct {
	copy     bool
	drop     []string
	forget   bool
	owner    string
	priority int
	retry    bool
	noTarget bool
	noSource bool
}

func (p repairPlan) actionable() bool { return p.copy || len(p.drop) > 0 || p.forget }

func (q *queue) planLocked(d string, now time.Time) repairPlan {
	b, ok := q.Blobs[d]
	if !ok || q.uploading[d] > 0 {
		return repairPlan{}
	}
	r := &q.repair
	need, used := q.catalog.need(d)
	if !used {
		if !b.Freed && now.Unix()-b.Created <= 600 {
			return repairPlan{retry: true}
		}
		// A copy on a device that is away stays in the catalogue: the device
		// deletes it when it returns, which plans its chunks again.
		p := repairPlan{priority: 2}
		for _, h := range b.Holders {
			v := r.devices[h]
			if h == mainHolder || strings.HasPrefix(h, s3HolderPrefix) || v.online && q.stores[v.session] != nil {
				p.drop = append(p.drop, h)
			}
		}
		p.forget = len(p.drop) == len(b.Holders)
		return p
	}
	// Count only independent computers. A reconnecting device cannot justify
	// deleting a good copy before its inventory has finished.
	var live, twins, drain, waiting []string
	local, checking := false, false
	machines := map[string]bool{}
	for _, h := range b.Holders {
		if h == mainHolder {
			local = true
			continue
		}
		v := r.devices[h]
		if !v.online {
			if !v.drain && (v.rest || now.Before(r.grace[h])) {
				m := v.machine
				if m == "" || m == "label:" {
					m = q.lastMachine[h]
				}
				if m == "" {
					m = "offline:" + h
				}
				waiting = append(waiting, m)
			}
			continue
		}
		if v.session != "" && (q.checking[v.session] || q.stores[v.session] == nil) {
			checking = true
		}
		if v.drain {
			drain = append(drain, h)
			continue
		}
		if machines[v.machine] {
			if q.sameFolder(h, live) {
				continue // one file under two names, not a spare copy
			}
			twins = append(twins, h)
			continue
		}
		machines[v.machine] = true
		live = append(live, h)
	}
	for _, m := range waiting {
		machines[m] = true
	}
	if !local && len(live)+len(drain) == 0 {
		return repairPlan{noSource: true}
	}
	wanted := max(1, need.replicas)
	if len(machines) < wanted && (local || len(live) > 0 || len(drain) > 0) {
		priority := 1
		if len(live) <= 1 {
			priority = 0
		}
		// A local buffer with one durable copy can be released even if there
		// is currently no eligible machine for another copy.
		if !local || len(live) == 0 || checking {
			targets := r.targets[0]
			if need.owner != "" {
				targets = r.targets[1]
			}
			// Few machines are already occupied. Avoid
			// trying the same impossible transfer once per chunk per minute.
			if len(targets) <= len(machines) {
				available := false
				for m := range targets {
					if !machines[m] {
						available = true
						break
					}
				}
				if !available {
					// Nowhere to put one more copy. A device being cleared
					// still gives up its copy when a good one stays elsewhere;
					// the missing copy waits for another computer.
					if len(drain) > 0 && len(live) > 0 && !checking {
						return repairPlan{drop: drain, priority: 2}
					}
					return repairPlan{noTarget: true}
				}
			}
			return repairPlan{copy: true, owner: need.owner, priority: priority}
		}
	}
	if checking {
		return repairPlan{}
	}
	// Enough copies, but side by side: one more goes to another place, and
	// the surplus leaves afterwards.
	if want := q.wantedSites(wanted); want > 1 && !local && len(live) > 0 {
		here := append(slices.Clone(live), drain...)
		for _, h := range b.Holders {
			if v := r.devices[h]; h != mainHolder && !v.online && !v.drain && (v.rest || now.Before(r.grace[h])) {
				here = append(here, h)
			}
		}
		if q.liveSites(here) < want && q.siteFree(here, need.owner, int(b.Size>>20)+1) {
			return repairPlan{copy: true, owner: need.owner, priority: 1}
		}
	}
	live = q.diverse(live)
	p := repairPlan{priority: 2}
	if local && len(live) > 0 {
		p.drop = append(p.drop, mainHolder)
	}
	if len(live) >= wanted {
		p.drop = append(p.drop, drain...)
		p.drop = append(p.drop, live[wanted:]...)
	}
	if len(live) > 0 {
		p.drop = append(p.drop, twins...)
	}
	return p
}

func (r *repairState) takePage(c *storageCatalog) []string {
	var page []string
	take := func(x *chunkIndex, cur *repairScan, limit int) {
		if cur.through == 0 {
			return
		}
		ds, next := x.page(cur.after, cur.through, limit)
		page = append(page, ds...)
		cur.after = next
		if next == 0 {
			cur.through = 0
		}
	}
	for _, d := range r.pending[:min(len(r.pending), repairPage)] {
		page = append(page, d)
		delete(r.dirty, d)
	}
	r.pending = r.pending[len(page):]
	for h, cur := range r.scans {
		take(c.holders[h], &cur, repairPage)
		if cur.through == 0 {
			delete(r.scans, h)
		} else {
			r.scans[h] = cur
		}
		break
	}
	take(&r.blocked, &r.retry, repairPage)
	take(&r.unplaced, &r.placement, repairPage)
	take(&c.all, &r.audit, repairPage)
	return page
}

func (r *repairState) more() bool {
	return len(r.pending)+len(r.scans)+len(r.queued) > 0 || r.audit.through != 0 || r.retry.through != 0 || r.placement.through != 0
}

func (q *queue) planPageLocked(now time.Time) {
	r := &q.repair
	if len(r.queued) >= repairPage {
		return
	}
	for _, d := range r.takePage(q.catalog) {
		if r.queued[d] {
			continue
		}
		p := q.planLocked(d, now)
		if p.noSource {
			r.unavailable[d] = true
		} else {
			delete(r.unavailable, d)
		}
		if p.noTarget {
			r.unplaced.add(d)
		} else {
			r.unplaced.remove(d)
		}
		if p.retry {
			r.blocked.add(d)
		} else if !p.actionable() {
			r.blocked.remove(d)
		}
		if p.actionable() {
			r.ready[p.priority] = append(r.ready[p.priority], d)
			r.queued[d] = true
		}
	}
}

func (r *repairState) pop() string {
	for i, list := range r.ready {
		if len(list) > 0 {
			r.ready[i] = list[1:]
			delete(r.queued, list[0])
			return list[0]
		}
	}
	return ""
}

// drainedLocked lists copies on devices being cleared that may go because a
// confirmed copy stays on a device in service.
func (q *queue) drainedLocked(d string) []string {
	var drain []string
	safe := false
	for _, h := range q.Blobs[d].Holders {
		v := q.repair.devices[h]
		if h == mainHolder || !v.online {
			continue
		}
		if v.drain {
			drain = append(drain, h)
		} else if v.session == "" || !q.checking[v.session] && q.stores[v.session] != nil {
			safe = true
		}
	}
	if !safe || q.uploading[d] > 0 {
		return nil
	}
	return drain
}

// sameFolder tells whether two devices of one computer may serve one folder,
// where deleting "the second copy" would delete the only one. Agents without
// a number of their folder get the benefit of the doubt. Called with q locked.
func (q *queue) sameFolder(h string, others []string) bool {
	id := q.nodes[q.repair.devices[h].session].StoreID
	return slices.ContainsFunc(others, func(o string) bool {
		v := q.repair.devices[o]
		if v.machine != q.repair.devices[h].machine {
			return false
		}
		other := q.nodes[v.session].StoreID
		return id == "" || other == "" || id == other
	})
}

// confirmKept asks the devices that keep a chunk whether they really have it,
// before other copies are deleted. A device that has just died, or an agent
// started again under another name, looks connected for half a minute.
func (q *queue) confirmKept(d string, drop []string) error {
	q.Lock()
	kept := 0
	var sessions []string
	for _, h := range q.Blobs[d].Holders {
		v := q.repair.devices[h]
		switch {
		case h == mainHolder || slices.Contains(drop, h) || !v.online || v.drain:
		case v.session == "":
			kept++ // a bucket
		default:
			sessions = append(sessions, v.session)
		}
	}
	q.Unlock()
	for _, s := range sessions {
		if err := q.hasCopy(s, d); err != nil {
			return fmt.Errorf("лишняя копия не удалена, другая не подтверждена: %w", err)
		}
		kept++
	}
	if kept == 0 {
		return errors.New("лишняя копия не удалена: других нет в сети")
	}
	return nil
}

// hasCopy reads one byte of a chunk from a device.
func (q *queue) hasCopy(session, d string) error {
	c, err := q.storeConn(session, 5*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "GET %s 0 1\n", d)
	line, err := readLine(c)
	if err == nil && line != "OK 1" {
		err = errors.New(line)
	}
	return err
}

func (q *queue) executeRepair(d string, now time.Time) error {
	q.Lock()
	p := q.planLocked(d, now)
	if p.noTarget {
		q.repair.unplaced.add(d)
	}
	q.Unlock()
	full := false
	if p.copy {
		err := q.copyBlob(d, p.owner)
		if !errors.Is(err, errNoPlace) {
			return err
		}
		// The other devices are full: as above, a cleared device lets go.
		q.Lock()
		p = repairPlan{drop: q.drainedLocked(d)}
		q.Unlock()
		if full = len(p.drop) > 0; !full {
			return err
		}
	}
	if !p.forget && len(p.drop) > 0 {
		q.Lock()
		_, used := q.catalog.need(d)
		q.Unlock()
		if used {
			if err := q.confirmKept(d, p.drop); err != nil {
				return err
			}
		}
	}
	var failure error
	for _, h := range p.drop {
		q.Lock()
		current := q.planLocked(d, now).drop
		if full {
			current = q.drainedLocked(d)
		}
		q.Unlock()
		if !slices.Contains(current, h) {
			continue
		}
		if err := q.deleteOn(h, d); err != nil {
			failure = err
			continue
		}
		q.Lock()
		err := q.applyInventoryLocked(h, nil, []string{d})
		q.Unlock()
		if err != nil {
			return err
		}
	}
	if p.forget && failure == nil {
		q.Lock()
		defer q.Unlock()
		if b, ok := q.Blobs[d]; ok && len(b.Holders) == 0 && q.planLocked(d, now).forget && !fileExists(q.mainBlob(d)) {
			db := q.database
			db.stageBlob(d, nil)
			forgetSealed(&db, d)
			// An inventory listed before the deletion may still name it.
			r := &q.repair
			if r.forgotten == nil {
				r.forgotten = map[string]time.Time{}
			}
			r.forgotten[d] = now
			return q.save(db)
		}
	}
	return failure
}

// One worker per Main, one transfer at a time. Never hold the queue
// lock across a tunnel, local file transfer or S3 request.
func (q *queue) repairBatch(now time.Time) (bool, int) {
	r := &q.repair
	r.worker.Lock()
	defer r.worker.Unlock()
	q.Lock()
	q.planPageLocked(now)
	q.Unlock()
	count := 0
	for range repairBatchSize {
		q.Lock()
		d := r.pop()
		q.Unlock()
		if d == "" {
			break
		}
		count++
		err := q.executeRepair(d, now)
		q.Lock()
		if err != nil {
			if r.blocked.pos[d] == 0 {
				log.Printf("storage: %.12s: %v", d, err)
			}
			r.blocked.add(d)
		} else {
			r.blocked.remove(d)
		}
		q.Unlock()
	}
	q.Lock()
	defer q.Unlock()
	return r.more(), count
}

// A synchronous maintenance pass, also used by the integration tests.
func (q *queue) repairStorage(now time.Time) {
	q.Lock()
	q.adoptBuffered()
	q.expireStorage(now)
	q.syncTopologyLocked(now)
	q.pruneArtifacts()
	q.refreshReferencesLocked()
	q.Unlock()
	q.repairBatch(now)
}

func (q *queue) storageLoop() { q.runStorage(context.Background()) }

func (q *queue) runStorage(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	minute := time.NewTicker(time.Minute)
	defer minute.Stop()
	q.bufferDirty.Store(true)
	q.kickStorage()
	rounds := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-q.storageWake:
		case now := <-tick.C:
			q.Lock()
			q.syncTopologyLocked(now) // maintenance and disconnect deadlines
			q.Unlock()
			q.runS3Ops(now)
		case now := <-minute.C:
			q.Lock()
			q.expireStorage(now)
			q.pruneArtifacts()
			q.refreshReferencesLocked()
			r := &q.repair
			maps.DeleteFunc(r.forgotten, func(_ string, at time.Time) bool { return now.Sub(at) > unknownAge })
			if r.retry.through == 0 {
				r.retry = repairScan{through: r.blocked.last}
			}
			rounds++
			if rounds%(24*60) == 0 && r.audit.through == 0 {
				r.audit = repairScan{through: q.catalog.all.last}
			}
			every, copies := q.scrubEvery(), q.scrubCopies()
			q.Unlock()
			q.refreshSources(now)
			q.dropPrograms(now)
			if every > 0 && rounds%every == 0 {
				go q.scrub(now, copies)
			}
			q.resealSome(4)
			q.resealModules(4)
			q.balanceOnce()
			if q.surveying.CompareAndSwap(false, true) {
				go func() {
					defer q.surveying.Store(false)
					q.surveyDevices(now)
				}()
			}
		}
		if q.bufferDirty.Swap(false) {
			q.Lock()
			q.adoptBuffered()
			q.Unlock()
		}
		more, ops := q.repairBatch(time.Now())
		if more {
			// Leave time for user traffic between pages, even during mass loss.
			pause := 10 * time.Millisecond
			if ops > 0 {
				pause = 100 * time.Millisecond
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(pause):
			}
			q.kickStorage()
		}
	}
}

// Balance only when there are no outstanding urgent repairs. Recheck
// independent, confirmed destinations before retiring the old copy.
func (q *queue) balanceOnce() {
	q.Lock()
	if q.repair.more() {
		q.Unlock()
		return
	}
	from, ds := q.balanceJobs()
	q.Unlock()
	for _, d := range ds {
		q.Lock()
		need, ok := q.catalog.need(d)
		q.Unlock()
		if !ok || q.copyBlob(d, need.owner) != nil {
			continue
		}
		q.Lock()
		need, ok = q.catalog.need(d)
		machines := map[string]bool{}
		for _, h := range q.Blobs[d].Holders {
			v := q.repair.devices[h]
			if h != from && v.online && !v.drain && !q.checking[v.session] {
				machines[v.machine] = true
			}
		}
		safe := ok && len(machines) >= max(1, need.replicas)
		q.Unlock()
		if safe && q.confirmKept(d, []string{from}) == nil && q.deleteOn(from, d) == nil {
			q.dropHolder(d, from)
		}
	}
}
