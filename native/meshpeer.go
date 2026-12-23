package main

// One designated worker owns all the collectives of a group. Persist the
// choice on the root so controller failover cannot split a barrier or KV map.
import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

func clusterOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" || u.Scheme != "https" && !(u.Scheme == "http" && localHost(u.Hostname())) {
		return "", fmt.Errorf("expected HTTPS origin or local HTTP address")
	}
	return u.Scheme + "://" + u.Host, nil
}
func meshOrigins(list string) (map[string]string, error) {
	m := map[string]string{}
	if list == "" {
		return m, nil
	}
	for _, item := range strings.Split(list, ",") {
		name, addr, _ := strings.Cut(strings.TrimSpace(item), "=")
		origin, err := clusterOrigin(addr)
		if err != nil || !safeName.MatchString(name) || m[name] != "" {
			return nil, fmt.Errorf("ORBITA_MESH_PEERS: expected unique name=https://host")
		}
		m[name] = origin
	}
	return m, nil
}

// meshSite is the device that leads a group. With an Origin programs reach it
// at that HTTPS address, without one over the exchange port (meshlocal.go).
type meshSite struct {
	Origin, Binding string
	Name            string   `json:",omitempty"`
	Addrs           []string `json:",omitempty"`
	Pin             string   `json:",omitempty"`
	Again           bool     `json:",omitempty"` // Main has repeated the group
}

// leadsMesh is the site of a device that may lead groups, nil if it may not.
// Called with q locked.
func (q *queue) leadsMesh(n presence) *meshSite {
	s := &meshSite{Binding: meshBinding(n.Node), Name: n.Name}
	if s.Origin = q.meshPeers[n.Name]; s.Origin != "" && n.MeshHost {
		return s
	}
	// Without an address from the administrator it must be known to work.
	if s.Origin = ""; !n.MeshAuto || len(q.meshPeers) > 0 || q.linkRank(n.Name) != 0 {
		return nil
	}
	s.Addrs, s.Pin = q.peerAddrs(n), n.PeerPin
	if len(s.Addrs) == 0 {
		return nil
	}
	return s
}

func meshBinding(n Node) string { return digest([]byte(n.Name + "\x00" + n.Session)) }

// chooseMesh picks the coordinator of a group. It only passes messages, so
// it need not be able to run the task itself: a small device without
// -allow-code will do. It does see the messages, hence the rules on whose
// data a device may handle (labels, devices open to users) apply.
func (q *queue) chooseMesh(root Job, part Task) *meshSite {
	if !root.Plan.Mesh {
		return nil
	}
	// The one heard from last: a device that just died is listed for a while.
	var best *meshSite
	var seen time.Time
	for _, n := range q.nodes {
		if s := q.leadsMesh(n); s != nil && (best == nil || n.Seen.After(seen)) && !q.Paused[n.Name] && (!part.Shared || q.Shared[n.Name]) && q.hasLabels(Job{Task: part, Parent: root.ID}, n.Node) {
			best, seen = s, n.Seen
		}
	}
	return best
}

// meshReady tells whether a group that is about to start can talk. The site
// was chosen when the task was sent; by the time its turn comes that agent
// may be gone, and then another one, or Main, takes the group. It returns
// false to wait a little: after a restart of Main agents are still arriving.
// Called with q locked.
func (q *queue) meshReady(root Job, part Task, now time.Time) bool {
	if root.MeshSite == nil {
		return true
	}
	if q.meshOnline(root) {
		return true
	}
	if now.Before(q.started.Add(leaseTTL + 15*time.Second)) {
		return false
	}
	i := q.position(root.ID)
	if i < 0 {
		return false
	}
	db := q.database
	db.Jobs = slices.Clone(q.Jobs)
	db.Jobs[i].MeshSite = q.chooseMesh(root, part)
	return q.save(db) == nil
}

// leads tells whether a device is still the one a group was given to.
func (q *queue) leads(n presence, s *meshSite) bool {
	if s.Binding != meshBinding(n.Node) {
		return false
	}
	if s.Origin == "" {
		return n.MeshAuto
	}
	return n.MeshHost && s.Origin == q.meshPeers[n.Name]
}

func (q *queue) meshOnline(root Job) bool {
	for _, n := range q.nodes {
		if q.leads(n, root.MeshSite) {
			return true
		}
	}
	return false
}

// meshPatience is how long a running group waits for its coordinator to
// reconnect, on top of the time it takes to notice the loss.
const meshPatience = time.Minute

// failLostMesh ends running groups whose coordinator is gone for good: its
// memory held the steps, and the parts would wait for answers until their own
// timeouts. Called with q locked.
func (q *queue) failLostMesh(now time.Time) {
	idx := q.index()
	lost := map[string]time.Time{}
	var db *database
	var again []Job
	for _, i := range idx.pending {
		j := q.Jobs[i]
		if j.Parent == "" || j.MeshToken == "" || q.leases[j.ID].Owner == "" {
			continue
		}
		root, ok := q.find(j.Parent)
		if !ok || root.MeshSite == nil || q.meshOnline(root) {
			continue
		}
		since, known := q.meshLost[root.ID]
		if !known {
			since = now
		}
		if _, seen := lost[root.ID]; seen {
			continue
		}
		lost[root.ID] = since
		if now.Sub(since) < meshPatience {
			continue
		}
		if db == nil {
			c := q.database
			c.Jobs = slices.Clone(q.Jobs)
			db = &c
		}
		db.Jobs[i].Attempts = db.Jobs[i].Retries // one part cannot start over alone
		msg := "узел Mesh " + root.MeshSite.Name + " отключился. Повторите группу целиком"
		if root.Retries > 0 {
			msg = "узел Mesh " + root.MeshSite.Name + " отключился. Группа запущена заново автоматически"
			again = append(again, root)
		}
		q.settle(db, i, Result{Error: msg}, "", now)
		q.note("mesh-lost", root.Name, root.MeshSite.Name)
	}
	q.meshLost = lost
	if db != nil {
		q.finishGroups(db, now)
		if err := q.save(*db); err != nil {
			log.Print(err)
			return
		}
	}
	// Parts often fail before the loss of the device is noticed.
	for _, j := range q.Jobs {
		if j.Plan != nil && j.State == "failed" && j.Retries > 0 && j.MeshSite != nil && !j.MeshSite.Again && now.Unix()-j.Finished < 120 &&
			!q.meshOnline(j) && now.Sub(q.started) > leaseTTL+15*time.Second && !slices.ContainsFunc(again, func(r Job) bool { return r.ID == j.ID }) {
			again = append(again, j)
			q.note("mesh-lost", j.Name, j.MeshSite.Name)
		}
	}
	// The retries the sender allowed cover a repeat of the whole group.
	for _, root := range again {
		done := q.database
		done.Jobs = slices.Clone(q.Jobs)
		if i := q.position(root.ID); i >= 0 {
			site := *root.MeshSite
			site.Again = true
			done.Jobs[i].MeshSite = &site
			if err := q.save(done); err != nil {
				log.Print(err)
				continue
			}
		}
		if _, err := q.changeGroup(root, request{Action: "repeat", lostMesh: true}, now); err != nil {
			log.Print(err)
		}
	}
}

type meshPermit struct {
	Token string
	Parts int
}

func (q *queue) meshPermits(p Poll, key string) map[string]meshPermit {
	out := map[string]meshPermit{}
	n := q.nodes[p.Session]
	if !n.MeshHost && !n.MeshAuto || n.Name != p.Name || n.Key != key {
		return nil
	}
	for _, i := range q.index().pending {
		j := &q.Jobs[i]
		if j.Plan != nil && j.Plan.Mesh && j.MeshSite != nil && q.leads(n, j.MeshSite) {
			out[j.ID] = meshPermit{j.MeshToken, j.Plan.Parts}
		}
	}
	return out
}

type meshWorker struct {
	base, key      string
	node           Node
	mu             sync.Mutex
	fetch          sync.Mutex
	groups         map[string]*meshGroup
	checked, valid time.Time
}

func (m *meshWorker) refresh(ctx context.Context) {
	m.fetch.Lock()
	defer m.fetch.Unlock()
	if time.Since(m.checked) < 250*time.Millisecond {
		return
	}
	m.checked = time.Now()
	var permits map[string]meshPermit
	if send(ctx, client, m.base, "mesh/control", m.key, Poll{Node: m.node}, &permits) != nil || permits == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	next := map[string]*meshGroup{}
	for id, p := range permits {
		g := m.groups[id]
		if g == nil || g.token != p.Token {
			g = newMeshGroup(p.Token, p.Parts)
		}
		next[id] = g
	}
	m.groups = next
	m.valid = time.Now().Add(leaseTTL)
}
func (m *meshWorker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	cw := &countWriter{ResponseWriter: w}
	w = cw
	defer func() { meshCarried.Add(uint64(max(0, r.ContentLength) + cw.bytes)) }()
	rest, ok := strings.CutPrefix(r.URL.Path, "/mesh/")
	id, op, _ := strings.Cut(rest, "/")
	if !ok || id == "" || op == "" {
		http.NotFound(w, r)
		return
	}
	m.mu.Lock()
	g := m.groups[id]
	need := g == nil || time.Now().After(m.valid)
	m.mu.Unlock()
	// A group may have been submitted just after a background refresh.
	// Coalesce simultaneous misses without rejecting the very first step.
	for attempt := 0; need && attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(260 * time.Millisecond):
			}
		}
		m.refresh(r.Context())
		m.mu.Lock()
		g = m.groups[id]
		if time.Now().After(m.valid) {
			g = nil
		}
		need = g == nil
		m.mu.Unlock()
	}
	if g == nil || !sameKey(r.Header.Get("X-Mesh-Token"), g.token) {
		http.Error(w, "invalid mesh grant", 403)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	g.serve(w, r, op)
}

// keep renews the permissions of groups this device leads.
func (m *meshWorker) keep() {
	for range time.Tick(3 * time.Second) {
		m.mu.Lock()
		busy := len(m.groups) > 0
		m.mu.Unlock()
		if busy {
			m.refresh(context.Background())
		}
	}
}
func (m *meshWorker) run(addr string) error {
	s := http.Server{Addr: addr, Handler: m, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 30 * time.Second}
	return s.ListenAndServe()
}

// Older agents know only Main's URL. Keep them in the same group without
// forwarding arbitrary client headers, credentials or redirects.
func forwardMesh(w http.ResponseWriter, r *http.Request, origin string) {
	passMesh(w, r, streamClient, origin)
}

func passMesh(w http.ResponseWriter, r *http.Request, c *http.Client, origin string) {
	req, err := http.NewRequestWithContext(r.Context(), r.Method, origin+r.URL.RequestURI(), http.MaxBytesReader(w, r.Body, meshMaxBody))
	if err != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	req.Header.Set("X-Mesh-Token", r.Header.Get("X-Mesh-Token"))
	resp, err := c.Do(req)
	if _, large := errors.AsType[*http.MaxBytesError](err); large {
		http.Error(w, "Сообщение больше 8 МиБ", http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil {
		http.Error(w, "mesh worker unavailable", 502)
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}
