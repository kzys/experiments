package main

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	slowJob = 10 * time.Minute // the median of the jobs to list
	// minTimes is how many times it takes to say what is typical.
	minTimes = 5
)

// A WaitWeek says how long CI took for the runs created in the seven days from
// Start that passed on the first attempt.
type WaitWeek struct {
	Start        time.Time
	PullRequests Times
	MergeQueue   Times
}

// Both returns the times of pull requests and of the merge queue.
func (w WaitWeek) Both() []Times { return []Times{w.PullRequests, w.MergeQueue} }

// Times summarizes how long something took.
type Times struct {
	Count  int
	Median time.Duration // 0 if Count is
	P90    time.Duration // 0 if Count is
}

// summarize returns the Times of durations in seconds, which it sorts.
func summarize(seconds []int) Times {
	if len(seconds) == 0 {
		return Times{}
	}
	slices.Sort(seconds)
	at := func(percent int) time.Duration {
		return time.Duration(seconds[(len(seconds)-1)*percent/100]) * time.Second
	}
	return Times{Count: len(seconds), Median: at(50), P90: at(90)}
}

// A SlowJob says how long a job took when it passed.
type SlowJob struct {
	Workflow string
	Name     string
	Times    Times
	// Change is how much the median grew from the period before, or nil if
	// either period has too few times to tell.
	Change *time.Duration
	// Last is how often this job was the last to finish, in percent of the
	// pull requests' runs that had it and passed on the first attempt. It is
	// nil if there are too few to tell.
	Last  *int
	Steps []SlowStep // the slowest first
}

// A SlowStep is a step that takes at least slowStep in most executions of a
// job.
type SlowStep struct {
	Name   string
	Median time.Duration
}

func queryWaitWeek(ctx context.Context, db *sql.DB, start time.Time) (WaitWeek, error) {
	type run struct {
		queue   bool
		seconds int
	}
	runs, err := query(ctx, db, func(scan scanFunc) (r run, err error) {
		err = scan(&r.queue, &r.seconds)
		return r, err
	}, `
		SELECT source = 'merge_queue', seconds FROM run_times
		WHERE workflow = 'CI' AND created_at >= ? AND created_at < ?`,
		sqlTime(start), sqlTime(start.AddDate(0, 0, 7)))
	if err != nil {
		return WaitWeek{}, err
	}
	var pulls, queue []int
	for _, r := range runs {
		if r.queue {
			queue = append(queue, r.seconds)
		} else {
			pulls = append(pulls, r.seconds)
		}
	}
	return WaitWeek{Start: start, PullRequests: summarize(pulls), MergeQueue: summarize(queue)}, nil
}

// querySlowJobs returns the jobs whose median is at least slowJob since a
// time, the slowest first.
func querySlowJobs(ctx context.Context, db *sql.DB, since time.Time) ([]SlowJob, error) {
	type key struct{ workflow, name string }
	type execution struct {
		key     key
		seconds int
		before  bool // since
	}
	executions, err := query(ctx, db, func(scan scanFunc) (e execution, err error) {
		err = scan(&e.key.workflow, &e.key.name, &e.seconds, &e.before)
		return e, err
	}, `
		SELECT r.workflow, j.name, j.seconds, r.created_at < ?
		FROM jobs j JOIN runs r ON r.id = j.run_id
		WHERE NOT j.failed AND r.created_at >= ?`,
		sqlTime(since), sqlTime(since.AddDate(0, 0, -reportDays)))
	if err != nil {
		return nil, err
	}
	now, before := map[key][]int{}, map[key][]int{}
	for _, e := range executions {
		if e.before {
			before[e.key] = append(before[e.key], e.seconds)
		} else {
			now[e.key] = append(now[e.key], e.seconds)
		}
	}

	type pullRuns struct {
		key  key
		runs int
		last int // runs in which the job was the last to finish
	}
	pulls, err := query(ctx, db, func(scan scanFunc) (p pullRuns, err error) {
		err = scan(&p.key.workflow, &p.key.name, &p.runs, &p.last)
		return p, err
	}, `
		SELECT r.workflow, j.name, count(DISTINCT r.id), count(DISTINCT r.id) FILTER (WHERE j.name = r.last_job)
		FROM run_times r JOIN jobs j ON j.run_id = r.id
		WHERE r.source IN ('merged_pr', 'other_pr') AND r.created_at >= ?
		GROUP BY 1, 2`, sqlTime(since))
	if err != nil {
		return nil, err
	}
	last := map[key]int{}
	for _, p := range pulls {
		if p.runs >= minTimes {
			last[p.key] = percent(p.last, p.runs)
		}
	}

	var jobs []SlowJob
	for k, seconds := range now {
		job := SlowJob{Workflow: k.workflow, Name: k.name, Times: summarize(seconds)}
		if job.Times.Count < minTimes || job.Times.Median < slowJob {
			continue
		}
		if old := summarize(before[k]); old.Count >= minTimes {
			change := job.Times.Median - old.Median
			job.Change = &change
		}
		if share, ok := last[k]; ok {
			job.Last = &share
		}
		if job.Steps, err = querySlowSteps(ctx, db, k.workflow, k.name, since); err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	slices.SortFunc(jobs, func(a, b SlowJob) int {
		return cmp.Or(
			cmp.Compare(b.Times.Median, a.Times.Median),
			cmp.Compare(a.Workflow, b.Workflow),
			cmp.Compare(a.Name, b.Name),
		)
	})
	return jobs, nil
}

func querySlowSteps(ctx context.Context, db *sql.DB, workflow, job string, since time.Time) ([]SlowStep, error) {
	type step struct {
		jobID   int64
		name    string
		seconds int
	}
	rows, err := query(ctx, db, func(scan scanFunc) (s step, err error) {
		err = scan(&s.jobID, &s.name, &s.seconds)
		return s, err
	}, `
		SELECT j.id, s.name, s.seconds
		FROM runs r JOIN jobs j ON j.run_id = r.id JOIN steps s ON s.job_id = j.id
		WHERE NOT j.failed AND r.workflow = ? AND j.name = ? AND r.created_at >= ?`,
		workflow, job, sqlTime(since))
	if err != nil {
		return nil, err
	}
	// A slow job has a slow step, unless it is from before steps were
	// collected, so only those with steps count.
	executions := map[int64]bool{}
	byName := map[string][]int{}
	for _, s := range rows {
		executions[s.jobID] = true
		byName[s.name] = append(byName[s.name], s.seconds)
	}
	var steps []SlowStep
	for name, seconds := range byName {
		if 2*len(seconds) > len(executions) {
			steps = append(steps, SlowStep{Name: name, Median: summarize(seconds).Median})
		}
	}
	slices.SortFunc(steps, func(a, b SlowStep) int {
		return cmp.Or(cmp.Compare(b.Median, a.Median), cmp.Compare(a.Name, b.Name))
	})
	return steps, nil
}

// WaitMax returns the top of the axis of the chart of WaitWeeks, in minutes.
func (r Report) WaitMax() int {
	top := 10
	for _, w := range r.WaitWeeks {
		for max(w.PullRequests.Median, w.MergeQueue.Median) > time.Duration(top)*time.Minute {
			top += 10
		}
	}
	return top
}

// A Line is a line of the chart of WaitWeeks.
type Line struct {
	Name   string
	Class  string // in the style sheet
	Points []Point
}

// A Point is a position in a chart, in percent from its top left corner.
type Point struct{ X, Y float64 }

// WaitLines returns the lines of the chart of WaitWeeks. They skip the weeks
// without runs.
func (r Report) WaitLines() []Line {
	lines := []Line{{Name: "Pull requests", Class: "s1"}, {Name: "Merge queue", Class: "s2"}}
	for i, w := range r.WaitWeeks {
		for l, t := range w.Both() {
			if t.Count == 0 {
				continue
			}
			lines[l].Points = append(lines[l].Points, Point{
				X: 100 * (float64(i) + 0.5) / float64(len(r.WaitWeeks)),
				Y: 100 * (1 - t.Median.Minutes()/float64(r.WaitMax())),
			})
		}
	}
	return slices.DeleteFunc(lines, func(l Line) bool { return len(l.Points) == 0 })
}

// SVG returns the points for an SVG polyline.
func (l Line) SVG() string {
	var b strings.Builder
	for _, p := range l.Points {
		fmt.Fprintf(&b, "%.2f,%.2f ", p.X, p.Y)
	}
	return strings.TrimSpace(b.String())
}

// minutes formats a duration as minutes, such as "9.3 min".
func minutes(d time.Duration) string {
	return fmt.Sprintf("%.1f min", d.Minutes())
}

// change formats how much a duration changed, such as "+0.4 min".
func change(d time.Duration) string {
	if d.Abs() < 3*time.Second { // would be +0.0 or -0.0
		return "0.0 min"
	}
	return fmt.Sprintf("%+.1f min", d.Minutes())
}
