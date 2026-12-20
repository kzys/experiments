package main

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

const (
	reportDays = 30 // covered by everything but the weekly chart
	recentDays = 7  // tests that failed in them are shown first
	maxWeeks   = 13
)

// A Report is what the summary page shows. Unless noted, it is only about runs
// that should have passed.
type Report struct {
	GeneratedAt time.Time
	// Since is when the last reportDays days, or the data, started.
	Since time.Time
	// Groups has the runs on changes first, then the scheduled ones.
	Groups []Group
	Weeks  []Week // of merged pull requests to main
	// Tests are the tests that failed in runs on changes, except in
	// MassFailures.
	Tests        []TestRow
	MassFailures []MassFailure
	Steps        []StepRow
	Jobs         []JobRow

	// The rest is about all commits, since a change doesn't have to be good
	// to tell how long CI takes.

	WaitWeeks []WaitWeek
	SlowJobs  []SlowJob
	SlowTests []SlowTest
}

// A Group is the runs of one workflow that tested a branch in the same way.
type Group struct {
	Base     string
	Source   string // as in runs.source
	Workflow string
	Runs     int
	Failed   int
	Latest   string // the date of the latest run
	// FailedInARow counts the failed runs since the last one that passed, even
	// those before the report's period. It is 0 if the latest run passed.
	FailedInARow int
	Tests        []GroupTest // only for scheduled runs
}

// Title names the group.
func (g Group) Title() string {
	switch g.Source {
	case "merge_queue":
		return "Merge queue"
	case "merged_pr":
		return "Merged PRs"
	default:
		return g.Workflow
	}
}

// Scheduled reports whether the group tests the branch itself.
func (g Group) Scheduled() bool { return g.Source == "scheduled" }

// CurrentTests returns the tests that failed in the latest run.
func (g Group) CurrentTests() []GroupTest {
	return slices.DeleteFunc(slices.Clone(g.Tests), func(t GroupTest) bool { return !t.InLatest })
}

// EarlierTests returns the tests that only failed before the latest run.
func (g Group) EarlierTests() []GroupTest {
	return slices.DeleteFunc(slices.Clone(g.Tests), func(t GroupTest) bool { return t.InLatest })
}

// A GroupTest counts the runs of a group in which a test failed.
type GroupTest struct {
	Name     string
	Runs     int
	LastSeen string
	InLatest bool // whether it failed in the latest run of the group
}

// A Week counts the runs created in the seven days from Start.
type Week struct {
	Start  time.Time
	Runs   int
	Failed int
}

// A TestRow counts the runs in which a test failed.
type TestRow struct {
	Name     string
	Subtests []string // without the name of the test
	Runs     int
	Recent   int   // runs in the last recentDays days
	ByGroup  []int // runs, in the order of ChangeGroups
	LastSeen string
}

// A MassFailure is a job in which many tests failed, probably for one reason.
type MassFailure struct {
	RunID int64
	JobID int64
	Job   string
	Base  string
	Tests int
	Date  string
}

// A StepRow counts the jobs that failed in a step without naming a test.
type StepRow struct {
	Name     string
	Jobs     int
	LastSeen string
}

// A JobRow counts the executions of a job.
type JobRow struct {
	Workflow   string
	Name       string
	Executions int
	Failed     int
	Minutes    int // on average
}

// ChangeGroups returns the groups that aren't scheduled.
func (r Report) ChangeGroups() []Group {
	return slices.DeleteFunc(slices.Clone(r.Groups), Group.Scheduled)
}

// ScheduledGroups returns the groups that are scheduled.
func (r Report) ScheduledGroups() []Group {
	return slices.DeleteFunc(slices.Clone(r.Groups), func(g Group) bool { return !g.Scheduled() })
}

// RecentTests returns the tests that failed in the last recentDays days.
func (r Report) RecentTests() []TestRow {
	return slices.DeleteFunc(slices.Clone(r.Tests), func(t TestRow) bool { return t.Recent == 0 })
}

// OlderTests returns the tests that only failed before the last recentDays
// days.
func (r Report) OlderTests() []TestRow {
	return slices.DeleteFunc(slices.Clone(r.Tests), func(t TestRow) bool { return t.Recent > 0 })
}

// Headline returns the runs of merged pull requests to main, or nil if there
// were none. Unlike the merge queue, they run the integration tests.
func (r Report) Headline() *Group {
	for _, g := range r.Groups {
		if g.Base == "main" && g.Source == "merged_pr" {
			return &g
		}
	}
	return nil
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

	if rep.Groups, err = queryGroups(ctx, db, since); err != nil {
		return Report{}, err
	}
	for i := maxWeeks; i > 0; i-- {
		w := Week{Start: end.AddDate(0, 0, -7*i)}
		// Leave out weeks that the data doesn't fully cover.
		if w.Start.Before(start) {
			continue
		}
		if err := db.QueryRowContext(ctx, `
			SELECT count(*), count(*) FILTER (WHERE failed)
			FROM expected_runs
			WHERE source = 'merged_pr' AND base = 'main' AND created_at >= ? AND created_at < ?`,
			sqlTime(w.Start), sqlTime(w.Start.AddDate(0, 0, 7))).Scan(&w.Runs, &w.Failed); err != nil {
			return Report{}, err
		}
		rep.Weeks = append(rep.Weeks, w)
		wait, err := queryWaitWeek(ctx, db, w.Start)
		if err != nil {
			return Report{}, err
		}
		rep.WaitWeeks = append(rep.WaitWeeks, wait)
	}
	if rep.SlowTests, err = querySlowTests(ctx, db, rep.Since); err != nil {
		return Report{}, err
	}
	if rep.SlowJobs, err = querySlowJobs(ctx, db, rep.Since); err != nil {
		return Report{}, err
	}
	if rep.Tests, err = queryTests(ctx, db, since, sqlTime(end.AddDate(0, 0, -recentDays)), rep.ChangeGroups()); err != nil {
		return Report{}, err
	}

	rep.MassFailures, err = query(ctx, db, func(scan scanFunc) (row MassFailure, err error) {
		err = scan(&row.RunID, &row.JobID, &row.Job, &row.Base, &row.Tests, &row.Date)
		return row, err
	}, `
		SELECT r.id, j.id, j.name, coalesce(r.base, 'unknown'), m.tests, date(r.created_at)
		FROM mass_failures m JOIN jobs j ON j.id = m.job_id JOIN runs r ON r.id = j.run_id
		WHERE r.source IN ('merge_queue', 'merged_pr') AND r.created_at >= ?
		ORDER BY r.created_at DESC, j.id`, since)
	if err != nil {
		return Report{}, err
	}

	rep.Steps, err = query(ctx, db, func(scan scanFunc) (row StepRow, err error) {
		err = scan(&row.Name, &row.Jobs, &row.LastSeen)
		return row, err
	}, `
		SELECT coalesce(j.step, 'unknown') AS step, count(*) AS jobs, date(max(j.started_at))
		FROM jobs j JOIN expected_runs r ON r.id = j.run_id
		WHERE j.failed AND r.created_at >= ?
		  AND NOT EXISTS (SELECT 1 FROM failed_tests t WHERE t.job_id = j.id)
		GROUP BY 1 ORDER BY jobs DESC, step`, since)
	if err != nil {
		return Report{}, err
	}

	rep.Jobs, err = query(ctx, db, func(scan scanFunc) (row JobRow, err error) {
		err = scan(&row.Workflow, &row.Name, &row.Executions, &row.Failed, &row.Minutes)
		return row, err
	}, `
		SELECT r.workflow, j.name, count(*), sum(j.failed) AS failures,
		       CAST(round(avg(j.seconds) / 60) AS INTEGER)
		FROM jobs j JOIN expected_runs r ON r.id = j.run_id
		WHERE r.created_at >= ?
		GROUP BY r.workflow, j.name HAVING failures > 0 ORDER BY failures DESC, r.workflow, j.name`, since)
	if err != nil {
		return Report{}, err
	}
	return rep, nil
}

func queryGroups(ctx context.Context, db *sql.DB, since string) ([]Group, error) {
	groups, err := query(ctx, db, func(scan scanFunc) (g Group, err error) {
		err = scan(&g.Base, &g.Source, &g.Workflow, &g.Runs, &g.Failed, &g.Latest, &g.FailedInARow)
		return g, err
	}, `
		SELECT branch, source, workflow, count(*) FILTER (WHERE created_at >= ?1) AS runs,
		       count(*) FILTER (WHERE failed AND created_at >= ?1), date(max(created_at)),
		       count(*) FILTER (WHERE failed AND created_at > coalesce(passed_at, ''))
		FROM (
		  SELECT *, coalesce(base, 'unknown') AS branch,
		         max(created_at) FILTER (WHERE NOT failed)
		           OVER (PARTITION BY coalesce(base, 'unknown'), source, workflow) AS passed_at
		  FROM expected_runs)
		GROUP BY 1, 2, 3 HAVING runs > 0`, since)
	if err != nil {
		return nil, err
	}
	rank := map[string]int{"merge_queue": 0, "merged_pr": 1, "scheduled": 2}
	slices.SortFunc(groups, func(a, b Group) int {
		if a.Scheduled() != b.Scheduled() {
			return cmp.Compare(rank[a.Source], rank[b.Source])
		}
		if (a.Base == "main") != (b.Base == "main") {
			if a.Base == "main" {
				return -1
			}
			return 1
		}
		return cmp.Or(
			cmp.Compare(b.Base, a.Base), // newer releases first
			cmp.Compare(rank[a.Source], rank[b.Source]),
			cmp.Compare(a.Workflow, b.Workflow),
		)
	})
	for i, g := range groups {
		if !g.Scheduled() {
			continue
		}
		groups[i].Tests, err = query(ctx, db, func(scan scanFunc) (t GroupTest, err error) {
			err = scan(&t.Name, &t.Runs, &t.LastSeen, &t.InLatest)
			return t, err
		}, `
			SELECT t.test, count(DISTINCT r.id) AS runs, date(max(r.created_at)),
			       max(r.created_at) = (
			         SELECT max(created_at) FROM runs
			         WHERE source = 'scheduled' AND workflow = ?1 AND coalesce(base, 'unknown') = ?2)
			FROM failed_tests t JOIN jobs j ON j.id = t.job_id JOIN runs r ON r.id = j.run_id
			WHERE r.source = 'scheduled' AND r.workflow = ?1 AND coalesce(r.base, 'unknown') = ?2 AND r.created_at >= ?3
			GROUP BY t.test ORDER BY runs DESC, t.test`, g.Workflow, g.Base, since)
		if err != nil {
			return nil, err
		}
	}
	return groups, nil
}

// queryTests returns the tests that failed in the groups, which must not be
// scheduled ones. Those that failed most since recent come first.
func queryTests(ctx context.Context, db *sql.DB, since, recent string, groups []Group) ([]TestRow, error) {
	tests, err := query(ctx, db, func(scan scanFunc) (row TestRow, err error) {
		var subtests sql.NullString
		err = scan(&row.Name, &row.Runs, &row.Recent, &row.LastSeen, &subtests)
		if subtests.Valid {
			row.Subtests = strings.Split(subtests.String, "\n")
		}
		row.ByGroup = make([]int, len(groups))
		return row, err
	}, `
		SELECT t.test, count(DISTINCT r.id) AS runs,
		       count(DISTINCT r.id) FILTER (WHERE r.created_at >= ?2) AS recent, date(max(r.created_at)),
		       (SELECT group_concat(name, char(10)) FROM (
		          SELECT DISTINCT substr(t2.subtest, length(t2.test) + 2) AS name
		          FROM separate_failures t2 JOIN jobs j2 ON j2.id = t2.job_id JOIN runs r2 ON r2.id = j2.run_id
		          WHERE t2.test = t.test AND t2.subtest <> t2.test
		            AND r2.source IN ('merge_queue', 'merged_pr') AND r2.created_at >= ?1
		          ORDER BY name))
		FROM separate_failures t JOIN jobs j ON j.id = t.job_id JOIN runs r ON r.id = j.run_id
		WHERE r.source IN ('merge_queue', 'merged_pr') AND r.created_at >= ?1
		GROUP BY t.test ORDER BY recent DESC, runs DESC, t.test`, since, recent)
	if err != nil {
		return nil, err
	}
	byName := map[string]TestRow{}
	for _, t := range tests {
		byName[t.Name] = t
	}

	type cell struct {
		test, base, source string
		runs               int
	}
	cells, err := query(ctx, db, func(scan scanFunc) (c cell, err error) {
		err = scan(&c.test, &c.base, &c.source, &c.runs)
		return c, err
	}, `
		SELECT t.test, coalesce(r.base, 'unknown'), r.source, count(DISTINCT r.id)
		FROM separate_failures t JOIN jobs j ON j.id = t.job_id JOIN runs r ON r.id = j.run_id
		WHERE r.source IN ('merge_queue', 'merged_pr') AND r.created_at >= ?
		GROUP BY 1, 2, 3`, since)
	if err != nil {
		return nil, err
	}
	for _, c := range cells {
		i := slices.IndexFunc(groups, func(g Group) bool { return g.Base == c.base && g.Source == c.source })
		if i < 0 {
			return nil, fmt.Errorf("no group for %s of %s", c.source, c.base)
		}
		byName[c.test].ByGroup[i] += c.runs
	}
	return tests, nil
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
		for percent(w.Failed, w.Runs) > top {
			top += 10
		}
	}
	return top
}
