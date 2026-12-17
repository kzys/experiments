package main

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"slices"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schema string

// createDB writes runs to a new SQLite database at path.
func createDB(ctx context.Context, path string, runs []Run) (err error) {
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
		if err := insertRun(ctx, tx, r); err != nil {
			return fmt.Errorf("run %d: %w", r.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "VACUUM")
	return err
}

func insertRun(ctx context.Context, tx *sql.Tx, r Run) error {
	base := sql.NullString{String: r.Base, Valid: r.Base != ""}
	if _, err := tx.ExecContext(ctx, "INSERT INTO runs VALUES (?, ?, ?)", r.ID, sqlTime(r.CreatedAt), base); err != nil {
		return err
	}
	for _, j := range r.Jobs {
		var step sql.NullString
		if j.Failure != nil {
			step = sql.NullString{String: j.Failure.Step, Valid: j.Failure.Step != ""}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO jobs VALUES (?, ?, ?, ?, ?, ?, ?)",
			j.ID, r.ID, j.Name, sqlTime(j.StartedAt), j.Seconds, outcome(r, j), step); err != nil {
			return err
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

// outcome returns the value of jobs.outcome for a job of r.
func outcome(r Run, j Job) string {
	if j.Failure == nil {
		return "passed"
	}
	if slices.ContainsFunc(r.Jobs, func(later Job) bool {
		return later.Name == j.Name && later.Failure == nil && later.StartedAt.After(j.StartedAt)
	}) {
		return "flaked"
	}
	return "failed"
}

// sqlTime formats t the way SQLite's datetime function does, so that times
// compare as strings.
func sqlTime(t time.Time) string {
	return t.UTC().Format(time.DateTime)
}
