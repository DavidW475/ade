package store

import (
	"context"
	"fmt"
	"time"

	"github.com/DavidW475/ade/internal/apperr"
)

// RunRetry records a retry of a run (#131).
type RunRetry struct {
	TS             time.Time `json:"ts"`
	FromStep       string    `json:"from_step"`
	PrevStatus     string    `json:"prev_status"`
	PrevError      string    `json:"prev_error,omitempty"`
	By             string    `json:"by,omitempty"`
	AddedBudgetUSD float64   `json:"added_budget_usd,omitempty"`
}

// RetryRun continues a failed or canceled run: it creates a new pass (status pending) for each
// of positions, sets the run back to running at current, raises its budget by r.AddedBudgetUSD,
// records the retry and marks a triggered run as not yet reported (its end is reported again).
func (s *Store) RetryRun(ctx context.Context, runID string, current int, positions []int, r RunRetry) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var next int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(idx), -1) + 1 FROM run_steps WHERE run_id = ?`, runID).Scan(&next); err != nil {
		return err
	}
	for _, pos := range positions {
		res, err := tx.ExecContext(ctx, `INSERT INTO run_steps (run_id, idx, pos, grp, iteration, name, kind, role, read_only, output)
			SELECT run_id, ?, pos, grp, iteration + 1, name, kind, role, read_only, output FROM run_steps
			WHERE run_id = ? AND pos = ? ORDER BY iteration DESC LIMIT 1`, next, runID, pos)
		if err != nil {
			return fmt.Errorf("create pass: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return apperr.NotFound("step %d of run %s not found", pos, runID)
		}
		next++
	}
	res, err := tx.ExecContext(ctx, `UPDATE runs SET current = ?, status = ?, error = '', ended_at = NULL,
		budget_usd = CASE WHEN ? > 0 THEN budget_usd + ? ELSE budget_usd END,
		updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
		WHERE id = ?`, current, RunRunning, r.AddedBudgetUSD, r.AddedBudgetUSD, runID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return apperr.NotFound("run %s not found", runID)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO run_retries (run_id, from_step, prev_status, prev_error, by_user, added_budget_usd)
		VALUES (?, ?, ?, ?, ?, ?)`, runID, r.FromStep, r.PrevStatus, r.PrevError, r.By, r.AddedBudgetUSD); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE trigger_runs SET reported = 0 WHERE run_id = ?`, runID); err != nil {
		return err
	}
	return tx.Commit()
}

// ListRunRetries returns the retries of a run, oldest first.
func (s *Store) ListRunRetries(ctx context.Context, runID string) ([]RunRetry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ts, from_step, prev_status, prev_error, by_user, added_budget_usd
		FROM run_retries WHERE run_id = ? ORDER BY id`, runID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []RunRetry{}
	for rows.Next() {
		var r RunRetry
		var ts string
		if err := rows.Scan(&ts, &r.FromStep, &r.PrevStatus, &r.PrevError, &r.By, &r.AddedBudgetUSD); err != nil {
			return nil, err
		}
		r.TS = parseTime(ts)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ReplaceTriggerRun records run as the trigger's run for key instead of the previous one (start
// a new run for an issue, #131); it is reported again at its end.
func (s *Store) ReplaceTriggerRun(ctx context.Context, tr *TriggerRun) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO trigger_runs (project_id, trigger, key, run_id) VALUES (?, ?, ?, ?)
		ON CONFLICT (project_id, trigger, key) DO UPDATE SET run_id = excluded.run_id, reported = 0,
		created_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`, tr.ProjectID, tr.Trigger, tr.Key, tr.RunID)
	return err
}

// GetTriggerRun returns the trigger's run for key (NotFound: none).
func (s *Store) GetTriggerRun(ctx context.Context, projectID, trigger, key string) (*TriggerRun, error) {
	trs, err := s.ListTriggerRuns(ctx, TriggerRunFilter{ProjectID: projectID, Trigger: trigger})
	if err != nil {
		return nil, err
	}
	for i := range trs {
		if trs[i].Key == key {
			return &trs[i], nil
		}
	}
	return nil, apperr.NotFound("trigger %s has no run for %s", trigger, key)
}
