package main

import (
	"cmp"
	"context"
	"database/sql"
	"maps"
	"slices"
	"strings"
	"time"
)

// Blocking says which jobs decided when runs of CI ended. Its JSON is the data
// of the page about that. All times are in seconds.
type Blocking struct {
	GeneratedAt time.Time `json:"generatedAt"`
	// Since is when the runs of PullRequests and MergeQueue start.
	Since        time.Time    `json:"since"`
	PullRequests BlockingRuns `json:"pullRequests"`
	MergeQueue   BlockingRuns `json:"mergeQueue"`
	// MacOS has the days since Report.DaysSince, the latest last.
	MacOS []MachineDay `json:"macOS"`
	// LongWait is what MachineDay.Long counts from.
	LongWait int `json:"longWait"`
}

// BlockingRuns are runs that passed on the first attempt.
type BlockingRuns struct {
	Runs []BlockingRun `json:"runs"` // the latest last
	Jobs []BlockingJob `json:"jobs"` // in the order in which they usually start
	// ChecksEnd is the median of when the early checks ended.
	ChecksEnd int `json:"checksEnd"`
}

// A BlockingRun says what a run waited for.
type BlockingRun struct {
	ID      int64  `json:"id"`
	Created string `json:"created"`
	Pull    int    `json:"pull,omitempty"` // the merged pull request, if any
	Seconds int    `json:"seconds"`
	// Path has the jobs that decided when the run ended: the last early check,
	// if the last job had to wait for it, and the last job.
	Path []PathJob `json:"path"`
}

// A PathJob is a job on the path of a BlockingRun. It could start as soon as
// the one before it ended.
type PathJob struct {
	Name    string `json:"name"`
	Waited  int    `json:"waited"` // for a machine
	Seconds int    `json:"seconds"`
}

// A BlockingJob is a job in all of its variants. It is left out if few runs
// have it.
type BlockingJob struct {
	Name string `json:"name"`
	// AfterChecks is whether it starts after the early checks, not at once.
	AfterChecks bool `json:"afterChecks"`
	// Times has the variant that ended last in each run that has the job.
	Times  []BlockingTime `json:"times"`
	Best   int            `json:"best"` // like Median and Worst, with the wait
	Median int            `json:"median"`
	Worst  int            `json:"worst"`
	// Blocked is in how many of the runs in Times the job was on the path.
	Blocked int `json:"blocked"`
}

// A BlockingTime says how long a job took in a run.
type BlockingTime struct {
	Run     int    `json:"run"` // the index in BlockingRuns.Runs
	Name    string `json:"name"`
	Waited  int    `json:"waited"` // for a machine
	Seconds int    `json:"seconds"`
	Blocked bool   `json:"blocked"`
}

// A MachineDay says how long jobs waited for a machine on a day. All but Date
// are 0 if there were none.
type MachineDay struct {
	Date    string `json:"date"`
	Jobs    int    `json:"jobs"`
	Median  int    `json:"median"`
	P90     int    `json:"p90"`
	Longest int    `json:"longest"`
	Long    int    `json:"long"` // the jobs that waited more than longWait
}

// longWait is how long a wait for a machine has to be to count as long.
const longWait = 10 * time.Minute

// A timedJob is a job with its times in seconds since its run was created.
type timedJob struct {
	name           string
	started, ended int
}

// earlyCheck reports whether most jobs need the job, as in "needs" in
// containerd's .github/workflows/ci.yml.
func (j timedJob) earlyCheck() bool {
	return slices.Contains([]string{"Linters", "Project Checks", "Protobuf", "Manpages"}, baseName(j.name))
}

// afterChecks reports whether the job needs the early checks.
func (j timedJob) afterChecks() bool {
	return !j.earlyCheck() && !strings.HasPrefix(j.name, "E2E") && j.name != "Dependencies"
}

func (j timedJob) macOS() bool { return strings.Contains(strings.ToLower(j.name), "macos") }

// group names the job without its variant. Jobs on macOS are apart, as they
// wait longer for machines.
func (j timedJob) group() string {
	name := baseName(j.name)
	switch {
	case strings.HasPrefix(name, "E2E"):
		return "Kubernetes Node E2E"
	case name == "MacOS unit tests":
		return "Unit tests (macOS)"
	case j.macOS():
		return name + " (macOS)"
	}
	return name
}

// baseName returns the name of a job without the values of its matrix, which
// are in parentheses at its end.
func baseName(job string) string {
	if i := strings.LastIndex(job, " ("); i > 0 && strings.HasSuffix(job, ")") {
		return job[:i]
	}
	return job
}

// A timedRun has at least one job.
type timedRun struct {
	id      int64
	created string
	queue   bool
	pull    int
	passed  bool
	jobs    []timedJob
}

// lastJob returns the job that ended last.
func lastJob(jobs []timedJob) timedJob {
	return slices.MaxFunc(jobs, func(a, b timedJob) int { return cmp.Compare(a.ended, b.ended) })
}

// checks returns the early checks of the run.
func (r timedRun) checks() []timedJob {
	return slices.DeleteFunc(slices.Clone(r.jobs), func(j timedJob) bool { return !j.earlyCheck() })
}

// checksEnd returns when the last early check ended, or 0 if there are none.
func (r timedRun) checksEnd() int {
	checks := r.checks()
	if len(checks) == 0 {
		return 0
	}
	return lastJob(checks).ended
}

// waited returns how long the job waited for a machine once it could start.
func (r timedRun) waited(j timedJob) int {
	if j.afterChecks() {
		return max(j.started-r.checksEnd(), 0)
	}
	return max(j.started, 0)
}

// path returns the jobs that decided when the run ended, in order.
func (r timedRun) path() []timedJob {
	last := lastJob(r.jobs)
	if checks := r.checks(); last.afterChecks() && len(checks) > 0 {
		return []timedJob{lastJob(checks), last}
	}
	return []timedJob{last}
}

// queryBlocking returns what blocked the runs of the report, which ends at end.
func queryBlocking(ctx context.Context, db *sql.DB, rep Report, end time.Time) (Blocking, error) {
	runs, err := queryTimedRuns(ctx, db, rep.DaysSince)
	if err != nil {
		return Blocking{}, err
	}
	since := sqlTime(rep.Since)
	var pulls, queue []timedRun
	for _, r := range runs {
		switch {
		case !r.passed || r.created < since:
		case r.queue:
			queue = append(queue, r)
		default:
			pulls = append(pulls, r)
		}
	}
	return Blocking{
		GeneratedAt: rep.GeneratedAt, Since: rep.Since,
		PullRequests: newBlockingRuns(pulls), MergeQueue: newBlockingRuns(queue),
		MacOS: macOSDays(runs, rep.DaysSince, end), LongWait: int(longWait.Seconds()),
	}, nil
}

// queryTimedRuns returns the runs of CI since a time that weren't run again,
// the latest last.
func queryTimedRuns(ctx context.Context, db *sql.DB, since time.Time) ([]timedRun, error) {
	type row struct {
		run    timedRun // without jobs
		job    timedJob
		failed bool
	}
	rows, err := query(ctx, db, func(scan scanFunc) (r row, err error) {
		err = scan(&r.run.id, &r.run.created, &r.run.queue, &r.run.pull, &r.job.name, &r.job.started, &r.job.ended, &r.failed)
		return r, err
	}, `
		SELECT r.id, r.created_at, r.source = 'merge_queue', coalesce(r.pull, 0), j.name,
		  unixepoch(j.started_at) - unixepoch(r.created_at),
		  unixepoch(j.started_at) - unixepoch(r.created_at) + j.seconds, j.failed
		FROM runs r JOIN jobs j ON j.run_id = r.id
		WHERE r.workflow = 'CI' AND r.source <> 'scheduled' AND r.attempts = 1 AND r.created_at >= ?
		ORDER BY r.created_at, r.id, j.id`, sqlTime(since))
	if err != nil {
		return nil, err
	}
	var runs []timedRun
	for _, r := range rows {
		if len(runs) == 0 || runs[len(runs)-1].id != r.run.id {
			r.run.passed = true
			runs = append(runs, r.run)
		}
		run := &runs[len(runs)-1]
		run.jobs = append(run.jobs, r.job)
		run.passed = run.passed && !r.failed
	}
	return runs, nil
}

// newBlockingRuns summarizes runs that passed.
func newBlockingRuns(runs []timedRun) BlockingRuns {
	b := BlockingRuns{Runs: []BlockingRun{}, Jobs: []BlockingJob{}}
	if len(runs) == 0 {
		return b
	}
	var checksEnd []int
	groups := map[string]*BlockingJob{}
	for i, r := range runs {
		checksEnd = append(checksEnd, r.checksEnd())
		run := BlockingRun{ID: r.id, Created: r.created, Pull: r.pull, Seconds: lastJob(r.jobs).ended}
		path := r.path()
		for _, j := range path {
			run.Path = append(run.Path, PathJob{j.name, r.waited(j), j.ended - j.started})
		}
		b.Runs = append(b.Runs, run)

		byGroup := map[string][]timedJob{}
		for _, j := range r.jobs {
			byGroup[j.group()] = append(byGroup[j.group()], j)
		}
		for name, jobs := range byGroup {
			j := lastJob(jobs)
			g := groups[name]
			if g == nil {
				g = &BlockingJob{Name: name, AfterChecks: j.afterChecks()}
				groups[name] = g
			}
			blocked := slices.Contains(path, j)
			if blocked {
				g.Blocked++
			}
			g.Times = append(g.Times, BlockingTime{i, j.name, r.waited(j), j.ended - j.started, blocked})
		}
	}
	slices.Sort(checksEnd)
	b.ChecksEnd = int(percentile(checksEnd, 50).Seconds())

	for _, name := range slices.Sorted(maps.Keys(groups)) {
		g := groups[name]
		if 4*len(g.Times) < len(runs) {
			continue
		}
		var took []int
		for _, t := range g.Times {
			took = append(took, t.Waited+t.Seconds)
		}
		g.Median = int(summarize(took).Median.Seconds()) // sorts took
		g.Best, g.Worst = took[0], took[len(took)-1]
		b.Jobs = append(b.Jobs, *g)
	}
	slices.SortStableFunc(b.Jobs, func(x, y BlockingJob) int {
		if x.AfterChecks != y.AfterChecks {
			if y.AfterChecks {
				return -1
			}
			return 1
		}
		return cmp.Compare(y.Median, x.Median)
	})
	return b
}

// macOSDays returns how long jobs waited for macOS machines on each day from
// since until end. The runs may have failed.
func macOSDays(runs []timedRun, since, end time.Time) []MachineDay {
	waits := map[string][]int{}
	for _, r := range runs {
		for _, j := range r.jobs {
			if j.macOS() {
				date := r.created[:len(time.DateOnly)]
				waits[date] = append(waits[date], r.waited(j))
			}
		}
	}
	var days []MachineDay
	for d := since; d.Before(end); d = d.AddDate(0, 0, 1) {
		day := MachineDay{Date: d.Format(time.DateOnly)}
		if w := waits[day.Date]; len(w) > 0 {
			times := summarize(w) // sorts w
			day.Jobs, day.Longest = len(w), w[len(w)-1]
			day.Median, day.P90 = int(times.Median.Seconds()), int(times.P90.Seconds())
			for _, s := range w {
				if s > int(longWait.Seconds()) {
					day.Long++
				}
			}
		}
		days = append(days, day)
	}
	return days
}
