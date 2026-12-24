package main

// Gradual publication. A share of visitors goes to the new version while the
// old one keeps running; statistics are kept for each version. When the new
// one makes too many errors, answers slowly or fails its health checks, the
// traffic returns by itself. Only code goes back: files and databases stay as
// the new version left them.

import (
	"fmt"
	"log"
	"math"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"time"
)

// Rollout is how new versions of a project are published.
type Rollout struct {
	// On: a new version starts with the first of Steps, else at once.
	On          bool  `json:",omitempty"`
	Steps       []int `json:",omitempty"` // shares in percent, 5 25 50 100
	StepMinutes int   `json:",omitempty"` // 0: every step waits for a person
	Guard       Guard `json:",omitzero"`
}

// Guard returns the traffic to the last good version. A limit of 0 is off.
type Guard struct {
	On          bool    `json:",omitempty"`
	ErrorPct    float64 `json:",omitempty"` // answers 5xx
	P95MS       int     `json:",omitempty"`
	HealthFails int     `json:",omitempty"` // restarts and failed starts
	MinRequests int     `json:",omitempty"`
	WindowMin   int     `json:",omitempty"`
}

// Canary is a version that gets a share of the traffic.
type Canary struct {
	Deployment string
	Percent    int
	Started    int64
	StepAt     int64
	Auto       bool `json:",omitempty"`
}

type rolloutEvent struct {
	At               int64
	What             string // start, step, finish, abort, rollback
	Deployment, Back string `json:",omitempty"`
	Percent          int    `json:",omitempty"`
	Reason           string `json:",omitempty"`
	By               string `json:",omitempty"`
	Requests         int    `json:",omitempty"`
	ErrorPct         float64
	P95MS            int `json:",omitempty"`
	Fails            int `json:",omitempty"`
}

func (g *Guard) defaults() {
	if g.WindowMin == 0 {
		g.WindowMin = 5
	}
	if g.MinRequests == 0 {
		g.MinRequests = 20
	}
}

func (r *Rollout) check() error {
	if len(r.Steps) == 0 {
		r.Steps = []int{5, 25, 50, 100}
	}
	if len(r.Steps) > 10 || r.Steps[len(r.Steps)-1] != 100 {
		return badAt("Steps", "Последний шаг — 100%, всего до 10 шагов")
	}
	for i, s := range r.Steps {
		if s < 1 || s > 100 || i > 0 && s <= r.Steps[i-1] {
			return badAt("Steps", "Доли возрастают от 1 до 100%")
		}
	}
	if r.StepMinutes < 0 || r.StepMinutes > 7*1440 {
		return badAt("StepMinutes", "Шаг — до 7 дней")
	}
	g := &r.Guard
	g.defaults()
	if g.ErrorPct < 0 || g.ErrorPct > 100 || g.P95MS < 0 || g.P95MS > 600000 || g.HealthFails < 0 || g.HealthFails > 100 || g.MinRequests < 1 || g.MinRequests > 1_000_000 || g.WindowMin < 1 || g.WindowMin > 59 {
		return badAt("Guard", "Пороги: ошибок до 100%, задержка до 600 000 мс, окно от 1 до 59 минут")
	}
	if g.On && g.ErrorPct == 0 && g.P95MS == 0 && g.HealthFails == 0 {
		return badAt("Guard", "Укажите хотя бы один порог для отката")
	}
	return nil
}

/* Statistics of versions */

// versionWindow counts requests of one deployment minute by minute.
type versionWindow struct {
	minutes [60]versionMinute
	fails   []int64 // failed health checks
}

type versionMinute struct {
	at      int64
	n, errs int
	hist    [len(latencyEdges) + 1]int
}

type versionStats struct {
	Requests int
	Errors   int
	ErrorPct float64
	P50, P95 int
	Fails    int
}

func (q *queue) versionWindow(dep string) *versionWindow {
	if q.versions == nil {
		q.versions = map[string]*versionWindow{}
	}
	w := q.versions[dep]
	if w == nil {
		if len(q.versions) > 1000 {
			for k := range q.versions {
				if q.deployment(k) == nil {
					delete(q.versions, k)
				}
			}
		}
		w = &versionWindow{}
		q.versions[dep] = w
	}
	return w
}

// countVersion adds an answered request. Called with q locked.
func (q *queue) countVersion(service string, code, ms int, now time.Time) {
	s := q.service(service)
	if s == nil || s.Deployment == "" {
		return
	}
	at := now.Unix() / 60
	m := &q.versionWindow(s.Deployment).minutes[at%60]
	if m.at != at {
		*m = versionMinute{at: at}
	}
	m.n++
	if code >= 500 {
		m.errs++
	}
	if code != http.StatusSwitchingProtocols {
		i := 0
		for i < len(latencyEdges) && ms > latencyEdges[i] {
			i++
		}
		m.hist[i]++
	}
}

// countFail notes a copy that crashed or did not start.
func (q *queue) countFail(service string, now time.Time) {
	if s := q.service(service); s != nil && s.Deployment != "" {
		w := q.versionWindow(s.Deployment)
		if w.fails = append(w.fails, now.Unix()); len(w.fails) > 500 {
			w.fails = w.fails[250:]
		}
	}
}

// versionStats sums the last minutes, but nothing before since.
func (q *queue) versionStats(dep string, minutes int, since int64, now time.Time) versionStats {
	var out versionStats
	w := q.versions[dep]
	if w == nil {
		return out
	}
	from := max(now.Unix()/60-int64(minutes)+1, since/60)
	var hist [len(latencyEdges) + 1]int
	total := 0
	for _, m := range w.minutes {
		if m.at < from || m.at > now.Unix()/60 {
			continue
		}
		out.Requests += m.n
		out.Errors += m.errs
		for i, n := range m.hist {
			hist[i] += n
			total += n
		}
	}
	quantile := func(share float64) int {
		sum := 0
		for i, n := range hist {
			if sum += n; n > 0 && float64(sum) >= share*float64(total) {
				return latencyEdges[min(i, len(latencyEdges)-1)]
			}
		}
		return 0
	}
	if total > 0 {
		out.P50, out.P95 = quantile(0.5), quantile(0.95)
	}
	if out.Requests > 0 {
		out.ErrorPct = math.Round(1000*float64(out.Errors)/float64(out.Requests)) / 10
	}
	for _, t := range w.fails {
		if t >= max(since, now.Unix()-int64(minutes)*60) {
			out.Fails++
		}
	}
	return out
}

// broken explains which limit a version exceeds, "" when it is fine.
func (g Guard) broken(s versionStats) string {
	if !g.On {
		return ""
	}
	g.defaults()
	switch {
	case g.HealthFails > 0 && s.Fails >= g.HealthFails:
		return fmt.Sprintf("неудачных проверок здоровья: %d, порог %d", s.Fails, g.HealthFails)
	case s.Requests < g.MinRequests:
		return ""
	case g.ErrorPct > 0 && s.ErrorPct > g.ErrorPct:
		return fmt.Sprintf("ошибок %.1f%% из %d запросов, порог %.1f%%", s.ErrorPct, s.Requests, g.ErrorPct)
	case g.P95MS > 0 && s.P95 > g.P95MS:
		return fmt.Sprintf("95%% ответов укладываются в %d мс, порог %d мс", s.P95, g.P95MS)
	}
	return ""
}

/* Sharing the traffic */

const canaryCookie = "orbita_version"

// pickVersion sends a visitor to the old or the new version. The cookie holds
// a place from 0 to 99, so a visitor moves to the new version once, as the
// share grows, and does not jump between them. Called with q locked.
func (q *queue) pickVersion(w http.ResponseWriter, r *http.Request, id, prefix string) string {
	if len(id) < 3 || id[:2] != "p-" {
		return id
	}
	p := q.project(id[2:])
	if p == nil || p.Canary == nil {
		return id
	}
	c := "c-" + p.ID
	s := q.service(c)
	if s == nil || len(q.routes(s)) == 0 {
		return id // not up yet, or down: nobody has to see that
	}
	place := -1
	if k, err := r.Cookie(canaryCookie); err == nil {
		if n, err := strconv.Atoi(k.Value); err == nil && n >= 0 && n < 100 {
			place = n
		}
	}
	if place < 0 {
		place = rand.IntN(100)
		path := prefix
		if path == "" {
			path = "/"
		}
		http.SetCookie(w, &http.Cookie{Name: canaryCookie, Value: strconv.Itoa(place), Path: path, MaxAge: 7 * 86400, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	}
	if place < p.Canary.Percent {
		return c
	}
	return id
}

// canaryCopies keeps the new version in step with its share.
func canaryCopies(p Project) int {
	if p.Canary == nil {
		return 0
	}
	return max(1, (p.Replicas*p.Canary.Percent+99)/100)
}

func (p *Project) logRollout(e rolloutEvent) {
	p.RolloutLog = append(slices.Clone(p.RolloutLog), e)
	if n := len(p.RolloutLog); n > 50 {
		p.RolloutLog = p.RolloutLog[n-50:]
	}
}

// singleWriter: two versions must not write to one disk at the same time.
func (p Project) singleWriter() bool { return p.Volume != "" || len(p.Disks) > 0 }

// startCanary gives a deployment the first share. The caller saves.
func (p *Project) startCanary(dep string, percent int, auto bool, now time.Time, by string) {
	p.Canary = &Canary{Deployment: dep, Percent: percent, Started: now.Unix(), StepAt: now.Unix(), Auto: auto}
	p.logRollout(rolloutEvent{At: now.Unix(), What: "start", Deployment: dep, Percent: percent, By: by})
}

// switchTo makes a version the only one and begins to watch it.
func (p *Project) switchTo(dep string, now time.Time) {
	if p.Production != dep {
		p.Previous, p.Production, p.SwitchedAt = p.Production, dep, now.Unix()
	}
	p.Canary = nil
}

// rolloutAction controls the publication. Called with q locked; the caller
// saves and refreshes the services.
func (q *queue) rolloutAction(db *database, i int, a projectRequest, by string, now time.Time) error {
	p := db.Projects[i]
	switch a.Action {
	case "rollout":
		r := a.Rollout
		if err := r.check(); err != nil {
			return err
		}
		if r.On && p.singleWriter() {
			return bad("Проект пишет на постоянный диск, поэтому две версии одновременно работать не могут. Постепенная публикация для него недоступна")
		}
		p.Rollout = r
	case "canary-start":
		d := q.deployment(a.Deployment)
		switch {
		case d == nil || d.Project != p.ID || d.State != "ready":
			return bad("Выберите готовую версию этого проекта")
		case p.Production == "":
			return bad("У проекта ещё нет рабочей версии: опубликуйте эту сразу")
		case d.ID == p.Production:
			return bad("Эта версия уже получает все запросы")
		case p.singleWriter():
			return bad("Проект пишет на постоянный диск, поэтому две версии одновременно работать не могут. Опубликуйте версию целиком")
		case a.Percent < 1 || a.Percent > 100:
			return badAt("Percent", "Доля — от 1 до 100%")
		}
		p.startCanary(d.ID, a.Percent, false, now, by)
	case "canary-set":
		if p.Canary == nil {
			return bad("Постепенная публикация не выполняется")
		}
		if a.Percent < 1 || a.Percent > 100 {
			return badAt("Percent", "Доля — от 1 до 100%")
		}
		c := *p.Canary
		c.Percent, c.StepAt, c.Auto = a.Percent, now.Unix(), false
		p.Canary = &c
		p.logRollout(rolloutEvent{At: now.Unix(), What: "step", Deployment: c.Deployment, Percent: c.Percent, By: by})
	case "canary-finish":
		if p.Canary == nil {
			return bad("Постепенная публикация не выполняется")
		}
		dep := p.Canary.Deployment
		p.switchTo(dep, now)
		p.logRollout(rolloutEvent{At: now.Unix(), What: "finish", Deployment: dep, Percent: 100, By: by})
	case "canary-abort":
		if p.Canary == nil {
			return bad("Постепенная публикация не выполняется")
		}
		p.logRollout(rolloutEvent{At: now.Unix(), What: "abort", Deployment: p.Canary.Deployment, Back: p.Production, By: by})
		p.Canary = nil
	}
	db.Projects[i] = p
	return q.checkQuota(p.Owner, db.Projects, q.Domains)
}

// watchRollouts moves publications on and takes bad versions back. Called
// with q locked, every few seconds.
func (q *queue) watchRollouts(now time.Time) {
	var db *database
	edit := func(i int) *Project {
		if db == nil {
			c := q.database
			c.Projects = slices.Clone(q.Projects)
			db = &c
		}
		return &db.Projects[i]
	}
	for i, p := range q.Projects {
		g := p.Rollout.Guard
		g.defaults()
		back := func(dep, to, why string, s versionStats) {
			x := edit(i)
			x.Canary, x.SwitchedAt = nil, 0
			x.Production = to
			x.logRollout(rolloutEvent{At: now.Unix(), What: "rollback", Deployment: dep, Back: to, Reason: why, Requests: s.Requests, ErrorPct: s.ErrorPct, P95MS: s.P95, Fails: s.Fails})
			q.tell(p, "rollback", "новая версия снята, запросы вернулись на предыдущую. "+why+". Данные и базы не откатывались", "")
			log.Printf("project %s: rolled back %s: %s", p.Name, dep, why)
		}
		if c := p.Canary; c != nil {
			d := q.deployment(c.Deployment)
			if d == nil || d.State != "ready" {
				edit(i).Canary = nil
				continue
			}
			s := q.versionStats(c.Deployment, g.WindowMin, c.Started, now)
			if why := g.broken(s); why != "" {
				back(c.Deployment, p.Production, why, s)
				continue
			}
			if !c.Auto || p.Rollout.StepMinutes == 0 || now.Unix()-c.StepAt < int64(p.Rollout.StepMinutes)*60 {
				continue
			}
			up := false
			for _, r := range q.replicas {
				up = up || r.Service == "c-"+p.ID && r.State == "running"
			}
			// A quiet site waits for enough visitors, but not for ever.
			quiet := g.On && q.versionStats(c.Deployment, 59, c.StepAt, now).Requests < g.MinRequests && now.Unix()-c.StepAt < int64(p.Rollout.StepMinutes)*240
			if !up || quiet {
				continue
			}
			next := 100
			for _, step := range p.Rollout.Steps {
				if step > c.Percent {
					next = step
					break
				}
			}
			x := edit(i)
			if next >= 100 {
				x.switchTo(c.Deployment, now)
				x.logRollout(rolloutEvent{At: now.Unix(), What: "finish", Deployment: c.Deployment, Percent: 100, Requests: s.Requests, ErrorPct: s.ErrorPct, P95MS: s.P95})
				q.tell(p, "rolled-out", "новая версия получает все запросы", "")
				continue
			}
			n := *c
			n.Percent, n.StepAt = next, now.Unix()
			x.Canary = &n
			x.logRollout(rolloutEvent{At: now.Unix(), What: "step", Deployment: c.Deployment, Percent: next, Requests: s.Requests, ErrorPct: s.ErrorPct, P95MS: s.P95})
			continue
		}
		// A version published at once is watched for the same window.
		if g.On && p.SwitchedAt > 0 && p.Previous != "" {
			if now.Unix()-p.SwitchedAt > int64(g.WindowMin)*60 {
				edit(i).SwitchedAt = 0
				continue
			}
			old := q.deployment(p.Previous)
			if old == nil || old.State != "ready" {
				continue
			}
			s := q.versionStats(p.Production, g.WindowMin, p.SwitchedAt, now)
			if why := g.broken(s); why != "" {
				back(p.Production, p.Previous, why, s)
			}
		}
	}
	if db != nil {
		q.syncServices(db, now)
		if err := q.save(*db); err != nil {
			log.Print(err)
			return
		}
		q.placeServices(now)
	}
}

// versionTraffic is a version that gets traffic now.
type versionTraffic struct {
	Deployment string
	Percent    int
	versionStats
	Running, Copies int
	Since           int64 `json:",omitempty"`
}

func (q *queue) versionViews(p Project, now time.Time) []versionTraffic {
	if p.Production == "" || p.Canary == nil && p.SwitchedAt == 0 && !p.Rollout.On && !p.Rollout.Guard.On {
		return nil
	}
	view := func(dep, service string, percent, copies int, since int64) versionTraffic {
		v := versionTraffic{Deployment: dep, Percent: percent, Copies: copies, Since: since}
		w := p.Rollout.Guard
		w.defaults()
		v.versionStats = q.versionStats(dep, w.WindowMin, 0, now)
		for _, r := range q.replicas {
			if s := q.service(r.Service); r.Service == service && s != nil && s.Deployment == dep && r.State == "running" && !r.Draining {
				v.Running++
			}
		}
		return v
	}
	if c := p.Canary; c != nil {
		return []versionTraffic{view(p.Production, "p-"+p.ID, 100-c.Percent, p.Replicas, 0), view(c.Deployment, "c-"+p.ID, c.Percent, canaryCopies(p), c.Started)}
	}
	return []versionTraffic{view(p.Production, "p-"+p.ID, 100, p.Replicas, p.SwitchedAt)}
}
