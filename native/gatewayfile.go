package main

// Gateway downloads reuse an existing short-lived single-file link. Main
// authorizes each chunk separately. The gateway gets only that chunk's key.
// A chunk streams to the visitor while it arrives; its last bytes wait until
// the digest of the whole chunk is right, so damaged data never completes a
// download. Nothing is written to the gateway's disk.
import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type gatewayFileRequest struct {
	Token, Digest string
	Index         int
	Relay         bool
}
type gatewayFileReply struct {
	File    *StoredFile
	Route   peerRoute
	Key, IV []byte
	// Token replaces the link's own for the rest of this download, which may
	// take longer than the link is valid.
	Token string
}

func (q *queue) gatewayFile(w http.ResponseWriter, r *http.Request) {
	var a gatewayFileRequest
	if readJSON(r, &a) != nil {
		http.Error(w, "bad request", 400)
		return
	}
	now := time.Now()
	d, ok := q.findDownload(a.Token, now)
	if !ok || d.file == "" {
		http.NotFound(w, r)
		return
	}
	token := q.fileToken(d.file, now.Add(time.Hour))
	q.Lock()
	f := q.storedFile(d.file)
	if f == nil || f.Remote != nil { // Main reads buckets itself
		q.Unlock()
		http.NotFound(w, r)
		return
	}
	if a.Digest == "" {
		file := *f
		q.Unlock()
		writeReply(w, gatewayFileReply{File: &file, Token: token}, nil)
		return
	}
	if a.Index < 0 || a.Index >= len(f.Chunks) || f.Chunks[a.Index] != a.Digest || !q.Blobs[a.Digest].PerChunk || q.Blobs[a.Digest].IV == "" {
		q.Unlock()
		http.NotFound(w, r)
		return
	}
	key, iv := q.blobCipher(a.Digest)
	q.Unlock()
	route, ok := q.peerRoute(a.Digest, "", a.Relay)
	if !ok {
		http.NotFound(w, r)
		return
	}
	writeReply(w, gatewayFileReply{Route: route, Key: key, IV: iv, Token: token}, nil)
}

// gatewayFetch reads one file for one visitor.
type gatewayFetch struct {
	g     *gateway
	ctx   context.Context
	token string
}

// switchWait is how long a running download waits for the next controller.
const switchWait = 40 * time.Second

// onMain runs a read-only request on the active controller, on the next one
// if the role moves meanwhile. do returns true when an answer is final.
func (f *gatewayFetch) onMain(do func(origin string) (bool, error)) error {
	end := time.Now().Add(switchWait)
	for {
		err := errors.New("no active controller")
		if origin := f.g.state.Load().origin; origin != "" {
			var final bool
			if final, err = do(origin); final {
				return err
			}
		}
		if time.Now().After(end) {
			return err
		}
		select {
		case <-f.ctx.Done():
			return f.ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func (f *gatewayFetch) ask(a gatewayFileRequest) (reply gatewayFileReply, err error) {
	a.Token = f.token
	err = f.onMain(func(origin string) (bool, error) {
		reply = gatewayFileReply{}
		err := send(f.ctx, client, origin, "gateway/file", f.g.key, a, &reply)
		return err == nil || strings.HasPrefix(err.Error(), "gateway/file: 404"), err
	})
	if err == nil && reply.Token != "" {
		f.token = reply.Token
	}
	return reply, err
}

// mainRange reads plain bytes of the file through Main and continues where
// it stopped: a new controller answers before devices are back in touch.
type mainRange struct {
	f        *gatewayFetch
	pos, end int64
	body     io.ReadCloser
	moved    time.Time // the last byte, or the start
}

// dataWait limits how long a visitor waits for data nobody has.
const dataWait = 15 * time.Second

func (f *gatewayFetch) rangeOf(start, length int64) *mainRange {
	return &mainRange{f: f, pos: start, end: start + length, moved: time.Now()}
}

func (m *mainRange) Read(b []byte) (int, error) {
	for m.pos < m.end {
		var err error
		if m.body == nil {
			if m.body, err = m.f.openRange(m.pos, m.end-m.pos); err != nil {
				return 0, err
			}
		}
		n, err := m.body.Read(b)
		if n > 0 {
			m.pos, m.moved = m.pos+int64(n), time.Now()
			return n, nil
		}
		if err == nil {
			continue
		}
		m.Close()
		if time.Since(m.moved) > dataWait {
			return 0, io.ErrUnexpectedEOF
		}
		select {
		case <-m.f.ctx.Done():
			return 0, m.f.ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return 0, io.EOF
}

func (m *mainRange) Close() error {
	if m.body != nil {
		m.body.Close()
		m.body = nil
	}
	return nil
}

func (f *gatewayFetch) openRange(start, length int64) (body io.ReadCloser, err error) {
	err = f.onMain(func(origin string) (bool, error) {
		req, err := http.NewRequestWithContext(f.ctx, "GET", origin+"/storage/download?token="+url.QueryEscape(f.token), nil)
		if err != nil {
			return true, err
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, start+length-1))
		resp, err := streamClient.Do(req)
		if err != nil {
			return false, err
		}
		if resp.StatusCode == 206 && resp.ContentLength == length {
			body = resp.Body
			return true, nil
		}
		resp.Body.Close()
		return resp.StatusCode < 500, fmt.Errorf("gateway range: %s", resp.Status)
	})
	return body, err
}

func (g *gateway) download(w http.ResponseWriter, r *http.Request) bool {
	token := r.URL.Query().Get("token")
	if token == "" || len(token) > 256 {
		return false
	}
	fetch := &gatewayFetch{g: g, ctx: r.Context(), token: token}
	meta, err := fetch.ask(gatewayFileRequest{})
	if err != nil || meta.File == nil {
		return false
	}
	f := *meta.File
	if len(f.Sizes) != len(f.Chunks) {
		return false
	}
	rd := &fileReader{f: f}
	rd.open = func(i int, offset, length int64) (io.ReadCloser, int64, error) {
		start := int64(0)
		for _, n := range f.Sizes[:i] {
			start += n
		}
		if offset == 0 {
			if c := fetch.chunk(f, i, start); c != nil {
				return &cryptReader{c, ctrAt(c.key, c.iv, 0)}, length, nil
			}
		}
		// The middle of a chunk cannot be checked on its own, and fetching all
		// of it for a few bytes is slower for everyone. S3, Main's buffer and
		// older data come this way too.
		return fetch.rangeOf(start+offset, length), length, nil
	}
	w.Header().Set("Cache-Control", "no-store")
	serveStoredReader(w, r, f, r.URL.Query().Get("inline") == "1", rd)
	return true
}

// chunk opens a chunk on a device; nil when none is reachable.
func (f *gatewayFetch) chunk(file StoredFile, i int, start int64) *gatewayChunk {
	for _, relay := range []bool{false, true} {
		reply, err := f.ask(gatewayFileRequest{Digest: file.Chunks[i], Index: i, Relay: relay})
		if err != nil || reply.Route.Digest != file.Chunks[i] || reply.Route.Size != file.Sizes[i] || len(reply.Key) != 32 || len(reply.IV) != 16 {
			continue
		}
		c, err := reply.Route.dial(f.ctx)
		if err != nil {
			continue
		}
		stop := context.AfterFunc(f.ctx, func() { c.Close() })
		return &gatewayChunk{f: f, src: peerStream{c}, stop: stop, relay: relay, key: reply.Key, iv: reply.IV, start: start, size: file.Sizes[i], want: file.Chunks[i], sum: sha256.New()}
	}
	return nil
}

// gatewayChunk yields the ciphertext of one chunk. If the device goes away
// the rest comes through Main, encrypted again to finish the same digest.
type gatewayChunk struct {
	f           *gatewayFetch
	src         io.ReadCloser
	stop        func() bool
	relay, rest bool
	key, iv     []byte
	start, size int64 // place of the chunk in the file
	pos, peer   int64 // bytes read, and those that came from a device
	want        string
	sum         hash.Hash
	tail        []byte
}

const holdBack = 64 << 10

func (c *gatewayChunk) Read(b []byte) (int, error) {
	if len(c.tail) == 0 {
		if c.pos == c.size {
			return 0, io.EOF
		}
		if free := c.size - c.pos - holdBack; free > 0 {
			return c.fill(b[:min(int64(len(b)), free)])
		}
		tail := make([]byte, c.size-c.pos)
		for n := 0; n < len(tail); {
			m, err := c.fill(tail[n:])
			if err != nil {
				return 0, err
			}
			n += m
		}
		if fmt.Sprintf("%x", c.sum.Sum(nil)) != c.want {
			log.Printf("gateway: chunk %.12s arrived damaged, the download is cut off", c.want)
			return 0, errPeerChecksum
		}
		c.tail = tail
	}
	n := copy(b, c.tail)
	c.tail = c.tail[n:]
	return n, nil
}

func (c *gatewayChunk) fill(b []byte) (int, error) {
	n, err := c.src.Read(b)
	if n == 0 && err != nil && !c.rest && c.f.ctx.Err() == nil {
		c.src.Close()
		c.src, c.rest = &cryptReader{c.f.rangeOf(c.start+c.pos, c.size-c.pos), ctrAt(c.key, c.iv, c.pos)}, true
		n, err = c.src.Read(b)
	}
	if n > 0 {
		c.sum.Write(b[:n])
		c.pos += int64(n)
		if !c.rest {
			c.peer += int64(n)
		}
		return n, nil
	}
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return 0, err
}

func (c *gatewayChunk) Close() error {
	c.stop()
	if c.relay {
		relayReceived.Add(uint64(c.peer))
	} else {
		peerReceived.Add(uint64(c.peer))
	}
	return c.src.Close()
}
