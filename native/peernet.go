package main

// The exchange between devices without manual setup. Agents tell Main the
// port they listen on and their own addresses; Main adds the address it sees
// them at. Whoever connects tries them all and trusts only the certificate
// Main names, so a wrong address costs a moment and can't redirect data.
// Main has other devices test every listener and shows the result.

import (
	"context"
	"fmt"
	"log"
	"maps"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	peerPort     = 8791 // unless -peer-listen names another one
	maxPeerAddrs = 6
	// checks of a listener: often until it works, then now and then.
	checkClosed, checkOpen = time.Minute, 5 * time.Minute
	checksPerDevice        = 3
)

// peerLink is what other devices found when they tried a listener.
type peerLink struct {
	At        int64
	Tried, OK int
	MS        int      `json:",omitempty"`
	Addr      string   `json:",omitempty"`
	Failed    []string `json:",omitempty"` // devices that could not connect
}

/* Main */

func (q *queue) peerOn() bool { return len(q.peers) > 0 || q.Settings.Peer != "off" }

// peerMode is what a device should do: "on", "off" or "" as it was started.
// Called with q locked.
func (q *queue) peerMode(name string) string {
	if !q.peerOn() {
		return "off" // for the whole cluster
	}
	if m := q.Agents[name].Peer; m != "" {
		return m
	}
	return q.Settings.Peer
}

// peerOff says why a device does not exchange data though its settings may
// say it does. Called with q locked.
func (q *queue) peerOff(n Node) string {
	switch {
	case n.Peer && q.peerOn():
		return clip(n.NoPeer, 300)
	case !q.peerOn():
		return "обмен отключён в кластере"
	case q.peerMode(n.Name) != "on":
		return ""
	case n.NoPeer != "":
		return clip(n.NoPeer, 300)
	}
	return "агент ещё не подтвердил включение"
}

// peerAddrs lists where a listener may be reached. The administrator's
// address is final. Called with q locked.
func (q *queue) peerAddrs(n presence) []string {
	if a := q.peers[n.Name]; a != "" {
		return []string{a}
	}
	if !n.Peer || n.PeerPort <= 0 || n.PeerPort > 65535 || q.Settings.Peer == "off" {
		return nil
	}
	var out []string
	add := func(s string) {
		ip, err := netip.ParseAddr(s)
		ip = ip.Unmap()
		if err != nil || !ip.IsGlobalUnicast() || ip.Zone() != "" {
			return
		}
		if a := netip.AddrPortFrom(ip, uint16(n.PeerPort)).String(); !slices.Contains(out, a) && len(out) < maxPeerAddrs {
			out = append(out, a)
		}
	}
	// Neighbours first, then the address the device has on the internet.
	for i, a := range n.PeerAddrs {
		if i == 1 {
			add(n.IP)
		}
		add(a)
	}
	add(n.IP)
	return out
}

// linkRank orders listeners: known to work, not tried yet, closed.
func (q *queue) linkRank(name string) int {
	switch l, ok := q.peerLinks[name]; {
	case ok && l.OK > 0:
		return 0
	case ok && l.Tried > 0:
		return 2
	}
	return 1
}

// checkPeers has devices try the listeners of others. all: right now.
func (q *queue) checkPeers(now time.Time, all bool) {
	type task struct {
		name string
		r    peerRoute
		by   []presence
	}
	var tasks []task
	q.Lock()
	if q.peerOn() && q.leading() {
		var testers []presence
		for session, n := range q.nodes {
			if n.Peer && n.Storage && q.stores[session] != nil {
				testers = append(testers, n)
			}
		}
		for _, n := range q.nodes {
			addrs := q.peerAddrs(n)
			l, known := q.peerLinks[n.Name]
			every := checkOpen
			if l.OK == 0 {
				every = checkClosed
			}
			if len(addrs) == 0 || n.PeerPin == "" || known && !all && now.Unix()-l.At < int64(every.Seconds()) {
				continue
			}
			t := task{name: n.Name, r: peerRoute{Addr: addrs[0], More: addrs[1:], Pin: n.PeerPin}}
			for _, i := range rand.Perm(len(testers)) {
				if testers[i].Session != n.Session && len(t.by) < checksPerDevice {
					t.by = append(t.by, testers[i])
				}
			}
			tasks = append(tasks, t)
		}
	}
	q.Unlock()
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for _, t := range tasks {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			l := peerLink{At: now.Unix()}
			for _, by := range t.by {
				line, err := q.peerRPC(by.Session, peerCommand{Op: "check", Route: t.r})
				if err == errNoAnswer {
					continue // that device is the one with trouble
				}
				l.Tried++
				f := strings.Fields(line)
				if len(f) != 3 || f[0] != "OK" {
					l.Failed = append(l.Failed, by.Name)
					continue
				}
				l.OK++
				if ms, _ := strconv.Atoi(f[1]); l.Addr == "" || ms < l.MS {
					l.MS, l.Addr = ms, clip(f[2], 64)
				}
			}
			slices.Sort(l.Failed)
			q.Lock()
			defer q.Unlock()
			if !slices.ContainsFunc(slices.Collect(maps.Values(q.nodes)), func(n presence) bool { return n.Name == t.name && n.PeerPin == t.r.Pin }) {
				return // closed or opened anew meanwhile
			}
			if q.peerLinks == nil {
				q.peerLinks = map[string]peerLink{}
			}
			q.peerLinks[t.name] = l
			q.notify()
		}()
	}
	wg.Wait()
}

/* Agent */

// peerLaunch is how the agent was started.
type peerLaunch struct {
	peer, relay bool
	listen      string
	denied      bool // -peer=false: the owner of the device forbids it
}

// applyPeer opens or closes the listener as the panel asks.
func (a *agent) applyPeer(mode string) {
	l, n, s := a.peerLaunch, &a.node, a.storer
	if l.denied {
		mode = "off"
	}
	n.Peer = mode == "on" || mode != "off" && (l.peer || l.listen != "")
	trouble := ""
	if l.denied {
		trouble = "запрещён при запуске агента (-peer=false)"
	} else if n.Peer && s == nil {
		trouble = "на устройстве отключено хранение, порт не открывается"
	}
	listen := l.listen
	if mode == "on" && listen == "" {
		listen = ":" + strconv.Itoa(peerPort)
	}
	if mode == "off" || s == nil {
		listen = ""
	}
	if s != nil {
		s.peerOn.Store(n.Peer)
		if cur := s.peer.Load(); listen != a.peerListen || cur != nil && cur.dead.Load() {
			if cur != nil {
				cur.Close()
				s.peer.Store(nil)
			}
			a.peerListen = listen
			if listen != "" {
				p, err := listenPeer(listen, s.dir, mode == "on" || l.relay)
				if err != nil && l.listen == "" {
					// Another agent on this computer has the usual port.
					p, err = listenPeer(":0", s.dir, true)
				}
				if err != nil {
					log.Printf("peer: %v", err)
					a.peerListen = "" // try again at the next refresh
					trouble = "порт не открыт: " + clip(oneLine(err.Error()), 200)
				} else {
					p.mesh.Store(a.mesh)
					s.peer.Store(p)
					log.Printf("peer: listening on %s (relay=%t)", p.Addr(), p.relay)
				}
			}
		}
	}
	n.NoPeer = trouble
	n.PeerPort, n.PeerAddrs, n.PeerPin, n.PeerRelay, n.MeshAuto = 0, nil, "", false, false
	if s == nil {
		return
	}
	if p := s.peer.Load(); p != nil {
		at := p.Addr().(*net.TCPAddr)
		n.PeerPort, n.PeerPin, n.PeerRelay, n.MeshAuto = at.Port, p.pin, p.relay, a.mesh != nil
		if at.IP.IsUnspecified() {
			n.PeerAddrs = localAddrs()
		} else {
			n.PeerAddrs = []string{at.IP.String()}
		}
	}
}

// localAddrs lists the device's own addresses. Networks inside the computer
// (containers, virtual machines) go last: every device has the same ones.
// ORBITA_HOST_ADDRS names the addresses of the host: a container does not see
// them. Android hides the list of interfaces from apps, so there the address
// used for the way out stands in.
func localAddrs() []string {
	var near, inner []string
	for _, s := range strings.FieldsFunc(os.Getenv("ORBITA_HOST_ADDRS"), func(r rune) bool { return r == ' ' || r == ',' || r == '\n' }) {
		if ip, err := netip.ParseAddr(s); err == nil && ip.Unmap().IsGlobalUnicast() && ip.Zone() == "" {
			near = append(near, ip.Unmap().String())
		}
	}
	host := len(near)
	list, _ := net.Interfaces()
	for _, i := range list {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		name := strings.ToLower(i.Name)
		virtual := false
		for _, p := range []string{"docker", "br-", "veth", "virbr", "vethernet", "vmnet", "vboxnet", "virtualbox", "vmware", "podman", "cni"} {
			virtual = virtual || strings.HasPrefix(name, p)
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			p, err := netip.ParsePrefix(a.String())
			if err != nil || !p.Addr().Unmap().IsGlobalUnicast() {
				continue
			}
			ip := p.Addr().Unmap()
			switch {
			case virtual:
				inner = append(inner, ip.String())
			case host > 0: // inside a container: only its neighbours reach it
				inner = append(inner, ip.String())
			case ip.Is4():
				near = slices.Insert(near, 0, ip.String())
			default:
				near = append(near, ip.String())
			}
		}
	}
	if len(near)+len(inner) == 0 {
		near = outwardAddrs()
	}
	out := append(near, inner...)
	return out[:min(len(out), 8)]
}

// outwardAddrs asks the system which address it would use; nothing is sent.
func outwardAddrs() (out []string) {
	for _, to := range []string{"1.1.1.1:53", "[2606:4700:4700::1111]:53"} {
		c, err := net.Dial("udp", to)
		if err != nil {
			continue
		}
		if a, ok := c.LocalAddr().(*net.UDPAddr); ok && a.IP.IsGlobalUnicast() {
			out = append(out, a.IP.String())
		}
		c.Close()
	}
	return out
}

// checkPeer tries a listener for Main.
func (r peerRoute) check(ctx context.Context) string {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	c, addr, err := r.connect(ctx, "", true)
	if err != nil {
		return "FAIL"
	}
	c.Close()
	return fmt.Sprintf("OK %d %s", max(1, time.Since(start).Milliseconds()), addr)
}
