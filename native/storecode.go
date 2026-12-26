package main

// Programs, sources of projects and builds take room in the storage without
// being files. This lists what each of them is kept for and deletes those
// nothing needs any more, with the finished tasks and old deployments that
// still name them.

import (
	"slices"
	"time"
)

// codeUse is one reason a program is kept.
type codeUse struct {
	Kind     string // task, source, build, template, chain, rule, schedule, site, held
	ID, Name string
	Keep     string `json:",omitempty"` // why this use can't be removed here
	owner    string
	time     int64
	deploy   string
	module   string // the digest of the plain program
}

func keptBy(uses []codeUse) string {
	for _, u := range uses {
		if u.Keep != "" {
			return u.Keep
		}
	}
	return ""
}

// codeUses maps stored chunks to everything that refers to them. It follows
// moduleRefs, which decides what is kept. Called with q locked.
func (q *queue) codeUses() map[string][]codeUse {
	q.pruneArtifacts() // a build that is over is not under way
	out := map[string][]codeUse{}
	add := func(d string, u codeUse) {
		if d == "" {
			return
		}
		u.module = d
		if c := q.Sealed[d]; c != "" {
			d = c
		} else if v, ok := q.pendingSeal.Load(d); ok {
			d = v.(sealMeta).Of
		}
		out[d] = append(out[d], u)
	}
	needed := q.neededRuns()
	active := map[string]bool{}
	for at := range q.Jobs {
		j := &q.Jobs[at]
		if j.State == "pending" {
			active[j.root()] = true
		}
	}
	for _, d := range q.Deployments {
		u := codeUse{Kind: "source", ID: d.Project, Name: d.Alias, owner: d.Owner, time: d.Created, deploy: d.ID}
		if p := q.project(d.Project); p != nil {
			u.Name = p.Name
			switch d.ID {
			case p.Production, canaryOf(*p):
				u.Keep = "работающая версия проекта"
			case p.Previous:
				u.Keep = "версия для отката"
			}
		}
		if d.State == "building" || d.State == "queued" {
			u.Keep = "идёт сборка"
		}
		add(d.Code, u)
		if d.Artifact != d.Code {
			u.Kind = "build"
			add(d.Artifact, u)
		}
	}
	for at := range q.Jobs {
		j := &q.Jobs[at]
		u := codeUse{Kind: "task", ID: j.root(), Name: j.Name, owner: j.Owner, time: j.Created}
		if active[u.ID] {
			u.Keep = "задача не завершена"
		} else if needed[u.ID] || needed[j.ID] {
			u.Keep = "нужна расписанию, цепочке или другой задаче"
		}
		add(j.Module, u)
	}
	for _, s := range q.Services {
		if s.Project == "" { // the others follow their deployments
			add(s.Module, codeUse{Kind: "site", ID: s.ID, Name: s.Name, owner: s.Owner, time: s.Created, Keep: "используется сайтом"})
		}
	}
	for _, t := range q.Templates {
		for _, v := range t.Versions {
			for _, m := range v.Modules {
				add(m, codeUse{Kind: "template", ID: t.ID, Name: t.Name, owner: t.Owner, time: v.Created, Keep: "используется шаблоном"})
			}
		}
	}
	q.pluginModules(func(p *Plugin, v *PluginVersion, m string) {
		add(m, codeUse{Kind: "plugin", ID: p.ID, Name: v.Manifest.Name + " " + v.Manifest.Version, time: v.Installed, Keep: "используется плагином"})
	})
	for _, c := range q.Chains {
		for _, m := range c.Modules {
			u := codeUse{Kind: "chain", ID: c.ID, Name: c.Name, owner: c.Owner, time: c.Created}
			if c.State == "running" {
				u.Keep = "цепочка не завершена"
			}
			add(m, u)
		}
	}
	for _, r := range q.Rules {
		for _, m := range r.Launch.Modules {
			add(m, codeUse{Kind: "rule", ID: r.ID, Name: r.Name, owner: r.Owner, Keep: "используется правилом"})
		}
	}
	for _, s := range q.Schedules {
		if s.Launch != nil {
			for _, m := range s.Launch.Modules {
				add(m, codeUse{Kind: "schedule", ID: s.ID, Name: s.Launch.Name, owner: s.Owner, time: s.Created, Keep: "используется расписанием"})
			}
		}
	}
	for _, h := range q.Held {
		add(h.Module, codeUse{Kind: "held", Name: h.File, owner: h.Owner, time: h.Until - 24*3600})
	}
	for id, a := range q.artifacts {
		j, _ := q.find(id)
		add(a.digest, codeUse{Kind: "task", ID: j.root(), Name: j.Name, owner: j.Owner, time: j.Created, Keep: "идёт сборка"})
	}
	return out
}

type codeDropped struct {
	Deleted int
	Size    int64
}

// dropCode deletes programs with the finished tasks, chains, old deployments
// and unused uploads that refer to them; all takes every one that is free.
// A program something still needs is refused. Called with q locked.
func (q *queue) dropCode(ids []string, all bool, may func(codeUse) bool, now time.Time) (codeDropped, error) {
	var done codeDropped
	uses := q.codeUses()
	if all {
		ids = nil
		for d := range uses {
			ids = append(ids, d)
		}
	}
	jobs, chains, deploys, held := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, d := range ids {
		us, b := uses[d], q.Blobs[d]
		why := keptBy(us)
		if len(us) == 0 {
			why = "запись уже удалена"
		}
		if slices.ContainsFunc(us, func(u codeUse) bool { return !may(u) }) {
			why = "нет прав на связанные задачи или проекты"
		}
		if why != "" {
			if all {
				continue
			}
			return done, bad("Удаление невозможно: " + why)
		}
		done.Deleted++
		done.Size += b.Size
		for _, u := range us {
			switch u.Kind {
			case "task":
				jobs[u.ID] = true
			case "chain":
				chains[u.ID] = true
			case "source", "build":
				deploys[u.deploy] = true
			case "held":
				held[u.module] = true
			}
		}
	}
	if len(chains) > 0 {
		if err := q.dropChains(chains); err != nil {
			return codeDropped{}, err
		}
	}
	if _, err := q.purgeSet(jobs); err != nil {
		return codeDropped{}, err
	}
	if len(deploys)+len(held) > 0 {
		db := q.database
		var modules []string
		db.Deployments = slices.DeleteFunc(slices.Clone(q.Deployments), func(d Deployment) bool {
			if deploys[d.ID] {
				modules = append(modules, d.Code, d.Artifact)
			}
			return deploys[d.ID]
		})
		db.Held = slices.DeleteFunc(slices.Clone(q.Held), func(h heldModule) bool {
			if held[h.Module] {
				modules = append(modules, h.Module)
			}
			return held[h.Module]
		})
		if len(deploys) > 0 {
			q.syncServices(&db, now)
		}
		if err := q.save(db); err != nil {
			return codeDropped{}, err
		}
		for id := range deploys {
			q.removeLogs(id)
		}
		for _, m := range modules {
			q.removeUnusedModule(m)
		}
		if len(deploys) > 0 {
			q.placeServices(now)
		}
	}
	// Asked for by hand: no need to wait as for an upload in progress.
	db := q.database
	for _, d := range ids {
		if b, ok := q.Blobs[d]; ok && !b.Freed {
			if _, used := q.catalog.need(d); !used {
				b.Freed = true
				db.stageBlob(d, &b)
			}
		}
	}
	if len(db.blobWrites) > 0 {
		if err := q.commit(db, true); err != nil {
			return done, err
		}
	}
	q.kickStorage()
	return done, nil
}

// pruneArtifacts lets go of build results once their deployment has them, or
// will never take them: they would be kept until Main restarts. Called with
// q locked.
func (q *queue) pruneArtifacts() {
	for id := range q.artifacts {
		j, ok := q.find(id)
		if ok && j.State == "pending" {
			continue
		}
		if d := q.deployment(j.Deploy); ok && d != nil && (d.State == "building" || d.State == "queued") {
			continue
		}
		delete(q.artifacts, id)
	}
}

// forgetAway gives up on a device that will not return: deleted data no
// longer waits for it. If it does return, its copies are listed as unknown.
// Called with q locked.
func (q *queue) forgetAway(name string) (int, error) {
	if q.repair.devices[name].online {
		return 0, bad("Устройство в сети: данные удаляются автоматически")
	}
	x := q.catalog.holders[name]
	if x == nil {
		return 0, nil
	}
	_, recent := q.repair.grace[name]
	var gone []string
	n := 0
	for d := range x.pos {
		if q.uploading[d] > 0 {
			continue
		}
		if _, used := q.catalog.need(d); !used {
			n++
			gone = append(gone, d)
		} else if !recent && slices.ContainsFunc(q.Blobs[d].Holders, func(h string) bool { return h != name && q.repair.devices[h].online }) {
			// Data in use with a copy at hand: the next deletion would wait
			// for the device again. A last copy is never written off.
			gone = append(gone, d)
		}
	}
	err := q.applyInventoryLocked(name, nil, gone)
	q.kickStorage()
	return n, err
}
