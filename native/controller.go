package main

// Controllers compete for the existing session-level PostgreSQL lock. A
// standby does not open a public port, start background work or load a stale
// snapshot. The gateway probes only controllers that have finished startup.
//
// Every write goes over the session that holds the lock, so PostgreSQL itself
// fences a former leader. For everything else (answers from memory, orders to
// devices) the leader trusts its role only for leaderLease after the last
// answer of that session. PostgreSQL ends a session silent for leaderSession,
// which is longer: a new leader never starts while the old one still acts,
// even if the old one lost power, network or was frozen.
import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	leaderBeat    = 500 * time.Millisecond
	leaderLease   = 6 * time.Second
	leaderSession = 10 * time.Second
	// PostgreSQL may also end a session itself (a restart, an administrator).
	// The former leader notices at its next beat; the new one waits for that.
	leaderPause = 1200 * time.Millisecond
	// A standby that saw no sign of the leader in its -state folder for
	// this long has a folder of its own, not the shared one.
	sharedWait = 90 * time.Second
)

// The state of Main is kept only in PostgreSQL. A JSON file at -state is a
// source for the first start with an empty database.
var errNoDatabase = errors.New("ORBITA_DATABASE_URL is not set: Main keeps its state only in PostgreSQL (postgresql://USER:PASSWORD@HOST:5432/DATABASE). An existing jobs.json is imported on the first start with an empty database. See section 2.6 of the manual")

var errMainBusy = errors.New("another Main already owns this PostgreSQL schema")

func openController(ctx context.Context, file, dsn, admin, worker string, ha bool) (*queue, error) {
	return openControllerWith(ctx, file, dsn, admin, worker, ha, nil)
}

// openControllerWith may keep the folder of a standby like that of the leader.
func openControllerWith(ctx context.Context, file, dsn, admin, worker string, ha bool, mirror *stateMirror) (*queue, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, errNoDatabase
	}
	if !ha {
		return openQueueWithDatabase(file, dsn)
	}
	state := ""
	var seen string
	var signed time.Time
	var since time.Time // the leader is alive, but the folder shows no sign of it
	for {
		q, err := openQueueWithDatabase(file, dsn)
		next := "standby: waiting for the PostgreSQL controller lock"
		switch {
		case err == nil:
			if mirror != nil {
				behind, whole := mirror.end()
				q.mirroring = true
				if !fileExists(file + ".controller") {
					// Without the files there is nothing to go on with. An
					// empty database has no leader to copy from.
					var known bool
					q.pg.conn.QueryRow(ctx, "SELECT to_regclass('orbita_ha_identity') IS NOT NULL").Scan(&known)
					if known {
						q.pg.close()
						return nil, errors.New("the files of the former leader have never been copied here: start it again, or put its -state folder in place")
					}
				} else if whole && behind > mirrorLate {
					q.mirrorBehind = behind
					log.Printf("the copy of the files is %v behind the former leader: the last results and logs may be missing", behind.Round(time.Second))
				}
			} else if !since.IsZero() && time.Since(since) > sharedWait {
				q.pg.close()
				return nil, fmt.Errorf("the -state folder is not shared with the previous controller: %s did not change while it was working", file+leaderSign)
			}
			if err = q.restoreClaims(ctx, admin, worker); err != nil {
				q.pg.close()
				return nil, err
			}
			time.Sleep(leaderPause)
			if err = q.pg.beat(ctx); err != nil {
				q.pg.close()
				continue
			}
			log.Printf("controller elected, recovered %d assignments", len(q.claims))
			return q, nil
		case errors.Is(err, errMainBusy):
			if time.Since(signed) > 5*time.Second {
				signed = time.Now()
				signStandby(ctx, dsn)
			}
			if mirror != nil {
				mirror.begin(ctx)
				break
			}
			b, _ := os.ReadFile(file + leaderSign)
			if since.IsZero() || string(b) != seen {
				seen, since = string(b), time.Now()
			} else if time.Since(since) > sharedWait {
				next = "standby: the leader leaves no signs in the -state folder, check that it is shared; this controller will not take over"
			}
		case databaseDown(err):
			// The database restarts or is unreachable: a standby that exits
			// here is missing exactly when it is needed.
			next, since = "standby: "+err.Error()+", trying again", time.Time{}
		default:
			return nil, err
		}
		if next != state {
			log.Print(next)
			state = next
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// leaderSign is a small file the leader rewrites while it works.
const leaderSign = ".controller.sign"

// databaseDown tells a passing failure from a wrong setting.
func databaseDown(err error) bool {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return strings.HasPrefix(pe.Code, "57") || strings.HasPrefix(pe.Code, "08") || strings.HasPrefix(pe.Code, "53")
	}
	return errors.Is(err, errDatabaseDown)
}

// Do not accept work on a controller pointed at a different file volume or
// configured with different keys. Neither the marker nor the DB stores keys.
type claim struct {
	session, name, key string
	started            time.Time
}

func (q *queue) restoreClaims(parent context.Context, admin, worker string) error {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	conn := q.pg.conn
	_, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS orbita_ha_identity (
 singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton), identity_hash text NOT NULL);
 CREATE TABLE IF NOT EXISTS orbita_ha_claims (
 job text PRIMARY KEY REFERENCES orbita_jobs(id) ON DELETE CASCADE,
 session_id text NOT NULL, device text NOT NULL, key_hash text NOT NULL, started timestamptz NOT NULL)`)
	if err != nil {
		return err
	}
	path := q.file + ".controller"
	var known int
	if err = conn.QueryRow(ctx, "SELECT count(*) FROM orbita_ha_identity").Scan(&known); err != nil {
		return err
	}
	marker, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if known > 0 {
			return fmt.Errorf("controller identity mismatch: %s is missing, check the shared -state volume", path)
		}
		marker = []byte(rand.Text() + rand.Text())
		err = atomicWrite(path, marker)
	}
	if err != nil {
		return err
	}
	expected := digest([]byte(string(marker) + "\x00" + admin + "\x00" + worker))
	if _, err = conn.Exec(ctx, "INSERT INTO orbita_ha_identity(identity_hash) VALUES ($1) ON CONFLICT DO NOTHING", expected); err != nil {
		return err
	}
	var stored string
	if err = conn.QueryRow(ctx, "SELECT identity_hash FROM orbita_ha_identity").Scan(&stored); err != nil {
		return err
	}
	if stored != expected {
		return errors.New("controller identity mismatch: check shared -state volume and administrator/worker keys")
	}
	rows, err := conn.Query(ctx, "SELECT job,session_id,device,key_hash,started FROM orbita_ha_claims")
	if err != nil {
		return err
	}
	defer rows.Close()
	q.claims, q.unconfirmed = map[string]claim{}, map[string]bool{}
	for rows.Next() {
		var id string
		var c claim
		if err := rows.Scan(&id, &c.session, &c.name, &c.key, &c.started); err != nil {
			return err
		}
		if j, ok := q.find(id); ok && j.State == "pending" {
			q.claims[id], q.unconfirmed[id] = c, true
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	rows.Close()
	q.recoverUntil = time.Now().Add(leaseTTL + 15*time.Second)
	if err = q.signLeader(ctx); err != nil {
		return err
	}
	q.pg.guard(ctx)
	return q.pg.beat(ctx)
}

const upsertClaim = `INSERT INTO orbita_ha_claims(job,session_id,device,key_hash,started) VALUES ($1,$2,$3,$4,$5)
 ON CONFLICT (job) DO UPDATE SET session_id=excluded.session_id,device=excluded.device,key_hash=excluded.key_hash,started=excluded.started`

// Commit ownership before replying to the agent. While recovering, accept
// results only from the last recorded owner, including its original session.
func (q *queue) recordClaims(jobs []Job, p Poll, key string) error {
	if q.claims == nil {
		return nil
	}
	changes := map[string]claim{}
	for _, j := range jobs {
		c := claim{p.Session, p.Name, key, q.leases[j.ID].Started}
		if old, ok := q.claims[j.ID]; !ok || old != c {
			changes[j.ID] = c
		}
	}
	if len(changes) == 0 {
		return nil
	}
	if q.pg.behind != nil {
		// The reply to the agent waits until they are written (durable.go).
		var rows []pgRow
		for id, c := range changes {
			rows = append(rows, pgRow{upsertClaim, []any{id, c.session, c.name, c.key, c.started}})
		}
		if err := q.pg.behind.add(nil, rows); err != nil {
			for id := range changes {
				delete(q.leases, id)
			}
			return fmt.Errorf("saving controller assignments: %w", err)
		}
		for id, c := range changes {
			q.claims[id] = c
		}
		return nil
	}
	q.pg.mu.Lock()
	defer q.pg.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := pgx.BeginFunc(ctx, q.pg.conn, func(tx pgx.Tx) error {
		for id, c := range changes {
			if _, err := tx.Exec(ctx, upsertClaim, id, c.session, c.name, c.key, c.started); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		for id := range changes {
			delete(q.leases, id)
		}
		return fmt.Errorf("saving controller assignments: %w", err)
	}
	for id, c := range changes {
		q.claims[id] = c
	}
	return nil
}

func (q *queue) heldForRecovery(id string, now time.Time) bool {
	if q.claims == nil || !now.Before(q.recoverUntil) {
		return false
	}
	// Clocks of controllers differ: never compare the times of two of them.
	return q.unconfirmed[id]
}

// member is one controller as the panel shows it.
type member struct {
	ID, Host, URL, Version, State string
	Age                           int // seconds since the last sign
	Since                         int64
}

const memberQuiet = 25

// self describes this process; set once, before the election.
var self member

const membersTable = `CREATE TABLE IF NOT EXISTS orbita_ha_members (
 id text PRIMARY KEY, host text NOT NULL, url text NOT NULL, version text NOT NULL, state text NOT NULL,
 since timestamptz NOT NULL DEFAULT now(), seen timestamptz NOT NULL DEFAULT now(), prev text NOT NULL DEFAULT '')`

func (m member) sign(ctx context.Context, conn *pgx.Conn, state, prev string) error {
	_, err := conn.Exec(ctx, `INSERT INTO orbita_ha_members(id,host,url,version,state,prev) VALUES ($1,$2,$3,$4,$5,$6)
 ON CONFLICT (id) DO UPDATE SET host=excluded.host,url=excluded.url,version=excluded.version,seen=now(),
 since=CASE WHEN orbita_ha_members.state=excluded.state THEN orbita_ha_members.since ELSE now() END,
 prev=CASE WHEN excluded.prev<>'' THEN excluded.prev ELSE orbita_ha_members.prev END,state=excluded.state`, m.ID, m.Host, m.URL, m.Version, state, prev)
	return err
}

// signStandby tells the leader and the panel that a spare is ready. It has a
// connection of its own: the lock belongs to the leader's.
func signStandby(ctx context.Context, dsn string) {
	if self.ID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return
	}
	defer conn.Close(ctx)
	self.sign(ctx, conn, "standby", "") // the table appears with the first leader
}

// signLeader takes the place of the former leader in the list.
func (q *queue) signLeader(ctx context.Context) error {
	conn := q.pg.conn
	if _, err := conn.Exec(ctx, membersTable); err != nil || self.ID == "" {
		return err
	}
	prev := ""
	err := conn.QueryRow(ctx, "SELECT host FROM orbita_ha_members WHERE state='leader' AND id<>$1 ORDER BY seen DESC LIMIT 1", self.ID).Scan(&prev)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	q.tookFrom = prev
	if _, err := conn.Exec(ctx, "UPDATE orbita_ha_members SET state='standby' WHERE state='leader' AND id<>$1", self.ID); err != nil {
		return err
	}
	conn.Exec(ctx, "DELETE FROM orbita_ha_members WHERE seen < now()-interval '7 days'")
	return self.sign(ctx, conn, "leader", prev)
}

// listMembers renews the leader's own sign and reads those of the others.
func (q *queue) listMembers() {
	s := q.pg
	s.mu.Lock()
	ctx, cancel := context.WithTimeout(context.Background(), leaderSession)
	defer cancel()
	var list []member
	err := self.sign(ctx, s.conn, "leader", "")
	if err == nil {
		var rows pgx.Rows
		if rows, err = s.conn.Query(ctx, `SELECT id,host,url,version,state,extract(epoch FROM now()-seen)::int,extract(epoch FROM since)::bigint
 FROM orbita_ha_members ORDER BY host,id`); err == nil {
			list, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (m member, err error) {
				err = r.Scan(&m.ID, &m.Host, &m.URL, &m.Version, &m.State, &m.Age, &m.Since)
				return
			})
		}
	}
	s.mu.Unlock()
	if err != nil {
		return // the beat decides what a failure means
	}
	q.Lock()
	q.members = list
	q.Unlock()
}

// guard makes PostgreSQL release the lock of a leader that disappeared
// without closing its connection. The system's TCP timeout is two hours.
func (s *postgresStore) guard(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, v := range map[string]string{
		"idle_session_timeout": fmt.Sprint(leaderSession.Milliseconds()), "idle_in_transaction_session_timeout": "30000",
		"tcp_keepalives_idle": "5", "tcp_keepalives_interval": "2", "tcp_keepalives_count": "3", "tcp_user_timeout": "10000",
	} {
		if _, err := s.conn.Exec(ctx, "SELECT set_config($1,$2,false)", name, v); err != nil {
			log.Printf("controller: PostgreSQL does not support %s, taking over from a frozen leader may take long: %v", name, err)
		}
	}
}

// beat verifies the session that acquired the lock. Never re-connect it or
// continue publishing the old queue after a session failure.
func (s *postgresStore) beat(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, leaderSession)
	defer cancel()
	if err := s.conn.Ping(ctx); err != nil {
		s.verified.Store(nil)
		return err
	}
	s.verified.Store(&start)
	return nil
}

// leading tells whether this Main may act. Without -ha it always may.
func (q *queue) leading() bool {
	if q.claims == nil {
		return true
	}
	t := q.pg.verified.Load()
	// The monotonic clock stands still while a computer sleeps, the wall
	// clock may be corrected: neither may exceed the lease.
	return t != nil && time.Since(*t) < leaderLease && time.Now().Round(0).Sub(t.Round(0)) < leaderLease
}

// lead keeps the role until the session fails.
func (q *queue) lead(ctx context.Context) error {
	go func() {
		for i := 0; ctx.Err() == nil; i++ {
			if q.leading() {
				if self.ID != "" {
					q.listMembers()
				}
				if err := os.WriteFile(q.file+leaderSign, fmt.Appendf(nil, "%d %d", q.started.UnixNano(), i), 0o600); err != nil {
					log.Printf("controller: %v", err)
				}
			}
			time.Sleep(5 * time.Second)
		}
	}()
	for {
		if err := q.pg.failure(); err != nil {
			return fmt.Errorf("saving the state failed, this controller stops so another one can take over: %w", err)
		}
		if q.pg.beat(ctx) != nil {
			return errors.New("PostgreSQL session lost, this controller stops so another one can take over")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(leaderBeat):
		}
	}
}

func (q *queue) controllerHandler(next http.Handler) http.Handler {
	if q.claims == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !q.leading() {
			http.Error(w, "controller unavailable", 503)
			return
		}
		next.ServeHTTP(w, r)
	})
}
