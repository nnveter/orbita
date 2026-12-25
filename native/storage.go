package main

// Distributed storage. A file is split into chunks at line boundaries and
// each chunk is kept on several agents. Main keeps only metadata: which
// chunk lies on which device. Bytes pass through Main on upload and
// download, since agents usually sit behind NAT, but Main writes them to
// its own disk only while no device can take them; the repair loop then
// moves them to agents, restores lost copies and deletes unused chunks.
//
// Agents keep a few idle outgoing connections to /storage/tunnel. Main
// sends one command on each: PUT (framed data, the agent answers with the
// digest), GET digest offset length, DEL digest, HAS (inventory).

import (
	"bufio"
	"context"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	mainHolder      = "@main" // Main holds a chunk only until a device takes it
	defaultReplicas = 2
	minChunkMiB     = 64
	storeIdle       = 2 // idle connections an agent keeps for storage
)

var blobName = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Blob is one chunk, addressed by its SHA-256.
type Blob struct {
	Size    int64
	Holders []string `json:",omitempty"`
	Created int64
	// IV of an encrypted chunk (AES-256-CTR). PerChunk: the key is derived
	// from the storage key and this IV (chunkKey); otherwise the chunk is of
	// the older scheme, encrypted with the storage key itself.
	IV       string `json:",omitempty"`
	PerChunk bool   `json:",omitempty"`
	// Freed marks chunks of a deleted file: they go without the grace
	// period that protects chunks of uploads in progress.
	Freed bool `json:",omitempty"`
}

// StoredFile is a file in storage: its chunks in order.
type StoredFile struct {
	ID, Name, Owner string // Name is the full path, e.g. logs/2026/access.log
	Size            int64
	Chunks          []string
	Sizes           []int64
	Replicas        int
	Created         int64
	// Deleted: in the trash since; Superseded: an earlier version since.
	Deleted    int64 `json:",omitempty"`
	Superseded int64 `json:",omitempty"`
	// Encrypted chunks are unreadable for owners of devices.
	Encrypted bool `json:",omitempty"`
	// Raw: chunks do not end at line breaks (S3 multipart uploads).
	Raw bool `json:",omitempty"`
	// ETag of an object uploaded through the S3 API.
	ETag string `json:",omitempty"`
	// Modified is the time a client set (WebDAV); 0 means Created.
	Modified int64 `json:",omitempty"`
	// Remote: the contents stay in a connected bucket (s3source.go); such a
	// file has no chunks.
	Remote *RemoteObject `json:",omitempty"`

	// While a file is received: the running hash of its contents, and the
	// one the sender announced. Neither is stored.
	sum  hash.Hash
	want string
	// trial: a trial run made it (database.TrialFiles).
	trial bool
	// For a bucket that replaces nothing. exact: the file keeps its name or
	// is refused; fresh: so it is even where replacing is allowed.
	exact, fresh bool
}

func (q *queue) storedFile(id string) *StoredFile {
	if i, ok := q.catalog.files[id]; ok {
		return &q.Files[i]
	}
	return nil
}

func (q *queue) storedBy() map[string]int        { return q.catalog.stored }
func (q *queue) storageUsage(owner string) int64 { return q.catalog.usage[owner] }

/* Main: connections to agents */

func (q *queue) storePool(session string) chan net.Conn {
	if q.stores == nil {
		q.stores = map[string]chan net.Conn{}
	}
	p := q.stores[session]
	if p == nil {
		if !q.nodes[session].Storage {
			return nil // the session expired while a caller waited for the lock
		}
		p = make(chan net.Conn, 16)
		q.stores[session] = p
		if q.checking == nil {
			q.checking = map[string]bool{}
		}
		q.checking[session] = true
		go q.reconcileHolder(inventorySession{session, q.nodes[session].Name, p})
	}
	return p
}

// storageTunnel accepts an idle connection from an agent.
func (q *queue) storageTunnel(w http.ResponseWriter, r *http.Request, keyHash string) {
	session := r.Header.Get("X-Orbita-Session")
	q.Lock()
	p, online := q.nodes[session]
	var pool chan net.Conn
	if online && p.Key == keyHash && p.Name == r.Header.Get("X-Orbita-Name") {
		pool = q.storePool(session)
	}
	q.Unlock()
	if pool == nil {
		http.Error(w, "Сначала агент должен подключиться к Main", http.StatusForbidden)
		return
	}
	conn, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	conn.SetDeadline(time.Time{})
	buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: orbita-storage\r\nConnection: Upgrade\r\n\r\n")
	if buf.Flush() != nil {
		conn.Close()
		return
	}
	keepNewest(pool, conn)
}

// storeConn takes an idle connection to a device and checks it is alive.
func (q *queue) storeConn(session string, wait time.Duration) (net.Conn, error) {
	q.Lock()
	pool := q.storePool(session)
	q.Unlock()
	if pool == nil {
		return nil, net.ErrClosed
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case c := <-pool:
			c.SetDeadline(time.Now().Add(3 * time.Second))
			if _, err := io.WriteString(c, "PING\n"); err == nil {
				line, err := readLine(c)
				if err == nil && line == "PONG" {
					c.SetDeadline(time.Time{})
					return c, nil
				}
			}
			c.Close() // a stale connection, try the next one
		case <-timer.C:
			return nil, errNoAnswer
		}
	}
}

// readLine reads one line without buffering beyond it.
func readLine(r io.Reader) (string, error) {
	var b [1]byte
	var line []byte
	for len(line) < 4096 {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return "", err
		}
		if b[0] == '\n' {
			return string(line), nil
		}
		line = append(line, b[0])
	}
	return "", errors.New("слишком длинная строка ответа")
}

// writeFrame sends one data frame; an empty frame ends the data.
func writeFrame(w io.Writer, b []byte) error {
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(b)))
	if _, err := w.Write(n[:]); err != nil {
		return err
	}
	_, err := w.Write(b)
	return err
}

// holder is a device chosen to keep a chunk.
type holder struct {
	session, name, machine string
	free                   int
}

// machineOf names the physical computer of a device: the administrator's
// label, else the hardware ID the agent reports, else the device itself.
// Called with q locked.
func (q *queue) machineOf(name string) string {
	if v := q.repair.devices[name]; v.online {
		return v.machine
	}
	if m := q.lastMachine[name]; m != "" {
		return m // offline now: remember where it was
	}
	if m := q.Agents[name].Machine; m != "" {
		return "label:" + m
	}
	return "device:" + name
}

// storageHolders lists devices that may keep chunks of an owner, most free
// space first, at most one per physical computer and none on a computer of
// exclude. Called with q locked.
func (q *queue) storageHolders(owner string, needMiB int, exclude []string) []holder {
	used := map[string]bool{}
	for _, n := range exclude {
		if n != mainHolder {
			used[q.machineOf(n)] = true
		}
	}
	var out []holder
	for session, p := range q.nodes {
		if !p.Storage || q.Paused[p.Name] || q.Agents[p.Name].Drain || q.resting(p.Name) || slices.Contains(exclude, p.Name) || owner != "" && !q.Shared[p.Name] {
			continue
		}
		free := q.storageFree(session)
		if m := q.machineOf(p.Name); free >= needMiB && !used[m] {
			out = append(out, holder{session, p.Name, m, free})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].free > out[j].free || out[i].free == out[j].free && out[i].name < out[j].name
	})
	// One device per computer: the one with the most room.
	seen := map[string]bool{}
	out = slices.DeleteFunc(out, func(h holder) bool {
		if seen[h.machine] {
			return true
		}
		seen[h.machine] = true
		return false
	})
	// External buckets come after devices (s3target.go).
	return q.spreadSites(append(out, q.s3Holders(owner, needMiB, exclude, used)...), exclude)
}

func (q *queue) mainBlob(digest string) string {
	return q.file + ".blobs" + string(filepath.Separator) + digest
}

// sink receives one chunk: a device or Main's own disk.
type sink struct {
	name string
	conn net.Conn
	file *os.File
	path string
	err  error
}

func (s *sink) write(b []byte) {
	if s.err != nil {
		return
	}
	if s.conn != nil {
		s.conn.SetWriteDeadline(time.Now().Add(time.Minute))
		s.err = writeFrame(s.conn, b)
	} else {
		_, s.err = s.file.Write(b)
	}
}

// finish ends the chunk and checks the digest the device computed.
func (s *sink) finish(digest string, size int64) {
	defer func() {
		if s.conn != nil {
			s.conn.Close()
		}
	}()
	if s.err != nil {
		if s.file != nil {
			s.file.Close()
			os.Remove(s.file.Name())
		}
		return
	}
	if s.conn != nil {
		if s.err = writeFrame(s.conn, nil); s.err != nil {
			return
		}
		s.conn.SetReadDeadline(time.Now().Add(2 * time.Minute))
		line, err := readLine(s.conn)
		if err != nil {
			s.err = err
			return
		}
		if line != fmt.Sprintf("OK %s %d", digest, size) {
			s.err = errors.New(line)
			if strings.HasPrefix(line, "OK ") {
				s.err = fmt.Errorf("%w: %s", errSource, line) // written well, read wrong
			}
		}
		return
	}
	name := s.file.Name()
	if s.err = s.file.Close(); s.err == nil {
		s.err = os.Rename(name, s.path)
	}
	if s.err != nil {
		os.Remove(name)
	}
}

// openSinks prepares copies of one chunk: devices with room, or Main.
func (q *queue) openSinks(owner string, replicas, needMiB int) []*sink {
	q.Lock()
	hs := q.storageHolders(owner, needMiB, nil)
	q.Unlock()
	var out []*sink
	for _, h := range hs {
		if len(out) == replicas {
			break
		}
		if h.session == "" {
			continue // a bucket gets its copy from the repair pass
		}
		c, err := q.storeConn(h.session, 5*time.Second)
		if err != nil {
			continue
		}
		c.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := io.WriteString(c, "PUT\n"); err != nil {
			c.Close()
			continue
		}
		out = append(out, &sink{name: h.name, conn: c})
	}
	if len(out) == 0 {
		// Nowhere to keep it yet: Main holds it until a device appears.
		os.MkdirAll(q.file+".blobs", 0o700)
		f, err := os.CreateTemp(q.file+".blobs", ".part-*")
		if err == nil {
			out = append(out, &sink{name: mainHolder, file: f})
		}
	}
	return out
}

// chunkSize chooses chunks so that a file never has more parts than a
// distributed task may have.
func chunkSize(total int64, requested int) int64 {
	if requested == 0 {
		requested = int(defaultChunkMiB.Load()) // set in the settings; 0 chooses by size
	}
	size := int64(max(minChunkMiB, requested)) << 20
	if requested > 0 {
		size = int64(requested) << 20
	}
	if total > 0 {
		most := int64(limits().FileParts) - 11 // parts end at line breaks, so a few less
		need := (total + most - 1) / most
		size = max(size, (need+1<<20-1)>>20<<20)
	} else if requested == 0 {
		size = 256 << 20
	}
	return size
}

// upload reads a file and stores it chunk by chunk. A chunk ends at the
// first line break after the chunk size, so no line is split between parts.
func (q *queue) upload(ctx context.Context, body io.Reader, f StoredFile, chunk int64, limit int64) (StoredFile, error) {
	q.Lock()
	_, bucket := q.bucketAt(f.Owner, f.Name)
	q.Unlock()
	if bucket {
		return q.bucketUpload(ctx, body, f, -1)
	}
	return q.uploadWith(ctx, body, f, chunk, limit, nil)
}

// uploadWith also reports every stored chunk to progress (resumable
// sessions) and, when progress is set, leaves committing the file to the
// caller.
func (q *queue) uploadWith(ctx context.Context, body io.Reader, f StoredFile, chunk int64, limit int64, progress func(StoredFile) error) (StoredFile, error) {
	buf := make([]byte, 1<<20)
	// The sinks are done with sealed when write returns.
	var pending, sealed []byte
	eof := false
	q.Lock()
	if q.uploading == nil {
		q.uploading = map[string]int{}
	}
	// Every chunk is encrypted with a key of its own (storecrypt.go).
	key := q.storageKey()
	f.Encrypted = true
	q.Unlock()
	var mine []string
	defer func() {
		q.Lock()
		for _, d := range mine {
			if q.uploading[d]--; q.uploading[d] <= 0 {
				delete(q.uploading, d)
				q.markChunkLocked(d)
			}
		}
		q.Unlock()
	}()
	for !eof || len(pending) > 0 {
		if ctx.Err() != nil {
			return f, ctx.Err()
		}
		sinks := q.openSinks(f.Owner, f.Replicas, int(chunk>>20)+1)
		if len(sinks) == 0 {
			return f, errors.New("нет места для хранения: ни одно устройство не может принять данные, а диск Main недоступен для записи")
		}
		h := sha256.New()
		var size int64
		var iv []byte
		var enc cipher.Stream
		iv = make([]byte, 16)
		rand.Read(iv)
		enc = ctrAt(chunkKey(key, iv), iv, 0)
		put := func(b []byte) {
			if enc != nil {
				if sealed == nil {
					sealed = make([]byte, len(buf))
				}
				c := sealed[:len(b)]
				enc.XORKeyStream(c, b)
				b = c
			}
			h.Write(b)
			size += int64(len(b))
			for _, s := range sinks {
				s.write(b)
			}
		}
		done := false
		for !done {
			if len(pending) == 0 {
				if eof {
					break
				}
				n, err := body.Read(buf)
				pending = buf[:n]
				if err == io.EOF {
					eof = true
				} else if err != nil {
					for _, s := range sinks {
						s.err = err
						s.finish("", 0)
					}
					return f, fmt.Errorf("загрузка прервана: %w", err)
				}
				if f.Size+size+int64(len(pending)) > limit {
					for _, s := range sinks {
						s.err = errors.New("limit")
						s.finish("", 0)
					}
					return f, bad("Превышен лимит хранилища учётной записи")
				}
				continue
			}
			take := len(pending)
			if size+int64(take) >= chunk {
				// Past the chunk size: end after the next line break.
				from := max(0, int(chunk-size)-1)
				if i := indexByteFrom(pending, '\n', from); i >= 0 {
					take, done = i+1, true
				} else if size+int64(take) >= chunk+16<<20 {
					done = true // a line longer than 16 MiB is split
				}
			}
			put(pending[:take])
			if f.sum != nil {
				f.sum.Write(pending[:take])
			}
			pending = pending[take:]
		}
		if size == 0 {
			for _, s := range sinks {
				s.err = errors.New("empty")
				s.finish("", 0)
			}
			break
		}
		digest := hex.EncodeToString(h.Sum(nil))
		var holders []string
		var wg sync.WaitGroup
		for _, s := range sinks {
			if s.file != nil {
				s.path = q.mainBlob(digest)
			}
			wg.Add(1)
			go func() { defer wg.Done(); s.finish(digest, size) }()
		}
		wg.Wait()
		var why error
		for _, s := range sinks {
			if s.err == nil {
				holders = append(holders, s.name)
			} else {
				log.Printf("storage: a copy on %s failed: %v", s.name, s.err)
				why = s.err
			}
		}
		if len(holders) == 0 {
			return f, fmt.Errorf("ни одно устройство не сохранило данные: %w", why)
		}
		q.Lock()
		q.uploading[digest]++
		mine = append(mine, digest)
		db := q.database
		b := db.Blobs[digest]
		b.Holders = slices.Clone(b.Holders)
		if b.Created == 0 {
			b = Blob{Size: size, Created: time.Now().Unix()}
		}
		if iv != nil {
			b.IV, b.PerChunk = hex.EncodeToString(iv), true
		}
		for _, n := range holders {
			if !slices.Contains(b.Holders, n) {
				b.Holders = append(b.Holders, n)
			}
		}
		b.Freed = false // in use again
		db.stageBlob(digest, &b)
		err := q.commit(db, true)
		q.Unlock()
		if err != nil {
			return f, err
		}
		f.Chunks = append(f.Chunks, digest)
		f.Sizes = append(f.Sizes, size)
		f.Size += size
		q.mainBytes.Add(uint64(size))
		if n := limits().FileParts; len(f.Chunks) > n {
			return f, bad(fmt.Sprintf("Файл делится больше чем на %d частей; увеличьте размер части", n))
		}
		if progress != nil {
			if err := progress(f); err != nil {
				return f, err
			}
		}
	}
	if f.want != "" && hex.EncodeToString(f.sum.Sum(nil)) != f.want {
		return f, errSyncChanged // the file changed while it was sent
	}
	f.sum, f.want = nil, ""
	if progress != nil {
		return f, nil
	}
	q.Lock()
	defer q.Unlock()
	db := q.database
	q.commitFile(&db, f)
	return f, q.save(db)
}

func indexByteFrom(b []byte, c byte, from int) int {
	if from >= len(b) {
		return -1
	}
	for i := from; i < len(b); i++ {
		if b[i] == c {
			return i
		}
	}
	return -1
}

// openBlob reads a chunk from Main or from a device that keeps it, trying
// each in turn; prefer avoids the device that asks for it.
func (q *queue) openBlob(digest, avoid string, offset, length int64) (io.ReadCloser, int64, error) {
	rd, n, err := q.findBlob(digest, avoid, offset, length)
	if err != nil {
		return nil, 0, err
	}
	return struct {
		io.Reader
		io.Closer
	}{&throughMain{rd, &q.mainBytes}, rd}, n, nil
}

// throughMain counts data Main passes itself.
type throughMain struct {
	r io.Reader
	n *atomic.Uint64
}

func (t *throughMain) Read(b []byte) (int, error) {
	n, err := t.r.Read(b)
	t.n.Add(uint64(n))
	return n, err
}

func (q *queue) findBlob(digest, avoid string, offset, length int64) (io.ReadCloser, int64, error) {
	q.Lock()
	b, ok := q.Blobs[digest]
	var sessions, buckets []string
	local := false
	for _, h := range b.Holders {
		if h == mainHolder {
			local = true
			continue
		}
		if strings.HasPrefix(h, s3HolderPrefix) {
			if h != avoid {
				buckets = append(buckets, h)
			}
			continue
		}
		for session, p := range q.nodes {
			if p.Name == h && p.Storage && h != avoid {
				sessions = append(sessions, session)
			}
		}
	}
	q.Unlock()
	if !ok {
		return nil, 0, errors.New("кусок файла не найден")
	}
	if length <= 0 || offset+length > b.Size {
		length = b.Size - offset
	}
	if local {
		if f, err := os.Open(q.mainBlob(digest)); err == nil {
			f.Seek(offset, io.SeekStart)
			return struct {
				io.Reader
				io.Closer
			}{io.LimitReader(f, length), f}, length, nil
		}
	}
	for _, s := range sessions {
		c, err := q.storeConn(s, 5*time.Second)
		if err != nil {
			continue
		}
		c.SetDeadline(time.Now().Add(10 * time.Second))
		fmt.Fprintf(c, "GET %s %d %d\n", digest, offset, length)
		line, err := readLine(c)
		if err != nil || line != fmt.Sprintf("OK %d", length) {
			c.Close()
			continue
		}
		c.SetDeadline(time.Time{})
		return struct {
			io.Reader
			io.Closer
		}{io.LimitReader(c, length), c}, length, nil
	}
	for _, name := range buckets {
		if rd, err := q.openFromS3(name, digest, offset, length); err == nil {
			return struct {
				io.Reader
				io.Closer
			}{io.LimitReader(rd, length), rd}, length, nil
		}
	}
	return nil, 0, errors.New("данные недоступны: устройства с копиями этого куска не в сети")
}

// errNoAnswer: the device is listed as connected, but does not react.
var errNoAnswer = errors.New("устройство хранения не отвечает")

// errSource: the chunk itself cannot be read, another device would not help.
var errSource = errors.New("копия не прочитана")

const refusedFor = time.Minute

var errNoPlace = errors.New("нет устройства для новой копии")

// copyBlob makes one more copy of a chunk on another device.
func (q *queue) copyBlob(digest string, owner string) error {
	q.Lock()
	b := q.Blobs[digest]
	hs := q.storageHolders(owner, int(b.Size>>20)+1, q.occupying(b.Holders))
	// Devices that failed a moment ago go last: one of them, often the
	// emptiest, must not keep every chunk from the others.
	now := time.Now()
	slices.SortStableFunc(hs, func(a, b holder) int {
		x, y := now.Before(q.repair.refused[a.name]), now.Before(q.repair.refused[b.name])
		switch {
		case x == y:
			return 0
		case x:
			return 1
		}
		return -1
	})
	q.Unlock()
	if len(hs) == 0 {
		return errNoPlace
	}
	// A device that died a moment ago still looks connected and may well be
	// the emptiest one: go on to the next instead of waiting for a retry.
	var err error
	for _, h := range hs[:min(3, len(hs))] {
		if h.session == "" {
			err = q.copyToS3(h.name, digest)
		} else {
			err = q.copyTo(digest, h)
		}
		if err == nil || errors.Is(err, errSource) {
			return err
		}
		q.Lock()
		if q.repair.refused == nil {
			q.repair.refused = map[string]time.Time{}
		}
		q.repair.refused[h.name] = time.Now().Add(refusedFor)
		q.Unlock()
		err = fmt.Errorf("%s: %w", h.name, err)
	}
	return err
}

// occupying leaves the holders whose computers a new copy must avoid. One that
// is gone for good must not close its computer to an agent connected there
// anew. Called with q locked.
func (q *queue) occupying(holders []string) []string {
	r := &q.repair
	now := time.Now()
	return slices.DeleteFunc(slices.Clone(holders), func(h string) bool {
		v := r.devices[h]
		return h != mainHolder && !v.online && (v.drain || !v.rest && !now.Before(r.grace[h]))
	})
}

func (q *queue) copyTo(digest string, dest holder) error {
	if ok, err := q.peerCopy(digest, dest); ok {
		return q.addHolder(digest, dest.name)
	} else if err != nil {
		return err
	}
	src, size, err := q.openBlob(digest, "", 0, 0)
	if err != nil {
		return fmt.Errorf("%w: %w", errSource, err)
	}
	defer src.Close()
	c, err := q.storeConn(dest.session, 5*time.Second)
	if err != nil {
		return err
	}
	s := &sink{name: dest.name, conn: c}
	io.WriteString(c, "PUT\n")
	buf := make([]byte, 1<<20)
	reader := q.limitRepair(src)
	for {
		n, err := reader.Read(buf)
		if n > 0 {
			s.write(buf[:n])
			if s.err != nil {
				break
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			s.err = fmt.Errorf("%w: %w", errSource, err)
			break
		}
	}
	s.finish(digest, size)
	if s.err != nil {
		return s.err
	}
	return q.addHolder(digest, s.name)
}

func (q *queue) addHolder(digest, name string) error {
	q.Lock()
	defer q.Unlock()
	return q.applyInventoryLocked(name, []string{digest}, nil)
}
func (q *queue) dropHolder(digest, name string) {
	q.Lock()
	defer q.Unlock()
	if err := q.applyInventoryLocked(name, nil, []string{digest}); err != nil {
		log.Printf("storage: removing copy from metadata: %v", err)
		q.markChunkLocked(digest)
	}
}

// deleteOn removes a chunk from a device.
func (q *queue) deleteOn(name, digest string) error {
	if !q.leading() {
		// Another Main may already count on this copy.
		return errors.New("этот Main больше не управляет кластером")
	}
	if strings.HasPrefix(name, s3HolderPrefix) {
		return q.deleteFromS3(name, digest)
	}
	if name == mainHolder {
		os.Remove(sealSidecar(q.mainBlob(digest)))
		err := os.Remove(q.mainBlob(digest))
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		return err
	}
	session := ""
	q.Lock()
	for s, p := range q.nodes {
		if p.Name == name && p.Storage {
			session = s
		}
	}
	q.Unlock()
	if session == "" {
		return errors.New("не в сети")
	}
	c, err := q.storeConn(session, 5*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "DEL %s\n", digest)
	if line, err := readLine(c); err != nil || line != "OK" {
		return fmt.Errorf("удаление: %s %v", line, err)
	}
	return nil
}

// Everything outside the file catalogue, including live task artifacts.
func (q *queue) otherReferences() map[string]blobNeed {
	out := map[string]blobNeed{}
	q.moduleRefs(out)
	for _, s := range q.Uploads {
		for _, c := range s.Chunks {
			n := out[c]
			n.replicas = max(n.replicas, s.Replicas)
			if s.Owner != "" {
				n.owner = s.Owner
			}
			out[c] = n
		}
	}
	for _, u := range q.S3Uploads {
		for _, p := range u.Parts {
			for _, c := range p.Chunks {
				n := out[c]
				n.replicas = max(n.replicas, 1)
				if u.Owner != "" {
					n.owner = u.Owner
				}
				out[c] = n
			}
		}
	}
	return out
}

type blobNeed struct {
	replicas int
	owner    string
}

/* Main: HTTP API for files */

// serveBlob streams the chunk of a task part to the agent running it.
func (q *queue) serveBlob(w http.ResponseWriter, r *http.Request, p Poll, key string) {
	id := r.URL.Query().Get("id")
	digest := ""
	if n := q.nodes[p.Session]; n.Key == key && n.Name == p.Name {
		if j, ok := q.find(id); ok && j.Blob != "" && q.leases[id].Owner == p.Session {
			digest = j.Blob
		}
	}
	plain := digest != "" && q.relayPlain(digest)
	q.Unlock()
	if digest == "" {
		http.Error(w, "Нет активного задания", http.StatusForbidden)
		return
	}
	if mode := r.URL.Query().Get("peer"); !plain && (mode == "direct" || mode == "relay") {
		for _, relay := range []bool{false, true} {
			if !relay && mode == "relay" {
				continue
			}
			if route, ok := q.peerRoute(digest, p.Session, relay); ok {
				w.Header().Set("Content-Type", peerContentType)
				w.Header().Set("Cache-Control", "no-store")
				json.NewEncoder(w).Encode(route)
				return
			}
		}
	}
	rd, size, err := q.openBlob(digest, p.Name, 0, 0)
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	if plain {
		// The task has no key for a chunk of the older scheme: Main decrypts.
		rd = q.decryptor(digest, rd, 0)
	}
	defer rd.Close()
	http.NewResponseController(w).SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	io.Copy(w, rd)
}

/* Agent: keeping chunks */

// storer keeps chunks in a folder and answers Main over idle connections.
type storer struct {
	peer      atomic.Pointer[peerListener]
	peerOn    atomic.Bool
	mesh      atomic.Pointer[meshWorker]
	base, key string
	node      Node
	dir       string
	client    *http.Client
	idle      atomic.Int32
	ctx       context.Context
	cancel    context.CancelFunc
}

// blobDir is where this agent keeps chunks; tasks read local chunks from it.
var blobDir string

func startStorage(base, key string, node Node, dir string) *storer {
	return startStorageWithPeer(base, key, node, dir, nil)
}

func startStorageWithPeer(base, key string, node Node, dir string, peer *peerListener) *storer {
	os.MkdirAll(dir, 0o700)
	s := &storer{base: base, key: key, node: node, dir: dir}
	s.peer.Store(peer)
	s.peerOn.Store(node.Peer)
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.client = &http.Client{Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment, TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{},
		DialContext: (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	}}
	// Inputs a killed run left behind. Another agent may share the folder.
	if parts, _ := filepath.Glob(filepath.Join(workDir("tmp"), ".put-peer-*")); len(parts) > 0 {
		for _, p := range parts {
			if i, err := os.Stat(p); err == nil && time.Since(i.ModTime()) > time.Hour {
				os.Remove(p)
			}
		}
	}
	// Unfinished writes of an earlier run.
	if parts, _ := filepath.Glob(filepath.Join(dir, ".put-*")); len(parts) > 0 {
		for _, p := range parts {
			os.Remove(p)
		}
	}
	go s.keep()
	return s
}

func (s *storer) stop() {
	s.cancel()
	if p := s.peer.Load(); p != nil {
		p.Close()
	}
}

func (s *storer) keep() {
	for s.ctx.Err() == nil {
		if s.idle.Load() < storeIdle {
			s.idle.Add(1)
			go s.tunnel()
			continue
		}
		select {
		case <-s.ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (s *storer) tunnel() {
	req, err := http.NewRequestWithContext(s.ctx, "GET", s.base+"/storage/tunnel", nil)
	if err != nil {
		s.idle.Add(-1)
		return
	}
	req.Header.Set("Authorization", "Bearer "+s.key)
	req.Header.Set("X-Orbita-Name", s.node.Name)
	req.Header.Set("X-Orbita-Session", s.node.Session)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "orbita-storage")
	resp, err := s.client.Do(req)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		if resp != nil {
			resp.Body.Close()
		}
		select {
		case <-s.ctx.Done():
		case <-time.After(3 * time.Second):
		}
		s.idle.Add(-1)
		return
	}
	rwc, ok := resp.Body.(io.ReadWriteCloser)
	if !ok {
		resp.Body.Close()
		s.idle.Add(-1)
		return
	}
	defer rwc.Close()
	// Recycle idle connections before proxies on the way drop them.
	timer := time.AfterFunc(50*time.Second, func() { rwc.Close() })
	br := bufio.NewReaderSize(rwc, 64<<10)
	first, opened := true, time.Now()
	for {
		line, err := br.ReadString('\n')
		if first && err != nil && time.Since(opened) < 5*time.Second {
			time.Sleep(3 * time.Second) // Main hung up at once: do not hammer it
		}
		if first {
			first = false
			if !timer.Stop() {
				s.idle.Add(-1)
				return
			}
			s.idle.Add(-1) // busy now; keep() opens a replacement
		} else {
			timer.Stop()
		}
		if err != nil {
			return
		}
		if !s.serve(strings.TrimSpace(line), br, rwc) {
			return
		}
		timer.Reset(50 * time.Second)
	}
}

// serve handles one command; it returns false when the connection ends.
func (s *storer) serve(line string, r *bufio.Reader, w io.Writer) bool {
	f := strings.Fields(line)
	if len(f) == 0 {
		return false
	}
	switch f[0] {
	case "MESH":
		s.meshOver(r, w)
	case "PEER":
		return s.peerCommand(strings.TrimPrefix(line, "PEER "), w)
	case "PING":
		io.WriteString(w, "PONG\n")
		return true
	case "PUT":
		digest, size, err := s.put(r)
		if err != nil {
			fmt.Fprintf(w, "ERR %s\n", oneLine(err.Error()))
		} else {
			fmt.Fprintf(w, "OK %s %d\n", digest, size)
		}
	case "GET":
		if len(f) != 4 || !blobName.MatchString(f[1]) {
			io.WriteString(w, "ERR bad request\n")
			return false
		}
		off, _ := strconv.ParseInt(f[2], 10, 64)
		n, _ := strconv.ParseInt(f[3], 10, 64)
		file, err := os.Open(filepath.Join(s.dir, f[1]))
		if err != nil {
			io.WriteString(w, "ERR missing\n")
			return false
		}
		defer file.Close()
		info, _ := file.Stat()
		if (off > 0 || n < info.Size()) && !soundChunk(file.Name(), f[1]) {
			io.WriteString(w, "ERR damaged\n") // Main asks another holder
			return false
		}
		if off < 0 || n < 0 || off+n > info.Size() {
			io.WriteString(w, "ERR range\n")
			return false
		}
		file.Seek(off, io.SeekStart)
		fmt.Fprintf(w, "OK %d\n", n)
		io.Copy(w, io.LimitReader(file, n))
	case "VERIFY":
		if len(f) == 2 && blobName.MatchString(f[1]) {
			fmt.Fprintf(w, "%s\n", s.verify(f[1]))
		} else {
			io.WriteString(w, "BAD\n")
		}
	case "DEL":
		if len(f) == 2 && blobName.MatchString(f[1]) {
			// A file in use stays on Windows: Main must ask again.
			if err := os.Remove(filepath.Join(s.dir, f[1])); err != nil && !errors.Is(err, os.ErrNotExist) {
				fmt.Fprintf(w, "ERR %s\n", oneLine(err.Error()))
				return false
			}
		}
		io.WriteString(w, "OK\n")
	case "HAS":
		// On an I/O error close the tunnel without a complete inventory.
		_ = s.sendInventory(w, len(f) == 2 && f[1] == "STREAM")
	}
	return false
}

func oneLine(s string) string { return strings.NewReplacer("\n", " ", "\r", " ").Replace(s) }

// put receives framed data, keeping it under its digest.
func (s *storer) put(r io.Reader) (string, int64, error) {
	if free, _ := freeDiskMiB(s.dir); free < 1024 {
		return "", 0, errors.New("на диске устройства меньше 1 ГиБ")
	}
	tmp, err := os.CreateTemp(s.dir, ".put-*")
	if err != nil {
		return "", 0, err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	size, err := readFrames(r, io.MultiWriter(tmp, h))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", 0, err
	}
	digest := hex.EncodeToString(h.Sum(nil))
	if err := os.Rename(tmp.Name(), filepath.Join(s.dir, digest)); err != nil {
		return "", 0, err
	}
	return digest, size, nil
}

func readFrames(r io.Reader, w io.Writer) (int64, error) {
	var total int64
	var n [4]byte
	buf := make([]byte, 1<<20)
	for {
		if _, err := io.ReadFull(r, n[:]); err != nil {
			return total, err
		}
		size := int(binary.BigEndian.Uint32(n[:]))
		if size == 0 {
			return total, nil
		}
		if size > len(buf) {
			buf = make([]byte, size)
		}
		if _, err := io.ReadFull(r, buf[:size]); err != nil {
			return total, err
		}
		if _, err := w.Write(buf[:size]); err != nil {
			return total, err
		}
		total += int64(size)
	}
}

// openLocalBlob opens a chunk kept by this agent, if any.
func openLocalBlob(digest string) (io.ReadCloser, bool) {
	if blobDir == "" || !blobName.MatchString(digest) {
		return nil, false
	}
	f, err := os.Open(filepath.Join(blobDir, digest))
	if err != nil {
		return nil, false
	}
	return f, true
}

/* Code, archives and build results kept in storage */

// keepModule buffers code or an archive on Main until a device takes it.
// It is safe with or without the lock: it only writes Main's buffer; the
// repair pass registers the chunk and moves it to devices.
func (q *queue) keepModule(data []byte) error {
	d := digest(data)
	if _, ok := q.pendingSeal.Load(d); ok {
		return nil
	}
	// Encrypted with a key of its own, like every chunk (storeseal.go).
	name, ct, iv := q.sealBytes(data)
	os.MkdirAll(q.file+".blobs", 0o700)
	meta, _ := json.Marshal(sealMeta{Of: d, IV: hex.EncodeToString(iv)})
	if err := atomicWrite(sealSidecar(q.mainBlob(name)), meta); err != nil {
		return err
	}
	if err := atomicWrite(q.mainBlob(name), ct); err != nil {
		return err
	}
	q.pendingSeal.Store(d, sealMeta{Of: name, IV: hex.EncodeToString(iv)})
	q.bufferDirty.Store(true)
	q.kickStorage()
	return nil
}

// hasModule reports whether code is kept anywhere. Called with q locked.
func (q *queue) hasModule(d string) bool {
	if name, _, _ := q.sealedChunk(d); name != "" {
		return true
	}
	_, ok := q.Blobs[d]
	return ok || fileExists(q.mainBlob(d)) || fileExists(q.module(d))
}

// openModule reads code from a device, from Main's buffer or from a file of
// an earlier version.
func (q *queue) openModule(d string) (io.ReadCloser, int64, error) {
	q.Lock()
	name, key, iv := q.sealedChunk(d)
	q.Unlock()
	if name != "" {
		rd, size, err := q.openBlob(name, "", 0, 0)
		if err == nil {
			return &cryptReader{rd, ctrAt(key, iv, 0)}, size, nil
		}
		if f, e := os.Open(q.mainBlob(name)); e == nil {
			info, _ := f.Stat()
			return &cryptReader{f, ctrAt(key, iv, 0)}, info.Size(), nil
		}
		return nil, 0, err
	}
	rd, size, err := q.openBlob(d, "", 0, 0)
	if err == nil {
		return rd, size, nil
	}
	for _, path := range []string{q.mainBlob(d), q.module(d)} {
		if f, e := os.Open(path); e == nil {
			info, _ := f.Stat()
			return f, info.Size(), nil
		}
	}
	return nil, 0, err
}

// putBlob streams one chunk, such as a build result, to devices.
func (q *queue) putBlob(r io.Reader, owner string, limit int64) (string, int64, error) {
	q.Lock()
	copies := q.defaultCopies()
	q.Unlock()
	sinks := q.openSinks(owner, copies, int(min(limit, 512<<20)>>20))
	if len(sinks) == 0 {
		return "", 0, errors.New("нет места для хранения")
	}
	// The plain digest names the result; the chunk is encrypted with a
	// key of its own and named by its ciphertext.
	plain, h := sha256.New(), sha256.New()
	iv := make([]byte, 16)
	rand.Read(iv)
	enc := ctrAt(chunkKey(q.chunkMaster, iv), iv, 0)
	var size int64
	buf := make([]byte, 1<<20)
	var rerr error
	for {
		n, err := r.Read(buf)
		if n > 0 {
			plain.Write(buf[:n])
			c := make([]byte, n)
			enc.XORKeyStream(c, buf[:n])
			h.Write(c)
			size += int64(n)
			for _, s := range sinks {
				s.write(c)
			}
		}
		if size > limit {
			rerr = errors.New("превышен размер")
		} else if err == io.EOF {
			break
		} else if err != nil {
			rerr = err
		}
		if rerr != nil {
			for _, s := range sinks {
				s.err = rerr
				s.finish("", 0)
			}
			return "", size, rerr
		}
	}
	d := hex.EncodeToString(h.Sum(nil))
	var holders []string
	var why error
	for _, s := range sinks {
		if s.file != nil {
			s.path = q.mainBlob(d)
		}
		s.finish(d, size)
		if s.err == nil {
			holders = append(holders, s.name)
		} else {
			why = s.err
		}
	}
	if len(holders) == 0 {
		return "", size, fmt.Errorf("ни одно устройство не сохранило данные: %w", why)
	}
	q.Lock()
	defer q.Unlock()
	db := q.database
	b := db.Blobs[d]
	b.Holders = slices.Clone(b.Holders)
	if b.Created == 0 {
		b = Blob{Size: size, Created: time.Now().Unix()}
	}
	for _, n := range holders {
		if !slices.Contains(b.Holders, n) {
			b.Holders = append(b.Holders, n)
		}
	}
	b.Freed = false
	b.IV, b.PerChunk = hex.EncodeToString(iv), true
	db.stageBlob(d, &b)
	pd := hex.EncodeToString(plain.Sum(nil))
	db.Sealed = maps.Clone(q.Sealed)
	if db.Sealed == nil {
		db.Sealed = map[string]string{}
	}
	db.Sealed[pd] = d
	return pd, size, q.save(db)
}

var legacyModule = regexp.MustCompile(`\.([0-9a-f]{64})\.wasm$`)

// adoptBuffered registers chunks in Main's buffer, including code files of
// earlier versions, so the repair pass can move them to devices.
// Called with q locked.
func (q *queue) adoptBuffered() {
	dir := q.file + ".blobs"
	os.MkdirAll(dir, 0o700)
	base := filepath.Base(q.file)
	if entries, err := os.ReadDir(filepath.Dir(q.file)); err == nil {
		for _, e := range entries {
			if m := legacyModule.FindStringSubmatch(e.Name()); m != nil && strings.HasPrefix(e.Name(), base+".") {
				os.Rename(filepath.Join(filepath.Dir(q.file), e.Name()), q.mainBlob(m[1]))
			}
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var db *database
	for _, e := range entries {
		d := e.Name()
		if !blobName.MatchString(d) {
			continue
		}
		b, ok := q.Blobs[d]
		if ok && slices.Contains(b.Holders, mainHolder) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if db == nil {
			c := q.database
			db = &c
		}
		if !ok {
			b = Blob{Size: info.Size(), Created: info.ModTime().Unix()}
		}
		b.Holders = append(slices.Clone(b.Holders), mainHolder)
		q.adoptSealed(db, d, &b)
		db.stageBlob(d, &b)
	}
	if db != nil {
		q.save(*db)
	}
}

// moduleRefs adds code and archives in use to the chunks to keep.
func (q *queue) moduleRefs(out map[string]blobNeed) {
	add := func(d, owner string) {
		if d == "" {
			return
		}
		if c := q.Sealed[d]; c != "" {
			d = c
		} else if v, ok := q.pendingSeal.Load(d); ok {
			d = v.(sealMeta).Of
		}
		n := out[d]
		n.replicas = max(n.replicas, q.defaultCopies())
		if owner != "" {
			n.owner = owner
		}
		out[d] = n
	}
	for at := range q.Jobs {
		j := &q.Jobs[at]
		add(j.Module, j.Owner)
	}
	for _, s := range q.Services {
		add(s.Module, s.Owner)
	}
	for _, d := range q.Deployments {
		add(d.Code, d.Owner)
		add(d.Artifact, d.Owner)
	}
	for _, a := range q.artifacts {
		add(a.digest, "")
	}
	q.eachModule(add)
}

type countingReader struct {
	r io.Reader
	n *atomic.Int64
}

func (c *countingReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.n.Add(int64(n))
	return n, err
}

// looksBinary tells text from binary data for the preview.
func looksBinary(b []byte) bool {
	n := min(len(b), 8192)
	for _, c := range b[:n] {
		if c == 0 {
			return true
		}
	}
	return false
}
