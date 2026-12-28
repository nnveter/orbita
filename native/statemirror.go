package main

// A standby with a folder of its own. With -state-mirror controllers need no
// shared volume: the standby copies the files next to -state (results, logs,
// certificates, chunks not yet on devices) from the leader every two seconds.
// Tasks and settings are in PostgreSQL and lose nothing; of the files a lost
// server takes with it only what appeared in its last seconds.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	mirrorEvery = 2 * time.Second
	mirrorOld   = ".mirror-old" // what the leader no longer has, for a week
	mirrorKept  = 7 * 24 * time.Hour
	mirrorLate  = 30 * time.Second
)

type mirrorFile struct {
	Name string // from the folder of -state, with /
	Size int64
	Mod  int64 // nanoseconds
}

func mirrorKey(admin string) string {
	m := hmac.New(sha256.New, []byte(admin))
	m.Write([]byte("orbita-state-mirror"))
	return hex.EncodeToString(m.Sum(nil))
}

// mirrored tells which files next to -state make up its state. Others are
// marks of one computer and unfinished uploads.
func mirrored(base, name string) bool {
	rest, ok := strings.CutPrefix(name, base+".")
	if !ok || strings.Contains(name, "..") || strings.Contains(name, `\`) {
		return false
	}
	for _, p := range []string{"controller.sign", "postgres", "crash", "mirror", "zip-", "s3-", "plugin-stage-", "plugin-get-"} {
		if strings.HasPrefix(rest, p) {
			return false
		}
	}
	dir, file, sub := strings.Cut(rest, "/")
	if sub {
		return slices.Contains([]string{"blobs", "certificates", "backups"}, dir) && file != "" && !strings.HasPrefix(file, ".") && !strings.Contains(file, "/")
	}
	return true
}

func listMirrored(state string) ([]mirrorFile, error) {
	root, base := filepath.Dir(state), filepath.Base(state)
	out := []mirrorFile{}
	add := func(name string, e fs.DirEntry) {
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() && mirrored(base, name) {
			out = append(out, mirrorFile{name, info.Size(), info.ModTime().UnixNano()})
		}
	}
	list, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	for _, e := range list {
		if !e.IsDir() {
			add(e.Name(), e)
			continue
		}
		if !mirrored(base, e.Name()+"/x") {
			continue
		}
		inside, err := os.ReadDir(filepath.Join(root, e.Name()))
		if err != nil {
			return nil, err
		}
		for _, x := range inside {
			add(e.Name()+"/"+x.Name(), x)
		}
	}
	return out, nil
}

// serveMirror answers the standby. Only controllers know the key.
func (s *server) serveMirror(w http.ResponseWriter, r *http.Request) {
	q := s.queue
	w.Header().Set("Cache-Control", "no-store")
	if !q.mirroring || r.Method != "GET" || !sameKey(bearer(r), mirrorKey(s.admin)) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	http.NewResponseController(w).SetWriteDeadline(time.Now().Add(30 * time.Minute))
	switch r.URL.Path {
	case "/ha/files":
		list, err := listMirrored(q.file)
		writeReply(w, list, err)
	case "/ha/file":
		name := r.URL.Query().Get("name")
		if !mirrored(filepath.Base(q.file), name) {
			http.NotFound(w, r)
			return
		}
		f, err := os.Open(filepath.Join(filepath.Dir(q.file), filepath.FromSlash(name)))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		from, _ := strconv.ParseInt(r.URL.Query().Get("from"), 10, 64)
		if _, err := f.Seek(max(0, from), io.SeekStart); err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		io.Copy(w, f)
	default:
		http.NotFound(w, r)
	}
}

/* Standby */

type stateMirror struct {
	state, dsn, key string
	client          *http.Client
	find            func(context.Context) (string, error) // the address of the leader

	mu     sync.Mutex
	stop   context.CancelFunc
	ended  chan struct{}
	done   time.Time // when a pass last left nothing to copy
	leader time.Time // when the leader was last seen alive
}

func newStateMirror(state, dsn, admin string) *stateMirror {
	m := &stateMirror{state: state, dsn: dsn, key: mirrorKey(admin), client: &http.Client{Timeout: 30 * time.Minute, CheckRedirect: client.CheckRedirect}}
	m.find = m.findLeader
	return m
}

// begin copies in the background until end.
func (m *stateMirror) begin(parent context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stop != nil {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	m.stop, m.ended = cancel, make(chan struct{})
	go func(ended chan struct{}) {
		defer close(ended)
		last := ""
		for ctx.Err() == nil {
			err := m.pass(ctx)
			text := ""
			if err != nil && ctx.Err() == nil {
				text = err.Error()
			}
			if text != last {
				if text != "" {
					log.Printf("standby: copying the files of the leader: %s", text)
				} else {
					log.Print("standby: the files of the leader are copied")
				}
				last = text
			}
			select {
			case <-ctx.Done():
			case <-time.After(mirrorEvery):
			}
		}
	}(m.ended)
}

// end stops the copying and tells how far behind the copy was when the leader
// was last seen; ok is false when there has never been a whole one.
func (m *stateMirror) end() (behind time.Duration, ok bool) {
	m.mu.Lock()
	stop, ended := m.stop, m.ended
	m.stop = nil
	m.mu.Unlock()
	if stop != nil {
		stop()
		<-ended
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return max(0, m.leader.Sub(m.done)), !m.done.IsZero()
}

func (m *stateMirror) pass(ctx context.Context) error {
	base, err := m.find(ctx)
	if err != nil {
		return err
	}
	start := time.Now()
	var list []mirrorFile
	resp, err := m.get(ctx, base+"/ha/files")
	if err != nil {
		return err
	}
	err = json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.leader = start
	m.mu.Unlock()
	if err := m.take(ctx, base, list); err != nil {
		return err
	}
	m.mu.Lock()
	m.done = start
	m.mu.Unlock()
	return nil
}

func (m *stateMirror) findLeader(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, m.dsn)
	if err != nil {
		return "", errDatabaseDown
	}
	defer conn.Close(context.Background())
	var u string
	err = conn.QueryRow(ctx, "SELECT url FROM orbita_ha_members WHERE state='leader' AND id<>$1 ORDER BY seen DESC LIMIT 1", self.ID).Scan(&u)
	if err != nil {
		return "", errors.New("no leader yet")
	}
	if u, err = clusterOrigin(u); err != nil {
		return "", errors.New("the leader was started without -url")
	}
	return u, nil
}

func (m *stateMirror) get(ctx context.Context, address string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+m.key)
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return nil, fs.ErrNotExist
		}
		return nil, fmt.Errorf("the leader answered %s", resp.Status)
	}
	return resp, nil
}

// take makes the folder like the list.
func (m *stateMirror) take(ctx context.Context, base string, list []mirrorFile) error {
	root, name := filepath.Dir(m.state), filepath.Base(m.state)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	have, err := listMirrored(m.state)
	if err != nil {
		return err
	}
	here := map[string]mirrorFile{}
	for _, f := range have {
		here[f.Name] = f
	}
	for _, f := range list {
		if !mirrored(name, f.Name) {
			return fmt.Errorf("the leader offers a strange file %q", f.Name)
		}
		old, ok := here[f.Name]
		delete(here, f.Name)
		if ok && old.Size == f.Size && old.Mod == f.Mod {
			continue
		}
		if err := m.fetch(ctx, base, f, old.Size); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
	}
	// A former leader may still have what never reached this one: keep it for
	// a while instead of deleting it.
	attic := m.state + mirrorOld
	for gone := range here {
		os.MkdirAll(attic, 0o700)
		to := filepath.Join(attic, strings.ReplaceAll(gone, "/", "+"))
		if os.Rename(filepath.Join(root, filepath.FromSlash(gone)), to) == nil {
			os.Chtimes(to, time.Now(), time.Now())
		}
	}
	old, _ := os.ReadDir(attic)
	for _, e := range old {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > mirrorKept {
			os.Remove(filepath.Join(attic, e.Name()))
		}
	}
	return nil
}

func (m *stateMirror) fetch(ctx context.Context, base string, f mirrorFile, have int64) error {
	at := filepath.Join(filepath.Dir(m.state), filepath.FromSlash(f.Name))
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		return err
	}
	// Logs of runs and builds only grow: the rest is enough.
	rest := strings.TrimPrefix(f.Name, filepath.Base(m.state)+".")
	grows := have > 0 && have < f.Size && (strings.HasPrefix(rest, "runlog.") || strings.HasPrefix(rest, "log."))
	from := int64(0)
	if grows {
		from = have
	}
	resp, err := m.get(ctx, base+"/ha/file?name="+url.QueryEscape(f.Name)+"&from="+strconv.FormatInt(from, 10))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var out *os.File
	if grows {
		out, err = os.OpenFile(at, os.O_WRONLY|os.O_APPEND, 0o600)
	} else {
		out, err = os.CreateTemp(filepath.Dir(m.state), ".queue-*")
	}
	if err != nil {
		return err
	}
	n, err := io.Copy(out, resp.Body)
	if e := out.Close(); err == nil {
		err = e
	}
	if err == nil && from+n < f.Size {
		err = io.ErrUnexpectedEOF
	}
	if !grows {
		if err == nil {
			err = os.Rename(out.Name(), at)
		}
		if err != nil {
			os.Remove(out.Name())
		}
	}
	if err != nil {
		return err
	}
	if from+n != f.Size {
		return nil // it has grown meanwhile: the next pass compares again
	}
	mod := time.Unix(0, f.Mod)
	return os.Chtimes(at, mod, mod)
}
