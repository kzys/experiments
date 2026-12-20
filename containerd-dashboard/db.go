package main

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"regexp"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schema string

// createDB writes runs to a new SQLite database at path. It needs the merged
// pull requests by commit to tell which runs tested merged code.
func createDB(ctx context.Context, path string, runs []Run, merged map[string]MergedPull, samples []TestSample) (err error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := db.Close(); err == nil {
			err = cerr
		}
	}()
	if _, err := db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("creating %s: %w", path, err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, r := range runs {
		if len(r.Jobs) == 0 {
			continue // neither passed nor failed
		}
		if err := insertRun(ctx, tx, r, merged); err != nil {
			return fmt.Errorf("run %d: %w", r.ID, err)
		}
	}
	for _, s := range samples {
		for _, j := range s.Jobs {
			for _, t := range j.Tests {
				if _, err := tx.ExecContext(ctx, "INSERT INTO test_times VALUES (?, ?, ?)", j.JobID, t.Name, t.Seconds); err != nil {
					return fmt.Errorf("test times of run %d: %w", s.RunID, err)
				}
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "VACUUM")
	return err
}

func insertRun(ctx context.Context, tx *sql.Tx, r Run, merged map[string]MergedPull) error {
	base := sql.NullString{String: r.Base, Valid: r.Base != ""}
	var pull sql.NullInt64
	var source string
	switch r.Trigger {
	case MergeQueue:
		source = "merge_queue"
	case Schedule:
		source = "scheduled"
	case PullRequest:
		source = "other_pr"
		if p, ok := merged[r.Commit]; ok {
			source = "merged_pr"
			base = sql.NullString{String: p.Base, Valid: true}
			pull = sql.NullInt64{Int64: int64(p.Number), Valid: true}
		}
	default:
		return fmt.Errorf("unknown trigger %q", r.Trigger)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO runs VALUES (?, ?, ?, ?, ?, ?, ?)",
		r.ID, sqlTime(r.CreatedAt), r.Workflow, source, base, pull, r.Attempt); err != nil {
		return err
	}
	for _, j := range r.Jobs {
		var step sql.NullString
		if j.Failure != nil {
			step = sql.NullString{String: stepName(j.Failure.Step), Valid: j.Failure.Step != ""}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO jobs VALUES (?, ?, ?, ?, ?, ?, ?)",
			j.ID, r.ID, j.Name, sqlTime(j.StartedAt), j.Seconds, j.Failure != nil, step); err != nil {
			return err
		}
		for _, s := range j.Steps {
			if _, err := tx.ExecContext(ctx, "INSERT INTO steps VALUES (?, ?, ?)", j.ID, stepName(s.Name), s.Seconds); err != nil {
				return err
			}
		}
		if j.Failure == nil {
			continue
		}
		for _, t := range j.Failure.Tests {
			if _, err := tx.ExecContext(ctx, "INSERT INTO failed_tests VALUES (?, ?, ?)", j.ID, topLevelTest(t), t); err != nil {
				return err
			}
		}
	}
	return nil
}

var actionCommitRE = regexp.MustCompile(`@[0-9a-f]{40}$`)

// stepName strips the commit that an action is pinned to, so that a step keeps
// its name when the action is updated.
func stepName(step string) string {
	return actionCommitRE.ReplaceAllString(step, "")
}

// sqlTime formats t the way SQLite's datetime function does, so that times
// compare as strings.
func sqlTime(t time.Time) string {
	return t.UTC().Format(time.DateTime)
}
