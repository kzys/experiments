package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeGitHub serves one pull request run. Its first attempt failed in one
// job; the second, once rerun is set, passed.
type fakeGitHub struct {
	rerun    bool
	logReads atomic.Int32
	failOnce bool
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.failOnce {
		f.failOnce = false
		http.Error(w, "Server Error", http.StatusBadGateway)
		return
	}
	job := func(id int, name, conclusion, started string) map[string]any {
		return map[string]any{
			"id": id, "name": name, "conclusion": conclusion,
			"started_at": "2026-12-16T" + started + ":00Z", "completed_at": "2026-12-16T23:00:00Z",
			"steps": []map[string]any{
				{"name": "Set up", "conclusion": "success", "started_at": "2026-12-16T20:00:00Z", "completed_at": "2026-12-16T20:00:59Z"},
				{"name": "Run tests", "conclusion": conclusion, "started_at": "2026-12-16T20:01:00Z", "completed_at": "2026-12-16T20:03:00Z"},
				{"name": "Clean up", "conclusion": "skipped", "started_at": nil, "completed_at": nil},
			},
		}
	}
	var resp any
	switch r.URL.Path {
	case "/pulls":
		resp = []map[string]any{{
			"number":     7,
			"updated_at": "2026-12-17T00:00:00Z",
			"merged_at":  "2026-12-17T00:00:00Z",
			"head":       map[string]any{"label": "someone:fix", "sha": "abc"},
			"base":       map[string]any{"ref": "release/2.3"},
		}}
	case "/actions/workflows/ci.yml/runs":
		runs := []map[string]any{}
		if r.URL.Query().Get("created") == "2026-12-16" {
			attempt, conclusion := 1, "failure"
			if f.rerun {
				attempt, conclusion = 2, "success"
			}
			runs = append(runs,
				map[string]any{
					"id": 1, "event": "pull_request", "conclusion": conclusion, "run_attempt": attempt,
					"created_at": "2026-12-16T21:00:00Z", "head_branch": "fix", "head_sha": "abc",
					"head_repository": map[string]any{"owner": map[string]any{"login": "someone"}},
				},
				map[string]any{"id": 2, "event": "pull_request", "conclusion": "cancelled", "run_attempt": 1},
			)
		}
		resp = map[string]any{"workflow_runs": runs}
	case "/actions/workflows/nightly.yml/runs":
		runs := []map[string]any{}
		if r.URL.Query().Get("created") == "2026-12-17" {
			runs = append(runs,
				map[string]any{"id": 3, "event": "schedule", "conclusion": "cancelled", "run_attempt": 1, "created_at": "2026-12-17T01:00:00Z", "head_branch": "main"},
				map[string]any{"id": 5, "event": "schedule", "conclusion": "cancelled", "run_attempt": 1, "created_at": "2026-12-17T02:00:00Z", "head_branch": "main"},
				map[string]any{"id": 4, "event": "pull_request", "conclusion": "success", "run_attempt": 1},
			)
		}
		resp = map[string]any{"workflow_runs": runs}
	case "/actions/workflows/windows-periodic-trigger.yml/runs", "/actions/workflows/windows-hyperv-periodic-trigger.yml/runs":
		resp = map[string]any{"workflow_runs": []any{}}
	case "/actions/runs/3/jobs":
		resp = map[string]any{"jobs": []any{job(14, "Nightly", "cancelled", "21:03")}}
	case "/actions/runs/5/jobs":
		resp = map[string]any{"jobs": []any{job(16, "Nightly", "success", "21:03")}}
	case "/actions/jobs/14/logs":
		return
	case "/actions/runs/1/jobs":
		jobs := []map[string]any{
			job(10, "Build", "success", "21:01"),
			job(11, "Integration", "failure", "21:02"),
			job(12, "Skipped", "skipped", "21:02"),
			job(13, summaryJob, "failure", "21:30"),
			job(14, "Slow", "cancelled", "21:03"),
			job(15, "Stopped", "cancelled", "21:03"),
		}
		if f.rerun {
			jobs = append(jobs,
				job(20, "Build", "success", "21:01"), // a copy
				job(21, "Integration", "success", "22:00"),
			)
		}
		resp = map[string]any{"jobs": jobs}
	case "/check-runs/14/annotations":
		resp = []map[string]any{{"message": "The job has exceeded the maximum execution time of 1h0m0s"}}
	case "/check-runs/15/annotations":
		resp = []map[string]any{{"message": "The operation was canceled."}}
	case "/actions/jobs/11/logs":
		f.logReads.Add(1)
		fmt.Fprintln(w, "--- FAIL: TestX (0.1s)")
		return
	default:
		http.NotFound(w, r)
		return
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func TestCollect(t *testing.T) {
	gh := &fakeGitHub{failOnce: true}
	srv := httptest.NewServer(gh)
	defer srv.Close()
	c := &client{http: srv.Client(), baseURL: srv.URL, token: "token", backoff: time.Millisecond}
	st := store{dir: t.TempDir()}
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

	require.NoError(t, collect(t.Context(), c, st, now, 2))
	runs, err := st.loadAll()
	require.NoError(t, err)
	require.Len(t, runs, 3)
	assert.Equal(t, "release/2.3", runs[0].Base)
	assert.Equal(t, PullRequest, runs[0].Trigger)
	assert.Equal(t, "Nightly", runs[1].Workflow)
	require.Len(t, runs[1].Jobs, 1, "a scheduled run that timed out")
	assert.NotNil(t, runs[1].Jobs[0].Failure)
	assert.Empty(t, runs[2].Jobs, "a run that was cancelled for another reason")
	merged, err := st.loadMerged()
	require.NoError(t, err)
	assert.Equal(t, map[string]MergedPull{"abc": {Number: 7, Base: "release/2.3"}}, merged)
	require.Len(t, runs[0].Jobs, 3)
	assert.Equal(t, "Build", runs[0].Jobs[0].Name)
	assert.Nil(t, runs[0].Jobs[0].Failure)
	assert.Equal(t, []Step{{Name: "Run tests", Seconds: 120}}, runs[0].Jobs[0].Steps)
	assert.Equal(t, &Failure{Step: "Run tests", Tests: []string{"TestX"}}, runs[0].Jobs[1].Failure)
	assert.Equal(t, "Slow", runs[0].Jobs[2].Name)
	assert.Equal(t, &Failure{Step: "Run tests"}, runs[0].Jobs[2].Failure)

	// Data from before steps were collected is completed.
	old := runs[0]
	for i := range old.Jobs {
		old.Jobs[i].Steps = nil
	}
	old.Base = "release/9.9"
	require.NoError(t, st.save(now.AddDate(0, 0, -1).Truncate(24*time.Hour), []Run{old}))
	require.NoError(t, collect(t.Context(), c, st, now, 2))
	runs, err = st.loadAll()
	require.NoError(t, err)
	for _, j := range runs[0].Jobs {
		assert.NotEmpty(t, j.Steps, j.Name)
	}
	assert.Equal(t, []string{"TestX"}, runs[0].Jobs[1].Failure.Tests)
	assert.Equal(t, "release/9.9", runs[0].Base, "the stored base is kept")

	gh.rerun = true
	require.NoError(t, collect(t.Context(), c, st, now, 2))
	runs, err = st.loadAll()
	require.NoError(t, err)
	require.Len(t, runs, 3)
	assert.Equal(t, 2, runs[0].Attempt)
	assert.Len(t, runs[0].Jobs, 4)
	assert.NotNil(t, runs[0].Jobs[1].Failure, "the first attempt is kept")
	assert.EqualValues(t, 1, gh.logReads.Load(), "a known failure's log is not read again")
}

// TestCollectKeepsGoing checks that a run that can't be read doesn't stop the
// others from being saved.
func TestCollectKeepsGoing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pulls":
			fmt.Fprint(w, `[]`)
		case "/actions/workflows/ci.yml/runs":
			fmt.Fprint(w, `{"workflow_runs": [
				{"id": 1, "event": "merge_group", "conclusion": "success", "run_attempt": 1, "created_at": "2026-12-17T01:00:00Z"},
				{"id": 2, "event": "merge_group", "conclusion": "success", "run_attempt": 1, "created_at": "2026-12-17T02:00:00Z"}]}`)
		case "/actions/runs/2/jobs":
			fmt.Fprint(w, `{"jobs": []}`)
		default:
			http.Error(w, "no", http.StatusForbidden)
		}
	}))
	defer srv.Close()
	c := &client{http: srv.Client(), baseURL: srv.URL, token: "token", backoff: time.Millisecond}
	st := store{dir: t.TempDir()}

	err := collect(t.Context(), c, st, time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC), 1)
	require.ErrorContains(t, err, "/actions/runs/1/jobs")
	runs, err := st.loadAll()
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.EqualValues(t, 2, runs[0].ID)
}

func TestBaseBranch(t *testing.T) {
	assert.Equal(t, "release/2.0", baseBranch(apiRun{Event: "merge_group", HeadBranch: "gh-readonly-queue/release/2.0/pr-14551-beb615f"}, nil))
	assert.Equal(t, "main", baseBranch(apiRun{Event: "push", HeadBranch: "main"}, nil))
	assert.Empty(t, baseBranch(apiRun{Event: "pull_request", HeadBranch: "main"}, nil), "deleted fork")
}

func TestFailedTests(t *testing.T) {
	for _, tc := range []struct {
		name string
		log  string
		want []string
	}{
		{"none", "2026-12-17T00:00:00Z all good\nFAIL\n", nil},
		{"parents are dropped", "--- FAIL: TestA (1s)\n    --- FAIL: TestA/b (1s)\n        --- FAIL: TestA/b/c (1s)\n--- FAIL: TestAB (1s)\n", []string{"TestA/b/c", "TestAB"}},
		{"gotestsum", "\x1b[31m=== FAIL: integration/client TestA (0.00s)\x1b[0m\n=== FAIL: core/mount (0.00s)\n", []string{"TestA"}},
		{"ginkgo", "\x1b[38;5;9m[FAIL]\x1b[0m [sig-node] Summary API [It] should report [NodeConformance] [sig-node, NodeConformance]\n[TIMEDOUT] [0.210 seconds]\n--- FAIL: TestCRISuite (9s)\n", []string{"[sig-node] Summary API should report"}},
		{"invalid UTF-8", "--- FAIL: TestA/\xff (1s)\n--- FAIL: TestA/\xfe (1s)\n", []string{"TestA/?"}},
		{"wrapper without a spec", "--- FAIL: TestCRISuite (9s)", []string{"TestCRISuite"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := failedTests(strings.NewReader(tc.log))
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
