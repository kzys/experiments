// Containerd-dashboard collects the results of containerd's CI from GitHub
// and renders them as static pages about how often it fails and how long it
// takes.
//
// Usage:
//
//	containerd-dashboard collect -data DIR [-days N]
//	containerd-dashboard render -data DIR -out DIR
//
// Collect reads a GitHub token from $GITHUB_TOKEN.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "containerd-dashboard:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: containerd-dashboard collect|render [flags]")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	data := flags.String("data", "data", "directory of collected runs")
	now := time.Now().UTC()

	switch args[0] {
	case "collect":
		days := flags.Int("days", 7, "how many days of runs to look at, including today")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if *days < 1 {
			return errors.New("-days must be at least 1")
		}
		token := os.Getenv("GITHUB_TOKEN")
		if token == "" {
			return errors.New("GITHUB_TOKEN is not set")
		}
		gh := &client{
			http:    &http.Client{Timeout: 5 * time.Minute},
			baseURL: "https://api.github.com/repos/containerd/containerd",
			token:   token,
			backoff: 2 * time.Second,
		}
		return collect(ctx, gh, store{dir: *data}, now, *days)

	case "render":
		out := flags.String("out", "site", "directory to write the pages and their database to")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		runs, err := store{dir: *data}.loadAll()
		if err != nil {
			return err
		}
		merged, err := store{dir: *data}.loadMerged()
		if err != nil {
			return err
		}
		samples, err := store{dir: *data}.loadAllTestTimes()
		if err != nil {
			return err
		}
		return renderSite(ctx, *out, runs, merged, samples, now)

	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}
