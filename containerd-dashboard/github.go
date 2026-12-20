package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	pageSize = 100
	// GitHub gives up on a request after 10 seconds, which larger pages of
	// jobs can take.
	jobsPageSize = 30
)

// A client reads one repository through GitHub's REST API.
type client struct {
	http    *http.Client
	baseURL string // of the repository, without a trailing slash
	token   string
	backoff time.Duration // before the first retry; doubles for each one after
}

type apiRun struct {
	ID             int64     `json:"id"`
	Event          string    `json:"event"`
	Conclusion     string    `json:"conclusion"`
	RunAttempt     int       `json:"run_attempt"`
	CreatedAt      time.Time `json:"created_at"`
	HeadBranch     string    `json:"head_branch"`
	HeadSHA        string    `json:"head_sha"`
	HeadRepository *struct {
		Owner struct {
			Login string `json:"login"`
		} `json:"owner"`
	} `json:"head_repository"` // nil if the fork was deleted
}

type apiJob struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Conclusion  string    `json:"conclusion"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
	Steps       []struct {
		Name        string    `json:"name"`
		Conclusion  string    `json:"conclusion"`
		StartedAt   time.Time `json:"started_at"`   // zero if it never started
		CompletedAt time.Time `json:"completed_at"` // zero if it never completed
	} `json:"steps"`
}

type apiPull struct {
	Number    int        `json:"number"`
	UpdatedAt time.Time  `json:"updated_at"`
	MergedAt  *time.Time `json:"merged_at"` // nil if not merged
	Head      struct {
		Label string `json:"label"` // owner:branch
		SHA   string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

// A statusError is a response other than 200 OK.
type statusError struct {
	url  string
	code int
	body string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("GET %s: %d: %s", e.url, e.code, e.body)
}

// get passes the body of a successful response to read. It starts over after
// server and network errors, which GitHub returns now and then for large runs,
// so read can be called more than once.
func (c *client) get(ctx context.Context, path string, query url.Values, read func(io.Reader) error) error {
	wait := c.backoff
	for retries := 4; ; retries-- {
		err := c.getOnce(ctx, path, query, read)
		var status *statusError
		if err == nil || retries == 0 || errors.As(err, &status) && status.code < 500 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait *= 2
	}
}

func (c *client) getOnce(ctx context.Context, path string, query url.Values, read func(io.Reader) error) error {
	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return &statusError{url: u, code: resp.StatusCode, body: string(body)}
	}
	if err := read(resp.Body); err != nil {
		return fmt.Errorf("GET %s: %w", u, err)
	}
	return nil
}

func (c *client) getJSON(ctx context.Context, path string, query url.Values, v any) error {
	return c.get(ctx, path, query, func(r io.Reader) error {
		return json.NewDecoder(r).Decode(v)
	})
}

// completedRuns returns the completed runs of a workflow that were created on
// day.
func (c *client) completedRuns(ctx context.Context, file string, day time.Time) ([]apiRun, error) {
	var all []apiRun
	for page := 1; ; page++ {
		var resp struct {
			Runs []apiRun `json:"workflow_runs"`
		}
		err := c.getJSON(ctx, "/actions/workflows/"+file+"/runs", url.Values{
			"created":  {day.Format(time.DateOnly)},
			"status":   {"completed"},
			"per_page": {strconv.Itoa(pageSize)},
			"page":     {strconv.Itoa(page)},
		}, &resp)
		if err != nil {
			return nil, err
		}
		all = append(all, resp.Runs...)
		if len(resp.Runs) < pageSize {
			return all, nil
		}
	}
}

// jobs returns the jobs of every attempt of a run. An attempt that re-runs
// only some jobs has copies of the others, which differ in nothing but the
// ID.
func (c *client) jobs(ctx context.Context, runID int64) ([]apiJob, error) {
	var all []apiJob
	for page := 1; ; page++ {
		var resp struct {
			Jobs []apiJob `json:"jobs"`
		}
		err := c.getJSON(ctx, fmt.Sprintf("/actions/runs/%d/jobs", runID), url.Values{
			"filter":   {"all"},
			"per_page": {strconv.Itoa(jobsPageSize)},
			"page":     {strconv.Itoa(page)},
		}, &resp)
		if err != nil {
			return nil, err
		}
		all = append(all, resp.Jobs...)
		if len(resp.Jobs) < jobsPageSize {
			return all, nil
		}
	}
}

// failedTests returns the failed tests that a job's log names. It returns
// none if GitHub no longer has the log.
func (c *client) failedTests(ctx context.Context, jobID int64) ([]string, error) {
	var tests []string
	err := c.get(ctx, fmt.Sprintf("/actions/jobs/%d/logs", jobID), nil, func(r io.Reader) (err error) {
		tests, err = failedTests(r)
		return err
	})
	if gone(err) {
		return nil, nil
	}
	return tests, err
}

// gone reports whether GitHub doesn't have something, or no longer does.
func gone(err error) bool {
	var status *statusError
	return errors.As(err, &status) && (status.code == http.StatusNotFound || status.code == http.StatusGone)
}

// pageQuery asks for a page of pageSize items, counted from 1.
func pageQuery(page int) url.Values {
	return url.Values{"per_page": {strconv.Itoa(pageSize)}, "page": {strconv.Itoa(page)}}
}

// timedOut reports whether a cancelled job was cancelled because it ran for
// too long. Only the job's annotations tell.
func (c *client) timedOut(ctx context.Context, jobID int64) (bool, error) {
	var annotations []struct {
		Message string `json:"message"`
	}
	if err := c.getJSON(ctx, fmt.Sprintf("/check-runs/%d/annotations", jobID), nil, &annotations); err != nil {
		return false, err
	}
	for _, a := range annotations {
		if strings.Contains(a.Message, "exceeded the maximum execution time") {
			return true, nil
		}
	}
	return false, nil
}

// pullsUpdatedSince returns the pull requests updated since a time, the most
// recently updated first.
func (c *client) pullsUpdatedSince(ctx context.Context, since time.Time) ([]apiPull, error) {
	var all []apiPull
	for page := 1; ; page++ {
		var pulls []apiPull
		err := c.getJSON(ctx, "/pulls", url.Values{
			"state":     {"all"},
			"sort":      {"updated"},
			"direction": {"desc"},
			"per_page":  {strconv.Itoa(pageSize)},
			"page":      {strconv.Itoa(page)},
		}, &pulls)
		if err != nil {
			return nil, err
		}
		for _, p := range pulls {
			if p.UpdatedAt.Before(since) {
				return all, nil
			}
			all = append(all, p)
		}
		if len(pulls) < pageSize {
			return all, nil
		}
	}
}
