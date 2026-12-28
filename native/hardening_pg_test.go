package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// The key of the storage goes in and out of the seal in the same database.
func TestPostgresSealsTheStorageKey(t *testing.T) {
	dsn := postgresTestURL(t)
	master, next := strings.Repeat("m", 40), strings.Repeat("n", 40)
	file := filepath.Join(stateDir(t), "jobs.json")
	want := ""
	open := func(now, old string) (*queue, error) {
		t.Setenv("ORBITA_MASTER_KEY", now)
		t.Setenv("ORBITA_MASTER_KEY_OLD", old)
		return openQueueWithDatabase(file, dsn)
	}
	step := func(name, now, old string, version int) {
		t.Helper()
		q, err := open(now, old)
		if err != nil {
			t.Fatal(name, err)
		}
		if want == "" {
			want = q.StorageKey
		}
		if q.StorageKey != want {
			t.Fatal(name, "another key")
		}
		if err := q.openSecrets("administrator"); err != nil {
			t.Fatal(name, err)
		}
		db := q.database
		db.Settings.Name = name // an ordinary write keeps the key as it lies
		if err := q.save(db); err != nil {
			t.Fatal(name, err)
		}
		q.pg.close()
		conn, err := pgx.Connect(t.Context(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(t.Context())
		var got int
		var payload []byte
		if err := conn.QueryRow(t.Context(), "SELECT version,payload FROM orbita_state").Scan(&got, &payload); err != nil {
			t.Fatal(err)
		}
		if got != version || strings.Contains(string(payload), want) == (version == postgresSealed) || !strings.Contains(string(payload), name) {
			t.Fatalf("%s: version %d", name, got)
		}
	}
	step("plain", "", "", postgresVersion)
	step("sealed", master, "", postgresSealed)
	step("again", master, "", postgresSealed)
	if _, err := open("", ""); err == nil {
		t.Fatal("opened without the master key")
	}
	if _, err := open(next, ""); err == nil {
		t.Fatal("opened with another key")
	}
	step("changed", next, master, postgresSealed)
	step("back", "", next, postgresVersion)
}
