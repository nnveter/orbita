package main

// Gateways fetch a limited route table from the elected Main. Hosting agents
// maintain separate outbound tunnels to each gateway. Only the control API,
// cold starts and operations without a local route need a live controller.
import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

func clusterOrigins(list string) ([]string, error) {
	var out []string
	if list == "" {
		return nil, nil
	}
	for _, item := range strings.Split(list, ",") {
		addr, err := clusterOrigin(strings.TrimSpace(item))
		if err != nil {
			return nil, err
		}
		out = append(out, addr)
	}
	return out, nil
}

func gatewayTicket(secret string) string { return digest([]byte("orbita gateway tunnel\x00" + secret)) }

type gatewayHost struct{ Session, Name, TicketHash string }
type gatewayReplica struct{ ID, Service, Session string }
type gatewayTable struct {
	Gate        []byte   // signs password cookies
	Controllers []string // other Mains, to try when this one is gone
	Domain      string
	Domains     []Domain
	Projects    []Project
	Deployments []Deployment
	Services    []Service
	Hosts       []gatewayHost
	Replicas    []gatewayReplica
}
type edgeLoad struct {
	Requests, Failures uint64
	Peak               int // concurrent requests, including those still open
	Bytes              uint64
}

// gatewayReport is what a gateway tells Main with every request for routes:
// without it autoscaling, sleeping and site statistics would not see visitors.
type gatewayReport struct {
	Gateway            string
	Name, URL, Version string
	Direct, Relay      uint64         // bytes of files it read from devices
	Serving            map[string]int // copies of each service it holds tunnels to
	Load               map[string]edgeLoad
	Hits               []siteHit
}

// maxHits limits the requests described in one report; the rest are counted
// in the load only.
const maxHits = 4000

// Project source, environment, signing keys, storage master key and worker
// credentials must never be copied into an edge snapshot.
func (q *queue) gatewayTable(rep gatewayReport) gatewayTable {
	q.Lock()
	defer q.Unlock()
	now := time.Now()
	q.registerGateway(rep, now)
	view := gatewayTable{Domain: q.domain, Gate: q.gateKey()}
	for _, m := range q.members {
		if m.URL != "" && m.Age < memberQuiet {
			view.Controllers = append(view.Controllers, m.URL)
		}
	}
	for _, d := range q.Domains {
		if d.Verified {
			view.Domains = append(view.Domains, Domain{Name: d.Name, Verified: true, Routes: d.Routes, Redirect: d.Redirect})
		}
	}
	for _, p := range q.Projects {
		view.Projects = append(view.Projects, Project{ID: p.ID, Name: p.Name, Production: p.Production, Canary: p.Canary, Edge: p.Edge})
	}
	for _, d := range q.Deployments {
		if d.Alias != "" {
			view.Deployments = append(view.Deployments, Deployment{ID: d.ID, Project: d.Project, Alias: d.Alias})
		}
	}
	for _, s := range q.Services {
		stopped := s.Stopped || q.suspended(s.Owner)
		view.Services = append(view.Services, Service{ID: s.ID, Name: s.Name, Owner: s.Owner, Project: s.Project, Preview: s.Preview, Stopped: stopped})
		if n := rep.Load[s.ID]; n.Requests > 0 || n.Peak > 0 || n.Bytes > 0 {
			q.addFlow(now, flowHour{Edge: n.Bytes})
			if q.traffic[s.ID] == nil {
				q.traffic[s.ID] = &serviceTraffic{}
			}
			t := q.traffic[s.ID]
			t.Requests += n.Requests
			t.Failures += n.Failures
			if t.gateways == nil {
				t.gateways = map[string]int{}
			}
			t.gateways[rep.Gateway] = max(t.gateways[rep.Gateway], n.Peak)
			q.lastHit[s.ID] = now
			if n.Requests > n.Failures {
				t.served = now
			}
		}
	}
	for _, h := range rep.Hits[:min(len(rep.Hits), maxHits)] {
		q.addHit(h)
	}
	for id, h := range q.hosts {
		p := q.nodes[id]
		if p.Name != "" && h.Secret != "" {
			view.Hosts = append(view.Hosts, gatewayHost{id, p.Name, digest([]byte(gatewayTicket(h.Secret)))})
		}
	}
	for _, r := range q.replicas {
		if r.State == "running" && !r.Draining {
			view.Replicas = append(view.Replicas, gatewayReplica{r.ID, r.Service, r.Session})
		}
	}
	return view
}

func (q *queue) gatewayControl(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/gateway/routes":
		var rep gatewayReport
		if json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&rep) != nil || len(rep.Gateway) > 64 {
			http.Error(w, "bad request", 400)
			return
		}
		q.Lock()
		if name, _ := q.gatewayName(bearer(r)); name != "" {
			rep.Name = name
		}
		q.Unlock()
		writeReply(w, q.gatewayTable(rep), nil)
	case "/gateway/certificate":
		q.gatewayCertificate(w, r)
	case "/gateway/file":
		q.gatewayFile(w, r)
	default:
		http.NotFound(w, r)
	}
}

type gatewayState struct {
	origin string
	until  time.Time
}
type gateway struct {
	mains  []string
	key    string
	stale  time.Duration
	id     string
	url    string // where visitors and agents reach this gateway
	host   string
	edge   *queue // one for the life of the gateway: it counts open requests
	misses int    // failed updates in a row
	state  atomic.Pointer[gatewayState]
}

func newGateway(mains []string, key string, stale time.Duration) *gateway {
	return &gateway{mains: mains, key: key, stale: stale, id: rand.Text(), edge: &queue{edgeOnly: true, chunkMaster: []byte(key), changed: make(chan struct{}),
		hosts: map[string]*hostInfo{}, replicas: map[string]*replica{}, nodes: map[string]presence{}, traffic: map[string]*serviceTraffic{}, lastHit: map[string]time.Time{}}}
}

func (g *gateway) install(origin string, v gatewayTable, now time.Time) {
	q := g.edge
	q.Lock()
	q.gateSecret = v.Gate
	for _, m := range v.Controllers {
		if o, err := clusterOrigin(m); err == nil && !slices.Contains(g.mains, o) && len(g.mains) < 16 {
			g.mains = append(slices.Clone(g.mains), o)
			log.Printf("gateway: new controller %s", o)
		}
	}
	q.domain, q.Domains, q.Projects, q.Deployments, q.Services = v.Domain, v.Domains, v.Projects, v.Deployments, v.Services
	q.Tenants = nil
	services, owners := map[string]bool{}, map[string]bool{}
	for _, s := range v.Services {
		services[s.ID] = true
		if s.Owner != "" && !owners[s.Owner] {
			q.Tenants = append(q.Tenants, Tenant{ID: s.Owner})
			owners[s.Owner] = true
		}
	}
	for id := range q.traffic {
		if !services[id] {
			delete(q.traffic, id)
			delete(q.lastHit, id)
		}
	}
	old, nodes := q.hosts, q.nodes
	q.hosts, q.nodes, q.replicas = map[string]*hostInfo{}, map[string]presence{}, map[string]*replica{}
	for _, h := range v.Hosts {
		q.nodes[h.Session] = presence{Node: Node{Name: h.Name, Session: h.Session}, Key: h.TicketHash}
		if info := old[h.Session]; info != nil && nodes[h.Session].Key == h.TicketHash {
			q.hosts[h.Session] = info
			delete(old, h.Session)
		} else {
			q.hosts[h.Session] = &hostInfo{tunnels: make(chan net.Conn, tunnelPool)}
		}
	}
	for _, x := range v.Replicas {
		q.replicas[x.ID] = &replica{ID: x.ID, Service: x.Service, Session: x.Session, State: "running"}
	}
	q.Unlock()
	g.state.Store(&gatewayState{origin: origin, until: now.Add(g.stale)})
	for _, h := range old {
		for len(h.tunnels) > 0 {
			select {
			case c := <-h.tunnels:
				c.Close()
			default:
			}
		}
	}
}

// report takes what happened since the last one; restore puts it back when
// no controller received it.
func (g *gateway) report() (rep gatewayReport, restore func()) {
	q := g.edge
	q.Lock()
	defer q.Unlock()
	rep = gatewayReport{Gateway: g.id, Name: g.host, URL: g.url, Version: version, Load: map[string]edgeLoad{}, Hits: q.hits,
		Direct: peerReceived.Swap(0), Relay: relayReceived.Swap(0), Serving: map[string]int{}}
	for i := range q.Services {
		if n := len(q.routes(&q.Services[i])); n > 0 {
			rep.Serving[q.Services[i].ID] = n
		}
	}
	q.hits = nil
	for id, t := range q.traffic {
		if t.Requests+t.Failures+t.bytes > 0 || t.Peak > 0 {
			rep.Load[id] = edgeLoad{t.Requests, t.Failures, t.Peak, t.bytes}
		}
		t.Requests, t.Failures, t.Peak, t.bytes = 0, 0, t.Active, 0
	}
	return rep, func() {
		peerReceived.Add(rep.Direct)
		relayReceived.Add(rep.Relay)
		q.Lock()
		defer q.Unlock()
		for id, n := range rep.Load {
			if t := q.traffic[id]; t != nil {
				t.Requests, t.Failures, t.Peak, t.bytes = t.Requests+n.Requests, t.Failures+n.Failures, max(t.Peak, n.Peak), t.bytes+n.Bytes
			}
		}
		q.hits = append(rep.Hits, q.hits...)
		q.hits = q.hits[max(0, len(q.hits)-maxHits):]
	}
}

func (g *gateway) sync(ctx context.Context) error {
	old := g.state.Load()
	rep, restore := g.report()
	candidates := g.mains
	if old != nil && old.origin != "" && len(g.mains) > 1 {
		candidates = []string{old.origin}
		for _, addr := range g.mains {
			if addr != old.origin {
				candidates = append(candidates, addr)
			}
		}
	}
	for _, origin := range candidates {
		var v gatewayTable
		probe, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := send(probe, client, origin, "gateway/routes", g.key, rep, &v)
		cancel()
		if err == nil {
			if old == nil || old.origin != origin {
				log.Printf("gateway: active controller %s", origin)
			}
			g.misses = 0
			g.install(origin, v, time.Now())
			return nil
		}
	}
	restore()
	// One late answer of a busy Main must not turn its API off for visitors.
	if g.misses++; old != nil && old.origin != "" && g.misses >= 3 {
		g.state.Store(&gatewayState{until: old.until})
		log.Print("gateway: controllers unavailable, retaining routes until ", old.until)
	}
	return errors.New("no active controller")
}

// toMain forwards requests over HTTP/1.1: HTTP/2 cannot carry the Upgrade
// that storage and hosting tunnels of agents start with.
var toMain = &http.Transport{
	Proxy:               http.ProxyFromEnvironment,
	DialContext:         (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	TLSNextProto:        map[string]func(string, *tls.Conn) http.RoundTripper{},
	TLSHandshakeTimeout: 5 * time.Second,
	MaxIdleConnsPerHost: 64,
	IdleConnTimeout:     90 * time.Second,
	DisableCompression:  true,
}

// Headers a gateway proves itself with. The proxy in front of Main routes by
// Main's own address, so the visitor's Host travels separately.
const gatewayKeyHeader, gatewayHostHeader, gatewayClientHeader = "X-Orbita-Gateway", "X-Orbita-Host", "X-Orbita-Client"

// fromGateway restores the visitor's Host and address, whatever proxies are
// in between. The headers never go further.
func (q *queue) fromGateway(r *http.Request) {
	if k := r.Header.Get(gatewayKeyHeader); k != "" && q.gatewayAllowed(k) {
		if h := r.Header.Get(gatewayHostHeader); h != "" {
			r.Host = h
		}
		if ip, err := netip.ParseAddr(r.Header.Get(gatewayClientHeader)); err == nil && !ip.Unmap().IsLoopback() {
			r.RemoteAddr = net.JoinHostPort(ip.String(), "1")
			r.Header.Del("X-Forwarded-For")
		}
	}
	r.Header.Del(gatewayClientHeader)
	r.Header.Del(gatewayKeyHeader)
	r.Header.Del(gatewayHostHeader)
}

func (g *gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	st := g.state.Load()
	alive := st != nil && time.Now().Before(st.until)
	if r.Method == "GET" && r.URL.Path == "/gateway/health" {
		// For load balancers: sites work here even without a controller.
		w.Header().Set("Cache-Control", "no-store")
		if !alive {
			http.Error(w, "no routes", 503)
			return
		}
		writeReply(w, map[string]bool{"Controller": st.origin != ""}, nil)
		return
	}
	if !alive {
		http.Error(w, "gateway unavailable", 503)
		return
	}
	q := g.edge
	if r.URL.Path == "/gateway/tunnel" && r.Method == "GET" && strings.EqualFold(r.Header.Get("Upgrade"), "orbita") {
		q.tunnel(w, r, digest([]byte(bearer(r))))
		return
	}
	addr := remoteAddr(r)
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	scheme := "http"
	if r.TLS != nil || trustedProxy(host) && r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	r.Header.Set("X-Forwarded-For", addr)
	if id, prefix, found := q.resolve(r); found {
		if target, ok := strings.CutPrefix(id, "redirect:"); ok {
			http.Redirect(w, r, "https://"+target+r.URL.RequestURI(), 308)
			return
		}
		q.Lock()
		s := q.service(id)
		here := s != nil && len(q.routes(s)) > 0
		q.Unlock()
		if here {
			q.proxy(w, r, id, prefix)
			return
		}
	} else if strings.HasPrefix(r.URL.Path, "/gateway/") {
		http.NotFound(w, r)
		return
	} else if st.origin != "" && r.Method == "GET" && r.URL.Path == "/storage/download" && g.download(w, r) {
		return
	}
	if st.origin == "" {
		http.Error(w, "controller unavailable", 503)
		return
	}
	// Do not retry a request after it was sent. In particular, never replay a
	// submit, upload or other mutation across a controller switch.
	u, _ := url.Parse(st.origin)
	p := httputil.ReverseProxy{Transport: toMain, Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(u)
		pr.Out.Header.Set(gatewayKeyHeader, g.key)
		pr.Out.Header.Set(gatewayHostHeader, r.Host)
		pr.Out.Header.Set(gatewayClientHeader, addr)
		pr.Out.Header.Set("X-Forwarded-For", addr)
		pr.Out.Header.Set("X-Forwarded-Proto", scheme)
	}, FlushInterval: -1}
	p.ServeHTTP(w, r)
}

func runGateway(f *flag.FlagSet) {
	addr := f.String("listen", "127.0.0.1:8081", "gateway HTTP address behind TLS proxy")
	mains := f.String("controllers", os.Getenv("ORBITA_CONTROLLERS"), "comma-separated controller origins")
	public := f.String("public", os.Getenv("ORBITA_GATEWAY_URL"), "public origin of this gateway, https://gw.example.net: hosting agents connect to it by themselves")
	plain := f.String("listen-http", ":80", "with -certificates: address for HTTP, which is redirected to HTTPS")
	certs := f.String("certificates", "", "folder for certificates: the gateway answers over HTTPS itself, with certificates of Let's Encrypt")
	stale := f.Duration("stale", 2*time.Minute, "maximum age of cached hosting routes")
	f.Parse(os.Args[2:])
	urls, err := clusterOrigins(*mains)
	if err != nil || len(urls) == 0 || *stale < 5*time.Second || *stale > time.Hour {
		log.Fatal("gateway requires controller origins and -stale between 5s and 1h")
	}
	if err := trustProxies(os.Getenv("ORBITA_TRUSTED_PROXIES")); err != nil {
		log.Fatal(err)
	}
	g := newGateway(urls, token("GATEWAY"), *stale)
	g.host, _ = os.Hostname()
	if *public != "" {
		if g.url, err = clusterOrigin(*public); err != nil {
			log.Fatal("-public: ", err)
		}
	}
	go func() {
		for {
			g.sync(context.Background())
			time.Sleep(time.Second)
		}
	}()
	if *certs != "" {
		dir, err := certificateDir(*certs)
		if err != nil {
			log.Fatal(err)
		}
		endWithParent()
		log.Printf("gateway listening on %s and %s", *addr, *plain)
		log.Fatal(g.serveTLS(*addr, *plain, dir))
	}
	s := http.Server{Addr: *addr, Handler: g, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute}
	log.Printf("gateway listening on %s", *addr)
	log.Fatal(s.ListenAndServe())
}
