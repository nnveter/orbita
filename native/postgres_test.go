package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Use a fresh schema, even when several tests share the same database. Never
// use the production connection string or an existing schema for tests.
func postgresTestURL(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ORBITA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ORBITA_TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("cannot connect to ORBITA_TEST_DATABASE_URL")
	}
	schema := "orbita_test_" + strings.ToLower(rand.Text())
	quoted := pgx.Identifier{schema}.Sanitize()
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+quoted); err != nil {
		conn.Close(ctx)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, "DROP SCHEMA "+quoted+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal("invalid ORBITA_TEST_DATABASE_URL")
		}
		params := u.Query()
		params.Set("search_path", schema)
		u.RawQuery = params.Encode()
		return u.String()
	}
	return dsn + " search_path=" + schema
}

func TestPostgresSecretNotInError(t *testing.T) {
	const secret = "hidden-connection-password"
	_, _, err := openPostgres("postgres://main:"+secret+"@localhost:invalid/db", nil)
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatal("invalid connection string was accepted or exposed")
	}
}

// What marks a trial file and an unfinished upload lives through a restart.
func TestPostgresTrialAndUpload(t *testing.T) {
	dsn, file := postgresTestURL(t), filepath.Join(t.TempDir(), "jobs.json")
	q, err := openQueueWithDatabase(file, dsn)
	if err != nil {
		t.Fatal(err)
	}
	f, err := q.upload(t.Context(), strings.NewReader("x"), StoredFile{ID: randomID(), Name: "t.txt", Replicas: 1, Created: 1, trial: true}, 1<<20, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	q.Lock()
	_, err = q.startSession(fsRequest{Path: "u.bin", Size: 5, sum: "abc"}, nil, time.Now())
	q.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	q.pg.close()
	if q, err = openQueueWithDatabase(file, dsn); err != nil {
		t.Fatal(err)
	}
	defer q.pg.close()
	if len(q.TrialFiles) != 1 || q.TrialFiles[0] != f.ID || q.storedFile(f.ID) == nil || len(q.Uploads) != 1 || !q.Uploads[0].resumable("abc") || q.Uploads[0].resumable("other") {
		t.Fatalf("%v %+v", q.TrialFiles, q.Uploads)
	}
}

// Plugins live in the same database: nothing is lost with Main, and a state
// of the version before has none.
func TestPostgresPlugins(t *testing.T) {
	dsn, file := postgresTestURL(t), filepath.Join(t.TempDir(), "jobs.json")
	q, err := openQueueWithDatabase(file, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if len(q.Plugins) != 0 {
		t.Fatal(q.Plugins)
	}
	s := httptest.NewServer(q.api("admin", "worker"))
	p := installFiles(t, s.URL, tinyFiles())
	installFiles(t, s.URL, tinyFiles("version: 1.0.0", "version: 1.1.0"))
	id := "com.example.tiny"
	for _, a := range []workRequest{{Action: "plugin-settings", ID: id, Plugin: &pluginRequest{Settings: map[string]any{"greeting": "ночь"}}}, {Action: "plugin-rollback", ID: id, Version: 1}, {Action: "plugin-disable", ID: id}} {
		if err := work(s.URL, "admin", a, nil); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	q.pg.close()
	os.Remove(q.pluginCache(p.Hash)) // the package itself is in the storage
	if q, err = openQueueWithDatabase(file, dsn); err != nil {
		t.Fatal(err)
	}
	defer q.pg.close()
	x := q.plugin(id)
	if x == nil || !x.Disabled || x.Current != 1 || len(x.Versions) != 2 || x.Settings["greeting"] != "ночь" || x.version(0).Hash != p.Hash {
		t.Fatalf("%+v", x)
	}
	z, err := q.pluginZip(p.Hash)
	if err != nil {
		t.Fatal(err)
	}
	z.close()
}

func TestPostgresImportAndDeltas(t *testing.T) {
	dsn := postgresTestURL(t)
	db := database{
		StorageKey: "test-key",
		Keys:       map[string]string{"agent": "name"},
		Paused:     map[string]bool{},
		Jobs:       []Job{{ID: "one", Result: Result{Output: "text\x00data"}}},
		Files: []StoredFile{
			{ID: "z", Name: "файл", Owner: "tenant", Size: 7, Chunks: []string{"x", "y"}, Sizes: []int64{4, 3}, Replicas: 2, Created: 12, Superseded: 23, Encrypted: true, Raw: true, ETag: "tag"},
			{ID: "a", Name: "файл", Chunks: []string{"x"}, Sizes: []int64{4}, Size: 4, Replicas: 3, Created: 23, Deleted: 45},
			{ID: "e", Name: "empty", Chunks: []string{}, Sizes: []int64{}},
		},
		Blobs: map[string]Blob{
			"x": {Size: 4, Holders: []string{"b", "a"}, IV: "iv", PerChunk: true, Created: 12},
			"y": {Size: 3, Holders: []string{"b"}, Created: 15, Freed: true},
		},
	}
	seed := func() (database, error) { return db, nil }
	noSeed := func() (database, error) { return database{}, errors.New("unexpected second import") }
	load := func(init func() (database, error)) *postgresStore {
		t.Helper()
		store, got, err := openPostgres(dsn, init)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(store.close)
		if !reflect.DeepEqual(db, got) {
			t.Fatal("database changed after import or restart")
		}
		return store
	}
	s := load(seed)
	if other, _, err := openPostgres(dsn, noSeed); err == nil {
		other.close()
		t.Fatal("second Main acquired the same schema")
	}
	s.close()
	s = load(noSeed)
	x := db.Blobs["x"]
	x.Holders = []string{"a", "new"}
	if err := s.save(postgresChange{blobs: map[string]*Blob{"x": &x}}); err != nil {
		t.Fatal(err)
	}
	db.Blobs["x"] = x
	var digest string
	if err := s.conn.QueryRow(t.Context(), "SELECT digest FROM orbita_blobs WHERE holders @> ARRAY['new']").Scan(&digest); err != nil || digest != "x" {
		t.Fatal("reverse lookup failed", err)
	}
	s.close()
	s = load(noSeed)
	db.Jobs[0].State = "done"
	db.Files = db.Files[1:]
	db.Files[0].Name = "new name"
	delete(db.Blobs, "y")
	core := db
	core.Files, core.Blobs, core.Jobs = nil, nil, nil
	payload, err := json.Marshal(core)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]*StoredFile{"z": nil, "a": &db.Files[0]}
	var order []string
	for i := 600; i > 0; i-- {
		f := StoredFile{ID: fmt.Sprint(i), Name: fmt.Sprintf("item%d", i)}
		order = append(order, f.ID)
		files[f.ID] = &f
		db.Files = append(db.Files, f)
	}
	if err := s.save(postgresChange{core: payload, files: files, fileOrder: order, blobs: map[string]*Blob{"y": nil}, jobs: map[string]*Job{"one": &db.Jobs[0]}}); err != nil {
		t.Fatal(err)
	}
	s.close()
	s = load(noSeed)
	// Fail the last batch after the queue and several pages of files were
	// sent. None of the writes may survive.
	for id := range files {
		files[id] = nil
	}
	if err := s.save(postgresChange{core: []byte("{}"), files: files, jobs: map[string]*Job{"one": nil}, blobs: map[string]*Blob{"bad": {Size: -1}}}); err == nil {
		t.Fatal("invalid chunk was accepted")
	}
	s.close()
	load(noSeed)
	if err := s.save(postgresChange{core: []byte("{}")}); err == nil {
		t.Fatal("stale session wrote after takeover")
	}
}

func TestPostgresImportRollback(t *testing.T) {
	dsn := postgresTestURL(t)
	db := database{Files: []StoredFile{{ID: "duplicate"}, {ID: "duplicate"}}}
	seed := func() (database, error) { return db, nil }
	if store, _, err := openPostgres(dsn, seed); err == nil {
		store.close()
		t.Fatal("invalid import succeeded")
	}
	db.Files[1].ID = "fixed"
	s, _, err := openPostgres(dsn, seed)
	if err != nil {
		t.Fatal("failed import left tables behind", err)
	}
	defer s.close()
	if _, err := s.conn.Exec(t.Context(), "DROP TABLE orbita_blobs"); err != nil {
		t.Fatal(err)
	}
	s.close()
	if store, _, err := openPostgres(dsn, seed); err == nil {
		store.close()
		t.Fatal("started over incomplete catalogue")
	}
}

func TestPostgresQueueMigrationAndBackup(t *testing.T) {
	dsn := postgresTestURL(t)
	state := filepath.Join(t.TempDir(), "jobs.json")
	d := digest([]byte("data"))
	legacy := database{
		StorageKey: strings.Repeat("12", 32),
		Keys:       map[string]string{"agent": "name"},
		Paused:     map[string]bool{},
		Files:      []StoredFile{{ID: "one", Name: "old.txt", Size: 4, Chunks: []string{d}, Sizes: []int64{4}, Replicas: 2}},
		Blobs:      map[string]Blob{d: {Size: 4, Holders: []string{"a", "b"}}},
	}
	original, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state, original, 0600); err != nil {
		t.Fatal(err)
	}
	load := func() *queue {
		t.Helper()
		q, err := openQueueWithDatabase(state, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(q.pg.close)
		return q
	}
	q := load()
	if q.StorageKey != legacy.StorageKey || !reflect.DeepEqual(q.Files, legacy.Files) || !reflect.DeepEqual(q.Blobs, legacy.Blobs) {
		t.Fatal("legacy state changed on migration")
	}
	q.Lock()
	next := q.database
	next.Files = slices.Clone(q.Files)
	next.Files[0].Name = "new.txt"
	next.Settings.Name = "changed"
	if err = q.save(next); err == nil {
		err = q.applyInventoryLocked("c", []string{d}, nil)
	}
	if err == nil {
		err = q.applyInventoryLocked("a", nil, []string{d})
	}
	q.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	q.pg.close()
	if raw, err := os.ReadFile(state); err != nil || !bytes.Equal(raw, original) {
		t.Fatal("legacy JSON must remain untouched", err)
	}
	if _, err := openQueue(state); err == nil {
		t.Fatal("silently reverted to the stale JSON file")
	}
	q = load()
	req := httptest.NewRequest(http.MethodGet, "/backup", nil)
	req.Header.Set("Authorization", "Bearer admin")
	w := httptest.NewRecorder()
	q.api("admin", "worker").ServeHTTP(w, req)
	var backup database
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &backup) != nil {
		t.Fatal("cannot read JSON backup from PostgreSQL", w.Code)
	}
	if backup.StorageKey != legacy.StorageKey || backup.Settings.Name != "changed" || len(backup.Files) != 1 ||
		backup.Files[0].Name != "new.txt" || !slices.Equal(backup.Blobs[d].Holders, []string{"b", "c"}) {
		t.Fatal("backup after restart did not include committed file, replica and settings changes")
	}
}

func TestPostgresTasksTable(t *testing.T) {
	dsn := postgresTestURL(t)
	state := filepath.Join(t.TempDir(), "jobs.json")
	load := func() *queue {
		t.Helper()
		q, err := openQueueWithDatabase(state, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(q.pg.close)
		return q
	}
	q := load()
	// Every change must read back as it is in memory.
	step := func(change func(jobs []Job) []Job) {
		t.Helper()
		db := q.database
		db.Jobs = change(slices.Clone(q.Jobs))
		if err := q.save(db); err != nil {
			t.Fatal(err)
		}
		var got []Job
		written(q)
		if err := pgx.BeginFunc(t.Context(), q.pg.conn, func(tx pgx.Tx) (err error) {
			got, err = readJobs(t.Context(), tx)
			return
		}); err != nil {
			t.Fatal(err)
		}
		want, _ := json.Marshal(q.Jobs)
		if b, _ := json.Marshal(got); !bytes.Equal(b, want) {
			t.Fatalf("PostgreSQL has %s instead of %s", b, want)
		}
	}
	step(func(jobs []Job) []Job {
		for i := range 600 {
			jobs = append(jobs, Job{ID: fmt.Sprint("job", i), State: "pending", Task: Task{Env: map[string]string{"A": "\x00"}}})
		}
		return jobs
	})
	step(func(jobs []Job) []Job { jobs[300].State = "done"; return jobs })
	q.Settings.Onboarded = true // a restart sets it once a task is done
	step(func(jobs []Job) []Job {
		return append(slices.Delete(jobs, 0, 10), Job{ID: "last", State: "pending"})
	})
	step(func(jobs []Job) []Job { jobs[5].Env = map[string]string{"A": "b"}; return jobs })
	want, _ := json.Marshal(q.database)
	q.pg.close()

	// The layout of version 1: tasks inside the payload.
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	core := q.database
	core.Files, core.Blobs = nil, nil
	payload, _ := json.Marshal(core)
	if _, err := conn.Exec(t.Context(), "UPDATE orbita_state SET version=1, payload=$1", payload); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(t.Context(), "DROP TABLE orbita_outputs, orbita_jobs"); err != nil {
		t.Fatal(err)
	}
	conn.Close(t.Context())
	for range 2 { // the migration, then an ordinary start
		q = load()
		if got, _ := json.Marshal(q.database); !bytes.Equal(got, want) {
			i := 0
			for i < min(len(got), len(want)) && got[i] == want[i] {
				i++
			}
			t.Fatalf("the state changed on migration: %.200s instead of %.200s", got[i:], want[i:])
		}
		q.pg.close()
	}
}

// Files of a connected bucket keep their place in it; a database made before
// they existed gets the column.
func TestPostgresSource(t *testing.T) {
	dsn, file := postgresTestURL(t), filepath.Join(t.TempDir(), "jobs.json")
	q, err := openQueueWithDatabase(file, dsn)
	if err != nil {
		t.Fatal(err)
	}
	written(q)
	if _, err := q.pg.conn.Exec(t.Context(), "ALTER TABLE orbita_files DROP COLUMN remote"); err != nil {
		t.Fatal(err)
	}
	q.pg.close()
	if q, err = openQueueWithDatabase(file, dsn); err != nil {
		t.Fatal(err)
	}
	s := S3Target{ID: "s", Read: true, NoStore: true, Folder: "Архив", Endpoint: "https://s3.example.com", Bucket: "b"}
	q.Lock()
	db := q.database
	db.S3Targets = []S3Target{s}
	objects := []s3Object{{Key: "x/y.bin", ETag: `"e"`, Size: 7}}
	q.listSource(&db, s, objects, s.prepare(objects), nil, true, time.Now())
	err = q.save(db)
	q.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	q.pg.close()
	if q, err = openQueueWithDatabase(file, dsn); err != nil {
		t.Fatal(err)
	}
	defer q.pg.close()
	if len(q.Files) != 1 || q.Files[0].Name != "Архив/x/y.bin" || q.Files[0].Remote == nil || *q.Files[0].Remote != (RemoteObject{"s", "x/y.bin", "e"}) || len(q.S3Targets) != 1 {
		t.Fatal(q.Files, q.S3Targets)
	}
}
