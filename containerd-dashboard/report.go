package main

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	reportDays = 30 // covered by everything but the weekly chart
	maxWeeks   = 13
)

// A Report is what the summary page shows.
type Report struct {
	GeneratedAt time.Time
	// Since is when the last reportDays days, or the data, started.
	Since      time.Time
	Runs       int
	FlakyRuns  int
	FlakedJobs int
	Weeks      []Week
	Tests      []TestRow
	Steps      []StepRow
	Jobs       []JobRow
	Branches   []BranchRow
}

// A Week counts the runs created in the seven days from Start.
type Week struct {
	Start     time.Time
	Runs      int
	FlakyRuns int
}

// A TestRow counts the flaked jobs in which a test failed.
type TestRow struct {
	Name     string
	Subtests []string // without the name of the test
	Jobs     int
	Runs     int
	LastSeen string
}

// A StepRow counts the flaked jobs that failed in a step without naming a
// test.
type StepRow struct {
	Name     string
	Jobs     int
	LastSeen string
}

// A JobRow counts the executions of a job.
type JobRow struct {
	Name       string
	Executions int
	Failed     int // including the flaked ones
	Flaked     int
	Minutes    int // on average
}

// A BranchRow counts the runs for changes to a branch.
type BranchRow struct {
	Name       string
	Runs       int
	FailedRuns int
	FlakyRuns  int
}

// queryReport reads the report as of now from a database that createDB made.
func queryReport(ctx context.Context, db *sql.DB, now time.Time) (Report, error) {
	// Count whole days, as the filters of the failures page do.
	end := now.UTC().Truncate(24*time.Hour).AddDate(0, 0, 1)
	rep := Report{GeneratedAt: now, Since: end.AddDate(0, 0, -reportDays)}
	var first sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT min(created_at) FROM runs").Scan(&first); err != nil {
		return Report{}, err
	}
	if !first.Valid {
		return rep, nil
	}
	start, err := time.Parse(time.DateTime, first.String)
	if err != nil {
		return Report{}, err
	}
	start = start.Truncate(24 * time.Hour)
	if start.After(rep.Since) {
		rep.Since = start
	}
	since := sqlTime(rep.Since)

	if err := db.QueryRowContext(ctx, `
		SELECT count(DISTINCT r.id), count(DISTINCT r.id) FILTER (WHERE j.outcome = 'flaked'),
		       count(*) FILTER (WHERE j.outcome = 'flaked')
		FROM runs r LEFT JOIN jobs j ON j.run_id = r.id
		WHERE r.created_at >= ?`, since).Scan(&rep.Runs, &rep.FlakyRuns, &rep.FlakedJobs); err != nil {
		return Report{}, err
	}

	for i := maxWeeks; i > 0; i-- {
		w := Week{Start: end.AddDate(0, 0, -7*i)}
		// Leave out weeks that the data doesn't fully cover.
		if w.Start.Before(start) {
			continue
		}
		if err := db.QueryRowContext(ctx, `
			SELECT count(DISTINCT r.id), count(DISTINCT r.id) FILTER (WHERE j.outcome = 'flaked')
			FROM runs r LEFT JOIN jobs j ON j.run_id = r.id
			WHERE r.created_at >= ? AND r.created_at < ?`,
			sqlTime(w.Start), sqlTime(w.Start.AddDate(0, 0, 7))).Scan(&w.Runs, &w.FlakyRuns); err != nil {
			return Report{}, err
		}
		rep.Weeks = append(rep.Weeks, w)
	}

	rep.Tests, err = query(ctx, db, func(scan scanFunc) (row TestRow, err error) {
		var subtests sql.NullString
		err = scan(&row.Name, &row.Jobs, &row.Runs, &row.LastSeen, &subtests)
		if subtests.Valid {
			row.Subtests = strings.Split(subtests.String, "\n")
		}
		return row, err
	}, `
		SELECT t.test, count(DISTINCT j.id) AS jobs, count(DISTINCT r.id) AS runs, date(max(j.started_at)),
		       (SELECT group_concat(name, char(10)) FROM (
		          SELECT DISTINCT substr(t2.subtest, length(t2.test) + 2) AS name
		          FROM failed_tests t2 JOIN jobs j2 ON j2.id = t2.job_id JOIN runs r2 ON r2.id = j2.run_id
		          WHERE t2.test = t.test AND t2.subtest <> t2.test
		            AND j2.outcome = 'flaked' AND r2.created_at >= ?1
		          ORDER BY name))
		FROM failed_tests t JOIN jobs j ON j.id = t.job_id JOIN runs r ON r.id = j.run_id
		WHERE j.outcome = 'flaked' AND r.created_at >= ?1
		GROUP BY t.test ORDER BY jobs DESC, runs DESC, t.test`, since)
	if err != nil {
		return Report{}, err
	}

	rep.Steps, err = query(ctx, db, func(scan scanFunc) (row StepRow, err error) {
		return row, scan(&row.Name, &row.Jobs, &row.LastSeen)
	}, `
		SELECT coalesce(j.step, 'unknown') AS step, count(*) AS jobs, date(max(j.started_at))
		FROM jobs j JOIN runs r ON r.id = j.run_id
		WHERE j.outcome = 'flaked' AND r.created_at >= ?
		  AND NOT EXISTS (SELECT 1 FROM failed_tests t WHERE t.job_id = j.id)
		GROUP BY 1 ORDER BY jobs DESC, step`, since)
	if err != nil {
		return Report{}, err
	}

	rep.Jobs, err = query(ctx, db, func(scan scanFunc) (row JobRow, err error) {
		return row, scan(&row.Name, &row.Executions, &row.Failed, &row.Flaked, &row.Minutes)
	}, `
		SELECT j.name, count(*), count(*) FILTER (WHERE j.outcome <> 'passed') AS failed,
		       count(*) FILTER (WHERE j.outcome = 'flaked') AS flaked,
		       CAST(round(avg(j.seconds) / 60) AS INTEGER)
		FROM jobs j JOIN runs r ON r.id = j.run_id
		WHERE r.created_at >= ?
		GROUP BY j.name HAVING failed > 0 ORDER BY flaked DESC, failed DESC, j.name`, since)
	if err != nil {
		return Report{}, err
	}

	rep.Branches, err = query(ctx, db, func(scan scanFunc) (row BranchRow, err error) {
		return row, scan(&row.Name, &row.Runs, &row.FailedRuns, &row.FlakyRuns)
	}, `
		SELECT coalesce(r.base, 'unknown') AS base, count(DISTINCT r.id) AS runs,
		       count(DISTINCT r.id) FILTER (WHERE j.outcome <> 'passed'),
		       count(DISTINCT r.id) FILTER (WHERE j.outcome = 'flaked')
		FROM runs r LEFT JOIN jobs j ON j.run_id = r.id
		WHERE r.created_at >= ?
		GROUP BY 1 ORDER BY runs DESC, base`, since)
	if err != nil {
		return Report{}, err
	}
	return rep, nil
}

type scanFunc func(dest ...any) error

// query returns the rows of a query, each read by row.
func query[T any](ctx context.Context, db *sql.DB, row func(scanFunc) (T, error), q string, args ...any) ([]T, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("%w in query:%s", err, q)
	}
	defer rows.Close()
	var all []T
	for rows.Next() {
		v, err := row(rows.Scan)
		if err != nil {
			return nil, err
		}
		all = append(all, v)
	}
	return all, rows.Err()
}

// percent returns part as a rounded percentage of whole, or 0 if whole is 0.
func percent(part, whole int) int {
	if whole == 0 {
		return 0
	}
	return int(math.Round(100 * float64(part) / float64(whole)))
}

// AxisMax returns the top of the weekly chart's axis, in percent.
func (r Report) AxisMax() int {
	top := 10
	for _, w := range r.Weeks {
		for percent(w.FlakyRuns, w.Runs) > top {
			top += 10
		}
	}
	return top
}
