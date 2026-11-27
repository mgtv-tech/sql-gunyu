package mysql

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/mysqlfixture"
	"github.com/stretchr/testify/require"
)

func runAgentExistsRecommendation(t *testing.T, sql string, tableList []*db.TableInfo,
	agentLang string, reqOpts ...analysis.RequestOption) *analysis.AnalyzeResult {
	t.Helper()
	parsed, err := parser.ParseOneStmt(sql)
	require.NoError(t, err)
	stmt := parser.ConvertTiDBStmtToCustom(parsed)
	provider := indexmatrix.Provider{Tables: make(map[string]*db.TableInfo, len(tableList))}
	rowsByTable := make(map[string]int64, len(tableList))
	for _, info := range tableList {
		provider.Tables[info.Meta.Name] = info
		rowsByTable[info.Meta.Name] = info.GetTableRows()
	}
	vt, err := explain.NewVirtualTableBuilder().
		WithDefaultDatabase(indexmatrix.Database).
		WithCanonicalizer(relation.MustCanonicalizer(1)).
		WithColumnProvider(provider).
		BuildVirtualTable(stmt)
	require.NoError(t, err)

	outerAlias, outerTable := tableList[0].Meta.Name, tableList[0].Meta.Name
	innerAlias, innerTable := "", ""
	for _, pt := range vt.AllPhysicalTables() {
		if pt.QueryBlockID == 1 {
			outerAlias, outerTable = pt.GetNameL(), pt.GetRealNameL()
		} else if pt.QueryBlockID > 1 && innerAlias == "" {
			innerAlias, innerTable = pt.GetNameL(), pt.GetRealNameL()
		}
	}
	outerRows := max(rowsByTable[outerTable], 100)
	innerRows := max(rowsByTable[innerTable], 100)
	rootBlock := map[string]any{
		"select_id": 1,
		"cost_info": map[string]any{"query_cost": "100000.00"},
		"table": map[string]any{
			"table_name":             outerAlias,
			"access_type":            "ALL",
			"rows_examined_per_scan": outerRows,
			"rows_produced_per_join": outerRows,
			"filtered":               "100.00",
		},
	}
	tabular := []mysqlfixture.IndexMatrixExplainRow{
		{ID: 1, Type: "PRIMARY", Alias: outerAlias, Method: "ALL"},
	}
	if innerAlias != "" {
		rootBlock["attached_subqueries"] = []map[string]any{{
			"dependent": true,
			"cacheable": false,
			"query_block": map[string]any{
				"select_id": 2,
				"cost_info": map[string]any{"query_cost": "50000.00"},
				"table": map[string]any{
					"table_name":             innerAlias,
					"access_type":            "ALL",
					"rows_examined_per_scan": innerRows,
					"rows_produced_per_join": innerRows,
					"filtered":               "100.00",
				},
			},
		}}
		tabular = append(tabular, mysqlfixture.IndexMatrixExplainRow{
			ID: 2, Type: "DEPENDENT SUBQUERY", Alias: innerAlias, Method: "ALL",
		})
	}

	io := mysqlfixture.NewIO(t)
	cfg := db.DefaultTableInfoCacheConfig()
	cfg.SweepInterval = 0
	cache := db.NewTableInfoLayeredCache(cfg)
	t.Cleanup(cache.Close)
	for _, info := range tableList {
		cache.SetTableInfo(info.Meta.Schema, info.Meta.Name, info)
	}
	mysqlfixture.ExpectIndexMatrixPlan(io, indexmatrix.Database, indexmatrix.Version, sql, rootBlock, tabular)
	if queryReadsOptimizerSession(t, sql) {
		switches := indexmatrix.DefaultOptimizerSwitchString(util.ParseVersion(indexmatrix.Version))
		io.Mock.ExpectQuery("SELECT @@optimizer_switch AS optimizer_switch, @@SESSION.max_heap_table_size AS max_heap_table_size").
			WillReturnRows(sqlmock.NewRows([]string{"optimizer_switch", "max_heap_table_size"}).AddRow(switches, nil)).RowsWillBeClosed()
	}
	catalog, err := buildLocaleCatalog(nil)
	require.NoError(t, err)
	agent := &Agent{
		opts: &agentOptions{language: agentLang, schema: indexmatrix.Database}, db: io.DB,
		optimizer: optimizer.NewOptimizer(), catalog: catalog, defaultDatabase: indexmatrix.Database,
		canonicalizer: relation.MustCanonicalizer(1), canonicalizerSet: true, tableCache: cache,
	}
	agent.initializeServerVersion(context.Background())
	allOpts := append([]analysis.RequestOption{
		analysis.WithDiagnosticDetails(true),
		analysis.WithOptimizationTrace(true),
	}, reqOpts...)
	report, err := agent.Analyze(context.Background(), sql, allOpts...)
	require.NoError(t, err)
	require.NotNil(t, report)
	return report
}

func reportHasCandidateAndRec(report *analysis.AnalyzeResult, table string, cols []string) (gen, pub bool) {
	tableID := ""
	for _, tbl := range report.Tables {
		if tbl.Identity.Name == table {
			tableID = tbl.ID
			break
		}
	}
	for _, c := range report.Assessment.Candidates {
		for _, a := range c.Actions {
			if a.Index != nil && a.Target.TableID == tableID && slices.Equal(indexMatrixColumns(a.Index), cols) {
				gen = true
			}
		}
	}
	for _, r := range report.Recommendations {
		for _, a := range r.Actions {
			if a.Kind == "INDEX" && a.Definition.Index != nil && a.Target.TableID == tableID &&
				slices.Equal(indexMatrixColumns(a.Definition.Index), cols) {
				pub = true
			}
		}
	}
	return gen, pub
}

func makeTypedExistsRecommendationTables() []*db.TableInfo {
	ver := util.ParseVersion(indexmatrix.Version)
	switches := db.ParseOptimizerSwitchFor(indexmatrix.DefaultOptimizerSwitchString(ver), &ver)
	makeTable := func(name string, rows int64, cols []*db.TableColumnMeta, colStats []*db.ColumnStats) *db.TableInfo {
		pages := max(rows/64, 1)
		meta := &db.TableMeta{
			Schema: indexmatrix.Database, Name: name, Engine: "InnoDB",
			Rows: rows, DataLength: pages * 16384, AvgRowLength: 256,
			ColumnMap: collections.NewMap[string, *db.TableColumnMeta](),
			Indexes:   collections.NewMap[string, *db.TableIndexMeta](),
		}
		info := db.NewTableInfo(meta)
		info.PageConfig = &db.PageConfig{
			PageSize: 16384, FillFactor: 0.9375, AvgRowLength: 256,
			DataLength: pages * 16384, TotalRows: rows, UsableSpace: 15360,
			RowsPerPage: 64, EstimatedPages: pages,
		}
		info.Stats = &db.TableStats{
			Database: indexmatrix.Database, Table: name,
			TotalRows: rows, TotalPages: pages, RowsPerPage: 64,
			MySQLVersion: ver, OptimizerSwitches: switches,
			BufferPoolSize: 64 * 1024 * 1024,
			Histograms:     map[string]*db.Histogram{},
		}
		for i, c := range cols {
			c.TableSchema = indexmatrix.Database
			c.TableName = name
			c.OrdinalPosition = uint64(i + 1)
			meta.Columns = append(meta.Columns, c)
			meta.ColumnMap.Set(c.NameL, c)
			cs := colStats[i]
			info.Columns = append(info.Columns, &db.TableColumnInfo{Meta: c, Stats: cs})
			info.Stats.Columns = append(info.Stats.Columns, cs)
		}
		info.Stats.InitColumnsMap()
		pkMeta := &db.TableIndexMeta{
			Name: "PRIMARY", Table: name,
			Columns: []*db.IndexColMeta{{
				IndexName: "PRIMARY", ColumnName: "id", ColumnNameL: "id",
				SeqInIndex: 1, IsPrimary: true, IsUnique: true, Cardinality: rows,
			}},
		}
		pkStats := &db.IndexStats{
			Name: "PRIMARY", IsPrimary: true, IsUnique: true,
			Cardinality: rows, PrefixCardinalities: []int64{rows},
			Columns:    []*db.IndexColumn{{Name: "id", NameL: "id", Position: 1}},
			IndexPages: pages + 1, LeafPages: pages, TreeHeight: 2, KeyLength: 8,
		}
		fullWidth := true
		pkIdx := (&db.TableIndexInfo{Meta: pkMeta, Stats: pkStats}).WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
			"id": {FullWidth: &fullWidth, Collation: "A", IndexType: "BTREE"},
		})
		meta.Indexes.Set("PRIMARY", pkIdx.Meta)
		info.Indexes = append(info.Indexes, pkIdx)
		info.Stats.Indexes = append(info.Stats.Indexes, pkIdx.Stats)
		info.FirstColIndexes["id"] = append(info.FirstColIndexes["id"], pkIdx)
		info.ColIndexes["id"] = append(info.ColIndexes["id"], pkIdx)
		return info
	}
	parent := makeTable("accounts", 10000, []*db.TableColumnMeta{
		{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true, UniqueKey: true},
		{Name: "code", NameL: "code", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterMaximumLength: 32, CharacterOctetLength: 128, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
		{Name: "biz_date", NameL: "biz_date", DataType: "datetime", ColumnType: "datetime", DataTypeClass: db.ColumnDataTypeOther},
		{Name: "amount", NameL: "amount", DataType: "decimal", ColumnType: "decimal(10,2)", DataTypeClass: db.ColumnDataTypeFloat},
	}, []*db.ColumnStats{
		{Name: "id", DistinctCount: 10000},
		{Name: "code", DistinctCount: 10000, AvgLength: 16},
		{Name: "biz_date", DistinctCount: 3650},
		{Name: "amount", DistinctCount: 5000},
	})
	child := makeTable("ledgers", 200000, []*db.TableColumnMeta{
		{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true, UniqueKey: true},
		{Name: "account_code", NameL: "account_code", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterMaximumLength: 32, CharacterOctetLength: 128, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
		{Name: "biz_date", NameL: "biz_date", DataType: "datetime", ColumnType: "datetime", DataTypeClass: db.ColumnDataTypeOther},
		{Name: "amount", NameL: "amount", DataType: "decimal", ColumnType: "decimal(10,2)", DataTypeClass: db.ColumnDataTypeFloat},
		{Name: "status", NameL: "status", DataType: "varchar", ColumnType: "varchar(16)", DataTypeClass: db.ColumnDataTypeString, CharacterMaximumLength: 16, CharacterOctetLength: 64, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
	}, []*db.ColumnStats{
		{Name: "id", DistinctCount: 200000},
		{Name: "account_code", DistinctCount: 10000, AvgLength: 16},
		{Name: "biz_date", DistinctCount: 3650},
		{Name: "amount", DistinctCount: 5000},
		{Name: "status", DistinctCount: 5, AvgLength: 8},
	})
	return []*db.TableInfo{parent, child}
}

func TestAgentAnalyze_ExistsRecommendationAndBilingual(t *testing.T) {
	sqScenarios := indexmatrix.Select(t, "SQ01-A", false)
	require.Len(t, sqScenarios, 1)
	baseScenario := sqScenarios[0]
	baseScenario.Tables = []string{"customers", "orders", "order_items", "events"}

	t.Run("from_scratch_candidate_generation_and_publication", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			sql      string
			tables   func() []*db.TableInfo
			table    string
			wantCols []string
			wantPub  bool
		}{
			{
				name:     "positive_exists_range",
				sql:      "SELECT c.id FROM customers c WHERE c.tenant_id = 1001 AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.created_at >= '2026-06-01 00:00:00')",
				tables:   func() []*db.TableInfo { return indexmatrix.Infos(baseScenario) },
				table:    "orders",
				wantCols: []string{"customer_id", "created_at"},
				wantPub:  true,
			},
			{
				name:     "positive_exists_reversed_correlation_operands_with_range",
				sql:      "SELECT c.id FROM customers c WHERE c.tenant_id = 1001 AND EXISTS (SELECT 1 FROM orders o WHERE c.id = o.customer_id AND o.created_at >= '2026-06-01 00:00:00')",
				tables:   func() []*db.TableInfo { return indexmatrix.Infos(baseScenario) },
				table:    "orders",
				wantCols: []string{"customer_id", "created_at"},
				wantPub:  true,
			},
			{
				name:     "positive_exists_in_list",
				sql:      "SELECT c.id FROM customers c WHERE c.tenant_id = 1001 AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status IN ('PAID', 'PENDING'))",
				tables:   func() []*db.TableInfo { return indexmatrix.Infos(baseScenario) },
				table:    "orders",
				wantCols: []string{"customer_id", "status"},
				wantPub:  true,
			},
			{
				name:     "positive_exists_multi_column_correlation",
				sql:      "SELECT c.id FROM customers c WHERE c.region = 'NORTH' AND EXISTS (SELECT 1 FROM orders o WHERE o.tenant_id = c.tenant_id AND o.customer_id = c.id AND o.status = 'PAID')",
				tables:   func() []*db.TableInfo { return indexmatrix.Infos(baseScenario) },
				table:    "orders",
				wantCols: []string{"customer_id", "tenant_id", "status"},
				wantPub:  true,
			},
			{
				name:     "positive_exists_select_star_with_non_indexable_residual_generates_covering_probe",
				sql:      "SELECT c.id FROM customers c WHERE c.tenant_id = 1001 AND EXISTS (SELECT * FROM orders o WHERE o.customer_id = c.id AND o.status LIKE '%PAID%')",
				tables:   func() []*db.TableInfo { return indexmatrix.Infos(baseScenario) },
				table:    "orders",
				wantCols: []string{"customer_id", "status"},
				wantPub:  true,
			},
			{
				name:     "positive_exists_datetime_correlation",
				sql:      "SELECT a.id FROM accounts a WHERE EXISTS (SELECT 1 FROM ledgers l WHERE l.biz_date = a.biz_date AND l.status = 'POSTED')",
				tables:   makeTypedExistsRecommendationTables,
				table:    "ledgers",
				wantCols: []string{"biz_date", "status"},
				wantPub:  true,
			},
			{
				name:     "positive_exists_decimal_correlation",
				sql:      "SELECT a.id FROM accounts a WHERE EXISTS (SELECT 1 FROM ledgers l WHERE l.amount = a.amount AND l.status = 'POSTED')",
				tables:   makeTypedExistsRecommendationTables,
				table:    "ledgers",
				wantCols: []string{"amount", "status"},
				wantPub:  true,
			},
			{
				name:     "positive_exists_varchar_correlation",
				sql:      "SELECT a.id FROM accounts a WHERE EXISTS (SELECT 1 FROM ledgers l WHERE l.account_code = a.code AND l.status = 'POSTED')",
				tables:   makeTypedExistsRecommendationTables,
				table:    "ledgers",
				wantCols: []string{"account_code", "status"},
				wantPub:  true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				report := runAgentExistsRecommendation(t, tc.sql, tc.tables(), "en")
				gen, pub := reportHasCandidateAndRec(report, tc.table, tc.wantCols)
				require.True(t, gen, "Agent.Analyze must generate candidate %s(%v)", tc.table, tc.wantCols)
				if tc.wantPub {
					require.True(t, pub, "Agent.Analyze must publish recommendation %s(%v)", tc.table, tc.wantCols)
				}
			})
		}
	})

	t.Run("persistent_index_column_order_is_independent_of_sql_literal_values", func(t *testing.T) {
		sqlRecent := "SELECT c.id FROM customers c WHERE c.tenant_id = 1001 AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.created_at >= '2026-06-01 00:00:00')"
		sqlOld := "SELECT c.id FROM customers c WHERE c.tenant_id = 1001 AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.created_at >= '2020-01-01 00:00:00')"
		r1 := runAgentExistsRecommendation(t, sqlRecent, indexmatrix.Infos(baseScenario), "en")
		r2 := runAgentExistsRecommendation(t, sqlOld, indexmatrix.Infos(baseScenario), "en")

		extractOrderKeys := func(r *analysis.AnalyzeResult) []string {
			var keys []string
			for _, c := range r.Assessment.Candidates {
				for _, a := range c.Actions {
					if a.Index != nil {
						keys = append(keys, strings.Join(indexMatrixColumns(a.Index), ","))
					}
				}
			}
			slices.Sort(keys)
			return slices.Compact(keys)
		}
		require.Equal(t, extractOrderKeys(r1), extractOrderKeys(r2),
			"candidate index designs must not depend on SQL predicate literal values")
	})

	t.Run("bilingual_en_zh_and_request_level_language_override", func(t *testing.T) {
		sql := "SELECT c.id FROM customers c WHERE c.tenant_id = 1001 AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.created_at >= '2026-06-01 00:00:00')"

		enDefault := runAgentExistsRecommendation(t, sql, indexmatrix.Infos(baseScenario), "en")
		zhDefault := runAgentExistsRecommendation(t, sql, indexmatrix.Infos(baseScenario), "zh-CN")
		enOverriddenToZh := runAgentExistsRecommendation(t, sql, indexmatrix.Infos(baseScenario), "en", analysis.WithLanguage("zh-CN"))
		zhOverriddenToEn := runAgentExistsRecommendation(t, sql, indexmatrix.Infos(baseScenario), "zh-CN", analysis.WithLanguage("en"))

		require.NotEmpty(t, enDefault.Recommendations)
		require.NotEmpty(t, zhDefault.Recommendations)
		require.NotEmpty(t, enOverriddenToZh.Recommendations)
		require.NotEmpty(t, zhOverriddenToEn.Recommendations)

		require.Equal(t, "en", enDefault.Context.Language)
		require.Equal(t, "zh-CN", zhDefault.Context.Language)
		require.Equal(t, "zh-CN", enOverriddenToZh.Context.Language)
		require.Equal(t, "en", zhOverriddenToEn.Context.Language)

		require.NotEqual(t, enDefault.Recommendations[0].Title.Text, zhDefault.Recommendations[0].Title.Text)
		require.Equal(t, zhDefault.Recommendations[0].Title.Text, enOverriddenToZh.Recommendations[0].Title.Text)
		require.Equal(t, enDefault.Recommendations[0].Title.Text, zhOverriddenToEn.Recommendations[0].Title.Text)
		require.Contains(t, zhDefault.Recommendations[0].Title.Text, "索引", "Chinese title should be localized")
	})
}
