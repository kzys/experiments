package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResultsArtifact(t *testing.T) {
	for job, want := range map[string]string{
		"Linux Integration (io.containerd.runc.v2, runc, ubuntu-24.04, systemd)": "TestResults io.containerd.runc.v2 runc ubuntu-24.04 systemd",
		"Windows Integration (windows-2022, cgroupfs)":                           "TestResults windows-2022 cgroupfs",
		"VM integration (fedora-44, cgroupfs, runc)":                             "",
		"Protobuf": "",
	} {
		got, ok := resultsArtifact(job)
		assert.Equal(t, want, got, job)
		assert.Equal(t, want != "", ok, job)
	}
}

func TestSampleRun(t *testing.T) {
	pull := func(id int64, commit string, jobs ...Job) Run {
		return Run{ID: id, Trigger: PullRequest, Commit: commit, Jobs: jobs}
	}
	windows, vm := Job{ID: 1, Name: "Windows Integration (a)"}, Job{ID: 2, Name: "VM integration (a)"}
	failed := Job{ID: 3, Name: "VM integration (a)", Failure: &Failure{}}
	again := Job{ID: 4, Name: "Windows Integration (a)"}
	merged := map[string]MergedPull{"main": {Base: "main"}, "release": {Base: "release/2.4"}}

	run, jobs := sampleRun([]Run{
		pull(1, "release", windows, vm),
		pull(2, "unmerged", windows, vm),
		pull(3, "main", windows, failed),
		pull(4, "main", windows, failed, Job{Name: "Protobuf"}, vm, again),
		pull(5, "main", windows, vm),
	}, merged)
	assert.EqualValues(t, 4, run.ID)
	assert.Equal(t, []Job{vm, again}, jobs, "the latest of each job that passed")

	_, jobs = sampleRun(nil, merged)
	assert.Empty(t, jobs)
}

func TestCollectTestTimes(t *testing.T) {
	var artifact bytes.Buffer
	z := zip.NewWriter(&artifact)
	for name, body := range map[string]string{
		"test-integration-serial-junit.xml": `<testsuites><testsuite>
			<testcase name="TestA" time="1.500000"></testcase>
			<testcase name="TestA/sub" time="1.400000"></testcase>
			<testcase name="TestFast" time="0.900000"></testcase>
			<testcase name="TestSkipped" time="3"><skipped/></testcase>
			<testcase name="TestFailed" time="3"><failure>x</failure></testcase></testsuite></testsuites>`,
		"test-integration-parallel-junit.xml": `<testsuites><testsuite><testcase name="TestA" time="2"/></testsuite></testsuites>`,
		"report/containerd.log":               "not XML",
	} {
		w, err := z.Create(name)
		require.NoError(t, err)
		fmt.Fprint(w, body)
	}
	require.NoError(t, z.Close())

	day := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/actions/runs/1/artifacts":
			_ = json.NewEncoder(w).Encode(map[string]any{"artifacts": []map[string]any{
				{"id": 8, "name": "TestResults a b", "created_at": day.Add(time.Hour)}, // of another attempt
				{"id": 6, "name": "TestResults a b", "created_at": day.Add(time.Minute)},
				{"id": 7, "name": "TestResults c", "created_at": day.Add(time.Minute), "expired": true},
			}})
		case "/actions/artifacts/6/zip":
			_, _ = w.Write(artifact.Bytes())
		case "/actions/jobs/10/logs":
			fmt.Fprint(w, "2026-12-17T00:00:00Z \x1b[32m--- PASS: TestCRI (12.86s)\x1b[0m\n"+
				"2026-12-17T00:00:00Z     --- PASS: TestCRI/sub (12.00s)\n--- FAIL: TestX (5s)\n--- PASS: TestCRISuite (60s)\n")
		case "/actions/jobs/11/logs":
			fmt.Fprint(w, "--- PASS: TestVM (3.00s)\n--- PASS: TestVM (4.00s)\n")
		case "/actions/jobs/13/logs":
			http.Error(w, "gone", http.StatusGone)
		default:
			http.Error(w, "unexpected "+r.URL.Path, http.StatusForbidden)
		}
	}))
	defer srv.Close()
	c := &client{http: srv.Client(), baseURL: srv.URL, token: "token", backoff: time.Millisecond}
	st := store{dir: t.TempDir()}
	merged := map[string]MergedPull{"abc": {Number: 7, Base: "main"}}

	require.NoError(t, collectTestTimes(t.Context(), c, st, merged, day), "no runs")
	assert.Zero(t, requests.Load())

	run := Run{ID: 1, Trigger: PullRequest, Commit: "abc", CreatedAt: day, Jobs: []Job{
		{ID: 10, Name: "Linux Integration (a, b)", StartedAt: day, Seconds: 120},
		{ID: 11, Name: "VM integration (a)"},
		{ID: 12, Name: "Windows Integration (c)", StartedAt: day, Seconds: 120}, // its artifact expired
		{ID: 13, Name: "VM integration (b)"},                                    // its log is gone
	}}
	require.NoError(t, st.save(day, []Run{run}))
	require.NoError(t, collectTestTimes(t.Context(), c, st, merged, day))
	samples, err := st.loadAllTestTimes()
	require.NoError(t, err)
	require.Len(t, samples, 1)
	assert.EqualValues(t, 1, samples[0].RunID)
	require.Len(t, samples[0].Jobs, 4)
	assert.EqualValues(t, 10, samples[0].Jobs[0].JobID)
	assert.ElementsMatch(t, []TestTime{{"TestA", 1.5}, {"TestA", 2}, {"TestCRI", 12.86}}, samples[0].Jobs[0].Tests)
	assert.Equal(t, []JobTests{
		{JobID: 11, Tests: []TestTime{{"TestVM", 3}, {"TestVM", 4}}}, {JobID: 13}, {JobID: 12},
	}, samples[0].Jobs[1:])

	before := requests.Load()
	require.NoError(t, collectTestTimes(t.Context(), c, st, merged, day))
	assert.Equal(t, before, requests.Load(), "a stored day is not read again")

	// Another job passed when it was run again.
	run.Jobs = append(run.Jobs, Job{ID: 11, Name: "VM integration (c)"})
	require.NoError(t, st.save(day, []Run{run}))
	require.NoError(t, collectTestTimes(t.Context(), c, st, merged, day))
	sample, err := st.loadTestTimes(day)
	require.NoError(t, err)
	assert.Len(t, sample.Jobs, 5)

	// The runs of a day are still found next to the test times.
	runs, err := st.loadAll()
	require.NoError(t, err)
	assert.Len(t, runs, 1)
}
