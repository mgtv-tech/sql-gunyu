package postgresql

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
)

type hypoPGContractGolden struct {
	Status          analysis.WhatIfStatus     `json:"status,omitempty"`
	Scope           analysis.CostScope        `json:"scope,omitempty"`
	Provider        analysis.CostProvider     `json:"provider,omitempty"`
	Unit            string                    `json:"unit,omitempty"`
	BaselinePresent bool                      `json:"baseline_present,omitempty"`
	CandidateCount  int                       `json:"candidate_count,omitempty"`
	WarningCodes    []analysis.DiagnosticCode `json:"warning_codes,omitempty"`
	ErrorCode       analysis.ErrorCode        `json:"error_code,omitempty"`
	ErrorStage      analysis.AnalysisStage    `json:"error_stage,omitempty"`
	ErrorCapability analysis.CapabilityID     `json:"error_capability,omitempty"`
}

func TestHypoPGPublicContractGolden(t *testing.T) {
	tests := []struct {
		name string
		run  func(*testing.T) hypoPGContractGolden
	}{
		{name: "hypopg_preferred_fallback", run: runPreferredFallbackGolden},
		{name: "hypopg_required_failure", run: runRequiredFailureGolden},
		{name: "hypopg_native_success", run: runNativeSuccessGolden},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := test.run(t)
			path := filepath.Join("cost", "testdata", "what_if_golden", test.name+".golden.json")
			raw, err := os.ReadFile(path)
			if err != nil {
				encoded, _ := json.MarshalIndent(got, "", "  ")
				t.Fatalf("read HypoPG contract golden: %v\ngot:\n%s", err, encoded)
			}
			var want hypoPGContractGolden
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				encoded, _ := json.MarshalIndent(got, "", "  ")
				t.Fatalf("HypoPG contract golden mismatch\nwant:\n%s\ngot:\n%s", raw, encoded)
			}
		})
	}
}

func runPreferredFallbackGolden(t *testing.T) hypoPGContractGolden {
	t.Helper()
	agent, planning, identity, plan, relations, candidates := agentWhatIfFixture(t, HypoPGPreferred)
	agent.hypoPGProvider = &fakeHypoPGProvider{err: errors.New("extension missing")}
	result, err := agent.evaluateWhatIf(context.Background(), "SELECT payload FROM public.items WHERE id=1", planning, identity, plan, relations, candidates)
	if err != nil {
		t.Fatal(err)
	}
	return normalizeHypoPGContract(result, nil)
}

func runRequiredFailureGolden(t *testing.T) hypoPGContractGolden {
	t.Helper()
	agent, planning, identity, plan, relations, candidates := agentWhatIfFixture(t, HypoPGRequired)
	agent.hypoPGProvider = &fakeHypoPGProvider{err: errors.New("permission denied")}
	result, err := agent.evaluateWhatIf(context.Background(), "SELECT payload FROM public.items WHERE id=1", planning, identity, plan, relations, candidates)
	if result != nil {
		t.Fatalf("required failure returned result %#v", result)
	}
	return normalizeHypoPGContract(nil, err)
}

func runNativeSuccessGolden(t *testing.T) hypoPGContractGolden {
	t.Helper()
	agent, planning, identity, plan, relations, candidates := agentWhatIfFixture(t, HypoPGPreferred)
	native := &analysis.WhatIfEvaluation{
		Status: analysis.WhatIfComplete, Scope: analysis.CostScopeWholeQuery,
		Provider:      analysis.CostProviderPostgreSQLNativeHypoPG,
		ModelIdentity: analysis.CostModelIdentity{Provider: analysis.CostProviderPostgreSQLNativeHypoPG, Unit: "POSTGRESQL_NATIVE_COST"},
		Baseline:      &analysis.CostEstimate{Cost: 100, Confidence: analysis.ConfidenceHigh},
		Candidates:    []analysis.CandidateCost{{ID: "idx_items_id", Status: analysis.WhatIfComplete, Estimate: &analysis.CostEstimate{Cost: 10, Confidence: analysis.ConfidenceHigh}}},
	}
	agent.hypoPGProvider = &fakeHypoPGProvider{result: native}
	result, err := agent.evaluateWhatIf(context.Background(), "SELECT payload FROM public.items WHERE id=1", planning, identity, plan, relations, candidates)
	if err != nil {
		t.Fatal(err)
	}
	return normalizeHypoPGContract(result, nil)
}

func normalizeHypoPGContract(result *analysis.WhatIfEvaluation, err error) hypoPGContractGolden {
	if err != nil {
		var analysisErr *analysis.AnalysisError
		if errors.As(err, &analysisErr) {
			return hypoPGContractGolden{ErrorCode: analysisErr.Code, ErrorStage: analysisErr.Stage, ErrorCapability: analysisErr.Capability}
		}
		return hypoPGContractGolden{}
	}
	normalized := hypoPGContractGolden{
		Status: result.Status, Scope: result.Scope, Provider: result.Provider, Unit: result.ModelIdentity.Unit,
		BaselinePresent: result.Baseline != nil, CandidateCount: len(result.Candidates),
	}
	for _, warning := range result.Warnings {
		normalized.WarningCodes = append(normalized.WarningCodes, warning.Code)
	}
	return normalized
}
