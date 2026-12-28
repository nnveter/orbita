package main

// Writing behind. The queue does not wait for PostgreSQL: a change takes
// effect in memory at once and goes to one writer, in order. What waits is
// the answer to the one who asked for the change: it leaves Main only after
// the change is in the database. So a slow database delays those who change
// something, while sites, the panel and running work go on.
//
// A change that cannot be written ends Main. Memory would be ahead of the
// database, nobody has been told of the change, and the next start (or the
// next controller) goes on from what is written.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

// pgRow is one statement with its values already written down: the tasks in
// memory may change before their turn comes.
type pgRow struct {
	sql  string
	args []any
}

// light changes touch only tasks and the state. Their values are JSON kept as
// bytes, so PostgreSQL has nothing to object to.
func (c *postgresChange) light() bool {
	return len(c.files) == 0 && len(c.blobs) == 0 && len(c.jobOrder) <= 500
}

// rows writes down tasks, files of their results and released assignments.
func (c *postgresChange) rows() ([]pgRow, error) {
	var out []pgRow
	add := func(sql string, args ...any) { out = append(out, pgRow{sql, args}) }
	if err := inOrder(c.jobs, c.jobOrder, func(id string, j *Job) error {
		if j == nil {
			add("DELETE FROM orbita_jobs WHERE id=$1", id)
			return nil
		}
		b, err := jobPayload(j)
		add(upsertJob, id, b)
		return err
	}); err != nil {
		return nil, err
	}
	for id, o := range c.outputs {
		add("DELETE FROM orbita_outputs WHERE job=$1 AND n>=$2", id, o.from)
		for i, f := range o.list {
			b, err := json.Marshal(&f)
			if err != nil {
				return nil, err
			}
			add("INSERT INTO orbita_outputs (job,n,payload) VALUES ($1,$2,$3)", id, o.from+i, b)
		}
	}
	if len(c.release) > 0 {
		add("DELETE FROM orbita_ha_claims WHERE job=ANY($1::text[])", c.release)
	}
	return out, nil
}

// maxBehind bounds what waits for the database: beyond it the queue waits too.
const maxBehind = 64 << 20

type writeBehind struct {
	write func(core []byte, rows []pgRow) error

	mu      sync.Mutex
	moved   *sync.Cond
	core    []byte // only the last state counts
	rows    []pgRow
	size    int
	added   uint64 // changes taken
	written uint64 // changes in the database
	longest time.Duration
	err     error
}

func newWriteBehind(write func([]byte, []pgRow) error) *writeBehind {
	w := &writeBehind{write: write}
	w.moved = sync.NewCond(&w.mu)
	go w.run()
	return w
}

func (w *writeBehind) add(core []byte, rows []pgRow) error {
	if core == nil && len(rows) == 0 {
		return w.failure()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for w.size > maxBehind && w.err == nil {
		w.moved.Wait()
	}
	if w.err != nil {
		return w.err
	}
	if core != nil {
		w.size += len(core) - len(w.core)
		w.core = core
	}
	for _, r := range rows {
		for _, a := range r.args {
			if b, ok := a.([]byte); ok {
				w.size += len(b)
			}
		}
		w.size += 100
	}
	w.rows = append(w.rows, rows...)
	w.added++
	w.moved.Broadcast()
	return nil
}

func (w *writeBehind) run() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for {
		for w.added == w.written {
			w.moved.Wait()
		}
		// Everything that has gathered meanwhile goes in one transaction.
		core, rows, upTo := w.core, w.rows, w.added
		w.core, w.rows, w.size = nil, nil, 0
		w.mu.Unlock()
		start := time.Now()
		err := w.write(core, rows)
		took := time.Since(start)
		w.mu.Lock()
		w.longest = max(w.longest, took)
		if err != nil {
			w.err = err
			w.moved.Broadcast()
			return
		}
		w.written = upTo
		w.moved.Broadcast()
		if took.Seconds() > slowSave {
			log.Printf("PostgreSQL took %.1f s to write %d changes: check it and its disk", took.Seconds(), len(rows))
		}
	}
}

// flush waits until every change made so far is in the database.
func (w *writeBehind) flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	for upTo := w.added; w.written < upTo && w.err == nil; {
		w.moved.Wait()
	}
	return w.err
}

func (w *writeBehind) failure() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}

func (w *writeBehind) load() (waiting uint64, longest float64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.added - w.written, w.longest.Seconds()
}

// startBehind is for tests: every store writes behind from the start.
var startBehind bool

// writeBehind starts it; a store is opened without.
func (s *postgresStore) writeBehind() {
	if s.behind == nil {
		s.behind = newWriteBehind(s.writeRows)
	}
}

func (s *postgresStore) failure() error {
	if s.behind == nil {
		return nil
	}
	return s.behind.failure()
}

func (s *postgresStore) writeRows(core []byte, rows []pgRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute+time.Duration(len(rows)/256)*time.Second)
	defer cancel()
	start := time.Now()
	err := pgx.BeginFunc(ctx, s.conn, func(tx pgx.Tx) error {
		if core != nil {
			tag, err := tx.Exec(ctx, "UPDATE orbita_state SET payload=$1 WHERE singleton", core)
			if err == nil && tag.RowsAffected() != 1 {
				err = errors.New("missing Orbita state row")
			}
			if err != nil {
				return err
			}
		}
		for len(rows) > 0 {
			var batch pgx.Batch
			n := min(len(rows), 256)
			for _, r := range rows[:n] {
				batch.Queue(r.sql, r.args...)
			}
			if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
				return err
			}
			rows = rows[n:]
		}
		return nil
	})
	if err == nil && s.verified.Load() != nil {
		s.verified.Store(&start) // a commit proves the session as well as a ping
	}
	return err
}

// endOnSignal lets the last changes reach the database when Main is stopped
// and gives the lock back at once, so another controller need not wait.
func (s *postgresStore) endOnSignal() {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop
	done := make(chan error, 1)
	go func() { done <- s.behind.flush() }()
	select {
	case err := <-done:
		if err != nil {
			log.Printf("stopping: %v", err)
		}
		s.close()
	case <-time.After(8 * time.Second): // docker stop waits for 10
		log.Print("stopping: PostgreSQL does not answer, unconfirmed changes are lost")
	}
	os.Exit(0)
}

/* Answers */

// changes tells whether a request may change the state. Those that only read
// are answered from memory.
func changes(r *http.Request) bool {
	switch r.Method {
	case "GET", "HEAD", "OPTIONS", "PROPFIND":
		return false
	}
	switch r.URL.Path {
	case "/status", "/events", "/plan":
		return false
	}
	return true
}

// durableWriter holds an answer back until the changes made so far are safe.
type durableWriter struct {
	http.ResponseWriter
	wait  func() error
	ready bool
	err   error
}

func (d *durableWriter) check() error {
	if !d.ready {
		d.ready = true
		if d.err = d.wait(); d.err != nil {
			clear(d.Header())
			http.Error(d.ResponseWriter, "Ошибка хранилища", http.StatusServiceUnavailable)
		}
	}
	return d.err
}

func (d *durableWriter) WriteHeader(code int) {
	if d.check() == nil {
		d.ResponseWriter.WriteHeader(code)
	}
}

func (d *durableWriter) Write(b []byte) (int, error) {
	if err := d.check(); err != nil {
		return 0, fmt.Errorf("the answer is withheld: %w", err)
	}
	return d.ResponseWriter.Write(b)
}

// end covers handlers that say nothing: that means 200 too.
func (d *durableWriter) end() { d.check() }

func (d *durableWriter) Unwrap() http.ResponseWriter { return d.ResponseWriter }
