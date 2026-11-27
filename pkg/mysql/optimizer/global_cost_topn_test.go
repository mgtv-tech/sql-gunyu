package optimizer

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
)

const demoTopNSQL = `SELECT *
FROM orders
WHERE tenant_id = 1001
  AND status = 'PAID'
  AND DATE(created_at) >= '2026-04-01'
ORDER BY created_at DESC
LIMIT 20;`

func demoTopNTableInfo() *db.TableInfo {
	info := globalCostTableInfo("orders", 120_000, map[string]int64{
		"id": 120_000, "tenant_id": 13, "customer_id": 5_000, "status": 3,
		"amount": 20_000, "created_at": 120_000,
	})
	info.Meta.Schema, info.Meta.Engine = testRelationDatabase(), "InnoDB"
	info.Meta.Indexes = collections.NewMap[string, *db.TableIndexMeta]()
	for _, col := range []struct{ name, dataType, columnType string }{
		{"id", "int", "int"}, {"tenant_id", "int", "int"}, {"customer_id", "int", "int"},
		{"status", "varchar", "varchar(12)"}, {"amount", "decimal", "decimal(9,2)"}, {"created_at", "datetime", "datetime"},
	} {
		info.Meta.Columns = append(info.Meta.Columns, &db.TableColumnMeta{
			Name: col.name, NameL: col.name, DataType: col.dataType, ColumnType: col.columnType,
		})
		info.Stats.GetColumnStats(col.name).DataType = col.dataType
	}
	// Synthetic marginal frequencies approximate the Demo's seed distribution.
	info.Stats.Histograms["tenant_id"] = &db.Histogram{HistogramType: "singleton", DataType: "numeric",
		Buckets: []db.HistogramBucket{{LowerBound: int64(1001), Frequency: 0.5}, {LowerBound: int64(1002), Frequency: 1}}}
	info.Stats.Histograms["status"] = &db.Histogram{HistogramType: "singleton", DataType: "string",
		Buckets: []db.HistogramBucket{{LowerBound: "CANCELLED", Frequency: 0.15}, {LowerBound: "PAID", Frequency: 0.25}, {LowerBound: "PENDING", Frequency: 1}}}
	return info
}

func TestWholeQueryDemoTopNPlans(t *testing.T) {
	info := demoTopNTableInfo()
	infos := map[string]*db.TableInfo{"orders": info}
	indexPlan := func(t *testing.T, sql string, indexes ...[]string) *cost.QueryPlanEstimate {
		t.Helper()
		ctx := buildGlobalCostContext(t, sql, infos)
		query, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
		if err != nil {
			t.Fatal(err)
		}
		design := cost.NewPhysicalDesign(ctx.TableInfos)
		var expectedIndex string
		for _, columns := range indexes {
			index, err := info.BuildVirtualIndex("orders", columns, false)
			if err != nil {
				t.Fatal(err)
			}
			design.Tables[tableKey("orders")].AddedIndexes = append(design.Tables[tableKey("orders")].AddedIndexes, index)
			expectedIndex = index.Name
		}
		plan, err := cost.NewInternalWhatIfBackend(nil, ctx.TableInfos).Optimize(context.Background(), query, design, cost.RecommendationOptimizeOptions())
		if err != nil || plan == nil || !plan.Valid {
			t.Fatalf("could not model query: plan=%+v err=%v", plan, err)
		}
		if len(plan.UsedIndexes) != 1 || plan.UsedIndexes[0].Name != expectedIndex {
			t.Fatalf("index %s not used: %s (used=%+v)", expectedIndex, plan.Root, plan.UsedIndexes)
		}
		return plan
	}
	fullSQL := strings.TrimSuffix(demoTopNSQL, "\nLIMIT 20;")
	narrow, ordered := []string{"tenant_id", "status"}, []string{"tenant_id", "status", "created_at"}
	full := indexPlan(t, fullSQL, ordered)
	fullSort := indexPlan(t, fullSQL, narrow)
	for _, tc := range []struct {
		name, sql string
		rows      int64
		required  int64
	}{
		{"top_n", demoTopNSQL, 20, 20},
		{"offset", fullSQL + " LIMIT 20 OFFSET 400", 20, 420},
		{"offset_past_end", fullSQL + " LIMIT 20 OFFSET 9000", 0, 0},
		{"overflowing_offset_and_count", fullSQL + " LIMIT 20 OFFSET 9223372036854775800", 0, 0},
		{"without_limit", fullSQL, full.OutputRows, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			two, three := indexPlan(t, tc.sql, narrow), indexPlan(t, tc.sql, ordered)
			t.Logf("two keys: rows examined=%d total=%.2f; three keys: rows examined=%d total=%.2f",
				two.RowsExamined, two.TotalCost, three.RowsExamined, three.TotalCost)
			if two.OutputRows != tc.rows || three.OutputRows != tc.rows {
				t.Fatalf("output rows: two=%d three=%d want=%d", two.OutputRows, three.OutputRows, tc.rows)
			}
			sortNode := two.Root
			if sortNode.Operator == cost.PlanLimit {
				sortNode = sortNode.Children[0]
			}
			if sortNode.Operator != cost.PlanSort || sortNode.Pipeline || sortNode.StartupCost != sortNode.TotalCost ||
				two.RowsExamined != sortNode.Children[0].RowsExamined || two.TotalCost != sortNode.TotalCost {
				t.Fatalf("filesort must consume all input before LIMIT: %s", two.Root)
			}
			if planHasOperator(three.Root, cost.PlanSort) {
				t.Fatalf("three-column index should supply the full order: %s", three.Root)
			}
			if tc.required > 0 {
				if three.RowsExamined <= tc.rows || three.RowsExamined >= two.RowsExamined ||
					three.TotalCost >= full.TotalCost || three.TotalCost >= two.TotalCost {
					t.Errorf("ordered LIMIT must discount scan and cost after residual filters: ordered=%s unsorted=%s", three.Root, two.Root)
				}
				if three.StartupCost != full.StartupCost || three.TotalCost <= three.StartupCost {
					t.Errorf("ordered LIMIT must preserve startup and charge run cost: %s", three.Root)
				}
				prefix := three.Root.Children[0]
				// Infer the expected residual pass rate from the full scan's
				// cardinalities; do not pin the model to the Demo's row counts.
				wantExamined := int64(math.Ceil(float64(tc.required) * float64(full.RowsExamined) / float64(full.OutputRows)))
				if prefix.OutputRows != tc.required || three.RowsExamined != wantExamined || prefix.RowsExamined != wantExamined {
					t.Errorf("expected %d qualifying rows after examining %d, got %s", tc.required, wantExamined, prefix)
				}
				if len(prefix.Properties.Ordering) != 1 || prefix.Properties.Ordering[0].Direction != "DESC" {
					t.Errorf("index path did not supply the requested descending order: %+v", prefix.Properties)
				}
				if sortNode.TotalCost <= sortNode.Children[0].TotalCost {
					t.Errorf("Top-N filesort must charge for its input: %s", sortNode)
				}
			} else if three.RowsExamined != full.RowsExamined || three.TotalCost != full.TotalCost || two.TotalCost != fullSort.TotalCost {
				t.Fatalf("expected full work: two=%s three=%s full=%s fullSort=%s", two.Root, three.Root, full.Root, fullSort.Root)
			}
		})
	}
	t.Run("index_cannot_supply_complete_order", func(t *testing.T) {
		sql := strings.Replace(demoTopNSQL, "created_at DESC", "created_at DESC, amount ASC", 1)
		plan := indexPlan(t, sql, append(slices.Clone(ordered), "amount"))
		if sortNode := plan.Root.Children[0]; sortNode.Operator != cost.PlanSort || sortNode.Pipeline || plan.RowsExamined != full.RowsExamined {
			t.Fatalf("mixed directions require a full-input sort for an ascending index: %s", plan.Root)
		}
	})
	t.Run("narrow_index_also_available", func(t *testing.T) {
		for _, sql := range []string{demoTopNSQL, fullSQL, fullSQL + " LIMIT 20 OFFSET 9000"} {
			plan := indexPlan(t, sql, narrow, ordered)
			if planHasOperator(plan.Root, cost.PlanSort) || plan.TotalCost >= fullSort.TotalCost {
				t.Fatalf("both indexes available, expected the cheaper ordered plan: %s", plan.Root)
			}
		}
	})
}

func TestWholeQueryDemoTopNRecommendation(t *testing.T) {
	ctx := buildGlobalCostContext(t, demoTopNSQL, map[string]*db.TableInfo{"orders": demoTopNTableInfo()})
	ctx.AllPhyTables = ctx.VTable.AllPhysicalTables()
	ctx.Language = "en"
	ctx.EnabledRules = map[string]bool{"table_index": true}
	native := parseNativeExplainJSON(t, `{"query_block":{"select_id":1,"ordering_operation":{"using_filesort":true,"table":{"table_name":"orders","access_type":"ALL","rows_examined_per_scan":120000,"rows_produced_per_join":2600,"filtered":2.17}}}}`)
	ctx.fetchExplainFn = func() (*explain.ExplainResult, error) {
		ctx.VTable.MapToExplain(*native)
		return native, nil
	}
	results := runConnectedRules(ctx, []Rule{&TableIndexRule{}})
	issues := flattenRuleResults(results)
	opportunities := collectRuleOpportunities(results)
	whatIf := computeWhatIfEvaluation(ctx, collectEvaluationInputs(issues, opportunities))
	if whatIf == nil || whatIf.CandidateOutcome == nil {
		t.Fatalf("missing candidate evaluation: %+v", whatIf)
	}
	var two, three *ModelPlanEstimate
	for _, cand := range whatIf.CandidateOutcome.Candidates {
		if cand.IndependentEvaluation == nil || cand.IndependentEvaluation.Plan == nil || cand.Index == nil {
			continue
		}
		p := cand.IndependentEvaluation.Plan
		t.Logf("%v: used=%s sort=%v rows examined=%d total=%.2f recommended=%v", cand.Columns, p.IndexUsed, p.NeedsSorting, p.RowsExamined, p.TotalCost, cand.Recommended)
		if slices.Equal(cand.Columns, []string{"tenant_id", "status"}) {
			two = p
			if !cand.Used || p.IndexUsed != cand.Index.Name || cand.Recommended {
				t.Errorf("expected the narrower index to be used in its own evaluation and lose overall: %+v", cand)
			}
		}
		if slices.Equal(cand.Columns, []string{"tenant_id", "status", "created_at"}) {
			three = p
			if !cand.Recommended || !cand.Used || p.IndexUsed != cand.Index.Name {
				t.Errorf("expected the ordered independent candidate to be used and recommended: %+v", cand)
			}
		}
	}
	if two == nil || three == nil || !two.NeedsSorting || three.NeedsSorting || two.OutputRows != 20 ||
		three.OutputRows != two.OutputRows || three.RowsExamined >= two.RowsExamined || three.TotalCost >= two.TotalCost {
		t.Fatalf("expected ordered index to win on work with unchanged output: two=%+v three=%+v", two, three)
	}
	if len(three.Accesses) != 1 || three.Accesses[0].RowsExamined != three.RowsExamined {
		t.Fatalf("access evidence does not reflect the early stop: %+v", three)
	}

	static, err := NewOptimizer().AnalyzeStatic(demoTopNSQL, "en")
	if err != nil {
		t.Fatal(err)
	}
	facts := &OptimizeResult{
		SQL: ctx.SQL, Language: ctx.Language, Database: ctx.Schema, Status: AnalysisStatusComplete,
		Issues: append(static.Issues, issues...), opportunities: opportunities, WhatIf: whatIf,
		NativeExplain: buildNativeExplainBaseline(ctx), TableStructures: buildTableStructures(ctx), TablesAnalyzed: extractRelationRefs(ctx),
	}
	retainWhatIfSelectedIndexSuggestions(facts.Issues, whatIf)
	report := BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED", Language: "en"}, analysis.RequestOptions{}, nil)
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	var keys [][]string
	var comparableCost bool
	for _, rec := range report.Recommendations {
		for _, action := range rec.Actions {
			if action.Kind == "INDEX" {
				var cols []string
				for _, key := range action.Definition.Index.Keys {
					cols = append(cols, key.Column)
				}
				keys = append(keys, cols)
				for _, assessment := range rec.Benefit.Assessments {
					comparableCost = comparableCost || slices.ContainsFunc(assessment.Metrics, func(m analysis.MetricComparison) bool {
						return m.Metric == "MODEL_COST" && m.Status == "COMPARABLE" &&
							m.Candidate != nil && m.Baseline != nil && *m.Candidate < *m.Baseline
					})
				}
			}
		}
	}
	if len(keys) != 1 || !slices.Equal(keys[0], []string{"tenant_id", "status", "created_at"}) {
		t.Errorf("public index recommendations = %v", keys)
	}
	if !comparableCost {
		t.Error("public index recommendation did not report lower whole-query model cost")
	}
	for _, code := range []string{"WHERE_OP_ON_COLUMN", "SELECT_STAR"} {
		if !slices.ContainsFunc(report.Issues, func(issue *analysis.Issue) bool {
			return issue.Code == code && issue.Source == "AST" &&
				(code != "WHERE_OP_ON_COLUMN" || issue.Column == "created_at")
		}) {
			t.Errorf("missing static finding %s", code)
		}
	}
}

func demoTopNIndexEstimate(t *testing.T, sql string, columns []string, existing bool, options cost.OptimizeOptions) *cost.QueryPlanEstimate {
	t.Helper()
	info := demoTopNTableInfo()
	ctx := buildGlobalCostContext(t, sql, map[string]*db.TableInfo{"orders": info})
	query, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	index, err := info.BuildVirtualIndex("orders", columns, false)
	if err != nil {
		t.Fatal(err)
	}
	index.Exist = existing
	design := cost.NewPhysicalDesign(ctx.TableInfos)
	if existing {
		design.Tables[tableKey("orders")].ExistingIndexes = []*db.VirtualIndex{index}
	} else {
		design.Tables[tableKey("orders")].AddedIndexes = []*db.VirtualIndex{index}
	}
	if options.PlanConstraints == nil {
		options.PlanConstraints = cost.BuildPlanConstraints(ctx.VTable)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, ctx.TableInfos).Optimize(context.Background(), query, design, options)
	if err != nil || plan == nil {
		t.Fatalf("could not model query: plan=%+v err=%v", plan, err)
	}
	return plan
}

func TestWholeQueryOrderLimitBoundaries(t *testing.T) {
	options := cost.RecommendationOptimizeOptions()
	ordered := []string{"tenant_id", "status", "created_at"}
	fullSQL := strings.TrimSuffix(demoTopNSQL, "\nLIMIT 20;")
	t.Run("found_rows_requires_full_input", func(t *testing.T) {
		for _, sql := range []string{fullSQL, strings.TrimSuffix(fullSQL, "\nORDER BY created_at DESC")} {
			full := demoTopNIndexEstimate(t, sql, ordered, false, options)
			for _, suffix := range []string{" LIMIT 20", " LIMIT 20 OFFSET 400"} {
				found := demoTopNIndexEstimate(t, strings.Replace(sql, "SELECT *", "SELECT SQL_CALC_FOUND_ROWS *", 1)+suffix, ordered, false, options)
				if !full.Valid || !found.Valid || found.OutputRows != 20 || found.RowsExamined != full.RowsExamined || found.TotalCost != full.TotalCost {
					t.Errorf("SQL_CALC_FOUND_ROWS must retain full scan and cost: full=%+v found=%+v", full, found)
				}
				if found.Valid && found.Root.Children[0].RowsExamined != full.RowsExamined {
					t.Errorf("SQL_CALC_FOUND_ROWS access was shortened: %s", found.Root)
				}
			}
		}
	})
	t.Run("ordering_proof_does_not_depend_on_limit", func(t *testing.T) {
		for _, tc := range []struct {
			name, order string
			sorted      bool
		}{
			{"mixed_directions", "created_at DESC, amount ASC", true},
			{"backward_scan", "created_at DESC, amount DESC", false},
			{"forward_scan", "created_at ASC, amount ASC", false},
			{"expression", "DATE(created_at) DESC", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sql := strings.Replace(fullSQL, "created_at DESC", tc.order, 1)
				columns := append(slices.Clone(ordered), "amount")
				full := demoTopNIndexEstimate(t, sql, columns, false, options)
				limited := demoTopNIndexEstimate(t, sql+" LIMIT 20", columns, false, options)
				if !full.Valid || !limited.Valid || planHasOperator(full.Root, cost.PlanSort) != tc.sorted || planHasOperator(limited.Root, cost.PlanSort) != tc.sorted {
					t.Fatalf("inconsistent ORDER BY proof: full=%+v limited=%+v", full, limited)
				}
				if limited.OutputRows != 20 || full.OutputRows <= limited.OutputRows {
					t.Fatalf("unexpected logical rows: full=%d limited=%d", full.OutputRows, limited.OutputRows)
				}
				if tc.sorted && (limited.RowsExamined != full.RowsExamined || limited.TotalCost != full.TotalCost) {
					t.Errorf("filesort must retain full work: full=%s limited=%s", full.Root, limited.Root)
				}
			})
		}
	})
	t.Run("sort_work_has_no_limit_boundary_discount", func(t *testing.T) {
		narrow := ordered[:2]
		full := demoTopNIndexEstimate(t, fullSQL, narrow, false, options)
		if !full.Valid || full.OutputRows <= 20 {
			t.Fatalf("invalid full sort: %+v", full)
		}
		for _, count := range []int64{1, 20, full.OutputRows - 1, full.OutputRows, full.OutputRows + 1} {
			limited := demoTopNIndexEstimate(t, fmt.Sprintf("%s LIMIT %d", fullSQL, count), narrow, false, options)
			if !limited.Valid || !planHasOperator(limited.Root, cost.PlanSort) || limited.TotalCost != full.TotalCost || limited.RowsExamined != full.RowsExamined {
				t.Errorf("LIMIT %d changed full-input sort work: full=%+v limited=%+v", count, full, limited)
			}
		}
	})
	t.Run("blocking_distinct_keeps_full_work", func(t *testing.T) {
		sql := strings.Replace(fullSQL, "SELECT *", "SELECT DISTINCT created_at", 1)
		full := demoTopNIndexEstimate(t, sql, ordered, false, options)
		limited := demoTopNIndexEstimate(t, sql+" LIMIT 20", ordered, false, options)
		if !full.Valid || !limited.Valid || !planHasOperator(limited.Root, cost.PlanDistinct) || limited.RowsExamined != full.RowsExamined || limited.TotalCost != full.TotalCost {
			t.Fatalf("blocking DISTINCT must finish before LIMIT: full=%+v limited=%+v", full, limited)
		}
	})
	t.Run("classic_cost_contract", func(t *testing.T) {
		classic := cost.DefaultGlobalOptimizeOptions()
		full := demoTopNIndexEstimate(t, fullSQL, ordered, false, classic)
		limited := demoTopNIndexEstimate(t, demoTopNSQL, ordered, false, classic)
		sorted := demoTopNIndexEstimate(t, demoTopNSQL, ordered[:2], false, classic)
		if !full.Valid || !limited.Valid || !sorted.Valid || limited.TotalCost != full.TotalCost || limited.StartupCost != full.StartupCost {
			t.Fatalf("classic LIMIT must preserve complete cost: full=%+v limited=%+v", full, limited)
		}
		sortNode := sorted.Root.Children[0]
		if sortNode.Operator != cost.PlanSort || sortNode.TotalCost != sortNode.Children[0].TotalCost {
			t.Errorf("classic Top-N must preserve its zero displayed sort cost: %s", sorted.Root)
		}
	})
}

func TestWholeQueryUncertainExistingOrder(t *testing.T) {
	options := cost.RecommendationOptimizeOptions()
	for _, tc := range []struct {
		name, sql string
		columns   []string
	}{
		{"directions", strings.Replace(demoTopNSQL, "created_at DESC", "created_at DESC, amount DESC", 1), []string{"tenant_id", "status", "created_at", "amount"}},
		{"mixed_directions", strings.Replace(demoTopNSQL, "created_at DESC", "created_at DESC, amount ASC", 1), []string{"tenant_id", "status", "created_at", "amount"}},
		{"prefix_length", strings.Replace(demoTopNSQL, "AND status = 'PAID'", "AND status >= 'PAID'", 1), []string{"tenant_id", "status", "created_at"}},
	} {
		if tc.name == "prefix_length" {
			tc.sql = strings.Replace(tc.sql, "ORDER BY created_at DESC", "ORDER BY status DESC", 1)
		}
		t.Run(tc.name, func(t *testing.T) {
			for _, sql := range []string{tc.sql, strings.TrimSuffix(tc.sql, "\nLIMIT 20;")} {
				existing := demoTopNIndexEstimate(t, sql, tc.columns, true, options)
				if existing.Valid || !existing.UnsupportedScope || len(existing.Unsupported) == 0 {
					t.Errorf("missing index order metadata must make the comparison unavailable, not charge filesort: %+v", existing)
				}
			}
			candidate := demoTopNIndexEstimate(t, tc.sql, tc.columns, false, options)
			if !candidate.Valid || planHasOperator(candidate.Root, cost.PlanSort) != (tc.name == "mixed_directions") {
				t.Fatalf("explicit hypothetical ascending keys should determine sorting: %+v", candidate)
			}
			info := demoTopNTableInfo()
			addGlobalCostExistingIndex(info, "existing_order", tc.columns, 120_000)
			ctx := buildGlobalCostContext(t, tc.sql, map[string]*db.TableInfo{"orders": info})
			// An unrelated candidate must not receive a benefit from assuming
			// that the baseline's incompletely described index cannot sort.
			whatIf := evaluateIssueSuggestions(ctx, []*Issue{{ID: "I", Suggestions: []*Suggestion{{
				ID: "S", Table: "orders", IndexColumns: []string{"tenant_id", "created_at"}, Actions: []*SugAction{{Type: SugCreateIndex}},
			}}}})
			if whatIf == nil || whatIf.Status != StatusNotEvaluableUnsupported {
				t.Fatalf("unknown baseline order must not yield comparable cost benefit: %+v", whatIf)
			}
			if whatIf.CandidateOutcome != nil {
				for _, cand := range whatIf.CandidateOutcome.Candidates {
					if cand.Recommended {
						t.Errorf("recommended a candidate using uncertain baseline ordering: %+v", cand)
					}
				}
			}
		})
	}
	t.Run("existing_single_numeric_order_is_provable", func(t *testing.T) {
		columns := []string{"tenant_id", "status", "created_at"}
		existing := demoTopNIndexEstimate(t, demoTopNSQL, columns, true, options)
		candidate := demoTopNIndexEstimate(t, demoTopNSQL, columns, false, options)
		if !existing.Valid || !candidate.Valid || planHasOperator(existing.Root, cost.PlanSort) || existing.RowsExamined != candidate.RowsExamined || existing.TotalCost != candidate.TotalCost {
			t.Fatalf("single non-prefix key supports reverse traversal for existing and candidate indexes: existing=%+v candidate=%+v", existing, candidate)
		}
	})
	t.Run("missing_keys_prove_sort_is_needed", func(t *testing.T) {
		sql := strings.Replace(demoTopNSQL, "created_at DESC", "created_at DESC, amount DESC, customer_id DESC", 1)
		plan := demoTopNIndexEstimate(t, sql, []string{"tenant_id", "status", "created_at", "amount"}, true, options)
		if !plan.Valid || !planHasOperator(plan.Root, cost.PlanSort) {
			t.Fatalf("missing final key proves filesort despite unknown earlier directions: %+v", plan)
		}
	})
	t.Run("ignored_order_index_does_not_need_direction_metadata", func(t *testing.T) {
		sql := strings.Replace(demoTopNSQL, "created_at DESC", "created_at DESC, amount DESC", 1)
		sql = strings.Replace(sql, "FROM orders", "FROM orders IGNORE INDEX FOR ORDER BY (idx_orders_tenant_id_status_created_at_amount)", 1)
		plan := demoTopNIndexEstimate(t, sql, []string{"tenant_id", "status", "created_at", "amount"}, true, options)
		if !plan.Valid || !planHasOperator(plan.Root, cost.PlanSort) {
			t.Fatalf("ignored order index must not block comparison: %+v", plan)
		}
	})
}

func TestWholeQueryOrderCacheSeparatesIndexOrigin(t *testing.T) {
	info := demoTopNTableInfo()
	sql := strings.Replace(demoTopNSQL, "created_at DESC", "created_at DESC, amount DESC", 1)
	ctx := buildGlobalCostContext(t, sql, map[string]*db.TableInfo{"orders": info})
	query, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	index, err := info.BuildVirtualIndex("orders", []string{"tenant_id", "status", "created_at", "amount"}, false)
	if err != nil {
		t.Fatal(err)
	}
	candidate := cost.NewPhysicalDesign(ctx.TableInfos)
	candidate.Tables[tableKey("orders")].AddedIndexes = []*db.VirtualIndex{index}
	existing := cost.NewPhysicalDesign(ctx.TableInfos)
	existingIndex := *index
	existingIndex.Exist = true
	existing.Tables[tableKey("orders")].ExistingIndexes = []*db.VirtualIndex{&existingIndex}
	backend := cost.NewInternalWhatIfBackend(nil, ctx.TableInfos)
	// Same name and columns do not establish the same known key directions.
	for _, design := range []*cost.PhysicalDesign{candidate, existing, candidate} {
		plan, err := backend.Optimize(context.Background(), query, design, cost.RecommendationOptimizeOptions())
		if err != nil || plan == nil {
			t.Fatalf("could not model design: plan=%+v err=%v", plan, err)
		}
		if design == existing {
			if plan.Valid || !plan.UnsupportedScope {
				t.Errorf("cached hypothetical ordering must not be reused for an existing index with unknown directions: %+v", plan)
			}
		} else if !plan.Valid || planHasOperator(plan.Root, cost.PlanSort) {
			t.Errorf("hypothetical plan should retain known order: %+v", plan)
		}
	}
}

func BenchmarkWholeQueryDemoTopN(b *testing.B) {
	info := demoTopNTableInfo()
	ctx := buildGlobalCostContext(b, demoTopNSQL, map[string]*db.TableInfo{"orders": info})
	query, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		b.Fatal(err)
	}
	design := cost.NewPhysicalDesign(ctx.TableInfos)
	for _, columns := range [][]string{{"tenant_id", "status"}, {"tenant_id", "status", "created_at"}} {
		index, err := info.BuildVirtualIndex("orders", columns, false)
		if err != nil {
			b.Fatal(err)
		}
		design.Tables[tableKey("orders")].AddedIndexes = append(design.Tables[tableKey("orders")].AddedIndexes, index)
	}
	options := cost.RecommendationOptimizeOptions()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		backend := cost.NewInternalWhatIfBackend(nil, ctx.TableInfos)
		plan, err := backend.Optimize(context.Background(), query, design, options)
		if err != nil || !plan.Valid {
			b.Fatalf("optimization failed: %v", err)
		}
	}
}
