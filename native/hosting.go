package main

// Hosting runs long-lived services (web apps, APIs, static sites) on agents
// started with -allow-hosting. Main places replicas on distinct devices,
// moves them when a device disappears or a replica keeps crashing, and proxies
// HTTP and WebSocket traffic to the replica with the lowest latency. A device
// that Main can reach directly is used without a tunnel; any other device keeps
// a pool of outgoing tunnel connections, so it needs no open ports.

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	tunnelPool          = 16
	replicaStartTimeout = 90 * time.Second
	avoidFor            = 5 * time.Minute
	probeEvery          = time.Minute
)

var serviceName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// Quota limits what an invited user may use. Unlimited (-1) lifts a limit,
// zero forbids the resource.
type Quota struct {
	// Access lists the sections open to the user: "hosting", "compute".
	Access []string `json:",omitempty"`
	// CPU, MiB and DiskMiB form one pool shared by the guaranteed resources
	// of project copies and by running tasks.
	CPU, MiB int
	DiskMiB  int `json:",omitempty"`
	// Hosting: projects, copies of all projects, domains, build minutes a day.
	Services, Replicas    int
	Domains, BuildMinutes int
	// Computation: tasks in the queue at once, CPU-hours in 24 hours, own
	// programs (uploaded code and WebAssembly modules), the GPU.
	Tasks    int `json:",omitempty"`
	CPUHours int `json:",omitempty"`
	// StorageMiB is the size of the user's files in the cluster storage.
	StorageMiB int  `json:",omitempty"`
	Programs   bool `json:",omitempty"`
	GPU        bool `json:",omitempty"`
}

// Unlimited marks a quota field without a limit.
const Unlimited = -1

func (u Quota) fits(limit Quota) bool {
	within := func(used, max int) bool { return max == Unlimited || used <= max }
	return within(u.Services, limit.Services) && within(u.Replicas, limit.Replicas) && within(u.CPU, limit.CPU) &&
		within(u.MiB, limit.MiB) && within(u.DiskMiB, limit.DiskMiB) && within(u.Domains, limit.Domains)
}

// Service is a long-running program. Resources apply to each replica; CPU 0
// means no guaranteed CPU, which suits mostly idle web apps.
type Service struct {
	ID, Name, Owner, Kind         string
	Module, File, Command, Health string
	Env                           map[string]string `json:",omitempty"`
	Resources
	Replicas         int
	Stopped          bool
	Created, Updated int64
	// Revision changes with new code or settings; agents restart in place.
	Revision int `json:",omitempty"`
	// MaxReplicas above Replicas lets placement add copies while there is room.
	MaxReplicas int `json:",omitempty"`
	// Sleep stops all replicas after a quiet period; a request wakes them.
	Sleep bool `json:",omitempty"`
	// SPA serves index.html for unknown paths of a static site.
	SPA bool `json:",omitempty"`
	// Dir is the folder inside the code archive to run or serve.
	Dir string `json:",omitempty"`
	// Project and Deployment link services managed by a project.
	Project    string `json:",omitempty"`
	Deployment string `json:",omitempty"`
	Preview    bool   `json:",omitempty"`
	// OS pins built apps to the system they were built for.
	OS string `json:",omitempty"`
	// DiskMiB is disk space each copy needs (data, uploads, caches).
	DiskMiB int `json:",omitempty"`
	Container
	// Disks survive versions, Secrets are IDs by variable; SecretRev restarts
	// the copies when a value changes.
	Disks     []diskRef         `json:",omitempty"`
	Secrets   map[string]string `json:",omitempty"`
	SecretRev string            `json:",omitempty"`
	// Scale decides how many copies between Replicas and MaxReplicas run.
	Scale Scale
}

// Scale is the autoscaling policy of a service. With Mode "" copies above
// the minimum fill free room; with Mode "load" Main adds a copy when traffic
// per copy exceeds a target and removes one after a quiet cooldown.
type Scale struct {
	Mode        string  `json:",omitempty"`
	RPS         float64 `json:",omitempty"` // requests per second per copy
	Concurrency int     `json:",omitempty"` // simultaneous requests per copy
	CooldownMin int     `json:",omitempty"` // minutes of low load before a copy is removed
}

const defaultCooldown = 5 * time.Minute

// validScale fills defaults and checks limits.
func validScale(c *Scale) error {
	switch c.Mode {
	case "":
		*c = Scale{}
		return nil
	case "load":
	default:
		return bad("Режим масштабирования: по свободным ресурсам или по нагрузке")
	}
	if c.RPS < 0 || c.RPS > 1e6 || c.Concurrency < 0 || c.Concurrency > 100000 || c.CooldownMin < 0 || c.CooldownMin > 1440 {
		return bad("Цели масштабирования: до 1 000 000 запросов в секунду, до 100 000 одновременных запросов, задержка уменьшения до 1440 минут")
	}
	if c.RPS == 0 && c.Concurrency == 0 {
		c.Concurrency = 10
	}
	if c.CooldownMin == 0 {
		c.CooldownMin = int(defaultCooldown / time.Minute)
	}
	return nil
}

const sleepAfter = 15 * time.Minute

type Tenant struct {
	ID, Name, Key string
	Quota
	Suspended bool
	Created   int64
	Invite    string `json:",omitempty"`
	// Roles are IDs of the user's roles.
	Roles []string `json:",omitempty"`
	// Security: the user's own second factor and access tokens.
	Security AdminSecurity `json:",omitzero"`
}

type Invite struct {
	ID, Hash, Note string
	Quota
	Expires, Created int64
	Uses, MaxUses    int
	Roles            []string `json:",omitempty"`
}

type replica struct {
	ID, Service, Session string
	State, Error, Log    string
	Port, Restarts       int
	Since                time.Time
	// Draining replicas keep serving until their replacement runs.
	Draining bool
	// Revision of the service this replica runs.
	Revision int
	// Served: the copy ran and has not restarted since. It still gets
	// requests while its health checks fail and no other copy is up.
	Served bool
}

type hostInfo struct {
	Secret, Public, Observed string
	Listen                   int
	Direct                   string // host:port verified from Main
	DirectRTT, TunnelRTT     time.Duration
	Checked                  time.Time
	Probing                  bool
	tunnels                  chan net.Conn
	// tunnelAt is when a tunnel last arrived, in Unix seconds; gateways use
	// it to tell a busy device from one that is gone.
	tunnelAt atomic.Int64
}

type serviceTraffic struct {
	bytes              uint64 // with edgeOnly: sent since the last report
	Requests, Failures uint64
	// Active requests now and their peak since the last sample.
	Active, Peak int
	// Smoothed requests per second and peak concurrency.
	Rate, Load float64
	served     time.Time // the last request a copy answered
	// Desired copies under the load policy; 0 until the first sample.
	Desired int
	// gateways holds the peaks independent gateways reported since the last
	// sample: each sees only its own visitors.
	gateways map[string]int
	last     uint64
	at, low  time.Time
}

// failed counts a request no copy answered. The service may have been
// deleted meanwhile, and its counters with it.
func (q *queue) failed(id string) {
	q.Lock()
	defer q.Unlock()
	if t := q.traffic[id]; t != nil {
		t.Failures++
	}
}

// autoscale samples traffic every tick and updates the desired number of
// copies of services that follow load. Called with q locked.
func (q *queue) autoscale(now time.Time) {
	const alpha = 0.5 // weight of the newest 5-second sample
	for i := range q.Services {
		s := &q.Services[i]
		t := q.traffic[s.ID]
		if t == nil {
			t = &serviceTraffic{}
			q.traffic[s.ID] = t
		}
		if !t.at.IsZero() {
			if dt := now.Sub(t.at).Seconds(); dt > 0 {
				t.Rate += alpha * (float64(t.Requests-t.last)/dt - t.Rate)
				peak := t.Peak
				for _, n := range t.gateways {
					peak += n
				}
				t.Load += alpha * (float64(peak) - t.Load)
			}
		}
		t.last, t.at, t.Peak = t.Requests, now, t.Active
		clear(t.gateways)
		lo, hi := s.Replicas, max(s.Replicas, s.MaxReplicas)
		if s.Scale.Mode != "load" {
			t.Desired, t.low = 0, time.Time{}
			continue
		}
		if t.Desired == 0 {
			// After a restart of Main keep the copies that already run.
			for _, r := range q.replicas {
				if r.Service == s.ID && !r.Draining {
					t.Desired++
				}
			}
		}
		need := lo
		if s.Scale.RPS > 0 {
			need = max(need, int(math.Ceil(t.Rate/s.Scale.RPS-0.05)))
		}
		if s.Scale.Concurrency > 0 {
			need = max(need, int(math.Ceil(t.Load/float64(s.Scale.Concurrency)-0.05)))
		}
		need = min(need, hi)
		cur := min(max(t.Desired, lo), hi)
		cooldown := time.Duration(max(1, s.Scale.CooldownMin)) * time.Minute
		switch {
		case need > cur:
			log.Printf("service %s: scaling up to %d copies (%.1f req/s, %.1f concurrent)", s.Name, need, t.Rate, t.Load)
			cur, t.low = need, time.Time{}
		case need < cur:
			if t.low.IsZero() {
				t.low = now
			} else if now.Sub(t.low) >= cooldown {
				cur--
				t.low = now
				log.Printf("service %s: scaling down to %d copies", s.Name, cur)
			}
		default:
			t.low = time.Time{}
		}
		t.Desired = cur
	}
}

// replicaSpec tells an agent what to run.
type replicaSpec struct {
	ID, Service, Name, Kind       string
	Module, File, Command, Health string
	Prefix                        string
	Env                           map[string]string `json:",omitempty"`
	Resources
	Revision int
	Dir      string `json:",omitempty"`
	SPA      bool   `json:",omitempty"`
	// Strip removes a single top-level folder when unpacking (git archives).
	Strip bool `json:",omitempty"`
	Container
	Disks []diskRef `json:",omitempty"`
}

type replicaReport struct {
	ID, Service, State, Error, Log string
	Port, Restarts, Revision       int
}

type hostSync struct {
	Name, Session, Secret, Public string
	Listen, RTTMS, WaitMS         int
	Replicas                      []replicaReport
}

// sameSpecs tells a waiting sync that the agent already runs what it should.
func sameSpecs(specs []replicaSpec, reports []replicaReport) bool {
	if len(specs) != len(reports) {
		return false
	}
	for _, s := range specs {
		if !slices.ContainsFunc(reports, func(r replicaReport) bool { return r.ID == s.ID && r.Revision == s.Revision }) {
			return false
		}
	}
	return true
}

func (q *queue) service(id string) *Service {
	for i := range q.Services {
		if q.Services[i].ID == id {
			return &q.Services[i]
		}
	}
	return nil
}
func (q *queue) serviceByName(name string) *Service {
	for i := range q.Services {
		if q.Services[i].Name == name {
			return &q.Services[i]
		}
	}
	return nil
}
func (q *queue) tenant(id string) *Tenant {
	for i := range q.Tenants {
		if q.Tenants[i].ID == id {
			return &q.Tenants[i]
		}
	}
	return nil
}
func (q *queue) suspended(owner string) bool {
	if owner == "" {
		return false
	}
	t := q.tenant(owner)
	return t == nil || t.Suspended
}

// reserved sums the resources held by service replicas on a device.
func (q *queue) reserved(session string) Resources {
	var r Resources
	for _, rep := range q.replicas {
		if rep.Session == session {
			if s := q.service(rep.Service); s != nil {
				r.CPU += s.CPU
				r.MiB += s.MiB
			}
		}
	}
	if name := q.nodes[session].Name; name != "" {
		for _, d := range q.DBs {
			if d.Device == name && !d.Stopped {
				r.CPU += d.CPU
				r.MiB += d.MiB
			}
		}
	}
	return r
}

// reservedDisk sums disk held on a device by running tasks and service copies.
func (q *queue) reservedDisk(session string) int {
	n := 0
	if name := q.nodes[session].Name; name != "" {
		n += q.catalog.stored[name]
		for _, d := range q.Disks {
			if d.Device == name {
				n += d.MiB
			}
		}
		for _, d := range q.DBs {
			if d.Device == name {
				n += d.DiskMiB
			}
		}
	}
	for _, i := range q.leased(session) {
		n += q.Jobs[i].DiskMiB
	}
	for _, r := range q.replicas {
		if r.Session == session {
			if s := q.service(r.Service); s != nil {
				n += s.DiskMiB
			}
		}
	}
	return n
}

// diskFits tells whether a service copy's disk fits on a device.
func (q *queue) diskFits(s *Service, session string, extra int) bool {
	if s.DiskMiB == 0 {
		return true
	}
	p := q.nodes[session]
	return s.DiskMiB <= p.DiskMiB-q.reservedDisk(session)+extra && s.DiskMiB <= p.FreeDiskMiB+extra
}

// free is what a device can still give: offered minus tasks minus services.
func (q *queue) free(session string) Resources {
	p := q.nodes[session]
	f := p.Resources
	for _, i := range q.leased(session) {
		f.CPU -= q.Jobs[i].CPU
		f.MiB -= q.Jobs[i].MiB
	}
	held := q.reserved(session)
	f.CPU -= held.CPU
	f.MiB -= held.MiB
	return f
}

func (q *queue) dropHost(session string) {
	h := q.hosts[session]
	if h == nil {
		return
	}
	delete(q.hosts, session)
	for {
		select {
		case c := <-h.tunnels:
			c.Close()
		default:
			return
		}
	}
}

// hostAllowed tells whether a device may run a service at all.
func (q *queue) hostAllowed(s *Service, p presence) bool {
	return p.Hosting && !q.Paused[p.Name] && (s.Owner == "" || q.Shared[p.Name]) && (s.OS == "" || s.OS == p.OS) &&
		(s.Builder == "" || slices.Contains(p.Builders, s.Builder)) && (s.Device == "" || s.Device == p.Name) &&
		(!q.RequireDiskCrypt || p.DiskCrypt == "on") && (p.Level >= 13 || len(s.Disks) == 0 && len(s.Secrets) == 0 && !s.Worker && s.HealthCmd == "" && s.Cmd == "") &&
		(len(s.Secrets) == 0 || q.Agents[p.Name].Trusted) && !q.disksBusy(s) && !q.hostRests(p)
}

// hostRests: the owner's rules cover project copies too.
func (q *queue) hostRests(p presence) bool {
	r := q.Agents[p.Name].Rules
	return r != nil && r.Hosting && q.taskRest(p.Node, time.Now()).Code != ""
}

// bestHost picks a device for one more replica of s. It balances latency to
// Main (a direct route beats a tunnel) against packing: the tightest memory fit
// wins among similar routes, which leaves larger holes for larger services.
// Replicas of one service never share a device.
func (q *queue) bestHost(s *Service, taken []*replica, now time.Time, skip string) string {
	best, bestScore := "", 0.0
	for session, p := range q.nodes {
		if session == skip || !q.hostAllowed(s, p) || q.avoid[s.ID+"/"+p.Name].After(now) {
			continue
		}
		if slices.ContainsFunc(taken, func(r *replica) bool { return r.Session == session }) {
			continue
		}
		free := q.free(session)
		if !s.Resources.fits(free) || !q.diskFits(s, session, 0) {
			continue
		}
		score := q.routeCost(session) + float64(free.MiB-s.MiB)/32
		if slices.ContainsFunc(taken, func(r *replica) bool { return q.machineOf(q.nodes[r.Session].Name) == q.machineOf(p.Name) }) {
			score += 1e6 // another computer if there is one
		}
		if best == "" || score < bestScore || score == bestScore && session < best {
			best, bestScore = session, score
		}
	}
	return best
}

// routeCost estimates the latency in milliseconds from Main to a device.
func (q *queue) routeCost(session string) float64 {
	if h := q.hosts[session]; h != nil {
		if h.Direct != "" {
			return float64(h.DirectRTT.Microseconds()) / 1000
		}
		if h.TunnelRTT > 0 {
			return 20 + float64(h.TunnelRTT.Microseconds())/1000
		}
	}
	return 200
}

// wanted returns the minimum and maximum replica counts right now.
func (q *queue) wanted(s *Service, now time.Time) (int, int) {
	if s.Stopped || q.suspended(s.Owner) {
		return 0, 0
	}
	if s.Sleep && now.Sub(q.lastHit[s.ID]) > q.sleepAfter() {
		return 0, 0
	}
	hi := max(s.Replicas, s.MaxReplicas)
	if s.Scale.Mode == "load" {
		desired := s.Replicas
		if t := q.traffic[s.ID]; t != nil {
			desired = max(desired, t.Desired)
		}
		hi = min(hi, desired)
	}
	return s.Replicas, hi
}

// placeServices keeps every service at its replica count.
//
//  1. Replicas on lost devices, failed ones and ones that never started are
//     dropped (the device is avoided for a while).
//  2. Every service gets its minimum, largest memory first, production before
//     previews (first-fit decreasing packs small devices well).
//  3. When a minimum cannot be met, room is made: optional copies are removed,
//     previews are put to sleep for production, and replicas of other services
//     move to devices with space. A moved replica keeps serving (draining)
//     until its replacement runs, so nothing goes down.
//  4. Remaining capacity is filled with optional copies (MaxReplicas).
func (q *queue) placeServices(now time.Time) {
	changed := false
	live := map[string][]*replica{} // non-draining replicas per service
	for id, r := range q.replicas {
		s := q.service(r.Service)
		p, online := q.nodes[r.Session]
		stuck := r.State == "assigned" && now.Sub(r.Since) > replicaStartTimeout
		if s == nil || !online || !p.Hosting || s.Device != "" && s.Device != p.Name || q.disksBusy(s) && q.keepStates[s.Disks[0].ID].Working == "" || q.hostRests(p) && q.Agents[p.Name].Rules.Stop || len(s.Secrets) > 0 && !q.Agents[p.Name].Trusted || s.Owner != "" && !q.Shared[p.Name] || r.State == "failed" || stuck {
			if online && s != nil && (r.State == "failed" || stuck) {
				q.avoid[s.ID+"/"+p.Name] = now.Add(avoidFor)
				log.Printf("service %s: moving replica away from %s (%s)", s.Name, p.Name, r.State)
			}
			delete(q.replicas, id)
			changed = true
			continue
		}
		if !r.Draining {
			live[r.Service] = append(live[r.Service], r)
		}
	}
	for k, until := range q.avoid {
		if until.Before(now) {
			delete(q.avoid, k)
		}
	}
	// Draining replicas leave once enough replacements run, or after 3 minutes.
	for id, r := range q.replicas {
		if !r.Draining {
			continue
		}
		s := q.service(r.Service)
		lo, _ := q.wanted(s, now)
		running := 0
		for _, o := range live[r.Service] {
			if o.State == "running" {
				running++
			}
		}
		if running >= lo || now.Sub(r.Since) > 3*time.Minute {
			delete(q.replicas, id)
			changed = true
		}
	}
	// New code or settings roll out without downtime: a fresh replica starts
	// next to the old one, which drains once the new one runs. Without room
	// the replica restarts in place.
	for _, list := range live {
		for _, r := range slices.Clone(list) {
			sv := q.service(r.Service)
			if r.Revision == sv.Revision {
				continue
			}
			if sv.Volume != "" || len(sv.Disks) > 0 {
				r.Revision = sv.Revision // the old copy must stop writing first
				changed = true
				continue
			}
			others := slices.DeleteFunc(slices.Clone(live[sv.ID]), func(x *replica) bool { return x.ID == r.ID })
			if host := q.bestHost(sv, others, now, ""); host != "" && r.State == "running" {
				n := &replica{ID: rand.Text(), Service: sv.ID, Session: host, State: "assigned", Since: now, Revision: sv.Revision}
				q.replicas[n.ID] = n
				r.Draining, r.Since = true, now
				live[sv.ID] = append(others, n)
			} else {
				r.Revision = sv.Revision
			}
			changed = true
		}
	}
	order := make([]*Service, 0, len(q.Services))
	for i := range q.Services {
		order = append(order, &q.Services[i])
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if a.Preview != b.Preview {
			return !a.Preview
		}
		if a.MiB != b.MiB {
			return a.MiB > b.MiB
		}
		return a.Name < b.Name
	})
	// Scale down first so freed room is available to everyone.
	for _, s := range order {
		_, hi := q.wanted(s, now)
		have := live[s.ID]
		sort.Slice(have, func(a, b int) bool { return have[a].Since.After(have[b].Since) })
		for len(have) > hi {
			delete(q.replicas, have[0].ID)
			have = have[1:]
			changed = true
		}
		live[s.ID] = have
	}
	for _, s := range order {
		lo, _ := q.wanted(s, now)
		for len(live[s.ID]) < lo {
			session := q.bestHost(s, live[s.ID], now, "")
			if session == "" && q.makeRoom(s, live, now) {
				changed = true
				session = q.bestHost(s, live[s.ID], now, "")
			}
			if session == "" {
				break
			}
			r := &replica{ID: rand.Text(), Service: s.ID, Session: session, State: "assigned", Since: now, Revision: s.Revision}
			q.replicas[r.ID] = r
			live[s.ID] = append(live[s.ID], r)
			changed = true
		}
	}
	// Copies requested by load come before copies that only fill free room,
	// and may replace them.
	extra := slices.Clone(order)
	sort.SliceStable(extra, func(i, j int) bool { return extra[i].Scale.Mode == "load" && extra[j].Scale.Mode != "load" })
	for _, s := range extra {
		_, hi := q.wanted(s, now)
		for len(live[s.ID]) < hi {
			session := q.bestHost(s, live[s.ID], now, "")
			if session == "" && s.Scale.Mode == "load" && q.makeRoomFor(s, live, now, true) {
				changed = true
				session = q.bestHost(s, live[s.ID], now, "")
			}
			if session == "" {
				break
			}
			r := &replica{ID: rand.Text(), Service: s.ID, Session: session, State: "assigned", Since: now, Revision: s.Revision}
			q.replicas[r.ID] = r
			live[s.ID] = append(live[s.ID], r)
			changed = true
		}
	}
	if changed {
		q.notify()
	}
}

// makeRoom frees a device for one replica of s. It returns true when it
// removed or started moving something; the replica fits right away when only
// optional copies or sleeping previews were removed, or once moves finish.
func (q *queue) makeRoom(s *Service, live map[string][]*replica, now time.Time) bool {
	return q.makeRoomFor(s, live, now, false)
}

// makeRoomFor with extra only removes copies that fill free room, for a copy
// requested by load.
func (q *queue) makeRoomFor(s *Service, live map[string][]*replica, now time.Time, extra bool) bool {
	type option struct {
		session string
		evict   []*replica // removed at once
		move    []*replica // replaced elsewhere first
	}
	var best *option
	for session, p := range q.nodes {
		if !q.hostAllowed(s, p) || q.avoid[s.ID+"/"+p.Name].After(now) || slices.ContainsFunc(live[s.ID], func(r *replica) bool { return r.Session == session }) {
			continue
		}
		if s.CPU > p.CPU || s.MiB > p.MiB || s.DiskMiB > p.DiskMiB {
			continue
		}
		free := q.free(session)
		var cand []*replica
		for _, r := range q.replicas {
			if r.Session == session && !r.Draining && r.Service != s.ID {
				cand = append(cand, r)
			}
		}
		sort.Slice(cand, func(i, j int) bool { return q.service(cand[i].Service).MiB > q.service(cand[j].Service).MiB })
		opt := option{session: session}
		freedDisk := 0
		for _, r := range cand {
			if s.Resources.fits(free) && q.diskFits(s, session, freedDisk) {
				break
			}
			o := q.service(r.Service)
			lo, _ := q.wanted(o, now)
			switch {
			case extra:
				if o.Scale.Mode == "load" || len(live[o.ID]) <= lo {
					continue
				}
				opt.evict = append(opt.evict, r)
			case len(live[o.ID]) > lo, o.Preview && !s.Preview:
				opt.evict = append(opt.evict, r) // optional copy or a preview giving way
			case !o.Preview || s.Preview:
				if q.bestHost(o, live[o.ID], now, session) == "" {
					continue
				}
				opt.move = append(opt.move, r)
			default:
				continue
			}
			free.CPU += o.CPU
			free.MiB += o.MiB
			freedDisk += o.DiskMiB
		}
		if !s.Resources.fits(free) || !q.diskFits(s, session, freedDisk) {
			continue
		}
		if best == nil || len(opt.move) < len(best.move) || len(opt.move) == len(best.move) && len(opt.evict) < len(best.evict) {
			o := opt
			best = &o
		}
	}
	if best == nil {
		return false
	}
	for _, r := range best.evict {
		delete(q.replicas, r.ID)
		live[r.Service] = slices.DeleteFunc(live[r.Service], func(x *replica) bool { return x.ID == r.ID })
	}
	for _, r := range best.move {
		o := q.service(r.Service)
		target := q.bestHost(o, live[o.ID], now, best.session)
		if target == "" {
			continue
		}
		n := &replica{ID: rand.Text(), Service: o.ID, Session: target, State: "assigned", Since: now, Revision: o.Revision}
		q.replicas[n.ID] = n
		r.Draining, r.Since = true, now
		live[o.ID] = append(slices.DeleteFunc(live[o.ID], func(x *replica) bool { return x.ID == r.ID }), n)
		log.Printf("service %s: moving a replica to make room for %s", o.Name, s.Name)
	}
	return true
}

func (q *queue) prefix(s *Service) string {
	if q.domain != "" {
		return ""
	}
	return "/s/" + s.Name
}

// sync exchanges replica state with an agent. Called with q locked.
func (q *queue) sync(m hostSync, observed string, now time.Time) []replicaSpec {
	h := q.hosts[m.Session]
	if h == nil {
		h = &hostInfo{tunnels: make(chan net.Conn, tunnelPool)}
		q.hosts[m.Session] = h
	}
	h.Secret, h.Public, h.Listen, h.Observed = m.Secret, m.Public, m.Listen, observed
	if m.RTTMS > 0 {
		h.TunnelRTT = time.Duration(m.RTTMS) * time.Millisecond
	}
	q.adopt(m.Session, m.Replicas, now)
	for _, rep := range m.Replicas {
		r := q.replicas[rep.ID]
		if r == nil || r.Session != m.Session {
			continue
		}
		if r.State != rep.State || r.Port != rep.Port || r.Restarts != rep.Restarts {
			q.notify()
		}
		if r.Restarts != rep.Restarts || rep.State == "restarting" || rep.State == "failed" {
			if r.Restarts != rep.Restarts || rep.State == "failed" && r.State != "failed" {
				q.countFail(r.Service, now)
			}
			r.Served = false
		}
		if rep.State == "running" {
			r.Served = true
		}
		r.State, r.Port, r.Restarts = rep.State, rep.Port, rep.Restarts
		r.Error = clip(rep.Error, 1024)
		r.Log = clip(rep.Log, 8192)
	}
	q.placeServices(now)
	var out []replicaSpec
	for _, r := range q.replicas {
		if r.Session != m.Session {
			continue
		}
		s := q.service(r.Service)
		env := s.Env
		if len(s.Secrets) > 0 {
			env = maps.Clone(s.Env)
			if env == nil {
				env = map[string]string{}
			}
			for name, id := range s.Secrets {
				if x := q.secretByID(id); x != nil {
					env[name] = q.seal.open(x.Value)
				}
			}
		}
		out = append(out, replicaSpec{ID: r.ID, Service: s.ID, Name: s.Name, Kind: s.Kind, Module: s.Module, File: s.File,
			Command: s.Command, Health: s.Health, Prefix: q.prefix(s), Disks: s.Disks, Env: env, Resources: s.Resources, Revision: r.Revision,
			Dir: s.Dir, SPA: s.SPA, Strip: s.Project != "", Container: s.Container})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[len(s)-n:], "")
}

// adopt re-registers replicas an agent still runs after Main restarted.
func (q *queue) adopt(session string, reports []replicaReport, now time.Time) {
	for _, a := range reports {
		if _, ok := q.replicas[a.ID]; ok {
			continue
		}
		s := q.service(a.Service)
		p, online := q.nodes[session]
		if s == nil || !online || s.Stopped || q.suspended(s.Owner) || !q.hostAllowed(s, p) {
			continue
		}
		n := 0
		for _, r := range q.replicas {
			if r.Service == s.ID {
				n++
			}
			if r.Service == s.ID && r.Session == session {
				n = s.Replicas // one replica per device
			}
		}
		if n >= s.Replicas {
			continue
		}
		q.replicas[a.ID] = &replica{ID: a.ID, Service: s.ID, Session: session, State: a.State, Port: a.Port, Restarts: a.Restarts, Since: now, Revision: a.Revision}
		q.notify()
	}
}

// probeTarget returns the address Main should test for direct access.
func (h *hostInfo) probeTarget() string {
	if h.Public != "" {
		return h.Public
	}
	if h.Listen > 0 && h.Observed != "" {
		return net.JoinHostPort(h.Observed, strconv.Itoa(h.Listen))
	}
	return ""
}

// probe checks from Main whether the device answers on its listener.
func (q *queue) probe(session, addr, secret string) {
	start := time.Now()
	ok := false
	if c, err := net.DialTimeout("tcp", addr, 3*time.Second); err == nil {
		c.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprintf(c, "PROBE %s\n", secret)
		line, _ := bufio.NewReader(c).ReadString('\n')
		ok = line == "ORBITA "+session+"\n"
		c.Close()
	}
	rtt := time.Since(start)
	q.Lock()
	defer q.Unlock()
	h := q.hosts[session]
	if h == nil {
		return
	}
	h.Probing = false
	h.Checked = time.Now()
	was := h.Direct
	if ok {
		h.Direct, h.DirectRTT = addr, rtt
	} else {
		h.Direct = ""
	}
	if was != h.Direct {
		q.notify()
	}
}

// route is one way to reach a replica.
type route struct {
	replica, session, direct, secret string
	rtt                              time.Duration
	tunnels                          chan net.Conn
	tunnelAt                         *atomic.Int64
}

func (q *queue) routes(s *Service) []route {
	var out []route
	fresh, running := false, false
	for _, r := range q.replicas {
		running = running || r.Service == s.ID && r.State == "running" && q.hosts[r.Session] != nil
	}
	for _, r := range q.replicas {
		fresh = fresh || r.Service == s.ID && r.State == "running" && !r.Draining
	}
	for _, r := range q.replicas {
		h := q.hosts[r.Session]
		if r.Service != s.ID || h == nil || r.State != "running" && (running || !r.Served) {
			continue
		}
		// Agents renew idle tunnels every 50 seconds. An empty pool of a
		// device in touch means a burst: the next tunnel is on its way.
		if q.edgeOnly && len(h.tunnels) == 0 && time.Now().Unix()-h.tunnelAt.Load() > 75 {
			continue
		}
		if r.Draining && fresh {
			continue // the new version already serves
		}
		rt := route{replica: r.ID, session: r.Session, secret: h.Secret, tunnels: h.tunnels, tunnelAt: &h.tunnelAt, rtt: 40*time.Millisecond + h.TunnelRTT}
		if h.Direct != "" {
			rt.direct, rt.rtt = h.Direct, h.DirectRTT
		}
		out = append(out, rt)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].rtt < out[j].rtt })
	// Spread equal routes so one device does not take every request.
	if len(out) > 1 && out[1].rtt-out[0].rtt < 3*time.Millisecond && time.Now().UnixNano()%2 == 0 {
		out[0], out[1] = out[1], out[0]
	}
	return out
}

type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufConn) Read(b []byte) (int, error) { return c.r.Read(b) }

// refusedError is the answer of a device that does not run the replica any
// more: its other tunnels would say the same.
type refusedError string

func (e refusedError) Error() string { return string(e) }

// handshake opens a replica stream on a raw connection.
func handshake(c net.Conn, line string) (net.Conn, error) {
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, line); err != nil {
		return nil, err
	}
	br := bufio.NewReader(c)
	reply, err := br.ReadString('\n')
	if err != nil {
		return nil, err
	}
	if reply != "OK\n" {
		return nil, refusedError(strings.TrimSpace(reply))
	}
	c.SetDeadline(time.Time{})
	return &bufConn{c, br}, nil
}

func dialRoute(ctx context.Context, rt route) (net.Conn, error) {
	if rt.direct != "" {
		d := net.Dialer{Timeout: 3 * time.Second}
		c, err := d.DialContext(ctx, "tcp", rt.direct)
		if err == nil {
			var bc net.Conn
			if bc, err = handshake(c, "OPEN "+rt.replica+" "+rt.secret+"\n"); err == nil {
				return bc, nil
			}
			c.Close()
		}
		if rt.tunnels == nil {
			return nil, err
		}
	}
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case c := <-rt.tunnels:
			bc, err := handshake(c, "OPEN "+rt.replica+"\n")
			if err == nil {
				return bc, nil
			}
			c.Close() // stale tunnel, try the next one
			if _, refused := err.(refusedError); refused {
				return nil, err
			}
		case <-deadline.C:
			if rt.tunnelAt != nil {
				rt.tunnelAt.Store(0) // gone, until it brings a new tunnel
			}
			return nil, errors.New("no tunnel available")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func page(w http.ResponseWriter, r *http.Request, code int, title, text string) {
	title, text = phrase(r, title), phrase(r, text)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>%s</title><style>body{font:16px/1.5 system-ui,sans-serif;max-width:36rem;margin:15vh auto;padding:0 20px;color:#15171c}h1{font-size:22px}p{color:#646a76}</style><h1>%s</h1><p>%s</p>`, title, title, text)
}

// proxy forwards one request to the best replica of a service. A sleeping
// service is woken up and the request waits until a replica runs.
func (q *queue) proxy(w http.ResponseWriter, r *http.Request, id, prefix string) {
	if prefix != "" && r.URL.Path == prefix {
		http.Redirect(w, r, prefix+"/", http.StatusMovedPermanently)
		return
	}
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Time{})
	rc.SetWriteDeadline(time.Time{})
	now := time.Now()
	q.Lock()
	id = q.pickVersion(w, r, id, prefix)
	s := q.service(id)
	var routes []route
	stopped, waking := false, false
	owner := ""
	var rules Edge
	project, preview := "", false
	if s != nil {
		owner = s.Owner
		if p := q.project(s.Project); p != nil {
			rules, project, preview = p.Edge, p.ID, s.Preview
		}
	}
	q.Unlock()
	if s != nil {
		// Main's own error pages count as answers too.
		cw := &countWriter{ResponseWriter: w}
		w = cw
		method, asked := r.Method, strings.TrimPrefix(r.URL.Path, prefix)
		defer func() {
			q.countRequest(id, method, asked, remoteAddr(r), r.UserAgent(), r.Referer(), r.Host, r.Header.Get("Upgrade") != "", cw, time.Since(now))
		}()
	}
	if project != "" && !q.edge(w, r, &rules, project, prefix, preview) {
		return
	}
	q.Lock()
	if s = q.service(id); s != nil {
		routes = q.routes(s)
		if q.traffic[id] == nil {
			q.traffic[id] = &serviceTraffic{}
		}
		q.traffic[id].Requests++
		stopped = s.Stopped || q.suspended(s.Owner)
		asleep := s.Sleep && now.Sub(q.lastHit[id]) > q.sleepAfter()
		q.lastHit[id] = now
		if asleep && !stopped {
			q.placeServices(now)
		}
		starting := false
		for _, rep := range q.replicas {
			// Wait only for replicas whose agent is syncing with Main.
			starting = starting || rep.Service == id && rep.State != "running" && q.hosts[rep.Session] != nil
		}
		// A device that just dropped out usually returns, or the copy starts
		// elsewhere: visitors wait a little instead of seeing an error.
		recent := now.Sub(q.traffic[id].served) < 5*time.Minute
		waking = len(routes) == 0 && !stopped && !q.edgeOnly && (asleep || starting || recent)
	}
	q.Unlock()
	if s == nil {
		page(w, r, http.StatusNotFound, "Сервис не найден", "Проверьте адрес. Возможно, сервис удалили или переименовали.")
		return
	}
	if waking {
		routes = q.awaitRoutes(r.Context(), id, 30*time.Second)
	}
	if stopped || len(routes) == 0 {
		w.Header().Set("Retry-After", "10")
		msg := "Сервис запускается или ждёт свободное устройство. Обновите страницу через несколько секунд."
		if stopped {
			msg = "Владелец остановил этот сервис."
		}
		page(w, r, http.StatusServiceUnavailable, "Сервис недоступен", msg)
		return
	}
	var conn net.Conn
	for _, rt := range routes[:min(3, len(routes))] {
		c, err := dialRoute(r.Context(), rt)
		if err == nil {
			conn = c
			break
		}
		log.Printf("service %s: replica %s unreachable: %v", s.Name, rt.replica, err)
	}
	if conn == nil {
		q.failed(id)
		page(w, r, http.StatusBadGateway, "Сервис не отвечает", "Ни одна копия сервиса не ответила. Попробуйте ещё раз через минуту.")
		return
	}
	once := conn
	transport := &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			if once == nil {
				return nil, errors.New("connection already used")
			}
			c := once
			once = nil
			return c, nil
		},
		DisableKeepAlives:  true,
		DisableCompression: true,
	}
	defer func() {
		if once != nil {
			once.Close()
		}
	}()
	p := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = "service"
			pr.Out.Host = r.Host
			if prefix != "" {
				pr.Out.URL.Path = "/" + strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, prefix), "/")
				pr.Out.URL.RawPath = ""
				pr.Out.Header.Set("X-Forwarded-Prefix", prefix)
			}
			pr.SetXForwarded()
			pr.Out.Header["X-Forwarded-For"] = r.Header["X-Forwarded-For"]
			pr.Out.Header.Del("X-Orbita-Route")
		},
		Transport:     transport,
		FlushInterval: -1,
		ModifyResponse: func(resp *http.Response) error {
			q.Lock()
			if t := q.traffic[id]; t != nil {
				t.served = time.Now()
			}
			q.Unlock()
			rules.setHeaders(resp.Header, strings.TrimPrefix(r.URL.Path, prefix))
			// Under /s/NAME/ a user's site shares the panel's origin. A CSP
			// sandbox gives it an opaque origin, so it cannot read the
			// panel's storage or call the API with the administrator's key.
			if prefix != "" && owner != "" {
				resp.Header.Add("Content-Security-Policy", "sandbox allow-scripts allow-forms allow-popups allow-modals allow-downloads allow-popups-to-escape-sandbox")
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			q.failed(id)
			page(w, r, http.StatusBadGateway, "Сервис не отвечает", "Копия сервиса оборвала соединение. Попробуйте ещё раз.")
		},
	}
	q.Lock()
	t := q.traffic[id]
	if t == nil {
		t = &serviceTraffic{} // deleted while the connection was opened
	}
	t.Active++
	t.Peak = max(t.Peak, t.Active)
	q.Unlock()
	defer func() {
		q.Lock()
		t.Active--
		q.Unlock()
	}()
	p.ServeHTTP(w, r)
}

// awaitRoutes waits until a replica of the service runs.
func (q *queue) awaitRoutes(ctx context.Context, id string, limit time.Duration) []route {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	for {
		q.Lock()
		var routes []route
		if s := q.service(id); s != nil {
			routes = q.routes(s)
		}
		changed := q.changed
		q.Unlock()
		if len(routes) > 0 {
			return routes
		}
		select {
		case <-changed:
		case <-timer.C:
			return nil
		case <-ctx.Done():
			return nil
		}
	}
}

// tunnel accepts an outgoing connection from an agent and pools it.
func (q *queue) tunnel(w http.ResponseWriter, r *http.Request, keyHash string) {
	session := r.Header.Get("X-Orbita-Session")
	q.Lock()
	p, online := q.nodes[session]
	h := q.hosts[session]
	q.Unlock()
	if !online || p.Key != keyHash || p.Name != r.Header.Get("X-Orbita-Name") || h == nil {
		http.Error(w, "Сначала агент должен подключиться и синхронизироваться", http.StatusForbidden)
		return
	}
	conn, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	conn.SetDeadline(time.Time{})
	buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: orbita\r\nConnection: Upgrade\r\n\r\n")
	if buf.Flush() != nil {
		conn.Close()
		return
	}
	keepNewest(h.tunnels, conn)
	h.tunnelAt.Store(time.Now().Unix())
}

// keepNewest adds an idle connection to a pool, dropping the oldest from a
// full one. Agents renew idle connections every 50 seconds; refusing the new
// ones for the dead would make both sides reconnect in a tight loop.
func keepNewest(pool chan net.Conn, conn net.Conn) {
	for {
		select {
		case pool <- conn:
			return
		default:
		}
		select {
		case old := <-pool:
			old.Close()
		default:
		}
	}
}

// Tenants, invites and service management.

func (q *queue) who(r *http.Request, admin string) role {
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(key) > 256 || key == "" {
		return role{}
	}
	if q.admits(key, admin) {
		return role{admin: true}
	}
	t, how := q.userBy(key, admin, time.Now())
	if t == nil {
		return role{}
	}
	setActor(r, t.Name)
	if how == byBareKey {
		markCode(r, true)
		return role{}
	}
	who := role{tenant: t, actor: t, perms: q.permsOf(t)}
	if who.perms[permAdmin] {
		who.admin, who.tenant = true, nil
	}
	return who
}

type serviceRequest struct {
	Action, ID, Name, Kind, File, Command, Health string
	Env                                           map[string]string
	Resources
	Replicas int
	DiskMiB  int
	Binary   []byte
}

func (q *queue) changeService(who role, a serviceRequest, now time.Time) (any, error) {
	owner := ""
	if who.tenant != nil {
		owner = who.tenant.ID
		if who.tenant.Suspended {
			return nil, bad("Учётная запись приостановлена администратором")
		}
	}
	db := q.database
	db.Services = slices.Clone(q.Services)
	i := slices.IndexFunc(db.Services, func(s Service) bool { return s.ID == a.ID })
	if a.Action != "create" && (i < 0 || owner != "" && db.Services[i].Owner != owner) {
		return nil, bad("Сервис не найден")
	}
	var s Service
	if i >= 0 {
		s = db.Services[i]
	}
	oldModule := s.Module
	switch a.Action {
	case "create", "update":
		if a.Action == "create" {
			if !serviceName.MatchString(a.Name) {
				return nil, bad("Имя: от 1 до 40 латинских букв в нижнем регистре, цифр и дефисов, например my-site")
			}
			if q.serviceByName(a.Name) != nil {
				return nil, bad("Сервис с таким именем уже существует")
			}
			s = Service{ID: rand.Text(), Name: a.Name, Owner: owner, Created: now.Unix()}
			if len(a.Binary) == 0 {
				return nil, bad("Загрузите приложение или zip-архив сайта")
			}
		}
		if a.Kind != "app" && a.Kind != "static" {
			return nil, bad("Тип сервиса: приложение или статический сайт")
		}
		s.Kind, s.Command = a.Kind, strings.TrimSpace(a.Command)
		s.Health = a.Health
		if s.Health == "" {
			s.Health = "/"
		}
		if !strings.HasPrefix(s.Health, "/") || len(s.Health) > 200 || len(s.Command) > 1024 || strings.ContainsAny(s.Command, "\x00\n\r") {
			return nil, bad("Проверьте команду и путь проверки")
		}
		if len(a.Env) > 32 {
			return nil, bad("Допускается не более 32 переменных окружения")
		}
		size := 0
		for k, v := range a.Env {
			size += len(k) + len(v)
			if !envName.MatchString(k) || strings.ContainsRune(v, 0) {
				return nil, bad("Некорректная переменная окружения " + k)
			}
		}
		if size > 16<<10 {
			return nil, bad("Объём переменных окружения превышает 16 КиБ")
		}
		s.Env = a.Env
		if a.Replicas < 1 || a.Replicas > maxCount || a.CPU < 0 || a.CPU > 64 || a.MiB < 64 || a.MiB > 1<<20 {
			return nil, bad("Допустимо от 1 копии, от 0 до 64 CPU и не менее 64 МиБ памяти")
		}
		if a.DiskMiB < 0 || a.DiskMiB > 1<<30 {
			return nil, bad("Диск на копию не может быть отрицательным")
		}
		s.Resources, s.Replicas, s.DiskMiB = a.Resources, a.Replicas, a.DiskMiB
		if len(a.Binary) > 0 {
			if len(a.Binary) > maxInline {
				return nil, bad("Размер архива превышает 32 МиБ")
			}
			s.File = cleanFile(a.File)
			s.Module = digest(a.Binary)
		}
		if s.Kind == "app" && s.Command == "" && !runnable(s.File) {
			return nil, bad("Укажите команду запуска, например: python app.py")
		}
		s.Updated = now.Unix()
		s.Revision++
		if i >= 0 {
			db.Services[i] = s
		} else {
			db.Services = append(db.Services, s)
		}
	case "stop", "start":
		db.Services[i].Stopped = a.Action == "stop"
		db.Services[i].Updated = now.Unix()
	case "scale":
		if a.Replicas < 1 || a.Replicas > maxCount {
			return nil, bad("Допустимо от 1 копии")
		}
		db.Services[i].Replicas = a.Replicas
		s = db.Services[i]
	case "restart":
		db.Services[i].Revision++
	case "delete":
		db.Services = slices.Delete(db.Services, i, i+1)
	default:
		return nil, bad("Неизвестное действие")
	}
	if owner != "" && a.Action != "delete" && a.Action != "stop" {
		u := q.projectUsage(q.Projects, db.Services, q.Domains, owner)
		if !u.fits(who.tenant.Quota) {
			l := who.tenant.Quota
			return nil, bad(fmt.Sprintf("Превышена квота: проектов %d из %s, копий %d из %s, CPU %d из %s, памяти %d из %s МиБ",
				u.Services, quotaText(l.Services), u.Replicas, quotaText(l.Replicas), u.CPU, quotaText(l.CPU), u.MiB, quotaText(l.MiB)))
		}
	}
	if len(a.Binary) > 0 {
		if err := q.keepModule(a.Binary); err != nil {
			return nil, err
		}
	}
	if err := q.save(db); err != nil {
		return nil, err
	}
	if oldModule != "" && oldModule != s.Module || a.Action == "delete" {
		q.removeUnusedModule(oldModule)
		delete(q.traffic, s.ID)
	}
	q.placeServices(now)
	if a.Action == "create" {
		return q.serviceView(s), nil
	}
	return true, nil
}

type hostingAdmin struct {
	Action, ID, Name, Note, Code string
	Quota
	Days, MaxUses int
	Suspended     bool
	Shared        bool
	// Roles of the user or invite; Role and Index for changes of a role.
	Roles []string
	Role  *Role
	Index int
}

func (q *queue) hostingAdmin(a hostingAdmin, now time.Time) (any, error) {
	db := q.database
	switch a.Action {
	case "invite":
		if a.Days < 1 || a.Days > 365 || a.MaxUses < 1 || a.MaxUses > 1000 || !validQuota(a.Quota) {
			return nil, bad("Срок действия — от 1 до 365 дней, число регистраций — от 1 до 1000; лимиты неотрицательны либо не ограничены")
		}
		code := rand.Text() + rand.Text()
		inv := Invite{ID: rand.Text(), Hash: digest([]byte(code)), Note: clip(a.Note, 200), Quota: a.Quota,
			Created: now.Unix(), Expires: now.Add(time.Duration(a.Days) * 24 * time.Hour).Unix(), MaxUses: a.MaxUses, Roles: a.Roles}
		db.Invites = append(slices.Clone(q.Invites), inv)
		return map[string]string{"Code": code, "ID": inv.ID}, q.save(db)
	case "revoke-invite":
		db.Invites = slices.DeleteFunc(slices.Clone(q.Invites), func(i Invite) bool { return i.ID == a.ID })
		return true, q.save(db)
	case "tenant":
		db.Tenants = slices.Clone(q.Tenants)
		i := slices.IndexFunc(db.Tenants, func(t Tenant) bool { return t.ID == a.ID })
		if i < 0 || !validQuota(a.Quota) {
			return nil, bad("Пользователь не найден, либо лимиты заданы некорректно: требуется доступ хотя бы к одному разделу")
		}
		if a.Name = strings.TrimSpace(a.Name); a.Name != "" {
			if utf8.RuneCountInString(a.Name) < 2 || utf8.RuneCountInString(a.Name) > 64 || strings.ContainsAny(a.Name, "<>\"'&\x00\n\r") {
				return nil, bad("Имя от 2 до 64 символов")
			}
			db.Tenants[i].Name = a.Name
		}
		db.Tenants[i].Quota = a.Quota
		db.Tenants[i].Suspended = a.Suspended
		if err := q.save(db); err != nil {
			return nil, err
		}
		q.placeServices(now)
		return true, nil
	case "delete-tenant":
		db.Tenants = slices.DeleteFunc(slices.Clone(q.Tenants), func(t Tenant) bool { return t.ID == a.ID })
		var modules []string
		var deps []string
		db.Projects = slices.DeleteFunc(slices.Clone(q.Projects), func(p Project) bool { return p.Owner == a.ID })
		db.Deployments = slices.DeleteFunc(slices.Clone(q.Deployments), func(d Deployment) bool {
			if d.Owner == a.ID {
				modules = append(modules, d.Code, d.Artifact)
				deps = append(deps, d.ID)
				return true
			}
			return false
		})
		db.Domains = slices.DeleteFunc(slices.Clone(q.Domains), func(d Domain) bool { return d.Owner == a.ID })
		db.Files = slices.DeleteFunc(slices.Clone(q.Files), func(f StoredFile) bool { return f.Owner == a.ID })
		db.Folders = slices.DeleteFunc(slices.Clone(q.Folders), func(f Folder) bool { return f.Owner == a.ID })
		db.Grants = slices.DeleteFunc(slices.Clone(q.Grants), func(g Grant) bool { return g.Owner == a.ID || g.To == a.ID })
		db.Shares = slices.DeleteFunc(slices.Clone(q.Shares), func(s Share) bool { return s.Owner == a.ID })
		db.S3Keys = slices.DeleteFunc(slices.Clone(q.S3Keys), func(k S3Key) bool { return k.Owner == a.ID })
		db.S3Uploads = slices.DeleteFunc(slices.Clone(q.S3Uploads), func(u S3Upload) bool { return u.Owner == a.ID })
		db.Services = slices.DeleteFunc(slices.Clone(q.Services), func(s Service) bool {
			if s.Owner == a.ID {
				modules = append(modules, s.Module)
				return true
			}
			return false
		})
		// Tasks of the user stop; finished ones leave with their results.
		var removed []Job
		db.Jobs = slices.DeleteFunc(slices.Clone(q.Jobs), func(j Job) bool {
			if j.Owner == a.ID {
				removed = append(removed, j)
				return true
			}
			return false
		})
		if err := q.save(db); err != nil {
			return nil, err
		}
		for _, j := range removed {
			delete(q.leases, j.ID)
			q.removeOutput(j)
			q.removeInput(j.Stream)
			modules = append(modules, j.Module)
		}
		for _, d := range deps {
			q.removeLogs(d)
		}
		for _, m := range modules {
			q.removeUnusedModule(m)
		}
		q.placeServices(now)
		return true, nil
	case "require-disk-crypt":
		db.RequireDiskCrypt = a.Shared
		if err := q.save(db); err != nil {
			return nil, err
		}
		q.placeServices(now)
		return true, nil
	case "share":
		if !safeName.MatchString(a.Name) {
			return nil, bad("Некорректное имя устройства")
		}
		db.Shared = map[string]bool{}
		for k, v := range q.Shared {
			db.Shared[k] = v
		}
		if a.Shared {
			db.Shared[a.Name] = true
		} else {
			delete(db.Shared, a.Name)
		}
		if err := q.save(db); err != nil {
			return nil, err
		}
		q.placeServices(now)
		return true, nil
	}
	return nil, bad("Неизвестное действие")
}

func validQuota(u Quota) bool {
	ok := func(v, max int) bool { return v == Unlimited || v >= 0 && v <= max }
	if len(u.Access) == 0 || len(u.Access) > 3 {
		return false
	}
	if len(u.Access) == 1 && u.Access[0] == accessNone {
		u.Access = nil // only what the roles allow
	}
	for i, a := range u.Access {
		if a != accessHosting && a != accessCompute && a != accessStorage || slices.Contains(u.Access[:i], a) {
			return false
		}
	}
	return ok(u.Services, maxCount) && ok(u.Replicas, maxCount) && ok(u.CPU, 4096) && ok(u.MiB, 1<<30) && ok(u.DiskMiB, 1<<30) &&
		ok(u.Domains, 1000) && ok(u.BuildMinutes, 1440) && ok(u.Tasks, maxCount) && ok(u.CPUHours, 1_000_000) && ok(u.StorageMiB, 1<<40)
}

// join registers a user with an invite code and returns the user's key once.
func (q *queue) join(code, name string, now time.Time) (any, error) {
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) < 2 || utf8.RuneCountInString(name) > 64 || strings.ContainsAny(name, "<>\"'&\x00\n\r") {
		return nil, bad("Имя от 2 до 64 символов")
	}
	h := digest([]byte(code))
	db := q.database
	db.Invites = slices.Clone(q.Invites)
	i := slices.IndexFunc(db.Invites, func(inv Invite) bool { return subtle.ConstantTimeCompare([]byte(inv.Hash), []byte(h)) == 1 })
	if i < 0 || db.Invites[i].Expires < now.Unix() || db.Invites[i].Uses >= db.Invites[i].MaxUses {
		return nil, bad("Приглашение не найдено, истекло или уже использовано")
	}
	if slices.ContainsFunc(q.Tenants, func(t Tenant) bool { return strings.EqualFold(t.Name, name) }) {
		return nil, bad("Это имя уже занято")
	}
	db.Invites[i].Uses++
	key := rand.Text() + rand.Text()
	t := Tenant{ID: rand.Text(), Name: name, Key: digest([]byte(key)), Quota: db.Invites[i].Quota, Created: now.Unix(), Invite: db.Invites[i].ID, Roles: slices.Clone(db.Invites[i].Roles)}
	db.Tenants = append(slices.Clone(q.Tenants), t)
	return map[string]string{"Token": key, "Name": name}, q.save(db)
}

// Views for the panel.

type replicaView struct {
	ID, Device, State, Route, Error, Log string
	RTTMS, Restarts                      int
	Since                                int64
}
type serviceView struct {
	Service
	OwnerName, URL, Waiting string
	Running                 int
	Requests, Failures      uint64
	// Rate and Load are smoothed requests per second and concurrency;
	// Desired is the copy count chosen by the load policy.
	Rate, Load float64
	Desired    int
	Items      []replicaView
}
type hostView struct {
	Name, Direct, Observed, Route string
	DirectMS, TunnelMS, Listen    int
	Shared, Probing               bool
	Builders                      []string `json:",omitempty"`
	Checked                       int64
	Total, Free                   Resources
	Replicas                      int
}
type tenantView struct {
	ID, Name  string
	Quota     Quota
	Usage     accountUsage
	Suspended bool
	Created   int64
	Roles     []string `json:",omitempty"`
	TwoFactor bool     `json:",omitempty"`
}
type inviteView struct {
	ID, Note         string
	Quota            Quota
	Expires, Created int64
	Uses, MaxUses    int
	Roles            []string `json:",omitempty"`
}
type hostingView struct {
	Domain string
	// Gates are the gateways the domains of projects may lead to.
	Gates    []gatewayAddress `json:",omitempty"`
	Projects []projectView
	Settings *Settings `json:",omitempty"`
	Services []serviceView
	Hosts    []hostView
	Tenants  []tenantView   `json:",omitempty"`
	Invites  []inviteView   `json:",omitempty"`
	Kept     map[string]any `json:",omitempty"`
	Quota    *Quota         `json:",omitempty"`
	Usage    *Quota         `json:",omitempty"`
	Name     string         `json:",omitempty"`
}

func (q *queue) serviceURL(s Service) string {
	if q.domain != "" {
		return "https://" + s.Name + "." + q.domain + "/"
	}
	return "/s/" + s.Name + "/"
}

func (q *queue) serviceView(s Service) serviceView {
	v := serviceView{Service: s, URL: q.serviceURL(s)}
	v.Env = nil
	if t := q.tenant(s.Owner); t != nil {
		v.OwnerName = t.Name
	}
	if tr := q.traffic[s.ID]; tr != nil {
		v.Requests, v.Failures = tr.Requests, tr.Failures
		v.Rate, v.Load, v.Desired = math.Round(tr.Rate*10)/10, math.Round(tr.Load*10)/10, tr.Desired
	}
	for _, r := range q.replicas {
		if r.Service != s.ID {
			continue
		}
		rv := replicaView{ID: r.ID, Device: q.nodes[r.Session].Name, State: r.State, Error: r.Error, Log: r.Log, Restarts: r.Restarts, Since: r.Since.Unix()}
		if h := q.hosts[r.Session]; h != nil {
			if h.Direct != "" {
				rv.Route, rv.RTTMS = "direct", int(h.DirectRTT.Milliseconds())
			} else {
				rv.Route, rv.RTTMS = "tunnel", int(h.TunnelRTT.Milliseconds())
			}
		}
		if r.State == "running" {
			v.Running++
		}
		v.Items = append(v.Items, rv)
	}
	sort.Slice(v.Items, func(i, j int) bool { return v.Items[i].Device < v.Items[j].Device })
	if !s.Stopped && len(v.Items) < s.Replicas {
		v.Waiting = q.whyWaiting(&s)
	}
	return v
}

func (q *queue) whyWaiting(s *Service) string {
	if q.suspended(s.Owner) {
		return "Учётная запись владельца приостановлена"
	}
	hosting, allowed, room := 0, 0, 0
	for session, p := range q.nodes {
		if !p.Hosting {
			continue
		}
		hosting++
		if !q.hostAllowed(s, p) {
			continue
		}
		allowed++
		if s.Resources.fits(q.free(session)) && q.diskFits(s, session, 0) {
			room++
		}
	}
	switch {
	case hosting == 0:
		return "Нет устройств с хостингом. Подключите агент с флагом -allow-hosting."
	case allowed == 0 && s.Device != "":
		return "Устройство " + s.Device + ", за которым закреплён проект, не в сети, на паузе или не подходит."
	case allowed == 0 && s.Builder != "":
		return "Ни одно устройство хостинга не поддерживает сборку «" + s.Builder + "». Требуется агент с флагом -allow-docker и установленным сборщиком."
	case allowed == 0 && s.Owner != "":
		return "Ни одно устройство не открыто для сервисов пользователей. Включите это на вкладке «Хостинг»."
	case allowed == 0:
		return "Все устройства с хостингом на паузе."
	case room == 0 && s.DiskMiB > 0:
		return "Не хватает свободных CPU, памяти или места на диске на устройствах с хостингом."
	case room == 0:
		return "Не хватает свободных CPU или памяти на устройствах с хостингом."
	}
	return "Реплики размещаются на разных устройствах. Для следующей копии нужно ещё одно подходящее устройство."
}

// hostingView builds the hosting state; tenant limits it to the user's own services.
func (q *queue) hostingView(t *Tenant) hostingView {
	v := hostingView{Domain: q.domain, Gates: q.gatewayAddresses(), Services: []serviceView{}, Hosts: []hostView{}, Projects: []projectView{}}
	idx := q.projectIndex()
	for _, p := range q.Projects {
		if t == nil || p.Owner == t.ID {
			v.Projects = append(v.Projects, q.projectViewIn(p, idx))
		}
	}
	sort.Slice(v.Projects, func(i, j int) bool { return v.Projects[i].Name < v.Projects[j].Name })
	if t == nil {
		settings := q.Settings
		v.Settings = &settings
	}
	for _, s := range q.Services {
		if s.Project != "" {
			continue
		}
		if t == nil || s.Owner == t.ID {
			sv := q.serviceView(s)
			if t != nil {
				sv.Env = s.Env
			}
			v.Services = append(v.Services, sv)
		}
	}
	sort.Slice(v.Services, func(i, j int) bool { return v.Services[i].Name < v.Services[j].Name })
	if t != nil {
		v.Kept = q.keptViews(&t.ID)
	} else {
		v.Kept = q.keptViews(nil)
	}
	if t != nil {
		u := q.projectUsage(q.Projects, q.Services, q.Domains, t.ID)
		u.BuildMinutes = q.buildMinutes(t.ID, time.Now())
		v.Quota, v.Usage, v.Name = &t.Quota, &u, t.Name
		for session, p := range q.nodes {
			if p.Hosting && q.Shared[p.Name] && !q.Paused[p.Name] {
				v.Hosts = append(v.Hosts, hostView{Name: "", Free: q.free(session)})
			}
		}
		return v
	}
	for session, p := range q.nodes {
		if !p.Hosting {
			continue
		}
		hv := hostView{Builders: p.Builders, Name: p.Name, Shared: q.Shared[p.Name], Total: p.Resources, Free: q.free(session)}
		if h := q.hosts[session]; h != nil {
			hv.Direct, hv.Observed, hv.Listen, hv.Probing = h.Direct, h.Observed, h.Listen, h.Probing
			hv.DirectMS, hv.TunnelMS, hv.Checked = int(h.DirectRTT.Milliseconds()), int(h.TunnelRTT.Milliseconds()), h.Checked.Unix()
			hv.Route = "tunnel"
			if h.Direct != "" {
				hv.Route = "direct"
			}
		}
		for _, r := range q.replicas {
			if r.Session == session {
				hv.Replicas++
			}
		}
		v.Hosts = append(v.Hosts, hv)
	}
	sort.Slice(v.Hosts, func(i, j int) bool { return v.Hosts[i].Name < v.Hosts[j].Name })
	compute := q.computeUsage(time.Now())
	for _, tn := range q.Tenants {
		u := q.account(&tn, compute, time.Now())
		u.BuildMinutes = q.buildMinutes(tn.ID, time.Now())
		v.Tenants = append(v.Tenants, tenantView{ID: tn.ID, Name: tn.Name, Quota: tn.Quota, Usage: u, Suspended: tn.Suspended, Created: tn.Created, Roles: tn.Roles, TwoFactor: tn.Security.TOTP != ""})
	}
	for _, inv := range q.Invites {
		v.Invites = append(v.Invites, inviteView{ID: inv.ID, Note: inv.Note, Quota: inv.Quota, Expires: inv.Expires, Created: inv.Created, Uses: inv.Uses, MaxUses: inv.MaxUses, Roles: inv.Roles})
	}
	return v
}

// hostingAPI serves /hosting/* for the administrator, invited users and agents.
func (q *queue) hostingAPI(w http.ResponseWriter, r *http.Request, admin, worker string) {
	path := strings.TrimPrefix(r.URL.Path, "/hosting/")
	if path == "ask" && r.Method == "GET" {
		// Caddy on-demand TLS asks whether a host name belongs to a service.
		q.Lock()
		ok := false
		host := strings.ToLower(r.URL.Query().Get("domain"))
		if q.domain != "" {
			if sub, found := strings.CutSuffix(host, "."+q.domain); found {
				_, ok = q.label(sub)
			}
		}
		ok = ok || slices.ContainsFunc(q.Domains, func(d Domain) bool { return d.Verified && d.Name == host })
		q.Unlock()
		if !ok {
			http.NotFound(w, r)
		}
		return
	}
	if token, ok := strings.CutPrefix(path, "deploy/"); ok && (r.Method == "POST" || r.Method == "GET") {
		q.deployHook(w, r, token)
		return
	}
	if id, ok := strings.CutPrefix(path, "github/"); ok && r.Method == "POST" {
		q.githubHook(w, r, id)
		return
	}
	if path == "tunnel" || path == "sync" || path == "code" || path == "artifact" || path == "buildlog" {
		q.hostingAgent(w, r, path, worker)
		return
	}
	if r.Method != "POST" {
		http.NotFound(w, r)
		return
	}
	body := http.MaxBytesReader(w, r.Body, 48<<20)
	if path == "join" {
		var a struct{ Code, Name string }
		if json.NewDecoder(body).Decode(&a) != nil {
			http.Error(w, "Некорректный запрос", 400)
			return
		}
		q.Lock()
		out, err := q.join(a.Code, a.Name, time.Now())
		q.Unlock()
		if err == nil {
			q.record(r, "join", "", a.Name, "")
		} else {
			q.record(r, "join-denied", "", clip(a.Name, 64), err.Error())
		}
		writeReply(w, out, err)
		return
	}
	// enter takes the lock and checks the sender; false means the request is
	// answered and the lock released.
	var who role
	enter := func() bool {
		q.Lock()
		who = q.who(r, admin)
		if !who.admin && who.tenant == nil {
			q.Unlock()
			q.refuse(w, r, admin, "Неверный ключ")
			return false
		}
		if who.tenant != nil && path != "whoami" && path != "admin" && !who.tenant.can(accessHosting) && !who.may(permHostingView) {
			q.Unlock()
			http.Error(w, "Хостинг не входит в доступ учётной записи", http.StatusForbidden)
			return false
		}
		return true
	}
	if !enter() {
		return
	}
	if path == "project" {
		q.Unlock()
		q.projectAPI(w, r, who)
		return
	}
	if path == "keep" || path == "compose" {
		q.Unlock()
		q.keepAPI(w, r, who, path)
		return
	}
	var logOf struct{ Replica string }
	var service serviceRequest
	var change hostingAdmin
	if in := map[string]any{"replicalog": &logOf, "service": &service, "admin": &change}[path]; in != nil {
		// A slow sender must not hold the lock. Rights may change while the
		// body arrives, so they are checked again.
		q.Unlock()
		if json.NewDecoder(body).Decode(in) != nil {
			http.Error(w, "Некорректный запрос", http.StatusBadRequest)
			return
		}
		if !enter() {
			return
		}
	}
	now := time.Now()
	var out any
	var err error
	switch path {
	case "whoami":
		if who.admin {
			out = q.me(who.actor)
		} else {
			out = map[string]any{"Role": "tenant", "Name": who.tenant.Name, "Suspended": who.tenant.Suspended, "Access": who.tenant.Access, "Perms": who.perms.list()}
		}
	case "replicalog":
		// Live output of one copy, for its owner or the administrator.
		rep := q.replicas[logOf.Replica]
		var s *Service
		if rep != nil {
			s = q.service(rep.Service)
		}
		if s == nil || !who.may(permHostingView) && s.Owner != who.tenant.ID {
			err = bad("Копия не найдена; возможно, она уже перенесена на другое устройство")
			break
		}
		text, size := q.liveLog("rep-" + rep.ID)
		if text == "" {
			text, size = rep.Log, len(rep.Log)
		}
		out = map[string]any{"Log": text, "Size": size, "State": rep.State, "Device": q.nodes[rep.Session].Name}
	case "state":
		q.expire(now)
		if who.admin {
			out = q.hostingView(nil)
		} else {
			out = q.hostingView(who.tenant)
		}
	case "service":
		a := service
		if who.tenant != nil {
			if s := q.service(a.ID); s != nil && s.Owner != who.tenant.ID && who.may(permHostingManage) {
				who = who.elevated()
			} else if !who.tenant.can(accessHosting) {
				err = errNoPerm
				break
			}
		}
		out, err = q.changeService(who, a, now)
		if err == nil {
			name := a.Name
			if s := q.service(a.ID); s != nil {
				name = s.Name
			}
			defer q.record(r, "service-"+a.Action, a.ID, name, fmt.Sprintf("реплик %d", a.Replicas))
		}
	case "admin":
		a := change
		if who.actor != nil {
			// The record may be replaced while it is being changed.
			c := *who.actor
			who.actor = &c
		}
		if a.Action == "role-delete" || a.Action == "role-move" || a.Action == "tenant-roles" || a.Action == "tenant-2fa-off" {
			a.Name = q.nameOf(a.ID)
		} else if a.Role != nil {
			a.Name = a.Role.Name
		}
		out, err = q.adminRequest(who, a, now)
		if err == nil {
			defer q.record(r, "hosting-"+a.Action, a.ID, a.Name, a.Note)
		}
	default:
		q.Unlock()
		http.NotFound(w, r)
		return
	}
	q.Unlock()
	writeReply(w, out, err)
}

// hostingAgent serves the agent side: sync, tunnels and code downloads.
func (q *queue) hostingAgent(w http.ResponseWriter, r *http.Request, path, worker string) {
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(key) > 256 {
		http.Error(w, "Неверный ключ устройства", 401)
		return
	}
	h := digest([]byte(key))
	name := r.Header.Get("X-Orbita-Name")
	q.Lock()
	valid := safeName.MatchString(name) && q.deviceKey(name, key, worker)
	q.Unlock()
	if !valid {
		http.Error(w, "Неверный ключ устройства", 401)
		return
	}
	switch path {
	case "storage-tunnel":
		q.storageTunnel(w, r, h)
	case "storage-direct":
		q.serveDirect(w, r, h)
	case "storage-output":
		q.receiveOutput(w, r, h)
	case "storage-imported":
		q.receiveImported(w, r, h)
	case "storage-map":
		q.serveMap(w, r, h)
	case "storage-attached":
		q.serveAttached(w, r, h)
	case "keep-get", "keep-put", "keep-report":
		q.keepAgent(w, r, path, name, h)
	case "sync-list", "sync-get", "sync-sum", "sync-put", "sync-delete", "sync-report":
		q.syncAgent(w, r, path, name, h)
	case "run-files", "run-file", "run-put", "run-remove", "run-move", "run-log", "run-report", "run-checkpoint":
		q.runAgent(w, r, path, h)
	case "storage-chunk-key":
		q.issueChunkKey(w, r, h)
	case "buildlog":
		q.receiveBuildLog(w, r, h)
	case "artifact":
		q.Lock()
		q.receiveArtifact(w, r, Poll{Node: Node{Name: name, Session: r.Header.Get("X-Orbita-Session")}}, h)
	case "tunnel":
		q.tunnel(w, r, h)
	case "code":
		session := r.Header.Get("X-Orbita-Session")
		q.Lock()
		mod := ""
		if rep := q.replicas[r.URL.Query().Get("replica")]; rep != nil && rep.Session == session && q.nodes[session].Key == h {
			if s := q.service(rep.Service); s != nil {
				mod = s.Module
			}
		}
		q.Unlock()
		if mod == "" {
			http.Error(w, "Нет такой реплики", 403)
			return
		}
		rd, size, err := q.openModule(mod)
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		defer rd.Close()
		http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Minute))
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprint(size))
		io.Copy(w, rd)
	case "sync":
		var m hostSync
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&m) != nil || len(m.Secret) < 16 || len(m.Secret) > 128 || m.Listen < 0 || m.Listen > 65535 {
			http.Error(w, "Некорректный запрос", 400)
			return
		}
		if m.Public != "" {
			if host, port, err := net.SplitHostPort(m.Public); err != nil || host == "" || port == "" {
				http.Error(w, "host-public должен быть в виде адрес:порт", 400)
				return
			}
		}
		now := time.Now()
		q.Lock()
		p, online := q.nodes[m.Session]
		if !online || p.Key != h || p.Name != name || !p.Hosting {
			q.Unlock()
			http.Error(w, "Агент ещё не подключён или запущен без -allow-hosting", 409)
			return
		}
		specs := q.sync(m, remoteIP(r), now)
		// Hold the request until the assignment changes, so promotions and
		// rollbacks reach agents at once.
		if wait := min(time.Duration(m.WaitMS)*time.Millisecond, maxWait); wait > 0 && sameSpecs(specs, m.Replicas) {
			http.NewResponseController(w).SetWriteDeadline(now.Add(wait + 15*time.Second))
			deadline := time.NewTimer(wait)
			for expired := false; !expired && sameSpecs(specs, m.Replicas); {
				changed := q.changed
				q.Unlock()
				select {
				case <-changed:
				case <-deadline.C:
					expired = true
				case <-r.Context().Done():
				}
				q.Lock()
				if p, ok := q.nodes[m.Session]; !ok || p.Key != h || r.Context().Err() != nil {
					q.Unlock()
					deadline.Stop()
					return
				}
				specs = q.sync(m, remoteIP(r), time.Now())
			}
			deadline.Stop()
		}
		hi := q.hosts[m.Session]
		target := hi.probeTarget()
		start := target != "" && !hi.Probing && (now.Sub(hi.Checked) > probeEvery || hi.Direct != target && hi.Direct != "")
		if start {
			hi.Probing = true
			go q.probe(m.Session, target, hi.Secret)
		}
		q.Unlock()
		writeReply(w, specs, nil)
	}
}

// remoteIP is the address Main sees for the agent, through a local proxy if any.
func remoteIP(r *http.Request) string {
	host := remoteAddr(r)
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	return ""
}

// hostingDomain reads ORBITA_HOSTING_DOMAIN, e.g. apps.example.com.
func hostingDomain() string {
	d := strings.ToLower(strings.Trim(os.Getenv("ORBITA_HOSTING_DOMAIN"), ". "))
	if d == "" {
		return ""
	}
	if u, err := url.Parse("https://x." + d); err != nil || u.Hostname() != "x."+d {
		log.Fatal("ORBITA_HOSTING_DOMAIN must be a domain name such as apps.example.com")
	}
	return d
}

// nameOf names a role or a user for the audit log. Called with q locked.
func (q *queue) nameOf(id string) string {
	for _, r := range q.Roles {
		if r.ID == id {
			return r.Name
		}
	}
	return q.tenantName0(id)
}
