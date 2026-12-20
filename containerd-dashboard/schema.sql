-- Times are UTC, as YYYY-MM-DD HH:MM:SS.

CREATE TABLE runs (
  id INTEGER PRIMARY KEY,
  created_at TEXT NOT NULL,
  workflow TEXT NOT NULL,
  -- What was tested:
  --   merge_queue: an approved change on top of its branch, about to be merged
  --   merged_pr:   the commit of a pull request that was merged later
  --   scheduled:   the branch itself
  --   other_pr:    any other commit of a pull request, so failures are expected
  source TEXT NOT NULL CHECK (source IN ('merge_queue', 'merged_pr', 'scheduled', 'other_pr')),
  base TEXT, -- the branch the change is for, if known
  pull INTEGER CHECK (pull IS NULL OR source = 'merged_pr'), -- the merged pull request
  attempts INTEGER NOT NULL -- more than 1 if jobs were run again
) STRICT;

-- One row for each time a job was executed and passed or failed.
CREATE TABLE jobs (
  id INTEGER PRIMARY KEY,
  run_id INTEGER NOT NULL REFERENCES runs,
  name TEXT NOT NULL,
  started_at TEXT NOT NULL,
  seconds INTEGER NOT NULL,
  failed INTEGER NOT NULL CHECK (failed IN (0, 1)),
  step TEXT -- the first step that failed, if known, without the commit of an action
) STRICT;

CREATE INDEX jobs_by_run ON jobs (run_id);

-- The steps that took at least a minute. Jobs collected before December 18,
-- 2026 may have none.
CREATE TABLE steps (
  job_id INTEGER NOT NULL REFERENCES jobs,
  name TEXT NOT NULL, -- without the commit of an action
  seconds INTEGER NOT NULL
) STRICT;

CREATE INDEX steps_by_job ON steps (job_id);

-- How long tests took in passed jobs, in one run a day of a pull request merged to
-- main. Only has tests that took at least a second, without subtests. A test has
-- a row for each time the job ran it.
CREATE TABLE test_times (
  job_id INTEGER NOT NULL REFERENCES jobs,
  test TEXT NOT NULL,
  seconds REAL NOT NULL
) STRICT;

-- The failed tests that the logs of failed jobs name.
CREATE TABLE failed_tests (
  job_id INTEGER NOT NULL REFERENCES jobs,
  test TEXT NOT NULL, -- without the subtest
  subtest TEXT NOT NULL, -- the full name; same as test if there is no subtest
  PRIMARY KEY (job_id, subtest)
) STRICT, WITHOUT ROWID;

-- Jobs in which so many tests failed that they probably share one cause.
CREATE VIEW mass_failures AS
SELECT job_id, count(DISTINCT test) AS tests
FROM failed_tests
GROUP BY job_id HAVING tests >= 10;

-- The failed tests of all other jobs.
CREATE VIEW separate_failures AS
SELECT * FROM failed_tests
WHERE job_id NOT IN (SELECT job_id FROM mass_failures);

-- Runs that should have passed. One failed if any of its jobs did, even if the
-- job passed when it was run again.
CREATE VIEW expected_runs AS
SELECT *, EXISTS (SELECT 1 FROM jobs j WHERE j.run_id = r.id AND j.failed) AS failed
FROM runs r
WHERE source <> 'other_pr';

-- How long runs took that passed on the first attempt, from when they were
-- created to when their last job finished.
CREATE VIEW run_times AS
SELECT r.id, r.created_at, r.workflow, r.source, r.base,
  max(unixepoch(j.started_at) + j.seconds) - unixepoch(r.created_at) AS seconds,
  j.name AS last_job -- SQLite takes it from the row with the max()
FROM runs r JOIN jobs j ON j.run_id = r.id
WHERE r.attempts = 1
GROUP BY r.id HAVING sum(j.failed) = 0;
