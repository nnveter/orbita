package main

// PostgreSQL owns the durable state. The file catalogue and the chunk
// catalogue change independently of the rest of the queue. In particular,
// moving a chunk between machines only touches one row and its GIN index.
// Tasks have rows of their own too: a result writes one task, not all.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Files of results have rows too: a task may leave tens of thousands, and one
// more must not write the whole list again.
const outputsSchema = `
CREATE TABLE IF NOT EXISTS orbita_outputs (
	job text NOT NULL REFERENCES orbita_jobs(id) ON DELETE CASCADE,
	n integer NOT NULL,
	payload bytea NOT NULL,
	PRIMARY KEY (job, n)
)`

// outputsChange keeps the first From files of a task and replaces the rest.
type outputsChange struct {
	from int
	list []OutputFile
}

// Keep the lock and all transactions on one session. We must never reconnect
// and publish an old in-memory snapshot after another Main took over.
type postgresStore struct {
	mu   sync.Mutex
	conn *pgx.Conn
	// behind writes changes of tasks while the queue goes on; nil: every save
	// waits for the database.
	behind *writeBehind
	// verified is when the session last answered, kept only with -ha.
	verified atomic.Pointer[time.Time]
}

// Version 2 keeps tasks in orbita_jobs instead of the state's payload. An
// older Main refuses it, rather than starting without tasks.
const postgresVersion = 2

// postgresSealed: the same with a storage key sealed with the master key.
const postgresSealed = 3

const jobsSchema = `
CREATE TABLE orbita_jobs (
	id text PRIMARY KEY,
	position bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
	payload bytea NOT NULL
)`

const postgresSchema = `
CREATE TABLE orbita_state (
	singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
	version integer NOT NULL,
	payload bytea NOT NULL
);
CREATE TABLE orbita_files (
	id text PRIMARY KEY,
	position bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
	name text NOT NULL,
	owner_id text NOT NULL,
	size_bytes bigint NOT NULL CHECK (size_bytes >= 0),
	chunks text[],
	sizes bigint[],
	replicas integer NOT NULL,
	created bigint NOT NULL,
	deleted bigint NOT NULL,
	superseded bigint NOT NULL,
	encrypted boolean NOT NULL,
	raw boolean NOT NULL,
	etag text NOT NULL,
	modified bigint NOT NULL DEFAULT 0,
	remote text NOT NULL DEFAULT ''
);
CREATE TABLE orbita_blobs (
	digest text PRIMARY KEY,
	size_bytes bigint NOT NULL CHECK (size_bytes >= 0),
	holders text[],
	created bigint NOT NULL,
	iv text NOT NULL,
	per_chunk boolean NOT NULL,
	freed boolean NOT NULL
)`

const fileColumns = "id,name,owner_id,size_bytes,chunks,sizes,replicas,created,deleted,superseded,encrypted,raw,etag,modified,remote"
const blobColumns = "digest,size_bytes,holders,created,iv,per_chunk,freed"

func fileValues(f *StoredFile) []any {
	remote := ""
	if f.Remote != nil {
		b, _ := json.Marshal(f.Remote)
		remote = string(b)
	}
	return []any{f.ID, f.Name, f.Owner, f.Size, f.Chunks, f.Sizes, f.Replicas, f.Created, f.Deleted, f.Superseded, f.Encrypted, f.Raw, f.ETag, f.Modified, remote}
}

func blobValues(d string, b *Blob) []any {
	return []any{d, b.Size, b.Holders, b.Created, b.IV, b.PerChunk, b.Freed}
}

var errDatabaseDown = errors.New("PostgreSQL connection failed, check ORBITA_DATABASE_URL and database availability")

func openPostgres(url string, seed func() (database, error)) (*postgresStore, database, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		// Driver parse errors can contain the connection string.
		var pe *pgconn.PgError
		if errors.As(err, &pe) {
			return nil, database{}, &pgconn.PgError{Severity: "FATAL", Code: pe.Code, Message: "PostgreSQL connection failed"}
		}
		if _, wrong := errors.AsType[*pgconn.ParseConfigError](err); wrong {
			return nil, database{}, errors.New("invalid ORBITA_DATABASE_URL")
		}
		return nil, database{}, errDatabaseDown
	}
	s := &postgresStore{conn: conn}
	var locked bool
	// Pin the first schema so a missing table can't silently resolve to a
	// different Orbita installation later in search_path.
	err = conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext('orbita.main'), oid::int)
		FROM pg_namespace WHERE nspname = current_schema()`).Scan(&locked)
	if err == nil && !locked {
		err = errMainBusy
	}
	if err == nil {
		_, err = conn.Exec(ctx, "SELECT set_config('search_path', quote_ident(current_schema()), false)")
	}
	var db database
	if err == nil {
		// Initial COPY and reload may take much longer than connecting.
		ctx := context.Background()
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			var tables int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_class
				WHERE relnamespace = to_regnamespace(quote_ident(current_schema()))
				AND relname IN ('orbita_state','orbita_files','orbita_blobs')`).Scan(&tables); err != nil {
				return err
			}
			switch tables {
			case 0:
				initial, err := seed()
				if err != nil {
					return err
				}
				db = initial
				return importPostgres(ctx, tx, db)
			case 3:
				return readPostgres(ctx, tx, &db)
			default:
				return errors.New("incomplete PostgreSQL catalogue, refusing to import over existing data")
			}
		})
	}
	if err != nil {
		// The session broke while the state was loading.
		if lost := conn.IsClosed(); lost && !errors.Is(err, errMainBusy) {
			err = errors.Join(err, errDatabaseDown)
		}
		s.close()
		return nil, database{}, fmt.Errorf("opening Orbita on PostgreSQL: %w", err)
	}
	return s, db, nil
}

func importPostgres(ctx context.Context, tx pgx.Tx, db database) error {
	if _, err := tx.Exec(ctx, postgresSchema); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, jobsSchema); err != nil {
		return err
	}
	if err := copyJobs(ctx, tx, db.Jobs); err != nil {
		return err
	}
	files, blobs := db.Files, db.Blobs
	db.Files, db.Blobs, db.Jobs = nil, nil, nil
	// Bytea preserves all JSON strings used by jobs, including escaped NUL.
	core, err := packCore(db)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "INSERT INTO orbita_state (version,payload) VALUES ($1,$2)", coreVersion(), core); err != nil {
		return err
	}
	_, err = tx.CopyFrom(ctx, pgx.Identifier{"orbita_files"}, strings.Split(fileColumns, ","),
		pgx.CopyFromSlice(len(files), func(i int) ([]any, error) {
			return fileValues(&files[i]), nil
		}))
	if err != nil {
		return err
	}
	// Stream the map directly rather than allocating another catalogue-sized slice.
	next, stop := iter.Pull2(maps.All(blobs))
	defer stop()
	_, err = tx.CopyFrom(ctx, pgx.Identifier{"orbita_blobs"}, strings.Split(blobColumns, ","),
		pgx.CopyFromFunc(func() ([]any, error) {
			d, b, ok := next()
			if !ok {
				return nil, nil
			}
			return blobValues(d, &b), nil
		}))
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "CREATE INDEX orbita_blobs_holders ON orbita_blobs USING gin(holders)")
	return err
}

func copyJobs(ctx context.Context, tx pgx.Tx, jobs []Job) error {
	if err := insertJobs(ctx, tx, jobs); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, outputsSchema); err != nil {
		return err
	}
	return copyOutputs(ctx, tx, jobs)
}

// insertJobs streams new tasks; their files are written apart.
func insertJobs(ctx context.Context, tx pgx.Tx, jobs []Job) error {
	_, err := tx.CopyFrom(ctx, pgx.Identifier{"orbita_jobs"}, []string{"id", "payload"},
		pgx.CopyFromSlice(len(jobs), func(i int) ([]any, error) {
			b, err := jobPayload(&jobs[i])
			return []any{jobs[i].ID, b}, err
		}))
	return err
}

func jobPayload(j *Job) ([]byte, error) {
	c := *j
	c.Outputs = nil
	return json.Marshal(&c)
}

func copyOutputs(ctx context.Context, tx pgx.Tx, jobs []Job) error {
	i, n := 0, 0
	_, err := tx.CopyFrom(ctx, pgx.Identifier{"orbita_outputs"}, []string{"job", "n", "payload"}, pgx.CopyFromFunc(func() ([]any, error) {
		for i < len(jobs) && n == len(jobs[i].Outputs) {
			i, n = i+1, 0
		}
		if i == len(jobs) {
			return nil, nil
		}
		b, err := json.Marshal(&jobs[i].Outputs[n])
		n++
		return []any{jobs[i].ID, n - 1, b}, err
	}))
	return err
}

// readOutputs gives tasks their files. Those an earlier Main left inside the
// task itself move to their rows.
func readOutputs(ctx context.Context, tx pgx.Tx, jobs []Job) error {
	if _, err := tx.Exec(ctx, outputsSchema); err != nil {
		return err
	}
	at := make(map[string]int, len(jobs))
	var old []int
	inside := map[int][]OutputFile{}
	for i := range jobs {
		at[jobs[i].ID] = i
		if len(jobs[i].Outputs) > 0 {
			old, inside[i] = append(old, i), jobs[i].Outputs
			jobs[i].Outputs = nil
		}
	}
	rows, err := tx.Query(ctx, "SELECT job, payload FROM orbita_outputs ORDER BY job, n")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var b []byte
		var o OutputFile
		if err := rows.Scan(&id, &b); err != nil {
			return err
		}
		if err := json.Unmarshal(b, &o); err != nil {
			return err
		}
		if i, ok := at[id]; ok {
			jobs[i].Outputs = append(jobs[i].Outputs, o)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var moved []Job
	for _, i := range old {
		for _, o := range inside[i] {
			if !slices.Contains(jobs[i].Outputs, o) {
				jobs[i].Outputs = append(jobs[i].Outputs, o)
			}
		}
		if _, err := tx.Exec(ctx, "DELETE FROM orbita_outputs WHERE job=$1", jobs[i].ID); err != nil {
			return err
		}
		b, err := jobPayload(&jobs[i])
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE orbita_jobs SET payload=$2 WHERE id=$1", jobs[i].ID, b); err != nil {
			return err
		}
		moved = append(moved, jobs[i])
	}
	return copyOutputs(ctx, tx, moved)
}

func readJobs(ctx context.Context, tx pgx.Tx) ([]Job, error) {
	rows, err := tx.Query(ctx, "SELECT payload FROM orbita_jobs ORDER BY position")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := []Job{}
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		var j Job
		if err := json.Unmarshal(b, &j); err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

// splitJobs moves tasks from the payload of version 1 to their own table.
func splitJobs(ctx context.Context, tx pgx.Tx, db database) error {
	if _, err := tx.Exec(ctx, jobsSchema); err != nil {
		return err
	}
	if err := copyJobs(ctx, tx, db.Jobs); err != nil {
		return err
	}
	return rewriteCore(ctx, tx, db)
}

func readPostgres(ctx context.Context, tx pgx.Tx, db *database) error {
	var version, fileCount, blobCount int
	var core []byte
	// Added in 1.6; Main 1.5 ignores the column.
	if _, err := tx.Exec(ctx, "ALTER TABLE orbita_files ADD COLUMN IF NOT EXISTS modified bigint NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "ALTER TABLE orbita_files ADD COLUMN IF NOT EXISTS remote text NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	err := tx.QueryRow(ctx, `SELECT version, payload, (SELECT count(*) FROM orbita_files),
		(SELECT count(*) FROM orbita_blobs) FROM orbita_state WHERE singleton`).Scan(&version, &core, &fileCount, &blobCount)
	if err != nil {
		return err
	}
	if version != 1 && version != postgresVersion && version != postgresSealed {
		return fmt.Errorf("unsupported Orbita PostgreSQL schema version %d", version)
	}
	if err := json.Unmarshal(core, db); err != nil {
		return err
	}
	stale, err := unpackKey(db)
	if err != nil {
		return err
	}
	if stale && version != 1 {
		if err := rewriteCore(ctx, tx, *db); err != nil {
			return err
		}
	}
	if version == 1 {
		if err := splitJobs(ctx, tx, *db); err != nil {
			return err
		}
	} else if db.Jobs, err = readJobs(ctx, tx); err != nil {
		return err
	} else if err = readOutputs(ctx, tx, db.Jobs); err != nil {
		return err
	}
	db.Files = make([]StoredFile, 0, fileCount)
	db.Blobs = make(map[string]Blob, blobCount)
	rows, err := tx.Query(ctx, "SELECT "+fileColumns+" FROM orbita_files ORDER BY position")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var f StoredFile
		var remote string
		if err := rows.Scan(&f.ID, &f.Name, &f.Owner, &f.Size, &f.Chunks, &f.Sizes, &f.Replicas, &f.Created,
			&f.Deleted, &f.Superseded, &f.Encrypted, &f.Raw, &f.ETag, &f.Modified, &remote); err != nil {
			return err
		}
		if remote != "" {
			if err := json.Unmarshal([]byte(remote), &f.Remote); err != nil {
				return err
			}
		}
		db.Files = append(db.Files, f)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, "SELECT "+blobColumns+" FROM orbita_blobs")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var d string
		var b Blob
		if err := rows.Scan(&d, &b.Size, &b.Holders, &b.Created, &b.IV, &b.PerChunk, &b.Freed); err != nil {
			return err
		}
		db.Blobs[d] = b
	}
	return rows.Err()
}

// Only static table and column names are used here. Position is omitted so
// updates to existing files retain their original ordering.
func postgresUpsert(table, columns string) string {
	names := strings.Split(columns, ",")
	var params, updates []string
	for i, name := range names {
		params = append(params, fmt.Sprintf("$%d", i+1))
		if i != 0 {
			updates = append(updates, name+"=excluded."+name)
		}
	}
	return "INSERT INTO " + table + " (" + columns + ") VALUES (" + strings.Join(params, ",") +
		") ON CONFLICT (" + names[0] + ") DO UPDATE SET " + strings.Join(updates, ",")
}

var upsertFile = postgresUpsert("orbita_files", fileColumns)
var upsertBlob = postgresUpsert("orbita_blobs", blobColumns)

var upsertJob = postgresUpsert("orbita_jobs", "id,payload")

// postgresChange is one transaction. A nil core leaves the state untouched.
// A nil map value deletes that row. The orders contain IDs of newly appended
// files and tasks in their order.
type postgresChange struct {
	release   []string
	core      []byte
	files     map[string]*StoredFile
	fileOrder []string
	blobs     map[string]*Blob
	jobs      map[string]*Job
	outputs   map[string]outputsChange
	jobOrder  []string
}

// inOrder walks changed rows: new ones in their order, then the others.
func inOrder[T any](rows map[string]*T, order []string, write func(string, *T) error) error {
	done := make(map[string]bool, len(order))
	for _, id := range order {
		if row, ok := rows[id]; ok && !done[id] {
			if err := write(id, row); err != nil {
				return err
			}
			done[id] = true
		}
	}
	for id, row := range rows {
		if !done[id] {
			if err := write(id, row); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *postgresStore) save(c postgresChange) (err error) {
	if s.behind != nil {
		if c.light() {
			rows, err := c.rows()
			if err != nil {
				return err
			}
			return s.behind.add(c.core, rows)
		}
		// Rows of files hold text PostgreSQL may refuse: whoever saves them
		// has to hear of it. They go after everything that waits.
		if err := s.behind.flush(); err != nil {
			return err
		}
	}
	core, files, blobs := c.core, c.files, c.blobs
	s.mu.Lock()
	defer s.mu.Unlock()
	const batchSize = 256
	timeout := 30*time.Second + time.Duration((len(files)+len(blobs)+len(c.jobs))/batchSize)*time.Second
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	start := time.Now()
	defer func() {
		// A committed change proves the session as well as a ping does.
		if err == nil && s.verified.Load() != nil {
			s.verified.Store(&start)
		}
	}()
	return pgx.BeginFunc(ctx, s.conn, func(tx pgx.Tx) error {
		var batch pgx.Batch
		flush := func() error {
			if batch.Len() == 0 {
				return nil
			}
			err := tx.SendBatch(ctx, &batch).Close()
			batch = pgx.Batch{}
			return err
		}
		queue := func(sql string, args ...any) error {
			batch.Queue(sql, args...)
			if batch.Len() >= batchSize {
				return flush()
			}
			return nil
		}
		if core != nil {
			batch.Queue("UPDATE orbita_state SET payload=$1 WHERE singleton", core).Exec(func(tag pgconn.CommandTag) error {
				if tag.RowsAffected() != 1 {
					return errors.New("missing Orbita state row")
				}
				return nil
			})
		}
		writeFile := func(id string, f *StoredFile) error {
			if f == nil {
				return queue("DELETE FROM orbita_files WHERE id=$1", id)
			}
			if f.ID != id {
				return errors.New("inconsistent file ID in PostgreSQL update")
			}
			return queue(upsertFile, fileValues(f)...)
		}
		if err := inOrder(files, c.fileOrder, writeFile); err != nil {
			return err
		}
		if len(c.jobOrder) > 500 { // a large task: one stream instead of a statement each
			added := make([]Job, 0, len(c.jobOrder))
			rest := maps.Clone(c.jobs)
			for _, id := range c.jobOrder {
				if j := rest[id]; j != nil {
					added = append(added, *j)
					delete(rest, id)
				}
			}
			if err := flush(); err != nil {
				return err
			}
			if err := insertJobs(ctx, tx, added); err != nil {
				return err
			}
			c.jobs, c.jobOrder = rest, nil
		}
		rows, err := c.rows()
		if err != nil {
			return err
		}
		for _, r := range rows {
			if err := queue(r.sql, r.args...); err != nil {
				return err
			}
		}
		for d, b := range blobs {
			var err error
			if b == nil {
				err = queue("DELETE FROM orbita_blobs WHERE digest=$1", d)
			} else {
				err = queue(upsertBlob, blobValues(d, b)...)
			}
			if err != nil {
				return err
			}
		}
		return flush()
	})
}

// Stop Main if its session (and therefore the exclusive lock) is lost.
func (s *postgresStore) watch(ctx context.Context) error {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			if err := s.failure(); err != nil {
				return fmt.Errorf("saving the state failed, restart Main to reload it: %w", err)
			}
			s.mu.Lock()
			// A busy server answers late, and a timed out ping closes the
			// session: Main must not restart because of load.
			check, cancel := context.WithTimeout(ctx, time.Minute)
			err := s.conn.Ping(check)
			cancel()
			s.mu.Unlock()
			if err != nil {
				return errors.New("PostgreSQL session lost, restart Main to reload state")
			}
		}
	}
}

func (s *postgresStore) close() {
	if s.behind != nil {
		s.behind.flush()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s.verified.Store(nil)
	_, _ = s.conn.Exec(ctx, "SELECT pg_advisory_unlock_all()")
	_ = s.conn.Close(ctx)
}
