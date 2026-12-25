package main

import (
	"bytes"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Run the real Main HTTP handler, storage tunnels and TLS sockets on loopback.
// Source is the only holder when the task runs. z-relay is never the target.
func TestPeerTransfers(t *testing.T) {
	for _, mode := range []string{"direct", "relay", "fallback", "legacy", "corrupt", "outbound"} {
		t.Run(mode, func(t *testing.T) {
			q, _ := newQueue(t)
			q.peers = map[string]string{}
			s := httptest.NewServer(q.api("admin", "worker"))
			defer s.Close()
			oldRoot := workRoot
			workRoot = t.TempDir()
			defer func() { workRoot = oldRoot }()
			dirs := map[string]string{}
			start := func(name string, listen, relay bool) Node {
				n := storageNode(name)
				n.Peer, n.PeerRelay = mode != "legacy" || name != "b", relay
				dirs[name] = t.TempDir()
				var p *peerListener
				if listen {
					var err error
					p, err = listenPeer("127.0.0.1:0", dirs[name], relay)
					if err != nil {
						t.Fatal(err)
					}
					q.peers[name] = p.Addr().String()
					if mode == "fallback" || (mode == "relay" && name == "a") {
						p.Close()
					}
				}
				var jobs []Job
				if err := call(s.URL, "poll", "worker", Poll{Node: n}, &jobs); err != nil {
					t.Fatal(err)
				}
				if mode == "outbound" && name == "b" {
					// The first poll can arrive well before the destination's
					// storage connections. Start those during the copy below.
					return n
				}
				st := startStorageWithPeer(s.URL, "worker", n, dirs[name], p)
				t.Cleanup(st.stop)
				waitStores(t, q, name)
				return n
			}
			a := start("a", mode != "outbound", false)
			plain := bytes.Repeat([]byte("abcd0123"), 256<<10)
			f, err := q.upload(t.Context(), bytes.NewReader(plain), StoredFile{ID: "first", Name: "data", Replicas: 1}, 4<<20, 4<<20)
			if err != nil || len(f.Chunks) != 1 {
				t.Fatalf("upload: %v %+v", err, f)
			}
			d := f.Chunks[0]
			b := start("b", false, false)
			if mode == "relay" || mode == "fallback" || mode == "outbound" {
				start("z-relay", true, true)
			}
			j := Job{ID: "test", State: "pending", Task: Task{Blob: d}}
			q.Lock()
			q.partCipher(&j.Task, d)
			q.Jobs = []Job{j}
			q.leases[j.ID] = lease{Owner: b.Session, Until: time.Now().Add(time.Minute), Started: time.Now()}
			q.Unlock()
			if rd, err := openInput(t.Context(), s.URL, "worker", a, j, nil); err == nil {
				rd.Close()
				t.Fatal("unleased worker got data")
			}
			if mode == "corrupt" {
				if err := os.WriteFile(filepath.Join(dirs["a"], d), plain, 0600); err != nil {
					t.Fatal(err)
				}
				if rd, err := openInput(t.Context(), s.URL, "worker", b, j, nil); err != errPeerChecksum {
					if rd != nil {
						rd.Close()
					}
					t.Fatal("corrupt fallback input", err)
				}
				if err := q.copyBlob(d, ""); err == nil {
					t.Fatal("corrupt replica accepted")
				}
				q.Lock()
				holders := q.Blobs[d].Holders
				q.Unlock()
				if len(holders) != 1 || holders[0] != "a" {
					t.Fatal("registered corrupt replica", holders)
				}
				return
			}
			rd, err := openInput(t.Context(), s.URL, "worker", b, j, nil)
			if err != nil {
				t.Fatal(err)
			}
			_, peer := rd.(*cryptReader).r.(*peerInput)
			got, err := io.ReadAll(rd)
			rd.Close()
			wantRelay := mode == "relay" || mode == "outbound"
			if err != nil || !bytes.Equal(got, plain) || peer != (mode == "direct" || wantRelay) {
				t.Fatalf("input peer=%t bytes=%d err=%v", peer, len(got), err)
			}
			if files, _ := os.ReadDir(workDir("tmp")); len(files) != 0 {
				t.Fatal("leaked temp input", files)
			}
			if mode == "outbound" {
				ready := make(chan *storer, 1)
				go func() {
					time.Sleep(1500 * time.Millisecond)
					ready <- startStorage(s.URL, "worker", b, dirs["b"])
				}()
				defer func() { (<-ready).stop() }()
			}
			if err := q.copyBlob(d, ""); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(dirs["b"], d))
			if err != nil || digest(raw) != d || !bytes.Equal(plainChunk(q, d, raw), plain) {
				t.Fatal("replica", err)
			}
			q.Lock()
			direct, relayed := q.stats.DirectBytes, q.stats.RelayBytes
			q.Unlock()
			if (direct == uint64(len(raw))) != (mode == "direct") || (relayed == uint64(len(raw))) != wantRelay {
				t.Fatal("repair route", direct, relayed)
			}
		})
	}
}

func TestPeerTicket(t *testing.T) {
	dir := t.TempDir()
	p, err := listenPeer("127.0.0.1:0", dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	data := []byte("test")
	r := peerRoute{Addr: p.Addr().String(), Digest: digest(data), Size: 4, Ticket: digest([]byte("one"))}
	if err := os.WriteFile(filepath.Join(dir, r.Digest), data, 0600); err != nil {
		t.Fatal(err)
	}
	if !p.grant(r, "") || p.grant(r, "") {
		t.Fatal("grant")
	}
	if c, err := r.dial(t.Context()); err == nil {
		c.Close()
		t.Fatal("wrong certificate accepted")
	}
	r.Pin = p.pin
	f, err := r.receive(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	(&peerInput{f}).Close()
	if c, err := r.dial(t.Context()); err == nil {
		c.Close()
		t.Fatal("ticket replay")
	}
	r.Ticket = digest([]byte("two"))
	if err := os.WriteFile(filepath.Join(dir, r.Digest), []byte("bad!"), 0600); err != nil {
		t.Fatal(err)
	}
	if !p.grant(r, "") {
		t.Fatal("grant")
	}
	if f, err := r.receive(t.Context(), dir); err == nil {
		f.Close()
		t.Fatal("accepted corrupt data")
	}
	if files, _ := os.ReadDir(dir); len(files) != 1 {
		t.Fatal("leaked partial file", files)
	}
	r.Relay = true
	if p.grant(r, strings.Repeat("a", 64)) {
		t.Fatal("relay not enabled")
	}
}

func TestPeerAddresses(t *testing.T) {
	if m, err := peerAddresses("a=127.0.0.1:1234, b=[::1]:2345"); err != nil || len(m) != 2 {
		t.Fatal(m, err)
	}
	for _, bad := range []string{"a=example.org:1234", "a=127.0.0.1:0", "a=0.0.0.0:123", "a=127.0.0.1:1234,a=127.0.0.1:2345"} {
		if _, err := peerAddresses(bad); err == nil {
			t.Fatal(bad)
		}
	}
}
