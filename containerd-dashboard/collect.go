package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
)

// parallelRuns is how many runs, or jobs of one run, to read at once.
const parallelRuns = 4

// summaryJob only reports whether other jobs failed.
const summaryJob = "Report required job statuses"

// slowStep is how long a step has to take to be stored. Most take seconds.
const slowStep = time.Minute

// A workflow is one of containerd's workflows to collect runs of.
type workflow struct {
	file     string
	name     string
	triggers []Trigger // runs with other triggers are left out
}

var workflows = []workflow{
	{"ci.yml", "CI", []Trigger{PullRequest, MergeQueue}},
	{"nightly.yml", "Nightly", []Trigger{Schedule}},
	{"windows-periodic-trigger.yml", "Windows periodic", []Trigger{Schedule}},
	{"windows-hyperv-periodic-trigger.yml", "Windows Hyper-V periodic", []Trigger{Schedule}},
}

// triggers maps GitHub's names of events.
var triggers = map[string]Trigger{
	"pull_request": PullRequest,
	"merge_group":  MergeQueue,
	"schedule":     Schedule,
}

// collect brings the stored runs of the last days up to date, newest first.
// It carries on after errors, and saves every run that it could read.
func collect(ctx context.Context, gh *client, st store, now time.Time, days int) error {
	today := now.UTC().Truncate(24 * time.Hour)
	pulls, err := gh.pullsUpdatedSince(ctx, today.AddDate(0, 0, 1-days))
	if err != nil {
		return err
	}
	merged, err := updateMerged(st, pulls)
	if err != nil {
		return err
	}
	bases := map[string]string{}
	for _, p := range slices.Backward(pulls) { // the last updated one wins
		bases[p.Head.Label] = p.Base.Ref
	}

	var errs []error
	for i := range days {
		if ctx.Err() != nil {
			break
		}
		day := today.AddDate(0, 0, -i)
		if err := errors.Join(
			collectDay(ctx, gh, st, bases, day),
			collectTestTimes(ctx, gh, st, merged, day),
		); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", day.Format(time.DateOnly), err))
		}
	}
	return errors.Join(append(errs, ctx.Err())...)
}

// updateMerged adds pulls to the stored merged pull requests, and returns them
// all by commit.
func updateMerged(st store, pulls []apiPull) (map[string]MergedPull, error) {
	merged, err := st.loadMerged()
	if err != nil {
		return nil, err
	}
	for _, p := range pulls {
		if p.MergedAt != nil {
			merged[p.Head.SHA] = MergedPull{Number: p.Number, Base: p.Base.Ref}
		}
	}
	return merged, st.saveMerged(merged)
}

func collectDay(ctx context.Context, gh *client, st store, bases map[string]string, day time.Time) error {
	runs, err := st.load(day)
	if err != nil {
		return err
	}
	known := map[int64]Run{}
	for _, r := range runs {
		known[r.ID] = r
	}

	var (
		errs []error
		mu   sync.Mutex // guards errs and known
		g    errgroup.Group
	)
	g.SetLimit(parallelRuns)
	read := 0
	for _, w := range workflows {
		latest, err := gh.completedRuns(ctx, w.file, day)
		if err != nil {
			mu.Lock()
			errs = append(errs, err)
			mu.Unlock()
			continue
		}
		for _, r := range latest {
			run := Run{
				ID:        r.ID,
				Workflow:  w.name,
				Trigger:   triggers[r.Event],
				Commit:    r.HeadSHA,
				Attempt:   r.RunAttempt,
				CreatedAt: r.CreatedAt,
				Base:      baseBranch(r, bases),
			}
			if !slices.Contains(w.triggers, run.Trigger) || !finished(r) {
				continue
			}
			mu.Lock()
			old := known[r.ID]
			// What is stored wins, since a fork can be deleted or its branch
			// reused later.
			run.Base = cmp.Or(old.Base, run.Base)
			if old.Attempt >= r.RunAttempt && !lacksSteps(old) {
				// Save it anyway, since the base may not have been known.
				run.Attempt, run.Jobs = old.Attempt, old.Jobs
				known[r.ID] = run
				mu.Unlock()
				continue
			}
			mu.Unlock()
			read++
			g.Go(func() error {
				jobs, err := collectJobs(ctx, gh, r.ID, old.Jobs)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					errs = append(errs, err)
					return nil
				}
				if r.Conclusion != "cancelled" || slices.ContainsFunc(jobs, func(j Job) bool { return j.Failure != nil }) {
					run.Jobs = jobs
				}
				known[r.ID] = run
				return nil
			})
		}
	}
	_ = g.Wait()
	fmt.Fprintf(os.Stderr, "%s: %d runs, %d read, %d errors\n", day.Format(time.DateOnly), len(known), read, len(errs))
	if len(known) > 0 {
		errs = append(errs, st.save(day, slices.Collect(maps.Values(known))))
	}
	return errors.Join(errs...)
}

// finished reports whether a completed run can say something about the code.
// A cancelled one does only if a job failed or timed out before that.
func finished(r apiRun) bool {
	switch r.Conclusion {
	case "success", "failure":
		return true
	case "cancelled":
		// GitHub also calls a run cancelled if a job timed out. Runs for pull
		// requests are mostly cancelled because of a newer commit.
		return triggers[r.Event] != PullRequest
	default:
		return false
	}
}

// lacksSteps reports whether a run was stored before steps were.
func lacksSteps(r Run) bool {
	return slices.ContainsFunc(r.Jobs, func(j Job) bool { return j.Steps == nil })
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
			jobs[i].Failure = known[k].Failure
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
			Steps:     []Step{},
		}
		for _, s := range j.Steps {
			if s.StartedAt.IsZero() || s.CompletedAt.IsZero() {
				continue
			}
			if d := s.CompletedAt.Sub(s.StartedAt); d >= slowStep {
				job.Steps = append(job.Steps, Step{Name: s.Name, Seconds: int(d.Seconds())})
			}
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
