package main

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// A Trend says how long something took on consecutive days, the latest last.
type Trend struct {
	Days []DayTimes
	// Typical is the median of all days.
	Typical time.Duration
}

// DayTimes summarizes how long something took on a day. All but Date are 0 if
// it didn't run.
type DayTimes struct {
	Date   time.Time
	Count  int
	P10    time.Duration
	Median time.Duration
	P90    time.Duration
}

const (
	trendHeight = 24 // in pixels
	// trendRange is how far from the typical time a trend shows, as a share of
	// it. It is the same for all rows, so that their changes look the same.
	trendRange = 0.4
	// markHeight is the height of the mark of a median, in pixels.
	markHeight = 2
)

// newTrend returns the trend of durations in seconds, by day from since until
// end.
func newTrend(since, end time.Time, seconds map[string][]int) Trend {
	var trend Trend
	var all []int
	for d := since; d.Before(end); d = d.AddDate(0, 0, 1) {
		s := seconds[d.Format(time.DateOnly)]
		day := DayTimes{Date: d, Count: len(s)}
		if len(s) > 0 {
			times := summarize(s) // sorts s
			day.P10 = percentile(s, 10)
			day.Median, day.P90 = times.Median, times.P90
		}
		trend.Days = append(trend.Days, day)
		all = append(all, s...)
	}
	trend.Typical = summarize(all).Median
	return trend
}

// Width returns the width of the chart.
func (t Trend) Width() int { return boxStep * len(t.Days) }

// Y returns how far from the top of the chart a time is. Times that are too
// far from the typical one are at the edge.
func (t Trend) Y(d time.Duration) float64 {
	if t.Typical == 0 {
		return trendHeight / 2
	}
	share := float64(d)/float64(t.Typical) - 1 // of the typical time
	return trendHeight / 2 * (1 - min(max(share/trendRange, -1), 1))
}

// MarkY returns where the mark of a median starts.
func (t Trend) MarkY(d time.Duration) float64 {
	return min(max(t.Y(d)-markHeight/2, 0), trendHeight-markHeight)
}

// Summary says in words how the median changed from the first reportDays days
// to the last, or what is typical if that isn't known.
func (t Trend) Summary() string {
	median := func(days []DayTimes) time.Duration {
		var s []int
		for _, d := range days {
			if d.Count > 0 {
				s = append(s, int(d.Median.Seconds()))
			}
		}
		return summarize(s).Median
	}
	typical := "Typically " + duration(t.Typical)
	if len(t.Days) < 2*reportDays {
		return typical
	}
	first, last := median(t.Days[:reportDays]), median(t.Days[len(t.Days)-reportDays:])
	if first == 0 || last == 0 {
		return typical
	}
	return fmt.Sprintf("From %s in the first %d days to %s in the last", duration(first), reportDays, duration(last))
}

// addTrends sets the Trend of the slow jobs and tests of the report, which ends
// at end.
func addTrends(ctx context.Context, db *sql.DB, rep *Report, end time.Time) error {
	type key struct{ a, b string } // workflow and job, or test and job
	type execution struct {
		a, b, date string
		seconds    int
	}
	times := map[key]map[string][]int{}
	add := func(k key, e execution) {
		if times[k] == nil {
			times[k] = map[string][]int{}
		}
		times[k][e.date] = append(times[k][e.date], e.seconds)
	}
	scanExecution := func(scan scanFunc) (e execution, err error) {
		err = scan(&e.a, &e.b, &e.date, &e.seconds)
		return e, err
	}

	jobs, err := query(ctx, db, scanExecution, `
		SELECT r.workflow, j.name, date(r.created_at), j.seconds
		FROM jobs j JOIN runs r ON r.id = j.run_id
		WHERE NOT j.failed AND r.created_at >= ?`, sqlTime(rep.DaysSince))
	if err != nil {
		return err
	}
	for _, e := range jobs {
		add(key{e.a, e.b}, e)
	}
	for i, j := range rep.SlowJobs {
		rep.SlowJobs[i].Trend = newTrend(rep.DaysSince, end, times[key{j.Workflow, j.Name}])
	}

	clear(times)
	tests, err := query(ctx, db, scanExecution, `
		SELECT t.test, j.name, date(r.created_at), CAST(round(sum(t.seconds)) AS INTEGER)
		FROM test_times t JOIN jobs j ON j.id = t.job_id JOIN runs r ON r.id = j.run_id
		WHERE r.created_at >= ?
		GROUP BY j.id, t.test`, sqlTime(rep.DaysSince))
	if err != nil {
		return err
	}
	for _, e := range tests {
		add(key{e.a, e.b}, e)
		if rep.TestTimesSince.IsZero() || e.date < rep.TestTimesSince.Format(time.DateOnly) {
			if rep.TestTimesSince, err = time.Parse(time.DateOnly, e.date); err != nil {
				return err
			}
		}
	}
	for i, t := range rep.SlowTests {
		byDate := map[string][]int{}
		for _, job := range t.TimedIn {
			if p, _ := jobPlatform(job); p != t.SlowestOn {
				continue
			}
			for date, s := range times[key{t.Name, job}] {
				byDate[date] = append(byDate[date], s...)
			}
		}
		rep.SlowTests[i].Trend = newTrend(rep.DaysSince, end, byDate)
	}
	return nil
}
