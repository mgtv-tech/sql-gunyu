package main

import (
	"fmt"
	"math"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/internal/mysqltestenv"
)

// liveExitCode fails closed on incomplete evidence, not just explicit FAIL rows.
func liveExitCode(records []CaseRecord, cleanupVerified bool) int {
	if len(records) == 0 || !cleanupVerified {
		return 1
	}
	seen := map[string]bool{}
	for _, r := range records {
		if r.ID == "" || seen[r.ID] || r.Verdict != "PASS" {
			return 1
		}
		seen[r.ID] = true
	}
	return 0
}

func liveNotes(records []CaseRecord, cleanupVerified bool, agreed, comparable int, rho float64) string {
	counts := map[string]int{}
	for _, r := range records {
		counts[r.Verdict]++
	}
	rank := "unavailable"
	if !math.IsNaN(rho) && !math.IsInf(rho, 0) {
		rank = fmt.Sprintf("%.4f", rho)
	}
	return fmt.Sprintf(`# MySQL Live Harness Result

- Cases recorded: %d
- PASS: %d; FAIL: %d; GAP: %d; BLOCKED: %d
- Cleanup verified: %t
- Case/cleanup exit code: %d
- Native direction observations: %d/%d (descriptive, not qualification)
- Legacy timing rank observation: %s (descriptive, not qualification)
- Release qualification: NOT ESTABLISHED

This legacy harness does not establish complete version, checksum, or ABBA
qualification. Counts report actual records; gaps, missing cleanup, and failed
checks never become successful acceptance. Review cases.jsonl for each outcome.
`, len(records), counts["PASS"], counts["FAIL"], counts["GAP"], counts["BLOCKED"], cleanupVerified, liveExitCode(records, cleanupVerified), agreed, comparable, rank)
}

func validateLiveTarget(dsn, authorization string, allowRemote bool) error {
	if authorization != "true" {
		return fmt.Errorf("set SQL_GUNYU_MYSQL_LIVE_AUTHORIZED=true only after reviewing the destructive legacy harness")
	}
	cfg, err := mysqltestenv.ValidateMutationTarget(strings.TrimSpace(dsn), allowRemote)
	if err != nil {
		return fmt.Errorf("live target validation failed")
	}
	if cfg.DBName != TargetDatabase {
		return fmt.Errorf("live DSN must explicitly select the harness database; automatic retargeting is forbidden")
	}
	return nil
}
