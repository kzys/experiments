package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// A Trigger says why a workflow ran.
type Trigger string

const (
	PullRequest Trigger = "pull_request"
	MergeQueue  Trigger = "merge_queue"
	Schedule    Trigger = "schedule"
)

// A Run is a finished run of a workflow, with the jobs of all its attempts.
type Run struct {
	ID       int64   `json:"id"`
	Workflow string  `json:"workflow"`
	Trigger  Trigger `json:"trigger"`
	// Commit is the tested commit. For a pull request, it is the head.
	Commit string `json:"commit"`
	// Attempt is the latest attempt that Jobs covers.
	Attempt   int       `json:"attempt"`
	CreatedAt time.Time `json:"created_at"`
	// Base is the branch the change is for, or empty if it isn't known.
	Base string `json:"base,omitempty"`
	// Jobs is empty if the run was cancelled before any job failed.
	Jobs []Job `json:"jobs"`
}

// A Job is one execution of a job that passed or failed.
type Job struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	StartedAt time.Time `json:"started_at"`
	Seconds   int       `json:"seconds"`
	// Steps are those that took at least slowStep. It is nil if they weren't
	// collected, as in older data, and empty if there were none.
	Steps []Step `json:"steps"`
	// Failure is nil if the job passed.
	Failure *Failure `json:"failure,omitempty"`
}

// A Step is a step of a job that took a while.
type Step struct {
	Name    string `json:"name"`
	Seconds int    `json:"seconds"`
}

// A Failure says what made a job fail.
type Failure struct {
	// Step is the first step that failed, or empty if GitHub names none.
	Step string `json:"step,omitempty"`
	// Tests are the failed tests that the log names, sorted.
	Tests []string `json:"tests,omitempty"`
}

// A MergedPull is a pull request that was merged.
type MergedPull struct {
	Number int    `json:"number"`
	Base   string `json:"base"`
}

// A TestSample has the times of the slow tests in one run.
type TestSample struct {
	RunID int64      `json:"run_id"`
	Jobs  []JobTests `json:"jobs"`
}

// JobTests are the slow tests of a job that passed.
type JobTests struct {
	JobID int64 `json:"job_id"`
	// Tests has a test more than once if the job runs it more than once. It is
	// empty if GitHub doesn't have the results.
	Tests []TestTime `json:"tests"`
}

// A TestTime is how long a test took once.
type TestTime struct {
	Name    string  `json:"name"`
	Seconds float64 `json:"seconds"`
}

// A store keeps runs in a directory, in one file of JSON lines for each day
// on which runs were created. Merged pull requests are in a file of their own,
// since a run's pull request can be merged long after it. The directory
// test-times has a file with a TestSample for each day that has one.
type store struct {
	dir string
}

func (s store) path(day time.Time) string {
	return filepath.Join(s.dir, day.Format(time.DateOnly)+".jsonl")
}

// load returns the runs created on day, or none if there is no file for it.
func (s store) load(day time.Time) ([]Run, error) {
	runs, err := readRuns(s.path(day))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return runs, err
}

func (s store) loadAll() ([]Run, error) {
	paths, err := filepath.Glob(filepath.Join(s.dir, "*.jsonl"))
	if err != nil {
		return nil, err
	}
	var all []Run
	for _, path := range paths {
		runs, err := readRuns(path)
		if err != nil {
			return nil, err
		}
		all = append(all, runs...)
	}
	return all, nil
}

// save replaces the runs created on day.
func (s store) save(day time.Time, runs []Run) error {
	runs = slices.SortedFunc(slices.Values(runs), func(a, b Run) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, r := range runs {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	return s.write(s.path(day), buf.Bytes())
}

func (s store) testTimesPath(day time.Time) string {
	return filepath.Join(s.dir, "test-times", day.Format(time.DateOnly)+".json")
}

// loadTestTimes returns the sample of the runs created on day, or nil if there
// is none.
func (s store) loadTestTimes(day time.Time) (*TestSample, error) {
	sample, err := readTestTimes(s.testTimesPath(day))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &sample, nil
}

func (s store) loadAllTestTimes() ([]TestSample, error) {
	paths, err := filepath.Glob(filepath.Join(s.dir, "test-times", "*.json"))
	if err != nil {
		return nil, err
	}
	var all []TestSample
	for _, path := range paths {
		sample, err := readTestTimes(path)
		if err != nil {
			return nil, err
		}
		all = append(all, sample)
	}
	return all, nil
}

func (s store) saveTestTimes(day time.Time, sample TestSample) error {
	b, err := json.Marshal(sample)
	if err != nil {
		return err
	}
	return s.write(s.testTimesPath(day), b)
}

func readTestTimes(path string) (TestSample, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return TestSample{}, err
	}
	var sample TestSample
	if err := json.Unmarshal(b, &sample); err != nil {
		return TestSample{}, fmt.Errorf("%s: %w", path, err)
	}
	return sample, nil
}

func (s store) mergedPath() string {
	return filepath.Join(s.dir, "merged-pulls.json")
}

// loadMerged returns the merged pull requests by the commit that was merged.
func (s store) loadMerged() (map[string]MergedPull, error) {
	merged := map[string]MergedPull{}
	b, err := os.ReadFile(s.mergedPath())
	if errors.Is(err, fs.ErrNotExist) {
		return merged, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &merged); err != nil {
		return nil, fmt.Errorf("%s: %w", s.mergedPath(), err)
	}
	return merged, nil
}

// saveMerged replaces the merged pull requests.
func (s store) saveMerged(merged map[string]MergedPull) error {
	b, err := json.MarshalIndent(merged, "", " ")
	if err != nil {
		return err
	}
	return s.write(s.mergedPath(), b)
}

// write replaces a file, or leaves it alone if it fails.
func (s store) write(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func readRuns(path string) ([]Run, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var runs []Run
	dec := json.NewDecoder(f)
	for {
		var r Run
		if err := dec.Decode(&r); errors.Is(err, io.EOF) {
			return runs, nil
		} else if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		runs = append(runs, r)
	}
}
