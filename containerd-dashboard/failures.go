package main

import (
	"bufio"
	"errors"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
)

var (
	ansiRE = regexp.MustCompile(`\x1b\[[0-9;]*m`)
	// goTestRE matches the failures that go test ("--- FAIL: TestX") and
	// gotestsum ("=== FAIL: pkg TestX") print.
	goTestRE = regexp.MustCompile(`(?:--- FAIL: |=== FAIL: \S+ )((?:Test|Fuzz|Example)\S*)`)
	ginkgoRE = regexp.MustCompile(`\[(?:FAIL|TIMEDOUT|PANICKED)\]\s+(.*\S)`)

	ginkgoDurationRE = regexp.MustCompile(`^\[[0-9.]+ seconds\]`)
	ginkgoNodeRE     = regexp.MustCompile(`\[(?:It|BeforeEach|JustBeforeEach|AfterEach|JustAfterEach|DeferCleanup \(Each\))\] `)
	ginkgoLabelsRE   = regexp.MustCompile(`(?: \[[^\]]*\])+$`)
)

// ginkgoWrappers are the Go tests that run a Ginkgo suite. They fail whenever
// a spec does.
var ginkgoWrappers = []string{"TestCRISuite", "TestE2eNode"}

// Limits on what is kept of a log, since any pull request can print anything.
const (
	maxTests   = 500
	maxNameLen = 300
)

// failedTests returns the sorted names of the failed tests in a job's log, up
// to maxTests of them. If a subtest failed, its parents are left out.
func failedTests(log io.Reader) ([]string, error) {
	goTests := map[string]bool{}
	specs := map[string]bool{}
	r := bufio.NewReader(log)
	for {
		line, err := r.ReadString('\n')
		if strings.Contains(line, "FAIL") || strings.Contains(line, "TIMEDOUT") || strings.Contains(line, "PANICKED") {
			line = ansiRE.ReplaceAllString(line, "")
			if m := goTestRE.FindStringSubmatch(line); m != nil {
				goTests[cleanName(m[1])] = true
			} else if m := ginkgoRE.FindStringSubmatch(line); m != nil && !ginkgoDurationRE.MatchString(m[1]) {
				specs[cleanName(specName(m[1]))] = true
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}

	if len(specs) > 0 {
		for _, w := range ginkgoWrappers {
			delete(goTests, w)
		}
	}
	for name := range maps.Clone(goTests) {
		for i, c := range name {
			if c == '/' {
				delete(goTests, name[:i])
			}
		}
	}
	maps.Copy(specs, goTests)
	names := slices.Sorted(maps.Keys(specs))
	return names[:min(len(names), maxTests)], nil
}

// cleanName makes a name from a log safe to store as JSON.
func cleanName(s string) string {
	return strings.ToValidUTF8(s[:min(len(s), maxNameLen)], "?")
}

// specName strips what varies between reports of the same Ginkgo spec: the
// node that failed and the labels at the end.
func specName(s string) string {
	s = ginkgoNodeRE.ReplaceAllString(s, "")
	if name := ginkgoLabelsRE.ReplaceAllString(s, ""); name != "" {
		return name
	}
	return s
}

// topLevelTest returns the Go test that a subtest belongs to. Other names,
// including those of Ginkgo specs, are returned as they are.
func topLevelTest(name string) string {
	if strings.Contains(name, " ") {
		return name
	}
	top, _, _ := strings.Cut(name, "/")
	return top
}
