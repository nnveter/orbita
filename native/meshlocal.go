package main

// Mesh without setup: any device whose exchange port others can reach may
// lead a group. Programs talk plain HTTP to their own agent; the agent takes
// the message to the leading device over the pinned TLS connection of the
// exchange, or through Main when there is no direct way. Main hands it over
// a storage tunnel. All ways end at the same place, so parts of one group
// may use different ones.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const meshProto = "orbita-mesh"

// meshCarried counts bytes this device passed as the leader of groups.
var meshCarried atomic.Uint64

/* The leading device */

// connQueue feeds accepted connections to an http.Server.
type connQueue struct {
	addr  net.Addr
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (l *connQueue) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
func (l *connQueue) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *connQueue) Addr() net.Addr { return l.addr }

// meshOver answers one request that came through a storage tunnel.
func (s *storer) meshOver(r *bufio.Reader, w io.Writer) {
	mesh := s.mesh.Load()
	if mesh == nil {
		return
	}
	req, err := http.ReadRequest(r)
	if err != nil {
		return
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, meshMaxBody+1))
	if err != nil {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	go func() { // Main hangs up when the part is gone
		r.ReadByte()
		cancel()
	}()
	req = req.WithContext(ctx)
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	out := &memoryResponse{header: http.Header{}, code: 200}
	mesh.ServeHTTP(out, req)
	(&http.Response{StatusCode: out.code, ProtoMajor: 1, ProtoMinor: 1, Request: req, Header: out.header, Close: true,
		Body: io.NopCloser(&out.body), ContentLength: int64(out.body.Len())}).Write(w)
}

type memoryResponse struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (m *memoryResponse) Header() http.Header         { return m.header }
func (m *memoryResponse) WriteHeader(c int)           { m.code = c }
func (m *memoryResponse) Write(b []byte) (int, error) { return m.body.Write(b) }

/* Main */

// meshOverTunnel passes a request to the leading device of a group.
func (q *queue) meshOverTunnel(w http.ResponseWriter, r *http.Request, site meshSite) {
	session := ""
	q.Lock()
	for id, n := range q.nodes {
		if meshBinding(n.Node) == site.Binding {
			session = id
		}
	}
	q.Unlock()
	if session == "" {
		http.Error(w, "mesh device unavailable", 502)
		return
	}
	t := &http.Transport{DisableKeepAlives: true, DisableCompression: true, DialContext: func(context.Context, string, string) (net.Conn, error) {
		c, err := q.storeConn(session, 5*time.Second)
		if err != nil {
			return nil, err
		}
		if _, err := io.WriteString(c, "MESH\n"); err != nil {
			c.Close()
			return nil, err
		}
		return c, nil
	}}
	passMesh(w, r, &http.Client{Transport: t, CheckRedirect: client.CheckRedirect}, "http://mesh")
}

/* The agent of a part */

type meshWay struct {
	base   string // Main
	direct *http.Client
	users  int
}

// meshGate is the agent's own door for programs, open while parts run.
var meshGate = struct {
	sync.Mutex
	addr string
	ways map[string]*meshWay
}{ways: map[string]*meshWay{}}

type meshDialError struct{ error }

// openMeshGate returns the address for the programs of a group and what to
// call when the part ends.
func openMeshGate(base string, node Node, j Job) (string, func(), error) {
	g := &meshGate
	g.Lock()
	defer g.Unlock()
	if g.addr == "" {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return "", nil, err
		}
		g.addr = "http://" + ln.Addr().String()
		s := &http.Server{Handler: http.HandlerFunc(serveMeshGate), ReadHeaderTimeout: 10 * time.Second}
		go func() { log.Print("mesh: ", s.Serve(ln)) }()
	}
	// The path is a secret of the group: other programs on this computer
	// see the port, but not the token either way.
	id := j.Parent + "-" + rand.Text()
	way := &meshWay{base: base}
	if site := j.MeshSite; node.Peer && len(site.Addrs) > 0 {
		r := peerRoute{Addr: site.Addrs[0], More: site.Addrs[1:], Pin: site.Pin}
		way.direct = &http.Client{CheckRedirect: client.CheckRedirect, Transport: &http.Transport{
			MaxIdleConnsPerHost: 8, IdleConnTimeout: 20 * time.Second, DisableCompression: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
				c, _, err := r.connect(ctx, meshProto, false)
				if err != nil {
					return nil, meshDialError{err}
				}
				return c, nil
			}}}
	}
	g.ways[id] = way
	return g.addr + "/" + id, func() {
		g.Lock()
		defer g.Unlock()
		delete(g.ways, id)
		if way.direct != nil {
			way.direct.CloseIdleConnections()
		}
	}, nil
}

func serveMeshGate(w http.ResponseWriter, r *http.Request) {
	id, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	meshGate.Lock()
	way := meshGate.ways[id]
	meshGate.Unlock()
	if way == nil {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, meshMaxBody+1))
	if err != nil {
		return
	}
	if len(body) > meshMaxBody {
		http.Error(w, "Сообщение больше 8 МиБ", http.StatusRequestEntityTooLarge)
		return
	}
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/"+id)
	if r.URL.RawQuery != "" {
		path += "?" + r.URL.RawQuery
	}
	do := func(c *http.Client, origin string) error {
		req, err := http.NewRequestWithContext(r.Context(), r.Method, origin+path, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("X-Mesh-Token", r.Header.Get("X-Mesh-Token"))
		resp, err := c.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		for _, h := range []string{"Content-Type", "Content-Length"} {
			if v := resp.Header.Get(h); v != "" {
				w.Header().Set(h, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
		return nil
	}
	if way.direct != nil {
		err := do(way.direct, "http://mesh")
		// Only a request that was never sent may go another way.
		if _, unsent := errors.AsType[meshDialError](err); err == nil {
			return
		} else if !unsent {
			http.Error(w, "mesh device unavailable", 502)
			return
		}
	}
	if err := do(streamClient, way.base); err != nil {
		http.Error(w, "mesh device unavailable", 502)
	}
}
