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
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/url"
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
	maxCopies       = 10
	storeIdle       = 2 // idle connections an agent keeps for storage
)

var blobName = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Blob is one chunk, addressed by its SHA-256.
type Blob struct {
	Size    int64
	Holders []string `json:",omitempty"`
	Created int64
	// Freed marks chunks of a deleted file: they go without the grace
	// period that protects chunks of uploads in progress.
	Freed bool `json:",omitempty"`
}

// StoredFile is a file in storage: its chunks in order.
type StoredFile struct {
	ID, Name, Owner string
	Size            int64
	Chunks          []string
	Sizes           []int64
	Replicas        int
	Created         int64
}

func (q *queue) storedFile(id string) *StoredFile {
	for i := range q.Files {
		if q.Files[i].ID == id {
			return &q.Files[i]
		}
	}
	return nil
}

// storedBy sums the bytes each device keeps, in MiB. Called with q locked.
func (q *queue) storedBy() map[string]int {
	out := map[string]int{}
	for _, b := range q.Blobs {
		for _, h := range b.Holders {
			out[h] += int((b.Size + 1<<20 - 1) >> 20)
		}
	}
	return out
}

func (q *queue) storageUsage(owner string) int64 {
	var n int64
	for _, f := range q.Files {
		if f.Owner == owner {
			n += f.Size
		}
	}
	return n
}

/* Main: connections to agents */

func (q *queue) storePool(session string) chan net.Conn {
	if q.stores == nil {
		q.stores = map[string]chan net.Conn{}
	}
	p := q.stores[session]
	if p == nil {
		p = make(chan net.Conn, 16)
		q.stores[session] = p
		go q.reconcileHolder(session)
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
	select {
	case pool <- conn:
	default:
		conn.Close()
	}
}

// storeConn takes an idle connection to a device and checks it is alive.
func (q *queue) storeConn(session string, wait time.Duration) (net.Conn, error) {
	q.Lock()
	pool := q.storePool(session)
	q.Unlock()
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
			return nil, errors.New("устройство хранения не отвечает")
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
	if m, ok := q.machines()[name]; ok {
		if q.lastMachine == nil {
			q.lastMachine = map[string]string{}
		}
		q.lastMachine[name] = m
		return m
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
		if !p.Storage || q.Paused[p.Name] || slices.Contains(exclude, p.Name) || owner != "" && !q.Shared[p.Name] {
			continue
		}
		free := min(p.DiskMiB-q.reservedDisk(session), p.FreeDiskMiB-1024)
		if m := q.machineOf(p.Name); free >= needMiB && !used[m] {
			out = append(out, holder{session, p.Name, m, free})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].free > out[j].free || out[i].free == out[j].free && out[i].name < out[j].name
	})
	// One device per computer: the one with the most room.
	seen := map[string]bool{}
	return slices.DeleteFunc(out, func(h holder) bool {
		if seen[h.machine] {
			return true
		}
		seen[h.machine] = true
		return false
	})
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
	size := int64(max(minChunkMiB, requested)) << 20
	if requested > 0 {
		size = int64(requested) << 20
	}
	if total > 0 {
		need := (total + maxParts - 12) / (maxParts - 11)
		size = max(size, (need+1<<20-1)>>20<<20)
	} else if requested == 0 {
		size = 256 << 20
	}
	return size
}

// upload reads a file and stores it chunk by chunk. A chunk ends at the
// first line break after the chunk size, so no line is split between parts.
func (q *queue) upload(ctx context.Context, body io.Reader, f StoredFile, chunk int64, limit int64) (StoredFile, error) {
	buf := make([]byte, 1<<20)
	var pending []byte
	eof := false
	q.Lock()
	if q.uploading == nil {
		q.uploading = map[string]int{}
	}
	q.Unlock()
	var mine []string
	defer func() {
		q.Lock()
		for _, d := range mine {
			if q.uploading[d]--; q.uploading[d] <= 0 {
				delete(q.uploading, d)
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
		put := func(b []byte) {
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
		for _, s := range sinks {
			if s.err == nil {
				holders = append(holders, s.name)
			} else {
				log.Printf("storage: a copy on %s failed: %v", s.name, s.err)
			}
		}
		if len(holders) == 0 {
			return f, errors.New("ни одно устройство не сохранило данные")
		}
		q.Lock()
		q.uploading[digest]++
		mine = append(mine, digest)
		db := q.database
		db.Blobs = maps.Clone(q.Blobs)
		if db.Blobs == nil {
			db.Blobs = map[string]Blob{}
		}
		b := db.Blobs[digest]
		if b.Created == 0 {
			b = Blob{Size: size, Created: time.Now().Unix()}
		}
		for _, n := range holders {
			if !slices.Contains(b.Holders, n) {
				b.Holders = append(b.Holders, n)
			}
		}
		b.Freed = false // in use again
		db.Blobs[digest] = b
		err := q.save(db)
		q.Unlock()
		if err != nil {
			return f, err
		}
		f.Chunks = append(f.Chunks, digest)
		f.Sizes = append(f.Sizes, size)
		f.Size += size
		if len(f.Chunks) > maxParts {
			return f, bad(fmt.Sprintf("Файл делится более чем на %d кусков; увеличьте размер куска", maxParts))
		}
	}
	if f.Size == 0 {
		return f, bad("Файл пуст")
	}
	q.Lock()
	defer q.Unlock()
	db := q.database
	db.Files = append(slices.Clone(q.Files), f)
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
	q.Lock()
	b, ok := q.Blobs[digest]
	var sessions []string
	local := false
	for _, h := range b.Holders {
		if h == mainHolder {
			local = true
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
	return nil, 0, errors.New("данные недоступны: устройства с копиями этого куска не в сети")
}

// copyBlob makes one more copy of a chunk on another device.
func (q *queue) copyBlob(digest string, owner string) error {
	q.Lock()
	b := q.Blobs[digest]
	hs := q.storageHolders(owner, int(b.Size>>20)+1, b.Holders)
	q.Unlock()
	if len(hs) == 0 {
		return errors.New("нет устройства для новой копии")
	}
	src, size, err := q.openBlob(digest, "", 0, 0)
	if err != nil {
		return err
	}
	defer src.Close()
	c, err := q.storeConn(hs[0].session, 5*time.Second)
	if err != nil {
		return err
	}
	s := &sink{name: hs[0].name, conn: c}
	io.WriteString(c, "PUT\n")
	buf := make([]byte, 1<<20)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			s.write(buf[:n])
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			s.err = err
			break
		}
	}
	s.finish(digest, size)
	if s.err != nil {
		return s.err
	}
	q.addHolder(digest, s.name)
	return nil
}

func (q *queue) addHolder(digest, name string) {
	q.Lock()
	defer q.Unlock()
	b, ok := q.Blobs[digest]
	if !ok || slices.Contains(b.Holders, name) {
		return
	}
	db := q.database
	db.Blobs = maps.Clone(q.Blobs)
	b.Holders = append(slices.Clone(b.Holders), name)
	db.Blobs[digest] = b
	q.save(db)
}

func (q *queue) dropHolder(digest, name string) {
	q.Lock()
	defer q.Unlock()
	b, ok := q.Blobs[digest]
	if !ok || !slices.Contains(b.Holders, name) {
		return
	}
	db := q.database
	db.Blobs = maps.Clone(q.Blobs)
	b.Holders = slices.DeleteFunc(slices.Clone(b.Holders), func(h string) bool { return h == name })
	db.Blobs[digest] = b
	q.save(db)
}

// deleteOn removes a chunk from a device.
func (q *queue) deleteOn(name, digest string) error {
	if name == mainHolder {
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

// referenced maps chunks in use to their copies wanted and whether a user
// owns them. Called with q locked.
func (q *queue) referenced() map[string]blobNeed {
	out := map[string]blobNeed{}
	for _, f := range q.Files {
		for _, c := range f.Chunks {
			n := out[c]
			n.replicas = max(n.replicas, f.Replicas)
			if f.Owner != "" {
				n.owner = f.Owner
			}
			out[c] = n
		}
	}
	q.moduleRefs(out)
	return out
}

type blobNeed struct {
	replicas int
	owner    string
}

var repairing sync.Mutex

// repairStorage keeps the wanted number of copies on devices online, moves
// chunks off Main once devices can take them and deletes unused chunks.
func (q *queue) repairStorage(now time.Time) {
	repairing.Lock() // one pass at a time; a later pass sees the newer state
	defer repairing.Unlock()
	type job struct {
		digest, owner string
		copy          bool
		drop          []string
		forget        bool
	}
	var jobs []job
	q.Lock()
	q.adoptBuffered()
	refs := q.referenced()
	online := map[string]bool{mainHolder: true}
	for _, p := range q.nodes {
		if p.Storage {
			online[p.Name] = true
		}
	}
	for d, b := range q.Blobs {
		need, used := refs[d]
		if !used {
			if q.uploading[d] == 0 && (b.Freed || now.Unix()-b.Created > 600) {
				jobs = append(jobs, job{digest: d, drop: b.Holders, forget: true})
			}
			continue
		}
		var live, onMain int
		machines := map[string]bool{}
		var twins []string // a second copy on a computer that already has one
		for _, h := range b.Holders {
			if h == mainHolder {
				onMain = 1
			} else if online[h] {
				if m := q.machineOf(h); machines[m] {
					twins = append(twins, h)
				} else {
					machines[m] = true
					live++
				}
			}
		}
		if len(twins) > 0 {
			jobs = append(jobs, job{digest: d, drop: twins})
		}
		// Main never keeps a chunk that a device keeps.
		if onMain == 1 && live > 0 {
			jobs = append(jobs, job{digest: d, drop: []string{mainHolder}})
		}
		switch {
		case live < need.replicas && live+onMain > 0:
			jobs = append(jobs, job{digest: d, owner: need.owner, copy: true})
		case live > need.replicas:
			// Fewer copies wanted, or a device came back: drop the extras.
			var extra []string
			kept := 0
			for _, h := range b.Holders {
				if h == mainHolder || !online[h] || slices.Contains(twins, h) {
					continue
				}
				if kept < need.replicas {
					kept++
				} else {
					extra = append(extra, h)
				}
			}
			jobs = append(jobs, job{digest: d, drop: extra})
		}
	}
	q.Unlock()
	copies := 0
	for _, j := range jobs {
		if j.copy {
			if copies >= 8 {
				continue // the rest on the next round
			}
			copies++
			if err := q.copyBlob(j.digest, j.owner); err != nil {
				log.Printf("storage: chunk %s…: %v", j.digest[:12], err)
			}
			continue
		}
		for _, h := range j.drop {
			if q.deleteOn(h, j.digest) == nil || !j.forget {
				q.dropHolder(j.digest, h)
			}
		}
		if j.forget {
			q.Lock()
			if _, used := q.referenced()[j.digest]; !used && !fileExists(q.mainBlob(j.digest)) {
				db := q.database
				db.Blobs = maps.Clone(q.Blobs)
				delete(db.Blobs, j.digest)
				q.save(db)
			}
			q.Unlock()
		}
	}
}

// reconcileHolder compares a device's chunks with the metadata after it
// connects: unknown chunks are deleted, missing ones are forgotten.
func (q *queue) reconcileHolder(session string) {
	time.Sleep(time.Second)
	c, err := q.storeConn(session, 15*time.Second)
	if err != nil {
		return
	}
	c.SetDeadline(time.Now().Add(30 * time.Second))
	io.WriteString(c, "HAS\n")
	br := bufio.NewReader(c)
	head, err := br.ReadString('\n')
	n, err2 := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(head), "OK "))
	if err != nil || err2 != nil || n < 0 || n > 1_000_000 {
		c.Close()
		return
	}
	has := map[string]bool{}
	for range n {
		line, err := br.ReadString('\n')
		if err != nil {
			c.Close()
			return
		}
		if f := strings.Fields(line); len(f) == 2 && blobName.MatchString(f[0]) {
			has[f[0]] = true
		}
	}
	c.Close()
	q.Lock()
	name := q.nodes[session].Name
	var unknown, gone, found []string
	for d := range has {
		b, ok := q.Blobs[d]
		switch {
		case !ok && q.uploading[d] == 0:
			unknown = append(unknown, d)
		case ok && !slices.Contains(b.Holders, name):
			found = append(found, d)
		}
	}
	for d, b := range q.Blobs {
		if slices.Contains(b.Holders, name) && !has[d] {
			gone = append(gone, d)
		}
	}
	q.Unlock()
	for _, d := range unknown {
		q.deleteOn(name, d)
	}
	for _, d := range found {
		q.addHolder(d, name)
	}
	for _, d := range gone {
		q.dropHolder(d, name)
	}
}

/* Main: HTTP API for files */

type fileView struct {
	ID, Name, Owner, OwnerName string
	Size                       int64
	Chunks, Replicas           int
	// Available is the share of chunks with a copy online; Copies is the
	// smallest number of copies online over all chunks.
	Available float64
	Copies    int
	OnMain    int
	Created   int64
}

// storageView lists files for the panel. Called with q locked.
func (q *queue) storageView(owner *string) map[string]any {
	online := map[string]bool{}
	for _, p := range q.nodes {
		if p.Storage {
			online[p.Name] = true
		}
	}
	files := []fileView{}
	for _, f := range q.Files {
		if owner != nil && f.Owner != *owner {
			continue
		}
		v := fileView{ID: f.ID, Name: f.Name, Owner: f.Owner, Size: f.Size, Chunks: len(f.Chunks), Replicas: f.Replicas, Created: f.Created, Copies: 1 << 30}
		if t := q.tenant(f.Owner); t != nil {
			v.OwnerName = t.Name
		}
		avail := 0
		for _, c := range f.Chunks {
			live := 0
			for _, h := range q.Blobs[c].Holders {
				if h == mainHolder {
					v.OnMain++
					live++
				} else if online[h] {
					live++
				}
			}
			if live > 0 {
				avail++
			}
			v.Copies = min(v.Copies, live)
		}
		if len(f.Chunks) > 0 {
			v.Available = float64(avail) / float64(len(f.Chunks))
		}
		files = append(files, v)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Created > files[j].Created })
	out := map[string]any{"Files": files}
	if owner == nil {
		stored := q.storedBy()
		files := map[string]int{}
		for _, f := range q.Files {
			on := map[string]bool{}
			for _, c := range f.Chunks {
				for _, h := range q.Blobs[c].Holders {
					on[h] = true
				}
			}
			for h := range on {
				files[h]++
			}
		}
		devices := []map[string]any{}
		for _, p := range q.nodes {
			if p.Storage {
				devices = append(devices, map[string]any{"Name": p.Name, "StoredMiB": stored[p.Name], "DiskMiB": p.DiskMiB, "Shared": q.Shared[p.Name], "Files": files[p.Name], "Machine": q.machineOf(p.Name)})
			}
		}
		sort.Slice(devices, func(i, j int) bool { return devices[i]["Name"].(string) < devices[j]["Name"].(string) })
		out["Devices"] = devices
		out["OnMainMiB"] = stored[mainHolder]
	}
	return out
}

// downloads holds short-lived links, so a browser can stream a large file.
var downloads sync.Map // token -> download

type download struct {
	file    string
	owner   *string
	expires time.Time
}

// storageAPI serves /storage/* for the administrator and users.
func (q *queue) storageAPI(w http.ResponseWriter, r *http.Request, admin string) {
	path := strings.TrimPrefix(r.URL.Path, "/storage/")
	if path == "download" && r.Method == "GET" {
		v, ok := downloads.Load(r.URL.Query().Get("token"))
		d, _ := v.(download)
		if !ok || time.Now().After(d.expires) {
			http.Error(w, "Ссылка недействительна или устарела", http.StatusNotFound)
			return
		}
		q.serveFile(w, r, d.file)
		return
	}
	q.Lock()
	who := q.who(r, admin)
	var owner *string
	if who.tenant != nil {
		id := who.tenant.ID
		owner = &id
	}
	allowed := who.admin || who.tenant != nil && !who.tenant.Suspended && who.tenant.can(accessCompute)
	q.Unlock()
	if !allowed {
		q.deny(r)
		http.Error(w, "Хранилище недоступно для этого ключа", http.StatusUnauthorized)
		return
	}
	switch path {
	case "upload":
		q.receiveUpload(w, r, owner)
	case "files":
		q.Lock()
		out := q.storageView(owner)
		q.Unlock()
		writeReply(w, out, nil)
	case "file":
		var a struct{ ID string }
		if readJSON(r, &a) != nil {
			http.Error(w, "Некорректный запрос", 400)
			return
		}
		q.Lock()
		out, err := q.fileDetail(a.ID, owner)
		q.Unlock()
		writeReply(w, out, err)
	case "preview":
		var a struct{ ID string }
		if readJSON(r, &a) != nil {
			http.Error(w, "Некорректный запрос", 400)
			return
		}
		q.Lock()
		f := q.storedFile(a.ID)
		first := ""
		if f != nil && (owner == nil || f.Owner == *owner) && len(f.Chunks) > 0 {
			first = f.Chunks[0]
		}
		q.Unlock()
		if first == "" {
			writeReply(w, nil, bad("Файл не найден"))
			return
		}
		rd, _, err := q.openBlob(first, "", 0, 64<<10)
		if err != nil {
			writeReply(w, nil, bad(err.Error()))
			return
		}
		data, _ := io.ReadAll(rd)
		rd.Close()
		writeReply(w, map[string]any{"Text": strings.ToValidUTF8(string(data), "�"), "Binary": looksBinary(data)}, nil)
	case "update":
		var a struct {
			ID, Name string
			Replicas int
		}
		if readJSON(r, &a) != nil {
			http.Error(w, "Некорректный запрос", 400)
			return
		}
		a.Name = strings.TrimSpace(a.Name)
		if a.Name == "" || len(a.Name) > 200 || strings.ContainsAny(a.Name, "\x00\n\r/\\") || a.Replicas < 1 || a.Replicas > maxCopies {
			writeReply(w, nil, bad(fmt.Sprintf("Имя до 200 символов без косой черты, копий от 1 до %d", maxCopies)))
			return
		}
		q.Lock()
		f := q.storedFile(a.ID)
		if f == nil || owner != nil && f.Owner != *owner {
			q.Unlock()
			writeReply(w, nil, bad("Файл не найден"))
			return
		}
		db := q.database
		db.Files = slices.Clone(q.Files)
		for i := range db.Files {
			if db.Files[i].ID == a.ID {
				db.Files[i].Name, db.Files[i].Replicas = a.Name, a.Replicas
			}
		}
		err := q.save(db)
		q.Unlock()
		if err == nil {
			q.record(r, "storage-update", a.ID, a.Name, fmt.Sprintf("копий %d", a.Replicas))
			q.kickStorage()
		}
		writeReply(w, true, err)
	case "delete", "link":
		var a struct{ ID string }
		if readJSON(r, &a) != nil {
			http.Error(w, "Некорректный запрос", 400)
			return
		}
		q.Lock()
		f := q.storedFile(a.ID)
		if f == nil || owner != nil && f.Owner != *owner {
			q.Unlock()
			writeReply(w, nil, bad("Файл не найден"))
			return
		}
		if path == "link" {
			q.Unlock()
			token := rand.Text() + rand.Text()
			downloads.Store(token, download{file: a.ID, owner: owner, expires: time.Now().Add(15 * time.Minute)})
			writeReply(w, map[string]string{"URL": "/storage/download?token=" + token}, nil)
			return
		}
		if slices.ContainsFunc(q.Jobs, func(j Job) bool { return j.Dataset == a.ID && j.State == "pending" }) {
			q.Unlock()
			writeReply(w, nil, bad("Файл используется выполняющейся задачей"))
			return
		}
		db := q.database
		db.Files = slices.DeleteFunc(slices.Clone(q.Files), func(x StoredFile) bool { return x.ID == a.ID })
		// Chunks no other file uses are deleted from devices at once.
		db.Blobs = maps.Clone(q.Blobs)
		for _, c := range f.Chunks {
			if b, ok := db.Blobs[c]; ok && !slices.ContainsFunc(db.Files, func(x StoredFile) bool { return slices.Contains(x.Chunks, c) }) {
				b.Freed = true
				db.Blobs[c] = b
			}
		}
		err := q.save(db)
		q.Unlock()
		if err == nil {
			q.record(r, "storage-delete", a.ID, f.Name, "")
			q.kickStorage()
		}
		writeReply(w, true, err)
	default:
		http.NotFound(w, r)
	}
}

func readJSON(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
}

func (q *queue) receiveUpload(w http.ResponseWriter, r *http.Request, owner *string) {
	if r.Method != "POST" {
		http.NotFound(w, r)
		return
	}
	query := r.URL.Query()
	name := strings.TrimSpace(query.Get("name"))
	if name == "" || len(name) > 200 || strings.ContainsAny(name, "\x00\n\r/\\") {
		writeReply(w, nil, bad("Укажите имя файла до 200 символов без косой черты"))
		return
	}
	replicas, _ := strconv.Atoi(query.Get("replicas"))
	if replicas == 0 {
		replicas = defaultReplicas
	}
	chunkMiB, _ := strconv.Atoi(query.Get("chunk"))
	if replicas < 1 || replicas > maxCopies || chunkMiB < 0 || chunkMiB > 4096 {
		writeReply(w, nil, bad(fmt.Sprintf("Копий от 1 до %d, кусок до 4096 МиБ", maxCopies)))
		return
	}
	limit := int64(1) << 62
	f := StoredFile{ID: rand.Text(), Name: name, Replicas: replicas, Created: time.Now().Unix()}
	if owner != nil {
		f.Owner = *owner
		q.Lock()
		t := q.tenant(*owner)
		if t != nil && t.StorageMiB != Unlimited {
			limit = int64(t.StorageMiB)<<20 - q.storageUsage(*owner)
		}
		q.Unlock()
		if limit <= 0 || r.ContentLength > limit {
			writeReply(w, nil, bad("Превышен лимит хранилища учётной записи"))
			return
		}
	}
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Time{})
	rc.SetWriteDeadline(time.Time{})
	out, err := q.upload(r.Context(), r.Body, f, chunkSize(r.ContentLength, chunkMiB), limit)
	if err == nil {
		q.record(r, "storage-upload", out.ID, out.Name, fmt.Sprintf("%d МиБ, кусков %d", out.Size>>20, len(out.Chunks)))
		q.kickStorage()
	}
	writeReply(w, out, err)
}

// serveFile streams a whole file chunk by chunk.
func (q *queue) serveFile(w http.ResponseWriter, r *http.Request, id string) {
	q.Lock()
	f := q.storedFile(id)
	var file StoredFile
	if f != nil {
		file = *f
	}
	q.Unlock()
	if f == nil {
		http.NotFound(w, r)
		return
	}
	http.NewResponseController(w).SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(file.Size, 10))
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s", url.PathEscape(file.Name)))
	for _, c := range file.Chunks {
		rd, _, err := q.openBlob(c, "", 0, 0)
		if err != nil {
			log.Printf("storage: download of %s stopped: %v", file.Name, err)
			return // the client sees a short body
		}
		_, err = io.Copy(w, rd)
		rd.Close()
		if err != nil {
			return
		}
	}
}

// serveBlob streams the chunk of a task part to the agent running it.
func (q *queue) serveBlob(w http.ResponseWriter, r *http.Request, p Poll, key string) {
	id := r.URL.Query().Get("id")
	digest := ""
	if n := q.nodes[p.Session]; n.Key == key && n.Name == p.Name {
		if j, ok := q.find(id); ok && j.Blob != "" && q.leases[id].Owner == p.Session {
			digest = j.Blob
		}
	}
	q.Unlock()
	if digest == "" {
		http.Error(w, "Нет активного задания", http.StatusForbidden)
		return
	}
	rd, size, err := q.openBlob(digest, p.Name, 0, 0)
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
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
	os.MkdirAll(dir, 0o700)
	s := &storer{base: base, key: key, node: node, dir: dir}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.client = &http.Client{Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment, TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{},
		DialContext: (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	}}
	// Unfinished writes of an earlier run.
	if parts, _ := filepath.Glob(filepath.Join(dir, ".put-*")); len(parts) > 0 {
		for _, p := range parts {
			os.Remove(p)
		}
	}
	go s.keep()
	return s
}

func (s *storer) stop() { s.cancel() }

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
	first := true
	for {
		line, err := br.ReadString('\n')
		if first {
			first = false
			if !timer.Stop() {
				s.idle.Add(-1)
				return
			}
			s.idle.Add(-1) // busy now; keep() opens a replacement
		}
		if err != nil {
			return
		}
		if !s.serve(strings.TrimSpace(line), br, rwc) {
			return
		}
	}
}

// serve handles one command; it returns false when the connection ends.
func (s *storer) serve(line string, r *bufio.Reader, w io.Writer) bool {
	f := strings.Fields(line)
	if len(f) == 0 {
		return false
	}
	switch f[0] {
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
		if off < 0 || n < 0 || off+n > info.Size() {
			io.WriteString(w, "ERR range\n")
			return false
		}
		file.Seek(off, io.SeekStart)
		fmt.Fprintf(w, "OK %d\n", n)
		io.Copy(w, io.LimitReader(file, n))
	case "DEL":
		if len(f) == 2 && blobName.MatchString(f[1]) {
			os.Remove(filepath.Join(s.dir, f[1]))
		}
		io.WriteString(w, "OK\n")
	case "HAS":
		entries, _ := os.ReadDir(s.dir)
		var lines []string
		for _, e := range entries {
			if info, err := e.Info(); err == nil && blobName.MatchString(e.Name()) {
				lines = append(lines, fmt.Sprintf("%s %d\n", e.Name(), info.Size()))
			}
		}
		fmt.Fprintf(w, "OK %d\n%s", len(lines), strings.Join(lines, ""))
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
	if fileExists(q.mainBlob(d)) {
		return nil
	}
	os.MkdirAll(q.file+".blobs", 0o700)
	if err := atomicWrite(q.mainBlob(d), data); err != nil {
		return err
	}
	q.kickStorage()
	return nil
}

// hasModule reports whether code is kept anywhere. Called with q locked.
func (q *queue) hasModule(d string) bool {
	_, ok := q.Blobs[d]
	return ok || fileExists(q.mainBlob(d)) || fileExists(q.module(d))
}

// openModule reads code from a device, from Main's buffer or from a file of
// an earlier version.
func (q *queue) openModule(d string) (io.ReadCloser, int64, error) {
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
	sinks := q.openSinks(owner, defaultReplicas, int(min(limit, 512<<20)>>20))
	if len(sinks) == 0 {
		return "", 0, errors.New("нет места для хранения")
	}
	h := sha256.New()
	var size int64
	buf := make([]byte, 1<<20)
	var rerr error
	for {
		n, err := r.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
			size += int64(n)
			for _, s := range sinks {
				s.write(buf[:n])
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
	for _, s := range sinks {
		if s.file != nil {
			s.path = q.mainBlob(d)
		}
		s.finish(d, size)
		if s.err == nil {
			holders = append(holders, s.name)
		}
	}
	if len(holders) == 0 {
		return "", size, errors.New("ни одно устройство не сохранило данные")
	}
	q.Lock()
	defer q.Unlock()
	db := q.database
	db.Blobs = maps.Clone(q.Blobs)
	if db.Blobs == nil {
		db.Blobs = map[string]Blob{}
	}
	b := db.Blobs[d]
	if b.Created == 0 {
		b = Blob{Size: size, Created: time.Now().Unix()}
	}
	for _, n := range holders {
		if !slices.Contains(b.Holders, n) {
			b.Holders = append(b.Holders, n)
		}
	}
	b.Freed = false
	db.Blobs[d] = b
	return d, size, q.save(db)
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
			c.Blobs = maps.Clone(q.Blobs)
			if c.Blobs == nil {
				c.Blobs = map[string]Blob{}
			}
			db = &c
		}
		if !ok {
			b = Blob{Size: info.Size(), Created: info.ModTime().Unix()}
		}
		b.Holders = append(slices.Clone(b.Holders), mainHolder)
		db.Blobs[d] = b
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
		n := out[d]
		n.replicas = max(n.replicas, defaultReplicas)
		if owner != "" {
			n.owner = owner
		}
		out[d] = n
	}
	for _, j := range q.Jobs {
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
}

/* Command line: cluster storage put FILE | ls */

func storageCLI(args []string) {
	if len(args) == 0 || args[0] != "put" && args[0] != "ls" {
		log.Fatal("usage: cluster storage put FILE [-name NAME] [-replicas 2] [-chunk MiB] | cluster storage ls")
	}
	f := flag.NewFlagSet("storage "+args[0], flag.ExitOnError)
	base := f.String("server", env("CLUSTER_SERVER", "http://127.0.0.1:8080"), "Main HTTPS origin")
	name := f.String("name", "", "name in storage (default: file name)")
	replicas := f.Int("replicas", defaultReplicas, "copies of every chunk on different computers, 1-10")
	chunk := f.Int("chunk", 0, "chunk size in MiB (default: at least 64, at most 500 chunks)")
	rest := args[1:]
	var path string
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		path, rest = rest[0], rest[1:] // the file may come before the flags
	}
	f.Parse(rest)
	if path == "" {
		path = f.Arg(0)
	}
	u, err := url.Parse(*base)
	if err != nil || u.Scheme != "https" && !(u.Scheme == "http" && localHost(u.Hostname())) {
		log.Fatal("use https://host, or http:// only for this computer")
	}
	key := token("ADMIN") // the administrator's key or a user's key
	if args[0] == "ls" {
		var out struct{ Files []fileView }
		if err := call(u.String(), "storage/files", key, nil, &out); err != nil {
			log.Fatal(err)
		}
		for _, x := range out.Files {
			fmt.Printf("%s  %8.1f GiB  %4d chunks  %d copies  %s\n", x.ID, float64(x.Size)/(1<<30), x.Chunks, x.Copies, x.Name)
		}
		return
	}
	if path == "" {
		log.Fatal("set the file to upload")
	}
	file, err := os.Open(path)
	if err != nil {
		log.Fatal(err)
	}
	defer file.Close()
	info, _ := file.Stat()
	if *name == "" {
		*name = filepath.Base(path)
	}
	q := url.Values{"name": {*name}, "replicas": {strconv.Itoa(*replicas)}}
	if *chunk > 0 {
		q.Set("chunk", strconv.Itoa(*chunk))
	}
	var sent atomic.Int64
	start := time.Now()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	go func() {
		for range ticker.C {
			n := sent.Load()
			log.Printf("uploaded %.1f of %.1f GiB, %.0f MiB/s", float64(n)/(1<<30), float64(info.Size())/(1<<30), float64(n)/(1<<20)/time.Since(start).Seconds())
		}
	}()
	req, err := http.NewRequest("POST", u.String()+"/storage/upload?"+q.Encode(), &countingReader{file, &sent})
	if err != nil {
		log.Fatal(err)
	}
	req.ContentLength = info.Size()
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := streamClient.Do(req)
	if err != nil {
		log.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		log.Fatalf("%s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	var out StoredFile
	json.Unmarshal(body, &out)
	fmt.Printf("%s  %s, %d chunks\n", out.ID, out.Name, len(out.Chunks))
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

// storageKick wakes the storage loop of Main; without the loop (in tests)
// nothing happens.
var storageKick = make(chan struct{}, 1)

func (q *queue) kickStorage() {
	select {
	case storageKick <- struct{}{}:
	default:
	}
}

// storageLoop runs repair passes after changes and once a minute.
func (q *queue) storageLoop() {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-storageKick:
		case <-tick.C:
		}
		q.repairStorage(time.Now())
	}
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

type chunkView struct {
	Index   int
	Digest  string
	Size    int64
	Devices []chunkCopy
}

type chunkCopy struct {
	Device, Machine string
	Online          bool
}

// fileDetail lists a file's chunks and where their copies lie, with the
// physical computer of each device. Called with q locked.
func (q *queue) fileDetail(id string, owner *string) (any, error) {
	f := q.storedFile(id)
	if f == nil || owner != nil && f.Owner != *owner {
		return nil, bad("Файл не найден")
	}
	online := map[string]bool{}
	for _, p := range q.nodes {
		if p.Storage {
			online[p.Name] = true
		}
	}
	machines := q.machines()
	label := map[string]string{}
	devices := map[string]int{}
	chunks := make([]chunkView, len(f.Chunks))
	for i, c := range f.Chunks {
		v := chunkView{Index: i + 1, Digest: c, Size: f.Sizes[i]}
		for _, h := range q.Blobs[c].Holders {
			cp := chunkCopy{Device: h, Online: h == mainHolder || online[h]}
			if h == mainHolder {
				cp.Device, cp.Machine = "Main (временно)", "Main"
			} else {
				m := machines[h]
				if m == "" {
					m = q.machineOf(h)
				}
				if label[m] == "" {
					label[m] = fmt.Sprintf("Компьютер %d", len(label)+1)
				}
				cp.Machine = label[m]
				devices[h]++
			}
			v.Devices = append(v.Devices, cp)
		}
		chunks[i] = v
	}
	var perDevice []map[string]any
	for name, n := range devices {
		perDevice = append(perDevice, map[string]any{"Device": name, "Chunks": n, "Online": online[name]})
	}
	sort.Slice(perDevice, func(i, j int) bool { return perDevice[i]["Device"].(string) < perDevice[j]["Device"].(string) })
	view := q.storageView(owner)["Files"].([]fileView)
	var fv fileView
	for _, x := range view {
		if x.ID == id {
			fv = x
		}
	}
	return map[string]any{"File": fv, "Chunks": chunks, "Devices": perDevice, "MaxCopies": maxCopies}, nil
}
