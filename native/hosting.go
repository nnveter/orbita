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
	"time"
)

const (
	maxServices         = 200
	maxReplicas         = 16
	tunnelPool          = 16
	replicaStartTimeout = 90 * time.Second
	avoidFor            = 5 * time.Minute
	probeEvery          = time.Minute
)

var serviceName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// Quota limits what an invited user may run. Zero means none allowed.
type Quota struct {
	Services, Replicas, CPU, MiB int
}

func (u Quota) fits(limit Quota) bool {
	return u.Services <= limit.Services && u.Replicas <= limit.Replicas && u.CPU <= limit.CPU && u.MiB <= limit.MiB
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
}

type Tenant struct {
	ID, Name, Key string
	Quota
	Suspended bool
	Created   int64
	Invite    string `json:",omitempty"`
}

type Invite struct {
	ID, Hash, Note string
	Quota
	Expires, Created int64
	Uses, MaxUses    int
}

type replica struct {
	ID, Service, Session string
	State, Error, Log    string
	Port, Restarts       int
	Since                time.Time
}

type hostInfo struct {
	Secret, Public, Observed string
	Listen                   int
	Direct                   string // host:port verified from Main
	DirectRTT, TunnelRTT     time.Duration
	Checked                  time.Time
	Probing                  bool
	tunnels                  chan net.Conn
}

type serviceTraffic struct {
	Requests, Failures uint64
}

// replicaSpec tells an agent what to run.
type replicaSpec struct {
	ID, Service, Name, Kind       string
	Module, File, Command, Health string
	Prefix                        string
	Env                           map[string]string `json:",omitempty"`
	Resources
	Revision int
}

type replicaReport struct {
	ID, Service, State, Error, Log string
	Port, Restarts                 int
}

type hostSync struct {
	Name, Session, Secret, Public string
	Listen, RTTMS                 int
	Replicas                      []replicaReport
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
	return r
}

// free is what a device can still give: offered minus tasks minus services.
func (q *queue) free(session string) Resources {
	p := q.nodes[session]
	f := p.Resources
	for _, j := range q.Jobs {
		if l, ok := q.leases[j.ID]; ok && l.Owner == session && j.State == "pending" {
			f.CPU -= j.CPU
			f.MiB -= j.MiB
		}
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
	return p.Hosting && !q.Paused[p.Name] && (s.Owner == "" || q.Shared[p.Name])
}

// bestHost picks a device for one more replica: reachable directly first,
// then by latency to Main, then by spare CPU. Replicas avoid sharing a device.
func (q *queue) bestHost(s *Service, taken []*replica, now time.Time) string {
	best, bestScore := "", 0.0
	for session, p := range q.nodes {
		if !q.hostAllowed(s, p) || q.avoid[s.ID+"/"+p.Name].After(now) {
			continue
		}
		if slices.ContainsFunc(taken, func(r *replica) bool { return r.Session == session }) {
			continue
		}
		free := q.free(session)
		if !s.Resources.fits(free) {
			continue
		}
		score := 500.0 // unknown route
		if h := q.hosts[session]; h != nil {
			if h.Direct != "" {
				score = float64(h.DirectRTT.Milliseconds())
			} else if h.TunnelRTT > 0 {
				score = 40 + float64(h.TunnelRTT.Milliseconds())
			}
		}
		score -= float64(free.CPU) * 0.5
		if best == "" || score < bestScore || score == bestScore && session < best {
			best, bestScore = session, score
		}
	}
	return best
}

// placeServices keeps every service at its replica count. It removes replicas
// on lost devices, failed or never-started replicas, and scales up or down.
func (q *queue) placeServices(now time.Time) {
	changed := false
	byService := map[string][]*replica{}
	for id, r := range q.replicas {
		s := q.service(r.Service)
		p, online := q.nodes[r.Session]
		stuck := r.State == "assigned" && now.Sub(r.Since) > replicaStartTimeout
		if s == nil || s.Stopped || q.suspended(s.Owner) || !online || !q.hostAllowed(s, p) && !q.Paused[p.Name] || r.State == "failed" || stuck {
			if online && s != nil && (r.State == "failed" || stuck) {
				q.avoid[s.ID+"/"+p.Name] = now.Add(avoidFor)
				log.Printf("service %s: moving replica away from %s (%s)", s.Name, p.Name, r.State)
			}
			delete(q.replicas, id)
			changed = true
			continue
		}
		byService[r.Service] = append(byService[r.Service], r)
	}
	for k, until := range q.avoid {
		if until.Before(now) {
			delete(q.avoid, k)
		}
	}
	for i := range q.Services {
		s := &q.Services[i]
		if s.Stopped || q.suspended(s.Owner) {
			continue
		}
		have := byService[s.ID]
		sort.Slice(have, func(a, b int) bool { return have[a].Since.After(have[b].Since) })
		for len(have) > s.Replicas {
			delete(q.replicas, have[0].ID)
			have = have[1:]
			changed = true
		}
		for len(have) < s.Replicas {
			session := q.bestHost(s, have, now)
			if session == "" {
				break
			}
			r := &replica{ID: rand.Text(), Service: s.ID, Session: session, State: "assigned", Since: now}
			q.replicas[r.ID] = r
			have = append(have, r)
			changed = true
		}
	}
	if changed {
		q.notify()
	}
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
		out = append(out, replicaSpec{ID: r.ID, Service: s.ID, Name: s.Name, Kind: s.Kind, Module: s.Module, File: s.File,
			Command: s.Command, Health: s.Health, Prefix: q.prefix(s), Env: s.Env, Resources: s.Resources, Revision: s.Revision})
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
		q.replicas[a.ID] = &replica{ID: a.ID, Service: s.ID, Session: session, State: a.State, Port: a.Port, Restarts: a.Restarts, Since: now}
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
}

func (q *queue) routes(s *Service) []route {
	var out []route
	for _, r := range q.replicas {
		h := q.hosts[r.Session]
		if r.Service != s.ID || r.State != "running" || h == nil {
			continue
		}
		rt := route{replica: r.ID, session: r.Session, secret: h.Secret, tunnels: h.tunnels, rtt: 40*time.Millisecond + h.TunnelRTT}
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
		return nil, errors.New(strings.TrimSpace(reply))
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
		case <-deadline.C:
			return nil, errors.New("no tunnel available")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// serviceTarget resolves a request to a service name and path prefix.
func (q *queue) serviceTarget(r *http.Request) (name, prefix string, ok bool) {
	host := strings.ToLower(r.Host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if q.domain != "" {
		if sub, found := strings.CutSuffix(host, "."+q.domain); found && serviceName.MatchString(sub) {
			return sub, "", true
		}
	}
	if rest, found := strings.CutPrefix(r.URL.Path, "/s/"); found {
		name, _, _ = strings.Cut(rest, "/")
		if serviceName.MatchString(name) {
			return name, "/s/" + name, true
		}
	}
	return "", "", false
}

func page(w http.ResponseWriter, code int, title, text string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>%s</title><style>body{font:16px/1.5 system-ui,sans-serif;max-width:36rem;margin:15vh auto;padding:0 20px;color:#15171c}h1{font-size:22px}p{color:#646a76}</style><h1>%s</h1><p>%s</p>`, title, title, text)
}

// proxy forwards one request to the best replica of a service.
func (q *queue) proxy(w http.ResponseWriter, r *http.Request, name, prefix string) {
	if prefix != "" && r.URL.Path == prefix {
		http.Redirect(w, r, prefix+"/", http.StatusMovedPermanently)
		return
	}
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Time{})
	rc.SetWriteDeadline(time.Time{})
	q.Lock()
	s := q.serviceByName(name)
	var routes []route
	var id string
	if s != nil {
		routes, id = q.routes(s), s.ID
		if q.traffic[id] == nil {
			q.traffic[id] = &serviceTraffic{}
		}
		q.traffic[id].Requests++
	}
	stopped := s != nil && (s.Stopped || q.suspended(s.Owner))
	q.Unlock()
	if s == nil {
		page(w, http.StatusNotFound, "Сервис не найден", "Проверьте адрес. Возможно, сервис удалили или переименовали.")
		return
	}
	if stopped || len(routes) == 0 {
		w.Header().Set("Retry-After", "10")
		msg := "Сервис запускается или ждёт свободное устройство. Обновите страницу через несколько секунд."
		if stopped {
			msg = "Владелец остановил этот сервис."
		}
		page(w, http.StatusServiceUnavailable, "Сервис недоступен", msg)
		return
	}
	var conn net.Conn
	for _, rt := range routes[:min(3, len(routes))] {
		c, err := dialRoute(r.Context(), rt)
		if err == nil {
			conn = c
			break
		}
		log.Printf("service %s: replica %s unreachable: %v", name, rt.replica, err)
	}
	if conn == nil {
		q.Lock()
		q.traffic[id].Failures++
		q.Unlock()
		page(w, http.StatusBadGateway, "Сервис не отвечает", "Ни одна копия сервиса не ответила. Попробуйте ещё раз через минуту.")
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
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			q.Lock()
			q.traffic[id].Failures++
			q.Unlock()
			page(w, http.StatusBadGateway, "Сервис не отвечает", "Копия сервиса оборвала соединение. Попробуйте ещё раз.")
		},
	}
	p.ServeHTTP(w, r)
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
	select {
	case h.tunnels <- conn:
	default:
		conn.Close()
	}
}

// Tenants, invites and service management.

type role struct {
	admin  bool
	tenant *Tenant
}

func (q *queue) who(r *http.Request, admin string) role {
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(key) > 256 || key == "" {
		return role{}
	}
	if subtle.ConstantTimeCompare([]byte(key), []byte(admin)) == 1 {
		return role{admin: true}
	}
	h := digest([]byte(key))
	for i := range q.Tenants {
		if subtle.ConstantTimeCompare([]byte(q.Tenants[i].Key), []byte(h)) == 1 {
			return role{tenant: &q.Tenants[i]}
		}
	}
	return role{}
}

// quotaUsage counts what an owner runs against its quota.
func quotaUsage(list []Service, owner string) Quota {
	var u Quota
	for _, s := range list {
		if s.Owner != owner {
			continue
		}
		u.Services++
		u.Replicas += s.Replicas
		u.CPU += s.Replicas * s.CPU
		u.MiB += s.Replicas * s.MiB
	}
	return u
}

type serviceRequest struct {
	Action, ID, Name, Kind, File, Command, Health string
	Env                                           map[string]string
	Resources
	Replicas int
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
			if len(db.Services) >= maxServices {
				return nil, bad("Достигнут предел в 200 сервисов")
			}
			if !serviceName.MatchString(a.Name) {
				return nil, bad("Имя: от 1 до 40 латинских букв в нижнем регистре, цифр и дефисов, например my-site")
			}
			if q.serviceByName(a.Name) != nil {
				return nil, bad("Сервис с таким именем уже есть")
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
			return nil, bad("Не больше 32 переменных окружения")
		}
		size := 0
		for k, v := range a.Env {
			size += len(k) + len(v)
			if !envName.MatchString(k) || strings.ContainsRune(v, 0) {
				return nil, bad("Некорректная переменная окружения " + k)
			}
		}
		if size > 16<<10 {
			return nil, bad("Переменные окружения больше 16 КиБ")
		}
		s.Env = a.Env
		if a.Replicas < 1 || a.Replicas > maxReplicas || a.CPU < 0 || a.CPU > 64 || a.MiB < 64 || a.MiB > 1<<20 {
			return nil, bad("Реплик от 1 до 16, CPU от 0 до 64, памяти от 64 МиБ")
		}
		s.Resources, s.Replicas = a.Resources, a.Replicas
		if len(a.Binary) > 0 {
			if len(a.Binary) > maxCode {
				return nil, bad("Архив больше 32 МиБ")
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
		if a.Replicas < 1 || a.Replicas > maxReplicas {
			return nil, bad("Реплик от 1 до 16")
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
		u := quotaUsage(db.Services, owner)
		if !u.fits(who.tenant.Quota) {
			return nil, bad(fmt.Sprintf("Превышена квота: сервисов %d из %d, реплик %d из %d, CPU %d из %d, памяти %d из %d МиБ",
				u.Services, who.tenant.Services, u.Replicas, who.tenant.Replicas, u.CPU, who.tenant.CPU, u.MiB, who.tenant.MiB))
		}
	}
	if len(a.Binary) > 0 {
		if err := atomicWrite(q.module(s.Module), a.Binary); err != nil {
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
}

func (q *queue) hostingAdmin(a hostingAdmin, now time.Time) (any, error) {
	db := q.database
	switch a.Action {
	case "invite":
		if a.Days < 1 || a.Days > 365 || a.MaxUses < 1 || a.MaxUses > 1000 || !validQuota(a.Quota) {
			return nil, bad("Срок от 1 до 365 дней, регистраций от 1 до 1000, лимиты не отрицательные")
		}
		code := rand.Text() + rand.Text()
		inv := Invite{ID: rand.Text(), Hash: digest([]byte(code)), Note: clip(a.Note, 200), Quota: a.Quota,
			Created: now.Unix(), Expires: now.Add(time.Duration(a.Days) * 24 * time.Hour).Unix(), MaxUses: a.MaxUses}
		db.Invites = append(slices.Clone(q.Invites), inv)
		return map[string]string{"Code": code, "ID": inv.ID}, q.save(db)
	case "revoke-invite":
		db.Invites = slices.DeleteFunc(slices.Clone(q.Invites), func(i Invite) bool { return i.ID == a.ID })
		return true, q.save(db)
	case "tenant":
		db.Tenants = slices.Clone(q.Tenants)
		i := slices.IndexFunc(db.Tenants, func(t Tenant) bool { return t.ID == a.ID })
		if i < 0 || !validQuota(a.Quota) {
			return nil, bad("Пользователь не найден или лимиты некорректны")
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
		db.Services = slices.DeleteFunc(slices.Clone(q.Services), func(s Service) bool {
			if s.Owner == a.ID {
				modules = append(modules, s.Module)
				return true
			}
			return false
		})
		if err := q.save(db); err != nil {
			return nil, err
		}
		for _, m := range modules {
			q.removeUnusedModule(m)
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
	return u.Services >= 0 && u.Services <= maxServices && u.Replicas >= 0 && u.Replicas <= 1000 && u.CPU >= 0 && u.CPU <= 4096 && u.MiB >= 0 && u.MiB <= 1<<30
}

// join registers a user with an invite code and returns the user's key once.
func (q *queue) join(code, name string, now time.Time) (any, error) {
	name = strings.TrimSpace(name)
	if len(name) < 2 || len(name) > 64 || strings.ContainsAny(name, "<>\"'&\x00\n\r") {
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
	t := Tenant{ID: rand.Text(), Name: name, Key: digest([]byte(key)), Quota: db.Invites[i].Quota, Created: now.Unix(), Invite: db.Invites[i].ID}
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
	Items                   []replicaView
}
type hostView struct {
	Name, Direct, Observed, Route string
	DirectMS, TunnelMS, Listen    int
	Shared, Probing               bool
	Checked                       int64
	Total, Free                   Resources
	Replicas                      int
}
type tenantView struct {
	ID, Name  string
	Quota     Quota
	Usage     Quota
	Suspended bool
	Created   int64
}
type inviteView struct {
	ID, Note         string
	Quota            Quota
	Expires, Created int64
	Uses, MaxUses    int
}
type hostingView struct {
	Domain   string
	Services []serviceView
	Hosts    []hostView
	Tenants  []tenantView `json:",omitempty"`
	Invites  []inviteView `json:",omitempty"`
	Quota    *Quota       `json:",omitempty"`
	Usage    *Quota       `json:",omitempty"`
	Name     string       `json:",omitempty"`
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
		if s.Resources.fits(q.free(session)) {
			room++
		}
	}
	switch {
	case hosting == 0:
		return "Нет устройств с хостингом. Подключите агент с флагом -allow-hosting."
	case allowed == 0 && s.Owner != "":
		return "Ни одно устройство не открыто для сервисов пользователей. Включите это на вкладке «Хостинг»."
	case allowed == 0:
		return "Все устройства с хостингом на паузе."
	case room == 0:
		return "Не хватает свободных CPU или памяти на устройствах с хостингом."
	}
	return "Реплики размещаются на разных устройствах. Для следующей копии нужно ещё одно подходящее устройство."
}

// hostingView builds the hosting state; tenant limits it to the user's own services.
func (q *queue) hostingView(t *Tenant) hostingView {
	v := hostingView{Domain: q.domain, Services: []serviceView{}, Hosts: []hostView{}}
	for _, s := range q.Services {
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
		u := quotaUsage(q.Services, t.ID)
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
		hv := hostView{Name: p.Name, Shared: q.Shared[p.Name], Total: p.Resources, Free: q.free(session)}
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
	for _, tn := range q.Tenants {
		v.Tenants = append(v.Tenants, tenantView{ID: tn.ID, Name: tn.Name, Quota: tn.Quota, Usage: quotaUsage(q.Services, tn.ID), Suspended: tn.Suspended, Created: tn.Created})
	}
	for _, inv := range q.Invites {
		v.Invites = append(v.Invites, inviteView{ID: inv.ID, Note: inv.Note, Quota: inv.Quota, Expires: inv.Expires, Created: inv.Created, Uses: inv.Uses, MaxUses: inv.MaxUses})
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
		if host := strings.ToLower(r.URL.Query().Get("domain")); q.domain != "" {
			if sub, found := strings.CutSuffix(host, "."+q.domain); found {
				ok = q.serviceByName(sub) != nil
			}
		}
		q.Unlock()
		if !ok {
			http.NotFound(w, r)
		}
		return
	}
	if path == "tunnel" || path == "sync" || path == "code" {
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
	q.Lock()
	who := q.who(r, admin)
	if !who.admin && who.tenant == nil {
		q.Unlock()
		q.deny(r)
		http.Error(w, "Неверный ключ", 401)
		return
	}
	now := time.Now()
	var out any
	var err error
	switch path {
	case "whoami":
		if who.admin {
			out = map[string]string{"Role": "admin"}
		} else {
			out = map[string]any{"Role": "tenant", "Name": who.tenant.Name, "Suspended": who.tenant.Suspended}
		}
	case "state":
		q.expire(now)
		if who.admin {
			out = q.hostingView(nil)
		} else {
			out = q.hostingView(who.tenant)
		}
	case "service":
		var a serviceRequest
		if err = json.NewDecoder(body).Decode(&a); err != nil {
			err = bad("Некорректный запрос")
			break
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
		if !who.admin {
			err = bad("Только для администратора")
			break
		}
		var a hostingAdmin
		if err = json.NewDecoder(body).Decode(&a); err != nil {
			err = bad("Некорректный запрос")
			break
		}
		out, err = q.hostingAdmin(a, now)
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
	valid := safeName.MatchString(name) && (q.Keys[name] == h || worker != "" && q.Keys[name] == "" && subtle.ConstantTimeCompare([]byte(key), []byte(worker)) == 1)
	q.Unlock()
	if !valid {
		http.Error(w, "Неверный ключ устройства", 401)
		return
	}
	switch path {
	case "tunnel":
		q.tunnel(w, r, h)
	case "code":
		session := r.Header.Get("X-Orbita-Session")
		q.Lock()
		file := ""
		if rep := q.replicas[r.URL.Query().Get("replica")]; rep != nil && rep.Session == session && q.nodes[session].Key == h {
			if s := q.service(rep.Service); s != nil {
				file = q.module(s.Module)
			}
		}
		q.Unlock()
		if file == "" {
			http.Error(w, "Нет такой реплики", 403)
			return
		}
		http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Minute))
		http.ServeFile(w, r, file)
	case "sync":
		var m hostSync
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&m) != nil || len(m.Secret) < 16 || len(m.Secret) > 128 || len(m.Replicas) > 256 || m.Listen < 0 || m.Listen > 65535 {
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
