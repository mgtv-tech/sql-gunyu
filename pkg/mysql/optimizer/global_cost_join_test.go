package optimizer

import (
	"context"
	"math"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"

	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
)

func TestInternalWhatIfCreateIndexPropertiesRandomized(t *testing.T) {
	rng := rand.New(rand.NewSource(20260711))
	for iteration := 0; iteration < 60; iteration++ {
		rows := int64(10000 + rng.Intn(990000))
		ndv := int64(2 + rng.Intn(int(rows-1)))
		info := globalCostTableInfo("orders", rows, map[string]int64{"user_id": ndv})
		infos := map[string]*db.TableInfo{"orders": info}
		ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE user_id = 42", infos)
		logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
		if err != nil {
			t.Fatalf("iteration %d: %v", iteration, err)
		}
		backend := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos))
		baseline := cost.NewPhysicalDesign(keyedTableInfos(infos))
		before, err := backend.Optimize(context.Background(), logical, baseline, cost.DefaultGlobalOptimizeOptions())
		if err != nil || before == nil || !before.Valid {
			t.Fatalf("iteration %d before=%#v err=%v", iteration, before, err)
		}
		index, err := info.BuildVirtualIndex("orders", []string{"user_id"}, false)
		if err != nil {
			t.Fatalf("iteration %d: %v", iteration, err)
		}
		candidate := baseline.Clone()
		candidate.Tables[tableKey("orders")].AddedIndexes = append(candidate.Tables[tableKey("orders")].AddedIndexes, index)
		after, err := backend.Optimize(context.Background(), logical, candidate, cost.DefaultGlobalOptimizeOptions())
		if err != nil || after == nil || !after.Valid {
			t.Fatalf("iteration %d after=%#v err=%v", iteration, after, err)
		}
		if after.TotalCost > before.TotalCost+1e-9 {
			t.Fatalf("iteration %d CREATE INDEX invariant: rows=%d ndv=%d before=%v after=%v",
				iteration, rows, ndv, before.TotalCost, after.TotalCost)
		}
		if after.OutputRows != before.OutputRows {
			t.Fatalf("iteration %d logical rows changed: before=%d after=%d", iteration, before.OutputRows, after.OutputRows)
		}
	}
}

func TestInternalWhatIfJoinCreateIndexPropertiesRandomized(t *testing.T) {
	rng := rand.New(rand.NewSource(20260712))
	for iteration := 0; iteration < 30; iteration++ {
		userRows := int64(10 + rng.Intn(9990))
		orderRows := userRows * int64(10+rng.Intn(200))
		infos := map[string]*db.TableInfo{
			"users":  globalCostTableInfo("users", userRows, map[string]int64{"id": userRows}),
			"orders": globalCostTableInfo("orders", orderRows, map[string]int64{"user_id": userRows}),
		}
		ctx := buildGlobalCostContext(t, "SELECT u.id FROM users u JOIN orders o ON u.id = o.user_id", infos)
		logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
		if err != nil {
			t.Fatalf("iteration %d: %v", iteration, err)
		}
		backend := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos))
		baseline := cost.NewPhysicalDesign(keyedTableInfos(infos))
		before, err := backend.Optimize(context.Background(), logical, baseline, cost.DefaultGlobalOptimizeOptions())
		if err != nil || before == nil || !before.Valid {
			t.Fatalf("iteration %d before=%#v err=%v", iteration, before, err)
		}
		index, err := infos["orders"].BuildVirtualIndex("orders", []string{"user_id"}, false)
		if err != nil {
			t.Fatal(err)
		}
		candidate := baseline.Clone()
		candidate.Tables[tableKey("orders")].AddedIndexes = append(candidate.Tables[tableKey("orders")].AddedIndexes, index)
		after, err := backend.Optimize(context.Background(), logical, candidate, cost.DefaultGlobalOptimizeOptions())
		if err != nil || after == nil || !after.Valid {
			t.Fatalf("iteration %d after=%#v err=%v", iteration, after, err)
		}
		if after.TotalCost > before.TotalCost+1e-9 || after.OutputRows != before.OutputRows {
			t.Fatalf("iteration %d rows users/orders=%d/%d before=%v/%d after=%v/%d",
				iteration, userRows, orderRows, before.TotalCost, before.OutputRows, after.TotalCost, after.OutputRows)
		}
	}
}

func TestComputeWhatIfEvaluationNoCandidateIsExplicit(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000})
	info.CreateTableSQL = "CREATE TABLE `orders` (`id` bigint NOT NULL, `user_id` bigint NOT NULL)"
	ctx := buildGlobalCostContext(t, "SELECT user_id FROM orders WHERE user_id = 42", map[string]*db.TableInfo{"orders": info})
	evaluation := evaluateIssueSuggestions(ctx, nil)
	if evaluation == nil || evaluation.Status != StatusNotEvaluableNoCandidate {
		t.Fatalf("what-if = %#v, want explicit no-candidate status", evaluation)
	}
	if evaluation.Baseline.TotalCost != 0 {
		t.Fatalf("not-evaluable what-if mixed native costs: %#v", evaluation)
	}
	if evaluation.CandidateOutcome == nil || evaluation.CandidateOutcome.PrimaryDisposition != CandidateDispositionNoOpportunity {
		t.Fatalf("candidate outcome = %#v, want explicit no-opportunity explanation", evaluation.CandidateOutcome)
	}
	if len(evaluation.CandidateOutcome.Reasons) != 1 || evaluation.CandidateOutcome.Reasons[0].Code != "NO_INDEXABLE_CANDIDATE" {
		t.Fatalf("candidate reasons = %#v, want NO_INDEXABLE_CANDIDATE", evaluation.CandidateOutcome.Reasons)
	}
	if len(evaluation.CandidateOutcome.Relations) != 1 {
		t.Fatalf("candidate relation evidence = %#v, want one relation", evaluation.CandidateOutcome.Relations)
	}
	relation := evaluation.CandidateOutcome.Relations[0]
	if relation.Table != "orders" || relation.TableStructure == nil || relation.TableStructure.CreateTableSQL == "" {
		t.Fatalf("candidate relation structure = %#v, want orders DDL", relation)
	}
	if relation.Statistics.TableRows != 100000 || relation.Statistics.Status != "AVAILABLE" {
		t.Fatalf("candidate relation statistics = %#v, want available table statistics", relation.Statistics)
	}
	if len(relation.Columns) != 1 || relation.Columns[0].Column != "user_id" || math.Abs(relation.Columns[0].Selectivity-0.1) > 1e-9 {
		t.Fatalf("candidate column evidence = %#v, want user_id selectivity 0.1", relation.Columns)
	}
}

func TestComputeWhatIfEvaluationRelationAmbiguityHasCandidateOutcome(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000})
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE user_id = 42", map[string]*db.TableInfo{"orders": info})
	ctx.Unsupported = append(ctx.Unsupported, Diagnostic{
		Code:    "EXPLAIN_RELATION_AMBIGUOUS",
		Message: "native EXPLAIN relation cannot be mapped uniquely",
	})

	evaluation := evaluateIssueSuggestions(ctx, nil)
	if evaluation == nil || evaluation.Status != StatusNotEvaluableRelationAmbiguous || evaluation.CandidateOutcome == nil {
		t.Fatalf("evaluation = %#v, want relation-ambiguous candidate outcome", evaluation)
	}
	outcome := evaluation.CandidateOutcome
	if outcome.Decision != CandidateDecisionNotEvaluable ||
		outcome.PrimaryDisposition != CandidateDispositionInsufficientEvidence ||
		outcome.SummaryCode != "CANDIDATE_EVIDENCE_MISSING" {
		t.Fatalf("candidate outcome = %#v, want stable insufficient-evidence decision", outcome)
	}
	if len(outcome.Reasons) != 1 || outcome.Reasons[0].Code != "RELATION_UNRESOLVED" {
		t.Fatalf("candidate reasons = %#v, want RELATION_UNRESOLVED", outcome.Reasons)
	}
}

func TestComputeWhatIfEvaluationExplainsExistingIndexCoveredCandidate(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000})
	addGlobalCostExistingIndex(info, "idx_orders_user_id", []string{"user_id"}, 10000)
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE user_id = 42", map[string]*db.TableInfo{"orders": info})
	issues := []*Issue{{
		ID: "IDX001", Rule: "table_index", Category: IssueCategoryIndex, Table: "orders",
		Suggestions: []*Suggestion{{
			ID: "SUG001", Table: "orders", IndexColumns: []string{"user_id"},
			Actions: []*SugAction{{Type: SugCreateIndex}},
		}},
	}}

	evaluation := evaluateIssueSuggestions(ctx, issues)
	if evaluation == nil || evaluation.Status != StatusNotEvaluableNoCandidate || evaluation.CandidateOutcome == nil {
		t.Fatalf("evaluation = %#v, want explained no-candidate result", evaluation)
	}
	if evaluation.CandidateOutcome.PrimaryDisposition != CandidateDispositionNoOpportunity {
		t.Fatalf("disposition = %s, want %s", evaluation.CandidateOutcome.PrimaryDisposition, CandidateDispositionNoOpportunity)
	}
	found := false
	for _, reason := range evaluation.CandidateOutcome.Reasons {
		if reason.Code == "EXISTING_INDEX_COVERS" && reason.Table == "orders" && reason.ExistingIndex == "idx_orders_user_id" {
			found = true
		}
	}
	if !found {
		t.Fatalf("reasons = %#v, want EXISTING_INDEX_COVERS", evaluation.CandidateOutcome.Reasons)
	}
}

func TestHandleOptimizationScenarioRecordsExistingIndexCoverage(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000})
	addGlobalCostExistingIndex(info, "idx_orders_user_id", []string{"user_id"}, 10000)
	ctx := buildGlobalCostContext(t, "SELECT user_id FROM orders WHERE user_id = 42", map[string]*db.TableInfo{"orders": info})
	tables := ctx.physicalTables()
	if len(tables) != 1 || tables[0].WhereDNF == nil {
		t.Fatalf("physical tables = %#v, want one table with predicates", tables)
	}
	pt := tables[0]
	exploration := handleOptimizationScenario(&AdvisorContext{AnalyzeContext: ctx}, pt, info, pt.WhereDNF.Conjuncts, info.GetVirtualIndexes())
	if len(exploration.Issues) != 0 || len(exploration.Opportunities) != 0 {
		t.Fatalf("issues = %#v, want existing index to avoid a new suggestion", exploration)
	}
	if len(ctx.CandidateReasons) != 1 {
		t.Fatalf("candidate reasons = %#v, want one terminal explanation", ctx.CandidateReasons)
	}
	if ctx.CandidateFunnel.OpportunitiesFound != 1 || ctx.CandidateFunnel.CandidatesGenerated != 1 {
		t.Fatalf("candidate funnel = %#v, want one generated candidate", ctx.CandidateFunnel)
	}
	reason := ctx.CandidateReasons[0]
	if reason.Code != "EXISTING_INDEX_COVERS" || reason.ExistingIndex != "idx_orders_user_id" ||
		len(reason.Columns) != 1 || reason.Columns[0] != "user_id" {
		t.Fatalf("candidate reason = %#v, want existing-index evidence", reason)
	}
	evaluation := computeWhatIfEvaluation(ctx, collectEvaluationInputs(exploration.Issues, exploration.Opportunities))
	if evaluation == nil || evaluation.CandidateOutcome == nil || evaluation.CandidateOutcome.Counts.CandidatesGenerated != 1 ||
		evaluation.CandidateOutcome.Counts.CandidatesSubmitted != 0 {
		t.Fatalf("candidate outcome counts = %#v, want generated=1 submitted=0", evaluation)
	}
}

func TestComputeWhatIfEvaluationLocalizesNoCandidateReason(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000})
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE user_id = 42", map[string]*db.TableInfo{"orders": info})
	ctx.Language = "zh"
	ctx.Catalog = sqli18n.NewCatalog()
	if err := ctx.Catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "common", "zh.toml")); err != nil {
		t.Fatalf("load common zh catalog: %v", err)
	}
	evaluation := evaluateIssueSuggestions(ctx, nil)
	if evaluation == nil || evaluation.CandidateOutcome == nil || len(evaluation.CandidateOutcome.Reasons) != 1 {
		t.Fatalf("candidate outcome = %#v", evaluation)
	}
	if message := evaluation.CandidateOutcome.Reasons[0].Message; !strings.Contains(message, "索引") {
		t.Fatalf("localized message = %q, want Chinese index explanation", message)
	}
}

func TestComputeWhatIfEvaluationOuterJoinUsingIsEvaluated(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"id": 100000, "user_id": 10000}),
		"users":  globalCostTableInfo("users", 10000, map[string]int64{"id": 10000}),
	}
	ctx := buildGlobalCostContext(t, "SELECT orders.id FROM orders LEFT JOIN users USING(id) WHERE orders.user_id = 42", infos)
	issues := []*Issue{{ID: "IDX001", Suggestions: []*Suggestion{{
		ID: "SUG001", Table: "orders", IndexColumns: []string{"user_id"}, Actions: []*SugAction{{Type: SugCreateIndex}},
	}}}}
	comparison := evaluateIssueSuggestions(ctx, issues)
	if comparison == nil || comparison.Status != StatusEvaluatedImproved {
		t.Fatalf("comparison = %#v, want evaluated USING OUTER JOIN", comparison)
	}
	if len(comparison.Unsupported) != 0 || len(comparison.UsedSuggestedIndexes) != 1 {
		t.Fatalf("unsupported=%v used=%v", comparison.Unsupported, comparison.UsedSuggestedIndexes)
	}
}

func TestComputeWhatIfEvaluationLeftJoinUsesInnerLookupIndex(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users":  globalCostTableInfo("users", 100, map[string]int64{"id": 100}),
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000}),
	}
	ctx := buildGlobalCostContext(t, `
		SELECT u.id
		FROM users u
		LEFT JOIN orders o ON u.id = o.user_id`, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	backend := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos))
	baseline := cost.NewPhysicalDesign(keyedTableInfos(infos))
	before, err := backend.Optimize(context.Background(), logical, baseline, cost.DefaultGlobalOptimizeOptions())
	if err != nil || before == nil || !before.Valid {
		t.Fatalf("before=%#v err=%v", before, err)
	}
	beforeJoin := findPlanNode(before.Root, cost.PlanLeftOuterJoin)
	if beforeJoin == nil || beforeJoin.Details["algorithm"] != "HASH_JOIN" {
		t.Fatalf("baseline LEFT JOIN should use hash join: %#v", beforeJoin)
	}
	if before.OutputRows < 100 {
		t.Fatalf("LEFT JOIN output %d is below preserved side", before.OutputRows)
	}

	candidate := baseline.Clone()
	index, _ := infos["orders"].BuildVirtualIndex("orders", []string{"user_id"}, false)
	candidate.Tables[tableKey("orders")].AddedIndexes = append(candidate.Tables[tableKey("orders")].AddedIndexes, index)
	after, err := backend.Optimize(context.Background(), logical, candidate, cost.DefaultGlobalOptimizeOptions())
	if err != nil || after == nil || !after.Valid {
		t.Fatalf("after=%#v err=%v", after, err)
	}
	afterJoin := findPlanNode(after.Root, cost.PlanLeftOuterJoin)
	if afterJoin == nil || afterJoin.Details["algorithm"] != "BKA" || !planHasOperator(after.Root, cost.PlanMultiRangeRead) {
		t.Fatalf("indexed LEFT JOIN should use BKA/MRR: %#v", afterJoin)
	}
	if after.OutputRows != before.OutputRows || after.TotalCost >= before.TotalCost {
		t.Fatalf("before cost/rows=%f/%d after=%f/%d", before.TotalCost, before.OutputRows, after.TotalCost, after.OutputRows)
	}

	issues := []*Issue{{ID: "IDX_LEFT_JOIN", Suggestions: []*Suggestion{{
		ID: "SUG_LEFT_JOIN_USER", Table: "orders", IndexColumns: []string{"user_id"}, Actions: []*SugAction{{Type: SugCreateIndex}},
	}}}}
	comparison := evaluateIssueSuggestions(ctx, issues)
	if comparison == nil || comparison.Status != StatusEvaluatedImproved || len(comparison.UsedSuggestedIndexes) != 1 {
		t.Fatalf("comparison=%#v, want improved LEFT JOIN", comparison)
	}
}

func TestInternalWhatIfLeftJoinOnResidualUsesCompositeLookup(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users":  globalCostTableInfo("users", 50000, map[string]int64{"id": 50000, "city": 5000}),
		"orders": globalCostTableInfo("orders", 200000, map[string]int64{"user_id": 50000, "status": 4}),
	}
	ctx := buildGlobalCostContext(t, `
		SELECT u.id, o.id
		FROM users u
		LEFT JOIN orders o ON o.user_id = u.id AND o.status = 'PAID'
		WHERE u.city = 'city_0042'`, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	if logical.JoinTree == nil || len(logical.JoinTree.Predicates) != 1 || len(logical.JoinTree.Residuals) != 1 {
		t.Fatalf("join tree predicates=%v residuals=%v", logical.JoinTree.Predicates, logical.JoinTree.Residuals)
	}

	baseline := cost.NewPhysicalDesign(keyedTableInfos(infos))
	candidate := baseline.Clone()
	index, _ := infos["orders"].BuildVirtualIndex("orders", []string{"user_id", "status"}, false)
	candidate.Tables[tableKey("orders")].AddedIndexes = append(candidate.Tables[tableKey("orders")].AddedIndexes, index)

	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, candidate, cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	join := findPlanNode(plan.Root, cost.PlanLeftOuterJoin)
	if join == nil {
		t.Fatalf("LEFT JOIN operator missing: %s", plan.Root)
	}
	residuals, _ := join.Details["residuals"].([]string)
	if len(residuals) != 1 || !strings.Contains(residuals[0], "status") {
		t.Fatalf("residuals=%v, want status residual", residuals)
	}
	lookup := findPlanNode(plan.Root, cost.PlanParameterizedLookup)
	if lookup == nil {
		lookup = findPlanNode(plan.Root, cost.PlanMultiRangeRead)
	}
	if lookup == nil || lookup.Details["index_used"] == "" {
		t.Fatalf("parameterized lookup missing index: %s", plan.Root)
	}
	if prefix, _ := lookup.Details["matched_prefix"].(int); prefix < 2 {
		t.Fatalf("matched prefix=%v, want user_id + status", lookup.Details["matched_prefix"])
	}
}

func TestInternalWhatIfBKAIsOptionalAndKeepsNestedLoopFallback(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users":  globalCostTableInfo("users", 100, map[string]int64{"id": 100}),
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000}),
	}
	ctx := buildGlobalCostContext(t, `
		SELECT u.id
		FROM users u
		JOIN orders o ON u.id = o.user_id`, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	design := cost.NewPhysicalDesign(keyedTableInfos(infos))
	index, err := infos["orders"].BuildVirtualIndex("orders", []string{"user_id"}, false)
	if err != nil {
		t.Fatal(err)
	}
	design.Tables[tableKey("orders")].AddedIndexes = append(design.Tables[tableKey("orders")].AddedIndexes, index)
	backend := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos))

	bkaPlan, err := backend.Optimize(context.Background(), logical, design, cost.DefaultGlobalOptimizeOptions())
	if err != nil || bkaPlan == nil || !bkaPlan.Valid {
		t.Fatalf("BKA plan=%#v err=%v", bkaPlan, err)
	}
	if !planHasOperator(bkaPlan.Root, cost.PlanBatchedKeyAccess) || !planHasOperator(bkaPlan.Root, cost.PlanMultiRangeRead) {
		t.Fatalf("plan does not contain BKA/MRR: %s", bkaPlan.Root)
	}

	options := cost.DefaultGlobalOptimizeOptions()
	options.DisableBKA = true
	fallback, err := backend.Optimize(context.Background(), logical, design, options)
	if err != nil || fallback == nil || !fallback.Valid {
		t.Fatalf("fallback plan=%#v err=%v", fallback, err)
	}
	if !planHasOperator(fallback.Root, cost.PlanNestedLoopJoin) || planHasOperator(fallback.Root, cost.PlanBatchedKeyAccess) {
		t.Fatalf("fallback should retain ordinary nested loop: %s", fallback.Root)
	}
	if bkaPlan.TotalCost >= fallback.TotalCost || bkaPlan.OutputRows != fallback.OutputRows {
		t.Fatalf("BKA cost/rows=%f/%d fallback=%f/%d", bkaPlan.TotalCost, bkaPlan.OutputRows, fallback.TotalCost, fallback.OutputRows)
	}
}

func TestInternalWhatIfSearchesMultiWayIndexMergeIntersection(t *testing.T) {
	info := globalCostTableInfo("orders", 1000000, map[string]int64{
		"user_id": 1000, "tenant_id": 1000, "status": 1000,
	})
	infos := map[string]*db.TableInfo{"orders": info}
	ctx := buildGlobalCostContext(t, `
		SELECT id FROM orders
		WHERE user_id = 1 AND tenant_id = 2 AND status = 3`, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	design := cost.NewPhysicalDesign(keyedTableInfos(infos))
	for _, column := range []string{"user_id", "tenant_id", "status"} {
		index, err := info.BuildVirtualIndex("orders", []string{column}, false)
		if err != nil {
			t.Fatal(err)
		}
		design.Tables[tableKey("orders")].AddedIndexes = append(design.Tables[tableKey("orders")].AddedIndexes, index)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(
		context.Background(), logical, design, cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	if len(plan.UsedIndexes) < 2 {
		t.Fatalf("used indexes=%v, want a searched intersection subset", plan.UsedIndexes)
	}
	access := findPlanNode(plan.Root, cost.PlanIndexScan)
	if access == nil {
		t.Fatalf("index merge access missing: %s", plan.Root)
	}
	indexUsed, _ := access.Details["index_used"].(string)
	matched := 0
	for _, name := range []string{"idx_orders_user_id", "idx_orders_tenant_id", "idx_orders_status"} {
		if strings.Contains(indexUsed, name) {
			matched++
		}
	}
	if matched < 2 {
		t.Fatalf("index_used=%q", indexUsed)
	}
}

func TestInternalWhatIfRightJoinPreservesRightSide(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users":  globalCostTableInfo("users", 1000, map[string]int64{"id": 1000}),
		"orders": globalCostTableInfo("orders", 10, map[string]int64{"user_id": 10}),
	}
	ctx := buildGlobalCostContext(t, `
		SELECT u.id
		FROM orders o
		RIGHT JOIN users u ON o.user_id = u.id`, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	rightJoin := findPlanNode(plan.Root, cost.PlanRightOuterJoin)
	if rightJoin == nil {
		t.Fatalf("RIGHT JOIN operator missing: %s", plan.Root)
	}
	if plan.OutputRows < 1000 {
		t.Fatalf("RIGHT JOIN output %d is below preserved right side", plan.OutputRows)
	}
	if rightJoin.Details["preserved_table"] != "u" {
		t.Fatalf("preserved table = %v, want u", rightJoin.Details["preserved_table"])
	}
	nullExtended, _ := rightJoin.Details["null_extended_rows"].(int64)
	if nullExtended <= 0 {
		t.Fatalf("null-extended rows = %d, want positive", nullExtended)
	}
}

func TestInternalWhatIfNaturalOuterJoinIsEvaluated(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users":  globalCostTableInfo("users", 1000, map[string]int64{"id": 1000}),
		"orders": globalCostTableInfo("orders", 10000, map[string]int64{"id": 10000, "user_id": 1000}),
	}
	ctx := buildGlobalCostContext(t, `
		SELECT u.id
		FROM users u
		NATURAL LEFT JOIN orders o`, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	join := findPlanNode(plan.Root, cost.PlanLeftOuterJoin)
	if join == nil {
		t.Fatalf("NATURAL LEFT JOIN operator missing: %s", plan.Root)
	}
	predicates, _ := join.Details["predicates"].([]string)
	if len(predicates) == 0 || !strings.Contains(predicates[0], ".id=") {
		t.Fatalf("predicates=%v, want NATURAL id equality", predicates)
	}
	if plan.OutputRows < 1000 {
		t.Fatalf("output rows=%d, want preserved users side", plan.OutputRows)
	}
}

func TestInternalWhatIfNonEquiOuterJoinIsEvaluatedWithWarning(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users":  globalCostTableInfo("users", 1000, map[string]int64{"id": 1000}),
		"orders": globalCostTableInfo("orders", 10000, map[string]int64{"user_id": 1000}),
	}
	ctx := buildGlobalCostContext(t, `
		SELECT u.id
		FROM users u
		LEFT JOIN orders o ON u.id < o.user_id`, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	if !planHasOperator(plan.Root, cost.PlanLeftOuterJoin) {
		t.Fatalf("LEFT JOIN operator missing: %s", plan.Root)
	}
	if !strings.Contains(strings.Join(plan.Warnings, " | "), "non-equality JOIN predicate") {
		t.Fatalf("warnings=%v, want non-equality warning", plan.Warnings)
	}
	if plan.Confidence >= 0.5 {
		t.Fatalf("confidence=%f, want downgraded heuristic confidence", plan.Confidence)
	}
}

func TestInternalWhatIfNonEquiInnerJoinIsEvaluatedWithWarning(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users":  globalCostTableInfo("users", 1000, map[string]int64{"id": 1000}),
		"orders": globalCostTableInfo("orders", 10000, map[string]int64{"user_id": 1000}),
	}
	ctx := buildGlobalCostContext(t, `
		SELECT u.id
		FROM users u
		JOIN orders o ON u.id <= o.user_id`, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	if !planHasOperator(plan.Root, cost.PlanNestedLoopJoin) {
		t.Fatalf("non-equi INNER JOIN should use nested loop: %s", plan.Root)
	}
	if planHasOperator(plan.Root, cost.PlanHashJoin) {
		t.Fatalf("non-equi INNER JOIN should not use hash join: %s", plan.Root)
	}
	if !strings.Contains(strings.Join(plan.Warnings, " | "), "non-equality JOIN predicate") {
		t.Fatalf("warnings=%v, want non-equality warning", plan.Warnings)
	}
}

func TestInternalWhatIfNestedLeftJoinPreservesJoinTree(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users":  globalCostTableInfo("users", 100, map[string]int64{"id": 100}),
		"orders": globalCostTableInfo("orders", 10000, map[string]int64{"id": 10000, "user_id": 100}),
		"items":  globalCostTableInfo("items", 100000, map[string]int64{"order_id": 10000}),
	}
	ctx := buildGlobalCostContext(t, `
		SELECT u.id
		FROM users u
		LEFT JOIN orders o ON u.id = o.user_id
		LEFT JOIN items i ON o.id = i.order_id`, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	if countPlanOperator(plan.Root, cost.PlanLeftOuterJoin) != 2 {
		t.Fatalf("plan should contain two LEFT OUTER JOIN nodes: %s", plan.Root)
	}
	topJoin := findPlanNode(plan.Root, cost.PlanLeftOuterJoin)
	if topJoin == nil || topJoin.Details["preserved_table"] != "u+o" {
		t.Fatalf("top join details=%v, want preserved u+o", topJoin.Details)
	}
	if plan.OutputRows < 100 {
		t.Fatalf("output rows=%d, want at least preserved users side", plan.OutputRows)
	}
}

func TestComputeWhatIfEvaluationInnerJoinUsesParameterizedSuggestedIndexes(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"customers": globalCostTableInfo("customers", 100, map[string]int64{"id": 100}),
		"orders":    globalCostTableInfo("orders", 100000, map[string]int64{"id": 100000, "customer_id": 100}),
		"items":     globalCostTableInfo("items", 1000000, map[string]int64{"order_id": 100000}),
	}
	ctx := buildGlobalCostContext(t, `
		SELECT c.id
		FROM customers c
		JOIN orders o ON c.id = o.customer_id
		JOIN items i ON o.id = i.order_id
		WHERE c.id = 1`, infos)
	issues := []*Issue{
		{ID: "IDX_ORDERS", Suggestions: []*Suggestion{{
			ID: "SUG_ORDERS_CUSTOMER", Table: "orders", IndexColumns: []string{"customer_id"}, Actions: []*SugAction{{Type: SugCreateIndex}},
		}}},
		{ID: "IDX_ITEMS", Suggestions: []*Suggestion{{
			ID: "SUG_ITEMS_ORDER", Table: "items", IndexColumns: []string{"order_id"}, Actions: []*SugAction{{Type: SugCreateIndex}},
		}}},
	}

	comparison := evaluateIssueSuggestions(ctx, issues)
	if comparison == nil || comparison.Status != StatusEvaluatedImproved {
		t.Fatalf("comparison = %#v, want improved INNER JOIN evaluation", comparison)
	}
	if comparison.Alignment.Matched {
		t.Fatalf("JOIN without native plan structure must remain unaligned: alignment=%+v",
			comparison.Alignment)
	}
	if comparison.Candidate.TotalCost > comparison.Baseline.TotalCost {
		t.Fatalf("CREATE INDEX invariant violated: before=%f after=%f", comparison.Baseline.TotalCost, comparison.Candidate.TotalCost)
	}
	if comparison.Baseline.OutputRows != comparison.Candidate.OutputRows {
		t.Fatalf("JOIN output cardinality changed across designs: before=%d after=%d", comparison.Baseline.OutputRows, comparison.Candidate.OutputRows)
	}
	if len(comparison.SelectedSuggestions) != 2 || len(comparison.UsedSuggestedIndexes) != 2 {
		t.Fatalf("selected=%v used=%v, want both JOIN indexes", comparison.SelectedSuggestions, comparison.UsedSuggestedIndexes)
	}
	if !comparison.PlanChanged {
		t.Fatal("expected suggested JOIN indexes to change the plan")
	}
}

func TestInternalWhatIfInnerJoinChoosesHashWithoutLookupIndex(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000}),
		"users":  globalCostTableInfo("users", 10000, map[string]int64{"id": 10000}),
	}
	ctx := buildGlobalCostContext(t, "SELECT orders.id FROM orders JOIN users ON orders.user_id = users.id", infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatalf("build logical query: %v", err)
	}
	backend := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos))
	plan, err := backend.Optimize(context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("optimize: plan=%#v err=%v", plan, err)
	}
	if !planHasOperator(plan.Root, cost.PlanHashJoin) {
		t.Fatalf("plan %s does not contain a hash join", plan.Root)
	}
}

func TestBaselineAlignmentStructurallyMatchesJoinPlan(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000}),
		"users":  globalCostTableInfo("users", 10000, map[string]int64{"id": 10000}),
	}
	ctx := buildGlobalCostContext(t, "SELECT orders.id FROM orders JOIN users ON orders.user_id = users.id", infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(
		context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	ctx.ExplainJSON = explainResultForStructuredPlan(plan.Root, plan.TotalCost*2)
	ctx.NativeCost = cost.ExplainResultToQueryCost(ctx.EnsureExplainJSON())
	alignment := validateBaselineAlignment(ctx, plan)
	if !alignment.Matched || len(alignment.Reasons) != 0 {
		t.Fatalf("alignment=%#v", alignment)
	}
}

func TestComputeWhatIfEvaluationKeepsRawCostsWhenBaselineMatchesNative(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users":  globalCostTableInfo("users", 100, map[string]int64{"id": 100}),
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000}),
	}
	ctx := buildGlobalCostContext(t, "SELECT u.id FROM users u JOIN orders o ON u.id = o.user_id", infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(
		context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.RecommendationOptimizeOptions())
	if err != nil || baseline == nil || !baseline.Valid {
		t.Fatalf("baseline=%#v err=%v", baseline, err)
	}
	nativeCost := baseline.TotalCost * 3
	ctx.ExplainJSON = explainResultForStructuredPlan(baseline.Root, nativeCost)
	ctx.NativeCost = cost.ExplainResultToQueryCost(ctx.EnsureExplainJSON())
	issues := []*Issue{{ID: "IDX_JOIN", Suggestions: []*Suggestion{{
		ID: "SUG_JOIN", Table: "orders", IndexColumns: []string{"user_id"}, Actions: []*SugAction{{Type: SugCreateIndex}},
	}}}}
	comparison := evaluateIssueSuggestions(ctx, issues)
	if comparison == nil || comparison.Status != StatusEvaluatedImproved {
		t.Fatalf("comparison=%#v", comparison)
	}
	if math.Abs(comparison.Baseline.TotalCost-baseline.TotalCost) > 1e-9 || comparison.Candidate.TotalCost >= comparison.Baseline.TotalCost {
		t.Fatalf("baseline=%v internal=%v candidate=%v", comparison.Baseline.TotalCost, baseline.TotalCost, comparison.Candidate.TotalCost)
	}
	if !comparison.Alignment.Matched || comparison.Change.CostRatio <= 0 || comparison.Change.CostRatio >= 1 {
		t.Fatalf("alignment=%#v change=%#v", comparison.Alignment, comparison.Change)
	}
}

func TestBaselineAlignmentRejectsJoinOrderAndAlgorithmMismatch(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000}),
		"users":  globalCostTableInfo("users", 10000, map[string]int64{"id": 10000}),
	}
	ctx := buildGlobalCostContext(t, "SELECT orders.id FROM orders JOIN users ON orders.user_id = users.id", infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(
		context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}

	ctx.ExplainJSON = explainResultForStructuredPlan(plan.Root, plan.TotalCost)
	ctx.NativeCost = cost.ExplainResultToQueryCost(ctx.EnsureExplainJSON())
	nested := ctx.EnsureExplainJSON().QueryBlock.NestedLoop
	nested[0].Table.TableName, nested[1].Table.TableName = nested[1].Table.TableName, nested[0].Table.TableName
	alignment := validateBaselineAlignment(ctx, plan)
	if alignment.Matched || len(alignment.Reasons) == 0 || !strings.Contains(alignment.Reasons[0], "join order") {
		t.Fatalf("join-order alignment=%#v", alignment)
	}

	ctx.ExplainJSON = explainResultForStructuredPlan(plan.Root, plan.TotalCost)
	ctx.NativeCost = cost.ExplainResultToQueryCost(ctx.EnsureExplainJSON())
	ctx.EnsureExplainJSON().QueryBlock.NestedLoop[1].Table.UsingJoinBuffer = ""
	alignment = validateBaselineAlignment(ctx, plan)
	if alignment.Matched || len(alignment.Reasons) == 0 || !strings.Contains(alignment.Reasons[0], "algorithms") {
		t.Fatalf("algorithm alignment=%#v", alignment)
	}
}

func explainResultForStructuredPlan(root *cost.PlanNode, queryCost float64) *explain.ExplainResult {
	accesses := collectStructuredPlanAccesses(root)
	algorithms := collectModelJoinAlgorithms(root)
	nested := make([]*explain.ExplainNestedLoopItem, 0, len(accesses))
	for i, access := range accesses {
		method := access.Method
		if len(access.Indexes) > 1 {
			method = "index_merge"
		}
		table := &explain.ExplainTableAccess{
			TableName:  firstNonEmptyGlobal(access.Alias, access.Table),
			AccessType: method, Keys: append([]string(nil), access.Indexes...),
			RowsExaminedPerScan: access.Rows,
		}
		if i > 0 && i-1 < len(algorithms) {
			switch algorithms[i-1] {
			case "HASH_JOIN":
				table.UsingJoinBuffer = "hash join"
			case "BKA":
				table.UsingJoinBuffer = "Batched Key Access"
				table.UsingMRR = true
			}
		}
		nested = append(nested, &explain.ExplainNestedLoopItem{Table: table})
	}
	return &explain.ExplainResult{QueryBlock: &explain.ExplainQueryBlock{
		CostInfo: &explain.ExplainCostInfo{QueryCost: queryCost}, NestedLoop: nested,
	}}
}
