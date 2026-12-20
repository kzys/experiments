# containerd-dashboard

Static pages about how often the CI of [containerd](https://github.com/containerd/containerd)
fails and how long it takes: https://kzys.github.io/experiments/containerd-dashboard/

For failures, these runs count, as they should have passed:

- runs of main's merge queue, which only has builds and unit tests since
  November 18, 2026
- runs of CI on the commit of a pull request that was later merged, which is
  all that release branches have
- scheduled runs: nightly and the two periodic Windows ones

Failures on other commits of pull requests are in the database, but only
`failures/` shows them. The names of failed tests come from the job's log. Jobs that time out count as
failed.

`flakiness/` has the details of these runs. The main page and `slowness/` also
show how long CI takes, for all commits of pull requests, and `blocking/` which
jobs decide that. The jobs that others wait for are listed in
[blocking.go](blocking.go), as GitHub's API doesn't tell.

## How it works

The [workflow](../.github/workflows/containerd-dashboard.yml) runs every 6 hours:

1. `collect` reads CI runs, jobs and the logs of failed jobs from GitHub's API,
   and adds them to the `containerd-dashboard-data` branch, in one file of JSON
   lines per day. GitHub deletes logs after 90 days, so this branch is the only
   copy of older results. It looks at the last 7 days, since jobs can be run
   again later.
2. `render` loads the data into a new SQLite database and makes the pages
   from it. [schema.sql](schema.sql) describes the tables.
3. The pages and the database are published to GitHub Pages. `failures/`
   queries the same database in the browser, with SQLite's official
   WebAssembly build.

The database isn't kept anywhere else, since it can always be rebuilt from the
data branch.

Steps of jobs are stored if they took at least a minute. Runs that were stored
before steps were are read again when `collect` looks at their day.

Times of tests come from one run a day, of a pull request merged to main, since
they take about 150 MB of downloads. They are read from the JUnit files in
its artifacts and from the logs of its jobs, which GitHub keeps for 90 days.
Only tests that took at least a second are stored, in `test-times/` on the
data branch.

Actions' built-in token is enough. It can read public data of other
repositories, but nothing that only containerd's maintainers can see.

To collect more days, run the workflow by hand with `days` set. A day takes
about 130 requests, and the token is limited to 5,000 an hour, so do at most 35
new days at a time. Runs already collected aren't read again unless they
lack steps, so if some fail, run it again an hour later.

The repository needs Settings > Pages > Source set to "GitHub Actions".

## Development

`make` runs what CI checks. To try it locally:

```
GITHUB_TOKEN=$(gh auth token) go run . collect -data data -days 1
go run . render -data data -out site
./fetch-sqlite.sh site/sqlite
python3 -m http.server -d site
```
