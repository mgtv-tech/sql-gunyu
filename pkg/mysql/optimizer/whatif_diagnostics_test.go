package optimizer

import (
	"path/filepath"
	"testing"

	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
)

func TestWhatIfDiagnosticRefsRoundTripEnglish(t *testing.T) {
	samples := []struct {
		text string
		id   string
	}{
		{"cardinality confidence is based on table statistics and heuristic predicate estimates", "OptWhatIfCardinalityHeuristic"},
		{"table orders cardinality uses heuristic predicate estimates", "OptWhatIfTableCardinalityHeuristic"},
		{"non-equality JOIN predicate o.a>u.b uses heuristic selectivity", "OptWhatIfNonEqualityJoinSelectivity"},
		{"predicate DNF exceeded enumeration limits; predicate index paths were skipped conservatively", "OptWhatIfPredicateDNFLimit"},
		{"recursive CTE has no statically provable termination bound; cost is capped at cte_max_recursion_depth=1000", "OptWhatIfRecursiveCTENoBound"},
		{"partition missing is absent from metadata", "OptWhatIfPartitionAbsent"},
		{"candidate SUG_USER skipped: relation test.orders is unresolved or ambiguous", "OptWhatIfCandidateRelationSkipped"},
		{"candidate SUG_USER skipped: metadata for table orders is unavailable", "OptWhatIfCandidateMetadataSkipped"},
		{"candidate SUG_USER skipped: structured hint mutation is unavailable", "OptWhatIfCandidateHintSkipped"},
		{"candidate SUG_USER skipped: virtual index build failed", "OptWhatIfCandidateSkipped"},
		{"baseline join order differs at position 2: internal=orders MySQL=users", "OptWhatIfBaselineJoinOrderDiffers"},
		{"baseline JOIN algorithms differ: internal=[HASH] MySQL=[Nested loop]", "OptWhatIfBaselineJoinAlgorithmsDiffer"},
		{"cartesian JOIN without an ON predicate is not supported", "OptWhatIfCartesianJoinUnsupported"},
		{"statement type *parser.AlterTableStmt does not support connected whole-query what-if analysis", "OptWhatIfConnectedStatementUnsupported"},
		{"planner rejected this shape for a private reason", "OptWhatIfDiagnosticLiteral"},
		{"inner equijoin hash work assumes memory residency; hash coefficients, collisions and spill are not calibrated to runtime", "OptWhatIfInnerHashWork"},
		{"whole-query work uses existing operator coefficients; added materialization, deduplication and aggregation work is not calibrated to wall time", "OptWhatIfWholeQueryCoefficients"},
		{"selectivity uses available marginal statistics; uniformity, predicate independence, range and overlap fallbacks do not represent observed joint statistics", "OptWhatIfMarginalSelectivity"},
		{"derived materialization assumes memory residency; spill and row-width costs are not calibrated", "OptWhatIfDerivedMaterialization"},
		{"whole-query work does not yet model HAVING cardinality", "OptWhatIfHavingCardinality"},
	}
	for _, sample := range samples {
		ref := whatIfDiagnosticRef(sample.text)
		if ref == nil || ref.ID != sample.id {
			t.Fatalf("text %q id=%v, want %s", sample.text, ref, sample.id)
		}
		if got := RenderMessage(nil, "en", ref); got != sample.text {
			t.Fatalf("english render %q = %q", sample.text, got)
		}
	}
}

func TestRenderResultLocalizesWhatIfWarnings(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "common", "zh.toml")); err != nil {
		t.Fatalf("load common zh catalog: %v", err)
	}
	text := "cardinality confidence is based on table statistics and heuristic predicate estimates"
	result := &OptimizeResult{WhatIf: &WhatIfEvaluation{
		Warnings:    []string{text, "table orders cardinality uses heuristic predicate estimates"},
		Unsupported: []string{"partition missing is absent from metadata"},
	}}
	attachWhatIfDiagnosticRefs(nil, result.WhatIf)
	if result.WhatIf.Warnings[0] != text {
		t.Fatalf("english warning changed to %q", result.WhatIf.Warnings[0])
	}

	RenderResult(result, catalog, "zh-CN")
	if result.WhatIf.Warnings[0] != "基数置信度基于表统计信息和启发式谓词估算" {
		t.Fatalf("warnings[0]=%q", result.WhatIf.Warnings[0])
	}
	if result.WhatIf.Warnings[1] != "表 orders 的基数使用启发式谓词估算" {
		t.Fatalf("warnings[1]=%q", result.WhatIf.Warnings[1])
	}
	if result.WhatIf.Unsupported[0] != "元数据中不存在分区 missing" {
		t.Fatalf("unsupported[0]=%q", result.WhatIf.Unsupported[0])
	}
	hashResult := &OptimizeResult{WhatIf: &WhatIfEvaluation{Warnings: []string{"inner equijoin hash work assumes memory residency; hash coefficients, collisions and spill are not calibrated to runtime"}}}
	attachWhatIfDiagnosticRefs(nil, hashResult.WhatIf)
	RenderResult(hashResult, catalog, "zh-CN")
	if hashResult.WhatIf.Warnings[0] != "内连接哈希估算假设哈希表可以放在内存中；哈希系数、冲突和落盘代价尚未按实际运行校准。" {
		t.Fatalf("hash warning=%q", hashResult.WhatIf.Warnings[0])
	}
	if result.WhatIf.WarningRefs[0].ID != "OptWhatIfCardinalityHeuristic" {
		t.Fatalf("warning ref=%+v", result.WhatIf.WarningRefs[0])
	}
}

func TestWhatIfEvaluationPublishesCardinalityWarningRef(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"id": 100000, "user_id": 10000})
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE user_id = 42", map[string]*db.TableInfo{"orders": info})
	evaluation := evaluateIssueSuggestions(ctx, []*Issue{globalCostGoldenCreateIndexIssue("IDX_USER", "SUG_USER", "orders", "user_id")})
	if evaluation == nil || len(evaluation.Warnings) == 0 || len(evaluation.WarningRefs) != len(evaluation.Warnings) {
		t.Fatalf("warnings=%v refs=%v", evaluation.Warnings, evaluation.WarningRefs)
	}
	found := false
	for i, warning := range evaluation.Warnings {
		if warning != "cardinality confidence is based on table statistics and heuristic predicate estimates" {
			continue
		}
		found = true
		if evaluation.WarningRefs[i] == nil || evaluation.WarningRefs[i].ID != "OptWhatIfCardinalityHeuristic" {
			t.Fatalf("warning ref=%+v", evaluation.WarningRefs[i])
		}
	}
	if !found {
		t.Fatalf("cardinality warning missing: %v", evaluation.Warnings)
	}
}

func TestNotEvaluableWhatIfReasonKeepsDiagnosticRef(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"id": 100000, "tenant_id": 1000})
	addGlobalCostRangePartitions(info)
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders PARTITION(missing) WHERE tenant_id = 42", map[string]*db.TableInfo{"orders": info})
	evaluation := evaluateIssueSuggestions(ctx, []*Issue{globalCostGoldenCreateIndexIssue("IDX_TENANT", "SUG_TENANT", "orders", "tenant_id")})
	if evaluation == nil || evaluation.CandidateOutcome == nil || len(evaluation.CandidateOutcome.Reasons) == 0 {
		t.Fatalf("evaluation=%+v", evaluation)
	}
	reason := evaluation.CandidateOutcome.Reasons[0]
	if reason.Message != "partition missing is absent from metadata" {
		t.Fatalf("reason=%q", reason.Message)
	}
	if reason.MessageRef == nil || reason.MessageRef.ID != "OptWhatIfPartitionAbsent" {
		t.Fatalf("reason ref=%+v", reason.MessageRef)
	}
}
