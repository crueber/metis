package store

import (
	"context"
	"database/sql"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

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
		query := `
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
				LIMIT 1
			)
			RETURNING id, workspace_id, kind, payload, status, run_after, attempts, max_attempts, locked_by, locked_until, last_error, created_at, finished_at;
		`
		row := tx.QueryRowContext(ctx, query, workerID, lockUntilStr, nowStr, nowStr, kind, kind)
		var wsID, lockedBy, lockedUntilStr, lastErr, finishedStr sql.NullString
		var runAfterStr, createdAtStr string

		if err := row.Scan(&job.ID, &wsID, &job.Kind, &job.Payload, &job.Status, &runAfterStr, &job.Attempts, &job.MaxAttempts, &lockedBy, &lockedUntilStr, &lastErr, &createdAtStr, &finishedStr); err != nil {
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
		if lockedUntilStr.Valid {
			if t, err := parseTime(lockedUntilStr.String); err == nil {
				job.LockedUntil = &t
			}
		}
		if lastErr.Valid {
			v := lastErr.String
			job.LastError = &v
		}
		if t, err := parseTime(runAfterStr); err == nil {
			job.RunAfter = t
		}
		if t, err := parseTime(createdAtStr); err == nil {
			job.CreatedAt = t
		}
		if finishedStr.Valid {
			if t, err := parseTime(finishedStr.String); err == nil {
				job.FinishedAt = &t
			}
		}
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

func (s *Store) GetJob(ctx context.Context, jobID string) (Job, error) {
	query := `SELECT id, workspace_id, kind, payload, status, run_after, attempts, max_attempts, locked_by, locked_until, last_error, created_at, finished_at
		FROM job WHERE id = ?;`
	row := s.reader.QueryRowContext(ctx, query, jobID)
	var job Job
	var wsID, lockedBy, lockedUntilStr, lastErr, finishedStr sql.NullString
	var runAfterStr, createdAtStr string
	if err := row.Scan(&job.ID, &wsID, &job.Kind, &job.Payload, &job.Status, &runAfterStr, &job.Attempts, &job.MaxAttempts, &lockedBy, &lockedUntilStr, &lastErr, &createdAtStr, &finishedStr); err != nil {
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
	if lockedUntilStr.Valid {
		if t, err := parseTime(lockedUntilStr.String); err == nil {
			job.LockedUntil = &t
		}
	}
	if lastErr.Valid {
		v := lastErr.String
		job.LastError = &v
	}
	if t, err := parseTime(runAfterStr); err == nil {
		job.RunAfter = t
	}
	if t, err := parseTime(createdAtStr); err == nil {
		job.CreatedAt = t
	}
	if finishedStr.Valid {
		if t, err := parseTime(finishedStr.String); err == nil {
			job.FinishedAt = &t
		}
	}
	return job, nil
}

func (s *Store) PruneJobs(ctx context.Context, olderThan time.Time) (int64, error) {
	res, err := s.writer.ExecContext(ctx, `DELETE FROM job WHERE status IN ('done', 'dead') AND finished_at IS NOT NULL AND finished_at < ?;`, formatTime(olderThan))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
