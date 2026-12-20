package main

// Build logs. Agents stream the output of project builds and of container
// image builds to Main while they run, so the panel shows progress live.
// Each deployment keeps one file per source: "build" for the build task and
// "image-REPLICA" for every image built on a hosting device.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const maxLogFile = 4 << 20

var logMu sync.Mutex

func (q *queue) logPrefix(dep string) string { return q.file + ".log." + dep + "." }

// appendLog adds a chunk to one source of a deployment's log.
func (q *queue) appendLog(dep, source string, chunk []byte) error {
	logMu.Lock()
	defer logMu.Unlock()
	path := q.logPrefix(dep) + source
	var size int64
	if info, err := os.Stat(path); err == nil {
		size = info.Size()
	}
	if size >= maxLogFile {
		return nil
	}
	if room := maxLogFile - size; int64(len(chunk)) > room {
		chunk = append(chunk[:room:room], "\n[журнал сокращён: превышен объём 4 МиБ]\n"...)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(chunk)
	if e := f.Close(); err == nil {
		err = e
	}
	return err
}

// readLog joins the sources of a deployment's log, the build first and image
// builds in the order they started. Only the last limit bytes are returned.
func (q *queue) readLog(dep string, limit int) (text string, size int, ok bool) {
	logMu.Lock()
	defer logMu.Unlock()
	prefix := q.logPrefix(dep)
	entries, err := os.ReadDir(filepath.Dir(prefix))
	if err != nil {
		return "", 0, false
	}
	type part struct {
		name string
		mod  time.Time
	}
	var parts []part
	for _, e := range entries {
		full := filepath.Join(filepath.Dir(prefix), e.Name())
		if strings.HasPrefix(full, prefix) {
			if info, err := e.Info(); err == nil {
				parts = append(parts, part{full, info.ModTime()})
			}
		}
	}
	sort.Slice(parts, func(i, j int) bool {
		bi, bj := strings.HasSuffix(parts[i].name, ".build"), strings.HasSuffix(parts[j].name, ".build")
		if bi != bj {
			return bi
		}
		return parts[i].mod.Before(parts[j].mod)
	})
	var b bytes.Buffer
	for _, p := range parts {
		data, err := os.ReadFile(p.name)
		if err != nil {
			continue
		}
		if b.Len() > 0 && !bytes.HasSuffix(b.Bytes(), []byte("\n\n")) {
			b.WriteString("\n")
		}
		b.Write(data)
	}
	size = b.Len()
	out := b.Bytes()
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
		if i := bytes.IndexByte(out, '\n'); i >= 0 {
			out = out[i+1:]
		}
		out = append([]byte("[показана последняя часть журнала; полный журнал доступен для скачивания]\n"), out...)
	}
	return strings.ToValidUTF8(string(out), "?"), size, len(parts) > 0
}

// removeLogs deletes the log files of deployments that are gone.
func (q *queue) removeLogs(dep string) {
	logMu.Lock()
	defer logMu.Unlock()
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(q.file), escapeGlob(filepath.Base(q.logPrefix(dep)))+"*"))
	for _, m := range matches {
		os.Remove(m)
	}
}

func escapeGlob(s string) string {
	r := strings.NewReplacer(`[`, `[[]`, `*`, `[*]`, `?`, `[?]`)
	return r.Replace(s)
}

// logStream sends what is written to it to Main about once a second. Output
// beyond 1 MiB waiting to be sent is dropped while Main is unreachable.
type logStream struct {
	mu     sync.Mutex
	buf    []byte
	url    string
	key    string
	node   Node
	done   chan struct{}
	wg     sync.WaitGroup
	closed bool
	off    bool // Main does not accept logs (an older version)
}

var logClient = &http.Client{Timeout: 15 * time.Second}

func newLogStream(base, key string, node Node, query string) *logStream {
	s := &logStream{url: base + "/hosting/buildlog?" + query, key: key, node: node, done: make(chan struct{})}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				s.flush()
			case <-s.done:
				s.flush()
				return
			}
		}
	}()
	return s
}

func (s *logStream) Write(b []byte) (int, error) {
	s.mu.Lock()
	if len(s.buf) < 1<<20 {
		s.buf = append(s.buf, b...)
	}
	s.mu.Unlock()
	return len(b), nil
}

func (s *logStream) flush() {
	s.mu.Lock()
	chunk, off := s.buf, s.off
	s.buf = nil
	s.mu.Unlock()
	for len(chunk) > 0 && !off {
		part := chunk[:min(len(chunk), 192<<10)]
		chunk = chunk[len(part):]
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		req, err := http.NewRequestWithContext(ctx, "POST", s.url, bytes.NewReader(part))
		if err != nil {
			cancel()
			return
		}
		req.Header.Set("Authorization", "Bearer "+s.key)
		req.Header.Set("X-Orbita-Name", s.node.Name)
		req.Header.Set("X-Orbita-Session", s.node.Session)
		req.Header.Set("Content-Type", "text/plain; charset=utf-8")
		resp, err := logClient.Do(req)
		cancel()
		if err != nil {
			return
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
			s.mu.Lock()
			s.off = true
			s.mu.Unlock()
			return
		}
	}
}

// Close sends the rest of the output and stops the stream.
func (s *logStream) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()
	close(s.done)
	s.wg.Wait()
}

// buildLogTarget finds the deployment a streaming agent writes to. Called
// with q locked.
func (q *queue) buildLogTarget(session, key, job, replicaID, kind string) (dep, source string) {
	if q.nodes[session].Key != key {
		return "", ""
	}
	if kind == "run" {
		// Live output of a running task or of a project copy.
		if job != "" && q.leases[job].Owner == session {
			return "job-" + job, "run"
		}
		if rep := q.replicas[replicaID]; job == "" && rep != nil && rep.Session == session {
			return "rep-" + rep.ID, "run"
		}
		return "", ""
	}
	if job != "" {
		if q.leases[job].Owner != session {
			return "", ""
		}
		for _, d := range q.Deployments {
			if d.Job == job {
				return d.ID, "build"
			}
		}
		return "", ""
	}
	if rep := q.replicas[replicaID]; rep != nil && rep.Session == session {
		if s := q.service(rep.Service); s != nil && s.Deployment != "" {
			return s.Deployment, "image-" + strings.ToLower(rep.ID)
		}
	}
	return "", ""
}

func (q *queue) receiveBuildLog(w http.ResponseWriter, r *http.Request, key string) {
	query := r.URL.Query()
	q.Lock()
	dep, source := q.buildLogTarget(r.Header.Get("X-Orbita-Session"), key, query.Get("job"), query.Get("replica"), query.Get("kind"))
	q.Unlock()
	if dep == "" || !safeName.MatchString(source) {
		http.Error(w, "Сборка не найдена", http.StatusForbidden)
		return
	}
	chunk, err := readAllLimit(r.Body, 256<<10)
	if err != nil {
		http.Error(w, "Фрагмент журнала превышает 256 КиБ", http.StatusBadRequest)
		return
	}
	if err := q.appendLog(dep, source, chunk); err != nil {
		http.Error(w, fmt.Sprintf("Не удалось сохранить журнал: %v", err), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// readAllLimit reads at most limit bytes and fails on more.
func readAllLimit(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = errors.New("too large")
	}
	return b, err
}

// pruneLiveLogs deletes live output of tasks that finished and of copies
// that no longer exist, a minute after their last line. Called with q locked.
func (q *queue) pruneLiveLogs(now time.Time) {
	dir, base := filepath.Dir(q.file), filepath.Base(q.file)+".log."
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		rest, ok := strings.CutPrefix(e.Name(), base)
		if !ok || !strings.HasSuffix(rest, ".run") {
			continue
		}
		id := strings.TrimSuffix(rest, ".run")
		live := false
		if job, ok := strings.CutPrefix(id, "job-"); ok {
			j, found := q.find(job)
			live = found && j.State == "pending"
		} else if rep, ok := strings.CutPrefix(id, "rep-"); ok {
			live = q.replicas[rep] != nil
		}
		if info, err := e.Info(); err == nil && !live && now.Sub(info.ModTime()) > time.Minute {
			logMu.Lock()
			os.Remove(filepath.Join(dir, e.Name()))
			logMu.Unlock()
		}
	}
}

// liveLog returns the end of a task's or copy's live output.
func (q *queue) liveLog(id string) (string, int) {
	text, size, _ := q.readLog(id, 128<<10)
	return text, size
}
