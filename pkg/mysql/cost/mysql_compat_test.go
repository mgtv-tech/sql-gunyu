package cost

import (
	"math"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestMySQL8026IndexAccessCostRegression(t *testing.T) {
	ctx := NewCostContext(nil)
	info := &db.TableInfo{
		Meta: &db.TableMeta{Name: "gc_orders", Rows: 200000, DataLength: 20_000_000},
		Stats: &db.TableStats{
			Table: "gc_orders", TotalRows: 200000, TotalPages: 2000,
			RowsPerPage: 100, BufferPoolSize: 5 * 1024 * 1024 * 1024,
		},
		PageConfig: &db.PageConfig{
			PageSize: 16 * 1024, RowsPerPage: 100, EstimatedPages: 2000,
			TotalRows: 200000, DataLength: 20_000_000,
		},
	}

	city := db.NewVirtualIndex("gc_users", "idx_city", []string{"city"}, &db.IndexStats{KeyLength: 258})
	ref := estimateSingleIndexCost80(ctx, city, info, 0.001, 50, true, true)
	assertCostWithin(t, "covering ref", ref.TotalCost, 7.58, 0.02)

	statusCreated := db.NewVirtualIndex("gc_orders", "idx_status_created", []string{"status", "created_at"},
		&db.IndexStats{KeyLength: 72})
	lowCardinalityRef := estimateSingleIndexCost80(ctx, statusCreated, info, 0.42, 84246, true, true)
	assertCostWithin(t, "low-cardinality covering ref", lowCardinalityRef.TotalCost, 9235.65, 0.02)

	statusAmountUser := db.NewVirtualIndex("gc_orders", "idx_status_amount_user", []string{"status", "amount", "user_id"},
		&db.IndexStats{KeyLength: 72})
	coveringRange := estimateSingleIndexCost80(ctx, statusAmountUser, info, 0.02, 4000, false, true)
	assertCostWithin(t, "covering range", coveringRange.TotalCost, 843.55, 0.02)

	createdAt := db.NewVirtualIndex("gc_orders", "idx_created_at", []string{"created_at"}, &db.IndexStats{KeyLength: 13})
	singleRowRange := estimateSingleIndexCost80(ctx, createdAt, info, 0.000005, 1, false, false)
	assertCostWithin(t, "single-row range", singleRowRange.TotalCost, 0.71, 0.05)
}

func TestMySQL8026JoinPrefixCostRegression(t *testing.T) {
	outer := &PlanNode{TotalCost: 7.58, OutputRows: 50, CostRows: 50, RowsExamined: 50, Pipeline: true}
	lookup := &PlanNode{StartupCost: 0.25, RunCost: 1.15, TotalCost: 1.4, OutputRows: 4, CostRows: 4, RowsExamined: 4, Pipeline: true}
	nestedLoop := buildNestedLoopPlan(outer, lookup, 200, 200, nil)
	assertCostWithin(t, "two-table ref join", nestedLoop.TotalCost, 77.43, 0.02)

	backend := NewInternalWhatIfBackend(nil, nil)
	probe := &PlanNode{TotalCost: 27170.96, OutputRows: 1995, CostRows: 1995, Pipeline: true}
	build := &PlanNode{TotalCost: 20150.15, OutputRows: 19956, CostRows: 19956, Pipeline: true}
	hash := backend.buildHashJoinPlan(probe, build, 800, 800, []LogicalJoinPredicate{{}})
	assertCostWithin(t, "three-table hash prefix", hash.TotalCost, 4030607.19, 0.02)

	preserved := &PlanNode{TotalCost: 5068.95, OutputRows: 49, CostRows: 5012, Pipeline: true}
	inner := &PlanNode{TotalCost: 20165.80, OutputRows: 199328, CostRows: 199197, Pipeline: true}
	outerHash := backend.buildHashJoinPlan(preserved, inner, 49, 49, []LogicalJoinPredicate{{}})
	assertCostWithin(t, "outer-join hash prefix", outerHash.TotalCost, 99856856.71, 0.02)
}

func TestClassicMySQLSortCostUsesPrefixRows(t *testing.T) {
	ctx := NewCostContext(nil)
	if got := estimateSortCost80(ctx, 19932, 1); got != 19932 {
		t.Fatalf("sort cost = %.2f, want prefix rows 19932", got)
	}
}

func TestHypotheticalEqualityUsesConservativeLowCardinalityFanout(t *testing.T) {
	index := db.NewVirtualIndex("gc_orders", "idx_status", []string{"status"}, &db.IndexStats{
		Cardinality: 5, PrefixCardinalities: []int64{5},
	})
	match := &indexMatched{Index: index, MatchedPrefixLen: 1, TotalUsableColumns: 1}
	selectivity, ok := hypotheticalEqualityPrefixSelectivity(match)
	if !ok || math.Abs(selectivity-0.38) > 1e-9 {
		t.Fatalf("selectivity=%v ok=%v, want 0.38 true", selectivity, ok)
	}

	match.RangeColumn = "created_at"
	if rangePrefix, ok := hypotheticalEqualityPrefixSelectivity(match); !ok || math.Abs(rangePrefix-0.38) > 1e-9 {
		t.Fatalf("equality+range prefix selectivity=%v ok=%v, want 0.38 true", rangePrefix, ok)
	}
}

func TestHypotheticalNumericRangeKeepsRecordsPerKeyPrefix(t *testing.T) {
	index := db.NewVirtualIndex("gc_orders", "idx_status_amount", []string{"status", "amount"}, &db.IndexStats{
		Cardinality: 10000, PrefixCardinalities: []int64{5, 10000},
	})
	match := &indexMatched{Index: index, MatchedPrefixLen: 1, TotalUsableColumns: 2, RangeColumn: "amount"}
	info := &db.TableInfo{
		Meta: &db.TableMeta{Name: "gc_orders", Rows: 200000},
		Stats: &db.TableStats{Table: "gc_orders", TotalRows: 200000, Columns: []*db.ColumnStats{
			{Name: "status", DataType: "varchar", DistinctCount: 5},
			{Name: "amount", DataType: "decimal", DistinctCount: 10000, MinValue: float64(0), MaxValue: float64(9999)},
		}},
	}
	info.Stats.InitColumnsMap()
	selectivity, ok := hypotheticalEqualityPrefixSelectivityForTable(match, info)
	if !ok || math.Abs(selectivity-0.2) > 1e-9 {
		t.Fatalf("numeric equality+range prefix selectivity=%v ok=%v, want 0.2 true", selectivity, ok)
	}
}

func TestHypotheticalPrefixCardinalityUsesColumnNDVLowerBound(t *testing.T) {
	index := db.NewVirtualIndex("orders", "idx_status_amount", []string{"status", "amount"}, &db.IndexStats{
		Cardinality: 3000, PrefixCardinalities: []int64{3, 3000},
	})
	match := &indexMatched{Index: index, MatchedPrefixLen: 1, TotalUsableColumns: 2, RangeColumn: "amount"}
	info := &db.TableInfo{
		Meta: &db.TableMeta{Name: "orders", Rows: 200000},
		Stats: &db.TableStats{Table: "orders", TotalRows: 200000, Columns: []*db.ColumnStats{
			{Name: "status", DataType: "varchar", DistinctCount: 5},
			{Name: "amount", DataType: "decimal", DistinctCount: 10000},
		}},
	}
	info.Stats.InitColumnsMap()
	selectivity, ok := hypotheticalEqualityPrefixSelectivityForTable(match, info)
	if !ok || math.Abs(selectivity-0.2) > 1e-9 {
		t.Fatalf("sample-undercounted prefix selectivity=%v ok=%v, want 0.2 true", selectivity, ok)
	}
}

func TestRangeBoundsFallBackToClassifiedConditionValue(t *testing.T) {
	lower, upper, includeLower, includeUpper := rangeBoundsForOpCondition(&explain.OpCondition{
		ColumnL: "amount", Op: parser.OpGE, Code: explain.OpConditionCodeRange, Value: float64(9000),
	}, "amount")
	if lower != float64(9000) || upper != nil || !includeLower || includeUpper {
		t.Fatalf("bounds=(%v,%v,%v,%v), want [9000,+inf)", lower, upper, includeLower, includeUpper)
	}
}

func TestRangeMinMaxAcceptsDecimalStrings(t *testing.T) {
	selectivity := estimateRangeWithMinMax(float64(9000), nil, "0.00", "9999.90")
	if math.Abs(selectivity-0.0999909999099991) > 1e-12 {
		t.Fatalf("selectivity=%v, want decimal-string min/max interpolation", selectivity)
	}
	if value, ok := tryToFloat64([]byte("9000.25")); !ok || value != 9000.25 {
		t.Fatalf("byte decimal conversion=(%v,%v), want (9000.25,true)", value, ok)
	}
}

func TestHypotheticalStringRangeKeepsLowCardinalityPrefixAdjustment(t *testing.T) {
	index := db.NewVirtualIndex("users", "idx_status_city", []string{"status", "city"}, &db.IndexStats{
		Cardinality: 4000, PrefixCardinalities: []int64{4, 4000},
	})
	match := &indexMatched{Index: index, MatchedPrefixLen: 1, TotalUsableColumns: 2, RangeColumn: "city"}
	info := &db.TableInfo{
		Meta: &db.TableMeta{Name: "users", Rows: 50000},
		Stats: &db.TableStats{Table: "users", TotalRows: 50000, Columns: []*db.ColumnStats{
			{Name: "status", DataType: "int", DistinctCount: 4},
			{Name: "city", DataType: "varchar", DistinctCount: 1000},
		}},
	}
	info.Stats.InitColumnsMap()
	selectivity, ok := hypotheticalEqualityPrefixSelectivityForTable(match, info)
	if !ok || math.Abs(selectivity-0.475) > 1e-9 {
		t.Fatalf("string-range equality prefix selectivity=%v ok=%v, want 0.475 true", selectivity, ok)
	}
}

func TestJoinMemoKeepsHigherCostLowerPrefixRowsAlternative(t *testing.T) {
	cheapWide := &joinMemoEntry{plan: &PlanNode{TotalCost: 10, CostRows: 100}}
	expensiveNarrow := &joinMemoEntry{plan: &PlanNode{TotalCost: 12, CostRows: 10}}
	frontier := addJoinMemoCandidate(nil, cheapWide)
	frontier = addJoinMemoCandidate(frontier, expensiveNarrow)
	if len(frontier) != 2 {
		t.Fatalf("pareto frontier size=%d, want 2", len(frontier))
	}
	frontier = addJoinMemoCandidate(frontier, &joinMemoEntry{plan: &PlanNode{TotalCost: 15, CostRows: 200}})
	if len(frontier) != 2 {
		t.Fatalf("dominated candidate changed frontier size to %d", len(frontier))
	}
	frontier = addJoinMemoCandidate(frontier, &joinMemoEntry{plan: &PlanNode{TotalCost: 9, CostRows: 5}})
	if len(frontier) != 1 || frontier[0].plan.TotalCost != 9 {
		t.Fatalf("dominating candidate frontier=%#v", frontier)
	}
}

func TestFinalJoinChoiceIncludesWindowRootCost(t *testing.T) {
	backend := NewInternalWhatIfBackend(nil, nil)
	query := &LogicalQuery{
		Root:    explain.NewVirtualTable(parser.NewCIStr("join"), explain.VTableJoin, nil),
		Windows: []LogicalWindow{{PartitionColumns: []string{"user_id"}}},
	}
	cheapWide := &joinMemoEntry{plan: &PlanNode{TotalCost: 10, OutputRows: 100, CostRows: 1000, Pipeline: true}}
	expensiveNarrow := &joinMemoEntry{plan: &PlanNode{TotalCost: 20, OutputRows: 100, CostRows: 100, Pipeline: true}}
	best, root := backend.cheapestJoinMemoEntryWithRootOperators(query,
		[]*joinMemoEntry{cheapWide, expensiveNarrow}, &PhysicalDesign{})
	if best != expensiveNarrow || root == nil || root.TotalCost != 120 {
		t.Fatalf("best=%#v root=%#v, want lower total after window sort", best, root)
	}
}

func TestOuterAntiJoinAppliesPostJoinFilterToHashCost(t *testing.T) {
	rootTable := explain.NewVirtualTable(parser.NewCIStr("joined"), explain.VTableJoin, nil)
	rootTable.WhereExpr = parser.NewIsNullExpr(parser.NewColumnNameExpr(parser.NewColumnName("", "l", "id")), false)
	query := &LogicalQuery{
		Root: rootTable,
		Tables: []*LogicalTable{
			{ID: 0, Alias: "u", RealName: "users"},
			{ID: 1, Alias: "l", RealName: "logs"},
		},
	}
	preserved := &PlanNode{TotalCost: 100, CostRows: 100}
	inner := &PlanNode{TotalCost: 100, CostRows: 100}
	join := &PlanNode{TotalCost: 1200, StartupCost: 100, CostRows: 10000}
	applyOuterAntiFilterCost(query, join, preserved, inner, map[int]bool{1: true})
	if join.TotalCost != 300 || join.CostRows != 1000 {
		t.Fatalf("outer anti cost=%.2f rows=%d, want 300 and 1000", join.TotalCost, join.CostRows)
	}
}

func TestWindowFrameDoesNotAddRuntimeSurchargeToQueryCost(t *testing.T) {
	backend := NewInternalWhatIfBackend(nil, nil)
	query := &LogicalQuery{Windows: []LogicalWindow{{PartitionColumns: []string{"user_id"}, HasFrame: true}}}
	root := &PlanNode{TotalCost: 100, OutputRows: 1000, CostRows: 1000, Pipeline: true}
	window := backend.applyWindowOperators(query, root, &PhysicalDesign{})
	if window.TotalCost != 1100 {
		t.Fatalf("window query cost=%.2f, want access 100 + sort 1000", window.TotalCost)
	}
}

func TestClassicSingleTableChoosesAccessBeforeWindowCost(t *testing.T) {
	backend := NewInternalWhatIfBackend(nil, nil)
	query := &LogicalQuery{Windows: []LogicalWindow{{PartitionColumns: []string{"user_id"}}}}
	scan := &AccessPathEstimate{
		AccessMethod: AccessMethodTableScan, TotalCost: 10, RunCost: 10,
		OutputRows: 10, CostRows: 10, RowsExamined: 100,
	}
	index := &AccessPathEstimate{
		AccessMethod: AccessMethodIndexRef, TotalCost: 5, RunCost: 5,
		OutputRows: 100, CostRows: 100, RowsExamined: 100,
		IndexUsed: "idx_status", UsedIndexes: []IndexRef{{Table: "orders", Name: "idx_status"}},
	}

	selected := selectClassicSingleTableAccessPath([]*AccessPathEstimate{scan, index})
	if selected != index {
		t.Fatalf("selected access path=%#v, want cheaper index leaf", selected)
	}
	selectedRoot := backend.applyWindowOperators(query, selected.PlanNode(tableKey("orders"), "orders", "orders"), &PhysicalDesign{})
	scanRoot := backend.applyWindowOperators(query, scan.PlanNode(tableKey("orders"), "orders", "orders"), &PhysicalDesign{})
	if selectedRoot.TotalCost <= scanRoot.TotalCost {
		t.Fatalf("test setup requires window-wrapped index cost %.2f > scan cost %.2f", selectedRoot.TotalCost, scanRoot.TotalCost)
	}
}

func TestSelectSubqueryAliasSortUsesMySQLRootAccounting(t *testing.T) {
	stmt, err := parser.ParseOneStmt("SELECT u.id, (SELECT MAX(o.amount) FROM orders o WHERE o.user_id=u.id) AS max_amount FROM users u ORDER BY max_amount")
	if err != nil {
		t.Fatal(err)
	}
	custom := parser.ConvertTiDBStmtToCustom(stmt)
	if !orderByUsesSelectSubqueryAlias(custom) {
		t.Fatal("ORDER BY select-list subquery alias was not detected")
	}
	qualified, err := parser.ParseOneStmt("SELECT (SELECT MAX(o.amount) FROM orders o WHERE o.user_id=u.id) AS id FROM users u ORDER BY u.id")
	if err != nil {
		t.Fatal(err)
	}
	if orderByUsesSelectSubqueryAlias(parser.ConvertTiDBStmtToCustom(qualified)) {
		t.Fatal("ORDER BY u.id must use the input column even when the subquery is aliased as id")
	}
}

func TestGroupedInMaterializationKeepsRootQueryCost(t *testing.T) {
	outerRoot := explain.NewVirtualTable(parser.NewCIStr("users"), explain.VTablePhysical, nil)
	outerRoot.WhereExpr = &parser.PatternInExpr{
		Expr: parser.NewColumnNameExpr(parser.NewColumnName("", "users", "id")),
		Sel:  &parser.SubqueryExpr{},
	}
	groupedRoot := explain.NewVirtualTable(parser.NewCIStr("orders"), explain.VTablePhysical, nil)
	groupedRoot.GroupFields.Add(explain.NewVirtualField(
		parser.NewColumnName("", "orders", "user_id"), explain.VFieldGroup))
	query := &LogicalQuery{Root: outerRoot, Tables: []*LogicalTable{{ID: 0, RealName: "users", Relation: tableKey("users")}}}
	subquery := &LogicalSubquery{Location: "WHERE", Query: &LogicalQuery{Root: groupedRoot}}
	primary := db.NewVirtualIndex("users", "PRIMARY", []string{"id"}, &db.IndexStats{IsPrimary: true, IsUnique: true})
	primary.Exist = true
	design := &PhysicalDesign{Tables: map[relation.Key]*TablePhysicalDesign{
		tableKey("users"): {ExistingIndexes: []*db.VirtualIndex{primary}},
	}}
	outer := &PlanNode{TotalCost: 5069, StartupCost: 10, RunCost: 5059, OutputRows: 50000, CostRows: 50000, RowsExamined: 50000, Pipeline: true}
	inner := &PlanNode{TotalCost: 20000, OutputRows: 6000, CostRows: 6000, RowsExamined: 200000}
	plan := NewInternalWhatIfBackend(nil, nil).buildMaterializedInLookupPlan(query, outer, inner, subquery, design)
	if plan == nil || plan.TotalCost != outer.TotalCost || plan.CostRows != outer.CostRows {
		t.Fatalf("grouped IN root plan=%#v, want outer query cost only", plan)
	}
}

func TestMaterializedInLookupSeparatesLogicalAndCostRows(t *testing.T) {
	outerRoot := explain.NewVirtualTable(parser.NewCIStr("users"), explain.VTablePhysical, nil)
	outerRoot.WhereExpr = &parser.PatternInExpr{
		Expr: parser.NewColumnNameExpr(parser.NewColumnName("", "users", "id")),
		Sel:  &parser.SubqueryExpr{},
	}
	query := &LogicalQuery{Root: outerRoot, Tables: []*LogicalTable{{ID: 0, RealName: "users", Relation: tableKey("users")}}}
	subquery := &LogicalSubquery{Location: "WHERE", Query: &LogicalQuery{}}
	primary := db.NewVirtualIndex("users", "PRIMARY", []string{"id"}, &db.IndexStats{IsPrimary: true, IsUnique: true})
	primary.Exist = true
	design := &PhysicalDesign{Tables: map[relation.Key]*TablePhysicalDesign{
		tableKey("users"): {ExistingIndexes: []*db.VirtualIndex{primary}},
	}}
	outer := &PlanNode{OutputRows: 20000, CostRows: 20000, Pipeline: true}
	inner := &PlanNode{TotalCost: 1000, OutputRows: 6666, CostRows: 13332, RowsExamined: 13332, Pipeline: true}

	plan := NewInternalWhatIfBackend(nil, nil).buildMaterializedInLookupPlan(query, outer, inner, subquery, design)
	if plan == nil {
		t.Fatal("materialized IN lookup plan is nil")
	}
	if plan.OutputRows != inner.OutputRows {
		t.Fatalf("materialized IN output rows = %d, want logical inner rows %d", plan.OutputRows, inner.OutputRows)
	}
	if plan.CostRows != inner.CostRows {
		t.Fatalf("materialized IN cost rows = %d, want physical inner cost rows %d", plan.CostRows, inner.CostRows)
	}
}

func TestHistogramRangeBeyondMaximumIsEmpty(t *testing.T) {
	info := &db.TableInfo{
		Meta: &db.TableMeta{Name: "gc_orders", Rows: 200000},
		Stats: &db.TableStats{Table: "gc_orders", TotalRows: 200000, Histograms: map[string]*db.Histogram{
			"created_at": {
				ColumnName: "created_at", HistogramType: "equi-height", DataType: "datetime",
				Buckets: []db.HistogramBucket{{
					LowerBound: "2024-01-01 00:00:00", UpperBound: "2024-05-18 21:19:00", Frequency: 1,
				}},
			},
		}},
	}
	selectivity := getHistogramRangeSelectivity("created_at", "2024-06-01 00:00:00", nil, true, false, info)
	if selectivity != 0 {
		t.Fatalf("range beyond histogram maximum selectivity=%v, want 0", selectivity)
	}
}

func TestClassicMySQLUnionDistinctCostSumsQueryBlocks(t *testing.T) {
	backend := NewInternalWhatIfBackend(nil, nil)
	left := &PlanNode{TotalCost: 20160.65, OutputRows: 19928, RowsExamined: 199284, Pipeline: true}
	right := &PlanNode{TotalCost: 20162.75, OutputRows: 19930, RowsExamined: 199305, Pipeline: true}
	root := backend.combineSetPlans(left, right, parser.Union)
	assertCostWithin(t, "union distinct statement cost", root.TotalCost, 40323.40, 0.0001)
	if root.Pipeline {
		t.Fatal("UNION DISTINCT must remain a blocking operator")
	}
}

func TestIndexMergeIntersectionRejectsOverlappingCompositeIndexes(t *testing.T) {
	composite := &IndexCandidate{Index: db.NewVirtualIndex("users", "idx_city_age_status",
		[]string{"city", "age", "status"}, &db.IndexStats{})}
	status := &IndexCandidate{Index: db.NewVirtualIndex("users", "idx_status", []string{"status"}, &db.IndexStats{})}
	if !intersectionCandidateOverlaps([]*IndexCandidate{composite}, status) {
		t.Fatal("overlapping status keypart must not form a redundant index-merge intersection")
	}
	id := &IndexCandidate{Index: db.NewVirtualIndex("users", "idx_id", []string{"id"}, &db.IndexStats{})}
	if intersectionCandidateOverlaps([]*IndexCandidate{composite}, id) {
		t.Fatal("disjoint indexes should remain eligible for intersection")
	}
}

func TestParameterizedLookupFanoutStabilizesSampledForeignKey(t *testing.T) {
	stats := &db.TableStats{TotalRows: 200000, Columns: []*db.ColumnStats{{
		Name: "user_id", DataType: "bigint", DistinctCount: 60000, MinValue: int64(1), MaxValue: int64(50000),
	}}}
	stats.InitColumnsMap()
	info := &db.TableInfo{Meta: &db.TableMeta{Name: "orders", Rows: 200000}, Stats: stats}
	index := db.NewVirtualIndex("orders", "idx_user", []string{"user_id"}, &db.IndexStats{
		Cardinality: 60000, PrefixCardinalities: []int64{60000},
	})
	if got := classicRowsPerLookup(info, index, 1); got != 4 {
		t.Fatalf("rows per lookup=%d, want truncated MySQL-style fanout 4", got)
	}
}

func assertCostWithin(t *testing.T, name string, got, want, tolerance float64) {
	t.Helper()
	relative := math.Abs(got-want) / math.Max(math.Abs(want), 1)
	if relative > tolerance {
		t.Fatalf("%s cost=%.4f want=%.4f relative_error=%.2f%%", name, got, want, relative*100)
	}
}
