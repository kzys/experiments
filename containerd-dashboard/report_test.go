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
	setup := run(MergeQueue, "CI", "main", 1, "x")
	setup.Jobs[0].Failure.Tests = nil
	empty := run(Schedule, "Nightly", "main", 1)
	empty.Jobs = nil
	runs := []Run{
		run(MergeQueue, "CI", "main", 1, "TestA/x", "<b>spec with spaces"),
		run(MergeQueue, "CI", "main", 3),
		run(MergeQueue, "CI", "main", 40, "TestOld"),
		setup,
		mergedToMain,
		retried,
		run(PullRequest, "CI", "main", 1, "TestBroken"),
		run(Schedule, "Windows periodic", "main", 1, "TestWin"),
		empty,
	}
	merged := map[string]MergedPull{"merged": {Number: 7, Base: "release/2.4"}, "merged to main": {Number: 8, Base: "main"}}

	dir := t.TempDir()
	path := filepath.Join(dir, "ci.db")
	require.NoError(t, createDB(t.Context(), path, runs, merged))
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer db.Close()
	rep, err := queryReport(t.Context(), db, now)
	require.NoError(t, err)

	assert.Equal(t, []Group{
		{Base: "main", Source: "merge_queue", Workflow: "CI", Runs: 3, Failed: 2, LastPassed: "2026-12-14"},
		{Base: "main", Source: "merged_pr", Workflow: "CI", Runs: 1, Failed: 1},
		{Base: "release/2.4", Source: "merged_pr", Workflow: "CI", Runs: 1, Failed: 1},
		{Base: "main", Source: "scheduled", Workflow: "Windows periodic", Runs: 1, Failed: 1,
			Tests: []GroupTest{{Name: "TestWin", Runs: 1, LastSeen: "2026-12-16"}}},
	}, rep.Groups)
	assert.Equal(t, []TestRow{
		{Name: "TestA", Subtests: []string{"x", "y"}, Runs: 3, ByGroup: []int{1, 1, 1}, LastSeen: "2026-12-16"},
		{Name: "<b>spec with spaces", Runs: 1, ByGroup: []int{1, 0, 0}, LastSeen: "2026-12-16"},
	}, rep.Tests)
	assert.Equal(t, []StepRow{{Name: "Run", Jobs: 1, LastSeen: "2026-12-16"}}, rep.Steps)
	assert.Equal(t, []JobRow{
		{Workflow: "CI", Name: "Integration", Executions: 6, Failed: 4, Minutes: 10},
		{Workflow: "Windows periodic", Name: "Integration", Executions: 1, Failed: 1, Minutes: 10},
	}, rep.Jobs)

	require.Len(t, rep.Weeks, 5, "the week that started before the data is left out")
	assert.Equal(t, 1, rep.Weeks[4].Runs)
	assert.Equal(t, 1, rep.Weeks[4].Failed)
	assert.Equal(t, 100, rep.AxisMax())

	require.NoError(t, renderSite(t.Context(), dir, runs, merged, now))
	index, err := os.ReadFile(filepath.Join(dir, "index.html"))
	require.NoError(t, err)
	assert.Contains(t, string(index), "&lt;b&gt;spec with spaces")
	assert.Contains(t, string(index), `href="failures.html?base=release%2F2.4&amp;from=2026-11-18&amp;source=merged_pr&amp;test=TestA"`)
	assert.NotContains(t, string(index), "TestBroken")
	assert.FileExists(t, filepath.Join(dir, "ci.db.gz"))
}

func TestRenderEmpty(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, renderSite(t.Context(), dir, nil, nil, time.Now()))
	index, err := os.ReadFile(filepath.Join(dir, "index.html"))
	require.NoError(t, err)
	assert.Contains(t, string(index), "No runs collected yet.")
}
