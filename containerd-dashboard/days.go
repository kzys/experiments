package main

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"time"
)

// A Day counts what ran on a day, and how much of it failed.
type Day struct {
	Date   time.Time
	Failed int
	Ran    int
	Reruns int // only counted for groups
}

// Days are consecutive days, the latest last.
type Days []Day

// newDays returns the days from since until end, on which nothing ran yet.
func newDays(since, end time.Time) Days {
	var days Days
	for d := since; d.Before(end); d = d.AddDate(0, 0, 1) {
		days = append(days, Day{Date: d})
	}
	return days
}

// LastFailure returns the number of the latest day with a failure, counted
// from 1, or 0 if there is none.
func (d Days) LastFailure() int {
	for i := len(d) - 1; i >= 0; i-- {
		if d[i].Failed > 0 {
			return i + 1
		}
	}
	return 0
}

// Sizes in pixels.
const (
	boxHeight = 16
	boxWidth  = 3
	boxStep   = 4 // from one box to the next
	// minBoxPart is the height of the smallest part, so that one failure among
	// many is visible, and so is one success.
	minBoxPart  = 3
	rerunsTop   = boxHeight + 2 // where the bars for re-runs start
	rerunHeight = 2             // for each re-run
)

// Summary says in words on how many days something failed.
func (d Days) Summary() string {
	var failed, ran, reruns int
	for _, day := range d {
		reruns += day.Reruns
		if day.Ran > 0 {
			ran++
		}
		if day.Failed > 0 {
			failed++
		}
	}
	s := fmt.Sprintf("Passed every day, %d in total", ran)
	if failed > 0 {
		s = fmt.Sprintf("Failed on %d of %d days, last on %s", failed, ran, d[d.LastFailure()-1].Date.Format("Jan 2"))
	}
	switch reruns {
	case 0:
	case 1:
		s += ", 1 re-run"
	default:
		s += fmt.Sprintf(", %d re-runs", reruns)
	}
	return s
}

// Height returns the height of the boxes, with the bars for re-runs below them
// if there are any.
func (d Days) Height() int {
	height := boxHeight
	for _, day := range d {
		if day.Reruns > 0 {
			height = max(height, rerunsTop+day.RerunsHeight())
		}
	}
	return height
}

// RerunsHeight returns the height of the bar for the day's re-runs.
func (d Day) RerunsHeight() int { return rerunHeight * d.Reruns }

// Width returns the width of the boxes of all days.
func (d Days) Width() int { return boxStep * len(d) }

// FailedHeight returns how much of the day's box is for failures.
func (d Day) FailedHeight() int {
	switch d.Failed {
	case 0:
		return 0
	case d.Ran:
		return boxHeight
	default:
		h := int(math.Round(boxHeight * float64(d.Failed) / float64(d.Ran)))
		return min(max(h, minBoxPart), boxHeight-minBoxPart)
	}
}

// queryDays runs a query for a key, a date, and how many failed and ran on it.
// It returns the days from since until end by key.
func queryDays[K comparable](ctx context.Context, db *sql.DB, since, end time.Time, key func(*K) []any, q string) (map[K]Days, error) {
	type row struct {
		key         K
		date        string
		failed, ran int
	}
	rows, err := query(ctx, db, func(scan scanFunc) (r row, err error) {
		err = scan(append(key(&r.key), &r.date, &r.failed, &r.ran)...)
		return r, err
	}, q, sqlTime(since))
	if err != nil {
		return nil, err
	}
	all := map[K]Days{}
	for _, r := range rows {
		date, err := time.Parse(time.DateOnly, r.date)
		if err != nil {
			return nil, err
		}
		if all[r.key] == nil {
			all[r.key] = newDays(since, end)
		}
		i := int(date.Sub(since) / (24 * time.Hour))
		if i >= len(all[r.key]) {
			return nil, fmt.Errorf("%s is after the report", r.date)
		}
		all[r.key][i].Failed, all[r.key][i].Ran = r.failed, r.ran
	}
	return all, nil
}

// addDays sets all Days of the report, which ends at end.
func addDays(ctx context.Context, db *sql.DB, rep *Report, end time.Time) error {
	type groupKey struct{ base, source, workflow string }
	groups, err := queryDays(ctx, db, rep.DaysSince, end, func(k *groupKey) []any {
		return []any{&k.base, &k.source, &k.workflow}
	}, `
		SELECT coalesce(base, 'unknown'), source, workflow, date(created_at), count(*) FILTER (WHERE failed), count(*)
		FROM expected_runs WHERE created_at >= ?
		GROUP BY 1, 2, 3, 4`)
	if err != nil {
		return err
	}
	type groupReruns struct {
		key         groupKey
		day, reruns int // day counts from DaysSince
	}
	reruns, err := query(ctx, db, func(scan scanFunc) (r groupReruns, err error) {
		err = scan(&r.key.base, &r.key.source, &r.key.workflow, &r.day, &r.reruns)
		return r, err
	}, `
		SELECT coalesce(base, 'unknown'), source, workflow,
		       CAST(julianday(date(created_at)) - julianday(date(?1)) AS INTEGER), sum(attempts - 1)
		FROM expected_runs WHERE created_at >= ?1
		GROUP BY 1, 2, 3, 4`, sqlTime(rep.DaysSince))
	if err != nil {
		return err
	}
	// The groups have all of these days, as both queries read the same runs.
	for _, r := range reruns {
		groups[r.key][r.day].Reruns = r.reruns
	}
	for i, g := range rep.Groups {
		rep.Groups[i].Days = groups[groupKey{g.Base, g.Source, g.Workflow}]
	}

	type jobKey struct{ workflow, name string }
	jobs, err := queryDays(ctx, db, rep.DaysSince, end, func(k *jobKey) []any {
		return []any{&k.workflow, &k.name}
	}, `
		SELECT r.workflow, j.name, date(r.created_at), sum(j.failed), count(*)
		FROM jobs j JOIN expected_runs r ON r.id = j.run_id
		WHERE r.created_at >= ?
		GROUP BY 1, 2, 3`)
	if err != nil {
		return err
	}
	for i, j := range rep.Jobs {
		rep.Jobs[i].Days = jobs[jobKey{j.Workflow, j.Name}]
	}

	// Logs don't name the tests that passed. A test counts as run if a job ran
	// that it is known to run in on that branch, as it failed or was timed there
	// once. Many runs have no such job: the merge queue skips the integration
	// tests, and older branches lack newer tests.
	tests, err := queryDays(ctx, db, rep.DaysSince, end, func(k *string) []any { return []any{k} }, `
		WITH known AS (
		  SELECT t.test, j.name, coalesce(r.base, 'unknown') AS base
		  FROM separate_failures t JOIN jobs j ON j.id = t.job_id JOIN runs r ON r.id = j.run_id
		  WHERE r.source IN ('merge_queue', 'merged_pr')
		  UNION
		  SELECT t.test, j.name, coalesce(r.base, 'unknown')
		  FROM test_times t JOIN jobs j ON j.id = t.job_id JOIN runs r ON r.id = j.run_id),
		recent AS (
		  SELECT j.id, j.name, coalesce(r.base, 'unknown') AS base, j.run_id, date(r.created_at) AS date
		  FROM jobs j JOIN runs r ON r.id = j.run_id
		  WHERE r.source IN ('merge_queue', 'merged_pr') AND r.created_at >= ?
		    AND j.id NOT IN (SELECT job_id FROM mass_failures))
		SELECT known.test, recent.date,
		       count(DISTINCT run_id) FILTER (
		         WHERE EXISTS (SELECT 1 FROM failed_tests f WHERE f.job_id = recent.id AND f.test = known.test)),
		       count(DISTINCT run_id)
		FROM known JOIN recent USING (name, base)
		GROUP BY 1, 2`)
	if err != nil {
		return err
	}
	for i, t := range rep.Tests {
		rep.Tests[i].Days = tests[t.Name]
	}

	// A run can fail before it starts some of its tests, and still name others. So
	// a test only counts as run from its first failure on, in runs that passed or
	// named any test.
	type groupTestKey struct{ base, workflow, test string }
	groupTests, err := queryDays(ctx, db, rep.DaysSince, end, func(k *groupTestKey) []any {
		return []any{&k.base, &k.workflow, &k.test}
	}, `
		WITH failures AS (
		  SELECT DISTINCT r.id, r.workflow, coalesce(r.base, 'unknown') AS base, t.test, date(r.created_at) AS date
		  FROM failed_tests t JOIN jobs j ON j.id = t.job_id JOIN runs r ON r.id = j.run_id
		  WHERE r.source = 'scheduled'),
		tested AS (
		  SELECT id, workflow, coalesce(base, 'unknown') AS base, date(created_at) AS date
		  FROM expected_runs
		  WHERE source = 'scheduled' AND created_at >= ? AND (NOT failed OR id IN (SELECT id FROM failures)))
		SELECT base, workflow, known.test, tested.date,
		       count(*) FILTER (WHERE (tested.id, known.test) IN (SELECT id, test FROM failures)), count(*)
		FROM (SELECT workflow, base, test, min(date) AS since FROM failures GROUP BY 1, 2, 3) known
		JOIN tested USING (workflow, base)
		WHERE tested.date >= known.since
		GROUP BY 1, 2, 3, 4`)
	if err != nil {
		return err
	}
	for _, g := range rep.Groups {
		for i, t := range g.Tests {
			g.Tests[i].Days = groupTests[groupTestKey{g.Base, g.Workflow, t.Name}]
		}
	}

	steps, err := queryDays(ctx, db, rep.DaysSince, end, func(k *string) []any { return []any{k} }, `
		WITH executions AS (
		  SELECT r.workflow, j.name, date(r.created_at) AS date, r.created_at,
		         CASE WHEN j.failed AND NOT EXISTS (SELECT 1 FROM failed_tests t WHERE t.job_id = j.id)
		           THEN coalesce(j.step, 'unknown') END AS failed_step
		  FROM jobs j JOIN expected_runs r ON r.id = j.run_id)
		SELECT known.step, date, count(*) FILTER (WHERE failed_step = known.step), count(*)
		FROM (SELECT DISTINCT workflow, name, failed_step AS step FROM executions WHERE failed_step IS NOT NULL) known
		JOIN executions USING (workflow, name)
		WHERE created_at >= ?
		GROUP BY 1, 2`)
	if err != nil {
		return err
	}
	for i, s := range rep.Steps {
		rep.Steps[i].Days = steps[s.Name]
	}
	return nil
}
