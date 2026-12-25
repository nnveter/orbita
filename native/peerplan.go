package main

// Main coordinates access; addresses come exclusively from the operator,
// never from an agent poll. The control messages carry no chunk bytes.
import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"
)

func peerAddresses(list string) (map[string]string, error) {
	m := map[string]string{}
	if list == "" {
		return m, nil
	}
	for _, item := range strings.Split(list, ",") {
		name, addr, _ := strings.Cut(strings.TrimSpace(item), "=")
		ap, err := netip.ParseAddrPort(addr)
		if err != nil || !safeName.MatchString(name) || m[name] != "" || ap.Port() == 0 || ap.Addr().IsUnspecified() || ap.Addr().IsMulticast() || ap.Addr().Zone() != "" {
			return nil, fmt.Errorf("ORBITA_PEERS: expected unique name=IP:port, got %q", item)
		}
		m[name] = ap.String()
	}
	return m, nil
}

func (q *queue) peerRPC(session string, cmd peerCommand) (string, error) {
	wait := time.Second
	if cmd.Op == "pull" {
		// A new destination can trigger repair on its first poll, before
		// its storage tunnel retries registration after three seconds.
		wait = 5 * time.Second
	}
	c, err := q.storeConn(session, wait)
	if err != nil {
		return "", errNoAnswer
	}
	timeout := 5 * time.Second
	if cmd.Op == "pull" {
		timeout = 5 * peerProgress
	}
	c.SetDeadline(time.Now().Add(timeout))
	data, _ := json.Marshal(cmd)
	if _, err = fmt.Fprintf(c, "PEER %s\n", data); err != nil {
		c.Close()
		return "", err
	}
	line, err := readLine(c)
	for err == nil && line == "WAIT" {
		c.SetDeadline(time.Now().Add(timeout))
		line, err = readLine(c)
	}
	if cmd.Op == "grant" && err == nil && strings.HasPrefix(line, "OK ") {
		// A permission leaves the connection idle again. Many small chunks
		// would otherwise wait for the agent to open new ones.
		q.Lock()
		pool := q.stores[session]
		q.Unlock()
		if pool != nil {
			c.SetDeadline(time.Time{})
			keepNewest(pool, c)
			return line, nil
		}
	}
	c.Close()
	return line, err
}

// Select a holder and optionally a third device. Both NATed agents can
// dial out to the relay. The relay has no facility to dial a target.
func (q *queue) peerRoute(d, target string, relay bool) (peerRoute, bool) {
	return q.peerRouteRange(d, target, relay, 0, 0)
}

// peerRouteRange is a way to a range of a chunk, size 0 for all of it.
func (q *queue) peerRouteRange(d, target string, relay bool, off, size int64) (peerRoute, bool) {
	var r peerRoute
	q.Lock()
	dest := q.nodes[target]
	// Only the internal gateway download handler uses an empty target.
	// Worker sessions have at least 16 characters.
	b := q.Blobs[d]
	ranged := size > 0
	if ranged {
		b.Size = size
	}
	if !q.peerOn() || b.Size <= 0 || !b.PerChunk || b.IV == "" ||
		target != "" && (!dest.Peer || q.Paused[dest.Name] || int64(dest.DiskMiB-q.reservedDisk(target))<<20 < b.Size) {
		q.Unlock()
		return r, false
	}
	var sources, relays []presence
	for id, n := range q.nodes {
		if id == target || !n.Peer || !n.Storage || q.Paused[n.Name] {
			continue
		}
		if ranged && n.Level < streamLevel && slices.Contains(b.Holders, n.Name) {
			continue // it would send the chunk from its start
		}
		if slices.Contains(b.Holders, n.Name) && (relay || len(q.peerAddrs(n)) > 0) {
			sources = append(sources, n)
		}
		if relay && n.PeerRelay && len(q.peerAddrs(n)) > 0 && q.linkRank(n.Name) < 2 && !q.resting(n.Name) && !q.Agents[n.Name].Drain {
			relays = append(relays, n)
		}
	}
	// Try first what is known to work.
	byRank := func(a, b presence) int { return q.linkRank(a.Name) - q.linkRank(b.Name) }
	slices.SortStableFunc(relays, byRank)
	if !relay {
		slices.SortStableFunc(sources, byRank)
	}
	addrs := map[string][]string{}
	for _, n := range append(slices.Clone(sources), relays...) {
		addrs[n.Session] = q.peerAddrs(n)
	}
	q.Unlock()
	type path struct{ src, endpoint presence }
	var paths []path
	for _, src := range sources {
		if !relay {
			paths = append(paths, path{src, src})
			continue
		}
		for _, n := range relays {
			if n.Session != src.Session {
				paths = append(paths, path{src, n})
			}
		}
	}
	// One device that hangs must not hide the others, but the caller is
	// waiting, and Main can still pass the data itself.
	for _, p := range paths[:min(3, len(paths))] {
		src, endpoint := p.src, p.endpoint
		r = peerRoute{Addr: addrs[endpoint.Session][0], More: addrs[endpoint.Session][1:], Ticket: digest([]byte(rand.Text() + rand.Text())), Digest: d, Size: b.Size, Off: off, Ranged: ranged, Relay: relay}
		grant := peerCommand{Op: "grant", Route: r}
		if relay {
			grant.Upload = digest([]byte(rand.Text() + rand.Text()))
		}
		reply, _ := q.peerRPC(endpoint.Session, grant)
		pin, ok := strings.CutPrefix(reply, "OK ")
		if !ok || !blobName.MatchString(pin) {
			continue
		}
		r.Pin = pin
		if relay {
			push := r
			push.Ticket = grant.Upload
			if reply, _ := q.peerRPC(src.Session, peerCommand{Op: "send", Route: push}); reply != "OK" {
				continue
			}
		}
		return r, true
	}
	return peerRoute{}, false
}

// peerCopy reports whether the device got the chunk past Main. errNoAnswer
// means the device itself is silent, so Main need not try either.
func (q *queue) peerCopy(d string, dest holder) (bool, error) {
	q.Lock()
	on := q.peerOn()
	q.Unlock()
	if !on {
		return false, nil
	}
	for _, relay := range []bool{false, true} {
		r, ok := q.peerRoute(d, dest.session, relay)
		if !ok {
			continue
		}
		r.Rate = q.repair.bytesPerSecond
		reply, err := q.peerRPC(dest.session, peerCommand{Op: "pull", Route: r})
		if err == errNoAnswer {
			return false, err
		}
		if reply == fmt.Sprintf("OK %s %d", d, r.Size) {
			q.Lock()
			if relay {
				q.stats.RelayBytes += uint64(r.Size)
			} else {
				q.stats.DirectBytes += uint64(r.Size)
			}
			q.Unlock()
			return true, nil
		}
		if !relay {
			// The way found open does not work now: test the ports of the
			// holders again soon instead of showing the old result.
			q.Lock()
			for _, h := range q.Blobs[d].Holders {
				if l, ok := q.peerLinks[h]; ok && l.OK > 0 && time.Now().Unix()-l.At > 30 {
					l.At = 0
					q.peerLinks[h] = l
				}
			}
			q.Unlock()
		}
	}
	return false, nil
}
