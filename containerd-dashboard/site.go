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
	"path/filepath"
	"time"
)

//go:embed web
var web embed.FS

var indexPage = template.Must(template.New("index.html").Funcs(template.FuncMap{
	"percent":       percent,
	"half":          func(n int) int { return n / 2 },
	"day":           func(t time.Time) string { return t.Format("Jan 2") },
	"isoday":        func(t time.Time) string { return t.Format(time.DateOnly) },
	"minute":        func(t time.Time) string { return t.Format("2006-01-02 15:04 MST") },
	"drill":         drillURL,
	"minutes":       minutes,
	"change":        change,
	"duration":      duration,
	"seconds":       seconds,
	"changeSeconds": changeSeconds,
	"boxHeight":     func() int { return boxHeight },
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
}).ParseFS(web, "web/index.html"))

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
// alternating names and values.
func drillURL(filters ...string) (string, error) {
	if len(filters)%2 != 0 {
		return "", errors.New("drill: odd number of arguments")
	}
	q := url.Values{}
	for i := 0; i < len(filters); i += 2 {
		q.Set(filters[i], filters[i+1])
	}
	return "failures.html?" + q.Encode(), nil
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
	path := filepath.Join(tmp, "ci.db")
	if err := createDB(ctx, path, runs, merged, samples); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer db.Close()
	rep, err := queryReport(ctx, db, now)
	if err != nil {
		return err
	}

	if err := writeFile(filepath.Join(dir, "index.html"), func(w io.Writer) error {
		return indexPage.Execute(w, rep)
	}); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, "blocking"), 0o755); err != nil {
		return err
	}
	if err := writeFile(filepath.Join(dir, "blocking", "data.json"), func(w io.Writer) error {
		return json.NewEncoder(w).Encode(rep.Blocking)
	}); err != nil {
		return err
	}
	// GitHub Pages doesn't compress files of types it doesn't know.
	if err := writeFile(filepath.Join(dir, "ci.db.gz"), func(w io.Writer) error {
		src, err := os.Open(path)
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
	for _, name := range []string{"blocking/blocking.js", "blocking/index.html", "failures.html", "failures.js", "sort.js", "style.css"} {
		b, err := web.ReadFile("web/" + name)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func writeFile(path string, write func(io.Writer) error) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	return errors.Join(write(f), f.Close())
}
