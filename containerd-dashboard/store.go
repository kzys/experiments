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

// A Run is a finished run of containerd's CI workflow, with the jobs of all
// its attempts.
type Run struct {
	ID int64 `json:"id"`
	// Attempt is the latest attempt that Jobs covers.
	Attempt   int       `json:"attempt"`
	CreatedAt time.Time `json:"created_at"`
	// Base is the branch the change is for, or empty if it isn't known.
	Base string `json:"base,omitempty"`
	Jobs []Job  `json:"jobs"`
}

// A Job is one execution of a job that passed or failed.
type Job struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	StartedAt time.Time `json:"started_at"`
	Seconds   int       `json:"seconds"`
	// Failure is nil if the job passed.
	Failure *Failure `json:"failure,omitempty"`
}

// A Failure says what made a job fail.
type Failure struct {
	// Step is the first step that failed, or empty if GitHub names none.
	Step string `json:"step,omitempty"`
	// Tests are the failed tests that the log names, sorted.
	Tests []string `json:"tests,omitempty"`
}

// A store keeps runs in a directory, in one file of JSON lines for each day
// on which runs were created.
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
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	tmp := s.path(day) + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path(day))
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
