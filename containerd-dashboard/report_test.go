package main

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReport(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	var id int64
	// run returns a run with one job, which failed in tests if there are any.
	run := func(trigger Trigger, workflow, base string, daysAgo int, tests ...string) Run {
		id += 10
		at := now.AddDate(0, 0, -daysAgo)
		j := Job{ID: id + 1, Name: "Integration", StartedAt: at, Seconds: 600}
		if len(tests) > 0 {
			j.Failure = &Failure{Step: "Run", Tests: tests}
		}
		return Run{ID: id, Workflow: workflow, Trigger: trigger, Commit: "other", Attempt: 1, CreatedAt: at, Base: base, Jobs: []Job{j}}
	}

	retried := run(PullRequest, "CI", "", 2, "TestA/y")
	retried.Commit = "merged"
	retried.Attempt = 4
	retried.Jobs = append(retried.Jobs, Job{ID: 9999, Name: "Integration", StartedAt: now, Seconds: 600})
	mergedToMain := run(PullRequest, "CI", "", 3, "TestA")
	mergedToMain.Commit = "merged to main"
	// All of the tests failed together, so none is counted on its own.
	together := []string{"TestA/z"}
	for i := range 9 {
		together = append(together, fmt.Sprintf("TestTogether%d", i))
	}
	// TestA isn't known to run on this branch.
	older := run(PullRequest, "CI", "", 3)
	older.Commit = "merged to older"
	mass := run(PullRequest, "CI", "", 4, together...)
	mass.Commit = "merged to main"
	setup := run(MergeQueue, "CI", "main", 1, "x")
	setup.Jobs[0].Failure = &Failure{Step: "Run org/action@0123456789abcdef0123456789abcdef01234567"}
	empty := run(Schedule, "Nightly", "main", 1)
	empty.Jobs = nil
	noTests := run(Schedule, "Hyper-V", "main", 0, "x")
	noTests.Jobs[0].Failure = &Failure{Step: "Build"}
	old := run(MergeQueue, "CI", "main", 40, "TestOld")
	old.Attempt = 2
	runs := []Run{
		run(MergeQueue, "CI", "main", 1, "TestA/x", "<b>spec with spaces"),
		run(MergeQueue, "CI", "main", 3),
		old,
		setup,
		mergedToMain,
		older,
		mass,
		retried,
		run(PullRequest, "CI", "main", 1, "TestBroken"),
		run(MergeQueue, "CI", "main", 10, "TestOlder"),
		run(Schedule, "Windows periodic", "main", 3, "TestWin", "TestWinFixed"),
		run(Schedule, "Windows periodic", "main", 2, "TestWin"),
		run(Schedule, "Windows periodic", "main", 40, "TestWin"),
		run(Schedule, "Hyper-V", "main", 2, "TestHyperV"),
		run(Schedule, "Hyper-V", "main", 1),
		noTests,
		run(Schedule, "Hyper-V", "main", 3),
		empty,
	}
	merged := map[string]MergedPull{"merged": {Number: 7, Base: "release/2.4"}, "merged to main": {Number: 8, Base: "main"}, "merged to older": {Number: 9, Base: "release/2.0"}}

	dir := t.TempDir()
	path := filepath.Join(dir, "ci.db")
	require.NoError(t, createDB(t.Context(), path, runs, merged, nil))
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer db.Close()
	rep, err := queryReport(t.Context(), db, now)
	require.NoError(t, err)

	last := func(d Days) Day { return d[len(d)-1-3] } // 3 days ago
	ago := now.Truncate(24*time.Hour).AddDate(0, 0, -3)
	assert.Equal(t, Day{Date: ago, Ran: 1}, last(rep.Groups[0].Days))
	assert.Equal(t, Day{Date: ago, Failed: 1, Ran: 1}, last(rep.Groups[1].Days))
	assert.Equal(t, Day{Date: ago, Failed: 1, Ran: 2}, last(rep.Tests[0].Days), "the run in the merge queue has the job, and the one on release/2.0 lacks the test")
	assert.Equal(t, Day{Date: ago, Failed: 1, Ran: 3}, last(rep.Jobs[0].Days))
	assert.Zero(t, rep.Tests[0].Days[len(rep.Tests[0].Days)-1-4].Ran, "without the job in which many tests failed")
	assert.Equal(t, Day{Date: ago.AddDate(0, 0, 1), Failed: 1, Ran: 1, Reruns: 3}, rep.Groups[2].Days[len(rep.Groups[2].Days)-1-2])
	assert.Equal(t, 24, rep.Groups[2].Days.Height())
	assert.Equal(t, "Failed on 1 of 1 days, last on Dec 15, 3 re-runs", rep.Groups[2].Days.Summary())
	hyperV := rep.Groups[4].Tests[0].Days
	assert.Zero(t, hyperV[len(hyperV)-4].Ran, "a run that passed before the first failure")
	assert.Equal(t, 1, hyperV[len(hyperV)-2].Ran, "a run that passed")
	assert.Zero(t, hyperV[len(hyperV)-1].Ran, "a run that failed without naming a test")
	steps := rep.Steps[1].Days
	assert.Equal(t, Day{Date: ago.AddDate(0, 0, 2), Failed: 1, Ran: 2}, steps[len(steps)-2])
	for i, r := range rep.Steps {
		assertDays(t, r.Jobs, -1, r.Days)
		rep.Steps[i].Days = nil
	}
	for i, g := range rep.Groups {
		assert.Len(t, g.Days, 41, "since the first run")
		assertDays(t, g.Failed, g.Runs, g.Days)
		rep.Groups[i].Days = nil
		for k, test := range g.Tests {
			assertDays(t, test.Runs, -1, test.Days)
			g.Tests[k].Days = nil
		}
	}
	for i, r := range rep.Tests {
		assertDays(t, r.Runs, -1, r.Days)
		rep.Tests[i].Days = nil
	}
	for i, j := range rep.Jobs {
		assertDays(t, j.Failed, j.Executions, j.Days)
		rep.Jobs[i].Days = nil
	}

	assert.Equal(t, []Group{
		{Base: "main", Source: "merge_queue", Workflow: "CI", Runs: 4, Failed: 3, Latest: "2026-12-16", FailedInARow: 2},
		{Base: "main", Source: "merged_pr", Workflow: "CI", Runs: 2, Failed: 2, Latest: "2026-12-14", FailedInARow: 2},
		{Base: "release/2.4", Source: "merged_pr", Workflow: "CI", Runs: 1, Failed: 1, Reruns: 3, Latest: "2026-12-15", FailedInARow: 1},
		{Base: "release/2.0", Source: "merged_pr", Workflow: "CI", Runs: 1, Latest: "2026-12-14"},
		{Base: "main", Source: "scheduled", Workflow: "Hyper-V", Runs: 4, Failed: 2, Latest: "2026-12-17", FailedInARow: 1,
			Tests: []GroupTest{{Name: "TestHyperV", Runs: 1}}},
		{Base: "main", Source: "scheduled", Workflow: "Windows periodic", Runs: 2, Failed: 2, Latest: "2026-12-15", FailedInARow: 3,
			Tests: []GroupTest{
				{Name: "TestWin", Runs: 2, InLatest: true},
				{Name: "TestWinFixed", Runs: 1},
			}},
	}, rep.Groups)
	assert.Equal(t, []TestRow{
		{Name: "TestA", Subtests: []string{"x", "y"}, Runs: 3, Recent: 3},
		{Name: "<b>spec with spaces", Runs: 1, Recent: 1},
		{Name: "TestOlder", Runs: 1},
	}, rep.Tests)
	assert.Equal(t, rep.Tests[:2], rep.RecentTests())
	assert.Equal(t, rep.Tests[2:], rep.OlderTests())
	assert.Equal(t, []MassFailure{
		{RunID: mass.ID, JobID: mass.Jobs[0].ID, Job: "Integration", Base: "main", Tests: 10, Date: "2026-12-13"},
	}, rep.MassFailures)
	assert.Equal(t, []StepRow{{Name: "Build", Jobs: 1}, {Name: "Run org/action", Jobs: 1}}, rep.Steps)
	assert.Equal(t, []JobRow{
		{Workflow: "CI", Name: "Integration", Executions: 9, Failed: 6, Minutes: 10},
		{Workflow: "Hyper-V", Name: "Integration", Executions: 4, Failed: 2, Minutes: 10},
		{Workflow: "Windows periodic", Name: "Integration", Executions: 2, Failed: 2, Minutes: 10},
	}, rep.Jobs)

	require.NoError(t, renderSite(t.Context(), dir, runs, merged, nil, now))
	index, err := os.ReadFile(filepath.Join(dir, "index.html"))
	require.NoError(t, err)
	assert.Contains(t, string(index), `href="failures/?base=main&amp;from=2026-11-18&amp;source=merge_queue&amp;workflow=CI"`)
	assert.Contains(t, string(index), `<time datetime="2026-12-17T12:00:00Z">2026-12-17 12:00 UTC</time>`)
	assert.Contains(t, string(index), `<time datetime="2026-12-17T14:07:00Z">2026-12-17 14:07 UTC</time>`)
	assert.Contains(t, string(index), "<title>Dec 15: 1 of 1 failed, 3 re-runs</title>")
	assert.FileExists(t, filepath.Join(dir, "localtime.js"))
	flakiness, err := os.ReadFile(filepath.Join(dir, "flakiness", "index.html"))
	require.NoError(t, err)
	assert.Contains(t, string(flakiness), "&lt;b&gt;spec with spaces")
	assert.Contains(t, string(flakiness), `href="../failures/?from=2026-11-18&amp;source=expected&amp;test=TestA&amp;workflow=CI"`)
	assert.Contains(t, string(flakiness), "<title>Dec 14: 1 of 2 failed</title>")
	assert.NotContains(t, string(flakiness), "TestBroken")
	assert.FileExists(t, filepath.Join(dir, "ci.db.gz"))
}

// assertDays checks the totals of the last reportDays days. A negative ran isn't
// checked.
func assertDays(t *testing.T, failed, ran int, days Days) {
	t.Helper()
	var f, r int
	for _, d := range days[len(days)-reportDays:] {
		f += d.Failed
		r += d.Ran
	}
	assert.Equal(t, failed, f)
	if ran >= 0 {
		assert.Equal(t, ran, r)
	}
}

func TestNextUpdate(t *testing.T) {
	workflow, err := os.ReadFile("../.github/workflows/containerd-dashboard.yml")
	require.NoError(t, err)
	assert.Contains(t, string(workflow), fmt.Sprintf("- cron: %q\n      timezone: %s\n", updateCron, updateTimezone))

	for _, c := range []struct{ now, want string }{
		{"2026-12-17T14:06:59Z", "2026-12-17T14:07:00Z"},
		{"2026-12-17T14:07:00Z", "2026-12-17T20:07:00Z"},
		{"2026-12-17T23:41:00Z", "2026-12-18T02:07:00Z"},
		{"2026-07-01T12:00:00Z", "2026-07-01T13:07:00Z"}, // daylight saving time
	} {
		now, err := time.Parse(time.RFC3339, c.now)
		require.NoError(t, err)
		next, err := nextUpdate(now)
		require.NoError(t, err)
		assert.Equal(t, c.want, next.Format(time.RFC3339))
	}
}

func TestFailedHeight(t *testing.T) {
	for _, c := range []struct{ failed, ran, want int }{{0, 5, 0}, {5, 5, 16}, {1, 2, 8}, {1, 100, 3}, {99, 100, 13}} {
		assert.Equal(t, c.want, Day{Failed: c.failed, Ran: c.ran}.FailedHeight(), c)
	}
}

func TestLastFailure(t *testing.T) {
	assert.Equal(t, 2, Days{{Failed: 1}, {Failed: 1}, {Ran: 1}}.LastFailure())
	assert.Zero(t, Days{{Ran: 1}}.LastFailure())
}

func TestDaysSummary(t *testing.T) {
	date := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	assert.Equal(t, "Failed on 1 of 2 days, last on Dec 17", Days{{Date: date, Failed: 1, Ran: 2}, {}, {Ran: 1}}.Summary())
	assert.Equal(t, "Passed every day, 1 in total", Days{{}, {Ran: 1}}.Summary())
	assert.Equal(t, "Passed every day, 1 in total, 1 re-run", Days{{}, {Ran: 1, Reruns: 1}}.Summary())
}

func TestRenderEmpty(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, renderSite(t.Context(), dir, nil, nil, nil, time.Now()))
	for name, want := range map[string][]string{
		"index.html":           {"No runs collected yet.", `href="flakiness/"`, `href="slowness/"`, `href="blocking/"`},
		"flakiness/index.html": {"No runs collected yet."},
		"slowness/index.html":  {"Nothing slow was collected yet."},
	} {
		page, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		for _, w := range want {
			assert.Contains(t, string(page), w, name)
		}
	}
	blocking, err := os.ReadFile(filepath.Join(dir, "blocking", "data.json"))
	require.NoError(t, err)
	assert.NotContains(t, string(blocking), "null")
}
