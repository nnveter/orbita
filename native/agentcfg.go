package main

import (
	"context"
	"log"
	"runtime"
	"runtime/debug"
	"time"
)

// AgentSettings are changed in the panel and applied by the agent while it
// runs. Zero values and empty switches keep what the agent was started with.
// Resources may grow up to the device capacity; code, hosting and GPU can be
// turned off, and back on only if the device owner allowed them at launch.
type AgentSettings struct {
	Rev                int
	CPU, MiB, DiskMiB  int    `json:",omitempty"`
	Code, Hosting, GPU string `json:",omitempty"` // "", "on" or "off"
	Profiles           int    `json:",omitempty"` // bump to reload profiles
	Updated            int64  `json:",omitempty"`
	// Machine groups agents that run on one physical computer when their
	// hardware IDs differ, e.g. an agent in Docker Desktop and one on Windows.
	Machine string `json:",omitempty"`
	// Labels set in the panel, added to the agent's own -labels.
	Labels []string `json:",omitempty"`
	// Drain: chunks of the storage leave this device before it goes away.
	Drain bool `json:",omitempty"`
	// Maintenance: the device takes no new chunks, and while it is away its
	// copies are not replaced, until MaintenanceUntil (0: until turned off).
	Maintenance      bool  `json:",omitempty"`
	MaintenanceUntil int64 `json:",omitempty"`
	// Peer: exchange with other devices, "" follows the cluster.
	Peer string `json:",omitempty"`
	// Limits Main keeps itself, so agents of any version follow them:
	// video memory for tasks, space for the storage out of DiskMiB, and how
	// many tasks run at once. 0 is no limit of its own.
	GPUMiB, StorageMiB, MaxTasks int `json:",omitempty"`
	// Gateway is the domain this device serves visitors at; GatewayForce goes
	// on though DNS shows another address, e.g. of a proxy in front.
	Gateway      string `json:",omitempty"`
	GatewayForce bool   `json:",omitempty"`
}

// videoMiB is the video memory a device offers to tasks. Called with q locked.
func (q *queue) videoMiB(n Node) int {
	if l := q.Agents[n.Name].GPUMiB; l > 0 && n.GPUMiB > 0 {
		return min(l, n.GPUMiB)
	}
	return n.GPUMiB
}

// videoFits tells whether the card could ever run j. A task that takes the
// whole card would step over a limit, so it needs a card without one.
func (q *queue) videoFits(j Job, n Node) bool {
	have := q.videoMiB(n)
	return !j.GPU || n.GPU != "" && j.GPUMiB <= have && (j.GPUMiB > 0 || have == n.GPUMiB)
}

// taskSlots is how many tasks a device may run at once.
func (q *queue) taskSlots(name string) int {
	if l := q.Agents[name].MaxTasks; l > 0 {
		return min(l, maxAssigned)
	}
	return maxAssigned
}

// storageMiB is the space the storage may take on a device.
func (q *queue) storageMiB(n Node) int {
	if l := q.Agents[n.Name].StorageMiB; l > 0 {
		return min(l, n.DiskMiB)
	}
	return n.DiskMiB
}

// storageFree is the room left for chunks: within the offered disk, within the
// storage's own limit, and never the last GiB of the volume.
func (q *queue) storageFree(session string) int {
	p := q.nodes[session]
	return min(p.DiskMiB-q.reservedDisk(session), p.FreeDiskMiB-1024, q.storageMiB(p.Node)-q.catalog.stored[p.Name])
}

// applyLimits is off in tests, which must not limit their own process.
var applyLimits = true

// agent is the running worker with its launch settings and current state.
type agent struct {
	gate                   gatewayRunner
	base, key              string
	node                   Node
	programs               map[string]Program
	wait                   time.Duration
	launch                 Resources
	launchDisk             int
	profilesFile           string
	hostListen, hostPublic string
	hoster                 *hoster
	storer                 *storer
	mesh                   *meshWorker
	peerLaunch             peerLaunch
	peerListen             string // where the listener is open now
	applied                AgentSettings
	checked                time.Time
	// Self-update (update.go): the agent Main serves, whether to follow it.
	update       string
	autoUpdate   bool
	updateFailed time.Time
}

// refresh fetches settings from Main every few seconds and applies changes.
func (a *agent) refresh() {
	if time.Since(a.checked) < 5*time.Second {
		return
	}
	a.checked = time.Now()
	var cfg agentConfig
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := send(ctx, client, a.base, "config", a.key, Poll{Node: a.node}, &cfg); err != nil {
		return // older Main or no connection: keep current settings
	}
	a.update = cfg.Update
	if cfg.Rev != a.applied.Rev {
		a.apply(cfg.AgentSettings)
	}
	a.applyPeer(cfg.Exchange)
	a.gate.follow(cfg.Gateway, a.base)
	if a.hoster != nil {
		a.hoster.setGateways(cfg.Gateways)
	}
}

func (a *agent) apply(s AgentSettings) {
	n := &a.node
	r := a.launch
	if s.CPU > 0 {
		r.CPU = min(s.CPU, n.Capacity.CPU)
	}
	if s.MiB > 0 {
		r.MiB = max(128, min(s.MiB, n.Capacity.MiB))
	}
	if r != n.Resources {
		var err error
		if applyLimits {
			err = limit(r)
		}
		if err != nil {
			log.Print("settings: ", err)
		} else {
			runtime.GOMAXPROCS(r.CPU)
			debug.SetMemoryLimit(int64(r.MiB) * 1024 * 1024 * 85 / 100)
			n.Resources = r
		}
	}
	n.DiskMiB = a.launchDisk
	if s.DiskMiB > 0 {
		n.DiskMiB = min(s.DiskMiB, n.CapacityDiskMiB)
	}
	n.Code = n.CanCode && s.Code != "off"
	n.GPU = ""
	if n.GPUName != "" && s.GPU != "off" {
		n.GPU = n.GPUName
	}
	want := n.CanHosting && s.Hosting != "off"
	if want && a.hoster == nil {
		h, err := startHosting(a.base, a.key, *n, a.hostListen, a.hostPublic)
		if err != nil {
			log.Print("settings: hosting: ", err)
		} else {
			a.hoster = h
		}
	}
	if !want && a.hoster != nil {
		a.hoster.stopAll()
		a.hoster = nil
	}
	n.Hosting = a.hoster != nil
	if s.Profiles != a.applied.Profiles && a.profilesFile != "" {
		if progs, names, err := loadProfiles(a.profilesFile); err != nil {
			log.Print("settings: profiles: ", err)
		} else {
			a.programs, n.Profiles = progs, names
		}
	}
	n.ConfigRev = s.Rev
	a.applied = s
	log.Printf("settings applied: %d CPU, %d MiB, %d GiB disk, code %v, hosting %v, GPU %q",
		n.CPU, n.MiB, n.DiskMiB>>10, n.Code, n.Hosting, n.GPU)
}
