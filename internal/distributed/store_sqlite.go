package distributed

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// SQLiteStore is the durable Store implementation. Jobs, idempotency keys and
// workers live in a single WAL-mode SQLite file so a coordinator restart — or
// an ungraceful process kill — does not lose queued/running jobs.
//
// All state transitions happen inside one database transaction, which is what
// makes Claim/Heartbeat lease assignment safe against concurrent workers.
// SQLite serializes writers; the store additionally pins the pool to one
// connection so BeginTx is the serialization point.
type SQLiteStore struct {
	db             *sql.DB
	leaseDuration  time.Duration
	maxAttempts    int
	globalQuota    int
	submitterQuota int
}

// StoreStats backs the /metrics and /readyz endpoints.
type StoreStats struct {
	QueueDepth   int `json:"queueDepth"`
	ActiveJobs   int `json:"activeJobs"`
	TerminalJobs int `json:"terminalJobs"`
	TotalJobs    int `json:"totalJobs"`
	Workers      int `json:"workers"`
	GlobalQuota  int `json:"globalQuota"`
}

const sqliteSchema = `
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS jobs (
	id              TEXT PRIMARY KEY,
	status          TEXT NOT NULL,
	spec            TEXT NOT NULL,
	worker_id       TEXT NOT NULL DEFAULT '',
	attempt         INTEGER NOT NULL DEFAULT 0,
	generation      INTEGER NOT NULL DEFAULT 0,
	lease_token     TEXT NOT NULL DEFAULT '',
	max_attempts    INTEGER NOT NULL DEFAULT 3,
	error           TEXT NOT NULL DEFAULT '',
	submitted_at    INTEGER NOT NULL,
	updated_at      INTEGER NOT NULL,
	lease_expires_at INTEGER,
	artifacts       TEXT NOT NULL DEFAULT '[]',
	idempotency_key TEXT NOT NULL DEFAULT '',
	request_hash    TEXT NOT NULL DEFAULT '',
	submitter       TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_jobs_idem
	ON jobs(idempotency_key) WHERE idempotency_key != '';
CREATE INDEX IF NOT EXISTS idx_jobs_queue
	ON jobs(status, submitted_at, id);
CREATE INDEX IF NOT EXISTS idx_jobs_worker
	ON jobs(worker_id, status);
CREATE TABLE IF NOT EXISTS workers (
	id           TEXT PRIMARY KEY,
	capabilities TEXT NOT NULL,
	last_seen_at INTEGER NOT NULL
);
`

const schemaVersion = "4"

// OpenSQLiteStore opens (creating/migrating if needed) a durable store at
// dbPath. Pass ":memory:" for tests. The caller must Close it.
func OpenSQLiteStore(dbPath string, leaseDuration time.Duration) (*SQLiteStore, error) {
	if leaseDuration <= 0 {
		leaseDuration = 30 * time.Second
	}
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
			return nil, err
		}
	}
	dsn := "file:" + filepath.ToSlash(dbPath) +
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)" +
		"&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
	if dbPath == ":memory:" {
		dsn = "file::memory:?_pragma=busy_timeout(5000)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &SQLiteStore{db: db, leaseDuration: leaseDuration, maxAttempts: 3}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate store: %w", err)
	}
	return s, nil
}

// SetMaxAttempts overrides the default retry budget for new jobs.
func (s *SQLiteStore) SetMaxAttempts(n int) {
	if n > 0 {
		s.maxAttempts = n
	}
}

// SetGlobalQuota limits active assigned/running/cancelling jobs across all
// workers. A value <= 0 disables the global limit.
func (s *SQLiteStore) SetGlobalQuota(n int) {
	s.globalQuota = n
}

// SetSubmitterQuota limits non-terminal (queued + active) jobs per
// authenticated submitter. A value <= 0 disables the per-submitter limit.
func (s *SQLiteStore) SetSubmitterQuota(n int) {
	s.submitterQuota = n
}

func (s *SQLiteStore) migrate() error {
	if _, err := s.db.Exec(sqliteSchema); err != nil {
		return err
	}
	var requestHashColumns int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('jobs')
		WHERE name='request_hash'`).Scan(&requestHashColumns); err != nil {
		return err
	}
	if requestHashColumns == 0 {
		if _, err := s.db.Exec(`ALTER TABLE jobs ADD COLUMN request_hash TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	var submitterColumns int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('jobs')
		WHERE name='submitter'`).Scan(&submitterColumns); err != nil {
		return err
	}
	if submitterColumns == 0 {
		if _, err := s.db.Exec(`ALTER TABLE jobs ADD COLUMN submitter TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	var generationColumns int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('jobs')
		WHERE name='generation'`).Scan(&generationColumns); err != nil {
		return err
	}
	if generationColumns == 0 {
		if _, err := s.db.Exec(`ALTER TABLE jobs ADD COLUMN generation INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	var leaseTokenColumns int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('jobs')
		WHERE name='lease_token'`).Scan(&leaseTokenColumns); err != nil {
		return err
	}
	if leaseTokenColumns == 0 {
		if _, err := s.db.Exec(`ALTER TABLE jobs ADD COLUMN lease_token TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	_, err := s.db.Exec(
		`INSERT INTO meta(key,value) VALUES('schema_version',?)
		 ON CONFLICT(key) DO UPDATE SET value=excluded.value`, schemaVersion)
	return err
}

// Close flushes WAL and releases the database file.
func (s *SQLiteStore) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

func nullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UnixNano()
}

func scanTime(ns sql.NullInt64) *time.Time {
	if !ns.Valid {
		return nil
	}
	t := time.Unix(0, ns.Int64).UTC()
	return &t
}

const jobColumns = `id,status,spec,worker_id,attempt,generation,lease_token,
	max_attempts,error,submitted_at,updated_at,lease_expires_at,artifacts,submitter`

func scanJob(row interface{ Scan(...any) error }) (*Job, error) {
	var j Job
	var spec, artifacts string
	var lease sql.NullInt64
	var sub, upd int64
	if err := row.Scan(&j.ID, &j.Status, &spec, &j.WorkerID, &j.Attempt,
		&j.Generation, &j.LeaseToken, &j.MaxAttempts, &j.Error, &sub, &upd,
		&lease, &artifacts, &j.Submitter); err != nil {
		return nil, err
	}
	j.SubmittedAt = time.Unix(0, sub).UTC()
	j.UpdatedAt = time.Unix(0, upd).UTC()
	j.LeaseExpiresAt = scanTime(lease)
	if err := json.Unmarshal([]byte(spec), &j.Spec); err != nil {
		return nil, fmt.Errorf("corrupt job spec %s: %w", j.ID, err)
	}
	if err := json.Unmarshal([]byte(artifacts), &j.Artifacts); err != nil {
		j.Artifacts = []ArtifactRef{}
	}
	if j.Artifacts == nil {
		j.Artifacts = []ArtifactRef{}
	}
	return &j, nil
}

func (s *SQLiteStore) Submit(req SubmitJobRequest, now time.Time) (*Job, bool, error) {
	if req.Spec.JMXArtifact.Key == "" {
		return nil, false, errors.New("spec.jmxArtifact.key is required")
	}
	maxAttempts := req.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = s.maxAttempts
	}
	spec, err := json.Marshal(req.Spec)
	if err != nil {
		return nil, false, err
	}
	idem := req.IdempotencyKey
	fingerprint, err := submitFingerprint(req.Spec, maxAttempts)
	if err != nil {
		return nil, false, err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if idem != "" {
		var existingID, existingHash string
		err := tx.QueryRow(`SELECT id,request_hash FROM jobs WHERE idempotency_key=?`, idem).
			Scan(&existingID, &existingHash)
		if err == nil {
			existing, err := scanJob(tx.QueryRow(`SELECT `+jobColumns+` FROM jobs WHERE id=?`, existingID))
			if err != nil {
				return nil, false, err
			}
			if existingHash == "" {
				existingHash, err = submitFingerprint(existing.Spec, existing.MaxAttempts)
				if err != nil {
					return nil, false, err
				}
				if _, err := tx.Exec(`UPDATE jobs SET request_hash=? WHERE id=?`, existingHash, existingID); err != nil {
					return nil, false, err
				}
			}
			if existingHash != fingerprint {
				return nil, false, ErrIdempotencyConflict
			}
			return existing, true, nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, false, err
		}
	}
	if s.submitterQuota > 0 && req.Submitter != "" {
		var count int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM jobs WHERE submitter=?
			AND status NOT IN ('succeeded','failed','cancelled','expired')`,
			req.Submitter).Scan(&count); err != nil {
			return nil, false, err
		}
		if count >= s.submitterQuota {
			return nil, false, ErrSubmitterQuota
		}
	}
	job := &Job{
		ID:          newID("job"),
		Status:      StatusQueued,
		Spec:        req.Spec,
		Submitter:   req.Submitter,
		SubmittedAt: now.UTC(),
		UpdatedAt:   now.UTC(),
		Artifacts:   []ArtifactRef{},
		MaxAttempts: maxAttempts,
	}
	_, err = tx.Exec(`INSERT INTO jobs(`+jobColumns+`,idempotency_key,request_hash)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		job.ID, string(job.Status), spec, "", 0, 0, "", maxAttempts, "",
		job.SubmittedAt.UnixNano(), job.UpdatedAt.UnixNano(), nil, "[]",
		req.Submitter, idem, fingerprint)
	if err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return job, false, nil
}

func (s *SQLiteStore) GetJob(id string) (*Job, error) {
	job, err := scanJob(s.db.QueryRow(
		`SELECT `+jobColumns+` FROM jobs WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return job, err
}

func (s *SQLiteStore) CancelJob(id string, now time.Time) (*Job, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	job, err := scanJob(tx.QueryRow(`SELECT `+jobColumns+` FROM jobs WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !applyCancel(job, now.UTC()) {
		return job, nil
	}
	if _, err := tx.Exec(`UPDATE jobs SET status=?, updated_at=? WHERE id=?`,
		string(job.Status), job.UpdatedAt.UnixNano(), id); err != nil {
		return nil, err
	}
	return job, tx.Commit()
}

// activeJobIDs derives a worker's active set from job rows — single source of
// truth, no denormalized counter to keep in sync.
func activeJobIDs(q interface {
	Query(query string, args ...any) (*sql.Rows, error)
}, workerID string) ([]string, error) {
	rows, err := q.Query(`SELECT id FROM jobs WHERE worker_id=? AND status IN
		('assigned','running','cancelling') ORDER BY submitted_at`, workerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *SQLiteStore) workerWithActive(w *Worker) (*Worker, error) {
	ids, err := activeJobIDs(s.db, w.ID)
	if err != nil {
		return nil, err
	}
	w.ActiveJobIDs = ids
	w.CancellingJobIDs, err = cancellingJobIDs(s.db, w.ID)
	if err != nil {
		return nil, err
	}
	return w, nil
}

func cancellingJobIDs(q interface {
	Query(query string, args ...any) (*sql.Rows, error)
}, workerID string) ([]string, error) {
	rows, err := q.Query(`SELECT id FROM jobs WHERE worker_id=? AND status='cancelling' ORDER BY submitted_at`, workerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func scanWorker(row interface{ Scan(...any) error }) (*Worker, error) {
	var w Worker
	var caps string
	var seen int64
	if err := row.Scan(&w.ID, &caps, &seen); err != nil {
		return nil, err
	}
	w.LastSeenAt = time.Unix(0, seen).UTC()
	if err := json.Unmarshal([]byte(caps), &w.Capabilities); err != nil {
		return nil, fmt.Errorf("corrupt worker capabilities %s: %w", w.ID, err)
	}
	w.Capabilities = normalizeCapabilities(w.Capabilities)
	return &w, nil
}

func (s *SQLiteStore) RegisterWorker(req RegisterWorkerRequest, now time.Time) (*Worker, error) {
	caps := normalizeCapabilities(req.Capabilities)
	raw, err := json.Marshal(caps)
	if err != nil {
		return nil, err
	}
	id := req.ID
	if id == "" {
		id = newID("worker")
	}
	_, err = s.db.Exec(`INSERT INTO workers(id,capabilities,last_seen_at)
		VALUES(?,?,?)
		ON CONFLICT(id) DO UPDATE SET capabilities=excluded.capabilities,
		last_seen_at=excluded.last_seen_at`, id, string(raw), now.UTC().UnixNano())
	if err != nil {
		return nil, err
	}
	w, err := scanWorker(s.db.QueryRow(
		`SELECT id,capabilities,last_seen_at FROM workers WHERE id=?`, id))
	if err != nil {
		return nil, err
	}
	return s.workerWithActive(w)
}

func (s *SQLiteStore) Heartbeat(id string, req HeartbeatRequest, now time.Time) (*Worker, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	w, err := scanWorker(tx.QueryRow(
		`SELECT id,capabilities,last_seen_at FROM workers WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if req.Capabilities != nil {
		w.Capabilities = normalizeCapabilities(*req.Capabilities)
		raw, _ := json.Marshal(w.Capabilities)
		if _, err := tx.Exec(`UPDATE workers SET capabilities=? WHERE id=?`,
			string(raw), id); err != nil {
			return nil, err
		}
	}
	owned, err := activeJobIDs(tx, id)
	if err != nil {
		return nil, err
	}
	ownedSet := map[string]bool{}
	for _, j := range owned {
		ownedSet[j] = true
	}
	nowNano := now.UTC().UnixNano()
	leaseExpiresAt := now.UTC().Add(s.leaseDuration)
	lost := make([]JobClaim, 0)
	for _, claim := range req.Claims {
		job, err := scanJob(tx.QueryRow(
			`SELECT `+jobColumns+` FROM jobs WHERE id=?`, claim.JobID))
		if errors.Is(err, sql.ErrNoRows) {
			lost = append(lost, claim)
			continue
		}
		if err != nil {
			return nil, err
		}
		if job.WorkerID != id {
			lost = append(lost, claim)
			continue
		}
		switch {
		case heartbeatClaimLost(job, claim, ownedSet[claim.JobID]):
			lost = append(lost, claim)
		case job.Status.terminal():
			// A heartbeat can race with a successful completion. A terminal
			// job needs no lease refresh; only a stale claim is reported lost.
		default:
			refreshClaimedJob(job, now.UTC(), leaseExpiresAt)
			res, err := tx.Exec(`UPDATE jobs SET status=?, updated_at=?,
				lease_expires_at=? WHERE id=? AND attempt=? AND lease_token=?`,
				string(job.Status), job.UpdatedAt.UnixNano(),
				job.LeaseExpiresAt.UnixNano(), claim.JobID,
				claim.Attempt, claim.LeaseToken)
			if err != nil {
				return nil, err
			}
			if affected, err := res.RowsAffected(); err != nil || affected == 0 {
				lost = append(lost, claim)
			}
		}
	}
	if _, err := tx.Exec(`UPDATE workers SET last_seen_at=? WHERE id=?`,
		nowNano, id); err != nil {
		return nil, err
	}
	cancelling, err := cancellingJobIDs(tx, id)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	w.LastSeenAt = now.UTC()
	w.ActiveJobIDs = owned
	w.CancellingJobIDs = cancelling
	w.LostClaims = lost
	return w, nil
}

func (s *SQLiteStore) ListWorkers() ([]*Worker, error) {
	rows, err := s.db.Query(
		`SELECT id,capabilities,last_seen_at FROM workers ORDER BY id`)
	if err != nil {
		return nil, err
	}
	var out []*Worker
	for rows.Next() {
		w, err := scanWorker(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for _, w := range out {
		ids, err := activeJobIDs(s.db, w.ID)
		if err != nil {
			return nil, err
		}
		w.ActiveJobIDs = ids
		ids, err = cancellingJobIDs(s.db, w.ID)
		if err != nil {
			return nil, err
		}
		w.CancellingJobIDs = ids
	}
	return out, nil
}

func (s *SQLiteStore) ClaimNext(workerID string, now time.Time) (*Job, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	w, err := scanWorker(tx.QueryRow(
		`SELECT id,capabilities,last_seen_at FROM workers WHERE id=?`, workerID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	active, err := activeJobIDs(tx, workerID)
	if err != nil {
		return nil, err
	}
	if len(active) >= w.Capabilities.Slots {
		return nil, ErrWorkerBusy
	}
	if s.globalQuota > 0 {
		var activeCount int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM jobs WHERE status IN ('assigned','running','cancelling')`).Scan(&activeCount); err != nil {
			return nil, err
		}
		if activeCount >= s.globalQuota {
			return nil, ErrGlobalQuota
		}
	}
	job, err := scanJob(tx.QueryRow(
		`SELECT ` + jobColumns + ` FROM jobs WHERE status='queued'
		 ORDER BY submitted_at, id LIMIT 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	leaseToken := newID("lease")
	leaseExpiresAt := now.UTC().Add(s.leaseDuration)
	assignJob(job, workerID, leaseToken, now.UTC(), leaseExpiresAt)
	if _, err := tx.Exec(`UPDATE jobs SET status=?, worker_id=?, attempt=?,
		generation=?, lease_token=?, updated_at=?, lease_expires_at=?
		WHERE id=? AND status='queued'`,
		string(job.Status), workerID, job.Attempt, job.Generation, job.LeaseToken,
		job.UpdatedAt.UnixNano(), leaseExpiresAt.UnixNano(), job.ID); err != nil {
		return nil, err
	}
	return job, tx.Commit()
}

func (s *SQLiteStore) Complete(id string, req CompleteJobRequest, now time.Time) (*Job, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	job, err := scanJob(tx.QueryRow(`SELECT `+jobColumns+` FROM jobs WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := validateCompleteRequest(job, req); err != nil {
		return nil, err
	}
	if job.Status.terminal() {
		return job, nil
	}
	applyComplete(job, req, now.UTC())
	artifacts, _ := json.Marshal(job.Artifacts)
	if _, err := tx.Exec(`UPDATE jobs SET status=?, error=?, artifacts=?,
		updated_at=?, lease_expires_at=NULL WHERE id=?`,
		string(job.Status), job.Error, string(artifacts),
		job.UpdatedAt.UnixNano(), id); err != nil {
		return nil, err
	}
	return job, tx.Commit()
}

func (s *SQLiteStore) ExpireLeases(now time.Time) (int, error) {
	nowNano := now.UTC().UnixNano()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// ORDER BY keeps processing order deterministic (submitted_at, id), matching
	// ListJobs and MemoryStore.ExpireLeases.
	rows, err := tx.Query(`SELECT `+jobColumns+` FROM jobs
		WHERE lease_expires_at IS NOT NULL AND lease_expires_at <= ?
		AND status NOT IN ('succeeded','failed','cancelled','expired')
		ORDER BY submitted_at, id`, nowNano)
	if err != nil {
		return 0, err
	}
	var expired []*Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		expired = append(expired, j)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	count := 0
	for _, job := range expired {
		status, worker, errText := leaseExpiryOutcome(job)
		if _, err := tx.Exec(`UPDATE jobs SET status=?, worker_id=?, error=?,
			lease_token='', updated_at=?, lease_expires_at=NULL WHERE id=?`,
			string(status), worker, errText, nowNano, job.ID); err != nil {
			return 0, err
		}
		count++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}

// ListJobs returns jobs filtered by status ("" = all), ordered by
// submission time.
func (s *SQLiteStore) ListJobs(status JobStatus, limit int) ([]*Job, error) {
	query := `SELECT ` + jobColumns + ` FROM jobs`
	var args []any
	if status != "" {
		query += ` WHERE status=?`
		args = append(args, string(status))
	}
	query += ` ORDER BY submitted_at, id`
	if limit > 0 {
		query += fmt.Sprintf(` LIMIT %d`, limit)
	}
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*Job, 0)
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, job)
	}
	return out, rows.Err()
}

// RequeueJob returns an expired or failed job to the queue with a fresh
// attempt budget. Only terminal dead-letter states are eligible. Generation is
// deliberately retained so the next claim gets a new artifact namespace.
func (s *SQLiteStore) RequeueJob(id string, now time.Time) (*Job, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	job, err := scanJob(tx.QueryRow(`SELECT `+jobColumns+` FROM jobs WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if job.Status != StatusExpired && job.Status != StatusFailed {
		return nil, ErrInvalidState
	}
	resetJobForRequeue(job, now.UTC())
	if _, err := tx.Exec(`UPDATE jobs SET status='queued', worker_id='',
		attempt=0, error='', artifacts='[]', lease_token='', updated_at=?,
		lease_expires_at=NULL WHERE id=?`, job.UpdatedAt.UnixNano(), id); err != nil {
		return nil, err
	}
	return job, tx.Commit()
}

// Stats reports queue depth and worker counts for /metrics and /readyz.
func (s *SQLiteStore) Stats() (StoreStats, error) {
	var st StoreStats
	st.GlobalQuota = s.globalQuota
	row := s.db.QueryRow(`SELECT
		COALESCE(SUM(CASE WHEN status='queued' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN status IN
			('assigned','running','cancelling') THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN status IN
			('succeeded','failed','cancelled','expired') THEN 1 ELSE 0 END),0),
		COUNT(*) FROM jobs`)
	if err := row.Scan(&st.QueueDepth, &st.ActiveJobs, &st.TerminalJobs, &st.TotalJobs); err != nil {
		return st, err
	}
	row = s.db.QueryRow(`SELECT COUNT(*) FROM workers`)
	if err := row.Scan(&st.Workers); err != nil {
		return st, err
	}
	return st, nil
}
