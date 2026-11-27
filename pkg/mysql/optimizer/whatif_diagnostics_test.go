package optimizer

import (
	"path/filepath"
	"strings"
	"testing"

	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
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
		{"Target-session semijoin settings are missing or inconsistent. EXISTS comparisons include only strategies with confirmed eligibility.", "OptWhatIfExistsSession"},
		{"ordered EXISTS estimates an unmeasured outer prefix from the complete census, assuming uniformly distributed hits within the remaining interval", "OptWhatIfExistsPrefixEstimate"},
		{"ordered EXISTS inner lookup work is estimated because the access path does not establish the observed witness order", "OptWhatIfExistsLookupEstimate"},
		{"A competing Duplicate Weedout could cost less within its temporary-table cost interval. Ranking uses the conservative upper estimate.", "OptWhatIfWeedoutRanking"},
		{"Duplicate Weedout is priced at the upper end of its temporary-table cost interval. The session budget, key width or distinct population is uncertain.", "OptWhatIfWeedoutCostInterval"},
		{"ordered EXISTS uses the known outer rank and estimates its inner work from the full census", "OptWhatIfExistsLookupAverage"},
		{"whole-query work cannot combine an EXISTS result inside this Boolean expression", "OptWhatIfExistsBooleanContext"},
		{"parameterized EXISTS probe search truncated at nesting depth budget", "OptWhatIfExistsProbeDepthTruncated"},
		{"materialized membership uses observed build counts and in-memory temporary key costs", "OptWhatIfMaterializedCensus"},
		{"ordered EXISTS prefix work assumes independent matches along the driving key; skew and joint probe selectivity are uncalibrated", "OptWhatIfParameterizedExistsIndependent"},
		{"nested EXISTS driver bounds leaf probes using same-snapshot build counts and estimates outer lookups separately", "OptWhatIfNestedExistsDriverBuild"},
		{"nested EXISTS driver estimates input work from marginal filter frequencies and uses the observed count of surviving outer identities", "OptWhatIfNestedExistsDriverObserved"},
		{"nested EXISTS driver uses marginal filter frequencies and an upper estimate of distinct surviving outer rows", "OptWhatIfNestedExistsDriverMarginal"},
		{"whole-query work does not model a constant EXISTS inside this Boolean expression", "OptWhatIfConstantExistsBooleanContext"},
		{"whole-query EXISTS requires bound LIMIT and OFFSET values for its input binding", "OptWhatIfExistsBoundLimitOffset"},
		{"whole-query EXISTS requires the post-OFFSET witness count for its input binding", "OptWhatIfExistsPostOffsetWitness"},
		{"whole-query EXISTS cannot evaluate this tableless WHERE predicate", "OptWhatIfExistsTablelessWhere"},
		{"whole-query work cannot bind the set operation inside this EXISTS predicate", "OptWhatIfExistsSetOperation"},
		{"whole-query ORDER BY comparison requires existing index key directions or prefix lengths and an ordered access method", "OptWhatIfOrderByIndexOrderEvidence"},
		{"whole-query SELECT-list probes require one physical inner table and equality correlation", "OptWhatIfSelectListProbeSingleTable"},
		{"whole-query SELECT-list probes do not yet model grouped, distinct, window or found-rows inner queries", "OptWhatIfSelectListProbeInnerModifiers"},
		{"whole-query SELECT-list probes require a known inner LIMIT and OFFSET", "OptWhatIfSelectListProbeLimitOffset"},
		{"whole-query SELECT-list probes require direct scalar projections", "OptWhatIfSelectListProbeDirectProjection"},
		{"whole-query work does not yet model SELECT-list probes with outer grouping, deduplication or windows", "OptWhatIfSelectListProbeOuterModifiers"},
		{"whole-query SELECT-list probes require outer ORDER BY on input columns", "OptWhatIfSelectListProbeOrderInput"},
		{"whole-query work does not yet model HAVING cardinality", "OptWhatIfHavingCardinality"},
		{"invalid estimates or logical output cardinality changed", "OptWhatIfInvalidEstimateOrCardinality"},
		{"candidate search incomplete: budget 128 or context cancellation", "OptWhatIfCandidateSearchIncomplete"},
		{"producer work is excluded from the model root; whole-query recommendation comparison is unavailable", "OptWhatIfProducerWorkExcluded"},
		{"WHERE subquery could not be optimized", "OptWhatIfUnsupportedSubqueryOptimize"},
		{"SELECT subquery could not be optimized", "OptWhatIfUnsupportedSubqueryOptimize"},
		{"partition predicate could not be safely mapped to metadata boundaries", "OptWhatIfPartitionPredicateUnmapped"},
		{"NOT IN outer operand is nullable; rows with NULL outer values evaluate to UNKNOWN and are discarded by WHERE", "OptWhatIfNotInOuterNullable"},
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
		Warnings:    []string{text, "table orders cardinality uses heuristic predicate estimates", OptWhatIfExistsSession.Other},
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
	if result.WhatIf.Warnings[2] != "目标会话的半连接开关信息缺失或不一致。EXISTS 比较只纳入已确认可用的策略。" {
		t.Fatalf("missing eligibility warning=%q", result.WhatIf.Warnings[2])
	}
	for _, tc := range []struct{ warning, translated string }{
		{OptWhatIfExistsPrefixEstimate.Other, "有序 EXISTS 根据全域普查估算需要读取的外层行数，假设命中在未观测区间内均匀分布。"},
		{OptWhatIfExistsLookupEstimate.Other, "当前访问路径无法证明与普查具有相同的首个匹配顺序，有序 EXISTS 的内层探测工作量采用估算值。"},
		{OptWhatIfWeedoutRanking.Other, "另一条 Duplicate Weedout 路径在其临时表成本区间内可能更便宜。当前比较采用保守上界。"},
		{OptWhatIfWeedoutCostInterval.Other, "会话临时表预算、键宽或去重键数存在不确定性。Duplicate Weedout 按临时表成本区间的上界计价。"},
		{OptWhatIfExistsLookupAverage.Other, "有序 EXISTS 使用已知的外层命中位置，按全域普查的平均值估算这段前缀的内层工作量。"},
		{OptWhatIfNotInOuterNullable.Other, "NOT IN 外层操作数可为空；外层值为 NULL 的行会求值为 UNKNOWN 并被 WHERE 丢弃"},
	} {
		ref := whatIfDiagnosticRef(tc.warning)
		if got := RenderMessage(catalog, "zh-CN", ref); got != tc.translated {
			t.Fatalf("warning %q translated to %q, want %q", tc.warning, got, tc.translated)
		}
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

func TestWhatIfNewDiagnosticsLocalizeForZhAndRequestLanguageOverride(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "common", "zh.toml")); err != nil {
		t.Fatalf("load common zh catalog: %v", err)
	}

	cases := []struct {
		id         string
		english    string
		wantSubstr string
	}{
		{"OptWhatIfExistsProbeDepthTruncated", OptWhatIfExistsProbeDepthTruncated.Other, "嵌套深度预算"},
		{"OptWhatIfMaterializedCensus", OptWhatIfMaterializedCensus.Other, "物化成员检查"},
		{"OptWhatIfParameterizedExistsIndependent", OptWhatIfParameterizedExistsIndependent.Other, "驱动键的匹配相互独立"},
		{"OptWhatIfNestedExistsDriverBuild", OptWhatIfNestedExistsDriverBuild.Other, "同快照构建计数"},
		{"OptWhatIfNestedExistsDriverObserved", OptWhatIfNestedExistsDriverObserved.Other, "外层存活键计数"},
		{"OptWhatIfNestedExistsDriverMarginal", OptWhatIfNestedExistsDriverMarginal.Other, "外层存活去重行数"},
		{"OptWhatIfConstantExistsBooleanContext", OptWhatIfConstantExistsBooleanContext.Other, "常量 EXISTS"},
		{"OptWhatIfExistsBoundLimitOffset", OptWhatIfExistsBoundLimitOffset.Other, "LIMIT 和 OFFSET 常量值"},
		{"OptWhatIfExistsPostOffsetWitness", OptWhatIfExistsPostOffsetWitness.Other, "OFFSET 之后的匹配行数"},
		{"OptWhatIfExistsTablelessWhere", OptWhatIfExistsTablelessWhere.Other, "无表 WHERE 谓词"},
		{"OptWhatIfExistsSetOperation", OptWhatIfExistsSetOperation.Other, "集合运算"},
		{"OptWhatIfOrderByIndexOrderEvidence", OptWhatIfOrderByIndexOrderEvidence.Other, "键方向或前缀长度"},
		{"OptWhatIfSelectListProbeSingleTable", OptWhatIfSelectListProbeSingleTable.Other, "单张物理表"},
		{"OptWhatIfSelectListProbeInnerModifiers", OptWhatIfSelectListProbeInnerModifiers.Other, "内层查询"},
		{"OptWhatIfSelectListProbeLimitOffset", OptWhatIfSelectListProbeLimitOffset.Other, "已知的 LIMIT 和 OFFSET"},
		{"OptWhatIfSelectListProbeDirectProjection", OptWhatIfSelectListProbeDirectProjection.Other, "直接标量投影"},
		{"OptWhatIfSelectListProbeOuterModifiers", OptWhatIfSelectListProbeOuterModifiers.Other, "外层含分组"},
		{"OptWhatIfSelectListProbeOrderInput", OptWhatIfSelectListProbeOrderInput.Other, "外层 ORDER BY"},
		{"OptWhatIfInvalidEstimateOrCardinality", OptWhatIfInvalidEstimateOrCardinality.Other, "逻辑输出行数"},
		{"OptWhatIfCandidateSearchIncomplete", "candidate search incomplete: budget 128 or context cancellation", "预算上限 128"},
		{"OptWhatIfProducerWorkExcluded", OptWhatIfProducerWorkExcluded.Other, "生产者工作量"},
		{"OptWhatIfUnsupportedSubqueryOptimize", "WHERE subquery could not be optimized", "无法优化 WHERE 子查询"},
		{"OptWhatIfUnsupportedSubqueryOptimize", "SELECT subquery could not be optimized", "无法优化 SELECT 子查询"},
		{"OptWhatIfPartitionPredicateUnmapped", OptWhatIfPartitionPredicateUnmapped.Other, "元数据边界"},
	}

	warnings := make([]string, 0, len(cases))
	for _, tc := range cases {
		warnings = append(warnings, tc.english)
	}

	// Request-level Chinese override ("zh") must translate all diagnostics directly.
	zhEval := &WhatIfEvaluation{Warnings: append([]string(nil), warnings...)}
	attachWhatIfDiagnosticRefs(&AnalyzeContext{Language: "zh", Catalog: catalog}, zhEval)
	for i, tc := range cases {
		if zhEval.WarningRefs[i] == nil || zhEval.WarningRefs[i].ID != tc.id {
			t.Fatalf("case %d ref=%+v, want %s", i, zhEval.WarningRefs[i], tc.id)
		}
		if zhEval.Warnings[i] == tc.english {
			t.Fatalf("case %s leaked English under Language=zh: %q", tc.id, zhEval.Warnings[i])
		}
		if got := zhEval.Warnings[i]; !strings.Contains(got, tc.wantSubstr) {
			t.Fatalf("case %s zh=%q, want substring %q", tc.id, got, tc.wantSubstr)
		}
	}

	// Request-level English override ("en") keeps exact English messages.
	enEval := &WhatIfEvaluation{Unsupported: append([]string(nil), warnings...)}
	attachWhatIfDiagnosticRefs(&AnalyzeContext{Language: "en", Catalog: catalog}, enEval)
	for i, tc := range cases {
		if enEval.UnsupportedRefs[i] == nil || enEval.UnsupportedRefs[i].ID != tc.id {
			t.Fatalf("case %d unsupported ref=%+v, want %s", i, enEval.UnsupportedRefs[i], tc.id)
		}
		if enEval.Unsupported[i] != tc.english {
			t.Fatalf("case %s en=%q, want %q", tc.id, enEval.Unsupported[i], tc.english)
		}
	}
}
