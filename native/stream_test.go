package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// A run reads ranges of a file over HTTP without FUSE and without the whole
// file: from a copy of its own device, from another device directly, or
// through Main, and the second reader finds the blocks in the cache.
func TestStreamsReadRanges(t *testing.T) {
	const size = 40<<20 + 12345
	plain := make([]byte, size)
	src := rand.NewChaCha8([32]byte{7})
	src.Read(plain)
	for _, mode := range []string{"main", "peer", "local"} {
		t.Run(mode, func(t *testing.T) {
			q, _ := newQueue(t)
			url := newMainFor(t, q)
			oldRoot, oldBlobs := workRoot, blobDir
			workRoot, blobDir = t.TempDir(), ""
			defer func() { workRoot, blobDir = oldRoot, oldBlobs }()
			q.peers = map[string]string{}
			holder := storageNode("holder")
			holder.Level, holder.Peer = agentLevel, true
			dir := t.TempDir()
			var p *peerListener
			if mode == "peer" {
				var err error
				if p, err = listenPeer("127.0.0.1:0", dir, false); err != nil {
					t.Fatal(err)
				}
				q.peers["holder"] = p.Addr().String()
			}
			stop := keepOnline(t, url, holder)
			defer close(stop)
			waitFor(t, "the device", func() bool { q.Lock(); defer q.Unlock(); return len(q.nodes) == 1 })
			st := startStorageWithPeer(url, "worker", holder, dir, p)
			defer st.stop()
			waitStores(t, q, "holder")
			f, err := q.upload(t.Context(), bytes.NewReader(plain), StoredFile{ID: "big", Name: "big.bin", Replicas: 1}, 9<<20, 1<<40)
			if err != nil || len(f.Chunks) < 4 {
				t.Fatal(err, len(f.Chunks))
			}
			reader := node("reader", 2)
			reader.Level, reader.Peer, reader.DiskMiB, reader.FreeDiskMiB = agentLevel, true, 50000, 50000
			j := Job{ID: "READ", State: "pending", Task: Task{Kind: "program", Attach: []Attachment{{File: "big", Name: "папка/big файл.bin", Size: size, Stream: true}}}}
			q.Lock()
			q.Jobs = []Job{j}
			q.Unlock()
			call(url, "poll", "worker", Poll{Node: reader}, new([]Job))
			q.Lock()
			q.leases[j.ID] = lease{Owner: reader.Session, Until: time.Now().Add(time.Minute), Started: time.Now()}
			q.Unlock()
			if mode == "local" {
				blobDir = dir
			}
			run, err := startRunner(url, "worker", reader, j, "")
			if err != nil {
				t.Fatal(err)
			}
			defer run.close()
			before := peerReceived.Load()
			env, closeStreams, err := run.openStreams(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var urls map[string]string
			json.Unmarshal([]byte(strings.TrimPrefix(env[0], "CLUSTER_STREAMS=")), &urls)
			at := urls["папка/big файл.bin"]
			if at == "" || env[1] != "CLUSTER_STREAM="+at {
				t.Fatal(env)
			}
			get := func(from, to int) ([]byte, int) {
				req, _ := http.NewRequest("GET", at, nil)
				req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", from, to-1))
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				b, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				return b, resp.StatusCode
			}
			// Across the borders of chunks and blocks, at the start and the end.
			for _, x := range [][2]int{{0, 100}, {9<<20 - 50, 9<<20 + 70}, {18<<20 - 3, 21 << 20}, {size - 1000, size}} {
				if b, code := get(x[0], x[1]); code != 206 || !bytes.Equal(b, plain[x[0]:x[1]]) {
					t.Fatalf("range %v: %d, %d bytes", x, code, len(b))
				}
			}
			small := run.net.in.Load()
			if mode == "local" && small != 0 || mode != "local" && (small == 0 || small > 16<<20) {
				t.Errorf("%d MiB were moved for ranges of 3", small>>20)
			}
			if got := peerReceived.Load() - before; (got > 0) != (mode == "peer") {
				t.Errorf("%d bytes came from the other device", got)
			}
			// Many readers at once fetch every block once.
			var wg sync.WaitGroup
			for range 4 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if b, _ := get(0, size); !bytes.Equal(b, plain) {
						t.Error("the whole file differs")
					}
				}()
			}
			wg.Wait()
			if in := run.net.in.Load(); in > size+2<<20 {
				t.Errorf("%d MiB were moved for a file of %d", in>>20, size>>20)
			}
			for _, bad := range []string{strings.Replace(at, "/", "/x", 3), at[:strings.LastIndex(at, "/")] + "/other"} {
				if resp, err := http.Get(bad); err == nil && resp.StatusCode == 200 {
					t.Error("opened", bad)
				}
			}
			closeStreams()
			if _, err := http.Get(at); err == nil {
				t.Error("the address outlives the run")
			}
			// The map of the file, with its keys, is only for the run.
			req, _ := http.NewRequest("GET", url+"/storage/map?job=READ&file=big", nil)
			req.Header.Set("Authorization", "Bearer worker")
			req.Header.Set("X-Orbita-Name", holder.Name)
			req.Header.Set("X-Orbita-Session", holder.Session)
			if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 403 {
				t.Error("another device got the keys", err)
			}
		})
	}
}

func TestRangeCacheIsBounded(t *testing.T) {
	old := workRoot
	workRoot = t.TempDir()
	defer func() { workRoot = old }()
	for i := range 8 {
		k := rangeKey{"f", int64(i)}
		blocks.put(k, make([]byte, rangeBlock))
		at := time.Now().Add(time.Duration(i-20) * time.Minute)
		os.Chtimes(k.path(), at, at)
	}
	pruneRanges(4) // a block takes a little more than 1 MiB with its sum
	left, _ := filepath.Glob(filepath.Join(rangeDir(), "f", "*"))
	if len(left) != 3 || !strings.HasSuffix(left[2], "7") {
		t.Fatal(left)
	}
	if b := blocks.read(rangeKey{"f", 7}, rangeBlock); b == nil {
		t.Fatal("a fresh block is gone")
	}
}

// Python reads a stream by its variable, and a retry after the source is
// gone says so.
func TestStreamInProgram(t *testing.T) {
	a := newRealAgent(t)
	text := strings.Repeat("0123456789", 300_000)
	if _, err := a.q.storeText("", "Данные/цифры.txt", []byte(text)); err != nil {
		t.Fatal(err)
	}
	a.launch(`orbita: 1
name: Поток
task:
  program:
    code: |
      import json, os, urllib.request
      url = json.loads(os.environ["CLUSTER_STREAMS"])["цифры.txt"]
      assert url == os.environ["CLUSTER_STREAM"] and "CLUSTER_FILES" not in os.environ
      r = urllib.request.Request(url, headers={"Range": "bytes=2999995-"})
      print(urllib.request.urlopen(r).read().decode())
  environment: {streams: [Данные/цифры.txt]}
  resources: {memory_mib: 256}
`)
	r := a.run(context.Background())
	if len(r) != 1 || strings.TrimSpace(r[0].Output) != "56789" {
		t.Fatalf("%+v", r)
	}
	if r[0].Use.NetInMiB <= 0 || r[0].Use.NetInMiB > 1.1 {
		t.Error("moved MiB:", r[0].Use.NetInMiB)
	}
	// An agent that cannot read ranges is not asked to.
	old := a.n
	old.Level = streamLevel - 1
	a.q.Lock()
	defer a.q.Unlock()
	if why := a.q.refusal(a.q.Jobs[0], old); why.Code != "agent" {
		t.Errorf("%+v", why)
	}
}
