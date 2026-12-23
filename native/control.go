package main

// What the panel shows about the cluster's own machinery: controllers,
// gateways, how devices reach each other and how much data went past Main.
// Changes that an administrator should know about go to the journal and to
// the notification address.

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"time"
)

/* Journal */

// note writes an event of the cluster itself, not of a person, to the
// journal. Safe with the lock held.
func (q *queue) note(action, target, detail string) {
	go q.writeAudit(auditEntry{Time: time.Now().Unix(), Action: action, Name: target, Detail: detail, By: "Орбита"})
}

// announce tells about an event in the journal and to the notification
// address. Called with q locked.
func (q *queue) announce(action, target, detail, text string) {
	q.note(action, target, detail)
	q.tellCluster(action, text)
}

/* Gateways */

const (
	gatewayQuiet  = 20 * time.Second // without a report: lost
	gatewayForget = 24 * time.Hour
	maxGateways   = 32
)

// GatewayKey lets one gateway in; only its digest is kept.
type GatewayKey struct {
	Name, Hash string
	Created    int64
}

type gatewayInfo struct {
	Name, URL, Version string
	Seen               time.Time
	lost               bool
	serving            map[string]int // copies of a service it holds tunnels to
}

// gatewayName finds whom a gateway key belongs to: a key from the panel or
// the one Main was started with. Called with q locked.
func (q *queue) gatewayName(key string) (string, bool) {
	if key == "" || len(key) > 256 {
		return "", false
	}
	if sameKey(key, q.gatewayKey) {
		return "", true
	}
	h := digest([]byte(key))
	for _, k := range q.GatewayKeys {
		if sameKey(h, k.Hash) {
			return k.Name, true
		}
	}
	return q.gatewayDevice(key)
}

func (q *queue) gatewayAllowed(key string) bool {
	q.Lock()
	defer q.Unlock()
	_, ok := q.gatewayName(key)
	return ok
}

func (q *queue) gatewayAction(a request, now time.Time) (any, error) {
	if !safeName.MatchString(a.Name) {
		return nil, bad("Название шлюза: от 1 до 64 букв, цифр, точек, дефисов или подчёркиваний")
	}
	db := q.database
	db.GatewayKeys = slices.Clone(q.GatewayKeys)
	i := slices.IndexFunc(db.GatewayKeys, func(k GatewayKey) bool { return k.Name == a.Name })
	if a.Action == "gateway-issue" {
		if i >= 0 {
			return nil, bad("Шлюз с таким названием уже есть. Отзовите прежний ключ или выберите другое название")
		}
		if len(db.GatewayKeys) >= maxGateways {
			return nil, bad(fmt.Sprintf("Не более %d шлюзов", maxGateways))
		}
		k := rand.Text() + rand.Text()
		db.GatewayKeys = append(db.GatewayKeys, GatewayKey{a.Name, digest([]byte(k)), now.Unix()})
		return map[string]string{"Token": k}, q.save(db)
	}
	if i < 0 {
		return nil, bad("Шлюз не найден")
	}
	db.GatewayKeys = slices.Delete(db.GatewayKeys, i, i+1)
	for id, g := range q.gateways {
		if g.Name == a.Name {
			delete(q.gateways, id)
		}
	}
	return true, q.save(db)
}

// registerGateway notes a report. Called with q locked.
func (q *queue) registerGateway(rep gatewayReport, now time.Time) {
	if rep.Gateway == "" {
		return
	}
	if u, err := clusterOrigin(rep.URL); err != nil {
		rep.URL = ""
	} else {
		rep.URL = u
	}
	// A gateway that starts again is the same one.
	id := rep.URL
	if id == "" {
		id = rep.Name
	}
	if q.gateways == nil {
		q.gateways = map[string]*gatewayInfo{}
	}
	g := q.gateways[id]
	if g == nil {
		if len(q.gateways) >= 2*maxGateways {
			return
		}
		g = &gatewayInfo{}
		q.gateways[id] = g
		q.notify()
	}
	if g.lost {
		q.announce("gateway-back", rep.Name, rep.URL, "шлюз "+rep.Name+" снова на связи")
	}
	g.Name, g.URL, g.Version, g.Seen, g.lost, g.serving = clip(rep.Name, 64), rep.URL, clip(rep.Version, 32), now, false, rep.Serving
	q.addFlow(now, flowHour{Direct: rep.Direct, Relay: rep.Relay})
}

// gatewayURLs are the gateways hosting agents should keep tunnels to. One
// that is silent stays for a while: it may just be starting again. Called
// with q locked.
func (q *queue) gatewayURLs() []string {
	var out []string
	for _, g := range q.gateways {
		if g.URL != "" && time.Since(g.Seen) < 15*time.Minute {
			out = append(out, g.URL)
		}
	}
	slices.Sort(out)
	return out
}

/* Traffic */

// flowHour sums the bytes of one hour by the way they took.
type flowHour struct {
	T                                 int64
	Direct, Relay, Edge, Mesh, InMain uint64
}

const flowHours = 24

func (q *queue) addFlow(now time.Time, f flowHour) {
	if f == (flowHour{}) {
		return
	}
	t := now.Unix() / 3600 * 3600
	if n := len(q.flow); n == 0 || q.flow[n-1].T != t {
		q.flow = append(q.flow, flowHour{T: t})
		for q.flow[0].T <= t-flowHours*3600 {
			q.flow = q.flow[1:]
		}
	}
	h := &q.flow[len(q.flow)-1]
	h.Direct, h.Relay, h.Edge, h.Mesh, h.InMain = h.Direct+f.Direct, h.Relay+f.Relay, h.Edge+f.Edge, h.Mesh+f.Mesh, h.InMain+f.InMain
}

// flowTotal sums the last day. Called with q locked.
func (q *queue) flowTotal(now time.Time) flowHour {
	q.addFlow(now, flowHour{InMain: q.mainBytes.Swap(0)})
	var sum flowHour
	for _, h := range q.flow {
		if h.T > now.Unix()-flowHours*3600 {
			sum.Direct, sum.Relay, sum.Edge, sum.Mesh, sum.InMain = sum.Direct+h.Direct, sum.Relay+h.Relay, sum.Edge+h.Edge, sum.Mesh+h.Mesh, sum.InMain+h.InMain
		}
	}
	return sum
}

func (q *queue) flowPath() string { return q.file + ".flow.json" }

func (q *queue) loadFlow() {
	b, err := os.ReadFile(q.flowPath())
	if err != nil {
		return
	}
	var list []flowHour
	if json.Unmarshal(b, &list) == nil && len(list) <= flowHours+1 {
		q.Lock()
		q.flow = list
		q.Unlock()
	}
}

func (q *queue) saveFlow() {
	q.Lock()
	q.flowTotal(time.Now())
	b, err := json.Marshal(q.flow)
	q.Unlock()
	if err == nil {
		err = atomicWrite(q.flowPath(), b)
	}
	if err != nil {
		log.Print("traffic: ", err)
	}
}

/* Watching */

type netWatch struct {
	closed   map[string]bool // devices whose port nobody reaches
	standbys bool            // there was a spare controller
	told     bool            // the change of the controller is announced
}

// standbys counts controllers ready to take over. Called with q locked.
func (q *queue) standbys() int {
	n := 0
	for _, m := range q.members {
		if m.State == "standby" && m.Age < memberQuiet {
			n++
		}
	}
	return n
}

// watchNetwork runs every few seconds. Called with q locked.
func (q *queue) watchNetwork(now time.Time) {
	w := &q.netWatch
	if w.closed == nil {
		w.closed = map[string]bool{}
	}
	if !w.told {
		w.told = true
		if q.tookFrom != "" {
			q.announce("leader", self.Host, "вместо "+q.tookFrom, "управление принял Main "+self.Host+" вместо "+q.tookFrom)
		}
	}
	for id, g := range q.gateways {
		quiet := now.Sub(g.Seen)
		if quiet > gatewayQuiet && !g.lost {
			g.lost = true
			q.announce("gateway-lost", g.Name, g.URL, "шлюз "+g.Name+" не отвечает")
			q.notify()
		}
		if quiet > gatewayForget {
			delete(q.gateways, id)
		}
	}
	// Others need a moment to come back after a change of the controller.
	if now.Sub(q.started) < time.Minute {
		return
	}
	if q.claims != nil {
		spare := q.standbys() > 0
		if w.standbys && !spare {
			q.announce("standby-lost", "", "", "резервных Main не осталось: при отказе активного управление перейдёт некому")
		}
		if !w.standbys && spare {
			q.note("standby-ready", "", "")
		}
		w.standbys = spare
	}
	online := map[string]bool{}
	for _, p := range q.nodes {
		online[p.Name] = true
		l, ok := q.peerLinks[p.Name]
		if !ok || l.Tried == 0 || len(q.peerAddrs(p)) == 0 {
			continue
		}
		if shut := l.OK == 0; shut != w.closed[p.Name] {
			if w.closed[p.Name] = shut; shut {
				q.announce("peer-closed", p.Name, fmt.Sprintf("порт %d", p.PeerPort), fmt.Sprintf("другие устройства не могут подключиться к %s, порт %d: данные идут в обход, медленнее", p.Name, p.PeerPort))
			} else {
				q.note("peer-open", p.Name, l.Addr)
			}
		}
	}
	for name := range w.closed {
		if !online[name] {
			delete(w.closed, name)
		}
	}
	for name := range q.peerLinks {
		if !online[name] {
			delete(q.peerLinks, name)
		}
	}
}

/* For the panel */

type gatewayView struct {
	Name, URL, Version string
	Seen               int64
	Lost               bool
	Serving            map[string]int `json:",omitempty"`
}
type controlView struct {
	Host     string
	HA       bool
	Since    int64 // when this Main took over
	Prev     string
	Members  []member      `json:",omitempty"`
	Gateways []gatewayView `json:",omitempty"`
	// Waiting are gateways with a key that have never connected.
	Waiting  []string `json:",omitempty"`
	Keys     []string `json:",omitempty"`
	Flow     flowHour
	Exchange string              // the setting
	Fixed    bool                // addresses come from ORBITA_PEERS
	Links    map[string]peerLink `json:",omitempty"`
	// Devices that are gateways, and what Main sees of them from outside.
	Edges  map[string]gatewayCheck `json:",omitempty"`
	Direct []string                `json:",omitempty"` // addresses that lead to Main itself
}

func (q *queue) controlView(now time.Time) controlView {
	v := controlView{Host: self.Host, HA: q.claims != nil, Since: q.started.Unix(), Prev: q.tookFrom, Members: q.members, Flow: q.flowTotal(now), Exchange: q.Settings.Peer, Fixed: len(q.peers) > 0}
	if len(q.peerLinks) > 0 {
		v.Links = map[string]peerLink{}
		for k, l := range q.peerLinks {
			v.Links[k] = l
		}
	}
	v.Direct = q.directMains()
	for name, a := range q.Agents {
		if a.Gateway != "" {
			if v.Edges == nil {
				v.Edges = map[string]gatewayCheck{}
			}
			c := q.edgeChecks[name]
			if c.Host != a.Gateway {
				c = gatewayCheck{Host: a.Gateway}
			}
			v.Edges[name] = c
		}
	}
	here := map[string]bool{}
	for _, g := range q.gateways {
		here[g.Name] = true
		v.Gateways = append(v.Gateways, gatewayView{g.Name, g.URL, g.Version, g.Seen.Unix() / 10 * 10, g.lost, g.serving})
	}
	slices.SortFunc(v.Gateways, func(a, b gatewayView) int { return strings.Compare(a.Name+a.URL, b.Name+b.URL) })
	for _, k := range q.GatewayKeys {
		v.Keys = append(v.Keys, k.Name)
		if !here[k.Name] {
			v.Waiting = append(v.Waiting, k.Name)
		}
	}
	return v
}
