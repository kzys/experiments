package main

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestJobGroup(t *testing.T) {
	for name, want := range map[string]string{
		"Linters (ubuntu-24.04)":                 "Linters",
		"Linters (macos-latest)":                 "Linters (macOS)",
		"MacOS unit tests":                       "Unit tests (macOS)",
		"Protobuf":                               "Protobuf",
		"runsc (gVisor) integration (cgroupfs)":  "runsc (gVisor) integration",
		"E2E / Kubernetes Node (master)":         "Kubernetes Node E2E",
		"E2E K8s release-1.34 / Kubernetes Node": "Kubernetes Node E2E",
	} {
		assert.Equal(t, want, timedJob{name: name}.group(), name)
	}
}

func TestBlocking(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	var id int64
	// Jobs are given as their start and length in minutes.
	type times map[string][2]int
	run := func(trigger Trigger, daysAgo int, jobs times) Run {
		id += 100
		r := Run{ID: id, Workflow: "CI", Trigger: trigger, Commit: "other", Attempt: 1, CreatedAt: now.AddDate(0, 0, -daysAgo), Base: "main"}
		for name, m := range jobs {
			r.Jobs = append(r.Jobs, Job{ID: id + int64(len(r.Jobs)) + 1, Name: name, StartedAt: r.CreatedAt.Add(time.Duration(m[0]) * time.Minute), Seconds: 60 * m[1], Steps: []Step{}})
		}
		return r
	}
	usual := times{"Linters (ubuntu)": {0, 3}, "Linters (macos-latest)": {0, 2}, "Binaries (a)": {3, 2}, "Binaries (b)": {3, 4}, "E2E / Node": {0, 5}}
	failed := run(PullRequest, 1, times{"Linters (macos-latest)": {30, 2}})
	failed.Jobs[0].Failure = &Failure{Step: "Lint"}
	retried := run(PullRequest, 1, usual)
	retried.Attempt = 2
	runs := []Run{
		run(PullRequest, 3, usual),
		run(PullRequest, 2, times{"Linters (ubuntu)": {0, 3}, "Linters (macos-latest)": {20, 2}, "Binaries (a)": {23, 2}, "E2E / Node": {0, 5}}),
		run(PullRequest, 1, times{"Linters (ubuntu)": {0, 3}, "Binaries (a)": {3, 2}, "E2E / Node": {0, 40}}),
		run(PullRequest, 40, times{"MacOS unit tests": {12, 1}, "Linters (ubuntu)": {0, 1}}),
		failed, retried,
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "ci.db")
	require.NoError(t, createDB(t.Context(), path, runs, nil, nil))
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer db.Close()
	rep, err := queryReport(t.Context(), db, now)
	require.NoError(t, err)

	got := rep.Blocking.PullRequests
	require.Len(t, got.Runs, 3, "without the failed, retried and old ones")
	assert.Equal(t, []PathJob{{"Linters (ubuntu)", 0, 180}, {"Binaries (b)", 0, 240}}, got.Runs[0].Path)
	assert.Equal(t, []PathJob{{"Linters (macos-latest)", 1200, 120}, {"Binaries (a)", 60, 120}}, got.Runs[1].Path)
	assert.Equal(t, []PathJob{{"E2E / Node", 0, 2400}}, got.Runs[2].Path, "it doesn't wait for the checks")
	for _, r := range got.Runs {
		var total int
		for _, j := range r.Path {
			total += j.Waited + j.Seconds
		}
		assert.Equal(t, r.Seconds, total, "the path has no holes")
	}
	assert.Equal(t, 180, got.ChecksEnd)
	var names []string
	for _, j := range got.Jobs {
		names = append(names, j.Name)
	}
	assert.Equal(t, []string{"Kubernetes Node E2E", "Linters", "Linters (macOS)", "Binaries"}, names)
	assert.Equal(t, BlockingJob{
		Name: "Binaries", AfterChecks: true, Best: 120, Median: 180, Worst: 240, Blocked: 2,
		Times: []BlockingTime{{0, "Binaries (b)", 0, 240, true}, {1, "Binaries (a)", 60, 120, true}, {2, "Binaries (a)", 0, 120, false}},
	}, got.Jobs[3])
	assert.Empty(t, rep.Blocking.MergeQueue.Runs)

	days := rep.Blocking.MacOS
	assert.Equal(t, MachineDay{Date: "2026-11-07", Jobs: 1, Median: 660, P90: 660, Longest: 660, Long: 1}, days[0], "after the checks")
	assert.Equal(t, MachineDay{Date: "2026-12-16", Jobs: 1, Median: 1800, P90: 1800, Longest: 1800, Long: 1}, days[len(days)-2], "also in failed runs")
	assert.Equal(t, MachineDay{Date: "2026-12-17"}, days[len(days)-1])

	require.NoError(t, renderSite(t.Context(), dir, runs, nil, nil, now))
	b, err := os.ReadFile(filepath.Join(dir, "blocking", "data.json"))
	require.NoError(t, err)
	var read Blocking
	require.NoError(t, json.Unmarshal(b, &read))
	assert.Equal(t, rep.Blocking, read)
	assert.FileExists(t, filepath.Join(dir, "blocking", "index.html"))
}
