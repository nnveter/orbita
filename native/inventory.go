package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

const inventoryBatch = 512

// HAS STREAM returns a single, unsorted directory pass. The final count is
// the commit marker: disconnects and disk errors must never look like an
// empty (or truncated) directory. Old Main instances send just HAS and
// need a leading count, so count the names in a separate pass for them.
func (s *storer) sendInventory(w io.Writer, stream bool) error {
	bw := bufio.NewWriterSize(w, 64<<10)
	scan := func(countOnly bool) (int64, error) {
		dir, err := os.Open(s.dir)
		if err != nil {
			return 0, err
		}
		defer dir.Close()
		var count int64
		for {
			entries, err := dir.ReadDir(inventoryBatch)
			if err == io.EOF {
				return count, nil
			}
			if err != nil {
				return 0, err
			}
			for _, entry := range entries {
				if !entry.Type().IsRegular() || !blobName.MatchString(entry.Name()) {
					continue
				}
				if !countOnly {
					info, err := entry.Info()
					if errors.Is(err, os.ErrNotExist) {
						continue // removed during the scan
					}
					if err != nil {
						return 0, err
					}
					if _, err := fmt.Fprintf(bw, "%s %d\n", entry.Name(), info.Size()); err != nil {
						return 0, err
					}
				}
				count++
			}
			if err := bw.Flush(); err != nil {
				return 0, err
			}
		}
	}
	if stream {
		fmt.Fprintln(bw, "OK STREAM")
	} else {
		n, err := scan(true)
		if err != nil {
			return err
		}
		fmt.Fprintf(bw, "OK %d\n", n)
	}
	n, err := scan(false)
	if err != nil {
		return err
	}
	if stream {
		fmt.Fprintf(bw, "END %d\n", n)
	}
	return bw.Flush()
}

type inventoryEntry struct {
	digest string
	size   int64
}

var errInventory = errors.New("неполный или некорректный список частей")

// Old agents ignore STREAM and return "OK n" followed by exactly n lines.
// Neither protocol allocates according to an untrusted count.
func readInventory(r io.Reader, consume func([]inventoryEntry) error) error {
	br := bufio.NewReaderSize(r, 64<<10)
	read := func() (string, error) {
		line, err := br.ReadSlice('\n')
		if err != nil {
			return "", err
		}
		return string(line[:len(line)-1]), nil
	}
	head, err := read()
	if err != nil {
		return err
	}
	count := int64(-1)
	if head != "OK STREAM" {
		s, ok := strings.CutPrefix(head, "OK ")
		count, err = strconv.ParseInt(s, 10, 64)
		if !ok || err != nil || count < 0 {
			return errInventory
		}
	}
	page := make([]inventoryEntry, 0, inventoryBatch)
	for n := int64(0); n != count; n++ {
		line, err := read()
		if err != nil {
			return err
		}
		if count < 0 && strings.HasPrefix(line, "END ") {
			if line != "END "+strconv.FormatInt(n, 10) {
				return errInventory
			}
			break
		}
		d, length, ok := strings.Cut(line, " ")
		size, err := strconv.ParseInt(length, 10, 64)
		if !ok || err != nil || size < 0 || !blobName.MatchString(d) {
			return errInventory
		}
		page = append(page, inventoryEntry{d, size})
		if len(page) == inventoryBatch {
			if err := consume(page); err != nil {
				return err
			}
			page = page[:0]
		}
	}
	if len(page) > 0 {
		return consume(page)
	}
	return nil
}

type inventorySession struct {
	session, name string
	pool          chan net.Conn
}

// A worker can reconnect with the same session token after a network
// partition. The connection pool identifies this particular incarnation.
func (s inventorySession) current(q *queue) bool {
	n := q.nodes[s.session]
	return n.Storage && n.Name == s.name && q.stores[s.session] == s.pool
}

func (q *queue) reconcileHolder(s inventorySession) {
	for delay := 5 * time.Second; ; delay = min(2*delay, time.Minute) {
		q.Lock()
		valid := s.current(q)
		q.Unlock()
		if !valid {
			return
		}
		c, err := q.storeConn(s.session, 15*time.Second)
		if err == nil {
			err = q.checkInventory(s, c)
			c.Close()
		}
		if err == nil {
			return
		}
		log.Printf("storage: inventory of %s: %v; retrying in %v", s.name, err, delay)
		time.Sleep(delay)
	}
}

// The reverse index assigns monotonically increasing holder positions.
// Remember seen positions in sparse 64-bit words instead of keeping a
// second map of all the agent's digests. Never forget a copy registered
// after the request, including a removed and re-added copy.
func (q *queue) checkInventory(s inventorySession, c net.Conn) error {
	q.Lock()
	if !s.current(q) {
		q.Unlock()
		return nil
	}
	through := q.holderWatermarkLocked(s.name)
	q.Unlock()
	c.SetDeadline(time.Now().Add(5 * time.Minute))
	if _, err := io.WriteString(c, "HAS STREAM\n"); err != nil {
		return err
	}
	seen := map[uint64]uint64{}
	unknown := map[string]int64{}
	err := readInventory(c, func(page []inventoryEntry) error {
		// Renew the inactivity timeout as long as pages keep arriving.
		c.SetReadDeadline(time.Now().Add(2 * time.Minute))
		q.Lock()
		defer q.Unlock()
		if !s.current(q) {
			return net.ErrClosed
		}
		var found []string
		for _, e := range page {
			b, known := q.Blobs[e.digest]
			if !known || b.Size != e.size {
				// A PUT can already be on disk before its metadata commits.
				// An inventory must never issue DEL for such a file: it is
				// only noted (storeusage.go).
				if !known && len(unknown) < 1<<20 {
					unknown[e.digest] = e.size
				}
				continue
			}
			pos := q.holderPositionLocked(s.name, e.digest)
			if pos == 0 && q.uploading[e.digest] == 0 {
				found = append(found, e.digest)
			} else if pos != 0 && pos <= through {
				seen[pos/64] |= 1 << (pos % 64)
			}
		}
		if len(found) > 0 {
			return q.applyInventoryLocked(s.name, found, nil)
		}
		return nil
	})
	if err != nil {
		return err
	}
	q.noteUnknown(s.name, unknown, time.Now())
	// Only a complete response authorizes removing stale metadata. Walk
	// this device's index a page per lock, never the global blob table.
	var after uint64
	for {
		q.Lock()
		if !s.current(q) {
			q.Unlock()
			return nil
		}
		var page []string
		if through > 0 {
			page, after = q.holderPageLocked(s.name, after, through, inventoryBatch)
		}
		var gone []string
		for _, d := range page {
			pos := q.holderPositionLocked(s.name, d)
			if pos != 0 && pos <= through && seen[pos/64]&(1<<(pos%64)) == 0 && q.uploading[d] == 0 {
				gone = append(gone, d)
			}
		}
		if len(gone) > 0 {
			if err := q.applyInventoryLocked(s.name, nil, gone); err != nil {
				q.Unlock()
				return err
			}
		}
		if after == 0 {
			delete(q.checking, s.session)
			q.holderChangedLocked(s.name)
			q.Unlock()
			return nil
		}
		q.Unlock()
	}
}
