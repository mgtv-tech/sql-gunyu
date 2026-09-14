package cost

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
)

type whatIfGoldenManifestCase struct {
	ID         string `json:"id"`
	GoldenFile string `json:"golden_file"`
}

type normalizedWhatIf struct {
	Status              analysis.WhatIfStatus       `json:"status"`
	Scope               analysis.CostScope          `json:"scope"`
	Provider            analysis.CostProvider       `json:"provider"`
	Unit                string                      `json:"unit"`
	Baseline            *normalizedPublicEstimate   `json:"baseline,omitempty"`
	Candidates          []normalizedPublicCandidate `json:"candidates,omitempty"`
	CostRatio           float64                     `json:"cost_ratio,omitempty"`
	CostReduction       float64                     `json:"cost_reduction_percent,omitempty"`
	Confidence          analysis.Confidence         `json:"confidence,omitempty"`
	SelectedSuggestions []string                    `json:"selected_suggestions,omitempty"`
	WarningCodes        []analysis.DiagnosticCode   `json:"warning_codes,omitempty"`
	UnsupportedCodes    []analysis.DiagnosticCode   `json:"unsupported_codes,omitempty"`
}

type normalizedPublicEstimate struct {
	Cost       float64             `json:"cost"`
	OutputRows float64             `json:"output_rows"`
	Confidence analysis.Confidence `json:"confidence"`
}

type normalizedPublicCandidate struct {
	ID            string                    `json:"id"`
	Status        analysis.WhatIfStatus     `json:"status"`
	Design        string                    `json:"design,omitempty"`
	Estimate      *normalizedPublicEstimate `json:"estimate,omitempty"`
	CostRatio     float64                   `json:"cost_ratio,omitempty"`
	CostReduction float64                   `json:"cost_reduction_percent,omitempty"`
	Reason        string                    `json:"reason,omitempty"`
	Suggestions   []string                  `json:"suggestions,omitempty"`
}

func TestPublicWhatIfContractGolden(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "what_if_manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest []whatIfGoldenManifestCase
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	requests := whatIfGoldenRequests()
	if len(manifest) != len(requests) {
		t.Fatalf("what-if manifest has %d cases; requests have %d", len(manifest), len(requests))
	}
	seen := make(map[string]struct{}, len(manifest))
	for _, test := range manifest {
		t.Run(test.ID, func(t *testing.T) {
			if _, duplicate := seen[test.ID]; duplicate {
				t.Fatalf("duplicate what-if case %q", test.ID)
			}
			seen[test.ID] = struct{}{}
			request, ok := requests[test.ID]
			if !ok {
				t.Fatalf("case %q has no request", test.ID)
			}
			left := normalizePublicWhatIf(EvaluateInternal(request))
			right := normalizePublicWhatIf(EvaluateInternal(reverseInternalRequest(request)))
			if !reflect.DeepEqual(left, right) {
				t.Fatalf("public what-if depends on input order\nleft=%#v\nright=%#v", left, right)
			}
			wantRaw, err := os.ReadFile(filepath.Join("testdata", "what_if_golden", test.GoldenFile))
			if err != nil {
				got, _ := json.MarshalIndent(left, "", "  ")
				t.Fatalf("read what-if golden: %v\ngot:\n%s", err, got)
			}
			var want normalizedWhatIf
			if err := json.Unmarshal(wantRaw, &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(left, want) {
				got, _ := json.MarshalIndent(left, "", "  ")
				t.Fatalf("what-if golden mismatch\nwant:\n%s\ngot:\n%s", wantRaw, got)
			}
		})
	}
	for id := range requests {
		if _, ok := seen[id]; !ok {
			t.Errorf("request %q is absent from what-if manifest", id)
		}
	}
}

func whatIfGoldenRequests() map[string]InternalRequest {
	improved := canonicalRequest()
	baselineBest := canonicalRequest()
	baselineBest.Plan.Root.PlanRows = 9000
	noCandidate := canonicalRequest()
	noCandidate.Candidates = nil
	unsafe := canonicalRequest()
	unsafe.Candidates[0].Candidates[0].Safe = false
	unsafe.Candidates[0].Candidates[0].Reason = "candidate safety proof is unavailable"
	unsafe.Candidates[0].Candidates[0].Suggestion.Action = nil
	missingStats := canonicalRequest()
	missingStats.Relations[0].Tuples = 0
	unsupported := globalGoldenRequests()["PG-X-01"]
	identityMismatch := canonicalRequest()
	identityMismatch.Identity.Profile = "postgresql/16/v1"
	overflow := canonicalRequest()
	overflow.Settings.SeqPageCost = math.MaxFloat64
	return map[string]InternalRequest{
		"evaluated_improved":   improved,
		"baseline_best":        baselineBest,
		"no_candidate":         noCandidate,
		"unsafe_candidate":     unsafe,
		"missing_statistics":   missingStats,
		"unsupported_operator": unsupported,
		"identity_mismatch":    identityMismatch,
		"overflow":             overflow,
	}
}

func normalizePublicWhatIf(value *analysis.WhatIfEvaluation) normalizedWhatIf {
	result := normalizedWhatIf{
		Status: value.Status, Scope: value.Scope, Provider: value.Provider, Unit: value.ModelIdentity.Unit,
		CostRatio: roundGolden(value.CostRatio), CostReduction: roundGolden(value.CostReductionPercent), Confidence: value.Confidence,
		SelectedSuggestions: append([]string(nil), value.SelectedSuggestions...),
	}
	if value.Baseline != nil {
		result.Baseline = &normalizedPublicEstimate{Cost: roundGolden(value.Baseline.Cost), OutputRows: roundGolden(value.Baseline.OutputRows), Confidence: value.Baseline.Confidence}
	}
	for _, candidate := range value.Candidates {
		normalized := normalizedPublicCandidate{
			ID: candidate.ID, Status: candidate.Status, Design: candidate.Design,
			CostRatio: roundGolden(candidate.CostRatio), CostReduction: roundGolden(candidate.CostReductionPercent),
			Reason: candidate.Reason, Suggestions: append([]string(nil), candidate.SuggestionIDs...),
		}
		if candidate.Estimate != nil {
			normalized.Estimate = &normalizedPublicEstimate{
				Cost: roundGolden(candidate.Estimate.Cost), OutputRows: roundGolden(candidate.Estimate.OutputRows), Confidence: candidate.Estimate.Confidence,
			}
		}
		result.Candidates = append(result.Candidates, normalized)
	}
	for _, warning := range value.Warnings {
		result.WarningCodes = append(result.WarningCodes, warning.Code)
	}
	for _, unsupported := range value.Unsupported {
		result.UnsupportedCodes = append(result.UnsupportedCodes, unsupported.Code)
	}
	return result
}
