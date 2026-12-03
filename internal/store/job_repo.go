package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

// ErrJobLeaseLost is returned when a worker attempts to heartbeat, complete, or fail
// a job whose lock token has already been reclaimed or cleared.
var ErrJobLeaseLost = errors.New("job lease lost")

type Job struct {
	ID          string
	WorkspaceID *string
	Kind        string
	Payload     string
	Status      string // pending, running, done, failed, dead
	RunAfter    time.Time
	Attempts    int
	MaxAttempts int
	LockedBy    *string
	LockedUntil *time.Time
	LastError   *string
	CreatedAt   time.Time
	FinishedAt  *time.Time
}

func (s *Store) EnqueueJob(ctx context.Context, workspaceID *string, kind, payload string, runAfter time.Time, maxAttempts int) (Job, error) {
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	if payload == "" {
		payload = "{}"
	}
	now := time.Now().UTC()
	if runAfter.IsZero() {
		runAfter = now
	}
	runAfter = runAfter.UTC()

	job := Job{
		ID:          ids.New(),
		WorkspaceID: workspaceID,
		Kind:        kind,
		Payload:     payload,
		Status:      "pending",
		RunAfter:    runAfter,
		Attempts:    0,
		MaxAttempts: maxAttempts,
		CreatedAt:   now,
	}

	query := `INSERT INTO job (id, workspace_id, kind, payload, status, run_after, attempts, max_attempts, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);`
	_, err := s.writer.ExecContext(ctx, query, job.ID, nullStringPtr(job.WorkspaceID), job.Kind, job.Payload, job.Status, formatTime(job.RunAfter), job.Attempts, job.MaxAttempts, formatTime(job.CreatedAt))
	if err != nil {
		return Job{}, err
	}
	return job, nil
}

// EnqueueSingletonJob atomically inserts a new pending job of kind only if no pending or running
// job of that kind already exists. Returns (job, true, nil) when inserted, or (Job{}, false, nil)
// when an active instance is already queued/running.
func (s *Store) EnqueueSingletonJob(ctx context.Context, workspaceID *string, kind, payload string, runAfter time.Time, maxAttempts int) (Job, bool, error) {
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	if payload == "" {
		payload = "{}"
	}
	now := time.Now().UTC()
	if runAfter.IsZero() {
		runAfter = now
	}
	runAfter = runAfter.UTC()

	var job Job
	var created bool
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		if s.isPostgres() {
			// Serialize singleton job checks for this kind across concurrent server replicas.
			if _, err := tx.ExecContext(ctx, s.rebind(`SELECT pg_advisory_xact_lock(hashtext(?));`), kind); err != nil {
				return err
			}
		}
		var activeCount int
		if err := tx.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM job WHERE kind = ? AND status IN ('pending', 'running');`), kind).Scan(&activeCount); err != nil {
			return err
		}
		if activeCount > 0 {
			return nil
		}
		job = Job{
			ID:          ids.New(),
			WorkspaceID: workspaceID,
			Kind:        kind,
			Payload:     payload,
			Status:      "pending",
			RunAfter:    runAfter,
			Attempts:    0,
			MaxAttempts: maxAttempts,
			CreatedAt:   now,
		}
		query := s.rebind(`INSERT INTO job (id, workspace_id, kind, payload, status, run_after, attempts, max_attempts, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);`)
		if _, err := tx.ExecContext(ctx, query, job.ID, nullStringPtr(job.WorkspaceID), job.Kind, job.Payload, job.Status, formatTime(job.RunAfter), job.Attempts, job.MaxAttempts, formatTime(job.CreatedAt)); err != nil {
			return err
		}
		created = true
		return nil
	})
	if err != nil {
		return Job{}, false, err
	}
	return job, created, nil
}

// EnqueueDueSingletonJob atomically inserts a pending maintenance job of kind only if no
// pending/running instance exists and no prior 'done' instance finished within interval.
// Returns (job, lastFinishedAt, created, err).
func (s *Store) EnqueueDueSingletonJob(ctx context.Context, workspaceID *string, kind, payload string, now time.Time, interval time.Duration, maxAttempts int) (Job, time.Time, bool, error) {
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	if payload == "" {
		payload = "{}"
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	var job Job
	var lastFinished time.Time
	var created bool
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		if s.isPostgres() {
			if _, err := tx.ExecContext(ctx, s.rebind(`SELECT pg_advisory_xact_lock(hashtext(?));`), kind); err != nil {
				return err
			}
		}
		var activeCount int
		if err := tx.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM job WHERE kind = ? AND status IN ('pending', 'running');`), kind).Scan(&activeCount); err != nil {
			return err
		}
		if activeCount > 0 {
			return nil
		}
		var lastDone SQLNullTime
		if err := tx.QueryRowContext(ctx, s.rebind(`SELECT MAX(finished_at) FROM job WHERE kind = ? AND status = 'done' AND finished_at IS NOT NULL;`), kind).Scan(&lastDone); err != nil {
			return err
		}
		if lastDone.Valid {
			lastFinished = lastDone.Time.UTC()
			if interval > 0 && now.Before(lastFinished.Add(interval)) {
				return nil
			}
		}
		job = Job{
			ID:          ids.New(),
			WorkspaceID: workspaceID,
			Kind:        kind,
			Payload:     payload,
			Status:      "pending",
			RunAfter:    now,
			Attempts:    0,
			MaxAttempts: maxAttempts,
			CreatedAt:   now,
		}
		query := s.rebind(`INSERT INTO job (id, workspace_id, kind, payload, status, run_after, attempts, max_attempts, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);`)
		if _, err := tx.ExecContext(ctx, query, job.ID, nullStringPtr(job.WorkspaceID), job.Kind, job.Payload, job.Status, formatTime(job.RunAfter), job.Attempts, job.MaxAttempts, formatTime(job.CreatedAt)); err != nil {
			return err
		}
		created = true
		return nil
	})
	if err != nil {
		return Job{}, time.Time{}, false, err
	}
	return job, lastFinished, created, nil
}

// ClaimJob atomically claims the next ready pending job (or expired running lease) using UPDATE ... RETURNING.
func (s *Store) ClaimJob(ctx context.Context, workerID, kind string, now time.Time, lockDuration time.Duration) (Job, error) {
	if lockDuration <= 0 {
		lockDuration = 5 * time.Minute
	}
	nowUTC := now.UTC()
	nowStr := formatTime(nowUTC)
	lockUntil := nowUTC.Add(lockDuration)
	lockUntilStr := formatTime(lockUntil)

	var job Job
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		skipLocked := ""
		if s.isPostgres() {
			skipLocked = "\n\t\t\t\tFOR UPDATE SKIP LOCKED"
		}
		query := s.rebind(`
			UPDATE job
			SET status = 'running',
				attempts = attempts + 1,
				locked_by = ?,
				locked_until = ?
			WHERE id = (
				SELECT id FROM job
				WHERE (
					(status = 'pending' AND run_after <= ?)
					OR (status = 'running' AND locked_until IS NOT NULL AND locked_until <= ?)
				)
				AND (kind = ? OR ? = '')
				ORDER BY run_after ASC, id ASC
				LIMIT 1` + skipLocked + `
			)
			RETURNING id, workspace_id, kind, payload, status, run_after, attempts, max_attempts, locked_by, locked_until, last_error, created_at, finished_at;
		`)
		row := tx.QueryRowContext(ctx, query, workerID, lockUntilStr, nowStr, nowStr, kind, kind)
		var wsID, lockedBy, lastErr sql.NullString
		var lockedUntilTS, finishedAtTS SQLNullTime
		var runAfterTS, createdAtTS SQLTime

		if err := row.Scan(&job.ID, &wsID, &job.Kind, &job.Payload, &job.Status, &runAfterTS, &job.Attempts, &job.MaxAttempts, &lockedBy, &lockedUntilTS, &lastErr, &createdAtTS, &finishedAtTS); err != nil {
			return err
		}
		if wsID.Valid {
			v := wsID.String
			job.WorkspaceID = &v
		}
		if lockedBy.Valid {
			v := lockedBy.String
			job.LockedBy = &v
		}
		job.LockedUntil = lockedUntilTS.Ptr()
		if lastErr.Valid {
			v := lastErr.String
			job.LastError = &v
		}
		job.RunAfter = runAfterTS.Time()
		job.CreatedAt = createdAtTS.Time()
		job.FinishedAt = finishedAtTS.Ptr()
		return nil
	})
	if err != nil {
		return Job{}, err
	}
	return job, nil
}

func (s *Store) CompleteJob(ctx context.Context, jobID string, now time.Time) error {
	_, err := s.writer.ExecContext(ctx,
		`UPDATE job SET status = 'done', locked_by = NULL, locked_until = NULL, finished_at = ? WHERE id = ?;`,
		formatTime(now), jobID)
	return err
}

// HeartbeatJob extends locked_until iff the job is still running and owned by lockedBy.
func (s *Store) HeartbeatJob(ctx context.Context, jobID, lockedBy string, lockedUntil time.Time) error {
	res, err := s.writer.ExecContext(ctx,
		`UPDATE job SET locked_until = ? WHERE id = ? AND status = 'running' AND locked_by = ?;`,
		formatTime(lockedUntil), jobID, lockedBy)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrJobLeaseLost
	}
	return nil
}

// CompleteJobFenced marks jobID done iff it is still running and owned by lockedBy.
func (s *Store) CompleteJobFenced(ctx context.Context, jobID, lockedBy string, now time.Time) error {
	res, err := s.writer.ExecContext(ctx,
		`UPDATE job SET status = 'done', locked_by = NULL, locked_until = NULL, finished_at = ? WHERE id = ? AND status = 'running' AND locked_by = ?;`,
		formatTime(now), jobID, lockedBy)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrJobLeaseLost
	}
	return nil
}

// FailJob records an execution error and either schedules a retry (pending) or marks the job dead when attempts >= max_attempts.
func (s *Store) FailJob(ctx context.Context, jobID, errMsg string, nextRunAfter, now time.Time) (bool, error) {
	becameDead := false
	nowStr := formatTime(now)
	nextStr := formatTime(nextRunAfter)

	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var attempts, maxAttempts int
		if err := tx.QueryRowContext(ctx, `SELECT attempts, max_attempts FROM job WHERE id = ?;`, jobID).Scan(&attempts, &maxAttempts); err != nil {
			return err
		}
		if attempts >= maxAttempts {
			becameDead = true
			_, err := tx.ExecContext(ctx,
				`UPDATE job SET status = 'dead', last_error = ?, locked_by = NULL, locked_until = NULL, finished_at = ? WHERE id = ?;`,
				errMsg, nowStr, jobID)
			return err
		}
		_, err := tx.ExecContext(ctx,
			`UPDATE job SET status = 'pending', last_error = ?, run_after = ?, locked_by = NULL, locked_until = NULL WHERE id = ?;`,
			errMsg, nextStr, jobID)
		return err
	})
	return becameDead, err
}

// FailJobFenced records an execution error iff the job is still running and owned by lockedBy.
func (s *Store) FailJobFenced(ctx context.Context, jobID, lockedBy, errMsg string, nextRunAfter, now time.Time) (bool, error) {
	becameDead := false
	nowStr := formatTime(now)
	nextStr := formatTime(nextRunAfter)

	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var attempts, maxAttempts int
		var status string
		var curLockedBy sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT attempts, max_attempts, status, locked_by FROM job WHERE id = ?;`, jobID).Scan(&attempts, &maxAttempts, &status, &curLockedBy); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrJobLeaseLost
			}
			return err
		}
		if status != "running" || !curLockedBy.Valid || curLockedBy.String != lockedBy {
			return ErrJobLeaseLost
		}
		var res sql.Result
		var err error
		if attempts >= maxAttempts {
			becameDead = true
			res, err = tx.ExecContext(ctx,
				`UPDATE job SET status = 'dead', last_error = ?, locked_by = NULL, locked_until = NULL, finished_at = ? WHERE id = ? AND status = 'running' AND locked_by = ?;`,
				errMsg, nowStr, jobID, lockedBy)
		} else {
			res, err = tx.ExecContext(ctx,
				`UPDATE job SET status = 'pending', last_error = ?, run_after = ?, locked_by = NULL, locked_until = NULL WHERE id = ? AND status = 'running' AND locked_by = ?;`,
				errMsg, nextStr, jobID, lockedBy)
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			becameDead = false
			return ErrJobLeaseLost
		}
		return nil
	})
	return becameDead, err
}

func (s *Store) GetJob(ctx context.Context, jobID string) (Job, error) {
	query := `SELECT id, workspace_id, kind, payload, status, run_after, attempts, max_attempts, locked_by, locked_until, last_error, created_at, finished_at
		FROM job WHERE id = ?;`
	row := s.writer.QueryRowContext(ctx, query, jobID)
	var job Job
	var wsID, lockedBy, lastErr sql.NullString
	var lockedUntilTS, finishedAtTS SQLNullTime
	var runAfterTS, createdAtTS SQLTime
	if err := row.Scan(&job.ID, &wsID, &job.Kind, &job.Payload, &job.Status, &runAfterTS, &job.Attempts, &job.MaxAttempts, &lockedBy, &lockedUntilTS, &lastErr, &createdAtTS, &finishedAtTS); err != nil {
		return Job{}, err
	}
	if wsID.Valid {
		v := wsID.String
		job.WorkspaceID = &v
	}
	if lockedBy.Valid {
		v := lockedBy.String
		job.LockedBy = &v
	}
	job.LockedUntil = lockedUntilTS.Ptr()
	if lastErr.Valid {
		v := lastErr.String
		job.LastError = &v
	}
	job.RunAfter = runAfterTS.Time()
	job.CreatedAt = createdAtTS.Time()
	job.FinishedAt = finishedAtTS.Ptr()
	return job, nil
}

func (s *Store) PruneJobs(ctx context.Context, olderThan time.Time) (int64, error) {
	res, err := s.writer.ExecContext(ctx, `DELETE FROM job WHERE status IN ('done', 'dead') AND finished_at IS NOT NULL AND finished_at < ? AND locked_by IS NULL;`, formatTime(olderThan))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
