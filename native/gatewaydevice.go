package main

// A gateway on a device of the cluster. The administrator picks a device and
// names a domain; Main hands the device a key and the addresses of the
// controllers with its settings, the agent runs "cluster gateway" next to
// itself, and the gateway gets its certificate from Let's Encrypt. What
// remains for a person is the DNS record, so Main watches it and tells what
// is missing.

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
)

/* Main */

// gatewayOrder is what the agent of the chosen device receives.
type gatewayOrder struct {
	Host, Key string
	// Controllers are direct addresses of Main; empty: the one the agent uses.
	Controllers []string `json:",omitempty"`
	// Ready: DNS leads to the device, so asking for a certificate makes sense.
	Ready bool `json:",omitempty"`
}

// gatewayStatus is how the gateway on a device is doing, told by its agent.
type gatewayStatus struct {
	Host string `json:",omitempty"`
	// State: wait (for DNS), start, denied (ports below 1024), busy (ports
	// taken), cert (no certificate yet), on.
	State  string `json:",omitempty"`
	Detail string `json:",omitempty"`
}

// gatewayCheck is what Main sees from outside.
type gatewayCheck struct {
	At     int64
	Host   string
	Want   string   `json:",omitempty"` // public address of the device, when known
	DNS    []string `json:",omitempty"` // what the domain resolves to
	Ready  bool     // stays true once DNS was right
	Open   bool     // the gateway answers over HTTPS at its domain
	Detail string   `json:",omitempty"`
}

// deviceGateway turns a device into a gateway for a domain, or back when the
// domain is empty. Called with q locked.
func (q *queue) deviceGateway(name, host string, force bool, now time.Time) (any, error) {
	if !safeName.MatchString(name) {
		return nil, bad("Некорректное имя устройства")
	}
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host != "" {
		if len(host) > 253 || !domainPattern.MatchString(host) {
			return nil, bad("Укажите доменное имя шлюза, например gw.example.com")
		}
		n, online := q.nodeByName(name)
		if !online {
			return nil, bad("Устройство не в сети")
		}
		if !n.CanGateway {
			return nil, bad("Это устройство не может быть шлюзом: требуется агент 1.8 для Windows, Linux или macOS")
		}
		// Visitors' requests are decrypted there. A gateway made before this
		// rule keeps working; the panel asks to look at it.
		if a := q.Agents[name]; !a.Trusted && a.Gateway == "" {
			return nil, bad("Шлюз видит расшифрованные запросы посетителей всех сайтов. Отметьте устройство доверенным в его настройках")
		}
		for other, a := range q.Agents {
			if other != name && a.Gateway == host {
				return nil, bad("Домен уже занят шлюзом на устройстве " + other)
			}
		}
		for _, d := range q.Domains {
			if d.Name == host {
				return nil, bad("Домен занят проектом. Для шлюза требуется отдельное имя")
			}
		}
		if len(q.directMains()) == 0 && originHost(q.Settings.PublicURL) == host {
			return nil, bad("Это адрес самого Main. Для шлюза требуется другое имя, например gw." + host)
		}
		for _, m := range q.directMains() {
			if originHost(m) == host {
				return nil, bad("Это адрес самого Main. Для шлюза требуется другое имя, например gw." + host)
			}
		}
	}
	db := q.database
	db.Agents = map[string]AgentSettings{}
	for k, v := range q.Agents {
		db.Agents[k] = v
	}
	a := db.Agents[name]
	changed := a.Gateway != host
	a.Gateway, a.GatewayForce = host, host != "" && force
	db.Agents[name] = a
	if err := q.save(db); err != nil {
		return nil, err
	}
	if changed {
		delete(q.edgeChecks, name)
		for id, g := range q.gateways {
			if g.Name == name {
				delete(q.gateways, id)
			}
		}
	}
	if host != "" {
		go q.checkGateways(now, name)
	}
	return true, nil
}

func originHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// nodeByName finds a device that is online. Called with q locked.
func (q *queue) nodeByName(name string) (presence, bool) {
	for _, n := range q.nodes {
		if n.Name == name {
			return n, true
		}
	}
	return presence{}, false
}

// directMains are addresses that lead to Main itself and not to a gateway:
// those the controllers were started with, else the public address. Called
// with q locked.
func (q *queue) directMains() []string {
	var out []string
	for _, m := range q.members {
		if o, err := clusterOrigin(m.URL); err == nil && m.Age < memberQuiet && !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	if len(out) > 0 {
		return out
	}
	o, err := clusterOrigin(q.Settings.PublicURL)
	if err != nil || !strings.HasPrefix(o, "https://") {
		return nil
	}
	for _, g := range q.gateways {
		if g.URL == o {
			return nil // visitors of Main come through a gateway
		}
	}
	for _, a := range q.Agents {
		if a.Gateway != "" && a.Gateway == originHost(o) {
			return nil
		}
	}
	return []string{o}
}

// deviceGatewayKey is derived, not kept: only Main can make it, and it ends
// with the domain it was made for.
func (q *queue) deviceGatewayKey(name, host string) string {
	m := hmac.New(sha256.New, q.storageKey())
	m.Write([]byte("orbita-device-gateway\x00" + name + "\x00" + host))
	return hex.EncodeToString(m.Sum(nil))
}

// gatewayDevice finds the device a derived key belongs to. Called with q locked.
func (q *queue) gatewayDevice(key string) (string, bool) {
	if len(key) != 64 {
		return "", false
	}
	for name, a := range q.Agents {
		// A device whose key was revoked is no gateway either.
		if a.Gateway != "" && (q.Keys[name] != "" || q.joinedBy(name) >= 0 || q.sharedKey) && sameKey(key, q.deviceGatewayKey(name, a.Gateway)) {
			return name, true
		}
	}
	return "", false
}

// gatewayOrder for the device with this name, nil when it is no gateway.
// Called with q locked.
func (q *queue) gatewayOrder(name string) *gatewayOrder {
	a := q.Agents[name]
	if a.Gateway == "" {
		return nil
	}
	c := q.edgeChecks[name]
	return &gatewayOrder{Host: a.Gateway, Key: q.deviceGatewayKey(name, a.Gateway), Controllers: q.directMains(), Ready: a.GatewayForce || c.Host == a.Gateway && c.Ready}
}

// checkGateways looks at the domains of device gateways from outside: often
// while something is missing. only names one device, "" all that are due.
func (q *queue) checkGateways(now time.Time, only string) {
	type task struct{ name, host, ip string }
	var tasks []task
	q.Lock()
	for name, a := range q.Agents {
		c := q.edgeChecks[name]
		every := int64(20)
		if c.Open {
			every = 300
		}
		if a.Gateway == "" || only != "" && only != name || only == "" && c.Host == a.Gateway && now.Unix()-c.At < every {
			continue
		}
		n, online := q.nodeByName(name)
		if !online {
			continue
		}
		tasks = append(tasks, task{name, a.Gateway, publicIP(n.IP)})
	}
	q.Unlock()
	for _, t := range tasks {
		c := gatewayCheck{At: now.Unix(), Host: t.host, Want: t.ip}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		ips, _ := net.DefaultResolver.LookupHost(ctx, t.host)
		cancel()
		c.DNS = ips[:min(len(ips), 8)]
		// Behind one router with Main the device's public address is unknown:
		// then any record will do, and the certificate shows whether it is right.
		c.Ready = len(ips) > 0 && (t.ip == "" || slices.Contains(ips, t.ip))
		if len(ips) > 0 {
			c.Open, c.Detail = probeGateway(t.host)
		}
		q.Lock()
		if q.Agents[t.name].Gateway == t.host {
			old := q.edgeChecks[t.name]
			c.Ready = c.Ready || c.Open || old.Host == t.host && old.Ready
			if q.edgeChecks == nil {
				q.edgeChecks = map[string]gatewayCheck{}
			}
			q.edgeChecks[t.name] = c
			q.notify()
		}
		q.Unlock()
	}
}

// publicIP keeps an address the internet can reach.
func publicIP(s string) string {
	ip, err := netip.ParseAddr(s)
	if ip = ip.Unmap(); err != nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || netip.MustParsePrefix("100.64.0.0/10").Contains(ip) {
		return ""
	}
	return ip.String()
}

func probeGateway(host string) (bool, string) {
	c := http.Client{Timeout: 6 * time.Second, CheckRedirect: probeClient.CheckRedirect}
	defer c.CloseIdleConnections()
	resp, err := c.Get("https://" + host + "/gateway/health")
	var cert *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	switch {
	case errors.As(err, &cert) || errors.As(err, &unknown):
		return false, "По этому адресу отвечает другой сервер: его сертификат выпущен не для этого домена"
	case err != nil:
		return false, "Порт 443 не отвечает из интернета"
	}
	resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 503 {
		return false, "По этому адресу отвечает другая программа"
	}
	return resp.StatusCode == 200, map[bool]string{false: "Шлюз ещё не получил маршруты от Main"}[resp.StatusCode == 200]
}

/* Agent */

// gatewayRunner keeps the gateway of this device running.
type gatewayRunner struct {
	mu     sync.Mutex
	order  gatewayOrder
	status gatewayStatus
	stop   func()
}

func sameOrder(a, b gatewayOrder) bool {
	return a.Host == b.Host && a.Key == b.Key && slices.Equal(a.Controllers, b.Controllers)
}

func (r *gatewayRunner) report() gatewayStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

func (r *gatewayRunner) set(state, detail string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.status.State != state && state != "" {
		log.Printf("gateway %s: %s %s", r.order.Host, state, detail)
	}
	r.status = gatewayStatus{r.order.Host, state, clip(detail, 300)}
}

// follow starts, changes or ends the gateway as Main asks. base is Main as
// this agent reaches it.
func (r *gatewayRunner) follow(o *gatewayOrder, base string) {
	if o == nil {
		r.end()
		r.mu.Lock()
		r.order, r.status = gatewayOrder{}, gatewayStatus{}
		r.mu.Unlock()
		return
	}
	next := *o
	if len(next.Controllers) == 0 {
		next.Controllers = []string{base}
	}
	r.mu.Lock()
	same, running := sameOrder(r.order, next), r.stop != nil
	r.mu.Unlock()
	if same && (running || !next.Ready) {
		return
	}
	// A new list of controllers reaches a running gateway from Main itself.
	r.mu.Lock()
	light := running && r.order.Host == next.Host && r.order.Key == next.Key
	r.mu.Unlock()
	if light {
		return
	}
	r.end()
	r.mu.Lock()
	r.order = next
	r.mu.Unlock()
	if !next.Ready {
		r.set("wait", "")
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	r.mu.Lock()
	r.stop = func() { cancel(); <-done }
	r.mu.Unlock()
	go func() {
		defer close(done)
		r.keep(ctx, next)
	}()
}

func (r *gatewayRunner) end() {
	r.mu.Lock()
	stop := r.stop
	r.stop = nil
	r.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// gatewayPorts may be changed for tests: HTTPS, then HTTP.
func gatewayPorts() (string, string) {
	return env("ORBITA_GATEWAY_HTTPS", ":443"), env("ORBITA_GATEWAY_HTTP", ":80")
}

// portState tells why a port cannot be opened.
func portState(addr string) (state, detail string) {
	l, err := net.Listen("tcp", addr)
	if err == nil {
		l.Close()
		return "", ""
	}
	if errors.Is(err, os.ErrPermission) {
		return "denied", addr
	}
	return "busy", addr
}

func (r *gatewayRunner) keep(ctx context.Context, o gatewayOrder) {
	exe, err := os.Executable()
	if err != nil {
		r.set("busy", err.Error())
		return
	}
	https, plain := gatewayPorts()
	for ctx.Err() == nil {
		r.set("start", "")
		ok := true
		for _, addr := range []string{https, plain} {
			if state, detail := portState(addr); state != "" {
				r.set(state, detail)
				ok = false
				break
			}
		}
		if ok {
			r.runOnce(ctx, exe, o, https, plain)
		}
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
		}
	}
}

// runOnce runs the gateway until it stops. It ends by itself when this agent
// is gone: its input closes.
func (r *gatewayRunner) runOnce(ctx context.Context, exe string, o gatewayOrder, https, plain string) {
	cmd := exec.Command(exe, "gateway", "-listen", https, "-listen-http", plain, "-public", "https://"+o.Host, "-certificates", workDir("gateway"))
	cmd.Env = append(cleanEnviron(), "CLUSTER_GATEWAY_TOKEN="+o.Key, "ORBITA_CONTROLLERS="+strings.Join(o.Controllers, ","), "CLUSTER_WORKER_TOKEN=", "ORBITA_TRUSTED_PROXIES=")
	in, err := cmd.StdinPipe()
	if err != nil {
		return
	}
	defer in.Close()
	out, err := cmd.StderrPipe()
	if err != nil {
		return
	}
	kill, err := startGroup(cmd)
	if err != nil {
		r.set("busy", err.Error())
		return
	}
	end := context.AfterFunc(ctx, kill)
	defer end()
	for sc := bufio.NewScanner(out); sc.Scan(); {
		line := sc.Text()
		if _, s, ok := strings.Cut(line, gatewayMark); ok {
			state, detail, _ := strings.Cut(s, " ")
			r.set(state, detail)
			continue
		}
		if !strings.Contains(line, "TLS handshake error") {
			log.Print("gateway: ", clip(line, 500))
		}
	}
	cmd.Wait()
	kill()
	if ctx.Err() == nil {
		r.set("start", "шлюз остановился и запускается снова")
	}
}

/* The gateway itself, with HTTPS of its own */

// gatewayMark starts a line the agent reads instead of the journal.
const gatewayMark = "gateway-state: "

// allowsName says for which names this gateway may ask for a certificate: its
// own and those of projects it serves.
func (g *gateway) allowsName(_ context.Context, name string) error {
	if "https://"+name == g.url {
		return nil
	}
	if id, _, found := g.edge.resolve(&http.Request{Host: name, URL: &url.URL{Path: "/"}}); found && id != "" {
		return nil
	}
	return errors.New("name is not served here")
}

// serveTLS answers on ports 443 and 80 with certificates of Let's Encrypt.
func (g *gateway) serveTLS(addr, plain, dir string) error {
	if g.url == "" {
		return errors.New("-certificates needs -public with the domain of the gateway")
	}
	var authority *acme.Client
	if d := os.Getenv("ORBITA_ACME_DIRECTORY"); d != "" {
		authority = &acme.Client{DirectoryURL: d}
	}
	certs := newIssuer(g, dir, authority)
	secure := certs.m.TLSConfig()
	secure.GetCertificate = certs.certificate
	failed := make(chan error, 2)
	go func() {
		s := http.Server{Addr: plain, Handler: certs.m.HTTPHandler(nil), ReadHeaderTimeout: 15 * time.Second, IdleTimeout: time.Minute}
		failed <- s.ListenAndServe()
	}()
	go func() {
		s := http.Server{Addr: addr, Handler: g, TLSConfig: secure, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute}
		failed <- s.ListenAndServeTLS("", "")
	}()
	go g.firstCertificate(certs)
	return <-failed
}

// firstCertificate asks for the certificate right away, so that problems show
// in the panel and not to the first visitor.
func (g *gateway) firstCertificate(certs *issuer) {
	hello := &tls.ClientHelloInfo{ServerName: strings.TrimPrefix(g.url, "https://"), SupportedVersions: []uint16{tls.VersionTLS13, tls.VersionTLS12},
		CipherSuites: []uint16{tls.TLS_AES_128_GCM_SHA256, tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256}, SupportedCurves: []tls.CurveID{tls.CurveP256},
		SignatureSchemes: []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256}}
	log.Print(gatewayMark, "cert")
	for last := ""; ; {
		if st := g.state.Load(); st == nil || st.origin == "" {
			time.Sleep(300 * time.Millisecond)
			continue
		}
		_, err := certs.certificate(hello)
		if err == nil {
			log.Print(gatewayMark, "on")
			return
		}
		if reason := acmeReason(err); reason != last {
			last = reason
			log.Print(gatewayMark, "cert ", reason)
		}
		time.Sleep(10 * time.Second)
	}
}

// acmeReason picks what matters from the answer of the authority.
func acmeReason(err error) string {
	var auth *acme.AuthorizationError
	if errors.As(err, &auth) && len(auth.Errors) > 0 {
		var one *acme.Error
		if errors.As(auth.Errors[0], &one) && one.Detail != "" {
			return strings.ReplaceAll(one.Detail, "\n", " ")
		}
		return strings.ReplaceAll(auth.Errors[0].Error(), "\n", " ")
	}
	var e *acme.Error
	if errors.As(err, &e) && e.Detail != "" {
		return strings.ReplaceAll(e.Detail, "\n", " ")
	}
	return strings.ReplaceAll(err.Error(), "\n", " ")
}

// endWithParent stops the gateway when the agent that started it is gone.
func endWithParent() {
	go func() {
		io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}()
}

// certificateDir is private: it holds keys.
func certificateDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	return abs, os.MkdirAll(abs, 0o700)
}
