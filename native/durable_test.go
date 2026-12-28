package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// written waits until the connection is free for a test to use.
func written(q *queue) {
	if q.pg.behind != nil {
		q.pg.behind.flush()
	}
}

func TestWriteBehindKeepsOrder(t *testing.T) {
	gate, got := make(chan error), []string{}
	w := newWriteBehind(func(core []byte, rows []pgRow) error {
		s := string(core) + ":"
		for _, r := range rows {
			s += r.sql
		}
		got = append(got, s)
		return <-gate
	})
	row := func(s string) []pgRow { return []pgRow{{s, nil}} }
	w.add([]byte("1"), row("a"))
	for range 100 {
		if n, _ := w.load(); n == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // the first write is under way
	w.add([]byte("2"), row("b"))
	w.add(nil, row("c"))
	w.add([]byte("3"), nil)
	done := make(chan error, 1)
	go func() { done <- w.flush() }()
	select {
	case <-done:
		t.Fatal("told before it was written")
	case <-time.After(30 * time.Millisecond):
	}
	gate <- nil
	gate <- nil
	if err := <-done; err != nil || strings.Join(got, " ") != "1:a 3:bc" {
		t.Fatal(err, got)
	}
	// A failure is final, for those who wait and for those who come later.
	broken := errors.New("disk")
	w.add([]byte("4"), nil)
	go func() { done <- w.flush() }()
	gate <- broken
	if err := <-done; err != broken || w.add([]byte("5"), nil) != broken || w.flush() != broken || w.failure() != broken {
		t.Fatal(err)
	}
}

func TestWriteBehindIsBounded(t *testing.T) {
	gate := make(chan bool)
	w := newWriteBehind(func([]byte, []pgRow) error { <-gate; return nil })
	big := []pgRow{{"x", []any{make([]byte, maxBehind)}}}
	w.add(nil, big)
	time.Sleep(20 * time.Millisecond)
	w.add(nil, big)
	var in atomic.Bool
	go func() { w.add(nil, big); in.Store(true) }()
	time.Sleep(30 * time.Millisecond)
	if in.Load() {
		t.Error("memory grows without end")
	}
	close(gate)
	if w.flush(); w.failure() != nil {
		t.Error(w.failure())
	}
}

func TestAnswersWaitForTheDatabase(t *testing.T) {
	var fail error
	waits := 0
	ask := func(h http.HandlerFunc) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		d := &durableWriter{ResponseWriter: w, wait: func() error { waits++; return fail }}
		h(d, nil)
		d.end()
		return w
	}
	if w := ask(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "a"); io.WriteString(w, "b") }); w.Body.String() != "ab" || waits != 1 {
		t.Error(w.Body, waits)
	}
	fail = errors.New("x")
	for _, h := range []http.HandlerFunc{
		func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "a") },
		func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) },
		func(http.ResponseWriter, *http.Request) {},
	} {
		if w := ask(h); w.Code != 503 || strings.HasPrefix(w.Body.String(), "a") {
			t.Error("success was told of a change that is lost", w.Code, w.Body)
		}
	}
	for _, c := range []struct {
		method, path string
		want         bool
	}{{"POST", "/submit", true}, {"POST", "/poll", true}, {"PUT", "/dav/x", true}, {"DELETE", "/x", true}, {"GET", "/", false}, {"POST", "/status", false}, {"POST", "/events", false}} {
		if got := changes(httptest.NewRequest(c.method, c.path, nil)); got != c.want {
			t.Error(c, got)
		}
	}
}

// A database that stands still delays changes and nothing else.
func TestPostgresSlowWrites(t *testing.T) {
	dsn := postgresTestURL(t)
	file := filepath.Join(stateDir(t), "jobs.json")
	q, err := openQueueWithDatabase(file, dsn)
	if err != nil {
		t.Fatal(err)
	}
	q.pg.writeBehind()
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	hold, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close(context.Background())
	tx, _ := hold.Begin(t.Context())
	if _, err := tx.Exec(t.Context(), "LOCK TABLE orbita_jobs IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	told := make(chan error, 1)
	go func() {
		told <- call(s.URL, "submit", "admin", request{Task: Task{Kind: "pi", Steps: 1000, Timeout: 300, Resources: Resources{1, 256}}}, new(any))
	}()
	time.Sleep(300 * time.Millisecond)
	for range 5 {
		start := time.Now()
		if err := call(s.URL, "status", "admin", nil, new(any)); err != nil || time.Since(start) > time.Second {
			t.Fatal("reading waits for the database", time.Since(start), err)
		}
	}
	select {
	case err := <-told:
		t.Fatal("told before it was written", err)
	default:
	}
	tx.Rollback(t.Context())
	if err := <-told; err != nil {
		t.Fatal(err)
	}
	q.pg.close()
	again, err := openQueueWithDatabase(file, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer again.pg.close()
	if len(again.Jobs) != 1 {
		t.Fatal("a confirmed task is lost", len(again.Jobs))
	}
}

// The connection breaks in the middle: nobody hears of a success.
func TestPostgresLostWrites(t *testing.T) {
	dsn := postgresTestURL(t)
	file := filepath.Join(stateDir(t), "jobs.json")
	q, err := openQueueWithDatabase(file, dsn)
	if err != nil {
		t.Fatal(err)
	}
	q.pg.writeBehind()
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	submit := func(name string) error {
		return call(s.URL, "submit", "admin", request{Task: Task{Kind: "pi", Name: name, Steps: 1000, Timeout: 300, Resources: Resources{1, 256}}}, new(any))
	}
	if err := submit("first"); err != nil {
		t.Fatal(err)
	}
	pgExec(t, dsn, "SELECT pg_terminate_backend($1)", q.pg.conn.PgConn().PID())
	if submit("second") == nil {
		t.Fatal("a lost change was confirmed")
	}
	if q.pg.watch(t.Context()) == nil {
		t.Fatal("Main goes on without its database")
	}
	q.pg.close()
	again, err := openQueueWithDatabase(file, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer again.pg.close()
	if len(again.Jobs) != 1 || again.Jobs[0].Name != "first" {
		t.Fatal(again.Jobs)
	}
}

/* Files of a standby */

func TestStateMirror(t *testing.T) {
	q, file := newQueue(t)
	base := filepath.Base(file)
	put := func(state, name, text string) {
		t.Helper()
		p := filepath.Join(filepath.Dir(state), filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	all := map[string]string{base + ".controller": "id", base + ".out.J1": "result", base + ".runlog.J1.1": "one\n", base + ".audit.log": "x", base + ".blobs/abc": "chunk", base + ".certificates/c-1": "cert"}
	for n, v := range all {
		put(file, n, v)
	}
	skipped := []string{base + ".controller.sign", base + ".postgres", base + ".crash", base + ".zip-1", base + ".blobs/.part-1", "stranger.txt", base + ".mirror-old/x"}
	for _, n := range skipped {
		put(file, n, "no")
	}
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	other := filepath.Join(t.TempDir(), base)
	m := newStateMirror(other, "", "admin")
	m.find = func(context.Context) (string, error) { return s.URL, nil }
	if m.pass(t.Context()) == nil {
		t.Fatal("a controller without mirroring gave its files")
	}
	q.mirroring = true
	check := func(step string) {
		t.Helper()
		if err := m.pass(t.Context()); err != nil {
			t.Fatal(step, err)
		}
		list, _ := listMirrored(other)
		if len(list) != len(all) {
			t.Error(step, list)
		}
		for n, v := range all {
			if b, _ := os.ReadFile(filepath.Join(filepath.Dir(other), filepath.FromSlash(n))); string(b) != v {
				t.Errorf("%s: %s: %q, want %q", step, n, b, v)
			}
		}
	}
	put(other, base+".out.OLD", "never reached the leader")
	check("first")
	if b, _ := os.ReadFile(other + mirrorOld + "/" + base + ".out.OLD"); string(b) == "" {
		t.Error("what only this one had is gone")
	}
	for _, n := range skipped[:6] {
		if fileExists(filepath.Join(filepath.Dir(other), filepath.FromSlash(n))) {
			t.Error("copied", n)
		}
	}
	all[base+".runlog.J1.1"] += "two\n"
	all[base+".out.J1"] = "RESULT" // the same size
	delete(all, base+".blobs/abc")
	time.Sleep(20 * time.Millisecond)
	put(file, base+".runlog.J1.1", all[base+".runlog.J1.1"])
	put(file, base+".out.J1", "RESULT")
	os.Remove(file + ".blobs/abc")
	check("changes")
	// Strangers and names that lead out get nothing.
	for _, c := range [][2]string{{"admin", "/ha/files"}, {"", "/ha/files"}, {mirrorKey("other"), "/ha/files"}} {
		r, _ := http.NewRequest("GET", s.URL+c[1], nil)
		r.Header.Set("Authorization", "Bearer "+c[0])
		if resp, err := http.DefaultClient.Do(r); err != nil || resp.StatusCode != 403 {
			t.Error(c, err)
		}
	}
	for _, n := range []string{"../secret", base + ".blobs/../../x", base + ".controller.sign", "stranger.txt", base + `.out\..\x`} {
		if mirrored(base, n) {
			t.Error("allowed", n)
		}
	}
}

func TestPostgresMirroredControllers(t *testing.T) {
	dsn := postgresTestURL(t)
	keep := self
	defer func() { self = keep }()
	fileA, fileB := filepath.Join(stateDir(t), "jobs.json"), filepath.Join(stateDir(t), "jobs.json")
	open := func(file string) (*queue, error) {
		m := newStateMirror(file, dsn, "admin")
		return openControllerWith(t.Context(), file, dsn, "admin", "worker", true, m)
	}
	var srv *httptest.Server
	hold := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "starting", 503) })
	var h atomic.Value
	h.Store(http.Handler(hold))
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.Load().(http.Handler).ServeHTTP(w, r) }))
	defer srv.Close()
	self = member{ID: "a", Host: "a", URL: srv.URL}
	a, err := open(fileA)
	if err != nil {
		t.Fatal(err)
	}
	defer a.pg.close()
	h.Store(http.Handler(http.HandlerFunc(a.api("admin", "worker").ServeHTTP)))
	os.WriteFile(fileA+".out.J1", []byte("result"), 0o600)
	self = member{ID: "b", Host: "b", URL: "https://b.example"}
	type opening struct {
		q   *queue
		err error
	}
	next := make(chan opening, 1)
	go func() { q, err := open(fileB); next <- opening{q, err} }()
	for n := 0; !fileExists(fileB + ".out.J1"); n++ {
		if n > 400 {
			t.Fatal("nothing was copied")
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	a.pg.close()
	b := <-next
	if b.err != nil {
		t.Fatal(b.err)
	}
	if got, _ := os.ReadFile(fileB + ".out.J1"); !bytes.Equal(got, []byte("result")) || !b.q.mirroring {
		t.Error(string(got))
	}
	b.q.pg.close()
	// A controller that has never copied anything must not take over.
	if q, err := open(filepath.Join(stateDir(t), "jobs.json")); err == nil {
		q.pg.close()
		t.Fatal("took over without the files")
	} else if !strings.Contains(err.Error(), "never been copied") {
		t.Error(err)
	}
}
