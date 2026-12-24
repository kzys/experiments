package main

import (
	"compress/gzip"
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"time"
)

//go:embed web
var web embed.FS

// pages are the pages that show a Report, by their path.
var pages = map[string]*template.Template{
	"index.html":           parsePage("index.html"),
	"flakiness/index.html": parsePage("flakiness/index.html"),
	"slowness/index.html":  parsePage("slowness/index.html"),
}

// parsePage returns the template in web/ for a page. It panics if the template
// is invalid, so only call it for embedded ones at startup.
func parsePage(name string) *template.Template {
	return template.Must(template.New(path.Base(name)).Funcs(funcs).ParseFS(web, "web/common.html", "web/"+name))
}

var funcs = template.FuncMap{
	"percent":       percent,
	"half":          func(n int) int { return n / 2 },
	"day":           func(t time.Time) string { return t.Format("Jan 2") },
	"isoday":        func(t time.Time) string { return t.Format(time.DateOnly) },
	"minute":        func(t time.Time) string { return t.Format("2006-01-02 15:04 MST") },
	"rfc3339":       func(t time.Time) string { return t.Format(time.RFC3339) },
	"drill":         drillURL,
	"minutes":       minutes,
	"change":        change,
	"duration":      duration,
	"seconds":       seconds,
	"changeSeconds": changeSeconds,
	"boxHeight":     func() int { return boxHeight },
	"rerunsTop":     func() int { return rerunsTop },
	"boxWidth":      func() int { return boxWidth },
	"trendHeight":   func() int { return trendHeight },
	"markHeight":    func() int { return markHeight },
	"waitHeight":    func() float64 { return waitHeight },
	"minus":         func(a, b float64) float64 { return a - b },
	"above":         func(height int) int { return boxHeight - height },
	"column":        func(i int) int { return i * boxStep },
	"testTable": func(tests []TestRow, rep Report) testTable {
		return testTable{tests, rep}
	},
	"groupTable": func(tests []GroupTest, group Group, rep Report) groupTable {
		return groupTable{tests, group, rep}
	},
}

// A testTable is what the template for a table of TestRows needs.
type testTable struct {
	Tests  []TestRow
	Report Report // that has the tests
}

// A groupTable is what the template for a table of GroupTests needs.
type groupTable struct {
	Tests  []GroupTest
	Group  Group
	Report Report // that has the group
}

// drillURL links to the list of failures that match filters, given as
// alternating names and values. It is relative to the main page.
func drillURL(filters ...string) (string, error) {
	if len(filters)%2 != 0 {
		return "", errors.New("drill: odd number of arguments")
	}
	q := url.Values{}
	for i := 0; i < len(filters); i += 2 {
		q.Set(filters[i], filters[i+1])
	}
	return "failures/?" + q.Encode(), nil
}

// renderSite writes the pages, and the database that they are made from, to
// dir.
func renderSite(ctx context.Context, dir string, runs []Run, merged map[string]MergedPull, samples []TestSample, now time.Time) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "containerd-dashboard")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	dbPath := filepath.Join(tmp, "ci.db")
	if err := createDB(ctx, dbPath, runs, merged, samples); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	rep, err := queryReport(ctx, db, now)
	if err != nil {
		return err
	}

	for name, page := range pages {
		if err := writeFile(filepath.Join(dir, name), func(w io.Writer) error {
			return page.Execute(w, rep)
		}); err != nil {
			return err
		}
	}
	if err := writeFile(filepath.Join(dir, "blocking", "data.json"), func(w io.Writer) error {
		return json.NewEncoder(w).Encode(rep.Blocking)
	}); err != nil {
		return err
	}
	// GitHub Pages doesn't compress files of types it doesn't know.
	if err := writeFile(filepath.Join(dir, "ci.db.gz"), func(w io.Writer) error {
		src, err := os.Open(dbPath)
		if err != nil {
			return err
		}
		defer src.Close()
		gz := gzip.NewWriter(w)
		_, err = io.Copy(gz, src)
		return errors.Join(err, gz.Close())
	}); err != nil {
		return err
	}
	for _, name := range []string{"blocking/blocking.js", "blocking/index.html", "blocking/jobs.js", "blocking/summary.js", "failures/failures.js", "failures/index.html", "localtime.js", "sort.js", "style.css"} {
		b, err := web.ReadFile("web/" + name)
		if err != nil {
			return err
		}
		if err := writeFile(filepath.Join(dir, name), func(w io.Writer) error {
			_, err := w.Write(b)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// writeFile creates a file, and its directory if needed, with what write writes.
func writeFile(path string, write func(io.Writer) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	return errors.Join(write(f), f.Close())
}
