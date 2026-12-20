package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

// slowTest is how long a test has to take to be stored. Most take less.
const slowTest = time.Second

// A platform is a kind of job whose tests are timed.
type platform string

const (
	linux   platform = "linux"
	vm      platform = "vm"
	windows platform = "windows"
)

// jobPlatform returns the platform of a job, or false if its tests aren't
// timed.
func jobPlatform(job string) (platform, bool) {
	switch {
	case strings.HasPrefix(job, "Linux Integration ("):
		return linux, true
	case strings.HasPrefix(job, "VM integration ("):
		return vm, true
	case strings.HasPrefix(job, "Windows Integration ("):
		return windows, true
	default:
		return "", false
	}
}

// resultsArtifact returns the name of the artifact with a job's JUnit files,
// or false if the job has none and logs the times of all tests instead.
func resultsArtifact(job string) (string, bool) {
	p, ok := jobPlatform(job)
	if !ok || p == vm {
		return "", false
	}
	_, matrix, _ := strings.Cut(strings.TrimSuffix(job, ")"), "(")
	return "TestResults " + strings.ReplaceAll(matrix, ", ", " "), true
}

// collectTestTimes stores the times of the tests of one run created on day, if
// one is suitable. It replaces a stored sample only if more jobs passed since.
func collectTestTimes(ctx context.Context, gh *client, st store, merged map[string]MergedPull, day time.Time) error {
	stored, err := st.loadTestTimes(day)
	if err != nil {
		return err
	}
	runs, err := st.load(day)
	if err != nil {
		return err
	}
	run, jobs := sampleRun(runs, merged)
	if len(jobs) == 0 || stored != nil && len(stored.Jobs) >= len(jobs) {
		return nil
	}
	artifacts, err := gh.artifacts(ctx, run.ID)
	if err != nil {
		return err
	}

	sample := TestSample{RunID: run.ID, Jobs: make([]JobTests, len(jobs))}
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(parallelRuns)
	for i, j := range jobs {
		g.Go(func() error {
			tests, err := gh.testTimes(ctx, j, artifacts)
			sample.Jobs[i] = JobTests{JobID: j.ID, Tests: tests}
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	if !slices.ContainsFunc(sample.Jobs, func(j JobTests) bool { return len(j.Tests) > 0 }) {
		return nil // GitHub no longer has the results
	}
	fmt.Fprintf(os.Stderr, "%s: test times of %d jobs\n", day.Format(time.DateOnly), len(sample.Jobs))
	return st.saveTestTimes(day, sample)
}

// sampleRun returns the run of a pull request merged to main in which the most
// timed jobs passed, with those jobs.
func sampleRun(runs []Run, merged map[string]MergedPull) (Run, []Job) {
	var (
		best     Run
		bestJobs []Job
	)
	for _, r := range runs {
		if r.Trigger != PullRequest || merged[r.Commit].Base != "main" {
			continue
		}
		latest := map[string]Job{}
		for _, j := range r.Jobs { // in the order they started
			if _, ok := jobPlatform(j.Name); ok && j.Failure == nil {
				latest[j.Name] = j
			}
		}
		if len(latest) > len(bestJobs) {
			best, bestJobs = r, nil
			for _, j := range latest {
				bestJobs = append(bestJobs, j)
			}
		}
	}
	slices.SortFunc(bestJobs, func(a, b Job) int { return cmp.Compare(a.Name, b.Name) })
	return best, bestJobs
}

type apiArtifact struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Expired   bool      `json:"expired"`
	CreatedAt time.Time `json:"created_at"`
}

func (c *client) artifacts(ctx context.Context, runID int64) ([]apiArtifact, error) {
	var all []apiArtifact
	for page := 1; ; page++ {
		var resp struct {
			Artifacts []apiArtifact `json:"artifacts"`
		}
		if err := c.getJSON(ctx, fmt.Sprintf("/actions/runs/%d/artifacts", runID), pageQuery(page), &resp); err != nil {
			return nil, err
		}
		all = append(all, resp.Artifacts...)
		if len(resp.Artifacts) < pageSize {
			return all, nil
		}
	}
}

// testTimes returns the times of a job's tests, or none if GitHub no longer
// has all of them.
func (c *client) testTimes(ctx context.Context, job Job, artifacts []apiArtifact) ([]TestTime, error) {
	var tests []TestTime
	if name, ok := resultsArtifact(job.Name); ok {
		// Other executions of the job upload artifacts of the same name.
		end := job.StartedAt.Add(time.Duration(job.Seconds) * time.Second)
		i := slices.IndexFunc(artifacts, func(a apiArtifact) bool {
			return a.Name == name && !a.CreatedAt.Before(job.StartedAt) && !a.CreatedAt.After(end)
		})
		if i < 0 || artifacts[i].Expired {
			return nil, nil
		}
		err := c.get(ctx, fmt.Sprintf("/actions/artifacts/%d/zip", artifacts[i].ID), nil, func(r io.Reader) (err error) {
			tests, err = junitTimes(r)
			return err
		})
		if gone(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
	}

	var logged []TestTime
	err := c.get(ctx, fmt.Sprintf("/actions/jobs/%d/logs", job.ID), nil, func(r io.Reader) (err error) {
		logged, err = logTimes(r)
		return err
	})
	if gone(err) {
		return nil, nil
	}
	return append(tests, logged...), err
}

// maxArtifact is the size of the largest artifact to read. Most are 1 MB.
const maxArtifact = 100 << 20

// junitTimes returns the times of the passed tests in the JUnit files of a zip file.
func junitTimes(r io.Reader) ([]TestTime, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxArtifact+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxArtifact {
		return nil, errors.New("artifact is too large")
	}
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return nil, err
	}
	var tests []TestTime
	for _, f := range z.File {
		if !strings.HasSuffix(f.Name, "-junit.xml") {
			continue
		}
		times, err := junitFileTimes(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.Name, err)
		}
		tests = append(tests, times...)
	}
	return tests, nil
}

func junitFileTimes(f *zip.File) ([]TestTime, error) {
	r, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var tests []TestTime
	dec := xml.NewDecoder(r)
	for {
		token, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return tests, nil
		}
		if err != nil {
			return nil, err
		}
		start, ok := token.(xml.StartElement)
		if !ok || start.Name.Local != "testcase" {
			continue
		}
		var test struct {
			Name    string    `xml:"name,attr"`
			Seconds string    `xml:"time,attr"`
			Failure *struct{} `xml:"failure"`
			Skipped *struct{} `xml:"skipped"`
		}
		if err := dec.DecodeElement(&test, &start); err != nil {
			return nil, err
		}
		if test.Failure == nil && test.Skipped == nil {
			tests = appendSlow(tests, test.Name, test.Seconds)
		}
	}
}

var passedRE = regexp.MustCompile(`--- PASS: ((?:Test|Fuzz|Example)\S*) \(([0-9.]+)s\)`)

// logTimes returns the times of the tests that a job's log says passed.
func logTimes(log io.Reader) ([]TestTime, error) {
	var tests []TestTime
	r := bufio.NewReader(log)
	for {
		line, err := r.ReadString('\n')
		if strings.Contains(line, "--- PASS: ") {
			if m := passedRE.FindStringSubmatch(ansiRE.ReplaceAllString(line, "")); m != nil {
				tests = appendSlow(tests, m[1], m[2])
			}
		}
		if errors.Is(err, io.EOF) {
			return tests, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// appendSlow appends a test unless it is fast, a subtest, or a wrapper around
// a Ginkgo suite.
func appendSlow(tests []TestTime, name, seconds string) []TestTime {
	s, err := strconv.ParseFloat(seconds, 64)
	if err != nil || s < slowTest.Seconds() || strings.Contains(name, "/") || slices.Contains(ginkgoWrappers, name) {
		return tests
	}
	return append(tests, TestTime{Name: cleanName(name), Seconds: s})
}
