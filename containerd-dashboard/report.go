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

	"github.com/robfig/cron/v3"
)

const (
	reportDays = 30 // covered by everything but Days and Trend
	boxDays    = 90 // covered by Days and Trend
	recentDays = 7  // tests that failed in them are shown first
)

// The workflow's schedule, which it can't share with other code.
const (
	updateCron     = "7 */6 * * *"
	updateTimezone = "America/Los_Angeles"
)

// nextUpdate returns when the next update after now is scheduled, in UTC.
// GitHub may start it hours later, or skip it.
func nextUpdate(now time.Time) (time.Time, error) {
	schedule, err := cron.ParseStandard("CRON_TZ=" + updateTimezone + " " + updateCron)
	if err != nil {
		return time.Time{}, err
	}
	return schedule.Next(now).UTC(), nil
}

// A Report is what the summary page shows. Unless noted, it is only about runs
// that should have passed.
type Report struct {
	GeneratedAt time.Time
	// NextUpdate is when the next report is scheduled.
	NextUpdate time.Time
	// Since is when the last reportDays days, or the data, started.
	Since time.Time
	// DaysSince is when the last boxDays days, or the data, started.
	DaysSince time.Time
	// Groups has the runs on changes first, then the scheduled ones.
	Groups []Group
	// Tests are the tests that failed in runs on changes, except in
	// MassFailures.
	Tests        []TestRow
	MassFailures []MassFailure
	Steps        []StepRow
	Jobs         []JobRow

	// The rest is about all commits, since a change doesn't have to be good
	// to tell how long CI takes.

	Waits     []Wait
	SlowJobs  []SlowJob
	SlowTests []SlowTest
	// TestTimesSince is the first day since DaysSince with times of tests, or
	// zero if there is none.
	TestTimesSince time.Time
	Blocking       Blocking // has its own page
}

// A Group is the runs of one workflow that tested a branch in the same way.
type Group struct {
	Base     string
	Source   string // as in runs.source
	Workflow string
	Runs     int
	Failed   int
	Reruns   int    // how many times any of the runs was run again
	Latest   string // the date of the latest run
	// FailedInARow counts the failed runs since the last one that passed, even
	// those before the report's period. It is 0 if the latest run passed.
	FailedInARow int
	Days         Days        // counts runs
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
	InLatest bool // whether it failed in the latest run of the group
	Days     Days // counts runs since the first in which it failed, if they named any test or passed
}

// A TestRow counts the runs in which a test failed.
type TestRow struct {
	Name     string
	Subtests []string // without the name of the test
	Runs     int
	Recent   int  // runs in the last recentDays days
	Days     Days // counts runs, without those that don't have the test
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
	Name string
	Jobs int
	Days Days // counts executions of the jobs that ever failed in the step
}

// A JobRow counts the executions of a job.
type JobRow struct {
	Workflow   string
	Name       string
	Executions int
	Failed     int
	Minutes    int  // on average
	Days       Days // counts executions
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

// queryReport reads the report as of now from a database that createDB made.
func queryReport(ctx context.Context, db *sql.DB, now time.Time) (Report, error) {
	// Count whole days, as the filters of the failures page do.
	end := now.UTC().Truncate(24*time.Hour).AddDate(0, 0, 1)
	next, err := nextUpdate(now)
	if err != nil {
		return Report{}, err
	}
	rep := Report{GeneratedAt: now, NextUpdate: next, Since: end.AddDate(0, 0, -reportDays), DaysSince: end.AddDate(0, 0, -boxDays)}
	var first sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT min(created_at) FROM runs").Scan(&first); err != nil {
		return Report{}, err
	}
	if !first.Valid {
		rep.Blocking, err = queryBlocking(ctx, db, rep, end)
		return rep, err
	}
	start, err := time.Parse(time.DateTime, first.String)
	if err != nil {
		return Report{}, err
	}
	start = start.Truncate(24 * time.Hour)
	if start.After(rep.Since) {
		rep.Since = start
	}
	if start.After(rep.DaysSince) {
		rep.DaysSince = start
	}
	since := sqlTime(rep.Since)

	if rep.Groups, err = queryGroups(ctx, db, since); err != nil {
		return Report{}, err
	}
	if rep.Waits, err = queryWaits(ctx, db, rep, end); err != nil {
		return Report{}, err
	}
	if rep.Blocking, err = queryBlocking(ctx, db, rep, end); err != nil {
		return Report{}, err
	}
	if rep.SlowTests, err = querySlowTests(ctx, db, rep.Since); err != nil {
		return Report{}, err
	}
	if rep.SlowJobs, err = querySlowJobs(ctx, db, rep.Since); err != nil {
		return Report{}, err
	}
	if rep.Tests, err = queryTests(ctx, db, since, sqlTime(end.AddDate(0, 0, -recentDays))); err != nil {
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
		err = scan(&row.Name, &row.Jobs)
		return row, err
	}, `
		SELECT coalesce(j.step, 'unknown') AS step, count(*) AS jobs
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
	if err := addTrends(ctx, db, &rep, end); err != nil {
		return Report{}, err
	}
	if err := addDays(ctx, db, &rep, end); err != nil {
		return Report{}, err
	}
	return rep, nil
}

func queryGroups(ctx context.Context, db *sql.DB, since string) ([]Group, error) {
	groups, err := query(ctx, db, func(scan scanFunc) (g Group, err error) {
		err = scan(&g.Base, &g.Source, &g.Workflow, &g.Runs, &g.Failed, &g.Reruns, &g.Latest, &g.FailedInARow)
		return g, err
	}, `
		SELECT branch, source, workflow, count(*) FILTER (WHERE created_at >= ?1) AS runs,
		       count(*) FILTER (WHERE failed AND created_at >= ?1),
		       coalesce(sum(attempts - 1) FILTER (WHERE created_at >= ?1), 0), date(max(created_at)),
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
			err = scan(&t.Name, &t.Runs, &t.InLatest)
			return t, err
		}, `
			SELECT t.test, count(DISTINCT r.id) AS runs,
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

// queryTests returns the tests that failed in runs on changes, without their
// Days. Those that failed most since recent come first.
func queryTests(ctx context.Context, db *sql.DB, since, recent string) ([]TestRow, error) {
	return query(ctx, db, func(scan scanFunc) (row TestRow, err error) {
		var subtests sql.NullString
		err = scan(&row.Name, &row.Runs, &row.Recent, &subtests)
		if subtests.Valid {
			row.Subtests = strings.Split(subtests.String, "\n")
		}
		return row, err
	}, `
		SELECT t.test, count(DISTINCT r.id) AS runs,
		       count(DISTINCT r.id) FILTER (WHERE r.created_at >= ?2) AS recent,
		       (SELECT group_concat(name, char(10)) FROM (
		          SELECT DISTINCT substr(t2.subtest, length(t2.test) + 2) AS name
		          FROM separate_failures t2 JOIN jobs j2 ON j2.id = t2.job_id JOIN runs r2 ON r2.id = j2.run_id
		          WHERE t2.test = t.test AND t2.subtest <> t2.test
		            AND r2.source IN ('merge_queue', 'merged_pr') AND r2.created_at >= ?1
		          ORDER BY name))
		FROM separate_failures t JOIN jobs j ON j.id = t.job_id JOIN runs r ON r.id = j.run_id
		WHERE r.source IN ('merge_queue', 'merged_pr') AND r.created_at >= ?1
		GROUP BY t.test ORDER BY recent DESC, runs DESC, t.test`, since, recent)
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
