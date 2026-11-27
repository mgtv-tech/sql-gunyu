package optimizer

import (
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/stretchr/testify/require"
)

func buildMultiTableExistsOptimizerFixture(versionStr, switchStr string) map[string]*db.TableInfo {
	schema := testRelationDatabase()
	v := util.ParseVersion(versionStr)
	sw := db.ParseOptimizerSwitchFor(switchStr, &v)
	full := true

	makeTable := func(name string, rows int64, cols []*db.TableColumnMeta, colStats []*db.ColumnStats, indexes []*db.TableIndexInfo) *db.TableInfo {
		meta := &db.TableMeta{
			Schema:    schema,
			Name:      name,
			Engine:    "InnoDB",
			RowFormat: "Dynamic",
			Rows:      rows,
			Columns:   cols,
			ColumnMap: collections.NewMap[string, *db.TableColumnMeta](),
			Indexes:   collections.NewMap[string, *db.TableIndexMeta](),
		}
		for _, c := range cols {
			c.TableSchema = schema
			c.TableName = name
			meta.ColumnMap.Set(c.NameL, c)
		}
		stats := &db.TableStats{
			Database:          schema,
			Table:             name,
			TotalRows:         rows,
			TotalPages:        max(rows/100, 1),
			RowsPerPage:       100,
			BufferPoolSize:    128 * 1024 * 1024,
			MaxHeapTableSize:  16 * 1024 * 1024,
			MySQLVersion:      v,
			OptimizerSwitches: sw,
			Columns:           colStats,
			Histograms:        make(map[string]*db.Histogram),
		}
		stats.InitColumnsMap()

		colInfos := make([]*db.TableColumnInfo, len(cols))
		for i := range cols {
			colInfos[i] = &db.TableColumnInfo{Meta: cols[i], Stats: colStats[i]}
		}
		info := &db.TableInfo{
			Meta:               meta,
			Stats:              stats,
			PageConfig:         &db.PageConfig{PageSize: db.DefaultPageSize, RowsPerPage: 100, TotalRows: rows, EstimatedPages: max(rows/100, 1)},
			Columns:            colInfos,
			Indexes:            indexes,
			ColIndexes:         map[string][]*db.TableIndexInfo{},
			FirstColIndexes:    map[string][]*db.TableIndexInfo{},
			CompositeIndexCols: map[string][]*db.TableIndexInfo{},
		}
		for _, idx := range indexes {
			meta.Indexes.Set(idx.Meta.Name, idx.Meta)
			stats.Indexes = append(stats.Indexes, idx.Stats)
			for i, col := range idx.Meta.Columns {
				info.ColIndexes[col.ColumnNameL] = append(info.ColIndexes[col.ColumnNameL], idx)
				if i == 0 {
					info.FirstColIndexes[col.ColumnNameL] = append(info.FirstColIndexes[col.ColumnNameL], idx)
				}
				if len(idx.Meta.Columns) > 1 {
					info.CompositeIndexCols[col.ColumnNameL] = append(info.CompositeIndexCols[col.ColumnNameL], idx)
				}
			}
		}
		return info
	}

	makePK := func(table string, rows int64) *db.TableIndexInfo {
		pkMeta := &db.TableIndexMeta{
			Table: table, Name: "PRIMARY",
			Columns: []*db.IndexColMeta{{IndexName: "PRIMARY", ColumnName: "id", ColumnNameL: "id", IsPrimary: true, IsUnique: true, SeqInIndex: 1, Cardinality: rows}},
		}
		pkStats := &db.IndexStats{
			Name: "PRIMARY", IsPrimary: true, IsUnique: true, Cardinality: rows,
			Columns:             []*db.IndexColumn{{Name: "id", NameL: "id", Position: 1}},
			PrefixCardinalities: []int64{rows}, LeafPages: max(rows/64, 1), IndexPages: max(rows/64, 1) + 1, TreeHeight: 2, KeyLength: 4,
		}
		return (&db.TableIndexInfo{Meta: pkMeta, Stats: pkStats}).WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
			"id": {FullWidth: &full, Collation: "A", IndexType: "BTREE"},
		})
	}

	orders := makeTable("orders", 120000,
		[]*db.TableColumnMeta{
			{Name: "id", NameL: "id", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
			{Name: "tenant_id", NameL: "tenant_id", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
			{Name: "customer_id", NameL: "customer_id", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
			{Name: "status", NameL: "status", DataType: "varchar", ColumnType: "varchar(12)", DataTypeClass: db.ColumnDataTypeString, CharacterMaximumLength: 12, CharacterOctetLength: 48},
			{Name: "amount", NameL: "amount", DataType: "decimal", ColumnType: "decimal(9,2)", DataTypeClass: db.ColumnDataTypeFloat, NumericPrecision: 9},
			{Name: "created_at", NameL: "created_at", DataType: "datetime", ColumnType: "datetime", DataTypeClass: db.ColumnDataTypeOther},
		},
		[]*db.ColumnStats{
			{Name: "id", DataType: "int", DistinctCount: 120000},
			{Name: "tenant_id", DataType: "int", DistinctCount: 13},
			{Name: "customer_id", DataType: "int", DistinctCount: 5000},
			{Name: "status", DataType: "varchar", DistinctCount: 3},
			{Name: "amount", DataType: "decimal", DistinctCount: 10000},
			{Name: "created_at", DataType: "datetime", DistinctCount: 120000},
		},
		nil,
	)

	orderItems := makeTable("order_items", 180000,
		[]*db.TableColumnMeta{
			{Name: "id", NameL: "id", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
			{Name: "order_id", NameL: "order_id", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
			{Name: "product_id", NameL: "product_id", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
			{Name: "unit_price", NameL: "unit_price", DataType: "decimal", ColumnType: "decimal(9,2)", DataTypeClass: db.ColumnDataTypeFloat, NumericPrecision: 9},
		},
		[]*db.ColumnStats{
			{Name: "id", DataType: "int", DistinctCount: 180000},
			{Name: "order_id", DataType: "int", DistinctCount: 108000},
			{Name: "product_id", DataType: "int", DistinctCount: 2000},
			{Name: "unit_price", DataType: "decimal", DistinctCount: 2000},
		},
		[]*db.TableIndexInfo{makePK("order_items", 180000)},
	)

	catMeta := &db.TableIndexMeta{
		Table: "products", Name: "idx_category",
		Columns: []*db.IndexColMeta{{IndexName: "idx_category", ColumnName: "category", ColumnNameL: "category", SeqInIndex: 1, Cardinality: 8}},
	}
	catStats := &db.IndexStats{
		Name: "idx_category", Cardinality: 8,
		Columns:             []*db.IndexColumn{{Name: "category", NameL: "category", Position: 1}},
		PrefixCardinalities: []int64{8}, LeafPages: 7, IndexPages: 8, TreeHeight: 2, KeyLength: 66,
	}
	catIdx := (&db.TableIndexInfo{Meta: catMeta, Stats: catStats}).WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
		"category": {FullWidth: &full, Collation: "A", IndexType: "BTREE"},
	})
	products := makeTable("products", 2000,
		[]*db.TableColumnMeta{
			{Name: "id", NameL: "id", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
			{Name: "category", NameL: "category", DataType: "varchar", ColumnType: "varchar(16)", DataTypeClass: db.ColumnDataTypeString, CharacterMaximumLength: 16, CharacterOctetLength: 64},
		},
		[]*db.ColumnStats{
			{Name: "id", DataType: "int", DistinctCount: 2000},
			{Name: "category", DataType: "varchar", DistinctCount: 8},
		},
		[]*db.TableIndexInfo{makePK("products", 2000), catIdx},
	)

	return map[string]*db.TableInfo{
		"orders":      orders,
		"order_items": orderItems,
		"products":    products,
	}
}

func TestPublicReportMultiTableExistsMaterializationPublishesQuantifiedDDL(t *testing.T) {
	const sql = `SELECT o.id, o.customer_id, o.amount, o.created_at
FROM orders o
WHERE o.tenant_id = 1001
  AND o.status = 'PAID'
  AND EXISTS (
    SELECT 1
    FROM order_items oi
    INNER JOIN products p ON p.id = oi.product_id
    WHERE oi.order_id = o.id
      AND p.category = 'Electronics'
      AND oi.unit_price >= 200
  )
ORDER BY o.created_at DESC
LIMIT 25`

	runReport := func(t *testing.T, switches string) (*WhatIfEvaluation, *analysis.AnalyzeResult) {
		t.Helper()
		infos := buildMultiTableExistsOptimizerFixture("8.4.10", switches)
		tidbStmt, err := parser.ParseOneStmt(sql)
		require.NoError(t, err)
		stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
		stmt.SetText(sql)
		provider := globalCostColumnProvider{columns: map[string][]string{
			"orders":      {"id", "tenant_id", "customer_id", "status", "amount", "created_at"},
			"order_items": {"id", "order_id", "product_id", "unit_price"},
			"products":    {"id", "category"},
		}}
		vtable, err := explain.NewVirtualTableBuilder().
			WithColumnProvider(provider).
			WithDefaultDatabase(testRelationDatabase()).
			BuildVirtualTable(stmt)
		require.NoError(t, err)
		keyed := keyedTableInfos(infos)
		ctx := &AnalyzeContext{
			SQL:                sql,
			Stmt:               stmt,
			Schema:             testRelationDatabase(),
			VTable:             vtable,
			TableInfos:         keyed,
			OptimizationConfig: DefaultOptimizationConfig(),
		}
		makeIndexIssue := func(issueID, sugID, table, idxName string, queryBlock int, cols ...string) *Issue {
			parts := make([]IndexKeyPart, len(cols))
			for i, c := range cols {
				parts[i] = IndexKeyPart{Column: c}
			}
			return &Issue{
				ID:           issueID,
				Rule:         "table_index",
				Source:       SourceExplain,
				Type:         IssueIndexNotUsed,
				Severity:     analysis.SeverityWarning,
				Database:     testRelationDatabase(),
				Table:        table,
				Columns:      cols,
				QueryBlockID: queryBlock,
				Suggestions: []*Suggestion{{
					ID:           sugID,
					IssueID:      issueID,
					Database:     testRelationDatabase(),
					Table:        table,
					IndexColumns: cols,
					Index: &IndexSpec{
						Schema:   testRelationDatabase(),
						Table:    table,
						Name:     idxName,
						Method:   "BTREE",
						KeyParts: parts,
					},
					Actions: []*SugAction{{Type: SugCreateIndex}},
				}},
			}
		}
		ordersIssue := makeIndexIssue("IDX_ORDERS", "SUG_ORDERS", "orders", "idx_orders_tenant_status_created", 1, "tenant_id", "status", "created_at")
		itemsIssue := makeIndexIssue("IDX_ITEMS", "SUG_ITEMS", "order_items", "idx_items_product_price_order", 2, "product_id", "unit_price", "order_id")
		issues := []*Issue{ordersIssue, itemsIssue}
		eval := evaluateIssueSuggestions(ctx, issues)
		require.NotNil(t, eval)

		facts := &OptimizeResult{
			SQL:      sql,
			Database: testRelationDatabase(),
			Language: "en",
			Status:   AnalysisStatusComplete,
			Issues:   issues,
			WhatIf:   eval,
		}
		for _, name := range []string{"orders", "order_items", "products"} {
			info := infos[name]
			snap := capturePublicTable(testRelationDatabase(), name, info)
			facts.TablesAnalyzed = append(facts.TablesAnalyzed, RelationRef{Database: testRelationDatabase(), Table: name})
			facts.TableStructures = append(facts.TableStructures, TableStructure{
				Database: testRelationDatabase(),
				Table:    name,
				snapshot: &snap,
			})
		}
		report := BuildPublicReport(facts, analysis.AnalysisContext{
			Mode:          "CONNECTED",
			EngineVersion: "8.4.10",
			Language:      "en",
		}, analysis.RequestOptions{}, nil)
		require.NoError(t, report.ValidateReferences())
		return eval, report
	}

	t.Run("materialization enabled publishes quantified benefit and executable CREATE INDEX DDL", func(t *testing.T) {
		eval, report := runReport(t, "semijoin=on,loosescan=on,firstmatch=on,duplicateweedout=on,materialization=on,block_nested_loop=on")
		require.Equal(t, StatusEvaluatedImproved, eval.Status)
		require.Empty(t, eval.benefitPublicationNoticeCodes())
		require.False(t, eval.Baseline.FirstMatchUsesUnconditionedFanout)
		require.False(t, eval.Candidate.FirstMatchUsesUnconditionedFanout)
		require.Len(t, report.Recommendations, 1)

		rec := report.Recommendations[0]
		require.Equal(t, "RECOMMEND", rec.Decision.Outcome)
		require.Equal(t, "QUANTIFIED", rec.Benefit.Status)
		require.Len(t, rec.Benefit.Assessments, 1)
		require.Len(t, rec.Actions, 2)
		for _, action := range rec.Actions {
			require.Equal(t, "AVAILABLE", action.Execution.Availability)
			require.True(t, strings.HasPrefix(action.Execution.SQL, "CREATE INDEX "), "expected executable CREATE INDEX SQL, got %q", action.Execution.SQL)
		}
	})

	t.Run("materialization disabled falls back to unconditioned FirstMatch safeguard without DDL", func(t *testing.T) {
		eval, report := runReport(t, "semijoin=on,loosescan=on,firstmatch=on,duplicateweedout=on,materialization=off,block_nested_loop=on")
		require.Equal(t, StatusEvaluatedImproved, eval.Status)
		require.NotEmpty(t, eval.benefitPublicationNoticeCodes())
		require.Len(t, report.Recommendations, 1)

		rec := report.Recommendations[0]
		require.Equal(t, "ADVISE", rec.Decision.Outcome)
		require.NotEqual(t, "QUANTIFIED", rec.Benefit.Status)
		require.Empty(t, rec.Benefit.Assessments)
		for _, action := range rec.Actions {
			require.Empty(t, action.Execution.SQL)
			require.Nil(t, action.Statement)
		}
	})
}
