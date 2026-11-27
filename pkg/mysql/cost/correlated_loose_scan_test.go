package cost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestCorrelatedLooseScanPricesQualifyingGroupsAndLookupResidual(t *testing.T) {
	for _, tc := range []struct {
		name      string
		filter    string
		matching  int
		duplicate bool
		residuals int
	}{
		{"distinct matching keys", "p.age > 18 AND ", 200, false, 1},
		{"repeated matching keys", "", 500, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, query, design, groups := looseScanFixture(t, tc.filter, "d.age = 2", tc.matching, tc.duplicate)
			subquery := query.Subqueries[0]
			outer := &PlanNode{OutputRows: 250}
			options := RecommendationOptimizeOptions()
			require.Nil(t, b.buildCorrelatedLooseScanSubqueryPlan(query, outer, subquery, NewPhysicalDesign(b.TableInfos), options))
			plan := b.buildCorrelatedLooseScanSubqueryPlan(query, outer, subquery, design, options)
			require.NotNil(t, plan)
			require.Len(t, plan.Children, 2)
			scan, probe := plan.Children[0], plan.Children[1]
			rates := NewCostContext(nil).Cost
			require.Equal(t, outer.OutputRows, plan.OutputRows)
			require.Equal(t, int64(1000), scan.RowsExamined)
			require.Equal(t, "eq_ref", probe.Details["access_method"])
			require.Equal(t, "parent_key", probe.UsedIndexes[0].Name)
			require.Equal(t, "detail_key", scan.UsedIndexes[0].Name)
			// Every matching row could have its own key. With only a marginal,
			// no smaller probe estimate is justified by the full-table fanout.
			assertedProbes, _ := plan.Details["distinct_rows"].(int64)
			require.GreaterOrEqual(t, assertedProbes, int64(groups))
			require.Equal(t, int64(tc.matching), assertedProbes)
			require.Equal(t, scan.RowsExamined+assertedProbes, plan.RowsExamined)
			require.GreaterOrEqual(t, scan.TotalCost, float64(scan.RowsExamined)*rates.RowEvaluateCost)
			costCtx := NewCostContext(nil)
			costCtx.wholeQueryCost = true
			outerInfo := b.TableInfos[tableKey("users")]
			var parentKeyIdx *db.VirtualIndex
			for _, idx := range design.Tables[tableKey("users")].AddedIndexes {
				if idx.Name == "parent_key" {
					parentKeyIdx = idx
					break
				}
			}
			wantReadCost := refReadCost(costCtx, outerInfo, parentKeyIdx, 1, false)
			require.InDelta(t, wantReadCost+float64(1+tc.residuals)*rates.RowEvaluateCost, probe.TotalCost, 1e-9)
			require.InDelta(t, scan.TotalCost+float64(assertedProbes)*probe.TotalCost, plan.TotalCost, 1e-9)
		})
	}
}

func TestCorrelatedLooseScanRequiresBoundConjunctionAndUniqueLookup(t *testing.T) {
	for _, tc := range []struct {
		name, predicate string
		matches         int
		parentKey       []string
	}{
		{"disjunction", "(d.age = 2 OR d.age = 3)", 200, nil},
		{"additional residual", "d.age = 2 AND d.id > 15", 200, nil},
		{"unobserved suffix", "d.age = 2", 0, nil},
		{"only a unique composite key", "d.age = 2", 200, []string{"id", "age"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, query, design, _ := looseScanFixture(t, "", tc.predicate, tc.matches, false)
			if tc.parentKey != nil {
				design.Tables[tableKey("users")].AddedIndexes[0] = db.NewVirtualIndex(
					"users", "parent_key", tc.parentKey, &db.IndexStats{IsUnique: true})
			}
			require.Nil(t, b.buildCorrelatedLooseScanSubqueryPlan(query, &PlanNode{OutputRows: 10},
				query.Subqueries[0], design, RecommendationOptimizeOptions()))
		})
	}
}

func TestCorrelatedLooseScanRequiresClusteredNonNullKeys(t *testing.T) {
	for _, name := range []string{"nullable correlation key", "nonclustered primary key"} {
		t.Run(name, func(t *testing.T) {
			b, query, design, _ := looseScanFixture(t, "", "d.age = 2", 200, false)
			info := b.TableInfos[tableKey("users")]
			if name == "nullable correlation key" {
				info.GetColumn("city").IsNullable = true
			} else {
				info.Meta.Engine = "MyISAM"
			}
			require.Nil(t, b.buildCorrelatedLooseScanSubqueryPlan(query, &PlanNode{OutputRows: 10},
				query.Subqueries[0], design, RecommendationOptimizeOptions()))
		})
	}
}

func TestCorrelatedLooseScanDoesNotReusePreviousWholeQueryCosts(t *testing.T) {
	b, query, design, _ := looseScanFixture(t, "", "d.age = 2", 200, false)
	query.Statement.SetText("SELECT p.id FROM users p WHERE EXISTS (SELECT 1 FROM users d WHERE d.city = p.id AND d.age = 2)")
	options := RecommendationOptimizeOptions()
	legacyParts := []string{
		"", RecommendationModelVersion, logicalQueryFingerprint(query),
		design.fingerprint(true), cacheStatsFingerprint(b.TableInfos, true),
		costModelFingerprint(NewCostContext(nil).Cost), optimizeOptionsFingerprint(options),
	}
	for _, version := range []string{"access-semantics-v8", "access-semantics-v9", "access-semantics-v10"} {
		legacyParts[0] = version
		legacyKey := sha256.Sum256([]byte(strings.Join(legacyParts, "|")))
		b.planCache.put(hex.EncodeToString(legacyKey[:]), &QueryPlanEstimate{Valid: true, TotalCost: 0.25})
	}
	plan, err := b.Optimize(context.Background(), query, design, options)
	require.NoError(t, err)
	require.True(t, plan.Valid)
	require.NotNil(t, plan.Root, "a cached whole-query estimate with obsolete costs was reused")
}

func TestCorrelatedLooseScanCompetesWithSemiJoinAndOrdersIndexes(t *testing.T) {
	options := RecommendationOptimizeOptions()
	ctx := context.Background()

	t.Run("winner flips between hash semi-join and loose scan by matching rows", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			matching int
			wantOp   PlanOperator
		}{
			{"high match favors hash semi-join", 800, PlanSemiJoin},
			{"low match favors loose scan", 10, PlanLooseScan},
		} {
			t.Run(tc.name, func(t *testing.T) {
				b, query, design, _ := looseScanFixture(t, "", "d.age = 2", tc.matching, false)
				outer, _, err := b.optimizeSingleTable(ctx, query, design, options)
				require.NoError(t, err)
				inner, _, err := b.optimizeSingleTable(ctx, query.Subqueries[0].Query, design, options)
				require.NoError(t, err)

				loose := b.buildCorrelatedLooseScanSubqueryPlan(query, outer.Root, query.Subqueries[0], design, options)
				semi := b.buildSemiJoinSubqueryPlan(query, outer.Root, inner.Root, query.Subqueries[0], options)
				require.NotNil(t, loose)
				require.NotNil(t, semi)

				wantBest := cheapestPlanNode(loose, semi)
				require.Equal(t, tc.wantOp, wantBest.Operator)

				got, err := b.Optimize(ctx, query, design, options)
				require.NoError(t, err)
				require.True(t, got.Valid)
				require.Equal(t, tc.wantOp, got.Root.Operator)
				require.InDelta(t, wantBest.TotalCost, got.TotalCost, 1e-6)
			})
		}
	})

	t.Run("cheapest covering index wins regardless of catalog order", func(t *testing.T) {
		narrow := db.NewVirtualIndex("users", "idx_narrow", []string{"city", "age"}, &db.IndexStats{
			Cardinality: 550, PrefixCardinalities: []int64{100, 550}, KeyLength: 8,
		})
		wide := db.NewVirtualIndex("users", "idx_wide", []string{"city", "age", "name"}, &db.IndexStats{
			Cardinality: 550, PrefixCardinalities: []int64{100, 550, 1000}, KeyLength: 128,
		})
		pk := db.NewVirtualIndex("users", "parent_key", []string{"id"}, &db.IndexStats{IsPrimary: true, IsUnique: true})

		runOrder := func(indexes []*db.VirtualIndex) *PlanNode {
			b, query, design, _ := looseScanFixture(t, "", "2 = d.age", 50, false)
			b.TableInfos[tableKey("users")].Meta.Columns = append(b.TableInfos[tableKey("users")].Meta.Columns, &db.TableColumnMeta{
				Name: "name", NameL: "name", DataType: "varchar", ColumnType: "varchar(120)", DataTypeClass: db.ColumnDataTypeString,
			})
			design.Tables[tableKey("users")].AddedIndexes = indexes
			got, err := b.Optimize(ctx, query, design, options)
			require.NoError(t, err)
			require.True(t, got.Valid)
			return got.Root
		}

		narrowFirst := runOrder([]*db.VirtualIndex{pk, narrow, wide})
		wideFirst := runOrder([]*db.VirtualIndex{pk, wide, narrow})
		require.EqualValues(t, PlanLooseScan, narrowFirst.Operator)
		require.EqualValues(t, PlanLooseScan, wideFirst.Operator)
		require.Equal(t, "idx_narrow", narrowFirst.Children[0].UsedIndexes[0].Name)
		require.Equal(t, "idx_narrow", wideFirst.Children[0].UsedIndexes[0].Name)
		require.InDelta(t, narrowFirst.TotalCost, wideFirst.TotalCost, 1e-9)
		require.Less(t, narrowFirst.TotalCost, runOrder([]*db.VirtualIndex{pk, wide}).TotalCost)
	})

	t.Run("non-covering key excludes loose scan", func(t *testing.T) {
		b, query, design, _ := looseScanFixture(t, "", "d.age = 2", 10, false)
		design.Tables[tableKey("users")].AddedIndexes = []*db.VirtualIndex{
			db.NewVirtualIndex("users", "parent_key", []string{"id"}, &db.IndexStats{IsPrimary: true, IsUnique: true}),
			db.NewVirtualIndex("users", "city_only", []string{"city"}, &db.IndexStats{Cardinality: 100, KeyLength: 4}),
		}
		got, err := b.Optimize(ctx, query, design, options)
		require.NoError(t, err)
		require.True(t, got.Valid)
		require.NotEqualValues(t, PlanLooseScan, got.Root.Operator)
	})
}

func looseScanFixture(t *testing.T, parentFilter, suffixFilter string, matching int, duplicates bool) (
	*InternalWhatIfBackend, *LogicalQuery, *PhysicalDesign, int,
) {
	t.Helper()
	stmt := testParseSQLToNode(t, "SELECT p.id FROM users p WHERE "+parentFilter+
		"EXISTS (SELECT 1 FROM users d WHERE d.city = p.id AND "+suffixFilter+")")
	root, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
	require.NoError(t, err)
	query, err := BuildLogicalQuery(stmt, root)
	require.NoError(t, err)
	require.Len(t, query.Subqueries, 1)
	info := createTestTableInfo("users", 1000)
	info.Meta.Engine = "InnoDB"
	info.Stats.MySQLVersion = util.ParseVersion("8.0.36")
	info.Stats.OptimizerSwitches = db.ParseOptimizerSwitch(enabledExistsStrategies)
	for _, column := range []string{"id", "age", "city"} {
		info.Meta.Columns = append(info.Meta.Columns, &db.TableColumnMeta{
			Name: column, NameL: column, DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt,
		})
	}
	groups := map[int]bool{}
	sample := &db.PageSample{}
	for i := 0; i < 1000; i++ {
		key := i % 500
		if duplicates {
			key = i / 2
		}
		value := 1
		if i < matching {
			value = 2
			groups[key] = true
		}
		sample.Rows = append(sample.Rows, map[string]any{"city": key, "age": value})
	}
	info.Stats.PageSamples = []*db.PageSample{sample}
	infos := keyedTableInfos(map[string]*db.TableInfo{"users": info})
	design := NewPhysicalDesign(infos)
	design.Tables[tableKey("users")].AddedIndexes = []*db.VirtualIndex{
		db.NewVirtualIndex("users", "parent_key", []string{"id"}, &db.IndexStats{IsPrimary: true, IsUnique: true}),
		db.NewVirtualIndex("users", "detail_key", []string{"city", "age"}, &db.IndexStats{
			Cardinality: 550, PrefixCardinalities: []int64{100, 550}, KeyLength: 8,
		}),
	}
	return NewInternalWhatIfBackend(nil, infos), query, design, len(groups)
}

func TestCorrelatedExistsSupportsStringLocalEqualityAndCompositePrimaryKey(t *testing.T) {
	t.Run("string local equality under utf8mb4_0900_ai_ci enables loose scan and detail range driver", func(t *testing.T) {
		stmt := testParseSQLToNode(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT 1 FROM users d WHERE d.city = p.id AND d.name = 'PAID')")
		root, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
		require.NoError(t, err)
		query, err := BuildLogicalQuery(stmt, root)
		require.NoError(t, err)

		info := createTestTableInfo("users", 1000)
		info.Meta.Engine = "InnoDB"
		info.Stats.MySQLVersion = util.ParseVersion("8.0.36")
		info.Stats.OptimizerSwitches = db.ParseOptimizerSwitch(enabledExistsStrategies)
		pkCol := &db.TableColumnMeta{Name: "id", NameL: "id", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true}
		cityCol := &db.TableColumnMeta{Name: "city", NameL: "city", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt}
		nameCol := &db.TableColumnMeta{Name: "name", NameL: "name", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"}
		info.Meta.Columns = []*db.TableColumnMeta{pkCol, cityCol, nameCol}
		info.Columns = []*db.TableColumnInfo{{Meta: pkCol}}

		sample := &db.PageSample{}
		for i := 0; i < 1000; i++ {
			st := "OPEN"
			if i < 40 {
				st = "paid" // matches 'PAID' under utf8mb4_0900_ai_ci
			}
			sample.Rows = append(sample.Rows, map[string]any{"city": i / 2, "name": st})
		}
		info.Stats.PageSamples = []*db.PageSample{sample}

		infos := keyedTableInfos(map[string]*db.TableInfo{"users": info})
		design := NewPhysicalDesign(infos)
		design.Tables[tableKey("users")].AddedIndexes = []*db.VirtualIndex{
			db.NewVirtualIndex("users", "parent_key", []string{"id"}, &db.IndexStats{IsPrimary: true, IsUnique: true}),
			db.NewVirtualIndex("users", "detail_loose", []string{"city", "name"}, &db.IndexStats{Cardinality: 550, PrefixCardinalities: []int64{100, 550}, KeyLength: 40}),
		}

		b := NewInternalWhatIfBackend(nil, infos)
		opts := RecommendationOptimizeOptions()
		loose := b.buildCorrelatedLooseScanSubqueryPlan(query, &PlanNode{OutputRows: 250, CostRows: 250}, query.Subqueries[0], design, opts)
		require.NotNil(t, loose)
		require.EqualValues(t, PlanLooseScan, loose.Operator)
		require.EqualValues(t, int64(40), loose.Details["distinct_rows"])

		// Counterexample: unsupported collation falls back (returns nil).
		nameCol.CollationName = "utf8mb4_general_ci"
		require.Nil(t, b.buildCorrelatedLooseScanSubqueryPlan(query, &PlanNode{OutputRows: 250, CostRows: 250}, query.Subqueries[0], design, opts))
	})

	t.Run("composite primary key correlation enables loose scan and duplicate weedout", func(t *testing.T) {
		stmt := testParseSQLToNode(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT 1 FROM users d WHERE d.age = p.age AND d.city = p.id AND d.name = 'PAID')")
		root, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
		require.NoError(t, err)
		query, err := BuildLogicalQuery(stmt, root)
		require.NoError(t, err)

		info := createTestTableInfo("users", 1000)
		info.Meta.Engine = "InnoDB"
		info.Stats.MySQLVersion = util.ParseVersion("8.0.36")
		info.Stats.OptimizerSwitches = db.ParseOptimizerSwitch(enabledExistsStrategies)
		ageCol := &db.TableColumnMeta{Name: "age", NameL: "age", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true}
		idCol := &db.TableColumnMeta{Name: "id", NameL: "id", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true}
		cityCol := &db.TableColumnMeta{Name: "city", NameL: "city", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt}
		nameCol := &db.TableColumnMeta{Name: "name", NameL: "name", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"}
		info.Meta.Columns = []*db.TableColumnMeta{ageCol, idCol, cityCol, nameCol}
		info.Columns = []*db.TableColumnInfo{{Meta: ageCol}, {Meta: idCol}}

		sample := &db.PageSample{}
		for i := 0; i < 1000; i++ {
			st := "OPEN"
			if i < 20 {
				st = "PAID"
			}
			sample.Rows = append(sample.Rows, map[string]any{"age": i % 5, "city": i / 2, "name": st})
		}
		info.Stats.PageSamples = []*db.PageSample{sample}

		infos := keyedTableInfos(map[string]*db.TableInfo{"users": info})
		pk := db.NewVirtualIndex("users", "PRIMARY", []string{"age", "id"}, &db.IndexStats{IsPrimary: true, IsUnique: true})
		looseIdx := db.NewVirtualIndex("users", "idx_loose", []string{"age", "city", "name"}, &db.IndexStats{Cardinality: 550, PrefixCardinalities: []int64{5, 500, 550}, KeyLength: 44})
		rangeIdx := db.NewVirtualIndex("users", "idx_range", []string{"name", "age", "city"}, &db.IndexStats{Cardinality: 550, PrefixCardinalities: []int64{2, 10, 550}, KeyLength: 44})

		design := NewPhysicalDesign(infos)
		design.Tables[tableKey("users")].AddedIndexes = []*db.VirtualIndex{pk, looseIdx, rangeIdx}

		b := NewInternalWhatIfBackend(nil, infos)
		opts := RecommendationOptimizeOptions()
		outer := &PlanNode{OutputRows: 250, CostRows: 250, TotalCost: 300, RowsExamined: 1000}

		loose := b.buildCorrelatedLooseScanSubqueryPlan(query, outer, query.Subqueries[0], design, opts)
		require.NotNil(t, loose)
		require.EqualValues(t, PlanLooseScan, loose.Operator)
		require.Equal(t, string(AccessMethodIndexEqRef), loose.Children[1].Details["access_method"])
		require.Equal(t, 2, loose.Children[1].Details["matched_prefix"])
		require.Equal(t, []string{"d.age", "d.city"}, loose.Children[1].Properties.ParameterizedBy)

		detail := &PlanNode{
			Operator:     PlanIndexScan,
			RowsExamined: 20,
			OutputRows:   20,
			CostRows:     20,
			TotalCost:    15,
			UsedIndexes:  []IndexRef{{Relation: tableKey("users"), Table: "users", Name: rangeIdx.Name}},
			Details:      map[string]any{"access_method": string(AccessMethodIndexRef)},
		}
		weedout := b.buildCorrelatedExistsRangePlan(query, outer, detail, query.Subqueries[0], design, opts)
		require.NotNil(t, weedout)
		require.EqualValues(t, PlanDuplicateWeedout, weedout.Operator)
		require.Equal(t, string(AccessMethodIndexEqRef), weedout.Children[0].Children[1].Details["access_method"])
		require.Equal(t, 2, weedout.Children[0].Children[1].Details["matched_prefix"])
		require.Equal(t, []string{"d.age", "d.city"}, weedout.Children[0].Children[1].Properties.ParameterizedBy)

		// Counterexample: if composite PK has an unbound 3rd column, both strategies reject it.
		extraCol := &db.TableColumnMeta{Name: "tenant_id", NameL: "tenant_id", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true}
		info.Meta.Columns = append(info.Meta.Columns, extraCol)
		info.Columns = append(info.Columns, &db.TableColumnInfo{Meta: extraCol})
		design.Tables[tableKey("users")].AddedIndexes[0] = db.NewVirtualIndex("users", "PRIMARY", []string{"age", "id", "tenant_id"}, &db.IndexStats{IsPrimary: true, IsUnique: true})
		require.Nil(t, b.buildCorrelatedLooseScanSubqueryPlan(query, outer, query.Subqueries[0], design, opts))
		require.Nil(t, b.buildCorrelatedExistsRangePlan(query, outer, detail, query.Subqueries[0], design, opts))
	})
}

// LooseScan rejects unordered HASH indexes; existsRequiredTableColumns handles
// case-insensitive SELECT aliases.
func TestLooseScanUnorderedGuardAndExistsProjectionAliasFold(t *testing.T) {
	info := db.NewTableInfo(&db.TableMeta{
		Schema: "app", Name: "orders", Engine: "MEMORY", Rows: 1000,
		Columns: []*db.TableColumnMeta{
			{Name: "customer_id", NameL: "customer_id", DataType: "bigint"},
			{Name: "status", NameL: "status", DataType: "int"},
		},
	})
	fullTrue := true
	rawIdx := (&db.TableIndexInfo{
		Meta: &db.TableIndexMeta{
			Table: "orders", Name: "idx_hash",
			Columns: []*db.IndexColMeta{
				{IndexName: "idx_hash", ColumnName: "customer_id", ColumnNameL: "customer_id", SeqInIndex: 1},
				{IndexName: "idx_hash", ColumnName: "status", ColumnNameL: "status", SeqInIndex: 2},
			},
		},
	}).WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
		"customer_id": {FullWidth: &fullTrue, IndexType: "HASH"},
		"status":      {FullWidth: &fullTrue, IndexType: "HASH"},
	})
	info.Indexes = []*db.TableIndexInfo{rawIdx}
	vindexes := info.GetVirtualIndexes()
	require.Len(t, vindexes, 1)
	require.True(t, vindexes[0].PartOrder(0).Unordered)
	require.Equal(t, 0, handledLooseScanPrefix(vindexes[0], info, nil, map[string]bool{"customer_id": true}),
		"LooseScan must reject unordered HASH indexes")

	// Case-insensitive SELECT alias in GROUP BY inside EXISTS block.
	stmtNode := testParseSQLToNode(t, "SELECT 1 FROM customers c WHERE EXISTS (SELECT o.a + o.b AS Total FROM orders o WHERE o.customer_id = c.id GROUP BY total)")
	sel := stmtNode.(*parser.SelectStmt)
	existsSub := sel.Where.(*parser.ExistsSubqueryExpr).Sel.(*parser.SubqueryExpr).Query.(*parser.SelectStmt)
	vt := explain.NewVirtualTable(parser.NewCIStr("orders"), explain.VTablePhysical, nil)
	vt.SelectFields.Add(&explain.VirtualField{
		SelectAlias: "Total",
		IsExpr:      true,
		Columns: []*parser.ColumnName{
			{Table: parser.NewCIStr("o"), Name: parser.NewCIStr("a")},
			{Table: parser.NewCIStr("o"), Name: parser.NewCIStr("b")},
		},
	})
	lq := &LogicalQuery{Root: vt, Tables: []*LogicalTable{{Node: vt, Alias: "o", RealName: "orders"}}}
	reqCols := existsRequiredTableColumns(lq, existsSub, lq.Tables[0])
	require.True(t, reqCols.Contains("a"), "case-insensitive alias GROUP BY total must preserve column a")
	require.True(t, reqCols.Contains("b"), "case-insensitive alias GROUP BY total must preserve column b")
}
