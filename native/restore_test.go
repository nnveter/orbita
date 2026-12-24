package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type dbStand struct {
	t *testing.T
	k *keeper
	o keepOrder
}

// newDBStand is a real server under a keeper, without a Main.
func newDBStand(t *testing.T, engine, version string, mib int) *dbStand {
	t.Helper()
	dockerTest(t)
	old := workRoot
	workRoot = t.TempDir()
	t.Cleanup(func() { workRoot = old })
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	s := &dbStand{t: t, k: newKeeper("", "", Node{}, func() *hoster { return nil })}
	s.o = keepOrder{ID: "test-" + randomID(), Kind: "db", Name: "test", DB: &dbOrder{Engine: engine, Version: version, Bind: "device", User: "app", DB: "app", Password: randomID(), MiB: mib, DiskMiB: 512, Port: port, Rev: 1}}
	t.Cleanup(func() {
		exec.Command("docker", "rm", "-f", dbBox(s.o.ID), dbBox(s.o.ID)+"-load").Run()
		exec.Command("docker", "volume", "rm", "-f", dbBox(s.o.ID), dbBefore(s.o.ID)).Run()
	})
	s.up()
	return s
}

// up is what the agent does for a database after its start.
func (s *dbStand) up() {
	s.t.Helper()
	it := &keptItem{}
	for start := time.Now(); time.Since(start) < 3*time.Minute; time.Sleep(300 * time.Millisecond) {
		if st := s.k.tend(s.t.Context(), it, s.o); st.State == "running" && it.tidy {
			return
		} else if st.State == "error" {
			s.t.Log(st.Error)
		}
	}
	s.t.Fatal("the database did not start")
}

func (s *dbStand) sql(text string) string {
	s.t.Helper()
	env, cli := "PGPASSWORD", []string{"psql", "-X", "-h", "127.0.0.1", "-U", "app", "-d", "app", "-v", "ON_ERROR_STOP=1", "-tAc", text}
	if s.o.DB.Engine == "mysql" {
		env, cli = "MYSQL_PWD", []string{"mysql", "-uroot", "app", "-Ne", text}
	}
	if s.o.DB.Engine == "redis" {
		env, cli = "REDISCLI_AUTH", append([]string{"redis-cli"}, strings.Fields(text)...)
	}
	out, err := dockerRun(s.t.Context(), []string{env + "=" + s.o.DB.Password}, append([]string{"exec", "-e", env, dbBox(s.o.ID)}, cli...)...)
	if err != nil {
		s.t.Fatal(text, "\n", out)
	}
	return strings.Join(strings.Fields(out), " ")
}

func (s *dbStand) dump() []byte {
	s.t.Helper()
	var b bytes.Buffer
	if err := s.k.dumpDB(s.t.Context(), s.o, &b); err != nil {
		s.t.Fatal(err)
	}
	return b.Bytes()
}

func (s *dbStand) clean() {
	s.t.Helper()
	if v := output(10*time.Second, "docker", "volume", "ls", "-q", "--filter", "name="+dbBefore(s.o.ID)); v != "" {
		s.t.Error("the state put aside stays:", v)
	}
}

// died is a death of the agent in the middle of a restore: nothing is undone,
// a new agent finds everything as it was left.
type died struct{}

func (s *dbStand) die(step string, copy []byte) {
	s.t.Helper()
	func() {
		defer func() {
			if _, ok := recover().(died); !ok {
				s.t.Error("the restore did not reach", step)
			}
		}()
		s.k.trouble = func(at string) error {
			if at == step {
				panic(died{})
			}
			return nil
		}
		s.k.loadDB(s.t.Context(), s.o, bytes.NewReader(copy))
	}()
	s.k = newKeeper("", "", Node{}, func() *hoster { return nil })
}

func TestRestoreMySQL(t *testing.T) {
	if os.Getenv("ORBITA_DOCKER_MYSQL") != "1" {
		t.Skip("a large image: set ORBITA_DOCKER_MYSQL=1")
	}
	s := newDBStand(t, "mysql", "8.0", 768)
	s.sql("CREATE TABLE a(v INT); INSERT INTO a VALUES (11); CREATE VIEW va AS SELECT v*2 AS d FROM a; CREATE TRIGGER ta BEFORE INSERT ON a FOR EACH ROW SET NEW.v=NEW.v+1; CREATE PROCEDURE pa() SELECT 5; CREATE DATABASE other; CREATE TABLE other.o(v INT); INSERT INTO other.o VALUES (7); CREATE USER extra IDENTIFIED BY 'p'")
	copy := s.dump()
	s.sql("UPDATE a SET v=22; CREATE TABLE b(v INT); INSERT INTO b VALUES (33)")
	before := func(when string) {
		t.Helper()
		if got := s.sql("SELECT (SELECT v FROM a),(SELECT v FROM b),(SELECT d FROM va),(SELECT v FROM other.o),(SELECT COUNT(*) FROM mysql.user WHERE user='extra')"); got != "22 33 44 7 1" {
			t.Fatal(when+":", got)
		}
		s.clean()
	}
	if err := s.k.loadDB(t.Context(), s.o, bytes.NewReader(copy[:len(copy)/2])); err == nil {
		t.Fatal("half a copy was taken")
	}
	before("half a copy")
	s.k.trouble = func(string) error { return errors.New("disk is gone") }
	if err := s.k.loadDB(t.Context(), s.o, bytes.NewReader(copy)); err == nil || !strings.Contains(err.Error(), "disk is gone") {
		t.Fatal(err)
	}
	before("an error of the last import")
	s.die("import", copy)
	s.up()
	before("the agent restarted during the last import")
	// The way back is itself broken off: it starts again.
	s.die("import", copy)
	exec.Command("docker", "rm", "-f", dbBox(s.o.ID)).Run()
	if err := s.k.inVolumes(t.Context(), s.o, "rm -rf /data/app /data/mysql.ibd"); err != nil {
		t.Fatal(err)
	}
	s.up()
	before("the way back was broken off")
	if err := s.k.loadDB(t.Context(), s.o, bytes.NewReader(copy)); err != nil {
		t.Fatal(err)
	}
	if got := s.sql("SELECT (SELECT v FROM a),(SELECT d FROM va),(SELECT v FROM other.o),(SELECT COUNT(*) FROM mysql.user WHERE user='extra'),(SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='app' AND table_name='b')"); got != "11 22 7 1 0" {
		t.Fatal("after a good restore:", got)
	}
	s.sql("INSERT INTO a VALUES (1)")
	if got := s.sql("SELECT SUM(v) FROM a; CALL pa()"); got != "13 5" {
		t.Fatal("the trigger or the procedure is lost:", got)
	}
	s.clean()
	s.up()
}

func TestRestorePostgres(t *testing.T) {
	s := newDBStand(t, "postgres", "17", 256)
	s.sql("CREATE TABLE a(v INT); INSERT INTO a VALUES (11); CREATE VIEW va AS SELECT v*2 AS d FROM a; ALTER DATABASE app SET statement_timeout='77s'")
	copy := s.dump()
	s.sql("UPDATE a SET v=22; CREATE TABLE b(v INT); INSERT INTO b VALUES (33); CREATE SCHEMA later; CREATE TABLE later.x(v INT); CREATE VIEW vb AS SELECT a.v FROM a, b; CREATE FUNCTION f() RETURNS INT LANGUAGE sql AS 'SELECT 1'")
	before := func(when string) {
		t.Helper()
		if got := s.sql("SELECT (SELECT v FROM a),(SELECT v FROM b),(SELECT v FROM vb),(SELECT count(*) FROM pg_database WHERE datname LIKE 'orbita_restore%'),(SELECT datallowconn FROM pg_database WHERE datname='app')"); got != "22|33|22|0|t" {
			t.Fatal(when+":", got)
		}
	}
	if err := s.k.loadDB(t.Context(), s.o, bytes.NewReader(copy[:len(copy)/2])); err == nil {
		t.Fatal("half a copy was taken")
	}
	before("half a copy")
	s.k.trouble = func(string) error { return errors.New("no login") }
	if err := s.k.loadDB(t.Context(), s.o, bytes.NewReader(copy)); err == nil {
		t.Fatal("no error")
	}
	before("an error after the switch")
	s.k.trouble = nil
	// The agent dies when the database is closed, before the names change.
	if err := s.k.psql(t.Context(), s.o, `CREATE DATABASE "`+pgNew+`"; ALTER DATABASE app ALLOW_CONNECTIONS false;`); err != nil {
		t.Fatal(err)
	}
	s.up()
	before("the agent restarted before the switch")
	// An application holds connections and comes back at once.
	busy, stop := context.WithCancel(t.Context())
	defer stop()
	for range 3 {
		go func() {
			for busy.Err() == nil {
				exec.CommandContext(busy, "docker", "exec", dbBox(s.o.ID), "psql", "-U", "app", "-d", "app", "-c", "SELECT pg_sleep(30)").Run()
			}
		}()
	}
	time.Sleep(time.Second)
	if err := s.k.loadDB(t.Context(), s.o, bytes.NewReader(copy)); err != nil {
		t.Fatal(err)
	}
	stop()
	after := func(when string) {
		t.Helper()
		if got := s.sql("SELECT (SELECT v FROM a),(SELECT d FROM va),(SELECT count(*) FROM pg_class WHERE relname IN ('b','vb','x')),(SELECT count(*) FROM pg_namespace WHERE nspname='later'),(SELECT count(*) FROM pg_proc WHERE proname='f'),current_setting('statement_timeout'),(SELECT count(*) FROM pg_database WHERE datname LIKE 'orbita_restore%')"); got != "11|22|0|0|0|77s|0" {
			t.Fatal(when+":", got)
		}
	}
	after("a good restore")
	s.sql("UPDATE a SET v=44")
	s.die("switched", copy)
	s.up()
	after("the agent restarted after the switch")
}

func TestRestoreRedis(t *testing.T) {
	s := newDBStand(t, "redis", "7.4", 64)
	s.sql("SET k first")
	copy := s.dump()
	s.sql("SET k second")
	s.sql("SET late 1")
	if err := s.k.loadDB(t.Context(), s.o, bytes.NewReader(copy[:len(copy)/2])); err == nil {
		t.Fatal("half a copy was taken")
	}
	// Everything is put aside and the data are half changed when the agent dies.
	box := dbBox(s.o.ID)
	func() {
		defer func() { recover() }()
		s.k.replaceData(t.Context(), s.o, func() error {
			if err := s.k.inVolumes(t.Context(), s.o, "rm -rf /data/*"); err != nil {
				t.Error(err)
			}
			panic(died{})
		})
	}()
	if output(10*time.Second, "docker", "ps", "-q", "--filter", "name="+box) != "" {
		t.Fatal("the server works during a restore")
	}
	s.up()
	if got := s.sql("GET k") + s.sql("GET late"); got != "second1" {
		t.Fatal("after a restart:", got)
	}
	if err := s.k.loadDB(t.Context(), s.o, bytes.NewReader(copy)); err != nil {
		t.Fatal(err)
	}
	if got := s.sql("GET k") + s.sql("EXISTS late"); got != "first0" {
		t.Fatal("after a good restore:", got)
	}
	s.clean()
}

// A restore of a disk that broke off between its two renames.
func TestDiskRestoreBrokenOff(t *testing.T) {
	old := workRoot
	workRoot = t.TempDir()
	defer func() { workRoot = old }()
	dir := diskDir("d")
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("data"), 0o644)
	if err := os.Rename(dir, dir+".before"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(diskDir("d"), "a.txt")); string(b) != "data" {
		t.Fatal(fmt.Sprintf("%q", b))
	}
}
