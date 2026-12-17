package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"time"

	"golang.org/x/sync/errgroup"
)

// parallelRuns is how many runs to read at once.
const parallelRuns = 4

// summaryJob only reports whether other jobs failed.
const summaryJob = "Report required job statuses"

// collect brings the stored runs of the last days up to date, newest first.
// It carries on after errors, and saves every run that it could read.
func collect(ctx context.Context, gh *client, st store, now time.Time, days int) error {
	today := now.UTC().Truncate(24 * time.Hour)
	bases, err := gh.pullBases(ctx, today.AddDate(0, 0, 1-days))
	if err != nil {
		return err
	}
	var errs []error
	for i := range days {
		if ctx.Err() != nil {
			break
		}
		day := today.AddDate(0, 0, -i)
		if err := collectDay(ctx, gh, st, bases, day); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", day.Format(time.DateOnly), err))
		}
	}
	return errors.Join(append(errs, ctx.Err())...)
}

func collectDay(ctx context.Context, gh *client, st store, bases map[string]string, day time.Time) error {
	runs, err := st.load(day)
	if err != nil {
		return err
	}
	latest, err := gh.completedRuns(ctx, day)
	if err != nil {
		return err
	}
	known := map[int64]Run{}
	for _, r := range runs {
		known[r.ID] = r
	}
	latest = slices.DeleteFunc(latest, func(r apiRun) bool {
		// Cancelled runs say little about the jobs they didn't finish.
		finished := r.Conclusion == "success" || r.Conclusion == "failure"
		return !finished || known[r.ID].Attempt >= r.RunAttempt
	})

	updated := make([]Run, len(latest))
	errs := make([]error, len(latest))
	var g errgroup.Group
	g.SetLimit(parallelRuns)
	for i, r := range latest {
		g.Go(func() error {
			jobs, err := collectJobs(ctx, gh, r.ID, known[r.ID].Jobs)
			updated[i] = Run{ID: r.ID, Attempt: r.RunAttempt, CreatedAt: r.CreatedAt, Base: baseBranch(r, bases), Jobs: jobs}
			errs[i] = err
			return nil
		})
	}
	_ = g.Wait()
	saved := 0
	for i, r := range updated {
		if errs[i] == nil {
			known[r.ID] = r
			saved++
		}
	}
	fmt.Fprintf(os.Stderr, "%s: %d runs, %d updated\n", day.Format(time.DateOnly), len(known), saved)
	if saved > 0 {
		errs = append(errs, st.save(day, slices.Collect(maps.Values(known))))
	}
	return errors.Join(errs...)
}

// collectJobs returns the jobs of a run that passed or failed. It reads the
// logs of failed jobs, except for the known ones.
func collectJobs(ctx context.Context, gh *client, runID int64, known []Job) ([]Job, error) {
	latest, err := gh.jobs(ctx, runID)
	if err != nil {
		return nil, err
	}
	for i, j := range latest {
		// GitHub reports a job that timed out as cancelled.
		if j.Conclusion != "cancelled" || len(j.Steps) == 0 {
			continue
		}
		timedOut, err := gh.timedOut(ctx, j.ID)
		if err != nil {
			return nil, err
		}
		if timedOut {
			latest[i].Conclusion = "timed_out"
		}
	}
	jobs := finishedJobs(latest)
	for i, j := range jobs {
		if j.Failure == nil {
			continue
		}
		if k := slices.IndexFunc(known, func(old Job) bool { return old.ID == j.ID }); k >= 0 {
			jobs[i] = known[k]
			continue
		}
		if j.Failure.Tests, err = gh.failedTests(ctx, j.ID); err != nil {
			return nil, err
		}
	}
	return jobs, nil
}

// finishedJobs converts the jobs that passed or failed, in the order they
// started, and drops the copies that later attempts have of them.
func finishedJobs(latest []apiJob) []Job {
	type execution struct {
		name    string
		started time.Time
	}
	latest = slices.SortedFunc(slices.Values(latest), func(a, b apiJob) int {
		if c := a.StartedAt.Compare(b.StartedAt); c != 0 {
			return c
		}
		return int(a.ID - b.ID)
	})
	seen := map[execution]bool{}
	var jobs []Job
	for _, j := range latest {
		e := execution{j.Name, j.StartedAt}
		if j.Name == summaryJob || seen[e] {
			continue
		}
		job := Job{
			ID:        j.ID,
			Name:      j.Name,
			StartedAt: j.StartedAt,
			Seconds:   int(j.CompletedAt.Sub(j.StartedAt).Seconds()),
		}
		switch j.Conclusion {
		case "success":
		case "failure", "timed_out":
			job.Failure = &Failure{}
			for _, s := range j.Steps {
				if s.Conclusion == "failure" || s.Conclusion == "cancelled" {
					job.Failure.Step = s.Name
					break
				}
			}
		default:
			continue
		}
		seen[e] = true
		jobs = append(jobs, job)
	}
	return jobs
}

var mergeQueueRE = regexp.MustCompile(`^gh-readonly-queue/(.+)/pr-\d+-[0-9a-f]+$`)

// baseBranch returns the branch a run's change is for, or "" if it isn't
// known. Runs for pull requests from forks don't say, so it looks them up in
// bases, which is keyed by owner:branch.
func baseBranch(r apiRun, bases map[string]string) string {
	switch r.Event {
	case "pull_request":
		if r.HeadRepository == nil {
			return ""
		}
		return bases[r.HeadRepository.Owner.Login+":"+r.HeadBranch]
	case "merge_group":
		if m := mergeQueueRE.FindStringSubmatch(r.HeadBranch); m != nil {
			return m[1]
		}
		return ""
	default:
		return r.HeadBranch
	}
}
