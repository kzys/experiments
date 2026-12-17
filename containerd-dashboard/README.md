# containerd-dashboard

Static pages about flaky tests in [containerd](https://github.com/containerd/containerd)'s
CI: https://kzys.github.io/experiments/containerd-dashboard/

A job counts as flaked if it failed and then passed when it was run again on
the same commit. The names of failed tests come from the job's log. Jobs that time out count as
failed.

## How it works

The [workflow](../.github/workflows/containerd-dashboard.yml) runs daily:

1. `collect` reads CI runs, jobs and the logs of failed jobs from GitHub's API,
   and adds them to the `containerd-dashboard-data` branch, in one file of JSON
   lines per day. GitHub deletes logs after 90 days, so this branch is the only
   copy of older results. It looks at the last 7 days, since jobs can be run
   again later.
2. `render` loads the data into a new SQLite database and makes the summary
   page from it. [schema.sql](schema.sql) describes the tables.
3. The page and the database are published to GitHub Pages. `failures.html`
   queries the same database in the browser, with SQLite's official
   WebAssembly build.

The database isn't kept anywhere else, since it can always be rebuilt from the
data branch.

Actions' built-in token is enough. It can read public data of other
repositories, but nothing that only containerd's maintainers can see.

To collect more days, run the workflow by hand with `days` set. A day takes
about 90 requests, and the token is limited to 5,000 an hour, so do at most 45
days at a time. Runs already collected aren't read again, so if some fail, run
it again an hour later.

The repository needs Settings > Pages > Source set to "GitHub Actions".

## Development

`make` runs what CI checks. To try it locally:

```
GITHUB_TOKEN=$(gh auth token) go run . collect -data data -days 1
go run . render -data data -out site
./fetch-sqlite.sh site/sqlite
python3 -m http.server -d site
```
