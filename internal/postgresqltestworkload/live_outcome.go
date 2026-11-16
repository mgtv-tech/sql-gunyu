package postgresqltestworkload

import (
	"fmt"
	"math"
	"strings"
)

// LiveCaseOutcome records one executed live contract, not an offline prediction.
type LiveCaseOutcome struct{ ID, Verdict string }

// LiveOutcome is a cleanup-gated summary suitable for a batch command exit code.
type LiveOutcome struct {
	ExitCode int
	Notes    string
}

// SummarizeLiveCases requires nonempty unique all-PASS evidence and successful
// cleanup. Unknown, missing, failed or blocked verdicts never establish success.
// A nonfinite timing ratio is omitted rather than reported as a measurement.
func SummarizeLiveCases(cases []LiveCaseOutcome, cleaned bool, timingRatio float64) LiveOutcome {
	passed := len(cases) > 0 && cleaned
	seen := map[string]bool{}
	for _, item := range cases {
		if strings.TrimSpace(item.ID) == "" || seen[item.ID] || item.Verdict != "PASS" {
			passed = false
		}
		seen[item.ID] = true
	}
	result := LiveOutcome{ExitCode: 1, Notes: "Live qualification: NOT ESTABLISHED\nexit code: 1"}
	if passed {
		result.ExitCode = 0
		result.Notes = "Live qualification: PASS\nexit code: 0"
	}
	if !cleaned {
		result.Notes += "\ncleanup: FAILED"
	}
	if timingRatio > 0 && !math.IsNaN(timingRatio) && !math.IsInf(timingRatio, 0) {
		result.Notes += fmt.Sprintf("\nmeasured timing ratio: %.6g", timingRatio)
	}
	return result
}
