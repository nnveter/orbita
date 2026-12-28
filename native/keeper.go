package main

// The device side of disks and managed databases.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

type keeper struct {
	// trouble lets a test break a restore at a named step.
	trouble   func(step string) error
	base, key string
	node      Node
	hoster    func() *hoster
	mu        sync.Mutex
	items     map[string]*keptItem
	// finished operations whose report has not arrived yet.
	reports map[string]map[string]any
}

type keptItem struct {
	tidy  bool // looked for traces of a broken-off restore
	order keepOrder
	busy  string // ID of the running operation
	rev   int    // of the running container
	wake  chan struct{}
	stop  context.CancelFunc
	used  int
	at    time.Time // of the last measurement
	full  bool
}

func newKeeper(base, key string, node Node, h func() *hoster) *keeper {
	return &keeper{base: base, key: key, node: node, hoster: h, items: map[string]*keptItem{}, reports: map[string]map[string]any{}}
}

// diskSwap is held while the folder of a disk is replaced.
var diskSwap sync.Mutex

func diskDir(id string) string {
	diskSwap.Lock()
	defer diskSwap.Unlock()
	dir := filepath.Join(workDir("volumes"), "disk-"+id)
	// A restore broken off between its two renames: the folder is gone, the
	// files it was to replace lie next to it.
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		os.Rename(dir+".before", dir)
	}
	os.MkdirAll(dir, 0o755)
	return dir
}
func dbBox(id string) string { return "orbita-db-" + strings.ToLower(id) }

// follow takes the current wishes of Main.
func (k *keeper) follow(orders []keepOrder) {
	k.mu.Lock()
	defer k.mu.Unlock()
	seen := map[string]bool{}
	for _, o := range orders {
		seen[o.ID] = true
		it := k.items[o.ID]
		if it == nil {
			ctx, cancel := context.WithCancel(context.Background())
			it = &keptItem{order: o, wake: make(chan struct{}, 1), stop: cancel}
			k.items[o.ID] = it
			go k.work(ctx, it)
			continue
		}
		it.order = o
		select {
		case it.wake <- struct{}{}:
		default:
		}
	}
	for id, it := range k.items {
		if !seen[id] {
			it.stop()
			delete(k.items, id)
		}
	}
}

func (k *keeper) call(ctx context.Context, method, what string, v url.Values, body io.Reader, size int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, k.base+"/keep/"+what+"?"+v.Encode(), body)
	if err != nil {
		return nil, err
	}
	if size >= 0 {
		req.ContentLength = size
	}
	req.Header.Set("Authorization", "Bearer "+k.key)
	req.Header.Set("X-Orbita-Name", k.node.Name)
	req.Header.Set("X-Orbita-Session", k.node.Session)
	resp, err := streamClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		resp.Body.Close()
		return nil, errors.New(strings.TrimSpace(string(msg)))
	}
	return resp, nil
}

func (k *keeper) report(id string, x any) error {
	b, _ := json.Marshal(x)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	resp, err := k.call(ctx, "POST", "report", url.Values{"id": {id}}, bytes.NewReader(b), int64(len(b)))
	if err == nil {
		resp.Body.Close()
	}
	return err
}

func (k *keeper) work(ctx context.Context, it *keptItem) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	var last string
	var told time.Time
	for {
		k.mu.Lock()
		o := it.order
		late := k.reports[o.ID]
		k.mu.Unlock()
		if late != nil && k.report(o.ID, late) == nil {
			k.mu.Lock()
			delete(k.reports, o.ID)
			k.mu.Unlock()
			late = nil
		}
		st := k.tend(ctx, it, o)
		if o.Op != nil && late == nil && it.busy != o.Op.ID && (o.Kind == "disk" || st.State == "running" || o.Op.Kind == "wipe") {
			it.busy = o.Op.ID
			st.Working = o.Op.Kind
			k.report(o.ID, st)
			file, size, err := k.do(ctx, it, o)
			res := map[string]any{"Op": o.Op.ID, "File": file, "Size": size}
			if err != nil {
				res["Failed"] = clipName(err.Error(), 1000)
				log.Printf("keep: %s of %s: %v", o.Op.Kind, o.Name, err)
			}
			if k.report(o.ID, res) != nil {
				k.mu.Lock()
				k.reports[o.ID] = res // Main is away: it hears about it later
				k.mu.Unlock()
			}
			st.Working = ""
			last = ""
		}
		if b, _ := json.Marshal(st); string(b) != last || time.Since(told) > time.Minute {
			if k.report(o.ID, st) == nil {
				last, told = string(b), time.Now()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-it.wake:
			select { // orders repeat every few seconds; do not spin
			case <-time.After(time.Second):
			case <-ctx.Done():
				return
			}
		}
	}
}

// tend keeps a database running and measures what is taken.
func (k *keeper) tend(ctx context.Context, it *keptItem, o keepOrder) keepState {
	st := keepState{State: "running"}
	if o.Kind == "disk" {
		dir := diskDir(o.ID)
		if time.Since(it.at) > time.Minute {
			it.used, it.at = int(dirMiB(dir)+0.5), time.Now()
		}
		st.UsedMiB = it.used
		h := k.hoster()
		over := it.used > o.MiB+o.MiB/10+1
		if over != it.full && h != nil {
			it.full = over
			h.blockDisk(o.ID, over)
		}
		switch {
		case over:
			st.State, st.Error = "error", fmt.Sprintf("занято %s при размере %s: приложение остановлено, чтобы не заполнить устройство. Увеличьте диск", gibText(it.used), gibText(o.MiB))
		case it.used > o.MiB:
			st.Error = "диск заполнен, увеличьте его"
		case it.used*10 > o.MiB*9:
			st.Error = "диск почти заполнен"
		}
		return st
	}
	if o.Op != nil && o.Op.Kind == "wipe" {
		return st
	}
	d := *o.DB
	if d.Stopped {
		exec.CommandContext(ctx, "docker", "stop", "-t", "30", dbBox(o.ID)).Run()
		return keepState{State: "stopped", UsedMiB: it.used}
	}
	addr, err := k.ensureDB(ctx, it, o)
	if err != nil {
		return keepState{State: "error", Error: clipName(err.Error(), 500), Log: k.dbLog(o.ID)}
	}
	st.Addr, st.Version = addr, d.Engine+" "+d.Version
	if !k.dbReady(ctx, o) {
		st.State = "starting"
	} else if !it.tidy {
		if err := k.tidyDB(ctx, o); err != nil {
			return keepState{State: "error", Error: clipName(err.Error(), 500), Log: k.dbLog(o.ID)}
		}
		it.tidy = true
	} else if time.Since(it.at) > time.Minute {
		it.at = time.Now()
		var n int
		fmt.Sscan(output(30*time.Second, "docker", "exec", dbBox(o.ID), "du", "-sm", dbData(d.Engine)), &n)
		it.used = n
	}
	st.UsedMiB = it.used
	if it.used > d.DiskMiB {
		st.Error = "база заняла больше отведённого места: " + gibText(it.used) + " из " + gibText(d.DiskMiB)
	}
	st.Log = k.dbLog(o.ID)
	return st
}

func (k *keeper) dbLog(id string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b, _ := exec.CommandContext(ctx, "docker", "logs", "--tail", "100", dbBox(id)).CombinedOutput()
	return clip(string(b), 12<<10)
}

func dbImage(engine, version string) string {
	if engine == "postgres" || engine == "redis" {
		return engine + ":" + version + "-alpine"
	}
	return engine + ":" + version
}

func dbData(engine string) string {
	return map[string]string{"postgres": "/orbita-data", "mysql": "/var/lib/mysql", "redis": "/data"}[engine]
}

var dockerDesktop = sync.OnceValue(func() bool {
	return strings.Contains(output(10*time.Second, "docker", "info", "--format", "{{.OperatingSystem}}"), "Docker Desktop")
})

// bindOf turns the wish into an address of this device, and tells which one
// to use to reach the database.
func bindOf(bind string) (listen, host string, err error) {
	switch bind {
	case "device":
		return "127.0.0.1", "127.0.0.1", nil
	case "bridge":
		if dockerDesktop() { // containers reach the computer itself
			return "127.0.0.1", "host.docker.internal", nil
		}
		gw := output(10*time.Second, "docker", "network", "inspect", "bridge", "--format", "{{(index .IPAM.Config 0).Gateway}}")
		if gw == "" {
			return "", "", errors.New("не найден адрес моста Docker")
		}
		return gw, gw, nil
	}
	return bind, bind, nil
}

// dbRunArgs starts the server; passwords go through the environment of the
// docker client, not its command line.
//
// With listen "" the server is for a restore: nobody else reaches it, and its
// label tells ensureDB that it is not the working one.
func dbRunArgs(o keepOrder, listen string) (args, env []string) {
	d := *o.DB
	args = []string{"run", "-d", "--name", dbBox(o.ID), "--label", "orbita.db=" + o.ID}
	if listen == "" {
		args = append(args, "--label", "orbita.rev=restore", "--network", "none")
	} else {
		args = append(args, "--label", fmt.Sprintf("orbita.rev=%d", d.Rev), "--restart", "unless-stopped", "-p", fmt.Sprintf("%s:%d:%d", listen, d.Port, dbPorts[d.Engine]))
	}
	args = append(args, "--memory", fmt.Sprintf("%dm", d.MiB), "--memory-swap", fmt.Sprintf("%dm", d.MiB), "--pids-limit", "2048", "--log-opt", "max-size=10m", "--log-opt", "max-file=2",
		"-v", dbBox(o.ID)+":"+dbData(d.Engine))
	if d.CPU > 0 {
		args = append(args, "--cpus", fmt.Sprint(d.CPU))
	}
	secret := func(name string) {
		args = append(args, "-e", name)
		env = append(env, name+"="+d.Password)
	}
	switch d.Engine {
	case "postgres":
		secret("POSTGRES_PASSWORD")
		args = append(args, "-e", "POSTGRES_USER="+d.User, "-e", "POSTGRES_DB="+d.DB, "-e", "PGDATA=/orbita-data/pgdata", "--shm-size", fmt.Sprintf("%dm", max(64, d.MiB/4)),
			dbImage(d.Engine, d.Version), "-c", fmt.Sprintf("shared_buffers=%dMB", max(16, d.MiB/4)))
	case "mysql":
		secret("MYSQL_ROOT_PASSWORD")
		secret("MYSQL_PASSWORD")
		args = append(args, "-e", "MYSQL_USER="+d.User, "-e", "MYSQL_DATABASE="+d.DB, dbImage(d.Engine, d.Version), fmt.Sprintf("--innodb-buffer-pool-size=%dM", max(64, d.MiB/3)), "--performance-schema=OFF")
	case "redis":
		secret("REDIS_PASSWORD")
		args = append(args, dbImage(d.Engine, d.Version), "sh", "-c", fmt.Sprintf(`exec redis-server --appendonly yes --maxmemory %dmb --requirepass "$REDIS_PASSWORD"`, d.MiB*3/4))
	}
	return args, env
}

func dockerRun(ctx context.Context, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = append(cleanEnviron(), env...)
	b, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(b))
	if err != nil {
		// Docker ends its errors with an advice that explains nothing.
		why, _, _ := strings.Cut(text, "\n\nRun 'docker")
		return text, fmt.Errorf("%s (%w)", lastLine(why), err)
	}
	return text, nil
}

// ensureDB makes the container match the order. The data live in a volume,
// so a container may be replaced at any time.
func (k *keeper) ensureDB(ctx context.Context, it *keptItem, o keepOrder) (string, error) {
	d := *o.DB
	if dbVersions[d.Engine] == nil {
		return "", errors.New("неизвестный тип базы")
	}
	listen, host, err := bindOf(d.Bind)
	if err != nil {
		return "", err
	}
	// A busy Docker that gives no answer must not look like a missing server.
	look, cancelLook := context.WithTimeout(ctx, time.Minute)
	defer cancelLook()
	state, err := dockerRun(look, nil, "container", "inspect", "--format", `{{.State.Status}} {{index .Config.Labels "orbita.rev"}}`, dbBox(o.ID))
	if err != nil {
		if !strings.Contains(strings.ToLower(state), "no such container") {
			return host, fmt.Errorf("Docker не отвечает: %w", err)
		}
		state = ""
	}
	if state == fmt.Sprintf("running %d", d.Rev) {
		return host, nil
	}
	if strings.HasPrefix(state, "restarting") && strings.HasSuffix(state, fmt.Sprintf(" %d", d.Rev)) {
		return host, errors.New("сервер базы не запускается: " + lastLine(k.dbLog(o.ID)))
	}
	pull, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	image := dbImage(d.Engine, d.Version)
	if exec.CommandContext(ctx, "docker", "image", "inspect", image).Run() != nil {
		if _, err := dockerRun(pull, nil, "pull", "-q", image); err != nil {
			return host, fmt.Errorf("образ %s не загружен: %w", image, err)
		}
	}
	if state != "" {
		exec.CommandContext(ctx, "docker", "stop", "-t", "60", dbBox(o.ID)).Run()
		dockerRun(ctx, nil, "rm", "-f", dbBox(o.ID))
	}
	// A restore that never came to its end is undone before anyone connects.
	if err := k.undoRestore(ctx, o); err != nil {
		return host, err
	}
	args, env := dbRunArgs(o, listen)
	if _, err := dockerRun(ctx, env, args...); err != nil {
		dockerRun(ctx, nil, "rm", "-f", dbBox(o.ID))
		return host, err
	}
	log.Printf("keep: started database %s (%s)", o.Name, image)
	return host, nil
}

func (k *keeper) dbReady(ctx context.Context, o keepOrder) bool {
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	d := *o.DB
	var args, env []string
	switch d.Engine {
	case "postgres": // over TCP: the server of the first setup has no port
		args = []string{"exec", dbBox(o.ID), "pg_isready", "-q", "-h", "127.0.0.1", "-U", d.User, "-d", d.DB}
	case "mysql":
		args, env = []string{"exec", "-e", "MYSQL_PWD", dbBox(o.ID), "mysql", "-h127.0.0.1", "-u" + d.User, "-e", "SELECT 1", d.DB}, []string{"MYSQL_PWD=" + d.Password}
	case "redis":
		args, env = []string{"exec", "-e", "REDISCLI_AUTH", dbBox(o.ID), "redis-cli", "ping"}, []string{"REDISCLI_AUTH=" + d.Password}
	}
	text, err := dockerRun(c, env, args...)
	return err == nil && (d.Engine != "redis" || strings.Contains(text, "PONG"))
}

/* Operations */

func (k *keeper) do(ctx context.Context, it *keptItem, o keepOrder) (file string, size int64, err error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Hour)
	defer cancel()
	op := *o.Op
	if o.Kind == "disk" && !op.Live {
		if h := k.hoster(); h != nil {
			resume, err := h.pauseDisk(ctx, o.ID)
			if err != nil {
				return "", 0, err
			}
			defer resume()
		}
	}
	it.at = time.Time{} // measure again
	switch op.Kind {
	case "backup":
		r, w := io.Pipe()
		go func() {
			var err error
			if o.Kind == "disk" {
				err = packFolder(w, diskDir(o.ID))
			} else {
				err = k.dumpDB(ctx, o, w)
			}
			w.CloseWithError(err)
		}()
		// An error of the pipe breaks the upload, so half a copy is never
		// taken for a whole one.
		resp, err := k.call(ctx, "POST", "put", url.Values{"id": {o.ID}, "op": {op.ID}}, r, -1)
		r.CloseWithError(errors.New("отправка прервана"))
		if err != nil {
			return "", 0, err
		}
		defer resp.Body.Close()
		var f remoteFile
		err = json.NewDecoder(resp.Body).Decode(&f)
		return f.ID, f.Size, err
	case "restore":
		resp, err := k.call(ctx, "GET", "get", url.Values{"id": {o.ID}, "op": {op.ID}}, nil, 0)
		if err != nil {
			return "", 0, err
		}
		defer resp.Body.Close()
		if o.Kind == "disk" {
			return "", 0, restoreFolder(resp.Body, diskDir(o.ID))
		}
		return "", 0, k.loadDB(ctx, o, resp.Body)
	case "wipe":
		if o.Kind == "disk" {
			return "", 0, os.RemoveAll(diskDir(o.ID))
		}
		dockerRun(ctx, nil, "rm", "-f", dbBox(o.ID), dbBox(o.ID)+"-load")
		_, err := dockerRun(ctx, nil, "volume", "rm", "-f", dbBox(o.ID), dbBefore(o.ID))
		return "", 0, err
	case "password":
		return "", 0, k.changePassword(ctx, o, op.Password)
	}
	return "", 0, errors.New("агент не поддерживает операцию " + op.Kind)
}

func (k *keeper) dbExec(ctx context.Context, o keepOrder, in io.Reader, out io.Writer, env []string, args ...string) error {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = append(cleanEnviron(), env...)
	var errs bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, &errs
	if err := cmd.Run(); err != nil {
		if text := lastLine(errs.String()); text != "" {
			return fmt.Errorf("%s (%w)", text, err)
		}
		return err
	}
	return nil
}

func (k *keeper) dumpDB(ctx context.Context, o keepOrder, w io.Writer) error {
	d, box := *o.DB, dbBox(o.ID)
	switch d.Engine {
	case "postgres":
		return k.dbExec(ctx, o, nil, w, nil, "exec", box, "pg_dump", "-U", d.User, "-Fc", "--no-owner", d.DB)
	case "mysql":
		return k.dbExec(ctx, o, nil, w, []string{"MYSQL_PWD=" + d.Password}, "exec", "-e", "MYSQL_PWD", box, "mysqldump", "-uroot", "--single-transaction", "--routines", "--triggers", "--no-tablespaces", "--set-gtid-purged=OFF", d.DB)
	case "redis":
		if err := k.dbExec(ctx, o, nil, io.Discard, []string{"REDISCLI_AUTH=" + d.Password}, "exec", "-e", "REDISCLI_AUTH", box, "redis-cli", "SAVE"); err != nil {
			return err
		}
		return k.dbExec(ctx, o, nil, w, nil, "exec", box, "cat", "/data/dump.rdb")
	}
	return errors.New("неизвестный тип базы")
}

/* Restoring a database

The state before a restore stays whole until the copy has proved itself.
PostgreSQL gets the copy in a new database, and two names change in one
transaction. MySQL and Redis cannot do that, so their files are put aside
first, in a volume of their own; the mark "done" in it means "a restore is
under way, this is what to go back to". Whoever finds the mark, after an
error or after a restart of the device, puts the files back. */

func dbBefore(id string) string { return dbBox(id) + "-before" }

// loadDB replaces the contents of a database with a copy.
func (k *keeper) loadDB(ctx context.Context, o keepOrder, r io.Reader) error {
	switch o.DB.Engine {
	case "postgres":
		return k.loadPostgres(ctx, o, r)
	case "mysql":
		return k.loadMySQL(ctx, o, r)
	case "redis":
		return k.loadRedis(ctx, o, r)
	}
	return errors.New("неизвестный тип базы")
}

const (
	pgNew = "orbita_restore_new"
	pgOld = "orbita_restore_old"
)

// psql runs statements of the administrator of the server.
func (k *keeper) psql(ctx context.Context, o keepOrder, text string) error {
	return k.dbExec(ctx, o, strings.NewReader(text), io.Discard, nil, "exec", "-i", dbBox(o.ID), "psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-U", o.DB.User, "-d", "template1")
}

// tidyDB finishes or undoes what a restore broken off by a restart left in a
// running server. It must not run during a restore.
func (k *keeper) tidyDB(ctx context.Context, o keepOrder) error {
	if o.DB.Engine != "postgres" {
		// The mark is gone, or ensureDB would have gone back.
		dockerRun(ctx, nil, "volume", "rm", "-f", dbBefore(o.ID))
		return nil
	}
	is := func(name string) string { return "EXISTS (SELECT 1 FROM pg_database WHERE datname='" + name + "')" }
	return k.psql(ctx, o, strings.NewReplacer("$DB", o.DB.DB, "$NEW", pgNew, "$OLD", pgOld).Replace(
		`SELECT 'ALTER DATABASE "$OLD" RENAME TO "$DB"' WHERE NOT `+is("$DB")+` AND `+is("$OLD")+` \gexec
SELECT 'ALTER DATABASE "$DB" ALLOW_CONNECTIONS true' FROM pg_database WHERE datname='$DB' AND NOT datallowconn \gexec
SELECT 'DROP DATABASE "'||datname||'" WITH (FORCE)' FROM pg_database WHERE datname IN ('$NEW','$OLD') \gexec
`))
}

func (k *keeper) loadPostgres(ctx context.Context, o keepOrder, r io.Reader) (err error) {
	d, box := *o.DB, dbBox(o.ID)
	if d.DB == pgNew || d.DB == pgOld {
		return errors.New("имя базы занято для восстановления")
	}
	if err := k.tidyDB(ctx, o); err != nil {
		return err
	}
	// Whatever happens, the database that is in place opens again.
	defer func() {
		if err != nil {
			late, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if e := k.tidyDB(late, o); e != nil {
				err = fmt.Errorf("%w; прежние данные целы, но база ещё закрыта: %v", err, e)
			}
		}
	}()
	if err := k.psql(ctx, o, `CREATE DATABASE "`+pgNew+`" TEMPLATE template0;`); err != nil {
		return err
	}
	if err := k.dbExec(ctx, o, r, io.Discard, nil, "exec", "-i", box, "pg_restore", "-U", d.User, "-d", pgNew, "--no-owner", "--single-transaction", "--exit-on-error"); err != nil {
		return err
	}
	name := strings.NewReplacer("$DB", d.DB, "$NEW", pgNew, "$OLD", pgOld)
	// Settings of the database are not in the copy; they stay as they are.
	err = k.psql(ctx, o, name.Replace(`ALTER DATABASE "$DB" ALLOW_CONNECTIONS false;
SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname='$DB';
BEGIN;
INSERT INTO pg_db_role_setting SELECT n.oid, s.setrole, s.setconfig FROM pg_db_role_setting s JOIN pg_database o ON o.oid=s.setdatabase JOIN pg_database n ON n.datname='$NEW' WHERE o.datname='$DB';
ALTER DATABASE "$DB" RENAME TO "$OLD";
ALTER DATABASE "$NEW" RENAME TO "$DB";
COMMIT;
`))
	if err != nil {
		return err
	}
	if k.trouble != nil {
		err = k.trouble("switched")
	}
	if err == nil {
		err = k.dbLogin(ctx, o)
	}
	if err != nil {
		// The names change back; the restored database is dropped.
		if e := k.psql(context.WithoutCancel(ctx), o, name.Replace(`ALTER DATABASE "$DB" ALLOW_CONNECTIONS false;
SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname='$DB';
BEGIN;
ALTER DATABASE "$DB" RENAME TO "$NEW";
ALTER DATABASE "$OLD" RENAME TO "$DB";
COMMIT;
`)); e != nil {
			log.Printf("keep: %s: %v", o.Name, e)
		}
		return fmt.Errorf("восстановленная база не открывается: %w", err)
	}
	if e := k.psql(ctx, o, name.Replace(`DROP DATABASE IF EXISTS "$OLD" WITH (FORCE);`)); e != nil {
		log.Printf("keep: %s: the replaced database is dropped later: %v", o.Name, e)
	}
	return nil
}

// dbLogin opens the database the way an application does.
func (k *keeper) dbLogin(ctx context.Context, o keepOrder) error {
	d, box := *o.DB, dbBox(o.ID)
	if d.Engine == "postgres" {
		return k.dbExec(ctx, o, nil, io.Discard, []string{"PGPASSWORD=" + d.Password}, "exec", "-e", "PGPASSWORD", box, "psql", "-X", "-h", "127.0.0.1", "-U", d.User, "-d", d.DB, "-c", "SELECT 1")
	}
	return k.dbExec(ctx, o, nil, io.Discard, []string{"MYSQL_PWD=" + d.Password}, "exec", "-e", "MYSQL_PWD", box, "mysql", "-h127.0.0.1", "-u"+d.User, d.DB, "-e", "SELECT 1")
}

// inVolumes runs a script over the data and the state put aside.
func (k *keeper) inVolumes(ctx context.Context, o keepOrder, script string) error {
	_, err := dockerRun(ctx, nil, "run", "--rm", "--network", "none", "--user", "0", "--entrypoint", "sh", "-v", dbBox(o.ID)+":/data", "-v", dbBefore(o.ID)+":/before",
		dbImage(o.DB.Engine, o.DB.Version), "-ec", script)
	return err
}

// undoRestore goes back to the state put aside, if there is one. The files are
// copied, not moved: broken off, it simply starts again. The server must not
// run.
func (k *keeper) undoRestore(ctx context.Context, o keepOrder) error {
	if o.DB.Engine == "postgres" || exec.CommandContext(ctx, "docker", "volume", "inspect", dbBefore(o.ID)).Run() != nil {
		return nil
	}
	dockerRun(ctx, nil, "rm", "-f", dbBox(o.ID)+"-load")
	if err := k.inVolumes(ctx, o, `[ -f /before/done ] || exit 0; rm -rf /data/* /data/.[!.]*; cp -a /before/state/. /data/; sync; rm /before/done; sync`); err != nil {
		return fmt.Errorf("прежние данные целы и лежат в томе %s, но ещё не возвращены: %w", dbBefore(o.ID), err)
	}
	_, err := dockerRun(ctx, nil, "volume", "rm", "-f", dbBefore(o.ID))
	return err
}

// replaceData stops the server, puts its files aside and lets change work on
// them. An error brings the files back.
func (k *keeper) replaceData(ctx context.Context, o keepOrder, change func() error) error {
	box := dbBox(o.ID)
	late := context.WithoutCancel(ctx)
	// The operation ends when applications can connect again.
	start := func() error {
		if _, err := k.ensureDB(late, nil, o); err != nil {
			return err
		}
		return k.waitDB(late, o)
	}
	back := func(err error) error {
		dockerRun(late, nil, "rm", "-f", box)
		if e := k.undoRestore(late, o); e != nil {
			return fmt.Errorf("%w; %v", err, e)
		}
		if e := start(); e != nil {
			return fmt.Errorf("%w; прежние данные целы, база ещё запускается: %v", err, e)
		}
		return err
	}
	if _, err := dockerRun(ctx, nil, "stop", "-t", "120", box); err != nil {
		return back(err)
	}
	if _, err := dockerRun(ctx, nil, "rm", "-f", box); err != nil {
		return back(err)
	}
	if err := k.inVolumes(ctx, o, `rm -rf /before/* /before/.[!.]*; mkdir /before/state; cp -a /data/. /before/state/; sync; rm -f /before/state/restore.rdb; touch /before/done; sync`); err != nil {
		return back(fmt.Errorf("не хватило места, чтобы отложить прежние данные: %w", err))
	}
	if err := change(); err != nil {
		return back(err)
	}
	// From here on the new data are the ones.
	if err := k.inVolumes(ctx, o, `rm /before/done; sync`); err != nil {
		return back(err)
	}
	dockerRun(late, nil, "volume", "rm", "-f", dbBefore(o.ID))
	if err := start(); err != nil {
		log.Printf("keep: %s: %v", o.Name, err) // tend tells and tries again
	}
	return nil
}

func (k *keeper) loadMySQL(ctx context.Context, o keepOrder, r io.Reader) error {
	d, box := *o.DB, dbBox(o.ID)
	env := []string{"MYSQL_PWD=" + d.Password}
	ask := func(text string) (string, error) {
		var out bytes.Buffer
		err := k.dbExec(ctx, o, strings.NewReader(text), &out, env, "exec", "-i", "-e", "MYSQL_PWD", box, "mysql", "-uroot", "-N")
		return strings.TrimSpace(out.String()), err
	}
	dump, err := os.CreateTemp(workDir("tmp"), "sql-*")
	if err != nil {
		return err
	}
	defer os.Remove(dump.Name())
	defer dump.Close()
	if _, err := io.Copy(dump, r); err != nil {
		return err
	}
	load := func(db string) error {
		if _, err := dump.Seek(0, io.SeekStart); err != nil {
			return err
		}
		return k.dbExec(ctx, o, dump, io.Discard, env, "exec", "-i", "-e", "MYSQL_PWD", box, "mysql", "-uroot", db)
	}
	objects := func(db string) (string, error) {
		return ask("SELECT (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='" + db + "'), (SELECT COUNT(*) FROM information_schema.routines WHERE routine_schema='" + db + "'), (SELECT COUNT(*) FROM information_schema.triggers WHERE trigger_schema='" + db + "');")
	}
	// First into a database of its own while the present one works: a broken
	// copy costs nothing, not even a pause.
	const fresh = "orbita_restore_new"
	drop := "DROP DATABASE IF EXISTS `" + fresh + "`;"
	if _, err := ask(drop + " CREATE DATABASE `" + fresh + "`;"); err != nil {
		return err
	}
	want := ""
	if err = load(fresh); err == nil {
		want, err = objects(fresh)
	}
	if _, e := ask(drop); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return k.replaceData(ctx, o, func() error {
		args, env := dbRunArgs(o, "")
		if _, err := dockerRun(ctx, env, args...); err != nil {
			return err
		}
		if err := k.waitDB(ctx, o); err != nil {
			return err
		}
		if _, err := ask("DROP DATABASE IF EXISTS `" + d.DB + "`; CREATE DATABASE `" + d.DB + "`; GRANT ALL ON `" + d.DB + "`.* TO '" + d.User + "'@'%';"); err != nil {
			return err
		}
		if k.trouble != nil {
			if err := k.trouble("import"); err != nil {
				return err
			}
		}
		if err := load(d.DB); err != nil {
			return err
		}
		if got, err := objects(d.DB); err != nil {
			return err
		} else if got != want {
			return fmt.Errorf("восстановлено не всё: %s вместо %s", got, want)
		}
		if err := k.dbLogin(ctx, o); err != nil {
			return fmt.Errorf("восстановленная база не открывается: %w", err)
		}
		if _, err := dockerRun(ctx, nil, "stop", "-t", "300", box); err != nil {
			return err
		}
		if code := output(10*time.Second, "docker", "inspect", "--format", "{{.State.ExitCode}}", box); code != "0" {
			return errors.New("сервер базы завершился некорректно, код " + code)
		}
		_, err := dockerRun(ctx, nil, "rm", "-f", box)
		return err
	})
}

// waitDB waits for a server that was just started.
func (k *keeper) waitDB(ctx context.Context, o keepOrder) error {
	for start := time.Now(); time.Since(start) < 10*time.Minute && ctx.Err() == nil; time.Sleep(500 * time.Millisecond) {
		if k.dbReady(ctx, o) {
			return nil
		}
		if state := output(10*time.Second, "docker", "inspect", "--format", "{{.State.Status}}", dbBox(o.ID)); state != "running" && state != "created" {
			break
		}
	}
	return errors.New("сервер базы не запустился: " + lastLine(k.dbLog(o.ID)))
}

func (k *keeper) loadRedis(ctx context.Context, o keepOrder, r io.Reader) error {
	box, image := dbBox(o.ID), dbImage(o.DB.Engine, o.DB.Version)
	if err := k.dbExec(ctx, o, r, io.Discard, nil, "run", "--rm", "-i", "-v", box+":/data", image, "sh", "-c", "cat > /data/restore.rdb && redis-check-rdb /data/restore.rdb || { rm -f /data/restore.rdb; exit 1; }"); err != nil {
		return fmt.Errorf("копия не прошла проверку: %w", err)
	}
	return k.replaceData(ctx, o, func() error {
		if err := k.inVolumes(ctx, o, "cd /data; rm -rf appendonlydir dump.rdb; mv restore.rdb dump.rdb"); err != nil {
			return err
		}
		// A server without the journal reads the snapshot and writes a new
		// journal from it.
		tmp := box + "-load"
		dockerRun(ctx, nil, "rm", "-f", tmp)
		if _, err := dockerRun(ctx, nil, "run", "-d", "--name", tmp, "--network", "none", "-v", box+":/data", image, "redis-server", "--appendonly", "no"); err != nil {
			return err
		}
		defer dockerRun(context.WithoutCancel(ctx), nil, "rm", "-f", tmp)
		wait := func(ok func() bool) error {
			for start := time.Now(); time.Since(start) < 20*time.Minute && ctx.Err() == nil; time.Sleep(500 * time.Millisecond) {
				if ok() {
					return nil
				}
				if output(10*time.Second, "docker", "inspect", "--format", "{{.State.Status}}", tmp) != "running" {
					break
				}
			}
			return errors.New("сервер не прочитал копию")
		}
		if err := wait(func() bool {
			text, err := dockerRun(ctx, nil, "exec", tmp, "redis-cli", "CONFIG", "SET", "appendonly", "yes")
			return err == nil && strings.Contains(text, "OK")
		}); err != nil {
			return err
		}
		if err := wait(func() bool {
			text, _ := dockerRun(ctx, nil, "exec", tmp, "redis-cli", "INFO", "persistence")
			return strings.Contains(text, "aof_rewrite_in_progress:0") && strings.Contains(text, "aof_rewrite_scheduled:0") && strings.Contains(text, "aof_enabled:1") && strings.Contains(text, "aof_last_bgrewrite_status:ok")
		}); err != nil {
			return err
		}
		_, err := dockerRun(ctx, nil, "stop", "-t", "120", tmp)
		return err
	})
}

var plainPassword = regexp.MustCompile(`^[A-Za-z0-9]{20,200}$`)

func (k *keeper) changePassword(ctx context.Context, o keepOrder, next string) error {
	d, box := *o.DB, dbBox(o.ID)
	if !plainPassword.MatchString(next) {
		return errors.New("некорректный пароль")
	}
	switch d.Engine {
	case "postgres":
		return k.dbExec(ctx, o, strings.NewReader(`ALTER USER "`+d.User+`" PASSWORD '`+next+`';`), io.Discard, nil, "exec", "-i", box, "psql", "-U", d.User, "-d", d.DB, "-v", "ON_ERROR_STOP=1", "-q")
	case "mysql":
		return k.dbExec(ctx, o, strings.NewReader("ALTER USER '"+d.User+"'@'%' IDENTIFIED BY '"+next+"'; ALTER USER 'root'@'%' IDENTIFIED BY '"+next+"'; ALTER USER 'root'@'localhost' IDENTIFIED BY '"+next+"'; FLUSH PRIVILEGES;"),
			io.Discard, []string{"MYSQL_PWD=" + d.Password}, "exec", "-i", "-e", "MYSQL_PWD", box, "mysql", "-uroot")
	case "redis":
		// The new password works at once; the container follows it when Main
		// sends the next revision.
		return k.dbExec(ctx, o, nil, io.Discard, []string{"REDISCLI_AUTH=" + d.Password, "NEXT=" + next}, "exec", "-e", "REDISCLI_AUTH", "-e", "NEXT", box, "sh", "-c", `redis-cli CONFIG SET requirepass "$NEXT" | grep -q OK`)
	}
	return errors.New("неизвестный тип базы")
}

/* Folders of disks */

// packFolder writes a folder as tar.gz with rights and links.
func packFolder(w io.Writer, dir string) error {
	z := gzip.NewWriter(w)
	t := tar.NewWriter(z)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == "." {
			return nil
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil // gone meanwhile, in a live copy
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() && !info.IsDir() && info.Mode()&fs.ModeSymlink == 0 {
			return nil // sockets and pipes
		}
		link := ""
		if info.Mode()&fs.ModeSymlink != 0 {
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		}
		h, err := tar.FileInfoHeader(info, filepath.ToSlash(link))
		if err != nil {
			return err
		}
		h.Name = filepath.ToSlash(rel)
		if info.IsDir() {
			h.Name += "/"
		}
		if !info.Mode().IsRegular() {
			return t.WriteHeader(h)
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		if err := t.WriteHeader(h); err != nil {
			return err
		}
		n, err := io.Copy(t, io.LimitReader(f, h.Size))
		if err == nil && n < h.Size { // shrank meanwhile
			_, err = io.CopyN(t, zeros{}, h.Size-n)
		}
		return err
	})
	if err != nil {
		return err
	}
	if err := t.Close(); err != nil {
		return err
	}
	return z.Close()
}

type zeros struct{}

func (zeros) Read(b []byte) (int, error) { clear(b); return len(b), nil }

// restoreFolder unpacks a copy next to the folder and swaps them, so a
// broken copy leaves the present files alone. The replaced files stay in
// "NAME.before" until the next restore.
func restoreFolder(r io.Reader, dir string) error {
	next, before := dir+".next", dir+".before"
	os.RemoveAll(next)
	if err := os.MkdirAll(next, 0o755); err != nil {
		return err
	}
	z, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("копия повреждена: %w", err)
	}
	t := tar.NewReader(z)
	root := filepath.Clean(next) + string(os.PathSeparator)
	for {
		h, err := t.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			os.RemoveAll(next)
			return fmt.Errorf("копия повреждена: %w", err)
		}
		p := filepath.Join(next, filepath.FromSlash(h.Name))
		if !strings.HasPrefix(p+string(os.PathSeparator), root) {
			return errors.New("недопустимый путь в копии: " + h.Name)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(p, 0o755)
			os.Chmod(p, fs.FileMode(h.Mode)&0o777|0o700)
		case tar.TypeSymlink:
			dest := filepath.FromSlash(h.Linkname)
			if filepath.IsAbs(dest) || !strings.HasPrefix(filepath.Join(filepath.Dir(p), dest)+string(os.PathSeparator), root) {
				continue // a link out of the disk
			}
			err = os.Symlink(dest, p)
		case tar.TypeReg:
			os.MkdirAll(filepath.Dir(p), 0o755)
			var f *os.File
			if f, err = os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fs.FileMode(h.Mode)&0o777); err == nil {
				_, err = io.Copy(f, t)
				if e := f.Close(); err == nil {
					err = e
				}
				os.Chtimes(p, h.ModTime, h.ModTime)
			}
		}
		if err != nil {
			os.RemoveAll(next)
			return err
		}
		if os.Geteuid() == 0 {
			os.Lchown(p, h.Uid, h.Gid)
		}
	}
	if _, err := io.Copy(io.Discard, z); err != nil { // the checksum
		os.RemoveAll(next)
		return fmt.Errorf("копия повреждена: %w", err)
	}
	diskSwap.Lock()
	defer diskSwap.Unlock()
	os.RemoveAll(before)
	if err := os.Rename(dir, before); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Rename(next, dir); err != nil {
		os.Rename(before, dir)
		return err
	}
	return nil
}

/* Copies of projects that use disks */

// diskUse keeps two copies of a project from writing to one disk, and holds
// them back while the disk is copied or restored.
type diskUse struct {
	mu      sync.Mutex
	holder  map[string]string // disk: the copy that writes
	paused  map[string]int
	blocked map[string]bool // over its size
}

// takeDisks waits until the disks of a copy are free. quit ends the wait.
func (h *hoster) takeDisks(r *hosted, gen int, spec replicaSpec) (func(), error) {
	if len(spec.Disks) == 0 {
		return func() {}, nil
	}
	me := fmt.Sprintf("%s.%d", spec.ID, gen)
	release := func() {
		h.disks.mu.Lock()
		defer h.disks.mu.Unlock()
		for _, d := range spec.Disks {
			if h.disks.holder[d.ID] == me {
				delete(h.disks.holder, d.ID)
			}
		}
	}
	for start := time.Now(); ; time.Sleep(200 * time.Millisecond) {
		h.mu.Lock()
		gone := r.halted || r.gen != gen
		h.mu.Unlock()
		if gone {
			return nil, errors.New("копия остановлена")
		}
		h.disks.mu.Lock()
		if h.disks.holder == nil {
			h.disks.holder = map[string]string{}
		}
		free, wait := true, false
		for _, d := range spec.Disks {
			free = free && h.disks.holder[d.ID] == ""
			wait = wait || h.disks.paused[d.ID] > 0 || h.disks.blocked[d.ID]
		}
		if free && !wait {
			for _, d := range spec.Disks {
				h.disks.holder[d.ID] = me
			}
			h.disks.mu.Unlock()
			return release, nil
		}
		h.disks.mu.Unlock()
		if wait {
			start = time.Now()
		}
		if time.Since(start) > 2*time.Minute {
			return nil, errors.New("диск занят другой копией проекта")
		}
	}
}

// stopUsers ends the copies that write to a disk; they start again as soon as
// they may.
func (h *hoster) stopUsers(disk string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.reps {
		for _, d := range r.spec.Disks {
			if d.ID == disk && r.alive && r.stop != nil {
				r.quick = 0
				r.started = time.Time{} // not a crash
				go r.stop()
			}
		}
	}
}

func (h *hoster) pauseDisk(ctx context.Context, disk string) (func(), error) {
	h.disks.mu.Lock()
	if h.disks.paused == nil {
		h.disks.paused = map[string]int{}
	}
	h.disks.paused[disk]++
	h.disks.mu.Unlock()
	resume := func() {
		h.disks.mu.Lock()
		defer h.disks.mu.Unlock()
		h.disks.paused[disk]--
	}
	h.stopUsers(disk)
	for range 300 {
		h.disks.mu.Lock()
		busy := h.disks.holder[disk] != ""
		h.disks.mu.Unlock()
		if !busy {
			return resume, nil
		}
		select {
		case <-ctx.Done():
			resume()
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	resume()
	return nil, errors.New("приложение не остановилось за минуту")
}

func (h *hoster) blockDisk(disk string, on bool) {
	h.disks.mu.Lock()
	if h.disks.blocked == nil {
		h.disks.blocked = map[string]bool{}
	}
	h.disks.blocked[disk] = on
	h.disks.mu.Unlock()
	if on {
		h.stopUsers(disk)
	}
}

// diskEnv names the folders of the disks for a program.
func diskEnv(spec replicaSpec, at func(diskRef) string) []string {
	var env []string
	for i, d := range spec.Disks {
		if i == 0 {
			env = append(env, "DATA_DIR="+at(d))
		}
		env = append(env, "DISK_"+strings.ToUpper(strings.ReplaceAll(d.Name, "-", "_"))+"="+at(d))
	}
	return env
}
