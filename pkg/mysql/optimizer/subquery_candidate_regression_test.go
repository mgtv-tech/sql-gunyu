package optimizer

import (
	"math"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
)

func membershipCandidateContext(t *testing.T, membership string) (*AnalyzeContext, *explain.VirtualTable, *db.TableInfo) {
	t.Helper()
	ctx := joinCoordinationContext(t, "SELECT o.id FROM orders o WHERE o.amount > 25 AND o.user_id IN ("+membership+")", map[string]joinCoordTable{
		"orders": {columns: []string{"id", "user_id", "amount"}, rows: 300000, indexes: map[string][]string{"idx_user": {"user_id"}}},
		"users":  {columns: []string{"id"}, rows: 5000},
	}, map[string]explain.ExplainTableAccess{"orders": {AccessType: "ALL", RowsExaminedPerScan: 300000}})
	info := ctx.TableInfos[tableKey("orders")]
	info.Stats = mockIndexCandidateTableInfo("orders", 300000, map[string]int64{"id": 300000, "user_id": 5000, "amount": 100}).Stats
	return ctx, ctx.AllPhyTables[0], info
}

func TestSubqueryMembershipDefersLocalCostRejection(t *testing.T) {
	for _, tc := range []struct {
		name, membership string
		subquery         bool
	}{
		{"subquery", "SELECT id FROM users", true},
		{"constant_list", "1, 2, 3, 4, 5", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, pt, info := membershipCandidateContext(t, tc.membership)
			conj := pt.WhereDNF.Conjuncts[0]
			idx := info.GetVirtualIndexes()[0]
			ci := buildCandidateIndexFromVirtualIndex(idx, conj, "orders", pt)
			selectivity := cost.FastEstimateSelectivityForCandidate(nil, ci, info)
			want := 0.001
			if tc.subquery {
				want = 1
			}
			if selectivity != want {
				t.Errorf("selectivity = %v, want %v; subquery cardinality must not use a five-value list", selectivity, want)
			}
			cc, _ := classifyColumnsFromConjunct(conj, pt, info, "orders", "en", nil, ctx.OptimizationConfig)
			if tc.subquery && len(cc.inCols) != 1 {
				t.Error("low distinct ratio discarded the subquery lookup column")
			}
			if tc.subquery {
				generated := buildCandidateIndexColumns([]string{"user_id", "amount"}, cc)
				if got := cost.FastEstimateSelectivityForCandidate(nil, generated, info); got != 1 {
					t.Errorf("generated subquery index used local selectivity %v", got)
				}
			}
			candidate := &candidateIndex{columnNames: []string{"amount"}, sourceCNFIdxs: []int{0}, fastCost: 1e12}
			if got := quickValidateCandidate(&AdvisorContext{AnalyzeContext: ctx}, candidate, []*explain.Conjunct{conj}, info.GetVirtualIndexes(), pt, info); got != tc.subquery {
				t.Errorf("retained = %v, want %v", got, tc.subquery)
			}
			candidate.columnNames = []string{"user_id"}
			if quickValidateCandidate(&AdvisorContext{AnalyzeContext: ctx}, candidate, []*explain.Conjunct{conj}, info.GetVirtualIndexes(), pt, info) {
				t.Error("existing-index duplicate was retained")
			}
		})
	}
}

func TestNestedJoinGeneratesPriceLookupCandidate(t *testing.T) {
	sql := "SELECT COUNT(*) FROM orders o WHERE o.note LIKE '%6%' AND o.amount > 25 AND o.user_id IN (SELECT i.sku_id FROM order_items i JOIN orders x ON x.user_id = i.sku_id WHERE i.price BETWEEN 18 AND 33 AND x.amount > 50 AND x.note LIKE '%1%')"
	ctx := joinCoordinationContext(t, sql, map[string]joinCoordTable{
		"orders":      {columns: []string{"id", "user_id", "amount", "note"}, rows: 300000, indexes: map[string][]string{"idx_user": {"user_id"}}},
		"order_items": {columns: []string{"id", "order_id", "sku_id", "price"}, rows: 800000, indexes: map[string][]string{"idx_order": {"order_id"}}},
	}, map[string]explain.ExplainTableAccess{
		"orders":      {AccessType: "ALL", RowsExaminedPerScan: 300000},
		"order_items": {AccessType: "ALL", RowsExaminedPerScan: 800000},
	})
	for _, pt := range ctx.AllPhyTables {
		if pt.GetAsNameL() == "x" {
			pt.TableAccess.AccessType = "ref"
			pt.TableAccess.RawKey = "idx_user"
			pt.TableAccess.RowsExaminedPerScan = 59
		}
	}
	for name, columns := range map[string]map[string]int64{
		"orders":      {"id": 300000, "user_id": 5000, "amount": 100, "note": 300000},
		"order_items": {"id": 800000, "order_id": 300000, "sku_id": 2000, "price": 50},
	} {
		info := ctx.TableInfos[tableKey(name)]
		statistics := globalCostTableInfo(name, info.Meta.Rows, columns)
		info.Stats, info.PageConfig = statistics.Stats, statistics.PageConfig
	}
	issues := (&TableIndexRule{}).Analyze(ctx).Issues
	found := false
	for _, issue := range issues {
		if issue.Table != "order_items" {
			continue
		}
		for _, suggestion := range issue.Suggestions {
			if len(suggestion.IndexColumns) >= 2 && suggestion.IndexColumns[0] == "price" && suggestion.IndexColumns[1] == "sku_id" {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("nested price filter and lookup key did not generate a composite candidate")
	}
	ctx.DBCtx = nil
	evaluation := evaluateIssueSuggestions(ctx, issues)
	if evaluation == nil || evaluation.Status != StatusEvaluatedImproved {
		t.Fatalf("nested query did not reach an improved whole-query evaluation: %+v", evaluation)
	}
	if math.IsNaN(evaluation.Candidate.TotalCost) || math.IsInf(evaluation.Candidate.TotalCost, 0) || evaluation.Candidate.TotalCost <= 0 || evaluation.Candidate.TotalCost >= evaluation.Baseline.TotalCost {
		t.Fatal("invalid model comparison")
	}
	if evaluation.Candidate.OutputRows != evaluation.Baseline.OutputRows {
		t.Fatal("physical design changed logical output rows")
	}
	if evaluation.Baseline.OutputRows != 1 {
		t.Fatal("COUNT must aggregate after the nested membership filter")
	}
	retainWhatIfSelectedIndexSuggestions(issues, evaluation)
	report := BuildPublicReport(&OptimizeResult{SQL: sql, Database: "test", Language: "en", Status: AnalysisStatusComplete, Issues: issues, WhatIf: evaluation, TablesAnalyzed: extractRelationRefs(ctx)}, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(report.Recommendations) == 0 {
		t.Fatal("evaluated nested candidates were lost in the public report")
	}
}

func TestSubqueryProbeIsNotRejectedBySingleScanThreshold(t *testing.T) {
	ctx, pt, info := membershipCandidateContext(t, "1, 2, 3")
	pt.QueryBlockID = 2
	pt.TableAccess.RowsExaminedPerScan = 59
	handleOptimizationScenario(&AdvisorContext{AnalyzeContext: ctx}, pt, info, pt.WhereDNF.Conjuncts, info.GetVirtualIndexes())
	for _, reason := range ctx.CandidateReasons {
		if reason.Code == "SCAN_BELOW_ROWS_THRESHOLD" {
			t.Fatal("a repeated subquery probe was treated as whole-query work")
		}
	}
}
