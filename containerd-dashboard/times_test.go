package main

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSummarize(t *testing.T) {
	assert.Equal(t, Times{}, summarize(nil))
	assert.Equal(t, Times{Count: 1, Median: 7 * time.Second, P90: 7 * time.Second}, summarize([]int{7}))
	assert.Equal(t, Times{Count: 11, Median: 5 * time.Second, P90: 9 * time.Second},
		summarize([]int{10, 9, 8, 7, 6, 5, 4, 3, 2, 1, 0}))
}

func TestChange(t *testing.T) {
	assert.Equal(t, "+0.4 min", change(24*time.Second))
	assert.Equal(t, "-1.3 min", change(-78*time.Second))
	assert.Equal(t, "0.0 min", change(-2*time.Second))
}

func TestReportTimes(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	var id int64
	// run returns a run that passed. Its jobs start 2 minutes after it.
	run := func(trigger Trigger, daysAgo, integrationMinutes int) Run {
		id += 10
		at := now.AddDate(0, 0, -daysAgo)
		started := at.Add(2 * time.Minute)
		return Run{ID: id, Workflow: "CI", Trigger: trigger, Commit: "other", Attempt: 1, CreatedAt: at, Base: "main", Jobs: []Job{
			{ID: id + 1, Name: "Windows Integration (a)", StartedAt: started, Seconds: 60 * integrationMinutes, Steps: []Step{
				{Name: "Use org/action@0123456789abcdef0123456789abcdef01234567", Seconds: 90},
				{Name: "Test", Seconds: 60*integrationMinutes - 90},
			}},
			{ID: id + 2, Name: "Linux Integration (b)", StartedAt: started, Seconds: 120, Steps: []Step{}},
		}}
	}
	retried := run(PullRequest, 1, 300)
	retried.Attempt = 2
	failed := run(PullRequest, 1, 300)
	failed.Jobs[0].Failure = &Failure{Step: "Test"}
	runs := []Run{retried, failed, run(MergeQueue, 1, 18), run(Schedule, 60, 1)}
	// Runs without a job don't count against how often it finishes last.
	for range 5 {
		r := run(PullRequest, 10, 0)
		r.Jobs = r.Jobs[1:]
		runs = append(runs, r)
	}
	for range 5 {
		runs = append(runs, run(PullRequest, 1, 38), run(PullRequest, 40, 28))
	}
	// Runs from before steps were collected don't count against a step.
	for i := range 4 {
		runs[len(runs)-1-2*i].Jobs[0].Steps = nil
	}

	// This job has too few runs for the times of its tests to count.
	withNew := &runs[len(runs)-2]
	newJob := Job{ID: 99999, Name: "Windows Integration (new)", StartedAt: withNew.CreatedAt, Seconds: 60, Steps: []Step{}}
	withNew.Jobs = append(withNew.Jobs, newJob)

	// The tests ran in each of the runs that passed lately or long ago.
	var samples []TestSample
	for i, r := range runs {
		if r.Trigger != PullRequest || r.Attempt > 1 || r.Jobs[0].Failure != nil || r.Jobs[0].Name == "Linux Integration (b)" {
			continue
		}
		slow := TestTime{"TestSlow", 30}
		if r.CreatedAt.Before(now.AddDate(0, 0, -30)) {
			slow.Seconds = 25
		}
		tests := []TestTime{slow, slow, {"TestFast", 9}}
		if i == len(runs)-2 {
			tests = append(tests, TestTime{"TestSlowOnce", 30})
		}
		samples = append(samples, TestSample{RunID: r.ID, Jobs: []JobTests{
			{JobID: r.Jobs[0].ID, Tests: tests},
			{JobID: r.Jobs[1].ID, Tests: []TestTime{{"TestSlow", 2}}},
		}})
	}

	latest := &samples[len(samples)-2]
	require.Equal(t, withNew.ID, latest.RunID)
	latest.Jobs = append(latest.Jobs, JobTests{JobID: newJob.ID, Tests: []TestTime{{"TestSlow", 500}}})

	dir := t.TempDir()
	path := filepath.Join(dir, "ci.db")
	require.NoError(t, createDB(t.Context(), path, runs, nil, samples))
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer db.Close()
	rep, err := queryReport(t.Context(), db, now)
	require.NoError(t, err)

	require.Len(t, rep.Waits, 2)
	pulls, queue := rep.Waits[0], rep.Waits[1]
	yesterday := len(pulls.Trend.Days) - 2
	// Half of them only had the Linux job.
	assert.Equal(t, Times{Count: 10, Median: 4 * time.Minute, P90: 40 * time.Minute}, pulls.Times, "without the failed and the retried run")
	assert.Equal(t, -26*time.Minute, *pulls.Change)
	assert.Equal(t, 40*time.Minute, pulls.Trend.Days[yesterday].Median)
	assert.Zero(t, pulls.ChangedOn)
	assert.Equal(t, Times{Count: 1, Median: 20 * time.Minute, P90: 20 * time.Minute}, queue.Times)
	assert.Nil(t, queue.Change)
	assert.Equal(t, queueTrimmed, queue.ChangedOn)
	assert.Equal(t, queueTrimmed, queue.Trend.Days[queue.ChangedAt()/boxStep].Date)
	assert.Equal(t, 40, rep.WaitMax())
	assert.InDelta(t, waitHeight/2, rep.WaitBar(20*time.Minute), 0.01)

	require.Len(t, rep.SlowTests, 1)
	trend := rep.SlowTests[0].Trend
	assert.Equal(t, DayTimes{
		Date: now.Truncate(24*time.Hour).AddDate(0, 0, -1), Count: 5, P10: time.Minute, Median: time.Minute, P90: time.Minute,
	}, trend.Days[len(trend.Days)-2], "of Windows only")
	assert.Equal(t, "From 50 s in the first 30 days to 60 s in the last", trend.Summary())
	require.Len(t, rep.SlowJobs, 1)
	assert.Equal(t, 38*time.Minute, rep.SlowJobs[0].Trend.Days[len(trend.Days)-2].Median)
	rep.SlowTests[0].Trend, rep.SlowJobs[0].Trend = Trend{}, Trend{}

	// The retried run's job passed, so it counts here.
	change, finishesLast := 10*time.Minute, 100
	assert.Equal(t, []SlowJob{{
		Workflow: "CI", Name: "Windows Integration (a)",
		Times:  Times{Count: 7, Median: 38 * time.Minute, P90: 300 * time.Minute},
		Change: &change,
		Last:   &finishesLast,
		Steps:  []SlowStep{{"Test", 38*time.Minute - 90*time.Second}, {"Use org/action", 90 * time.Second}},
	}}, rep.SlowJobs, "the Linux job is too fast")

	testChange := 10 * time.Second
	assert.Equal(t, []SlowTest{{
		Name:    "TestSlow",
		Linux:   Times{Count: 5, Median: 2 * time.Second, P90: 2 * time.Second},
		Windows: Times{Count: 5, Median: time.Minute, P90: time.Minute},
		Jobs:    3,

		SlowestOn: windows,
		TimedIn:   []string{"Linux Integration (b)", "Windows Integration (a)"},
		Change:    &testChange,
	}}, rep.SlowTests, "the change is that of Windows")

	require.NoError(t, renderSite(t.Context(), dir, runs, nil, samples, now))
	for name, want := range map[string][]string{
		"index.html":          {"Dec 16: 40.0 min, 5 runs"},
		"slowness/index.html": {"&#43;10.0 min", "100%", "Test: 36.5 min", "60 s", "&#43;10 s"},
	} {
		page, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		for _, w := range want {
			assert.Contains(t, string(page), w, name)
		}
	}
}

func TestTrend(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	trend := newTrend(since, since.AddDate(0, 0, 3), map[string][]int{
		"2026-12-01": {100, 90, 110}, "2026-12-03": {100},
	})
	assert.Equal(t, 100*time.Second, trend.Typical)
	assert.Equal(t, []DayTimes{
		{Date: since, Count: 3, P10: 90 * time.Second, Median: 100 * time.Second, P90: 110 * time.Second},
		{Date: since.AddDate(0, 0, 1)},
		{Date: since.AddDate(0, 0, 2), Count: 1, P10: 100 * time.Second, Median: 100 * time.Second, P90: 100 * time.Second},
	}, trend.Days)
	for seconds, want := range map[int]float64{100: 12, 120: 6, 80: 18, 500: 0, 1: 24} {
		assert.InDelta(t, want, trend.Y(time.Duration(seconds)*time.Second), 0.01, seconds)
	}
	assert.InDelta(t, 22, trend.MarkY(time.Second), 0.01, "the mark stays in the chart")
}

func TestTrendSummary(t *testing.T) {
	since := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	days := map[string][]int{"2026-10-01": {50}, "2026-11-29": {600}}
	assert.Equal(t, "From 50 s in the first 30 days to 10.0 min in the last", newTrend(since, since.AddDate(0, 0, 60), days).Summary())
	assert.Equal(t, "Typically 50 s", newTrend(since, since.AddDate(0, 0, 59), days).Summary(), "the periods would overlap")
	delete(days, "2026-10-01")
	assert.Equal(t, "Typically 10.0 min", newTrend(since, since.AddDate(0, 0, 60), days).Summary())
}

func TestPercentile(t *testing.T) {
	assert.Equal(t, 28*time.Second, percentile([]int{20, 28}, 90))
	assert.Equal(t, 20*time.Second, percentile([]int{20, 28}, 10))
	assert.Equal(t, 9*time.Second, percentile([]int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, 90))
}
