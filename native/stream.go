package main

// Reading a stored file in ranges inside a run. The agent opens an address on
// the loopback that any program can read and seek over HTTP, so no FUSE is
// needed. Every range comes from the nearest place: the cache of the device,
// a copy it keeps itself, another device directly, or Main. FUSE mounts read
// through the same code.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	streamLevel = 14 // agents that read ranges and take parts back
	rangeBlock  = 1 << 20
	// maxAhead bounds reading ahead of a program that reads in order.
	maxAhead = 16
	// rangeCacheMiB bounds the blocks kept on a device; less on a small disk.
	rangeCacheMiB = 4 << 10
)

/* Main */

// rangeChunk is where a chunk of a file lies in it and how to read it.
type rangeChunk struct {
	Digest string
	Size   int64
	// Key and IV of this chunk only; without them it is read through Main.
	Key string `json:",omitempty"`
	IV  string `json:",omitempty"`
	// URL reads a whole file from its bucket for a while (s3source.go); ETag
	// is the state of the object it was listed in.
	URL  string `json:",omitempty"`
	ETag string `json:",omitempty"`
}

// serveMap tells the agent of a run how a file of its task is laid out, or,
// with chunk=N, the way to a range of one chunk on another device.
func (q *queue) serveMap(w http.ResponseWriter, r *http.Request, key string) {
	query := r.URL.Query()
	session, id := r.Header.Get("X-Orbita-Session"), query.Get("file")
	q.Lock()
	j, ok := q.find(query.Get("job"))
	ok = ok && j.State == "pending" && q.leases[j.ID].Owner == session && q.nodes[session].Key == key
	f := q.storedFile(id)
	ok = ok && f != nil && (slices.ContainsFunc(q.allAttached(j), func(a Attachment) bool { return a.File == id }) ||
		slices.ContainsFunc(j.Mounts, func(m MountSpec) bool { return j.sees(q, m, f) }) || j.Slice != nil && j.Slice.File == id)
	var chunks []rangeChunk
	if ok {
		for i, d := range f.Chunks {
			c := rangeChunk{Digest: d, Size: f.Sizes[i]}
			if b := q.Blobs[d]; b.PerChunk && b.IV != "" {
				k, _ := q.blobCipher(d)
				c.Key, c.IV = hex.EncodeToString(k), b.IV
			}
			chunks = append(chunks, c)
		}
		if f.Remote != nil {
			chunks = q.remoteChunk(f, time.Now())
		}
	}
	q.Unlock()
	if !ok {
		http.Error(w, "Файл не относится к выполняемой задаче", http.StatusForbidden)
		return
	}
	n := query.Get("chunk")
	if n == "" {
		writeReply(w, chunks, nil)
		return
	}
	var at, off, size int64
	fmt.Sscan(n, &at)
	fmt.Sscan(query.Get("off"), &off)
	fmt.Sscan(query.Get("size"), &size)
	if at < 0 || at >= int64(len(chunks)) || off < 0 || size <= 0 || size > maxAhead*rangeBlock || off+size > chunks[at].Size || chunks[at].Key == "" {
		http.Error(w, "Некорректный диапазон", http.StatusBadRequest)
		return
	}
	for _, relay := range []bool{false, true} {
		if route, ok := q.peerRouteRange(chunks[at].Digest, session, relay, off, size); ok {
			writeReply(w, route, nil)
			return
		}
	}
	http.NotFound(w, r)
}

// sees tells whether a run may read a file through a folder it mounts: the
// administrator's tasks see the administrator's files, a user's tasks also
// folders shared with the user. Called with q locked.
func (j Job) sees(q *queue, m MountSpec, f *StoredFile) bool {
	return f.live() && under(f.Name, m.Folder) && (f.Owner == j.Owner || j.Owner != "" && q.visible(*f, &j.Owner))
}

/* Agent: the cache of blocks */

type rangeKey struct {
	file string
	n    int64
}

// blockCache keeps blocks of files on the disk of the device for all runs.
// File IDs never change their contents, so a block is never out of date.
type blockCache struct {
	mu     sync.Mutex
	flight map[rangeKey]chan struct{}
	puts   int
}

var blocks = blockCache{flight: map[rangeKey]chan struct{}{}}

func rangeDir() string { return filepath.Join(workRoot, "ranges") }

func (k rangeKey) path() string { return filepath.Join(rangeDir(), k.file, fmt.Sprint(k.n)) }

func (c *blockCache) read(k rangeKey, size int64) []byte {
	b, err := os.ReadFile(k.path())
	if err != nil {
		return nil
	}
	if int64(len(b)) == size+sha256.Size {
		if sum := sha256.Sum256(b[sha256.Size:]); bytes.Equal(sum[:], b[:sha256.Size]) {
			return b[sha256.Size:]
		}
	}
	log.Printf("cache: block %d of %s is damaged and will be read again", k.n, k.file)
	os.Remove(k.path())
	return nil
}

func (c *blockCache) put(k rangeKey, b []byte) {
	dir := filepath.Dir(k.path())
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	// Without room the run goes on, only without a cache.
	if free, _ := freeDiskMiB(dir); free < 1024 {
		return
	}
	sum := sha256.Sum256(b)
	atomicWrite(k.path(), append(sum[:], b...))
	c.mu.Lock()
	c.puts++
	due := c.puts%128 == 0
	c.mu.Unlock()
	if due {
		pruneRanges(rangeCacheMiB)
	}
}

// claim takes up to n blocks from k on that nobody else is fetching. With
// none it returns what to wait for.
func (c *blockCache) claim(k rangeKey, n int, size func(int64) int64) (int, chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if w := c.flight[k]; w != nil {
		return 0, w
	}
	done := make(chan struct{})
	got := 0
	for ; got < n; got++ {
		x := rangeKey{k.file, k.n + int64(got)}
		if c.flight[x] != nil || size(x.n) <= 0 {
			break
		}
		if info, err := os.Stat(x.path()); got > 0 && err == nil && info.Size() == size(x.n)+sha256.Size {
			break
		}
		c.flight[x] = done
	}
	return got, done
}

func (c *blockCache) release(k rangeKey, n int, done chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range n {
		delete(c.flight, rangeKey{k.file, k.n + int64(i)})
	}
	close(done)
}

// pruneRanges drops the oldest blocks above the limit, and all unused for a
// week.
func pruneRanges(limitMiB int) {
	type item struct {
		path string
		at   time.Time
		size int64
	}
	var list []item
	var total int64
	filepath.WalkDir(rangeDir(), func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if i, err := d.Info(); err == nil {
				list = append(list, item{p, i.ModTime(), i.Size()})
				total += i.Size()
			}
		}
		return nil
	})
	free, _ := freeDiskMiB(workRoot)
	limit := min(int64(limitMiB), (int64(free)+total>>20)/4) << 20
	sort.Slice(list, func(i, j int) bool { return list[i].at.Before(list[j].at) })
	for _, x := range list {
		if total <= limit && time.Since(x.at) < 7*24*time.Hour {
			break
		}
		if os.Remove(x.path) == nil {
			total -= x.size
			os.Remove(filepath.Dir(x.path)) // only when it is empty
		}
	}
}

/* Agent: reading */

// moved counts what a run got over the network and sent.
type moved struct{ in, out atomic.Int64 }

// rangeFile reads a stored file at any offset.
type rangeFile struct {
	ctx  context.Context
	id   string
	size int64
	// call asks Main about the file, whole reads a range through Main.
	call  func(ctx context.Context, v url.Values) (*http.Response, error)
	whole func(ctx context.Context, off, n int64) ([]byte, error)
	// open reads the rest of the file through Main as a stream.
	open  func(ctx context.Context, off int64) (io.ReadCloser, error)
	peers bool
	until int64 // 0: unknown
	net   *moved

	mu     sync.Mutex
	chunks []rangeChunk
	mapped bool
	last   []byte // the block read last
	lastN  int64
	next   int64 // the block a reader in order asks for next
	ahead  int
	rest   time.Time // no attempts to reach other devices until then
}

func (f *rangeFile) blockSize(n int64) int64 { return min(rangeBlock, f.size-n*rangeBlock) }

func (f *rangeFile) ReadAt(p []byte, off int64) (int, error) {
	n := 0
	for n < len(p) {
		if off >= f.size {
			return n, io.EOF
		}
		b, err := f.block(off / rangeBlock)
		if err != nil {
			return n, err
		}
		k := copy(p[n:], b[off%rangeBlock:])
		n += k
		off += int64(k)
	}
	return n, nil
}

func (f *rangeFile) block(n int64) ([]byte, error) {
	f.mu.Lock()
	if f.last != nil && f.lastN == n {
		defer f.mu.Unlock()
		return f.last, nil
	}
	// A reader in order gets twice as much ahead every time, a jump starts
	// over: a look at the index of a file must not fetch megabytes.
	if n == f.next && f.ahead > 0 {
		f.ahead = min(maxAhead, f.ahead*2)
	} else if n != f.next || f.ahead == 0 {
		f.ahead = 1
	}
	ahead := f.ahead
	if f.until > 0 {
		ahead = max(1, min(ahead, int((f.until-1)/rangeBlock-n)+1))
	}
	f.mu.Unlock()
	k := rangeKey{f.id, n}
	keep := func(b []byte) []byte {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.last, f.lastN, f.next = b, n, n+1
		return b
	}
	for {
		if b := blocks.read(k, f.blockSize(n)); b != nil {
			return keep(b), nil
		}
		got, done := blocks.claim(k, ahead, f.blockSize)
		if got == 0 {
			select {
			case <-done: // another reader is fetching it
				ahead = 1
				continue
			case <-f.ctx.Done():
				return nil, f.ctx.Err()
			}
		}
		off := n * rangeBlock
		b, err := f.fetch(off, min(int64(got)*rangeBlock, f.size-off))
		if err == nil {
			for i := range got {
				from := i * rangeBlock
				blocks.put(rangeKey{f.id, n + int64(i)}, b[from:min(len(b), from+rangeBlock)])
			}
		}
		blocks.release(k, got, done)
		if err != nil {
			return nil, err
		}
		return keep(slices.Clone(b[:f.blockSize(n)])), nil
	}
}

// fetch reads a range from the nearest place, trying again for a while:
// a device may go away in the middle.
func (f *rangeFile) fetch(off, n int64) ([]byte, error) {
	var err error
	for try := range 5 {
		if try > 0 {
			select {
			case <-f.ctx.Done():
				return nil, f.ctx.Err()
			case <-time.After(time.Duration(try) * 700 * time.Millisecond):
			}
		}
		var b []byte
		if b, err = f.pieces(off, n); err == nil {
			return b, nil
		}
	}
	return nil, networkError{err}
}

func (f *rangeFile) pieces(off, n int64) ([]byte, error) {
	f.mu.Lock()
	if !f.mapped && f.call != nil {
		f.mapped = true // an older Main has no maps: everything goes through it
		if resp, err := f.call(f.ctx, url.Values{}); err == nil {
			json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&f.chunks)
			resp.Body.Close()
		}
	}
	direct := time.Now().After(f.rest)
	chunks, peers := f.chunks, f.peers && time.Now().After(f.rest)
	f.mu.Unlock()
	out := make([]byte, 0, n)
	at := int64(0)
	for i, c := range chunks {
		if n == 0 {
			break
		}
		if off >= at+c.Size {
			at += c.Size
			continue
		}
		in, size := off-at, min(n, at+c.Size-off)
		at += c.Size
		if c.URL != "" && direct {
			b, err := f.fromBucket(c, in, size)
			if err == nil {
				out = append(out, b...)
				off, n = off+size, n-size
				continue
			}
			f.avoidBucket()
		}
		if c.Key == "" {
			break // an older scheme: Main decrypts it
		}
		b := localRange(c, in, size)
		if b == nil && peers {
			if b = f.fromPeer(i, c, in, size); b == nil {
				peers = false
				f.mu.Lock()
				f.rest = time.Now().Add(peerCooldown)
				f.mu.Unlock()
			}
		}
		if b == nil {
			break
		}
		out = append(out, b...)
		off, n = off+size, n-size
	}
	if n == 0 {
		return out, nil
	}
	b, err := f.whole(f.ctx, off, n)
	if err == nil && int64(len(b)) != n {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		return nil, err
	}
	f.net.in.Add(n)
	return append(out, b...), nil
}

// avoidBucket: this device cannot read the bucket now, or the address has
// expired. Main serves for a while and is asked for a new one.
func (f *rangeFile) avoidBucket() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rest, f.mapped, f.chunks = time.Now().Add(peerCooldown), false, nil
}

var bucketHTTP = &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, ResponseHeaderTimeout: 20 * time.Second, IdleConnTimeout: time.Minute, MaxIdleConnsPerHost: 16}}

func (c rangeChunk) openBucket(ctx context.Context, off, n int64) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.URL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, off+n-1))
	req.Header.Set("If-Match", `"`+c.ETag+`"`)
	resp, err := bucketHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		err = fmt.Errorf("S3: %s", resp.Status)
	} else {
		err = rangeAnswer(resp, c.ETag, off, n)
	}
	if err != nil {
		resp.Body.Close()
		return nil, err
	}
	return resp.Body, nil
}

func (f *rangeFile) fromBucket(c rangeChunk, off, n int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(f.ctx, 2*time.Minute)
	defer cancel()
	rd, err := c.openBucket(ctx, off, n)
	if err != nil {
		return nil, err
	}
	defer rd.Close()
	b := make([]byte, n)
	if _, err := io.ReadFull(rd, b); err != nil {
		return nil, err
	}
	f.net.in.Add(n)
	return b, nil
}

// download writes the whole file and goes on where a connection broke.
func (f *rangeFile) download(w io.Writer) error {
	for pos, fails := int64(0), 0; pos < f.size; {
		f.mu.Lock()
		direct := time.Now().After(f.rest)
		if !f.mapped && direct {
			f.mapped = true
			if resp, err := f.call(f.ctx, url.Values{}); err == nil {
				json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&f.chunks)
				resp.Body.Close()
			}
		}
		chunks := f.chunks
		f.mu.Unlock()
		var rd io.ReadCloser
		var err error
		if direct = direct && len(chunks) == 1 && chunks[0].URL != ""; direct {
			rd, err = chunks[0].openBucket(f.ctx, pos, f.size-pos)
		} else {
			rd, err = f.open(f.ctx, pos)
		}
		var n int64
		if err == nil {
			to := &onlyWrites{w: w}
			n, err = io.Copy(to, io.LimitReader(rd, f.size-pos))
			rd.Close()
			if to.err != nil {
				return to.err // the disk, not the network
			}
			pos += n
			f.net.in.Add(n)
			if err == nil && pos < f.size {
				err = io.ErrUnexpectedEOF
			}
		}
		if err == nil {
			break
		}
		if direct {
			f.avoidBucket()
		}
		if fails++; n > 0 {
			fails = 1
		}
		if fails > 5 {
			return networkError{err}
		}
		select {
		case <-f.ctx.Done():
			return f.ctx.Err()
		case <-time.After(time.Duration(fails) * 500 * time.Millisecond):
		}
	}
	return nil
}

// onlyWrites remembers errors of the target apart from those of the source.
type onlyWrites struct {
	w   io.Writer
	err error
}

func (o *onlyWrites) Write(p []byte) (int, error) {
	n, err := o.w.Write(p)
	o.err = err
	return n, err
}

func (c rangeChunk) decrypt(b []byte, off int64) []byte {
	key, _ := hex.DecodeString(c.Key)
	iv, _ := hex.DecodeString(c.IV)
	ctrAt(key, iv, off).XORKeyStream(b, b)
	return b
}

// localRange reads a copy this very device keeps.
func localRange(c rangeChunk, off, n int64) []byte {
	rd, ok := openLocalBlob(c.Digest)
	if !ok {
		return nil
	}
	defer rd.Close()
	b := make([]byte, n)
	if f, ok := rd.(io.ReaderAt); !ok || !soundChunk(filepath.Join(blobDir, c.Digest), c.Digest) {
		return nil
	} else if _, err := f.ReadAt(b, off); err != nil {
		return nil
	}
	return c.decrypt(b, off)
}

func (f *rangeFile) fromPeer(i int, c rangeChunk, off, n int64) []byte {
	if f.call == nil {
		return nil
	}
	resp, err := f.call(f.ctx, url.Values{"chunk": {fmt.Sprint(i)}, "off": {fmt.Sprint(off)}, "size": {fmt.Sprint(n)}})
	if err != nil {
		return nil
	}
	var route peerRoute
	err = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&route)
	resp.Body.Close()
	if err != nil || route.Digest != c.Digest || route.Size != n || route.Off != off {
		return nil
	}
	b, err := route.receiveRange(f.ctx)
	if err != nil {
		return nil
	}
	f.net.in.Add(n)
	return c.decrypt(b, off)
}

// soundChunks remembers chunks this process has checked. A digest covers a
// whole chunk, so before a range of it is used or sent the chunk is read once
// and again when the file changed or a day has passed.
var soundChunks sync.Map // path -> soundMark

type soundMark struct {
	size, at int64
	checked  time.Time
}

func soundChunk(path, digest string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	mark := soundMark{info.Size(), info.ModTime().UnixNano(), time.Now()}
	if v, ok := soundChunks.Load(path); ok {
		if m := v.(soundMark); m.size == mark.size && m.at == mark.at && time.Since(m.checked) < 24*time.Hour {
			return true
		}
	}
	defer lockEntry("sound-" + digest)()
	if v, ok := soundChunks.Load(path); ok {
		if m := v.(soundMark); m.size == mark.size && m.at == mark.at && time.Since(m.checked) < 24*time.Hour {
			return true // checked while this one waited
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil || hex.EncodeToString(h.Sum(nil)) != digest {
		log.Printf("storage: chunk %s is damaged, ranges of it are read elsewhere", digest)
		return false
	}
	soundChunks.Store(path, mark)
	return true
}

// receiveRange takes a range into memory. The listener is proven by its
// certificate, and it has checked the chunk the range comes from.
func (r peerRoute) receiveRange(ctx context.Context) ([]byte, error) {
	c, err := r.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	b := make([]byte, r.Size)
	if _, err := io.ReadFull(peerStream{c}, b); err != nil {
		return nil, err
	}
	if r.Relay {
		relayReceived.Add(uint64(r.Size))
	} else {
		peerReceived.Add(uint64(r.Size))
	}
	return b, nil
}

/* Agent: files of a run over HTTP */

// attachedRange reads an attached file of the run in ranges.
func (r *runner) attachedRange(ctx context.Context, a Attachment) *rangeFile {
	get := func(ctx context.Context, path string, v url.Values, rng string) (*http.Response, error) {
		v.Set("job", r.j.ID)
		v.Set("file", a.File)
		req, err := http.NewRequestWithContext(ctx, "GET", r.base+path+"?"+v.Encode(), nil)
		if err != nil {
			return nil, err
		}
		if rng != "" {
			req.Header.Set("Range", rng)
		}
		req.Header.Set("Authorization", "Bearer "+r.key)
		req.Header.Set("X-Orbita-Name", r.node.Name)
		req.Header.Set("X-Orbita-Session", r.node.Session)
		resp, err := streamClient.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= 300 {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
			resp.Body.Close()
			return nil, fmt.Errorf("файл %s: %s", a.Name, strings.TrimSpace(string(msg)))
		}
		return resp, nil
	}
	return &rangeFile{ctx: ctx, id: a.File, size: a.Size, until: a.Until, peers: r.node.Peer, net: &r.net,
		call: func(ctx context.Context, v url.Values) (*http.Response, error) {
			return get(ctx, "/storage/map", v, "")
		},
		open: func(ctx context.Context, off int64) (io.ReadCloser, error) {
			resp, err := get(ctx, "/storage/attached", url.Values{}, fmt.Sprintf("bytes=%d-", off))
			if err != nil {
				return nil, err
			}
			return resp.Body, nil
		},
		whole: func(ctx context.Context, off, n int64) ([]byte, error) {
			resp, err := get(ctx, "/storage/attached", url.Values{}, fmt.Sprintf("bytes=%d-%d", off, off+n-1))
			if err != nil {
				return nil, err
			}
			defer resp.Body.Close()
			return io.ReadAll(io.LimitReader(resp.Body, n))
		}}
}

// openStreams serves the stream files of a run on the loopback until the
// returned function is called. The address holds a secret, so other programs
// of the computer cannot read along.
func (r *runner) openStreams(ctx context.Context) ([]string, func(), error) {
	files := map[string]Attachment{}
	var names []string
	for _, a := range r.j.Attach {
		if a.Stream {
			files[a.Name] = a
			names = append(names, a.Name)
		}
	}
	if len(files) == 0 {
		return nil, func() {}, nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, nil, environmentError{err}
	}
	ctx, cancel := context.WithCancel(ctx)
	token := rand.Text()
	s := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		key, name, _ := strings.Cut(strings.TrimPrefix(req.URL.Path, "/"), "/")
		a, ok := files[name]
		if subtle.ConstantTimeCompare([]byte(key), []byte(token)) != 1 || !ok {
			http.NotFound(w, req)
			return
		}
		if req.Method != "GET" && req.Method != "HEAD" {
			http.Error(w, "read only", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		f := r.attachedRange(ctx, a)
		http.ServeContent(w, req, "", time.Time{}, &sectionReader{io.NewSectionReader(f, 0, a.Size), func(err error) {
			r.sys("Чтение %s прервано: %v", a.Name, err)
		}})
	})}
	go s.Serve(ln)
	urls := map[string]string{}
	for _, n := range names {
		urls[n] = "http://" + ln.Addr().String() + "/" + token + "/" + (&url.URL{Path: n}).EscapedPath()
	}
	b, _ := json.Marshal(urls)
	r.sys("Потоковое чтение файлов: %s", strings.Join(names, ", "))
	return []string{"CLUSTER_STREAMS=" + string(b), "CLUSTER_STREAM=" + urls[names[0]]}, func() {
		cancel()
		s.Close()
	}, nil
}

// sectionReader reports the first error that is not the end.
type sectionReader struct {
	*io.SectionReader
	fail func(error)
}

func (s *sectionReader) Read(p []byte) (int, error) {
	n, err := s.SectionReader.Read(p)
	if err != nil && err != io.EOF && !errors.Is(err, context.Canceled) {
		s.fail(err)
	}
	return n, err
}
