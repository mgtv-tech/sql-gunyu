package cost

import (
	"context"
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/stretchr/testify/require"
)

func buildCatalogTestVirtualIndex(table, name string, cols []string, parts map[string]db.CatalogIndexPart, stats *db.IndexStats) *db.VirtualIndex {
	metaCols := make([]*db.IndexColMeta, len(cols))
	for i, col := range cols {
		metaCols[i] = &db.IndexColMeta{
			IndexName:   name,
			ColumnName:  col,
			ColumnNameL: col,
			SeqInIndex:  i + 1,
		}
	}
	info := (&db.TableIndexInfo{
		Meta: &db.TableIndexMeta{
			Table:   table,
			Name:    name,
			Columns: metaCols,
		},
		Stats: stats,
	}).WithCatalogPartSnapshot(parts)
	return db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{info})[0]
}

func TestJoinAccessOrderingRejectsUnorderedMixedDirectionPrefixAndMultiPartition(t *testing.T) {
	boolPtr := func(v bool) *bool { return &v }
	for _, tc := range []struct {
		name        string
		cols        []string
		parts       map[string]db.CatalogIndexPart
		partitions  []*db.PartitionMeta
		where       string
		orderBy     string
		wantSort    bool
		wantDir     string
		wantNoOrder bool
	}{
		{
			name: "qualifying_mixed_direction_forward_match",
			cols: []string{"age", "id"},
			parts: map[string]db.CatalogIndexPart{
				"age": {FullWidth: boolPtr(true), Collation: "A", IndexType: "BTREE"},
				"id":  {FullWidth: boolPtr(true), Collation: "D", IndexType: "BTREE"},
			},
			where:    "u.age >= 20",
			orderBy:  "u.age ASC, u.id DESC",
			wantSort: false,
			wantDir:  "ASC",
		},
		{
			name: "qualifying_desc_index_backward_scan",
			cols: []string{"age"},
			parts: map[string]db.CatalogIndexPart{
				"age": {FullWidth: boolPtr(true), Collation: "D", IndexType: "BTREE"},
			},
			where:    "u.age >= 20",
			orderBy:  "u.age ASC",
			wantSort: false,
			wantDir:  "ASC",
		},
		{
			name: "counterexample_mixed_direction_mismatch_retains_sort",
			cols: []string{"age", "id"},
			parts: map[string]db.CatalogIndexPart{
				"age": {FullWidth: boolPtr(true), Collation: "A", IndexType: "BTREE"},
				"id":  {FullWidth: boolPtr(true), Collation: "D", IndexType: "BTREE"},
			},
			where:    "u.age >= 20",
			orderBy:  "u.age ASC, u.id ASC",
			wantSort: true,
		},
		{
			name: "counterexample_mixed_direction_reverse_range_retains_sort",
			cols: []string{"age", "id"},
			parts: map[string]db.CatalogIndexPart{
				"age": {FullWidth: boolPtr(true), Collation: "A", IndexType: "BTREE"},
				"id":  {FullWidth: boolPtr(true), Collation: "D", IndexType: "BTREE"},
			},
			where:    "u.age >= 20",
			orderBy:  "u.age DESC, u.id ASC",
			wantSort: true,
		},
		{
			name: "counterexample_hash_index_retains_sort",
			cols: []string{"age"},
			parts: map[string]db.CatalogIndexPart{
				"age": {FullWidth: boolPtr(true), Collation: "", IndexType: "HASH"},
			},
			where:       "u.age = 25",
			orderBy:     "u.age ASC",
			wantSort:    true,
			wantNoOrder: true,
		},
		{
			name: "counterexample_fulltext_index_retains_sort",
			cols: []string{"city"},
			parts: map[string]db.CatalogIndexPart{
				"city": {FullWidth: boolPtr(true), Collation: "", IndexType: "FULLTEXT"},
			},
			where:       "u.city = 'paris'",
			orderBy:     "u.city ASC",
			wantSort:    true,
			wantNoOrder: true,
		},
		{
			name: "counterexample_prefix_index_retains_sort",
			cols: []string{"city"},
			parts: map[string]db.CatalogIndexPart{
				"city": {FullWidth: boolPtr(false), Collation: "A", IndexType: "BTREE"},
			},
			where:       "u.city >= 'a'",
			orderBy:     "u.city ASC",
			wantSort:    true,
			wantNoOrder: true,
		},
		{
			name: "counterexample_multi_partition_retains_sort",
			cols: []string{"age"},
			parts: map[string]db.CatalogIndexPart{
				"age": {FullWidth: boolPtr(true), Collation: "A", IndexType: "BTREE"},
			},
			partitions: []*db.PartitionMeta{
				{Name: "p0", Method: "HASH", Expression: "id", OrdinalPosition: 1, Rows: 5000, DataLength: 819200},
				{Name: "p1", Method: "HASH", Expression: "id", OrdinalPosition: 2, Rows: 5000, DataLength: 819200},
			},
			where:       "u.age >= 20",
			orderBy:     "u.age ASC",
			wantSort:    true,
			wantNoOrder: true,
		},
		{
			name: "qualifying_single_pruned_partition_eliminates_sort",
			cols: []string{"age"},
			parts: map[string]db.CatalogIndexPart{
				"age": {FullWidth: boolPtr(true), Collation: "A", IndexType: "BTREE"},
			},
			partitions: []*db.PartitionMeta{
				{Name: "p0", Method: "RANGE", Expression: "age", Description: "50", OrdinalPosition: 1, Rows: 5000, DataLength: 819200},
				{Name: "p1", Method: "RANGE", Expression: "age", Description: "MAXVALUE", OrdinalPosition: 2, Rows: 5000, DataLength: 819200},
			},
			where:    "u.age >= 10 AND u.age < 40",
			orderBy:  "u.age ASC",
			wantSort: false,
			wantDir:  "ASC",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := "SELECT u.id FROM users u FORCE INDEX (idx_test) JOIN orders o ON o.user_id = u.id WHERE " + tc.where + " ORDER BY " + tc.orderBy
			stmt := testParseSQLToNode(t, sql)
			root, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
			require.NoError(t, err)
			query, err := BuildLogicalQuery(stmt, root)
			require.NoError(t, err)

			info := createTestTableInfo("users", 10000)
			info.Meta.Engine = "InnoDB"
			info.Meta.Columns = []*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint"},
				{Name: "age", NameL: "age", DataType: "int"},
				{Name: "city", NameL: "city", DataType: "varchar"},
			}
			info.Meta.Partitions = tc.partitions
			idx := buildCatalogTestVirtualIndex("users", "idx_test", tc.cols, tc.parts, &db.IndexStats{
				Name:                "idx_test",
				Cardinality:         10000,
				PrefixCardinalities: make([]int64, len(tc.cols)),
			})
			for i := range idx.Statistics.PrefixCardinalities {
				idx.Statistics.PrefixCardinalities[i] = 1000
			}
			infos := keyedTableInfos(map[string]*db.TableInfo{"users": info})
			design := NewPhysicalDesign(infos)
			design.Tables[tableKey("users")].ExistingIndexes = []*db.VirtualIndex{idx}

			backend := NewInternalWhatIfBackend(nil, infos)
			options := RecommendationOptimizeOptions()
			options.PlanConstraints = BuildPlanConstraints(root)

			var table *LogicalTable
			for _, candidate := range query.Tables {
				if candidate.Alias == "u" {
					table = candidate
				}
			}
			require.NotNil(t, table)
			entry, err := backend.estimateJoinBaseTable(context.Background(), table, design, nil, options)
			require.NoError(t, err)
			require.NotNil(t, entry)
			if tc.wantNoOrder {
				require.Empty(t, entry.plan.Properties.Ordering, "invalid index must not claim physical ordering")
			}

			inner := &PlanNode{TotalCost: 1, OutputRows: 1, CostRows: 1, Pipeline: true}
			join := buildNestedLoopPlan(entry.plan, inner, entry.plan.OutputRows, entry.plan.CostRows, query.Joins)
			plan := backend.applyJoinRootOperatorsWithOptions(query, join, design, options)
			require.Equal(t, tc.wantSort, plan.Operator == PlanSort)
			if !tc.wantSort && tc.wantDir != "" {
				require.NotEmpty(t, plan.Properties.Ordering)
				require.Equal(t, tc.wantDir, plan.Properties.Ordering[0].Direction)
			}
		})
	}
}

func TestSharedCTEMaterializationPreservedInJoinSubqueryComparison(t *testing.T) {
	makeTable := func(name string, rows int64, cols []*db.TableColumnMeta, idxCols [][]string) *db.TableInfo {
		info := createTestTableInfo(name, rows)
		info.Meta.Schema = "testdb"
		info.Meta.Engine = "InnoDB"
		info.Meta.Columns = cols
		for i, c := range cols {
			info.Columns = append(info.Columns, &db.TableColumnInfo{Meta: c})
			info.Stats.Columns = append(info.Stats.Columns, &db.ColumnStats{
				Name:          c.Name,
				DataType:      c.DataType,
				DistinctCount: maxInt64(rows/10, 1),
			})
			_ = i
		}
		info.Stats.InitColumnsMap()
		for _, ic := range idxCols {
			idxName := "idx_" + name + "_" + ic[0]
			isPrimary := ic[0] == "id" && len(ic) == 1
			if isPrimary {
				idxName = "PRIMARY"
			}
			metaCols := make([]*db.IndexColMeta, len(ic))
			parts := make(map[string]db.CatalogIndexPart, len(ic))
			tTrue := true
			for i, col := range ic {
				metaCols[i] = &db.IndexColMeta{
					IndexName:   idxName,
					ColumnName:  col,
					ColumnNameL: col,
					IsUnique:    isPrimary,
					IsPrimary:   isPrimary,
					SeqInIndex:  i + 1,
					Cardinality: rows,
				}
				parts[col] = db.CatalogIndexPart{FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"}
			}
			ti := (&db.TableIndexInfo{
				Meta: &db.TableIndexMeta{
					Table:   name,
					Name:    idxName,
					Columns: metaCols,
				},
				Stats: &db.IndexStats{
					Name:                idxName,
					IsUnique:            isPrimary,
					IsPrimary:           isPrimary,
					Cardinality:         rows,
					PrefixCardinalities: make([]int64, len(ic)),
					LeafPages:           maxInt64(rows/200, 1),
					IndexPages:          maxInt64(rows/180, 1),
					TreeHeight:          2,
				},
			}).WithCatalogPartSnapshot(parts)
			for i := range ti.Stats.PrefixCardinalities {
				ti.Stats.PrefixCardinalities[i] = rows
			}
			info.Indexes = append(info.Indexes, ti)
		}
		return info
	}

	customers := makeTable("customers", 10000, []*db.TableColumnMeta{
		{Name: "id", NameL: "id", DataType: "bigint", PrimaryKey: true},
		{Name: "tenant_id", NameL: "tenant_id", DataType: "bigint"},
	}, [][]string{{"id"}, {"tenant_id", "id"}})
	orders := makeTable("orders", 200000, []*db.TableColumnMeta{
		{Name: "id", NameL: "id", DataType: "bigint", PrimaryKey: true},
		{Name: "customer_id", NameL: "customer_id", DataType: "bigint"},
		{Name: "status", NameL: "status", DataType: "varchar"},
	}, [][]string{{"id"}})
	items := makeTable("order_items", 50000, []*db.TableColumnMeta{
		{Name: "id", NameL: "id", DataType: "bigint", PrimaryKey: true},
		{Name: "customer_id", NameL: "customer_id", DataType: "bigint"},
		{Name: "sku_id", NameL: "sku_id", DataType: "bigint"},
	}, [][]string{{"id"}, {"customer_id", "sku_id"}})

	infos := map[relation.Key]*db.TableInfo{
		{Database: "testdb", Table: "customers"}:   customers,
		{Database: "testdb", Table: "orders"}:      orders,
		{Database: "testdb", Table: "order_items"}: items,
	}

	var hasCTEConsumer func(*PlanNode) bool
	hasCTEConsumer = func(node *PlanNode) bool {
		if node == nil {
			return false
		}
		if v, _ := node.Details["cte_consumer"].(bool); v {
			return true
		}
		for _, ch := range node.Children {
			if hasCTEConsumer(ch) {
				return true
			}
		}
		return false
	}

	for _, tc := range []struct {
		name string
		sql  string
	}{
		{
			name: "shared_cte_with_positive_exists_order_limit",
			sql: `WITH shared_orders AS (
				SELECT id, customer_id FROM orders WHERE status = 'PAID'
			)
			SELECT c.id
			FROM customers c
			JOIN shared_orders s1 ON s1.customer_id = c.id
			JOIN shared_orders s2 ON s2.id = s1.id
			WHERE c.tenant_id = 7
			  AND EXISTS (SELECT 1 FROM order_items i WHERE i.customer_id = c.id AND i.sku_id = 99)
			ORDER BY c.id
			LIMIT 10`,
		},
		{
			name: "shared_cte_with_not_exists_order_limit",
			sql: `WITH shared_orders AS (
				SELECT id, customer_id FROM orders WHERE status = 'PAID'
			)
			SELECT c.id
			FROM customers c
			JOIN shared_orders s1 ON s1.customer_id = c.id
			JOIN shared_orders s2 ON s2.id = s1.id
			WHERE c.tenant_id = 7
			  AND NOT EXISTS (SELECT 1 FROM order_items i WHERE i.customer_id = c.id AND i.sku_id = 99)
			ORDER BY c.id
			LIMIT 10`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stmt := testParseSQLToNode(t, tc.sql)
			stmt.SetText(tc.sql)
			vtable, err := explain.NewVirtualTableBuilder().WithDefaultDatabase("testdb").BuildVirtualTable(stmt)
			require.NoError(t, err)
			query, err := BuildLogicalQuery(stmt, vtable)
			require.NoError(t, err)

			backend := NewInternalWhatIfBackend(nil, infos)
			design := NewPhysicalDesign(infos)
			options := RecommendationOptimizeOptions()

			require.Len(t, query.CTEs, 1)
			producer, err := backend.Optimize(context.Background(), query.CTEs[0].Definition, design, options)
			require.NoError(t, err)
			require.True(t, producer.Valid)

			plan, err := backend.Optimize(context.Background(), query, design, options)
			require.NoError(t, err)
			require.True(t, plan.Valid)

			require.True(t, hasCTEConsumer(plan.Root), "test fixture must exercise shared CTE materialization")
			mat := findCorrelatedSubqueryTestPlanNode(plan.Root, PlanCTEMaterialize)
			require.NotNil(t, mat, "CTE_TEMP_SCAN consumer must never appear without enclosing PlanCTEMaterialize")
			require.Len(t, mat.Children, 2, "PlanCTEMaterialize must retain both consumer and producer children")
			require.NotNil(t, mat.Children[1], "PlanCTEMaterialize must retain its producer subtree")
			require.Greater(t, plan.TotalCost, producer.TotalCost, "shared CTE plan cost must include producer and write cost")
		})
	}
}

func TestReapplyPostFilterRootOperatorsDoesNotSortAboveLimit(t *testing.T) {
	stmt := testParseSQLToNode(t, `SELECT u.id
		FROM users u
		JOIN orders o ON o.user_id = u.id
		WHERE u.age = 25
		  AND EXISTS (SELECT 1 FROM orders o2 WHERE o2.user_id = u.id)
		ORDER BY u.city DESC
		LIMIT 10`)
	root, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
	require.NoError(t, err)
	query, err := BuildLogicalQuery(stmt, root)
	require.NoError(t, err)

	backend := NewInternalWhatIfBackend(nil, nil)
	scan := &PlanNode{
		Operator:     PlanIndexScan,
		TotalCost:    100,
		OutputRows:   500,
		CostRows:     500,
		RowsExamined: 500,
		Pipeline:     true,
		Details:      map[string]any{"scan_direction": "BACKWARD"},
	}
	join := &PlanNode{
		Operator:     PlanNestedLoopJoin,
		Children:     []*PlanNode{scan, {Operator: PlanIndexScan, TotalCost: 1, OutputRows: 1, CostRows: 1, Pipeline: true}},
		TotalCost:    200,
		OutputRows:   500,
		CostRows:     500,
		RowsExamined: 1000,
		Pipeline:     true,
	}
	fm := &PlanNode{
		Operator:     PlanFirstMatch,
		Children:     []*PlanNode{join, {Operator: PlanIndexScan, TotalCost: 1, OutputRows: 1, CostRows: 1, Pipeline: true}},
		TotalCost:    300,
		OutputRows:   250,
		CostRows:     250,
		RowsExamined: 1500,
		Pipeline:     true,
	}
	limitOp := &PlanNode{
		Operator: PlanLimit,
		Children: []*PlanNode{join},
		Details:  map[string]any{"count": int64(10), "offset": int64(0)},
	}
	reapplied := backend.reapplyPostFilterRootOperators(query, fm, []*PlanNode{limitOp}, nil, DefaultGlobalOptimizeOptions(), false, true)
	require.NotNil(t, reapplied)
	require.Equal(t, PlanLimit, reapplied.Operator, "ordered LIMIT plan must not be wrapped by a spurious PlanSort above PlanLimit")
	require.Nil(t, findCorrelatedSubqueryTestPlanNode(reapplied, PlanSort))
}

func TestCostTimeSecondsIsIndependentOfHostTimezone(t *testing.T) {
	shanghai := time.FixedZone("UTC+8", 8*3600)
	pst := time.FixedZone("UTC-8", -8*3600)

	origLocal := time.Local
	t.Cleanup(func() { time.Local = origLocal })

	info := createTestTableInfo("events", 10000)
	info.Stats.Histograms = map[string]*db.Histogram{
		"created_at": {
			HistogramType: "equi-height",
			DataType:      "datetime",
			Buckets: []db.HistogramBucket{
				{LowerBound: "2024-01-01T00:00:00+08:00", UpperBound: "2024-07-01T00:00:00+08:00", Frequency: 0.5, DistinctCount: 1000},
				{LowerBound: "2024-07-01T00:00:00+08:00", UpperBound: "2025-01-01T00:00:00+08:00", Frequency: 1.0, DistinctCount: 1000},
			},
		},
	}

	time.Local = shanghai
	selShanghai := getHistogramRangeSelectivity("created_at", "2024-04-01", "2024-10-01", true, false, info)

	time.Local = pst
	selPST := getHistogramRangeSelectivity("created_at", "2024-04-01", "2024-10-01", true, false, info)

	time.Local = time.UTC
	selUTC := getHistogramRangeSelectivity("created_at", "2024-04-01", "2024-10-01", true, false, info)

	require.Greater(t, selShanghai, 0.0)
	require.InDelta(t, selShanghai, selPST, 1e-12)
	require.InDelta(t, selShanghai, selUTC, 1e-12)
}
