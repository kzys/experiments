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
	retried.Jobs = append(retried.Jobs, Job{ID: 9999, Name: "Integration", StartedAt: now, Seconds: 600})
	mergedToMain := run(PullRequest, "CI", "", 3, "TestA")
	mergedToMain.Commit = "merged to main"
	// All of the tests failed together, so none is counted on its own.
	together := []string{"TestA/z"}
	for i := range 9 {
		together = append(together, fmt.Sprintf("TestTogether%d", i))
	}
	mass := run(PullRequest, "CI", "", 4, together...)
	mass.Commit = "merged to main"
	setup := run(MergeQueue, "CI", "main", 1, "x")
	setup.Jobs[0].Failure = &Failure{Step: "Run org/action@0123456789abcdef0123456789abcdef01234567"}
	empty := run(Schedule, "Nightly", "main", 1)
	empty.Jobs = nil
	runs := []Run{
		run(MergeQueue, "CI", "main", 1, "TestA/x", "<b>spec with spaces"),
		run(MergeQueue, "CI", "main", 3),
		run(MergeQueue, "CI", "main", 40, "TestOld"),
		setup,
		mergedToMain,
		mass,
		retried,
		run(PullRequest, "CI", "main", 1, "TestBroken"),
		run(MergeQueue, "CI", "main", 10, "TestOlder"),
		run(Schedule, "Windows periodic", "main", 3, "TestWin", "TestWinFixed"),
		run(Schedule, "Windows periodic", "main", 2, "TestWin"),
		run(Schedule, "Windows periodic", "main", 40, "TestWin"),
		run(Schedule, "Hyper-V", "main", 2, "TestHyperV"),
		run(Schedule, "Hyper-V", "main", 1),
		empty,
	}
	merged := map[string]MergedPull{"merged": {Number: 7, Base: "release/2.4"}, "merged to main": {Number: 8, Base: "main"}}

	dir := t.TempDir()
	path := filepath.Join(dir, "ci.db")
	require.NoError(t, createDB(t.Context(), path, runs, merged, nil))
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer db.Close()
	rep, err := queryReport(t.Context(), db, now)
	require.NoError(t, err)

	assert.Equal(t, []Group{
		{Base: "main", Source: "merge_queue", Workflow: "CI", Runs: 4, Failed: 3, Latest: "2026-12-16", FailedInARow: 2},
		{Base: "main", Source: "merged_pr", Workflow: "CI", Runs: 2, Failed: 2, Latest: "2026-12-14", FailedInARow: 2},
		{Base: "release/2.4", Source: "merged_pr", Workflow: "CI", Runs: 1, Failed: 1, Latest: "2026-12-15", FailedInARow: 1},
		{Base: "main", Source: "scheduled", Workflow: "Hyper-V", Runs: 2, Failed: 1, Latest: "2026-12-16",
			Tests: []GroupTest{{Name: "TestHyperV", Runs: 1, LastSeen: "2026-12-15"}}},
		{Base: "main", Source: "scheduled", Workflow: "Windows periodic", Runs: 2, Failed: 2, Latest: "2026-12-15", FailedInARow: 3,
			Tests: []GroupTest{
				{Name: "TestWin", Runs: 2, LastSeen: "2026-12-15", InLatest: true},
				{Name: "TestWinFixed", Runs: 1, LastSeen: "2026-12-14"},
			}},
	}, rep.Groups)
	assert.Equal(t, []TestRow{
		{Name: "TestA", Subtests: []string{"x", "y"}, Runs: 3, Recent: 3, ByGroup: []int{1, 1, 1}, LastSeen: "2026-12-16"},
		{Name: "<b>spec with spaces", Runs: 1, Recent: 1, ByGroup: []int{1, 0, 0}, LastSeen: "2026-12-16"},
		{Name: "TestOlder", Runs: 1, ByGroup: []int{1, 0, 0}, LastSeen: "2026-12-07"},
	}, rep.Tests)
	assert.Equal(t, rep.Tests[:2], rep.RecentTests())
	assert.Equal(t, rep.Tests[2:], rep.OlderTests())
	assert.Equal(t, []MassFailure{
		{RunID: mass.ID, JobID: mass.Jobs[0].ID, Job: "Integration", Base: "main", Tests: 10, Date: "2026-12-13"},
	}, rep.MassFailures)
	assert.Equal(t, []StepRow{{Name: "Run org/action", Jobs: 1, LastSeen: "2026-12-16"}}, rep.Steps)
	assert.Equal(t, []JobRow{
		{Workflow: "CI", Name: "Integration", Executions: 8, Failed: 6, Minutes: 10},
		{Workflow: "Windows periodic", Name: "Integration", Executions: 2, Failed: 2, Minutes: 10},
		{Workflow: "Hyper-V", Name: "Integration", Executions: 2, Failed: 1, Minutes: 10},
	}, rep.Jobs)

	require.Len(t, rep.Weeks, 5, "the week that started before the data is left out")
	assert.Equal(t, 2, rep.Weeks[4].Runs)
	assert.Equal(t, 2, rep.Weeks[4].Failed)
	assert.Equal(t, 100, rep.AxisMax())

	require.NoError(t, renderSite(t.Context(), dir, runs, merged, nil, now))
	index, err := os.ReadFile(filepath.Join(dir, "index.html"))
	require.NoError(t, err)
	assert.Contains(t, string(index), "&lt;b&gt;spec with spaces")
	assert.Contains(t, string(index), `href="failures.html?base=release%2F2.4&amp;from=2026-11-18&amp;source=merged_pr&amp;test=TestA"`)
	assert.NotContains(t, string(index), "TestBroken")
	assert.FileExists(t, filepath.Join(dir, "ci.db.gz"))
}

func TestRenderEmpty(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, renderSite(t.Context(), dir, nil, nil, nil, time.Now()))
	index, err := os.ReadFile(filepath.Join(dir, "index.html"))
	require.NoError(t, err)
	assert.Contains(t, string(index), "No runs collected yet.")
}
