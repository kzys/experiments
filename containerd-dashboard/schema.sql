-- Times are UTC, as YYYY-MM-DD HH:MM:SS.

CREATE TABLE runs (
  id INTEGER PRIMARY KEY,
  created_at TEXT NOT NULL,
  base TEXT -- the branch the change is for, if known
) STRICT;

-- One row for each time a job was executed and passed or failed.
CREATE TABLE jobs (
  id INTEGER PRIMARY KEY,
  run_id INTEGER NOT NULL REFERENCES runs,
  name TEXT NOT NULL,
  started_at TEXT NOT NULL,
  seconds INTEGER NOT NULL,
  -- flaked: failed, and then passed when run again on the same commit.
  outcome TEXT NOT NULL CHECK (outcome IN ('passed', 'failed', 'flaked')),
  step TEXT -- the first step that failed, if known
) STRICT;

CREATE INDEX jobs_by_run ON jobs (run_id);

-- The failed tests that the logs of failed and flaked jobs name.
CREATE TABLE failed_tests (
  job_id INTEGER NOT NULL REFERENCES jobs,
  test TEXT NOT NULL, -- without the subtest
  subtest TEXT NOT NULL, -- the full name; same as test if there is no subtest
  PRIMARY KEY (job_id, subtest)
) STRICT, WITHOUT ROWID;
