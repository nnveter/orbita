package main

// Certificates shared by the gateways. A domain may lead to several of them:
// then Let's Encrypt asks any one, and each has to know the answer. So the
// certificates and the answers live with Main, sealed, and gateways keep
// copies for the time Main is away. One gateway at a time asks for a new one.

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
)

const (
	maxCertificate  = 64 << 10
	maxCertificates = 4000
	leaseIssue      = 3 * time.Minute
)

type certificateRequest struct {
	Op, Name string // get, put, delete, lease, release
	Gateway  string // who asks for a lease
	// Hold keeps the name this many seconds: after a failure others would
	// only spend the attempts the authority allows.
	Hold int    `json:",omitempty"`
	Data []byte `json:",omitempty"`
}
type certificateReply struct {
	OK   bool
	Data []byte `json:",omitempty"`
}

/* Main */

type certificateLease struct {
	gateway string
	until   time.Time
}

var certificateName = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,300}$`)

// isAnswer tells the short-lived answers to the authority from certificates.
func isAnswer(name string) bool {
	return strings.HasSuffix(name, "+token") || strings.HasSuffix(name, "+http-01")
}

func (q *queue) certificateFile(name string) string {
	kind := "c-"
	if isAnswer(name) {
		kind = "t-"
	}
	return filepath.Join(q.file+".certificates", kind+digest([]byte(name)))
}

// certificateBox seals the private keys at rest with the key of the storage.
func (q *queue) certificateBox() (cipher.AEAD, error) {
	q.Lock()
	k := sha256.Sum256(append([]byte("orbita-certificates:"), q.storageKey()...))
	q.Unlock()
	block, err := aes.NewCipher(k[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (q *queue) gatewayCertificate(w http.ResponseWriter, r *http.Request) {
	var a certificateRequest
	if readJSON(r, &a) != nil || !certificateName.MatchString(a.Name) || len(a.Data) > maxCertificate || len(a.Gateway) > 64 {
		http.Error(w, "bad request", 400)
		return
	}
	if !q.mayCertify(bearer(r), a.Name) {
		http.Error(w, "forbidden", 403)
		return
	}
	out, err := q.certificateAction(a, time.Now())
	writeReply(w, out, err)
}

// acmeAccount is the account all gateways share: whoever answers the
// authority proves the domain with its key.
const acmeAccount = "acme_account+key"

// mayCertify tells whether a gateway works with the certificate of a name: of
// the projects, which every gateway serves, and of its own domain. The names
// of other gateways and of Main are not its business.
func (q *queue) mayCertify(key, name string) bool {
	if isAnswer(name) || name == acmeAccount {
		return true
	}
	host := strings.TrimSuffix(name, "+rsa")
	if id, _, found := q.resolve(&http.Request{Host: host, URL: &url.URL{Path: "/"}}); found && id != "" {
		return true
	}
	q.Lock()
	defer q.Unlock()
	who, ok := q.gatewayName(key)
	if !ok {
		return false
	}
	if device, own := q.gatewayDevice(key); own {
		return q.Agents[device].Gateway == host
	}
	for _, a := range q.Agents {
		if a.Gateway == host {
			return false
		}
	}
	for _, g := range q.gateways {
		if g.Name == who && originHost(g.URL) == host {
			return true
		}
	}
	return false
}

func (q *queue) certificateAction(a certificateRequest, now time.Time) (out certificateReply, err error) {
	file := q.certificateFile(a.Name)
	switch a.Op {
	case "lease", "release":
		q.Lock()
		defer q.Unlock()
		if q.certLeases == nil {
			q.certLeases = map[string]certificateLease{}
		}
		for name, l := range q.certLeases {
			if now.After(l.until) {
				delete(q.certLeases, name)
			}
		}
		l, taken := q.certLeases[a.Name]
		if out.OK = !taken || l.gateway == a.Gateway; !out.OK {
			return out, nil
		}
		if delete(q.certLeases, a.Name); a.Op == "lease" {
			q.certLeases[a.Name] = certificateLease{a.Gateway, now.Add(max(leaseIssue, min(time.Duration(a.Hold)*time.Second, 2*time.Hour)))}
		}
		return out, nil
	case "delete":
		if err = os.Remove(file); errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		return certificateReply{OK: err == nil}, err
	}
	box, err := q.certificateBox()
	if err != nil {
		return out, err
	}
	switch a.Op {
	case "get":
		b, err := os.ReadFile(file)
		if err != nil || len(b) < box.NonceSize() {
			return out, nil
		}
		// A file from another cluster, or with another name, does not open.
		data, err := box.Open(nil, b[:box.NonceSize()], b[box.NonceSize():], []byte(a.Name))
		if err != nil {
			return out, nil
		}
		return certificateReply{true, data}, nil
	case "put":
		dir := filepath.Dir(file)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return out, err
		}
		list, _ := os.ReadDir(dir)
		for _, f := range list {
			if info, err := f.Info(); err == nil && strings.HasPrefix(f.Name(), "t-") && now.Sub(info.ModTime()) > time.Hour {
				os.Remove(filepath.Join(dir, f.Name()))
			}
		}
		if len(list) >= maxCertificates {
			return out, bad("Хранилище сертификатов заполнено")
		}
		nonce := make([]byte, box.NonceSize())
		rand.Read(nonce)
		err := atomicWrite(file, box.Seal(nonce, nonce, a.Data, []byte(a.Name)))
		return certificateReply{OK: err == nil}, err
	}
	return out, bad("Неизвестное действие")
}

/* Gateway */

// sharedCache keeps what autocert stores at Main, with a copy next to the
// gateway.
type sharedCache struct {
	g     *gateway
	local autocert.DirCache
}

var errNoMain = errors.New("Main недоступен")

func (c *sharedCache) ask(ctx context.Context, a certificateRequest) (out certificateReply, err error) {
	st := c.g.state.Load()
	if st == nil || st.origin == "" {
		return out, errNoMain
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	a.Gateway = c.g.id
	err = send(ctx, client, st.origin, "gateway/certificate", c.g.key, a, &out)
	return out, err
}

func (c *sharedCache) Get(ctx context.Context, name string) ([]byte, error) {
	r, err := c.ask(ctx, certificateRequest{Op: "get", Name: name})
	if err == nil && r.OK {
		if !isAnswer(name) {
			c.local.Put(ctx, name, r.Data)
		}
		return r.Data, nil
	}
	data, miss := c.local.Get(ctx, name)
	if miss == nil && err == nil && !isAnswer(name) {
		// Main lost its copy, or this one is from before: give it back.
		c.ask(ctx, certificateRequest{Op: "put", Name: name, Data: data})
	}
	return data, miss
}

func (c *sharedCache) Put(ctx context.Context, name string, data []byte) error {
	_, err := c.ask(ctx, certificateRequest{Op: "put", Name: name, Data: data})
	if own := c.local.Put(ctx, name, data); own == nil {
		return nil // the certificate is safe; Main receives it with the next look
	}
	return err
}

func (c *sharedCache) Delete(ctx context.Context, name string) error {
	c.ask(ctx, certificateRequest{Op: "delete", Name: name})
	return c.local.Delete(ctx, name)
}

// issuer answers handshakes with certificates and sees to it that a missing
// one is asked for by a single gateway, and not again and again in vain: the
// authority allows five failures an hour.
type issuer struct {
	g     *gateway
	m     *autocert.Manager
	cache *sharedCache
	mu    sync.Mutex
	have  map[string]bool
	fails map[string]failedIssue
}
type failedIssue struct {
	err   error
	pause time.Duration
	until time.Time
}

var errElsewhere = errors.New("сертификат оформляет другой шлюз")

func newIssuer(g *gateway, dir string, authority *acme.Client) *issuer {
	s := &issuer{g: g, cache: &sharedCache{g, autocert.DirCache(dir)}, have: map[string]bool{}, fails: map[string]failedIssue{}}
	s.m = &autocert.Manager{Prompt: autocert.AcceptTOS, Cache: s.cache, HostPolicy: g.allowsName, Client: authority}
	return s
}

func (s *issuer) known(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.have[name]
}

func (s *issuer) keep(name string, err error, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		if len(s.have) > maxCertificates {
			clear(s.have)
		}
		s.have[name] = true
		delete(s.fails, name)
		return
	}
	f := s.fails[name]
	f.err, f.pause = err, min(max(time.Minute, 3*f.pause), time.Hour)
	f.until = now.Add(f.pause)
	s.fails[name] = f
	log.Printf("certificate for %s: %s; next attempt in %s", name, acmeReason(err), f.pause)
}

func (s *issuer) certificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	// The authority itself is asking: the answer may come from another gateway.
	if slices.Equal(hello.SupportedProtos, []string{acme.ALPNProto}) {
		return s.m.GetCertificate(hello)
	}
	name := strings.ToLower(strings.TrimSuffix(hello.ServerName, "."))
	if s.known(name) {
		return s.m.GetCertificate(hello)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	// Strangers' names must not reach Main.
	if err := s.g.allowsName(ctx, name); err != nil {
		return nil, err
	}
	for {
		if _, err := s.cache.Get(ctx, name); err == nil {
			cert, err := s.m.GetCertificate(hello)
			if err == nil {
				s.keep(name, nil, time.Now())
			}
			return cert, err
		}
		s.mu.Lock()
		f := s.fails[name]
		s.mu.Unlock()
		if time.Now().Before(f.until) {
			return nil, f.err
		}
		r, err := s.cache.ask(ctx, certificateRequest{Op: "lease", Name: name})
		if err != nil {
			return nil, err
		}
		if r.OK {
			cert, err := s.m.GetCertificate(hello)
			s.keep(name, err, time.Now())
			end := certificateRequest{Op: "release", Name: name}
			if err != nil {
				s.mu.Lock()
				end = certificateRequest{Op: "lease", Name: name, Hold: int((s.fails[name].pause + time.Minute).Seconds())}
				s.mu.Unlock()
			}
			s.cache.ask(context.Background(), end)
			return cert, err
		}
		select {
		case <-ctx.Done():
			return nil, errElsewhere
		case <-time.After(2 * time.Second):
		}
	}
}

/* Records for the domains of projects */

// siteRecord is one line for the DNS of a domain.
type siteRecord struct {
	Type, Host, Value string
	Gateway           string `json:",omitempty"` // its name; empty: Main
	Found             bool   // the domain already has it
}

type gatewayAddress struct{ Host, IP string }

// gatewayAddresses are the gateways on devices that visitors can reach now.
// They get certificates for any domain of a project. Called with q locked.
func (q *queue) gatewayAddresses() []gatewayAddress {
	var out []gatewayAddress
	for name, c := range q.edgeChecks {
		if !c.Open || q.Agents[name].Gateway != c.Host {
			continue
		}
		for _, g := range q.gateways {
			if g.Name == name && !g.lost {
				for _, ip := range ipv4(c.DNS) {
					out = append(out, gatewayAddress{c.Host, ip})
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b gatewayAddress) int { return strings.Compare(a.Host+" "+a.IP, b.Host+" "+b.IP) })
	return out
}

// siteRecords are the records that bring visitors of a domain here: to every
// gateway, so that one may fail, or to Main without gateways. Called with q
// locked.
func (q *queue) siteRecords(name string, seen []string) []siteRecord {
	labels := strings.Split(name, ".")
	host := "@"
	if len(labels) > 2 {
		host = strings.Join(labels[:len(labels)-2], ".")
	}
	var out []siteRecord
	for _, a := range q.gatewayAddresses() {
		out = append(out, siteRecord{"A", host, a.IP, a.Host, slices.Contains(seen, a.IP)})
	}
	if len(out) > 0 {
		return out
	}
	kind, host, value := dnsRecord(name, originHost(q.Settings.PublicURL), q.mainIPs)
	if kind == "" {
		return nil
	}
	return []siteRecord{{Type: kind, Host: host, Value: value, Found: slices.ContainsFunc(q.mainIPs, func(ip string) bool { return slices.Contains(seen, ip) })}}
}
