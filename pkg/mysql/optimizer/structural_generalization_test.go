package optimizer

import (
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestWhatIfNonNumericCompositeGroupByAndPrefixIndexCounterexample(t *testing.T) {
	// Independent non-G01 schema with VARCHAR + DATE composite GROUP BY/ORDER BY
	// and an existing prefix index (status, region_code(4), bill_day) that must
	// not suppress the full-width index recommendation.
	const rows = int64(200000)
	cols := []*db.TableColumnMeta{
		{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
		{Name: "status", NameL: "status", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
		{Name: "region_code", NameL: "region_code", DataType: "varchar", ColumnType: "varchar(16)", DataTypeClass: db.ColumnDataTypeString, CharacterMaximumLength: 16, CharacterOctetLength: 64, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
		{Name: "bill_day", NameL: "bill_day", DataType: "date", ColumnType: "date", DataTypeClass: db.ColumnDataTypeOther},
		{Name: "amount", NameL: "amount", DataType: "decimal", ColumnType: "decimal(12,2)", DataTypeClass: db.ColumnDataTypeFloat},
	}
	colStats := []*db.ColumnStats{
		{Name: "id", DataType: "bigint", DistinctCount: rows},
		{Name: "status", DataType: "int", DistinctCount: 2},
		{Name: "region_code", DataType: "varchar", DistinctCount: 5},
		{Name: "bill_day", DataType: "date", DistinctCount: 10},
		{Name: "amount", DataType: "decimal", DistinctCount: 50000},
	}

	meta := &db.TableMeta{
		Schema:    testRelationDatabase(),
		Name:      "billing_ledger",
		Engine:    "InnoDB",
		RowFormat: "Dynamic",
		Rows:      rows,
		Columns:   cols,
		ColumnMap: collections.NewMap[string, *db.TableColumnMeta](),
		Indexes:   collections.NewMap[string, *db.TableIndexMeta](),
	}
	for _, c := range cols {
		meta.ColumnMap.Set(c.NameL, c)
	}
	stats := &db.TableStats{
		Database:       testRelationDatabase(),
		Table:          "billing_ledger",
		TotalRows:      rows,
		TotalPages:     rows / 100,
		RowsPerPage:    100,
		BufferPoolSize: 128 * 1024 * 1024,
		MySQLVersion:   util.ParseVersion("8.0.36"),
		Columns:        colStats,
		Histograms:     make(map[string]*db.Histogram),
	}
	stats.InitColumnsMap()

	tTrue, tFalse := true, false
	pkMeta := &db.TableIndexMeta{
		Table: "billing_ledger", Name: "PRIMARY",
		Columns: []*db.IndexColMeta{{IndexName: "PRIMARY", ColumnName: "id", ColumnNameL: "id", IsPrimary: true, IsUnique: true, SeqInIndex: 1, Cardinality: rows}},
	}
	pkStats := &db.IndexStats{
		Name: "PRIMARY", IsPrimary: true, IsUnique: true, Cardinality: rows,
		Columns:             []*db.IndexColumn{{Name: "id", NameL: "id", Position: 1}},
		PrefixCardinalities: []int64{rows}, LeafPages: 1000, IndexPages: 1002, TreeHeight: 3, KeyLength: 8,
	}
	pkInfo := (&db.TableIndexInfo{Meta: pkMeta, Stats: pkStats}).WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
		"id": {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
	})

	prefixMeta := &db.TableIndexMeta{
		Table: "billing_ledger", Name: "idx_prefix_status_region_day",
		Columns: []*db.IndexColMeta{
			{IndexName: "idx_prefix_status_region_day", ColumnName: "status", ColumnNameL: "status", SeqInIndex: 1, Cardinality: 2},
			{IndexName: "idx_prefix_status_region_day", ColumnName: "region_code", ColumnNameL: "region_code", SeqInIndex: 2, Cardinality: 10},
			{IndexName: "idx_prefix_status_region_day", ColumnName: "bill_day", ColumnNameL: "bill_day", SeqInIndex: 3, Cardinality: 100},
		},
	}
	prefixStats := &db.IndexStats{
		Name: "idx_prefix_status_region_day", Cardinality: 100,
		Columns: []*db.IndexColumn{
			{Name: "status", NameL: "status", Position: 1},
			{Name: "region_code", NameL: "region_code", Position: 2},
			{Name: "bill_day", NameL: "bill_day", Position: 3},
		},
		PrefixCardinalities: []int64{2, 10, 100}, LeafPages: 800, IndexPages: 802, TreeHeight: 3, KeyLength: 32,
	}
	prefixInfo := (&db.TableIndexInfo{Meta: prefixMeta, Stats: prefixStats}).WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
		"status":      {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
		"region_code": {FullWidth: &tFalse, Collation: "A", IndexType: "BTREE"},
		"bill_day":    {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
	})

	meta.Indexes.Set("PRIMARY", pkInfo.Meta)
	meta.Indexes.Set("idx_prefix_status_region_day", prefixInfo.Meta)
	stats.Indexes = []*db.IndexStats{pkInfo.Stats, prefixInfo.Stats}

	colInfos := make([]*db.TableColumnInfo, len(cols))
	for i := range cols {
		colInfos[i] = &db.TableColumnInfo{Meta: cols[i], Stats: colStats[i]}
	}
	ledger := &db.TableInfo{
		Meta:       meta,
		Stats:      stats,
		PageConfig: &db.PageConfig{PageSize: db.DefaultPageSize, RowsPerPage: 100, TotalRows: rows, EstimatedPages: rows / 100},
		Columns:    colInfos,
		Indexes:    []*db.TableIndexInfo{pkInfo, prefixInfo},
		ColIndexes: map[string][]*db.TableIndexInfo{
			"id":          {pkInfo},
			"status":      {prefixInfo},
			"region_code": {prefixInfo},
			"bill_day":    {prefixInfo},
		},
		FirstColIndexes: map[string][]*db.TableIndexInfo{
			"id":     {pkInfo},
			"status": {prefixInfo},
		},
		CompositeIndexCols: map[string][]*db.TableIndexInfo{
			"status":      {prefixInfo},
			"region_code": {prefixInfo},
			"bill_day":    {prefixInfo},
		},
	}

	sql := `SELECT region_code, bill_day, SUM(amount) AS total_amount
FROM billing_ledger
WHERE status = 1
GROUP BY region_code, bill_day
ORDER BY region_code, bill_day
LIMIT 10`
	tidbStmt, err := parser.ParseOneStmt(sql)
	require.NoError(t, err)
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	provider := globalCostColumnProvider{columns: map[string][]string{
		"billing_ledger": {"id", "status", "region_code", "bill_day", "amount"},
	}}
	vtable, err := explain.NewVirtualTableBuilder().WithColumnProvider(provider).WithDefaultDatabase(testRelationDatabase()).BuildVirtualTable(stmt)
	require.NoError(t, err)
	ctx := &AnalyzeContext{
		SQL:                sql,
		Stmt:               stmt,
		Schema:             testRelationDatabase(),
		VTable:             vtable,
		TableInfos:         keyedTableInfos(map[string]*db.TableInfo{"billing_ledger": ledger}),
		OptimizationConfig: DefaultOptimizationConfig(),
	}
	issue := globalCostGoldenCreateIndexIssue("IDX_GROUP", "SUG_LEDGER_GROUP", "billing_ledger", "status", "region_code", "bill_day")
	eval := evaluateIssueSuggestions(ctx, []*Issue{issue})
	require.NotNil(t, eval)
	require.Equal(t, StatusEvaluatedImproved, eval.Status)
	require.Equal(t, eval.Baseline.OutputRows, eval.Candidate.OutputRows, "candidate index must preserve grouped output rows")
	require.Less(t, eval.Candidate.TotalCost, eval.Baseline.TotalCost, "full-width composite index must beat prefix index that cannot eliminate PlanSort")
	require.True(t, eval.Baseline.NeedsSorting, "prefix index baseline must retain PlanSort")
	require.False(t, eval.Candidate.NeedsSorting, "full-width composite index must eliminate PlanSort")
	require.Empty(t, eval.benefitPublicationNoticeCodes())
}

func TestWhatIfLooseScanSuffixMarginalCounterexampleBlocksQuantifiedPublish(t *testing.T) {
	// Nearby counterexample: when candidate relies on a LooseScan whose distinct
	// group estimate falls back to suffix_row_marginal, quantified publishing
	// must be blocked with LOOSE_SCAN_CONDITIONAL_KEY_EVIDENCE_MISSING.
	candPlan := &cost.QueryPlanEstimate{
		TotalCost:  500,
		OutputRows: 100,
		Root: &cost.PlanNode{
			Operator:  cost.PlanLooseScan,
			TotalCost: 500,
			Details:   map[string]any{"lookup_estimate_basis": "suffix_row_marginal"},
		},
	}
	eval := &WhatIfEvaluation{
		Status: StatusEvaluatedImproved,
		Baseline: ModelPlanEstimate{
			TotalCost:  5000,
			OutputRows: 100,
		},
		Candidate: modelPlanEstimateFromPlan(candPlan),
		CandidateOutcome: &CandidateOutcome{
			RecommendationThresholdPercent: 5.263,
		},
	}

	codes := eval.benefitPublicationNoticeCodes()
	require.Contains(t, codes, looseScanPublicationCode, "missing conditional LooseScan key evidence must block quantified DDL publishing")
}

func buildCatalogEquivalenceTableInfo(tableName, eqCol, strCol, dayCol, metricCol, existingIdxName string,
	existingCols []string, snapshot map[string]db.CatalogIndexPart) *db.TableInfo {
	const rows = int64(200000)
	cols := []*db.TableColumnMeta{
		{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
		{Name: eqCol, NameL: strings.ToLower(eqCol), DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
		{Name: strCol, NameL: strings.ToLower(strCol), DataType: "varchar", ColumnType: "varchar(16)", DataTypeClass: db.ColumnDataTypeString, CharacterMaximumLength: 16, CharacterOctetLength: 64, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
		{Name: dayCol, NameL: strings.ToLower(dayCol), DataType: "date", ColumnType: "date", DataTypeClass: db.ColumnDataTypeOther},
		{Name: metricCol, NameL: strings.ToLower(metricCol), DataType: "decimal", ColumnType: "decimal(12,2)", DataTypeClass: db.ColumnDataTypeFloat},
		{Name: "payload", NameL: "payload", DataType: "text", ColumnType: "text", DataTypeClass: db.ColumnDataTypeString},
	}
	colStats := []*db.ColumnStats{
		{Name: "id", DataType: "bigint", DistinctCount: rows},
		{Name: eqCol, DataType: "int", DistinctCount: 2},
		{Name: strCol, DataType: "varchar", DistinctCount: 5},
		{Name: dayCol, DataType: "date", DistinctCount: 10},
		{Name: metricCol, DataType: "decimal", DistinctCount: 50000},
		{Name: "payload", DataType: "text", DistinctCount: rows},
	}
	meta := &db.TableMeta{
		Schema:    testRelationDatabase(),
		Name:      tableName,
		Engine:    "InnoDB",
		RowFormat: "Dynamic",
		Rows:      rows,
		Columns:   cols,
		ColumnMap: collections.NewMap[string, *db.TableColumnMeta](),
		Indexes:   collections.NewMap[string, *db.TableIndexMeta](),
	}
	for _, c := range cols {
		meta.ColumnMap.Set(c.NameL, c)
	}
	stats := &db.TableStats{
		Database:       testRelationDatabase(),
		Table:          tableName,
		TotalRows:      rows,
		TotalPages:     rows / 100,
		RowsPerPage:    100,
		BufferPoolSize: 128 * 1024 * 1024,
		MySQLVersion:   util.ParseVersion("8.0.36"),
		Columns:        colStats,
		Histograms:     make(map[string]*db.Histogram),
	}
	stats.InitColumnsMap()

	tTrue := true
	pkMeta := &db.TableIndexMeta{
		Table: tableName, Name: "PRIMARY",
		Columns: []*db.IndexColMeta{{IndexName: "PRIMARY", ColumnName: "id", ColumnNameL: "id", IsPrimary: true, IsUnique: true, SeqInIndex: 1, Cardinality: rows}},
	}
	pkStats := &db.IndexStats{
		Name: "PRIMARY", IsPrimary: true, IsUnique: true, Cardinality: rows,
		Columns:             []*db.IndexColumn{{Name: "id", NameL: "id", Position: 1}},
		PrefixCardinalities: []int64{rows}, LeafPages: 1000, IndexPages: 1002, TreeHeight: 3, KeyLength: 8,
	}
	pkInfo := (&db.TableIndexInfo{Meta: pkMeta, Stats: pkStats}).WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
		"id": {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
	})

	meta.Indexes.Set("PRIMARY", pkInfo.Meta)
	indexes := []*db.TableIndexInfo{pkInfo}
	indexStats := []*db.IndexStats{pkInfo.Stats}
	colIndexes := map[string][]*db.TableIndexInfo{"id": {pkInfo}}
	firstColIndexes := map[string][]*db.TableIndexInfo{"id": {pkInfo}}
	compositeCols := map[string][]*db.TableIndexInfo{}

	if existingIdxName != "" && len(existingCols) > 0 {
		idxCols := make([]*db.IndexColMeta, 0, len(existingCols))
		statCols := make([]*db.IndexColumn, 0, len(existingCols))
		pfxCards := make([]int64, 0, len(existingCols))
		card := int64(2)
		for i, col := range existingCols {
			if i == 1 {
				card = 10
			} else if i == 2 {
				card = 100
			} else if i >= 3 {
				card = 10000
			}
			colL := strings.ToLower(col)
			idxCols = append(idxCols, &db.IndexColMeta{
				IndexName: existingIdxName, ColumnName: col, ColumnNameL: colL, SeqInIndex: i + 1, Cardinality: card,
			})
			statCols = append(statCols, &db.IndexColumn{Name: col, NameL: colL, Position: i + 1})
			pfxCards = append(pfxCards, card)
		}
		secMeta := &db.TableIndexMeta{Table: tableName, Name: existingIdxName, Columns: idxCols}
		secStats := &db.IndexStats{
			Name: existingIdxName, Cardinality: card, Columns: statCols, PrefixCardinalities: pfxCards,
			LeafPages: 800, IndexPages: 802, TreeHeight: 3, KeyLength: 32,
		}
		secInfo := &db.TableIndexInfo{Meta: secMeta, Stats: secStats}
		if len(snapshot) > 0 {
			secInfo = secInfo.WithCatalogPartSnapshot(snapshot)
		}
		meta.Indexes.Set(existingIdxName, secInfo.Meta)
		indexes = append(indexes, secInfo)
		indexStats = append(indexStats, secInfo.Stats)
		for i, col := range existingCols {
			colL := strings.ToLower(col)
			colIndexes[colL] = append(colIndexes[colL], secInfo)
			if i == 0 {
				firstColIndexes[colL] = append(firstColIndexes[colL], secInfo)
			}
			if len(existingCols) > 1 {
				compositeCols[colL] = append(compositeCols[colL], secInfo)
			}
		}
	}
	stats.Indexes = indexStats

	colInfos := make([]*db.TableColumnInfo, len(cols))
	for i := range cols {
		colInfos[i] = &db.TableColumnInfo{Meta: cols[i], Stats: colStats[i]}
	}
	return &db.TableInfo{
		Meta:               meta,
		Stats:              stats,
		PageConfig:         &db.PageConfig{PageSize: db.DefaultPageSize, RowsPerPage: 100, TotalRows: rows, EstimatedPages: rows / 100},
		Columns:            colInfos,
		Indexes:            indexes,
		ColIndexes:         colIndexes,
		FirstColIndexes:    firstColIndexes,
		CompositeIndexCols: compositeCols,
	}
}

func runConnectedRulePipeline(t *testing.T, sql, tableName string, columns []string, info *db.TableInfo, accessKey string) (*WhatIfEvaluation, *analysis.AnalyzeResult, *AnalyzeContext) {
	t.Helper()
	tidbStmt, err := parser.ParseOneStmt(sql)
	require.NoError(t, err)
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	provider := globalCostColumnProvider{columns: map[string][]string{tableName: columns}}
	vtable, err := explain.NewVirtualTableBuilder().WithColumnProvider(provider).WithDefaultDatabase(testRelationDatabase()).BuildVirtualTable(stmt)
	require.NoError(t, err)
	ctx := &AnalyzeContext{
		SQL:                sql,
		Stmt:               stmt,
		Language:           "en",
		Schema:             testRelationDatabase(),
		VTable:             vtable,
		AllPhyTables:       vtable.AllPhysicalTables(),
		TableInfos:         keyedTableInfos(map[string]*db.TableInfo{tableName: info}),
		OptimizationConfig: DefaultOptimizationConfig(),
	}
	accessType := "ref"
	keyField := `,"key":"` + accessKey + `"`
	if accessKey == "" {
		accessType = "ALL"
		keyField = ""
	}
	native := parseNativeExplainJSON(t, `{"query_block":{"select_id":1,"table":{"table_name":"`+tableName+`","access_type":"`+accessType+`"`+keyField+`,"rows_examined_per_scan":100000,"rows_produced_per_join":100000,"filtered":"100.00"}}}`)
	ctx.fetchExplainFn = func() (*explain.ExplainResult, error) {
		ctx.VTable.MapToExplain(*native)
		return native, nil
	}
	results := runConnectedRules(ctx, []Rule{&TableIndexRule{}})
	issues := flattenRuleResults(results)
	opportunities := collectRuleOpportunities(results)
	populateIssueRelations(ctx, issues)
	inputs := collectEvaluationInputs(issues, opportunities)
	whatIf := computeWhatIfEvaluation(ctx, inputs)
	facts := &OptimizeResult{
		SQL:             ctx.SQL,
		Language:        ctx.Language,
		Database:        ctx.Schema,
		Status:          AnalysisStatusComplete,
		Issues:          issues,
		opportunities:   opportunities,
		WhatIf:          whatIf,
		NativeExplain:   buildNativeExplainBaseline(ctx),
		TableStructures: buildTableStructures(ctx),
		TablesAnalyzed:  extractRelationRefs(ctx),
	}
	retainWhatIfSelectedIndexSuggestions(facts.Issues, whatIf)
	report := BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED", Language: "en", EngineVersion: "8.0.36"}, analysis.RequestOptions{}, nil)
	require.NoError(t, report.ValidateReferences())
	return whatIf, report, ctx
}

func TestPrefixAndDescIndexEquivalenceEndToEnd(t *testing.T) {
	tTrue, tFalse := true, false

	t.Run("prefix_index_survives_rule_search_and_emits_executable_ddl", func(t *testing.T) {
		info := buildCatalogEquivalenceTableInfo(
			"billing_ledger", "status", "region_code", "bill_day", "amount",
			"idx_prefix_status_region_day",
			[]string{"status", "region_code", "bill_day"},
			map[string]db.CatalogIndexPart{
				"status":      {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
				"region_code": {FullWidth: &tFalse, Collation: "A", IndexType: "BTREE"},
				"bill_day":    {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
			},
		)
		sql := `SELECT region_code, bill_day, COUNT(payload) AS total_rows
FROM billing_ledger
WHERE status = 1
GROUP BY region_code, bill_day
ORDER BY region_code, bill_day
LIMIT 10`
		eval, report, _ := runConnectedRulePipeline(t, sql, "billing_ledger", []string{"id", "status", "region_code", "bill_day", "amount", "payload"}, info, "idx_prefix_status_region_day")
		require.NotNil(t, eval)
		require.Equal(t, StatusEvaluatedImproved, eval.Status, "rule layer must not drop full-width candidate against prefix index")
		require.True(t, eval.Baseline.NeedsSorting)
		require.False(t, eval.Candidate.NeedsSorting)
		require.Less(t, eval.Candidate.TotalCost, eval.Baseline.TotalCost)
		require.Equal(t, eval.Baseline.OutputRows, eval.Candidate.OutputRows)
		require.Len(t, report.Recommendations, 1)
		rec := report.Recommendations[0]
		require.Equal(t, "RECOMMEND", rec.Decision.Outcome)
		require.Equal(t, "QUANTIFIED", rec.Benefit.Status)
		require.Len(t, rec.Actions, 1)
		require.Equal(t, "AVAILABLE", rec.Actions[0].Execution.Availability, "DDL qualification must not treat prefix index as full-width duplicate")
		require.Contains(t, rec.Actions[0].Execution.SQL, "CREATE INDEX")
		require.True(t, strings.HasSuffix(rec.Actions[0].Execution.SQL, "(`status`, `region_code`, `bill_day`)"), "sql=%s", rec.Actions[0].Execution.SQL)
	})

	t.Run("desc_index_variant_survives_rule_search_and_emits_executable_ddl", func(t *testing.T) {
		info := buildCatalogEquivalenceTableInfo(
			"shipping_manifest", "tenant_id", "hub_code", "ship_day", "freight",
			"idx_desc_tenant_hub_day",
			[]string{"tenant_id", "hub_code", "ship_day"},
			map[string]db.CatalogIndexPart{
				"tenant_id": {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
				"hub_code":  {FullWidth: &tTrue, Collation: "D", IndexType: "BTREE"},
				"ship_day":  {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
			},
		)
		sql := `SELECT id, hub_code, ship_day, payload
FROM shipping_manifest
WHERE tenant_id = 7
ORDER BY hub_code, ship_day
LIMIT 10`
		eval, report, _ := runConnectedRulePipeline(t, sql, "shipping_manifest", []string{"id", "tenant_id", "hub_code", "ship_day", "freight", "payload"}, info, "idx_desc_tenant_hub_day")
		require.NotNil(t, eval)
		require.Equal(t, StatusEvaluatedImproved, eval.Status, "rule layer must not drop ascending candidate against DESC index")
		require.True(t, eval.Baseline.NeedsSorting)
		require.False(t, eval.Candidate.NeedsSorting)
		require.Less(t, eval.Candidate.TotalCost, eval.Baseline.TotalCost)
		require.Equal(t, eval.Baseline.OutputRows, eval.Candidate.OutputRows)
		require.Len(t, report.Recommendations, 1)
		rec := report.Recommendations[0]
		require.Equal(t, "RECOMMEND", rec.Decision.Outcome)
		require.Equal(t, "QUANTIFIED", rec.Benefit.Status)
		require.Len(t, rec.Actions, 1)
		require.Equal(t, "AVAILABLE", rec.Actions[0].Execution.Availability, "DDL qualification must not treat DESC index as ascending duplicate")
		require.Contains(t, rec.Actions[0].Execution.SQL, "CREATE INDEX")
		require.True(t, strings.HasSuffix(rec.Actions[0].Execution.SQL, "(`tenant_id`, `hub_code`, `ship_day`)"), "sql=%s", rec.Actions[0].Execution.SQL)
		var descIdx *analysis.IndexDefinition
		for i := range report.Tables[0].Structure.Indexes {
			if report.Tables[0].Structure.Indexes[i].Name == "idx_desc_tenant_hub_day" {
				descIdx = &report.Tables[0].Structure.Indexes[i]
				break
			}
		}
		require.NotNil(t, descIdx)
		require.Equal(t, "BTREE", descIdx.Method)
		require.Equal(t, "DESC", descIdx.Keys[1].Direction)
	})

	t.Run("hash_index_does_not_suppress_btree_candidate_or_ddl", func(t *testing.T) {
		info := buildCatalogEquivalenceTableInfo(
			"billing_ledger", "status", "region_code", "bill_day", "amount",
			"idx_hash_status_region_day",
			[]string{"status", "region_code", "bill_day"},
			map[string]db.CatalogIndexPart{
				"status":      {FullWidth: &tTrue, Collation: "A", IndexType: "HASH"},
				"region_code": {FullWidth: &tTrue, Collation: "A", IndexType: "HASH"},
				"bill_day":    {FullWidth: &tTrue, Collation: "A", IndexType: "HASH"},
			},
		)
		existing := info.GetVirtualIndexes()
		require.Empty(t, existingCoveringIndex(existing, []string{"status", "region_code", "bill_day"}))
		kept := filterDuplicateWithExisting([]*candidateIndex{{columnNames: []string{"status", "region_code", "bill_day"}}}, existing)
		require.Len(t, kept, 1)
		sql := `SELECT region_code, bill_day, COUNT(payload) AS total_rows
FROM billing_ledger
WHERE status = 1
GROUP BY region_code, bill_day
ORDER BY region_code, bill_day
LIMIT 10`
		eval, report, _ := runConnectedRulePipeline(t, sql, "billing_ledger", []string{"id", "status", "region_code", "bill_day", "amount", "payload"}, info, "")
		require.NotNil(t, eval)
		require.Equal(t, StatusEvaluatedImproved, eval.Status)
		require.Len(t, report.Recommendations, 1)
		require.Equal(t, "AVAILABLE", report.Recommendations[0].Actions[0].Execution.Availability)
	})

	t.Run("counterexample_full_width_asc_btree_rejected_across_all_three_layers", func(t *testing.T) {
		info := buildCatalogEquivalenceTableInfo(
			"billing_ledger", "status", "region_code", "bill_day", "amount",
			"idx_full_status_region_day",
			[]string{"status", "region_code", "bill_day"},
			map[string]db.CatalogIndexPart{
				"status":      {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
				"region_code": {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
				"bill_day":    {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
			},
		)
		existing := info.GetVirtualIndexes()
		require.Equal(t, "idx_full_status_region_day", existingCoveringIndex(existing, []string{"status", "region_code", "bill_day"}))
		kept := filterDuplicateWithExisting([]*candidateIndex{{columnNames: []string{"status", "region_code", "bill_day"}}}, existing)
		require.Empty(t, kept, "full-width ascending B-tree duplicate must be filtered in rule layer")

		facts := compatibilityFacts()
		facts.TablesAnalyzed = []RelationRef{{Database: testRelationDatabase(), Table: "billing_ledger"}}
		facts.Issues[0].Database = testRelationDatabase()
		facts.Issues[0].Table = "billing_ledger"
		facts.Issues[0].Suggestions[0].Index = &IndexSpec{
			Schema: testRelationDatabase(), Table: "billing_ledger", Name: "idx_new_status_region_day", Method: "BTREE",
			KeyParts: []IndexKeyPart{{Column: "status"}, {Column: "region_code"}, {Column: "bill_day"}},
		}
		facts.WhatIf.appliedDesign = []recordedDesign{{
			SuggestionID: "index-category", Database: testRelationDatabase(), Table: "billing_ledger",
			Name: "idx_new_status_region_day", Columns: []string{"status", "region_code", "bill_day"},
		}}
		facts.TableStructures = []TableStructure{buildTableStructure(relation.Key{Database: testRelationDatabase(), Table: "billing_ledger"}, info)}
		report := BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
		require.NoError(t, report.ValidateReferences())
		require.Len(t, report.Recommendations, 1)
		require.Equal(t, "ADVISORY_ONLY", report.Recommendations[0].Actions[0].Execution.Availability)
		require.Empty(t, report.Recommendations[0].Actions[0].Execution.SQL)
	})

	t.Run("counterexample_legacy_unknown_catalog_still_suppresses_duplicate", func(t *testing.T) {
		info := buildCatalogEquivalenceTableInfo(
			"billing_ledger", "status", "region_code", "bill_day", "amount",
			"idx_legacy_status_region_day",
			[]string{"status", "region_code", "bill_day"},
			nil,
		)
		existing := info.GetVirtualIndexes()
		require.Equal(t, "idx_legacy_status_region_day", existingCoveringIndex(existing, []string{"status", "region_code", "bill_day"}))
		kept := filterDuplicateWithExisting([]*candidateIndex{{columnNames: []string{"status", "region_code", "bill_day"}}}, existing)
		require.Empty(t, kept, "legacy snapshot without catalog properties must remain conservatively treated as duplicate")
	})

	t.Run("ddl_guard_distinguishes_wider_full_width_from_wider_prefix", func(t *testing.T) {
		makeReport := func(regionFull bool) *analysis.AnalyzeResult {
			info := buildCatalogEquivalenceTableInfo(
				"billing_ledger", "status", "region_code", "bill_day", "amount",
				"idx_wider_status_region_day_amount",
				[]string{"status", "region_code", "bill_day", "amount"},
				map[string]db.CatalogIndexPart{
					"status":      {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
					"region_code": {FullWidth: &regionFull, Collation: "A", IndexType: "BTREE"},
					"bill_day":    {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
					"amount":      {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
				},
			)
			facts := compatibilityFacts()
			facts.TablesAnalyzed = []RelationRef{{Database: testRelationDatabase(), Table: "billing_ledger"}}
			facts.Issues[0].Database = testRelationDatabase()
			facts.Issues[0].Table = "billing_ledger"
			facts.Issues[0].Suggestions[0].Index = &IndexSpec{
				Schema: testRelationDatabase(), Table: "billing_ledger", Name: "idx_new_status_region_day", Method: "BTREE",
				KeyParts: []IndexKeyPart{{Column: "status"}, {Column: "region_code"}, {Column: "bill_day"}},
			}
			facts.WhatIf.appliedDesign = []recordedDesign{{
				SuggestionID: "index-category", Database: testRelationDatabase(), Table: "billing_ledger",
				Name: "idx_new_status_region_day", Columns: []string{"status", "region_code", "bill_day"},
			}}
			facts.TableStructures = []TableStructure{buildTableStructure(relation.Key{Database: testRelationDatabase(), Table: "billing_ledger"}, info)}
			report := BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
			require.NoError(t, report.ValidateReferences())
			return report
		}

		fullReport := makeReport(true)
		require.Equal(t, "ADVISORY_ONLY", fullReport.Recommendations[0].Actions[0].Execution.Availability)
		require.Empty(t, fullReport.Recommendations[0].Actions[0].Execution.SQL)

		prefixReport := makeReport(false)
		require.Equal(t, "AVAILABLE", prefixReport.Recommendations[0].Actions[0].Execution.Availability)
		require.Contains(t, prefixReport.Recommendations[0].Actions[0].Execution.SQL, "CREATE INDEX")
	})

	t.Run("quick_validate_and_public_fallback_enforce_same_equivalence_rule", func(t *testing.T) {
		prefixInfo := buildCatalogEquivalenceTableInfo(
			"billing_ledger", "status", "region_code", "bill_day", "amount",
			"idx_prefix_status_region_day",
			[]string{"status", "region_code", "bill_day"},
			map[string]db.CatalogIndexPart{
				"status":      {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
				"region_code": {FullWidth: &tFalse, Collation: "A", IndexType: "BTREE"},
				"bill_day":    {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
			},
		)
		fullInfo := buildCatalogEquivalenceTableInfo(
			"billing_ledger", "status", "region_code", "bill_day", "amount",
			"idx_full_status_region_day",
			[]string{"status", "region_code", "bill_day"},
			map[string]db.CatalogIndexPart{
				"status":      {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
				"region_code": {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
				"bill_day":    {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
			},
		)
		sql := `SELECT id FROM billing_ledger WHERE status = 1 ORDER BY region_code, bill_day LIMIT 10`
		tidbStmt, err := parser.ParseOneStmt(sql)
		require.NoError(t, err)
		stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
		provider := globalCostColumnProvider{columns: map[string][]string{"billing_ledger": {"id", "status", "region_code", "bill_day", "amount", "payload"}}}
		vtable, err := explain.NewVirtualTableBuilder().WithColumnProvider(provider).WithDefaultDatabase(testRelationDatabase()).BuildVirtualTable(stmt)
		require.NoError(t, err)
		pt := vtable.AllPhysicalTables()[0]
		cand := &candidateIndex{deferCost: true, columnNames: []string{"status", "region_code", "bill_day"}}

		prefixCtx := &AdvisorContext{AnalyzeContext: &AnalyzeContext{Language: "en", Schema: testRelationDatabase(), OptimizationConfig: DefaultOptimizationConfig()}}
		require.True(t, quickValidateCandidate(prefixCtx, cand, pt.WhereDNF.Conjuncts, prefixInfo.GetVirtualIndexes(), pt, prefixInfo),
			"quickValidateCandidate must allow full-width candidate against prefix index")

		fullCtx := &AdvisorContext{AnalyzeContext: &AnalyzeContext{Language: "en", Schema: testRelationDatabase(), OptimizationConfig: DefaultOptimizationConfig()}}
		require.False(t, quickValidateCandidate(fullCtx, cand, pt.WhereDNF.Conjuncts, fullInfo.GetVirtualIndexes(), pt, fullInfo),
			"quickValidateCandidate must reject full-width duplicate against full-width ascending B-tree")

		// Verify public IndexDefinition fallback matches the same rule when existingIndexes is absent.
		prefixLen := int64(4)
		require.False(t, existingPublicIndexCovers([]analysis.IndexDefinition{
			{Name: "idx_prefix", Method: "BTREE", Keys: []analysis.IndexKeyPart{{Column: "status", Direction: "ASC"}, {Column: "region_code", Direction: "ASC", PrefixLength: &prefixLen}, {Column: "bill_day", Direction: "ASC"}}},
			{Name: "idx_desc", Method: "BTREE", Keys: []analysis.IndexKeyPart{{Column: "status", Direction: "ASC"}, {Column: "region_code", Direction: "DESC"}, {Column: "bill_day", Direction: "ASC"}}},
			{Name: "idx_hash", Method: "HASH", Keys: []analysis.IndexKeyPart{{Column: "status", Direction: "ASC"}, {Column: "region_code", Direction: "ASC"}, {Column: "bill_day", Direction: "ASC"}}},
			{Name: "idx_expr", Method: "BTREE", Keys: []analysis.IndexKeyPart{{ExpressionStatus: "PRESENT", Direction: "ASC"}, {Column: "region_code", Direction: "ASC"}, {Column: "bill_day", Direction: "ASC"}}},
		}, []string{"status", "region_code", "bill_day"}))
		require.True(t, existingPublicIndexCovers([]analysis.IndexDefinition{
			{Name: "idx_full", Method: "BTREE", Keys: []analysis.IndexKeyPart{{Column: "status", Direction: "ASC"}, {Column: "region_code", Direction: "ASC"}, {Column: "bill_day", Direction: "ASC"}}},
		}, []string{"status", "region_code", "bill_day"}))
	})
}

func TestSameNameNonEquivalentExistingIndexEndToEndRecommendationAndDDL(t *testing.T) {
	tTrue, tFalse := true, false

	for _, tc := range []struct {
		name          string
		collidingName string
		cols          []string
		sql           string
		parts         map[string]db.CatalogIndexPart
	}{
		{
			name:          "same_name_prefix_index",
			collidingName: "idx_orders_status_region",
			cols:          []string{"status", "region"},
			sql:           `SELECT id FROM orders WHERE status = 1 ORDER BY region LIMIT 10`,
			parts: map[string]db.CatalogIndexPart{
				"status": {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
				"region": {FullWidth: &tFalse, Collation: "A", IndexType: "BTREE"},
			},
		},
		{
			name:          "same_name_mixed_desc_index",
			collidingName: "idx_orders_status_region_bill_day",
			cols:          []string{"status", "region", "bill_day"},
			sql:           `SELECT id FROM orders WHERE status = 1 ORDER BY region ASC, bill_day ASC LIMIT 10`,
			parts: map[string]db.CatalogIndexPart{
				"status":   {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
				"region":   {FullWidth: &tTrue, Collation: "D", IndexType: "BTREE"},
				"bill_day": {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := buildCatalogEquivalenceTableInfo(
				"orders", "status", "region", "bill_day", "amount",
				tc.collidingName, tc.cols, tc.parts,
			)
			tidbStmt, err := parser.ParseOneStmt(tc.sql)
			require.NoError(t, err)
			stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
			provider := globalCostColumnProvider{columns: map[string][]string{
				"orders": {"id", "status", "region", "bill_day", "amount", "payload"},
			}}
			vtable, err := explain.NewVirtualTableBuilder().WithColumnProvider(provider).WithDefaultDatabase(testRelationDatabase()).BuildVirtualTable(stmt)
			require.NoError(t, err)

			ctx := &AnalyzeContext{
				SQL:                tc.sql,
				Stmt:               stmt,
				Schema:             testRelationDatabase(),
				Language:           "en",
				VTable:             vtable,
				TableInfos:         keyedTableInfos(map[string]*db.TableInfo{"orders": info}),
				OptimizationConfig: DefaultOptimizationConfig(),
			}

			// Rule layer generates a non-colliding index name (<= 64 chars) when the
			// default name is already taken by the prefix/mixed-DESC index.
			advisorCtx := &AdvisorContext{AnalyzeContext: ctx}
			sug := buildIndexSuggestion(advisorCtx, "orders", &candidateIndex{
				columnNames: tc.cols,
				selectivity: 0.05,
			}, "ISS_COLLIDE", info)
			require.NotNil(t, sug)
			require.NotNil(t, sug.Index)
			require.NotEqual(t, tc.collidingName, sug.Index.Name, "rule suggestion must avoid colliding existing index name")
			require.LessOrEqual(t, len(sug.Index.Name), 64)
			require.Equal(t, tc.collidingName+"_2", sug.Index.Name)

			issue := &Issue{
				ID:          "ISS_COLLIDE",
				Rule:        "index_advisor",
				Category:    "INDEX",
				Type:        IssueFullTableScan,
				Severity:    analysis.SeverityError,
				Database:    testRelationDatabase(),
				Table:       "orders",
				Columns:     tc.cols,
				Suggestions: []*Suggestion{sug},
			}
			eval := evaluateIssueSuggestions(ctx, []*Issue{issue})
			require.NotNil(t, eval)
			require.Equal(t, StatusEvaluatedImproved, eval.Status)
			require.Equal(t, eval.Baseline.OutputRows, eval.Candidate.OutputRows)
			require.True(t, eval.Baseline.NeedsSorting, "existing prefix/mixed-DESC index must retain PlanSort")
			require.False(t, eval.Candidate.NeedsSorting, "full-width ascending candidate must eliminate PlanSort")
			require.Less(t, eval.Candidate.TotalCost, eval.Baseline.TotalCost)
			require.NotEmpty(t, eval.UsedSuggestedIndexes)
			require.Contains(t, eval.UsedSuggestedIndexes[0], tc.collidingName+"_2")

			facts := &OptimizeResult{
				SQL:             tc.sql,
				Language:        "en",
				TablesAnalyzed:  []RelationRef{{Database: testRelationDatabase(), Table: "orders"}},
				Issues:          []*Issue{issue},
				WhatIf:          eval,
				TableStructures: []TableStructure{buildTableStructure(relation.Key{Database: testRelationDatabase(), Table: "orders"}, info)},
			}
			report := BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
			require.NoError(t, report.ValidateReferences())
			require.Len(t, report.Recommendations, 1)
			require.Equal(t, "RECOMMEND", report.Recommendations[0].Decision.Outcome)
			require.Equal(t, "AVAILABLE", report.Recommendations[0].Actions[0].Execution.Availability)
			require.Contains(t, report.Recommendations[0].Actions[0].Execution.SQL, "CREATE INDEX `"+tc.collidingName+"_2`")
		})
	}

	t.Run("counterexample_same_name_full_width_ascending_is_suppressed", func(t *testing.T) {
		const collidingName = "idx_orders_status_region"
		cols := []string{"status", "region"}
		info := buildCatalogEquivalenceTableInfo(
			"orders", "status", "region", "bill_day", "amount",
			collidingName, cols,
			map[string]db.CatalogIndexPart{
				"status": {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
				"region": {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"},
			},
		)
		require.Equal(t, collidingName, existingCoveringIndex(info.GetVirtualIndexes(), cols))
		require.Empty(t, filterDuplicateWithExisting([]*candidateIndex{{columnNames: cols}}, info.GetVirtualIndexes()))
	})

	t.Run("long_index_name_collision_respects_mysql_64_char_limit", func(t *testing.T) {
		longTable := "very_long_table_name_for_index_naming_collision_boundary_test"
		longCols := []string{"first_col", "second_col"}
		base := generateIndexName(longTable, longCols)
		require.Len(t, base, 64)
		info := &db.TableInfo{
			Indexes: []*db.TableIndexInfo{{Meta: &db.TableIndexMeta{Name: base}}},
		}
		got := generateUniqueIndexName(longTable, longCols, info)
		require.NotEqual(t, base, got)
		require.LessOrEqual(t, len(got), 64)
		require.True(t, strings.HasSuffix(got, "_2"))
	})

	t.Run("distinct_column_candidates_with_colliding_default_virtual_names_stay_distinct", func(t *testing.T) {
		info := buildCatalogEquivalenceTableInfo(
			"orders", "a_b", "c", "a", "b_c",
			"idx_existing", []string{"a_b"},
			map[string]db.CatalogIndexPart{"a_b": {FullWidth: &tTrue, Collation: "A", IndexType: "BTREE"}},
		)
		ctx := &AnalyzeContext{
			Schema:             testRelationDatabase(),
			Language:           "en",
			TableInfos:         keyedTableInfos(map[string]*db.TableInfo{"orders": info}),
			OptimizationConfig: DefaultOptimizationConfig(),
		}
		groups, _, _ := collectIssueCandidates(ctx, []*Issue{
			{
				ID: "I1", Rule: "r", Database: testRelationDatabase(), Table: "orders",
				Suggestions: []*Suggestion{{
					ID: "S1", Database: testRelationDatabase(), Table: "orders",
					IndexColumns: []string{"a_b", "c"}, Actions: []*SugAction{{Type: SugCreateIndex}},
				}},
			},
			{
				ID: "I2", Rule: "r", Database: testRelationDatabase(), Table: "orders",
				Suggestions: []*Suggestion{{
					ID: "S2", Database: testRelationDatabase(), Table: "orders",
					IndexColumns: []string{"a", "b_c"}, Actions: []*SugAction{{Type: SugCreateIndex}},
				}},
			},
		}, nil)
		require.Len(t, groups, 2)
		c1, c2 := groups[0].Candidates[0], groups[1].Candidates[0]
		require.NotEqual(t, c1.Index.Name, c2.Index.Name)
		require.True(t, globalCandidatesCompatible([]*globalIndexCandidate{c1}, c2))
	})
}
