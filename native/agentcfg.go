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
}

// applyLimits is off in tests, which must not limit their own process.
var applyLimits = true

// agent is the running worker with its launch settings and current state.
type agent struct {
	base, key              string
	node                   Node
	programs               map[string]Program
	wait                   time.Duration
	launch                 Resources
	launchDisk             int
	profilesFile           string
	hostListen, hostPublic string
	hoster                 *hoster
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
