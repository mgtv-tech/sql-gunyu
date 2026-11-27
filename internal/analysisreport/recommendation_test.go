package analysisreport

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
)

func TestProjectProposalBenefitsCombinesDowngradedJointProposals(t *testing.T) {
	newJointFixture := func(withUnrelated bool) (*analysis.AnalyzeResult, string) {
		selectedID := "evaluation/v1/joint"
		ratio, reduction := 0.88, 12.0
		evalCtx := analysis.EvaluationContext{
			Provider: analysis.CostProviderMySQLInternal,
			Scope:    analysis.CostScopeWholeQuery,
			ModelIdentity: analysis.CostModelIdentity{
				Engine:   analysis.EngineMySQL,
				Provider: analysis.CostProviderMySQLInternal,
				Revision: "mysql-internal-v1",
				Unit:     "MODEL_COST",
			},
			AnalysisIdentity:        "mysql-what-if",
			LogicalQueryFingerprint: "q-1",
			CatalogIdentity:         "cat-1",
			StatisticsIdentity:      "stats-1",
		}
		eval := analysis.EvaluationReport{
			ID:     selectedID,
			Kind:   "PHYSICAL_DESIGN",
			Status: "COMPLETE",
			Scenario: analysis.EvaluationScenario{
				Scope:        analysis.CostScopeWholeQuery,
				CandidateIDs: []string{"cand-1", "cand-2"},
				ActionIDs:    []string{"act-1", "act-2"},
			},
			Baseline: &analysis.EvaluationAlternative{
				Status:  "AVAILABLE",
				Context: evalCtx,
				Plan:    &analysis.EstimatedPlan{Summary: analysis.PlanSummary{TotalCost: 1000}},
			},
			Candidate: &analysis.EvaluationAlternative{
				Status:  "AVAILABLE",
				Context: evalCtx,
				Plan:    &analysis.EstimatedPlan{Summary: analysis.PlanSummary{TotalCost: 880}},
			},
			Comparison: &analysis.EvaluationComparison{
				Status: "COMPARABLE",
				Cost: &analysis.RelativeModelCost{
					ModelCostRatio:            &ratio,
					ModelCostReductionPercent: &reduction,
				},
			},
		}
		makeAdvise := func(id, candID, actID string, evalIDs []string) analysis.Recommendation {
			return analysis.Recommendation{
				ID:   id,
				Kind: "INDEX",
				Actions: []analysis.RecommendedAction{{
					ID:        actID,
					Kind:      "INDEX",
					Execution: analysis.ActionExecution{Availability: "ADVISORY_ONLY"},
				}},
				Decision: analysis.RecommendationDecision{
					Outcome: "ADVISE",
					Code:    "MODEL_BENEFIT_INTERVAL_CROSSES_THRESHOLD",
				},
				Benefit: analysis.RecommendationBenefit{
					Status: "UNAVAILABLE",
				},
				Provenance: analysis.RecommendationProvenance{
					CandidateIDs:  []string{candID},
					EvaluationIDs: evalIDs,
				},
			}
		}
		recs := []analysis.Recommendation{
			makeAdvise("rec-1", "cand-1", "act-1", []string{selectedID, "eval-ind-1"}),
			makeAdvise("rec-2", "cand-2", "act-2", []string{selectedID, "eval-ind-2"}),
		}
		if withUnrelated {
			recs = append(recs, makeAdvise("rec-3", "cand-3", "act-3", nil))
		}
		r := &analysis.AnalyzeResult{
			Context:         analysis.AnalysisContext{Language: "en"},
			Recommendations: recs,
			Assessment: analysis.AssessmentReport{
				Evaluations: []analysis.EvaluationReport{eval},
			},
		}
		return r, selectedID
	}

	t.Run("joint downgraded scenario merges into one ADVISE proposal without COMBINED_EFFECT_NOT_EVALUATED", func(t *testing.T) {
		r, selectedID := newJointFixture(false)
		ProjectProposalBenefits(r, sqli18n.NewCatalog(), selectedID, func(*analysis.EvaluationReport) bool { return false })
		if len(r.Recommendations) != 1 {
			t.Fatalf("expected 1 combined recommendation, got %d", len(r.Recommendations))
		}
		rec := r.Recommendations[0]
		if len(rec.Actions) != 2 || rec.Decision.Outcome != "ADVISE" || rec.Benefit.Status == "QUANTIFIED" || len(rec.Benefit.Assessments) != 0 {
			t.Fatalf("unexpected combined downgraded proposal: %+v", rec)
		}
		if len(rec.Provenance.EvaluationIDs) != 1 || rec.Provenance.EvaluationIDs[0] != selectedID {
			t.Fatalf("unexpected provenance evaluations: %+v", rec.Provenance.EvaluationIDs)
		}
		for _, n := range rec.Limitations {
			if n.Code == "COMBINED_EFFECT_NOT_EVALUATED" {
				t.Fatalf("evaluated joint proposal must not emit COMBINED_EFFECT_NOT_EVALUATED: %+v", rec.Limitations)
			}
		}
	})

	t.Run("counterexample unrelated extra recommendation still emits COMBINED_EFFECT_NOT_EVALUATED", func(t *testing.T) {
		r, selectedID := newJointFixture(true)
		ProjectProposalBenefits(r, sqli18n.NewCatalog(), selectedID, func(*analysis.EvaluationReport) bool { return false })
		if len(r.Recommendations) != 2 {
			t.Fatalf("expected 1 combined + 1 unrelated = 2 recommendations, got %d", len(r.Recommendations))
		}
		for _, rec := range r.Recommendations {
			hasNotice := false
			for _, n := range rec.Limitations {
				if n.Code == "COMBINED_EFFECT_NOT_EVALUATED" {
					hasNotice = true
				}
			}
			if !hasNotice {
				t.Fatalf("recommendation alongside an unrelated proposal must retain COMBINED_EFFECT_NOT_EVALUATED: %+v", rec)
			}
		}
	})
}

func TestProjectProposalBenefitsDowngradesSingleActionUnpublishableProposal(t *testing.T) {
	newSingleFixture := func(evalID, selectedID string, independent bool, evalActions []string) *analysis.AnalyzeResult {
		ratio, reduction := 0.5, 50.0
		evalCtx := analysis.EvaluationContext{
			Provider: analysis.CostProviderMySQLInternal,
			Scope:    analysis.CostScopeWholeQuery,
			ModelIdentity: analysis.CostModelIdentity{
				Engine:   analysis.EngineMySQL,
				Provider: analysis.CostProviderMySQLInternal,
				Revision: "mysql-internal-v1",
				Unit:     "MODEL_COST",
			},
			AnalysisIdentity:        "mysql-what-if",
			LogicalQueryFingerprint: "q-single",
			CatalogIdentity:         "cat-1",
			StatisticsIdentity:      "stats-1",
		}
		eval := analysis.EvaluationReport{
			ID:     evalID,
			Kind:   "PHYSICAL_DESIGN",
			Status: "COMPLETE",
			Scenario: analysis.EvaluationScenario{
				Scope:                 analysis.CostScopeWholeQuery,
				CandidateIDs:          []string{"cand-1"},
				ActionIDs:             evalActions,
				IndependentEvaluation: independent,
			},
			Baseline: &analysis.EvaluationAlternative{
				Status:  "AVAILABLE",
				Context: evalCtx,
				Plan:    &analysis.EstimatedPlan{Summary: analysis.PlanSummary{TotalCost: 1000}},
			},
			Candidate: &analysis.EvaluationAlternative{
				Status:  "AVAILABLE",
				Context: evalCtx,
				Plan:    &analysis.EstimatedPlan{Summary: analysis.PlanSummary{TotalCost: 500}},
			},
			Comparison: &analysis.EvaluationComparison{
				Status: "COMPARABLE",
				Cost: &analysis.RelativeModelCost{
					ModelCostRatio:            &ratio,
					ModelCostReductionPercent: &reduction,
				},
			},
		}
		rec := analysis.Recommendation{
			ID:   "rec-single",
			Kind: "INDEX",
			Actions: []analysis.RecommendedAction{{
				ID:        "act-1",
				Kind:      "INDEX",
				Execution: analysis.ActionExecution{Availability: "AVAILABLE", SQL: "CREATE INDEX idx_a ON t(a)"},
			}},
			Decision: analysis.RecommendationDecision{
				Outcome: "RECOMMEND",
				Code:    "RECOMMENDATION_POLICY_PASSED",
			},
			Benefit: analysis.RecommendationBenefit{
				Status: "QUALITATIVE",
			},
			Provenance: analysis.RecommendationProvenance{
				CandidateIDs:  []string{"cand-1"},
				EvaluationIDs: []string{evalID},
			},
		}
		return &analysis.AnalyzeResult{
			Context:         analysis.AnalysisContext{Language: "en"},
			Recommendations: []analysis.Recommendation{rec},
			Assessment: analysis.AssessmentReport{
				Evaluations: []analysis.EvaluationReport{eval},
			},
		}
	}

	t.Run("unpublishable selected single-action RECOMMEND downgrades to ADVISE and closes execution", func(t *testing.T) {
		const evalID = "evaluation/v1/single-selected"
		r := newSingleFixture(evalID, evalID, false, []string{"act-1"})
		ProjectProposalBenefits(r, sqli18n.NewCatalog(), evalID, func(*analysis.EvaluationReport) bool { return false })
		if len(r.Recommendations) != 1 {
			t.Fatalf("expected 1 recommendation, got %d", len(r.Recommendations))
		}
		rec := r.Recommendations[0]
		if rec.Decision.Outcome != "ADVISE" {
			t.Fatalf("expected unpublishable single-action proposal to downgrade to ADVISE, got %+v", rec.Decision)
		}
		if rec.Benefit.Status == "QUANTIFIED" || len(rec.Benefit.Assessments) != 0 {
			t.Fatalf("unpublishable single-action proposal must not publish quantified benefit: %+v", rec.Benefit)
		}
		if rec.Actions[0].Execution.Availability != "ADVISORY_ONLY" || rec.Actions[0].Execution.SQL != "" {
			t.Fatalf("downgraded single-action proposal must close executable SQL: %+v", rec.Actions[0].Execution)
		}
		if len(rec.Provenance.EvaluationIDs) != 1 || rec.Provenance.EvaluationIDs[0] != evalID {
			t.Fatalf("unexpected provenance evaluations: %+v", rec.Provenance.EvaluationIDs)
		}
	})

	t.Run("qualifying variant unpublishable independent single-action RECOMMEND also downgrades to ADVISE", func(t *testing.T) {
		const evalID = "evaluation/v1/single-indep"
		r := newSingleFixture(evalID, "evaluation/v1/other-selected", true, []string{"act-1"})
		ProjectProposalBenefits(r, sqli18n.NewCatalog(), "evaluation/v1/other-selected", func(*analysis.EvaluationReport) bool { return false })
		rec := r.Recommendations[0]
		if rec.Decision.Outcome != "ADVISE" || rec.Benefit.Status == "QUANTIFIED" || len(rec.Benefit.Assessments) != 0 ||
			rec.Actions[0].Execution.Availability != "ADVISORY_ONLY" || rec.Actions[0].Execution.SQL != "" {
			t.Fatalf("expected independent unpublishable single-action proposal to downgrade cleanly: %+v", rec)
		}
	})

	t.Run("counterexample publishable single-action RECOMMEND stays RECOMMEND and quantifies benefit", func(t *testing.T) {
		const evalID = "evaluation/v1/single-publishable"
		r := newSingleFixture(evalID, evalID, false, []string{"act-1"})
		ProjectProposalBenefits(r, sqli18n.NewCatalog(), evalID, func(*analysis.EvaluationReport) bool { return true })
		rec := r.Recommendations[0]
		if rec.Decision.Outcome != "RECOMMEND" || rec.Benefit.Status != "QUANTIFIED" || len(rec.Benefit.Assessments) != 1 {
			t.Fatalf("publishable single-action proposal must remain RECOMMEND with quantified benefit: %+v", rec)
		}
	})

	t.Run("counterexample mismatched action set is not downgraded by unrelated evaluation", func(t *testing.T) {
		const evalID = "evaluation/v1/mismatched"
		r := newSingleFixture(evalID, evalID, false, []string{"act-1", "act-other"})
		ProjectProposalBenefits(r, sqli18n.NewCatalog(), evalID, func(*analysis.EvaluationReport) bool { return false })
		rec := r.Recommendations[0]
		if rec.Decision.Outcome != "RECOMMEND" {
			t.Fatalf("proposal whose action set does not match evaluation must remain untouched: %+v", rec.Decision)
		}
	})
}

func TestCombineProposalsDeduplicatesLimitationsDeterministically(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	const selectedID = "evaluation/v1/joint-dedupe"
	evalCtx := analysis.EvaluationContext{
		Provider: analysis.CostProviderMySQLInternal,
		Scope:    analysis.CostScopeWholeQuery,
		ModelIdentity: analysis.CostModelIdentity{
			Engine:   analysis.EngineMySQL,
			Provider: analysis.CostProviderMySQLInternal,
			Revision: "mysql-internal-v1",
			Unit:     "MODEL_COST",
		},
		AnalysisIdentity:        "mysql-what-if",
		LogicalQueryFingerprint: "q-dedupe",
		CatalogIdentity:         "cat-1",
		StatisticsIdentity:      "stats-1",
	}
	ratio, reduction := 0.88, 12.0
	eval := analysis.EvaluationReport{
		ID:     selectedID,
		Kind:   "PHYSICAL_DESIGN",
		Status: "COMPLETE",
		Scenario: analysis.EvaluationScenario{
			Scope:        analysis.CostScopeWholeQuery,
			CandidateIDs: []string{"cand-1", "cand-2"},
			ActionIDs:    []string{"act-1", "act-2"},
		},
		Baseline: &analysis.EvaluationAlternative{
			Status:  "AVAILABLE",
			Context: evalCtx,
			Plan:    &analysis.EstimatedPlan{Summary: analysis.PlanSummary{TotalCost: 1000}},
		},
		Candidate: &analysis.EvaluationAlternative{
			Status:  "AVAILABLE",
			Context: evalCtx,
			Plan:    &analysis.EstimatedPlan{Summary: analysis.PlanSummary{TotalCost: 880}},
		},
		Comparison: &analysis.EvaluationComparison{
			Status: "COMPARABLE",
			Cost: &analysis.RelativeModelCost{
				ModelCostRatio:            &ratio,
				ModelCostReductionPercent: &reduction,
			},
		},
	}

	sharedBenefitNotice := Notice(catalog, "en", "MODEL_BENEFIT_INTERVAL_CROSSES_THRESHOLD", "Interval crosses threshold.")
	sharedBenefitNoticeNilTargets := sharedBenefitNotice
	sharedBenefitNoticeNilTargets.Targets = nil

	sharedRecNotice := Notice(catalog, "en", "INDEX_DDL_CAPABILITY_NOT_VALIDATED", "DDL capability not validated.")
	distinctNotice1 := analysis.Notice{
		ID:      "same-code",
		Code:    "MISSING_STATISTICS",
		Message: Message(catalog, "en", "report.notice.MISSING_STATISTICS", "Table orders stats missing.", map[string]any{"Table": "orders"}),
		Targets: []analysis.SQLTarget{{TableID: "table/orders", BindingStatus: "BOUND"}},
	}
	distinctNotice2 := analysis.Notice{
		ID:      "same-code",
		Code:    "MISSING_STATISTICS",
		Message: Message(catalog, "en", "report.notice.MISSING_STATISTICS", "Table items stats missing.", map[string]any{"Table": "items"}),
		Targets: []analysis.SQLTarget{{TableID: "table/items", BindingStatus: "BOUND"}},
	}

	makeRec := func(id, candID, actID string, benefitLimits, recLimits []analysis.Notice) analysis.Recommendation {
		return analysis.Recommendation{
			ID:   id,
			Kind: "INDEX",
			Actions: []analysis.RecommendedAction{{
				ID:        actID,
				Kind:      "INDEX",
				Execution: analysis.ActionExecution{Availability: "ADVISORY_ONLY"},
			}},
			Decision: analysis.RecommendationDecision{
				Outcome: "ADVISE",
				Code:    "MODEL_BENEFIT_INTERVAL_CROSSES_THRESHOLD",
			},
			Benefit: analysis.RecommendationBenefit{
				Status:      "QUALITATIVE",
				Limitations: benefitLimits,
			},
			Limitations: recLimits,
			Provenance: analysis.RecommendationProvenance{
				CandidateIDs:  []string{candID},
				EvaluationIDs: []string{selectedID},
			},
		}
	}

	r := &analysis.AnalyzeResult{
		Context: analysis.AnalysisContext{Language: "en"},
		Recommendations: []analysis.Recommendation{
			makeRec("rec-2", "cand-2", "act-2", []analysis.Notice{sharedBenefitNoticeNilTargets}, []analysis.Notice{sharedRecNotice, distinctNotice2}),
			makeRec("rec-1", "cand-1", "act-1", []analysis.Notice{sharedBenefitNotice}, []analysis.Notice{sharedRecNotice, distinctNotice1}),
		},
		Assessment: analysis.AssessmentReport{
			Evaluations: []analysis.EvaluationReport{eval},
		},
	}

	ProjectProposalBenefits(r, catalog, selectedID, func(*analysis.EvaluationReport) bool { return false })
	if len(r.Recommendations) != 1 {
		t.Fatalf("expected 1 combined recommendation, got %d", len(r.Recommendations))
	}
	rec := r.Recommendations[0]
	if len(rec.Benefit.Limitations) != 1 || rec.Benefit.Limitations[0].Code != "MODEL_BENEFIT_INTERVAL_CROSSES_THRESHOLD" {
		t.Fatalf("expected deduplicated Benefit.Limitations (len 1), got %+v", rec.Benefit.Limitations)
	}
	if len(rec.Limitations) != 3 {
		t.Fatalf("expected 1 deduplicated shared notice + 2 distinct target notices = 3 Limitations, got %d: %+v", len(rec.Limitations), rec.Limitations)
	}
	if rec.Limitations[0].Code != "INDEX_DDL_CAPABILITY_NOT_VALIDATED" ||
		rec.Limitations[1].Targets[0].TableID != "table/orders" ||
		rec.Limitations[2].Targets[0].TableID != "table/items" {
		t.Fatalf("unexpected deterministic limitation ordering: %+v", rec.Limitations)
	}
}

func TestProjectProposalBenefitsDowngradeUpdatesDecisionCodeAndLimitations(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	const evalID = "evaluation/v1/single-restricted"
	ratio, reduction := 0.5, 50.0
	evalCtx := analysis.EvaluationContext{
		Provider: analysis.CostProviderMySQLInternal,
		Scope:    analysis.CostScopeWholeQuery,
		ModelIdentity: analysis.CostModelIdentity{
			Engine:   analysis.EngineMySQL,
			Provider: analysis.CostProviderMySQLInternal,
			Revision: "mysql-internal-v1",
			Unit:     "MODEL_COST",
		},
		AnalysisIdentity:        "mysql-what-if",
		LogicalQueryFingerprint: "q-restricted",
		CatalogIdentity:         "cat-1",
		StatisticsIdentity:      "stats-1",
	}
	restriction := Notice(catalog, "en", "FIRST_MATCH_CONDITIONAL_PROBE_EVIDENCE_MISSING", "FirstMatch conditional probe evidence is missing.")
	r := &analysis.AnalyzeResult{
		Context: analysis.AnalysisContext{Language: "en"},
		Recommendations: []analysis.Recommendation{{
			ID:   "rec-1",
			Kind: "INDEX",
			Actions: []analysis.RecommendedAction{{
				ID:        "act-1",
				Kind:      "INDEX",
				Execution: analysis.ActionExecution{Availability: "AVAILABLE", SQL: "CREATE INDEX idx_a ON t(a)"},
			}},
			Decision: analysis.RecommendationDecision{
				Outcome: "RECOMMEND",
				Code:    "RECOMMENDATION_POLICY_PASSED",
			},
			Benefit:    analysis.RecommendationBenefit{Status: "QUALITATIVE"},
			Provenance: analysis.RecommendationProvenance{CandidateIDs: []string{"cand-1"}, EvaluationIDs: []string{evalID}},
		}},
		Assessment: analysis.AssessmentReport{
			Evaluations: []analysis.EvaluationReport{{
				ID:     evalID,
				Kind:   "PHYSICAL_DESIGN",
				Status: "COMPLETE",
				Scenario: analysis.EvaluationScenario{
					Scope:        analysis.CostScopeWholeQuery,
					CandidateIDs: []string{"cand-1"},
					ActionIDs:    []string{"act-1"},
				},
				Baseline:    &analysis.EvaluationAlternative{Status: "AVAILABLE", Context: evalCtx, Plan: &analysis.EstimatedPlan{Summary: analysis.PlanSummary{TotalCost: 1000}}},
				Candidate:   &analysis.EvaluationAlternative{Status: "AVAILABLE", Context: evalCtx, Plan: &analysis.EstimatedPlan{Summary: analysis.PlanSummary{TotalCost: 500}}},
				Comparison:  &analysis.EvaluationComparison{Status: "COMPARABLE", Cost: &analysis.RelativeModelCost{ModelCostRatio: &ratio, ModelCostReductionPercent: &reduction}},
				Limitations: []analysis.Notice{restriction},
			}},
		},
	}

	ProjectProposalBenefits(r, catalog, evalID, func(*analysis.EvaluationReport) bool { return false })
	rec := r.Recommendations[0]
	if rec.Decision.Outcome != "ADVISE" {
		t.Fatalf("expected ADVISE, got %+v", rec.Decision)
	}
	if rec.Decision.Code != "FIRST_MATCH_CONDITIONAL_PROBE_EVIDENCE_MISSING" {
		t.Fatalf("expected restricted Decision.Code, got %q", rec.Decision.Code)
	}
	if rec.Decision.Message.Text == "" {
		t.Fatalf("expected non-empty downgraded Decision.Message")
	}
	if len(rec.Benefit.Limitations) != 1 || rec.Benefit.Limitations[0].Code != "FIRST_MATCH_CONDITIONAL_PROBE_EVIDENCE_MISSING" {
		t.Fatalf("expected evaluation limitations copied to Benefit.Limitations, got %+v", rec.Benefit.Limitations)
	}
	if len(rec.Limitations) != 1 || rec.Limitations[0].Code != "FIRST_MATCH_CONDITIONAL_PROBE_EVIDENCE_MISSING" {
		t.Fatalf("expected evaluation limitations copied to Limitations, got %+v", rec.Limitations)
	}
}

func TestProjectBenefitDoesNotStampPassedWhenReductionBelowThreshold(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	const evalID = "evaluation/v1/efficiency-pass"
	const policyID = "policy/v1/threshold"
	// Efficiency improvement = (1000/900 - 1)*100 = 11.11% >= 10%,
	// but cost reduction = (1 - 900/1000)*100 = 10% vs configured threshold 12%
	// (or 9.09% reduction for 10% efficiency improvement).
	ratio, reduction, threshold := 0.90909, 9.09, 10.0
	evalCtx := analysis.EvaluationContext{
		Provider: analysis.CostProviderMySQLInternal,
		Scope:    analysis.CostScopeWholeQuery,
		ModelIdentity: analysis.CostModelIdentity{
			Engine:   analysis.EngineMySQL,
			Provider: analysis.CostProviderMySQLInternal,
			Revision: "mysql-internal-v1",
			Unit:     "MODEL_COST",
		},
		AnalysisIdentity:        "mysql-what-if",
		LogicalQueryFingerprint: "q-eff",
		CatalogIdentity:         "cat-1",
		StatisticsIdentity:      "stats-1",
	}
	r := &analysis.AnalyzeResult{
		Context: analysis.AnalysisContext{Language: "en"},
		Recommendations: []analysis.Recommendation{{
			ID:   "rec-eff",
			Kind: "INDEX",
			Actions: []analysis.RecommendedAction{{
				ID:        "act-1",
				Kind:      "INDEX",
				Execution: analysis.ActionExecution{Availability: "AVAILABLE", SQL: "CREATE INDEX idx_a ON t(a)"},
			}},
			Decision: analysis.RecommendationDecision{
				Outcome: "RECOMMEND",
				Code:    "RECOMMENDATION_POLICY_PASSED",
			},
			Benefit:    analysis.RecommendationBenefit{Status: "QUALITATIVE"},
			Provenance: analysis.RecommendationProvenance{CandidateIDs: []string{"cand-1"}, EvaluationIDs: []string{evalID}},
		}},
		Assessment: analysis.AssessmentReport{
			Evidence: []analysis.EvidenceRecord{{
				ID:     policyID,
				Kind:   "POLICY_FACT",
				Policy: &analysis.PolicyFact{ID: policyID, MinimumImprovementPercent: &threshold},
			}},
			Evaluations: []analysis.EvaluationReport{{
				ID:     evalID,
				Kind:   "PHYSICAL_DESIGN",
				Status: "COMPLETE",
				Scenario: analysis.EvaluationScenario{
					Scope:        analysis.CostScopeWholeQuery,
					CandidateIDs: []string{"cand-1"},
					ActionIDs:    []string{"act-1"},
				},
				Decision: analysis.DecisionRecord{
					Evidence: []analysis.EvidenceRef{{Kind: "POLICY_FACT", ObjectID: policyID}},
				},
				Baseline:  &analysis.EvaluationAlternative{Status: "AVAILABLE", Context: evalCtx, Plan: &analysis.EstimatedPlan{Summary: analysis.PlanSummary{TotalCost: 1000}}},
				Candidate: &analysis.EvaluationAlternative{Status: "AVAILABLE", Context: evalCtx, Plan: &analysis.EstimatedPlan{Summary: analysis.PlanSummary{TotalCost: 909.09}}},
				Comparison: &analysis.EvaluationComparison{
					Status:  "COMPARABLE",
					Metrics: []analysis.MetricComparison{{Metric: "MODEL_COST", ReductionPercent: &reduction}},
					Cost:    &analysis.RelativeModelCost{ModelCostRatio: &ratio, ModelCostReductionPercent: &reduction},
				},
			}},
		},
	}

	ProjectProposalBenefits(r, catalog, evalID, func(*analysis.EvaluationReport) bool { return true })
	rec := r.Recommendations[0]
	if len(rec.Decision.PolicyChecks) != 0 {
		t.Fatalf("must not emit FAILED PolicyCheck when reduction < threshold: %+v", rec.Decision.PolicyChecks)
	}
	if rec.Decision.Code == "MODEL_BENEFIT_POLICY_PASSED" {
		t.Fatalf("must not stamp MODEL_BENEFIT_POLICY_PASSED when reduction < threshold")
	}
}
