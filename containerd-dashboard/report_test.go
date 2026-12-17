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
	// flaky returns a run whose job failed in tests and then passed.
	flaky := func(id int64, daysAgo int, tests ...string) Run {
		at := now.AddDate(0, 0, -daysAgo)
		return Run{ID: id, Attempt: 2, CreatedAt: at, Base: "main", Jobs: []Job{
			{ID: id * 10, Name: "Integration", StartedAt: at, Seconds: 600, Failure: &Failure{Step: "Run", Tests: tests}},
			{ID: id*10 + 1, Name: "Integration", StartedAt: at.Add(time.Hour), Seconds: 600},
		}}
	}
	broken := Run{ID: 4, Attempt: 1, CreatedAt: now.AddDate(0, 0, -1), Jobs: []Job{
		{ID: 40, Name: "Integration", Failure: &Failure{Tests: []string{"TestBroken"}}},
	}}
	dir := t.TempDir()
	path := filepath.Join(dir, "ci.db")
	runs := []Run{
		flaky(1, 2, "TestA/x", "TestA/y"),
		flaky(2, 1, "TestA/x", "<b>spec with spaces"),
		flaky(3, 1),
		broken,
		flaky(5, 40, "TestOld"),
	}
	require.NoError(t, createDB(t.Context(), path, runs))
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer db.Close()
	rep, err := queryReport(t.Context(), db, now)
	require.NoError(t, err)

	assert.Equal(t, 4, rep.Runs)
	assert.Equal(t, 3, rep.FlakyRuns)
	assert.Equal(t, 3, rep.FlakedJobs)

	require.Len(t, rep.Tests, 2)
	assert.Equal(t, "TestA", rep.Tests[0].Name)
	assert.Equal(t, []string{"x", "y"}, rep.Tests[0].Subtests)
	assert.Equal(t, 2, rep.Tests[0].Jobs)
	assert.Equal(t, "2026-12-16", rep.Tests[0].LastSeen)

	require.Len(t, rep.Steps, 1)
	assert.Equal(t, "Run", rep.Steps[0].Name)
	assert.Equal(t, []JobRow{{Name: "Integration", Executions: 7, Failed: 4, Flaked: 3, Minutes: 9}}, rep.Jobs)
	assert.Equal(t, []BranchRow{
		{Name: "main", Runs: 3, FailedRuns: 3, FlakyRuns: 3},
		{Name: "unknown", Runs: 1, FailedRuns: 1},
	}, rep.Branches)

	require.Len(t, rep.Weeks, 5, "the week that started before the data is left out")
	assert.Equal(t, 4, rep.Weeks[4].Runs)
	assert.Equal(t, 80, rep.AxisMax())

	require.NoError(t, renderSite(t.Context(), dir, runs, now))
	index, err := os.ReadFile(filepath.Join(dir, "index.html"))
	require.NoError(t, err)
	assert.Contains(t, string(index), "&lt;b&gt;spec with spaces")
	assert.Contains(t, string(index), `href="failures.html?from=2026-11-18&amp;outcome=flaked&amp;test=TestA"`)
	assert.FileExists(t, filepath.Join(dir, "ci.db.gz"))
}

func TestRenderEmpty(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, renderSite(t.Context(), dir, nil, time.Now()))
	index, err := os.ReadFile(filepath.Join(dir, "index.html"))
	require.NoError(t, err)
	assert.Contains(t, string(index), "No runs collected yet.")
}
