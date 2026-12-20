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

	dir := t.TempDir()
	path := filepath.Join(dir, "ci.db")
	require.NoError(t, createDB(t.Context(), path, runs, nil, samples))
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer db.Close()
	rep, err := queryReport(t.Context(), db, now)
	require.NoError(t, err)

	last := rep.WaitWeeks[len(rep.WaitWeeks)-1]
	assert.Equal(t, Times{Count: 5, Median: 40 * time.Minute, P90: 40 * time.Minute}, last.PullRequests, "without the failed and the retried run")
	assert.Equal(t, Times{Count: 1, Median: 20 * time.Minute, P90: 20 * time.Minute}, last.MergeQueue)
	assert.Equal(t, 40, rep.WaitMax())
	lines := rep.WaitLines()
	require.Len(t, lines, 2)
	assert.Len(t, lines[0].Points, 3, "weeks without runs are skipped")
	assert.InDelta(t, 50, lines[1].Points[0].Y, 0.01)

	// The retried run's job passed, so it counts here.
	change, finishesLast := 10*time.Minute, 100
	assert.Equal(t, []SlowJob{{
		Workflow: "CI", Name: "Windows Integration (a)",
		Times:  Times{Count: 7, Median: 38 * time.Minute, P90: 38 * time.Minute},
		Change: &change,
		Last:   &finishesLast,
		Steps:  []SlowStep{{"Test", 38*time.Minute - 90*time.Second}, {"Use org/action", 90 * time.Second}},
	}}, rep.SlowJobs, "the Linux job is too fast")

	testChange := 10 * time.Second
	assert.Equal(t, []SlowTest{{
		Name:    "TestSlow",
		Linux:   Times{Count: 5, Median: 2 * time.Second, P90: 2 * time.Second},
		Windows: Times{Count: 5, Median: time.Minute, P90: time.Minute},
		Jobs:    2,
		Change:  &testChange,
	}}, rep.SlowTests, "the change is that of Windows")

	require.NoError(t, renderSite(t.Context(), dir, runs, nil, samples, now))
	index, err := os.ReadFile(filepath.Join(dir, "index.html"))
	require.NoError(t, err)
	for _, want := range []string{"&#43;10.0 min", "100%", "Pull requests: 40.0 min, 5 runs", "Test: 36.5 min", "60 s", "&#43;10 s"} {
		assert.Contains(t, string(index), want)
	}
}
