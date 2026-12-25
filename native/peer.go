package main

// Peer data plane. Only the authenticated storage tunnel can install a grant.
// A listener accepts a single random ticket, never a path, address or command.
// A relay joins two outbound connections and sees only stored ciphertext.

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

const peerTTL = 15 * time.Second
const peerIdle = 12 * time.Second
const peerProgress = 4 * time.Second
const peerContentType = "application/vnd.orbita.peer+json"

// Per worker process, independent of reconnects to Main.
var peerReceived, relayReceived, peerForwarded atomic.Uint64
var errPeerChecksum = errors.New("peer chunk checksum mismatch")

type peerInput struct{ *os.File }

func (p *peerInput) Close() error {
	err := p.File.Close()
	os.Remove(p.Name())
	return err
}

type peerRoute struct {
	More                      []string `json:",omitempty"` // other addresses of the same listener
	Addr, Pin, Ticket, Digest string
	Size, Rate                int64
	Off                       int64 `json:",omitempty"` // a range from here, Size long
	Ranged                    bool  `json:",omitempty"`
	Relay                     bool
}

type peerCommand struct {
	Op     string
	Route  peerRoute
	Upload string // separate write ticket for the source side of a relay
}

type peerGrant struct {
	size   int64
	off    int64
	ranged bool
	digest string
	reader *io.PipeReader
	writer *io.PipeWriter
}

func (g *peerGrant) close() {
	if g.reader != nil {
		g.reader.Close()
	}
	if g.writer != nil {
		g.writer.Close()
	}
}

type peerListener struct {
	net.Listener
	pin, dir string
	relay    bool
	dead     atomic.Bool // stopped accepting on its own
	mesh     atomic.Pointer[meshWorker]
	meshQ    *connQueue
	mu       sync.Mutex
	grants   map[string]*peerGrant
	slots    chan struct{}
}

func listenPeer(addr, dir string, relay bool) (*peerListener, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(1, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, priv)
	if err != nil {
		return nil, err
	}
	ln, err := tls.Listen("tcp", addr, &tls.Config{MinVersion: tls.VersionTLS13, NextProtos: []string{meshProto}, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: priv}}})
	if err != nil {
		return nil, err
	}
	p := &peerListener{Listener: ln, dir: dir, relay: relay, pin: digest(der), grants: make(map[string]*peerGrant), slots: make(chan struct{}, 32)}
	p.meshQ = &connQueue{addr: ln.Addr(), conns: make(chan net.Conn), done: make(chan struct{})}
	s := &http.Server{ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if m := p.mesh.Load(); m != nil {
				m.ServeHTTP(w, r)
			} else {
				http.NotFound(w, r)
			}
		})}
	go s.Serve(p.meshQ)
	go p.accept()
	return p, nil
}

func (p *peerListener) Close() error {
	p.meshQ.Close()
	return p.Listener.Close()
}

func (p *peerListener) accept() {
	failed := 0
	for {
		c, err := p.Accept()
		if errors.Is(err, net.ErrClosed) {
			p.dead.Store(true)
			return
		}
		if err != nil {
			// Out of descriptors for a moment, or the network went away. A
			// listener that does not recover is opened anew (applyPeer).
			if failed++; failed >= 10 {
				log.Printf("peer: listener stopped: %v", err)
				p.dead.Store(true)
				p.Close()
				return
			}
			time.Sleep(time.Duration(failed) * 50 * time.Millisecond)
			continue
		}
		failed = 0
		select {
		case p.slots <- struct{}{}:
			go func() { defer func() { <-p.slots }(); p.handle(c) }()
		default:
			c.Close()
		}
	}
}

func (p *peerListener) grant(r peerRoute, upload string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.grants) >= 128 || p.grants[r.Ticket] != nil || !blobName.MatchString(r.Ticket) {
		return false
	}
	install := func(ticket string, g *peerGrant) {
		p.grants[ticket] = g
		time.AfterFunc(peerTTL, func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.grants[ticket] == g {
				delete(p.grants, ticket)
				g.close()
			}
		})
	}
	if r.Relay {
		if !p.relay || !blobName.MatchString(upload) || upload == r.Ticket || p.grants[upload] != nil {
			return false
		}
		rd, wr := io.Pipe()
		install(upload, &peerGrant{size: r.Size, writer: wr})
		install(r.Ticket, &peerGrant{size: r.Size, reader: rd})
	} else {
		install(r.Ticket, &peerGrant{size: r.Size, off: r.Off, ranged: r.Ranged, digest: r.Digest})
	}
	return true
}

// Apply a sliding deadline to both sides, including transfers throttled by
// the repair budget. A stalled peer must not stop all repairs.
type peerStream struct{ net.Conn }

func (s peerStream) Read(b []byte) (int, error) {
	s.SetReadDeadline(time.Now().Add(peerIdle))
	return s.Conn.Read(b)
}
func (s peerStream) Write(b []byte) (int, error) {
	s.SetWriteDeadline(time.Now().Add(peerIdle))
	return s.Conn.Write(b)
}

func (p *peerListener) handle(c net.Conn) {
	keep := false
	defer func() {
		if !keep {
			c.Close()
		}
	}()
	c.SetDeadline(time.Now().Add(4 * time.Second))
	if t := c.(*tls.Conn); t.Handshake() != nil {
		return
	} else if t.ConnectionState().NegotiatedProtocol == meshProto {
		c.SetDeadline(time.Time{})
		select {
		case p.meshQ.conns <- struct{ net.Conn }{c}: // http.Server drops TLS with a protocol it does not know
			keep = true
		case <-p.meshQ.done:
		}
		return
	}
	var ticket [64]byte
	if _, err := io.ReadFull(c, ticket[:]); err != nil {
		return
	}
	p.mu.Lock()
	g := p.grants[string(ticket[:])]
	delete(p.grants, string(ticket[:]))
	p.mu.Unlock()
	if g == nil {
		return
	}
	defer g.close()
	if _, err := c.Write([]byte{1}); err != nil {
		return
	}
	stream := peerStream{c}
	switch {
	case g.writer != nil:
		io.CopyN(g.writer, stream, g.size)
	case g.reader != nil:
		n, _ := io.CopyN(stream, g.reader, g.size)
		peerForwarded.Add(uint64(n))
	default:
		if g.ranged && !soundChunk(filepath.Join(p.dir, g.digest), g.digest) {
			return
		}
		f, err := os.Open(filepath.Join(p.dir, g.digest))
		if err != nil {
			return
		}
		defer f.Close()
		f.Seek(g.off, io.SeekStart)
		io.CopyN(stream, f, g.size)
	}
}

// unreachable remembers addresses that did not answer. Behind a firewall
// every chunk would otherwise wait for the same timeout again.
var unreachable = struct {
	sync.Mutex
	until map[string]time.Time
}{until: map[string]time.Time{}}

const peerCooldown = 30 * time.Second

var errPeerUnreachable = errors.New("peer did not answer a moment ago")

func (r peerRoute) dial(ctx context.Context) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	c, _, err := r.connect(ctx, "", false)
	if err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	c.SetDeadline(deadline)
	var ack [1]byte
	if _, err = io.WriteString(c, r.Ticket); err == nil {
		_, err = io.ReadFull(c, ack[:])
	}
	if err != nil || ack[0] != 1 {
		c.Close()
		return nil, errors.New("peer ticket rejected")
	}
	return c, nil
}

// connect tries the addresses of a listener almost at once and keeps the
// first that proves the certificate. Addresses that did not answer a moment
// ago are left out, unless all is set. The context limits the attempt only.
func (r peerRoute) connect(ctx context.Context, proto string, all bool) (net.Conn, string, error) {
	var addrs []string
	unreachable.Lock()
	for _, a := range append([]string{r.Addr}, r.More...) {
		if a != "" && (all || !time.Now().Before(unreachable.until[a])) {
			addrs = append(addrs, a)
		}
	}
	unreachable.Unlock()
	if len(addrs) == 0 {
		return nil, "", errPeerUnreachable
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true, VerifyConnection: func(cs tls.ConnectionState) error {
		// Main names the certificate over its own authenticated channel.
		if len(cs.PeerCertificates) != 1 || digest(cs.PeerCertificates[0].Raw) != r.Pin {
			return errors.New("peer certificate mismatch")
		}
		return nil
	}}
	if proto != "" {
		cfg.NextProtos = []string{proto}
	}
	type result struct {
		c    net.Conn
		addr string
		err  error
	}
	try, stop := context.WithCancel(ctx)
	defer stop()
	results := make(chan result, len(addrs))
	for i, a := range addrs {
		go func() {
			select {
			case <-try.Done():
				results <- result{err: try.Err()}
				return
			case <-time.After(time.Duration(i) * 150 * time.Millisecond):
			}
			c, err := (&tls.Dialer{Config: cfg}).DialContext(try, "tcp", a)
			// Losing the race or giving up says nothing about the address; a
			// wrong certificate is an answer, the next grant brings a new pin.
			var op *net.OpError
			late := ctx.Err() == context.DeadlineExceeded
			if err == nil || late || try.Err() == nil {
				unreachable.Lock()
				if delete(unreachable.until, a); err != nil && (late || errors.As(err, &op) && op.Op == "dial") {
					unreachable.until[a] = time.Now().Add(peerCooldown)
				}
				unreachable.Unlock()
			}
			results <- result{c, a, err}
		}()
	}
	var first error
	for n := range addrs {
		x := <-results
		if x.err == nil {
			go func() {
				for range len(addrs) - n - 1 {
					if y := <-results; y.c != nil {
						y.c.Close()
					}
				}
			}()
			return x.c, x.addr, nil
		}
		if first == nil {
			first = x.err
		}
	}
	return nil, "", first
}

// Peer inputs are verified before any bytes reach a task. Repairs publish
// only a complete verified file. Temporary files contain ciphertext.
func (r peerRoute) receive(ctx context.Context, dir string) (*os.File, error) {
	if !blobName.MatchString(r.Digest) || r.Size <= 0 {
		return nil, errors.New("invalid peer chunk")
	}
	if free, _ := freeDiskMiB(dir); free < 1024+int(r.Size>>20) {
		return nil, errors.New("low disk space")
	}
	start := time.Now()
	c, err := r.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	var src io.Reader = peerStream{c}
	if r.Rate > 0 {
		src = &repairReader{Reader: src, rate: r.Rate, start: time.Now()}
	}
	f, err := verifiedPeerFile(dir, src, r.Digest, r.Size)
	if err != nil {
		return nil, err
	}
	if r.Relay {
		relayReceived.Add(uint64(r.Size))
	} else {
		peerReceived.Add(uint64(r.Size))
	}
	log.Printf("peer: received %d bytes (relay=%t, %.1f MiB/s)", r.Size, r.Relay, float64(r.Size)/(1<<20)/time.Since(start).Seconds())
	return f, nil
}

func verifiedPeerFile(dir string, src io.Reader, d string, size int64) (*os.File, error) {
	f, err := os.CreateTemp(dir, ".put-peer-*")
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	_, err = io.CopyN(io.MultiWriter(f, h), src, size)
	if err == nil && fmt.Sprintf("%x", h.Sum(nil)) != d {
		err = errPeerChecksum
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		f.Close()
		os.Remove(f.Name())
		return nil, err
	}
	return f, nil
}

// peerCommand returns true when the connection may carry more commands.
func (s *storer) peerCommand(data string, w io.Writer) bool {
	var cmd peerCommand
	if !s.peerOn.Load() || json.Unmarshal([]byte(data), &cmd) != nil {
		return false
	}
	r := cmd.Route
	if cmd.Op == "check" {
		fmt.Fprintln(w, r.check(s.ctx))
		return false
	}
	if !blobName.MatchString(r.Digest) || r.Size <= 0 || r.Off < 0 {
		return false
	}
	switch cmd.Op {
	case "grant":
		if p := s.peer.Load(); p != nil && p.grant(r, cmd.Upload) {
			_, err := fmt.Fprintln(w, "OK", p.pin)
			return err == nil
		}
	case "send":
		if r.Ranged && !soundChunk(filepath.Join(s.dir, r.Digest), r.Digest) {
			return false
		}
		// Connect before confirming to Main, then stream independently.
		f, err := os.Open(filepath.Join(s.dir, r.Digest))
		if err != nil {
			return false
		}
		defer f.Close()
		c, err := r.dial(s.ctx)
		if err != nil {
			return false
		}
		defer c.Close()
		if _, err = fmt.Fprintln(w, "OK"); err == nil {
			f.Seek(r.Off, io.SeekStart)
			io.CopyN(peerStream{c}, f, r.Size)
		}
	case "pull":
		// Report progress: a large chunk over a slow link takes minutes, and
		// Main must tell that from a device that is gone. When Main hangs up
		// the copy stops too.
		ctx, cancel := context.WithCancel(s.ctx)
		defer cancel()
		done := make(chan struct{})
		quiet := make(chan struct{})
		go func() {
			defer close(quiet)
			tick := time.NewTicker(peerProgress)
			defer tick.Stop()
			for {
				select {
				case <-done:
					return
				case <-tick.C:
					if _, err := io.WriteString(w, "WAIT\n"); err != nil {
						cancel()
						return
					}
				}
			}
		}()
		f, err := r.receive(ctx, s.dir)
		close(done)
		<-quiet
		if err != nil {
			return false
		}
		defer os.Remove(f.Name())
		if f.Close() == nil && os.Rename(f.Name(), filepath.Join(s.dir, r.Digest)) == nil {
			fmt.Fprintln(w, "OK", r.Digest, r.Size)
		}
	}
	return false
}
