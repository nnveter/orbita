package main

// A whole log as one text, ordered by time. It may come from a hundred
// thousand files of many gigabytes in all, so it is sorted in pieces that
// rest on the disk of Main and is sent while the pieces are merged.

import (
	"bufio"
	"bytes"
	"cmp"
	"container/heap"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const exportWorkers = 4

// Variables for the tests.
var (
	exportPiece = 8 << 20 // bytes one worker sorts at a time
	exportOpen  = 64      // pieces merged at once
)

// exportTurns bounds the memory and the disk that exports take together.
var exportTurns = make(chan struct{}, 2)

type logExport struct {
	q    *queue
	list []logSource
	keep func(logSource, logLine) bool
	name string // of the file
	text bool   // plain text instead of {"Text": …}
	to   *catalog
}

// exportLine is a line with all that its place depends on: the lines of equal
// time stay in the order of their files.
type exportLine struct {
	at, part, attempt, source, line int64
	text                            []byte
}

func (a *exportLine) compare(b *exportLine) int {
	return cmp.Or(cmp.Compare(a.at, b.at), cmp.Compare(a.part, b.part), cmp.Compare(a.attempt, b.attempt), cmp.Compare(a.source, b.source), cmp.Compare(a.line, b.line))
}

/* Pieces */

// exportRun gives the lines of one sorted piece, io.EOF after the last.
type exportRun interface {
	next() (exportLine, error)
	close()
}

type memoryRun []exportLine

func (r *memoryRun) next() (exportLine, error) {
	if len(*r) == 0 {
		return exportLine{}, io.EOF
	}
	l := (*r)[0]
	*r = (*r)[1:]
	return l, nil
}
func (r *memoryRun) close() {}

// fileRun opens its file for the merge and deletes it afterwards.
type fileRun struct {
	path string
	f    *os.File
	r    *bufio.Reader
}

func (r *fileRun) next() (exportLine, error) {
	if r.f == nil {
		f, err := os.Open(r.path)
		if err != nil {
			return exportLine{}, err
		}
		r.f, r.r = f, bufio.NewReaderSize(f, 32<<10)
	}
	var h [6]int64
	if err := binary.Read(r.r, binary.LittleEndian, &h); err != nil {
		return exportLine{}, err // io.EOF only between lines
	}
	l := exportLine{h[0], h[1], h[2], h[3], h[4], make([]byte, h[5])}
	if _, err := io.ReadFull(r.r, l.text); err != nil {
		return l, io.ErrUnexpectedEOF
	}
	return l, nil
}

func (r *fileRun) close() {
	if r.f != nil {
		r.f.Close()
	}
	os.Remove(r.path)
}

const exportMark = ".logexport-"

// store writes a piece next to the logs, where Main keeps all its files.
func (x *logExport) store(lines func() (exportLine, error)) (*fileRun, error) {
	f, err := os.CreateTemp(filepath.Dir(x.q.file), exportMark+"*")
	if err != nil {
		return nil, err
	}
	run := &fileRun{path: f.Name()}
	w := bufio.NewWriterSize(f, 64<<10)
	for {
		var l exportLine
		if l, err = lines(); err != nil {
			break
		}
		binary.Write(w, binary.LittleEndian, [6]int64{l.at, l.part, l.attempt, l.source, l.line, int64(len(l.text))})
		if _, err = w.Write(l.text); err != nil {
			break
		}
	}
	if err == io.EOF {
		err = w.Flush()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		run.close()
		return nil, err
	}
	return run, nil
}

// removeExports deletes the pieces a stopped Main has left.
func (q *queue) removeExports(now time.Time) {
	list, _ := filepath.Glob(filepath.Join(escapeGlob(filepath.Dir(q.file)), exportMark+"*"))
	for _, f := range list {
		if info, err := os.Stat(f); err == nil && now.Sub(info.ModTime()) > 24*time.Hour {
			os.Remove(f)
		}
	}
}

/* Sorting */

func (x *logExport) format(s *logSource, l *logLine) []byte {
	b := time.UnixMilli(l.T).AppendFormat(nil, "2006-01-02 15:04:05.000")
	if s.Stage != "" {
		b = append(append(b, ' '), s.Stage...)
	}
	if s.Part > 0 {
		b = append(append(b, ' '), x.to.text(fmt.Sprintf("часть %d", s.Part))...)
	}
	m := l.M
	if l.S == "sys" {
		m = x.to.text(m)
	}
	return fmt.Appendf(b, " %s %s %s | %s\n", x.to.text(fmt.Sprintf("попытка %d", s.Attempt)), s.Worker, l.S, m)
}

// read calls line for every wanted line of a source. A log that is gone has
// none, as in the window of the panel.
func (x *logExport) read(ctx context.Context, n int, line func(exportLine) error) error {
	s := &x.list[n]
	logMu.Lock()
	f, err := os.Open(x.q.runLogPrefix(s.job) + strconv.FormatInt(s.Started, 10))
	logMu.Unlock()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for i := int64(0); sc.Scan(); i++ {
		if i%1024 == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		var l logLine
		if json.Unmarshal(bytes.TrimSpace(sc.Bytes()), &l) != nil || !x.keep(*s, l) {
			continue
		}
		if err := line(exportLine{l.T, int64(s.Part), int64(s.Attempt), int64(n), i, x.format(s, &l)}); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil && !errors.Is(err, bufio.ErrTooLong) {
		return err
	}
	return nil
}

// sort returns the sorted pieces: in memory while they are small, else on
// the disk. The caller closes them, also after an error.
func (x *logExport) sort(ctx context.Context) ([]exportRun, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var mu sync.Mutex
	var runs []exportRun
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(exportWorkers, len(x.list)) {
		wg.Go(func() {
			var buf memoryRun
			size := 0
			done := func(spill bool) error {
				if len(buf) == 0 {
					return nil
				}
				slices.SortFunc(buf, func(a, b exportLine) int { return a.compare(&b) })
				mine := buf
				var run exportRun = &mine
				if spill {
					f, err := x.store(mine.next)
					if err != nil {
						return err
					}
					run = f
				}
				mu.Lock()
				runs = append(runs, run)
				mu.Unlock()
				buf, size = nil, 0
				return nil
			}
			for {
				n := int(next.Add(1)) - 1
				if n >= len(x.list) || ctx.Err() != nil {
					break
				}
				if err := x.read(ctx, n, func(l exportLine) error {
					buf = append(buf, l)
					if size += len(l.text) + 64; size < exportPiece {
						return nil
					}
					return done(true)
				}); err != nil {
					cancel(err)
					return
				}
			}
			done(false)
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return runs, context.Cause(ctx)
	}
	for len(runs) > exportOpen {
		some := runs[:exportOpen]
		m := newMerge(ctx, some)
		one, err := x.store(m.next)
		if err != nil {
			return runs, err
		}
		for _, r := range some {
			r.close()
		}
		runs = append(slices.Clone(runs[exportOpen:]), one)
	}
	return runs, nil
}

/* Merging */

type mergeHead struct {
	line exportLine
	from exportRun
}

type exportMerge struct {
	ctx   context.Context
	runs  []exportRun // not begun yet
	heads []mergeHead
	count int
}

func newMerge(ctx context.Context, runs []exportRun) *exportMerge {
	return &exportMerge{ctx: ctx, runs: runs}
}

func (m *exportMerge) Len() int           { return len(m.heads) }
func (m *exportMerge) Less(i, j int) bool { return m.heads[i].line.compare(&m.heads[j].line) < 0 }
func (m *exportMerge) Swap(i, j int)      { m.heads[i], m.heads[j] = m.heads[j], m.heads[i] }
func (m *exportMerge) Push(x any)         { m.heads = append(m.heads, x.(mergeHead)) }
func (m *exportMerge) Pop() any {
	x := m.heads[len(m.heads)-1]
	m.heads = m.heads[:len(m.heads)-1]
	return x
}

func (m *exportMerge) next() (exportLine, error) {
	if m.count++; m.count%1024 == 0 && m.ctx.Err() != nil {
		return exportLine{}, m.ctx.Err()
	}
	for _, r := range m.runs {
		l, err := r.next()
		if err == io.EOF {
			continue
		}
		if err != nil {
			return l, err
		}
		m.heads = append(m.heads, mergeHead{l, r})
	}
	if m.runs != nil {
		m.runs = nil
		heap.Init(m)
	}
	if len(m.heads) == 0 {
		return exportLine{}, io.EOF
	}
	out := m.heads[0].line
	l, err := m.heads[0].from.next()
	switch {
	case err == io.EOF:
		heap.Pop(m)
	case err != nil:
		return l, err
	default:
		m.heads[0].line = l
		heap.Fix(m, 0)
	}
	return out, nil
}

/* Sending */

func (x *logExport) serve(w http.ResponseWriter, r *http.Request) {
	x.to = catalogOf(w)
	ctx, rc := r.Context(), http.NewResponseController(w)
	rc.SetReadDeadline(time.Time{}) // it would end the request while the log is sorted
	select {
	case exportTurns <- struct{}{}:
		defer func() { <-exportTurns }()
	case <-ctx.Done():
		return
	}
	runs, err := x.sort(ctx)
	defer func() {
		for _, r := range runs {
			r.close()
		}
	}()
	if ctx.Err() != nil {
		return
	}
	rc.SetWriteDeadline(time.Now().Add(2 * time.Minute))
	if err != nil {
		writeReply(w, nil, err)
		return
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if x.text {
		h.Set("Content-Type", "text/plain; charset=utf-8")
		h.Set("Content-Disposition", "attachment; filename*=UTF-8''"+urlPathEscape(x.name))
	} else {
		h.Set("Content-Type", "application/json")
	}
	out, sent := bufio.NewWriterSize(w, 64<<10), 0
	if !x.text {
		out.WriteString(`{"Text":"`)
	}
	m := newMerge(ctx, runs)
	for {
		var l exportLine
		if l, err = m.next(); err != nil {
			break
		}
		b := l.text
		if !x.text {
			b, _ = json.Marshal(string(b))
			b = b[1 : len(b)-1]
		}
		if _, err = out.Write(b); err != nil {
			break
		}
		if sent += len(b); sent > 1<<20 { // a slow reader has time for every piece
			sent = 0
			rc.SetWriteDeadline(time.Now().Add(2 * time.Minute))
		}
	}
	if err == io.EOF {
		if !x.text {
			out.WriteString("\"}\n")
		}
		err = out.Flush()
	}
	if err != nil {
		if ctx.Err() == nil {
			log.Print("log export: ", err)
		}
		panic(http.ErrAbortHandler) // half a log must not pass for a whole one
	}
}

// logLink is a log asked for by a link: the browser saves it by itself.
type logLink struct {
	a     workRequest
	user  string
	owner *string
}

func (q *queue) serveLogLink(w http.ResponseWriter, r *http.Request, l *logLink) {
	out, _, err := q.historyAction(l.a, l.user, l.owner)
	x, ok := out.(*logExport)
	if err == nil && !ok {
		err = bad("Задача не найдена")
	}
	if err != nil {
		writeReply(w, nil, err)
		return
	}
	x.serve(w, r)
}

func logFileName(title string) string {
	title = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`\/:*?"<>|`, r) {
			return '-'
		}
		return r
	}, title)
	return clipName(title, 100) + ".log"
}
