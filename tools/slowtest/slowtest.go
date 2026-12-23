// Package slowtest parses `go test -json` output and enforces a single-test
// duration budget with an explicit allowlist.
package slowtest

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// DefaultBudget is the default single-test duration ceiling for erya's -race
// parallel test run. Override via ERYA_SLOW_TEST_BUDGET (e.g. "18s" or "0" to
// disable).
const DefaultBudget = 22 * time.Second

// AllowlistPath is the repo-relative path of the explicit slow-test allowlist.
const AllowlistPath = "scripts/slow-test-allowlist.txt"

// Timing records the observed duration of one top-level passing test.
type Timing struct {
	Package string
	Test    string
	Elapsed time.Duration
}

// Key returns the canonical allowlist key "<pkg-rel-path> <TestName>".
func (t Timing) Key() string {
	return normalizeKey(t.Package, t.Test)
}

// AllowlistEntry is one parsed line from scripts/slow-test-allowlist.txt.
type AllowlistEntry struct {
	Key    string
	Reason string
	Line   int
}

// JSONSummary holds parsed top-level passing test timings and human-readable
// failure output extracted from a `go test -json` stream.
type JSONSummary struct {
	Timings       []Timing
	FailureOutput string
}

// Report is the result of evaluating test timings against a duration budget
// and allowlist.
type Report struct {
	Budget      time.Duration
	Top         []Timing
	Violations  []Timing
	Allowlisted map[string]struct{}
}

// OK reports whether no non-allowlisted test exceeded the duration budget.
func (r Report) OK() bool {
	return len(r.Violations) == 0
}

// Error renders an actionable error message listing every offending test and
// concrete remediation guidance.
func (r Report) Error() string {
	if r.OK() {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "slow-test budget exceeded (%d test(s) > %s):\n", len(r.Violations), r.Budget)
	for _, v := range r.Violations {
		fmt.Fprintf(&b, "  %6.2fs  %s %s\n", v.Elapsed.Seconds(), v.Package, v.Test)
	}
	b.WriteString("Fix slow unit tests by:\n")
	b.WriteString("  - batching shared fixture/setup work across subtests,\n")
	b.WriteString("  - injecting shorter timeouts/polling intervals in tests,\n")
	b.WriteString("  - adding t.Parallel() where safe, or\n")
	b.WriteString("  - moving scale/stress tests to Benchmark*.\n")
	fmt.Fprintf(&b, "Only for genuinely heavy external-process/build tests, add \"<pkg-rel-path> <TestName> # reason\" to %s.", AllowlistPath)
	return b.String()
}

// FormatTop renders a compact summary of the slowest observed tests for stderr.
func (r Report) FormatTop(limit int) string {
	if limit <= 0 || len(r.Top) == 0 {
		return ""
	}
	n := min(limit, len(r.Top))
	var b strings.Builder
	if r.Budget > 0 {
		fmt.Fprintf(&b, "check-go-quality: top %d slowest tests (budget %s):\n", n, r.Budget)
	} else {
		fmt.Fprintf(&b, "check-go-quality: top %d slowest tests (budget disabled):\n", n)
	}
	for i := 0; i < n; i++ {
		t := r.Top[i]
		tag := ""
		if _, ok := r.Allowlisted[t.Key()]; ok {
			tag = " [allowlisted]"
		}
		fmt.Fprintf(&b, "  %d. %6.2fs  %s %s%s\n", i+1, t.Elapsed.Seconds(), t.Package, t.Test, tag)
	}
	return b.String()
}

// ResolveBudget parses an optional env override (e.g. "18s", "0" to disable)
// and falls back to defaultBudget when envVal is empty.
func ResolveBudget(envVal string, defaultBudget time.Duration) (time.Duration, error) {
	trimmed := strings.TrimSpace(envVal)
	if trimmed == "" {
		return defaultBudget, nil
	}
	if trimmed == "0" {
		return 0, nil
	}
	d, err := time.ParseDuration(trimmed)
	if err != nil {
		return 0, fmt.Errorf("invalid slow-test budget %q: %w", trimmed, err)
	}
	if d < 0 {
		return 0, fmt.Errorf("invalid slow-test budget %q: must be >= 0", trimmed)
	}
	return d, nil
}

// ParseAllowlist parses scripts/slow-test-allowlist.txt. Blank lines and `#`
// comment lines are ignored; optional inline `# reason` comments are preserved.
func ParseAllowlist(text string) ([]AllowlistEntry, error) {
	var entries []AllowlistEntry
	seen := make(map[string]int)
	for i, raw := range strings.Split(text, "\n") {
		lineNo := i + 1
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		keyPart, reason, _ := strings.Cut(line, "#")
		fields := strings.Fields(keyPart)
		if len(fields) != 2 {
			return nil, fmt.Errorf("%s:%d: expected \"<pkg-rel-path> <TestName>\" entry, got %q", AllowlistPath, lineNo, line)
		}
		key := normalizeKey(fields[0], fields[1])
		if firstLine, dup := seen[key]; dup {
			return nil, fmt.Errorf("%s:%d: duplicate allowlist entry %q (first declared on line %d)", AllowlistPath, lineNo, key, firstLine)
		}
		seen[key] = lineNo
		entries = append(entries, AllowlistEntry{
			Key:    key,
			Reason: strings.TrimSpace(reason),
			Line:   lineNo,
		})
	}
	return entries, nil
}

type goTestEvent struct {
	Action  string  `json:"Action"`
	Package string  `json:"Package"`
	Test    string  `json:"Test"`
	Elapsed float64 `json:"Elapsed"`
	Output  string  `json:"Output"`
}

// ParseGoTestJSON parses `go test -json` NDJSON output, collecting all
// top-level passing test durations (skipping subtests containing `/`) and
// extracting human-readable failure output for failing packages.
func ParseGoTestJSON(r io.Reader, modulePath string) (JSONSummary, error) {
	br := bufio.NewReader(r)
	var (
		timings      []Timing
		pkgOutputs   = make(map[string][]string)
		pkgOrder     []string
		seenPkg      = make(map[string]struct{})
		failedPkgs   = make(map[string]struct{})
		passedPkgs   = make(map[string]struct{})
		nonJSONLines []string
	)
	recordPkg := func(pkg string) {
		if _, ok := seenPkg[pkg]; !ok {
			seenPkg[pkg] = struct{}{}
			pkgOrder = append(pkgOrder, pkg)
		}
	}

	for {
		line, err := br.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return JSONSummary{}, fmt.Errorf("read go test -json output: %w", err)
		}
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			var ev goTestEvent
			if jsonErr := json.Unmarshal([]byte(trimmed), &ev); jsonErr != nil || ev.Action == "" {
				nonJSONLines = append(nonJSONLines, line)
			} else {
				pkg := normalizeTestPackage(ev.Package, modulePath)
				recordPkg(pkg)
				switch ev.Action {
				case "output":
					pkgOutputs[pkg] = append(pkgOutputs[pkg], ev.Output)
				case "pass":
					if ev.Test == "" {
						passedPkgs[pkg] = struct{}{}
					} else if !strings.Contains(ev.Test, "/") {
						timings = append(timings, Timing{
							Package: pkg,
							Test:    ev.Test,
							Elapsed: time.Duration(math.Round(ev.Elapsed * float64(time.Second))),
						})
					}
				case "fail", "build-fail":
					failedPkgs[pkg] = struct{}{}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}

	return JSONSummary{
		Timings:       timings,
		FailureOutput: buildFailureOutput(pkgOrder, pkgOutputs, failedPkgs, passedPkgs, nonJSONLines),
	}, nil
}

func buildFailureOutput(
	pkgOrder []string,
	pkgOutputs map[string][]string,
	failedPkgs map[string]struct{},
	passedPkgs map[string]struct{},
	nonJSONLines []string,
) string {
	var b strings.Builder
	for _, raw := range nonJSONLines {
		b.WriteString(raw)
		if !strings.HasSuffix(raw, "\n") {
			b.WriteByte('\n')
		}
	}
	targetPkgs := failedPkgs
	if len(targetPkgs) == 0 {
		targetPkgs = make(map[string]struct{})
		for _, pkg := range pkgOrder {
			if _, ok := passedPkgs[pkg]; !ok {
				targetPkgs[pkg] = struct{}{}
			}
		}
	}
	for _, pkg := range pkgOrder {
		if _, ok := targetPkgs[pkg]; !ok {
			continue
		}
		for _, out := range pkgOutputs[pkg] {
			b.WriteString(out)
		}
	}
	return b.String()
}

// Check evaluates parsed test timings against budget and allowlist. When
// budget <= 0, no violations are reported while Top is still populated.
func Check(timings []Timing, budget time.Duration, entries []AllowlistEntry) Report {
	sorted := make([]Timing, len(timings))
	copy(sorted, timings)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Elapsed != sorted[j].Elapsed {
			return sorted[i].Elapsed > sorted[j].Elapsed
		}
		if sorted[i].Package != sorted[j].Package {
			return sorted[i].Package < sorted[j].Package
		}
		return sorted[i].Test < sorted[j].Test
	})

	allowed := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		allowed[e.Key] = struct{}{}
	}

	var violations []Timing
	if budget > 0 {
		for _, t := range sorted {
			if t.Elapsed <= budget {
				break
			}
			if _, ok := allowed[t.Key()]; ok {
				continue
			}
			violations = append(violations, t)
		}
	}

	return Report{
		Budget:      budget,
		Top:         sorted,
		Violations:  violations,
		Allowlisted: allowed,
	}
}

func normalizeTestPackage(pkg, modulePath string) string {
	pkg = strings.TrimSpace(pkg)
	mod := strings.TrimSuffix(strings.TrimSpace(modulePath), "/")
	if mod == "" {
		return normalizePkg(pkg)
	}
	if pkg == mod {
		return "."
	}
	if strings.HasPrefix(pkg, mod+"/") {
		return strings.TrimPrefix(pkg, mod+"/")
	}
	return normalizePkg(pkg)
}

func normalizePkg(pkg string) string {
	p := filepath.ToSlash(strings.TrimSpace(pkg))
	p = strings.TrimPrefix(p, "./")
	if p == "" {
		return "."
	}
	return p
}

func normalizeKey(pkg, testName string) string {
	return normalizePkg(pkg) + " " + strings.TrimSpace(testName)
}
