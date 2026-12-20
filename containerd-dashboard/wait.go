package main

import (
	"context"
	"database/sql"
	"time"
)

// A Wait says how long CI runs took that passed on the first attempt.
type Wait struct {
	Name  string
	Times Times // since Report.Since
	// Change is how much the median grew from the period before, or nil if
	// either period has too few times to tell.
	Change *time.Duration
	Trend  Trend
	// ChangedOn is the first day with a known change of what CI runs, or zero.
	ChangedOn time.Time
}

// queueTrimmed is the first day on which the merge queue only ran builds and
// unit tests: https://github.com/containerd/containerd/commit/e6d1a2ffd
var queueTrimmed = time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)

// queryWaits returns how long pull requests and the merge queue waited, for a
// report that ends at end. It leaves out those without runs.
func queryWaits(ctx context.Context, db *sql.DB, rep Report, end time.Time) ([]Wait, error) {
	type run struct {
		queue   bool
		date    string
		seconds int
	}
	runs, err := query(ctx, db, func(scan scanFunc) (r run, err error) {
		err = scan(&r.queue, &r.date, &r.seconds)
		return r, err
	}, `
		SELECT source = 'merge_queue', date(created_at), seconds FROM run_times
		WHERE workflow = 'CI' AND created_at >= ?`, sqlTime(rep.DaysSince))
	if err != nil {
		return nil, err
	}
	since := rep.Since.Format(time.DateOnly)
	before := rep.Since.AddDate(0, 0, -reportDays).Format(time.DateOnly)
	var waits []Wait
	for _, w := range []struct {
		name  string
		queue bool
	}{{"Pull requests", false}, {"Merge queue", true}} {
		byDate := map[string][]int{}
		var now, old []int
		for _, r := range runs {
			if r.queue != w.queue {
				continue
			}
			byDate[r.date] = append(byDate[r.date], r.seconds)
			if r.date >= since {
				now = append(now, r.seconds)
			} else if r.date >= before {
				old = append(old, r.seconds)
			}
		}
		if len(byDate) == 0 {
			continue
		}
		wait := Wait{Name: w.name, Times: summarize(now), Trend: newTrend(rep.DaysSince, end, byDate)}
		if t := summarize(old); t.Count >= minTimes && wait.Times.Count >= minTimes {
			change := wait.Times.Median - t.Median
			wait.Change = &change
		}
		if w.queue && queueTrimmed.After(rep.DaysSince) && queueTrimmed.Before(end) {
			wait.ChangedOn = queueTrimmed
		}
		waits = append(waits, wait)
	}
	return waits, nil
}

// waitHeight is the height of the charts of Waits, in pixels.
const waitHeight = 60

// WaitMax returns what the height of the charts of Waits stands for, in
// minutes.
func (r Report) WaitMax() int {
	top := 10
	for _, w := range r.Waits {
		for _, d := range w.Trend.Days {
			for d.Median > time.Duration(top)*time.Minute {
				top += 10
			}
		}
	}
	return top
}

// WaitBar returns the height of the bar for a median in the charts of Waits.
func (r Report) WaitBar(median time.Duration) float64 {
	return max(waitHeight*median.Minutes()/float64(r.WaitMax()), 1)
}

// ChangedAt returns where the day of the change starts in the chart.
func (w Wait) ChangedAt() int {
	return boxStep * int(w.ChangedOn.Sub(w.Trend.Days[0].Date)/(24*time.Hour))
}
