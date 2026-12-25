package main

// Physical sites: a home, an office, a rack elsewhere. Copies of a chunk
// never share a computer; with sites named they also prefer different sites,
// and a rule may demand it, so that losing a place does not lose the data.

import (
	"slices"
	"sort"
	"strings"
	"time"
)

// siteOf is the place of a device or bucket. A device without one shares the
// unnamed place with all others like it; a bucket is a place of its own.
// Called with q locked.
func (q *queue) siteOf(holder string) string {
	if strings.HasPrefix(holder, "s3:") {
		return holder
	}
	return q.Agents[holder].Site
}

// sitesNamed tells whether anyone uses sites at all.
func (q *queue) sitesNamed() bool {
	for _, a := range q.Agents {
		if a.Site != "" {
			return true
		}
	}
	return len(q.chunkBuckets()) > 0 && q.Settings.SiteSpread > 1
}

// spreadSites orders devices so that every next one is in a new place while
// there is one. taken are the holders of a copy already.
func (q *queue) spreadSites(list []holder, taken []string) []holder {
	if !q.sitesNamed() {
		return list
	}
	used := map[string]bool{}
	for _, h := range taken {
		if h != mainHolder {
			used[q.siteOf(h)] = true
		}
	}
	var fresh, again []holder
	for _, h := range list {
		if s := q.siteOf(h.name); used[s] {
			again = append(again, h)
		} else {
			used[s] = true
			fresh = append(fresh, h)
		}
	}
	return append(fresh, again...)
}

// wantedSites is how many places the copies of a chunk must be in.
func (q *queue) wantedSites(copies int) int {
	return min(q.Settings.SiteSpread, copies)
}

// liveSites counts places of holders that are here or expected back.
func (q *queue) liveSites(holders []string) int {
	seen := map[string]bool{}
	for _, h := range holders {
		if h != mainHolder {
			seen[q.siteOf(h)] = true
		}
	}
	return len(seen)
}

// diverse sorts copies so that the first ones cover the most places: the
// surplus is dropped from the end.
func (q *queue) diverse(live []string) []string {
	if !q.sitesNamed() {
		return live
	}
	used := map[string]bool{}
	var first, rest []string
	for _, h := range live {
		if s := q.siteOf(h); used[s] {
			rest = append(rest, h)
		} else {
			used[s] = true
			first = append(first, h)
		}
	}
	return append(first, rest...)
}

// siteFree tells whether a device in a place outside the given holders could
// take one more copy. Called with q locked.
func (q *queue) siteFree(holders []string, owner string, needMiB int) bool {
	have := map[string]bool{}
	machines := map[string]bool{}
	for _, h := range holders {
		if h != mainHolder {
			have[q.siteOf(h)] = true
			machines[q.repair.devices[h].machine] = true
		}
	}
	for name, v := range q.repair.devices {
		if v.online && !v.drain && !v.rest && !v.paused && (owner == "" || v.shared) && !have[q.siteOf(name)] && !machines[v.machine] && (v.session == "" || q.storageFree(v.session) >= needMiB) {
			return true
		}
	}
	return false
}

// spreadReport tells how well the data keeps to the sites.
type spreadReport struct {
	At                    int64
	Wanted                int
	Sites                 []siteReport
	Chunks, Weak          int // used chunks, and those in too few places
	WeakMiB               int64
	WeakFiles             []string `json:",omitempty"`
	Impossible            string   `json:",omitempty"`
	NoCopy, SingleMachine int      `json:",omitempty"`
}

type siteReport struct {
	Name          string
	Devices       []string
	Online        int
	StoredMiB     int
	OnlyHere      int // chunks with no copy in another place
	OnlyHereFiles int
}

// siteReport counts the placement of every chunk, at most once in half a
// minute. Called with q locked.
func (q *queue) spreadState(now time.Time) *spreadReport {
	if q.spread != nil && now.Unix()-q.spread.At < 30 && q.spread.Wanted == q.Settings.SiteSpread {
		return q.spread
	}
	r := &spreadReport{At: now.Unix(), Wanted: q.Settings.SiteSpread}
	sites := map[string]*siteReport{}
	site := func(holder string) *siteReport {
		name := q.siteOf(holder)
		if sites[name] == nil {
			sites[name] = &siteReport{Name: name}
		}
		return sites[name]
	}
	stored := q.storedBy()
	seen := map[string]bool{}
	add := func(name string, online bool) {
		if seen[name] {
			return
		}
		seen[name] = true
		s := site(name)
		s.Devices = append(s.Devices, name)
		s.StoredMiB += stored[name]
		if online {
			s.Online++
		}
	}
	for name, v := range q.repair.devices {
		if v.online {
			add(name, true)
		}
	}
	for name := range stored {
		if name != mainHolder {
			add(name, false)
		}
	}
	weak := map[string]bool{}
	only := map[string]string{}
	for d, b := range q.Blobs {
		need, used := q.catalog.need(d)
		if !used {
			continue
		}
		r.Chunks++
		places := map[string]bool{}
		for _, h := range b.Holders {
			if h != mainHolder {
				places[q.siteOf(h)] = true
			}
		}
		if len(places) == 1 {
			for p := range places {
				if sites[p] != nil {
					sites[p].OnlyHere++
				}
				only[d] = p
			}
		}
		if len(places) < q.wantedSites(max(1, need.replicas)) {
			r.Weak++
			r.WeakMiB += b.Size
			weak[d] = true
		}
	}
	r.WeakMiB >>= 20
	for i := range q.Files {
		f := &q.Files[i]
		if !f.live() {
			continue
		}
		if len(r.WeakFiles) < 50 && slices.ContainsFunc(f.Chunks, func(c string) bool { return weak[c] }) {
			r.WeakFiles = append(r.WeakFiles, f.Name)
		}
		here := map[string]bool{}
		for _, c := range f.Chunks {
			if p, ok := only[c]; ok {
				here[p] = true
			}
		}
		for p := range here {
			if sites[p] != nil {
				sites[p].OnlyHereFiles++
			}
		}
	}
	online := 0
	for _, s := range sites {
		sort.Strings(s.Devices)
		r.Sites = append(r.Sites, *s)
		if s.Online > 0 {
			online++
		}
	}
	sort.Slice(r.Sites, func(i, j int) bool { return r.Sites[i].Name < r.Sites[j].Name })
	if r.Wanted > 1 && online < r.Wanted {
		r.Impossible = "Площадок в сети меньше, чем требует правило: копии размещаются на одной площадке до подключения другой."
	} else if r.Weak > 0 && r.Wanted > 1 && len(q.repair.queued) == 0 {
		r.Impossible = "Часть файлов невозможно распределить: на других площадках нет места, устройства не открыты владельцу файлов или файлу назначена одна копия."
	}
	q.spread = r
	return r
}
