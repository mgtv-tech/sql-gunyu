package postgresqltestworkload

import (
	"math"
	"strings"
	"testing"
)

func TestLiveOutcomeNeverReportsUnconditionalSuccess(t *testing.T) {
	for _, verdict := range []string{"FAIL", "GAP", "BLOCKED", "", "unknown"} {
		t.Run(verdict, func(t *testing.T) {
			got := SummarizeLiveCases([]LiveCaseOutcome{{ID: "case", Verdict: verdict}}, true, math.NaN())
			if got.ExitCode != 1 || !strings.Contains(got.Notes, "exit code: 1") || !strings.Contains(got.Notes, "NOT ESTABLISHED") || strings.Contains(got.Notes, "NaN") {
				t.Fatalf("misleading outcome=%#v", got)
			}
		})
	}
	pass := []LiveCaseOutcome{{ID: "case", Verdict: "PASS"}}
	if got := SummarizeLiveCases(pass, true, 1.2); got.ExitCode != 0 || !strings.Contains(got.Notes, "measured timing ratio: 1.2") {
		t.Fatalf("positive outcome=%#v", got)
	}
	for _, tc := range []struct {
		name  string
		cases []LiveCaseOutcome
		clean bool
	}{{"empty", nil, true}, {"cleanup", pass, false}, {"duplicate", append(append([]LiveCaseOutcome{}, pass...), pass[0]), true}, {"missing_id", []LiveCaseOutcome{{Verdict: "PASS"}}, true}} {
		t.Run(tc.name, func(t *testing.T) {
			got := SummarizeLiveCases(tc.cases, tc.clean, math.Inf(1))
			if got.ExitCode != 1 || strings.Contains(got.Notes, "Inf") {
				t.Fatalf("unsupported success=%#v", got)
			}
		})
	}
}
