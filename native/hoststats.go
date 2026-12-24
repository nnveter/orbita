package main

// Requests to hosted projects: totals of the last day in five-minute steps,
// popular pages, visitors, uptime, and a log of recent requests. Kept in
// memory and saved next to the state now and then; losing a few minutes of
// statistics after a crash is fine.

import (
	"encoding/json"
	"hash/fnv"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

const (
	statStep    = 300 // seconds
	statBuckets = 24 * 3600 / statStep
	accessLines = 500
	maxPaths    = 500
	maxVisitors = 50000
)

// latencyEdges are upper bounds of the latency histogram in milliseconds.
var latencyEdges = [...]int{5, 10, 25, 50, 100, 200, 400, 800, 1500, 3000, 10000}

type statBucket struct {
	T             int64
	N, C3, C4, C5 int
	Bytes         int64
	Hist          [len(latencyEdges) + 1]int
	Up, Down      int
	Visitors      int
}

type accessEntry struct {
	Time             int64 // milliseconds
	Method, Path, IP string
	Code, MS         int
	Bytes            int64
	Agent, Referer   string `json:",omitempty"`
}

type siteStats struct {
	Buckets []statBucket // oldest first
	Paths   map[string]int
	Refs    map[string]int
	Day     int64 // the day Paths and Refs belong to
	seen    map[uint64]bool
	log     []accessEntry
}

func (s *siteStats) bucket(now time.Time) *statBucket {
	t := now.Unix() / statStep * statStep
	if n := len(s.Buckets); n == 0 || s.Buckets[n-1].T < t {
		s.Buckets = append(s.Buckets, statBucket{T: t})
		for len(s.Buckets) > 0 && s.Buckets[0].T <= t-statBuckets*statStep {
			s.Buckets = s.Buckets[1:]
		}
	}
	if day := now.Unix() / 86400; s.Day != day || s.Paths == nil {
		s.Day, s.Paths, s.Refs, s.seen = day, map[string]int{}, map[string]int{}, map[uint64]bool{}
	}
	if s.seen == nil {
		s.seen = map[uint64]bool{}
	}
	return &s.Buckets[len(s.Buckets)-1]
}

func (q *queue) site(id string) *siteStats {
	if q.sites == nil {
		q.sites = map[string]*siteStats{}
	}
	s := q.sites[id]
	if s == nil {
		s = &siteStats{}
		q.sites[id] = s
	}
	return s
}

// countWriter notes the status and size of a response. Unwrap keeps
// flushing and WebSocket upgrades working.
type countWriter struct {
	http.ResponseWriter
	code  int
	bytes int64
}

func (w *countWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *countWriter) WriteHeader(c int) {
	if w.code == 0 && (c >= 200 || c == http.StatusSwitchingProtocols) {
		w.code = c
	}
	w.ResponseWriter.WriteHeader(c)
}
func (w *countWriter) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = 200
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

func bump(m map[string]int, k string) {
	if _, ok := m[k]; ok || len(m) < maxPaths {
		m[k]++
	}
}

// siteHit describes one finished request to a service.
type siteHit struct {
	Service, Method, Path, Addr string
	Host                        string `json:",omitempty"`
	Agent, Referer              string `json:",omitempty"`
	Code, MS                    int
	Bytes                       int64
	Time                        int64 // milliseconds
}

// countRequest records a finished request.
func (q *queue) countRequest(id, method, path, addr, agent, referer, host string, upgrade bool, w *countWriter, took time.Duration) {
	now := time.Now()
	ms := int(took.Milliseconds())
	code := w.code
	if code == 0 {
		if code = 499; upgrade { // the visitor left before the answer
			code = http.StatusSwitchingProtocols
		}
	}
	q.Lock()
	defer q.Unlock()
	if !q.edgeOnly {
		q.mainBytes.Add(uint64(w.bytes))
	}
	q.addHit(siteHit{id, method, clip(path, 300), addr, clip(host, 100), clip(agent, 200), clip(referer, 200), code, ms, w.bytes, now.UnixMilli()})
}

// addHit adds a request to the statistics; a gateway collects them for Main.
// Called with q locked.
func (q *queue) addHit(h siteHit) {
	if q.service(h.Service) == nil {
		return
	}
	if q.edgeOnly {
		if len(q.hits) < maxHits {
			q.hits = append(q.hits, h)
		}
		if t := q.traffic[h.Service]; t != nil {
			t.bytes += uint64(h.Bytes)
		}
		return
	}
	code, ms := h.Code, h.MS
	q.countVersion(h.Service, code, ms, time.Now())
	s := q.site(h.Service)
	b := s.bucket(time.Now())
	b.N++
	b.Bytes += h.Bytes
	switch code / 100 {
	case 3:
		b.C3++
	case 4:
		b.C4++
	case 5:
		b.C5++
	}
	i := 0
	for i < len(latencyEdges) && ms > latencyEdges[i] {
		i++
	}
	if code != http.StatusSwitchingProtocols {
		b.Hist[i]++
	}
	if code < 400 {
		bump(s.Paths, clip(h.Path, 200))
	}
	if r := refererHost(h.Referer); r != "" && r != h.Host {
		bump(s.Refs, r)
	}
	sum := fnv.New64a()
	sum.Write([]byte(h.Addr + "\x00" + h.Agent))
	if v := sum.Sum64(); !s.seen[v] && len(s.seen) < maxVisitors {
		s.seen[v] = true
		b.Visitors++
	}
	s.log = append(s.log, accessEntry{h.Time, h.Method, h.Path, h.Addr, code, ms, h.Bytes, h.Agent, h.Referer})
	if len(s.log) > accessLines*5/4 {
		s.log = append([]accessEntry(nil), s.log[len(s.log)-accessLines:]...)
	}
}

func refererHost(r string) string {
	_, rest, ok := strings.Cut(r, "://")
	if !ok {
		return ""
	}
	h, _, _ := strings.Cut(rest, "/")
	return clip(strings.ToLower(h), 100)
}

func (q *queue) sampleUptime(id string, up bool, now time.Time) {
	b := q.site(id).bucket(now)
	if up {
		b.Up++
	} else {
		b.Down++
	}
}

type nameCount struct {
	Name  string
	Count int
}

func topCounts(m map[string]int, n int) []nameCount {
	out := []nameCount{}
	for k, v := range m {
		out = append(out, nameCount{k, v})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Count > out[j].Count || out[i].Count == out[j].Count && out[i].Name < out[j].Name
	})
	return out[:min(n, len(out))]
}

// percentile reads a latency from the histogram: the upper bound of the
// step the share falls into.
func percentile(h [len(latencyEdges) + 1]int, share float64) int {
	total := 0
	for _, n := range h {
		total += n
	}
	if total == 0 {
		return 0
	}
	left := int(share*float64(total) + 0.999999)
	for i, n := range h {
		if left -= n; left <= 0 {
			return latencyEdges[min(i, len(latencyEdges)-1)]
		}
	}
	return latencyEdges[len(latencyEdges)-1]
}

// statsView sums a service's last day into steps of an hour quarter.
// Called with q locked.
func (q *queue) statsView(id string, now time.Time) map[string]any {
	type point struct {
		T                   int64
		N, C4, C5, P50, P95 int
		Bytes               int64
		Visitors            int
	}
	const step = 900
	s := q.site(id)
	s.bucket(now)
	end := now.Unix()/step*step + step
	points := make([]point, 96)
	hists := make([][len(latencyEdges) + 1]int, 96)
	for i := range points {
		points[i].T = end - int64(96-i)*step
	}
	var all [len(latencyEdges) + 1]int
	var total statBucket
	for _, b := range s.Buckets {
		i := int((b.T - points[0].T) / step)
		if i < 0 || i >= 96 || b.T < points[0].T {
			continue
		}
		p := &points[i]
		p.N, p.C4, p.C5, p.Bytes, p.Visitors = p.N+b.N, p.C4+b.C4, p.C5+b.C5, p.Bytes+b.Bytes, p.Visitors+b.Visitors
		total.N, total.C3, total.C4, total.C5, total.Bytes = total.N+b.N, total.C3+b.C3, total.C4+b.C4, total.C5+b.C5, total.Bytes+b.Bytes
		total.Up, total.Down, total.Visitors = total.Up+b.Up, total.Down+b.Down, total.Visitors+b.Visitors
		for k, n := range b.Hist {
			hists[i][k] += n
			all[k] += n
		}
	}
	for i := range points {
		points[i].P50, points[i].P95 = percentile(hists[i], .5), percentile(hists[i], .95)
	}
	uptime := -1.0
	if n := total.Up + total.Down; n > 0 {
		uptime = 100 * float64(total.Up) / float64(n)
	}
	return map[string]any{"Points": points, "Requests": total.N, "Redirects": total.C3, "ClientErrors": total.C4, "ServerErrors": total.C5, "Bytes": total.Bytes,
		"Visitors": total.Visitors, "P50": percentile(all, .5), "P95": percentile(all, .95), "Uptime": uptime, "Paths": topCounts(s.Paths, 10), "Referrers": topCounts(s.Refs, 10)}
}

/* Keeping statistics over restarts */

func (q *queue) statsPath() string { return q.file + ".stats.json" }

func (q *queue) loadStats() {
	q.loadFlow()
	b, err := os.ReadFile(q.statsPath())
	if err != nil {
		return
	}
	var m map[string]*siteStats
	if json.Unmarshal(b, &m) != nil {
		return
	}
	q.Lock()
	defer q.Unlock()
	for id, s := range m {
		if s != nil && q.service(id) != nil {
			q.site(id).Buckets, q.sites[id].Paths, q.sites[id].Refs, q.sites[id].Day = s.Buckets, s.Paths, s.Refs, s.Day
		}
	}
}

// saveStats forgets removed services and writes the rest.
func (q *queue) saveStats() {
	q.Lock()
	for id := range q.sites {
		if q.service(id) == nil {
			delete(q.sites, id)
		}
	}
	b, err := json.Marshal(q.sites)
	n := len(q.sites)
	q.Unlock()
	if err == nil && n > 0 {
		err = atomicWrite(q.statsPath(), b)
	}
	if err != nil {
		log.Print("statistics: ", err)
	}
}
