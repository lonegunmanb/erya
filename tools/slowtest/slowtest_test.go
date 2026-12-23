package slowtest

import (
	"strings"
	"testing"
	"time"
)

func TestResolveBudget(t *testing.T) {
	t.Parallel()

	got, err := ResolveBudget("", DefaultBudget)
	if err != nil || got != DefaultBudget {
		t.Fatalf("empty env: got (%v, %v), want (%v, nil)", got, err, DefaultBudget)
	}

	got, err = ResolveBudget("0", DefaultBudget)
	if err != nil || got != 0 {
		t.Fatalf("zero env: got (%v, %v), want (0, nil)", got, err)
	}

	got, err = ResolveBudget("20s", DefaultBudget)
	if err != nil || got != 20*time.Second {
		t.Fatalf("custom env: got (%v, %v), want (20s, nil)", got, err)
	}

	if _, err := ResolveBudget("-1s", DefaultBudget); err == nil {
		t.Fatal("negative duration should fail")
	}
	if _, err := ResolveBudget("bad", DefaultBudget); err == nil {
		t.Fatal("invalid duration should fail")
	}
}

func TestParseAllowlist(t *testing.T) {
	t.Parallel()

	raw := `
# Header comment
./internal/domain TestHeavy # scans beyond cap
tools/specgen TestBuild
`
	entries, err := ParseAllowlist(raw)
	if err != nil {
		t.Fatalf("ParseAllowlist unexpected error: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}
	if entries[0].Key != "internal/domain TestHeavy" || entries[0].Reason != "scans beyond cap" {
		t.Fatalf("unexpected first entry: %+v", entries[0])
	}
	if entries[1].Key != "tools/specgen TestBuild" || entries[1].Reason != "" {
		t.Fatalf("unexpected second entry: %+v", entries[1])
	}

	if _, err := ParseAllowlist("onlyonefield\n"); err == nil {
		t.Fatal("malformed line should fail")
	}
	if _, err := ParseAllowlist("a/b TestX\na/b TestX\n"); err == nil {
		t.Fatal("duplicate entry should fail")
	}
}

func TestParseGoTestJSONSkipsSubtestsAndExtractsFailures(t *testing.T) {
	t.Parallel()

	stream := strings.Join([]string{
		`{"Action":"run","Package":"github.com/lonegunmanb/erya/internal/foo","Test":"TestFast"}`,
		`{"Action":"pass","Package":"github.com/lonegunmanb/erya/internal/foo","Test":"TestFast/sub1","Elapsed":99.5}`,
		`{"Action":"pass","Package":"github.com/lonegunmanb/erya/internal/foo","Test":"TestFast","Elapsed":1.25}`,
		`{"Action":"pass","Package":"github.com/lonegunmanb/erya/internal/foo","Elapsed":1.3}`,
		`{"Action":"output","Package":"github.com/lonegunmanb/erya/internal/bar","Test":"TestBroken","Output":"--- FAIL: TestBroken (0.01s)\n"}`,
		`{"Action":"fail","Package":"github.com/lonegunmanb/erya/internal/bar","Test":"TestBroken","Elapsed":0.01}`,
		`{"Action":"fail","Package":"github.com/lonegunmanb/erya/internal/bar","Elapsed":0.02}`,
		`{"Action":"pass","Package":"github.com/lonegunmanb/erya","Test":"TestRoot","Elapsed":2.5}`,
		`raw compiler error line`,
	}, "\n")

	summary, err := ParseGoTestJSON(strings.NewReader(stream), "github.com/lonegunmanb/erya")
	if err != nil {
		t.Fatalf("ParseGoTestJSON error: %v", err)
	}
	if len(summary.Timings) != 2 {
		t.Fatalf("got %d timings, want 2: %+v", len(summary.Timings), summary.Timings)
	}
	if summary.Timings[0].Package != "internal/foo" || summary.Timings[0].Test != "TestFast" || summary.Timings[0].Elapsed != 1250*time.Millisecond {
		t.Fatalf("unexpected timing[0]: %+v", summary.Timings[0])
	}
	if summary.Timings[1].Package != "." || summary.Timings[1].Test != "TestRoot" || summary.Timings[1].Elapsed != 2500*time.Millisecond {
		t.Fatalf("unexpected timing[1]: %+v", summary.Timings[1])
	}
	if !strings.Contains(summary.FailureOutput, "FAIL: TestBroken") || !strings.Contains(summary.FailureOutput, "raw compiler error line") {
		t.Fatalf("unexpected FailureOutput: %q", summary.FailureOutput)
	}
}

func TestCheckBudgetAndAllowlist(t *testing.T) {
	t.Parallel()

	timings := []Timing{
		{Package: "internal/a", Test: "TestQuick", Elapsed: 2 * time.Second},
		{Package: "internal/domain", Test: "TestHeavyAllowed", Elapsed: 25 * time.Second},
		{Package: "internal/b", Test: "TestSlowUnlisted", Elapsed: 20 * time.Second},
	}
	allowlist := []AllowlistEntry{
		{Key: "internal/domain TestHeavyAllowed", Reason: "large scan"},
	}

	report := Check(timings, 18*time.Second, allowlist)
	if report.OK() {
		t.Fatal("expected budget violation for TestSlowUnlisted")
	}
	if len(report.Violations) != 1 || report.Violations[0].Test != "TestSlowUnlisted" {
		t.Fatalf("unexpected violations: %+v", report.Violations)
	}
	errText := report.Error()
	for _, want := range []string{"internal/b TestSlowUnlisted", "t.Parallel()", "Benchmark*", AllowlistPath} {
		if !strings.Contains(errText, want) {
			t.Fatalf("error text missing %q:\n%s", want, errText)
		}
	}

	top := report.FormatTop(5)
	if !strings.Contains(top, "internal/domain TestHeavyAllowed [allowlisted]") {
		t.Fatalf("FormatTop missing allowlisted marker:\n%s", top)
	}

	disabled := Check(timings, 0, allowlist)
	if !disabled.OK() {
		t.Fatalf("budget=0 should disable gate, got violations: %+v", disabled.Violations)
	}
	if !strings.Contains(disabled.FormatTop(2), "budget disabled") {
		t.Fatalf("disabled FormatTop missing label:\n%s", disabled.FormatTop(2))
	}
}
