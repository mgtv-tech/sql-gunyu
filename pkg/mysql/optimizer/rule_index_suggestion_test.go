package optimizer

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

func TestSanitizeIndexColumns(t *testing.T) {
	cols := []string{" log_text ", "LOG_TEXT", "", "created_at", "created_at", "id"}
	got := sanitizeIndexColumns(cols)
	want := []string{"log_text", "created_at", "id"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sanitizeIndexColumns() = %v, want %v", got, want)
	}
}

func TestSimpleIndexSuggestion_DedupColumnsInActionSQL(t *testing.T) {
	ctx := &AnalyzeContext{
		Language:           "en",
		Schema:             testRelationDatabase(),
		OptimizationConfig: DefaultOptimizationConfig(),
	}
	issue := &Issue{
		ID:      "EXP001",
		Table:   "logs",
		Columns: []string{"log_text", "log_text", "created_at", "created_at"},
	}

	sugs := simpleIndexSuggestion(ctx, "logs", issue)
	if len(sugs) != 1 {
		t.Fatalf("expected 1 suggestion, got %d", len(sugs))
	}
	if len(sugs[0].Actions) != 1 {
		t.Fatalf("expected 1 action, got %d", len(sugs[0].Actions))
	}

	gotSQL := sugs[0].Actions[0].SQL
	wantSQL := "CREATE INDEX `idx_logs_log_text_created_at` ON `test`.`logs` (`log_text`, `created_at`)"
	if gotSQL != wantSQL {
		t.Fatalf("action SQL = %q, want %q", gotSQL, wantSQL)
	}

	if !reflect.DeepEqual(sugs[0].IndexColumns, []string{"log_text", "created_at"}) {
		t.Fatalf("IndexColumns = %v, want [log_text created_at]", sugs[0].IndexColumns)
	}
}

func TestBuildIndexBasisLocalizesEvidence(t *testing.T) {
	stats := &db.TableStats{
		TotalRows: 3021154,
		Columns: []*db.ColumnStats{{
			Name:          "sku",
			DistinctCount: 98091,
		}},
	}
	stats.InitColumnsMap()
	tableInfo := &db.TableInfo{Stats: stats}

	enCtx := &AnalyzeContext{Language: "en"}
	if got, want := buildIndexBasis(enCtx, tableInfo, []string{"sku"}), "table rows=3021154; columns=[sku (cardinality=98091, selectivity=3.25%)]"; got != want {
		t.Fatalf("english basis = %q, want %q", got, want)
	}

	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatalf("load zh translations: %v", err)
	}

	zhCtx := &AnalyzeContext{Language: "zh-CN", Catalog: catalog}
	if got, want := buildIndexBasis(zhCtx, tableInfo, []string{"sku"}), "表行数=3021154；相关列=[sku（基数=98091，选择度=3.25%）]"; got != want {
		t.Fatalf("chinese basis = %q, want %q", got, want)
	}
}

func TestBuildIndexSuggestion_DedupColumnsInActionSQL(t *testing.T) {
	tableInfo := &db.TableInfo{
		Meta: &db.TableMeta{
			Schema: testRelationDatabase(),
			Name:   "logs",
			Columns: []*db.TableColumnMeta{
				{Name: "log_text", NameL: "log_text"},
				{Name: "created_at", NameL: "created_at"},
			},
		},
	}
	ctx := &AdvisorContext{
		AnalyzeContext: &AnalyzeContext{
			Language:           "en",
			Schema:             testRelationDatabase(),
			OptimizationConfig: DefaultOptimizationConfig(),
			TableInfos:         keyedTableInfos(map[string]*db.TableInfo{"logs": tableInfo}),
		},
	}
	candidate := &candidateIndex{
		columnNames: []string{"log_text", "LOG_TEXT", "created_at", "created_at"},
		joinCols:    "log_text,log_text,created_at,created_at",
	}

	sug := buildIndexSuggestion(ctx, "logs", candidate, nil, tableInfo)
	if sug == nil {
		t.Fatal("expected suggestion not nil")
	}
	if len(sug.Actions) != 1 {
		t.Fatalf("expected 1 action, got %d", len(sug.Actions))
	}

	gotSQL := sug.Actions[0].SQL
	wantSQL := "CREATE INDEX `idx_logs_log_text_created_at` ON `test`.`logs` (`log_text`, `created_at`)"
	if gotSQL != wantSQL {
		t.Fatalf("action SQL = %q, want %q", gotSQL, wantSQL)
	}

	if !reflect.DeepEqual(sug.IndexColumns, []string{"log_text", "created_at"}) {
		t.Fatalf("IndexColumns = %v, want [log_text created_at]", sug.IndexColumns)
	}
	if sug.Priority != 8 {
		t.Fatalf("Priority = %d, want stable non-local-cost priority 8", sug.Priority)
	}
}

func TestBuildIndexSuggestion_RejectsUnknownPhysicalColumn(t *testing.T) {
	ctx := &AdvisorContext{
		AnalyzeContext: &AnalyzeContext{
			Language:           "en",
			OptimizationConfig: DefaultOptimizationConfig(),
		},
	}
	tableInfo := mockIndexCandidateTableInfo("order_items", 100000, map[string]int64{
		"sku":   10000,
		"qty":   5,
		"price": 30000,
	})
	candidate := &candidateIndex{
		columnNames: []string{"qty", "item_total", "sku", "price"},
	}

	if sug := buildIndexSuggestion(ctx, "order_items", candidate, nil, tableInfo); sug != nil {
		t.Fatalf("expected unknown aggregate alias to reject suggestion, got %#v", sug)
	}
}

func TestCandidateIndexesForConjunct_EnumeratesRangeLeadingAlternatives(t *testing.T) {
	for _, sqlOrder := range [][]string{{"qty", "price"}, {"price", "qty"}} {
		t.Run(strings.Join(sqlOrder, "_then_"), func(t *testing.T) {
			tableInfo := mockIndexCandidateTableInfo("order_items", 2992006, map[string]int64{
				"sku":   93565,
				"qty":   5,
				"price": 35415,
			})
			pt := explain.NewVirtualTable(parser.NewCIStr("order_items"), explain.VTablePhysical, nil)
			pt.RealName = parser.NewCIStr("order_items")
			pt.Schema = parser.NewCIStr(testRelationDatabase())
			pt.AllColumns.Add("sku")
			pt.AllColumns.Add("qty")
			pt.AllColumns.Add("price")
			pt.AvailableColumns.Add(explain.NewVirtualField(&parser.ColumnName{Name: parser.NewCIStr("sku")}, explain.VFieldSelect))
			pt.AvailableColumns.Add(explain.NewVirtualField(&parser.ColumnName{Name: parser.NewCIStr("qty")}, explain.VFieldSelect))
			pt.AvailableColumns.Add(explain.NewVirtualField(&parser.ColumnName{Name: parser.NewCIStr("price")}, explain.VFieldSelect))

			conjunct := explain.NewConjunct()
			for _, column := range sqlOrder {
				conjunct.AppendCondition(&explain.OpCondition{
					ColumnL: column,
					Code:    explain.OpConditionCodeRange,
				})
			}

			ctx := &AdvisorContext{AnalyzeContext: &AnalyzeContext{
				Language:           "en",
				OptimizationConfig: DefaultOptimizationConfig(),
			}}
			candidates, warnings := candidateIndexesForConjuncts(ctx, pt, tableInfo, []*explain.Conjunct{conjunct}, nil)
			if len(warnings) != 0 {
				t.Fatalf("unexpected warnings: %#v", warnings)
			}

			leaders := make(map[string]bool)
			for _, candidate := range candidates {
				if len(candidate.columnNames) > 0 {
					leaders[strings.ToLower(candidate.columnNames[0])] = true
				}
			}
			if !leaders["qty"] || !leaders["price"] {
				t.Fatalf("range-leading candidates = %v, want both qty and price; candidates=%#v", leaders, candidates)
			}
		})
	}
}

type indexSuggestionColumnProvider map[string][]string

func (p indexSuggestionColumnProvider) GetTableColumns(_, table string) []string {
	return p[table]
}

func (p indexSuggestionColumnProvider) GetPrimaryKeyColumns(_, _ string) []string {
	return nil
}

type streamRuntimeColumnProvider struct{}

func (streamRuntimeColumnProvider) GetTableColumns(_, table string) []string {
	if table != "stream_runtime_log" {
		return nil
	}
	return []string{"id", "created_at", "app_name", "stream_id", "frame", "send_bytes", "recv_bytes", "kbps_send_30", "kbps_recv_30"}
}

func (streamRuntimeColumnProvider) GetPrimaryKeyColumns(_, table string) []string {
	if table == "stream_runtime_log" {
		return []string{"id"}
	}
	return nil
}

func TestHandleMissingIndex_RetainsSelectiveCompositeOfLowDistinctRatioColumns(t *testing.T) {
	const sql = "SELECT * FROM stream_runtime_log WHERE app_name = 'live_test-100001' AND stream_id = 'ZVjlJ1' ORDER BY id DESC LIMIT 2"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL: %v", err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	pt, err := explain.NewVirtualTableBuilder().
		WithDefaultDatabase(testRelationDatabase()).
		WithColumnProvider(streamRuntimeColumnProvider{}).
		BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build virtual table: %v", err)
	}
	pt.TableAccess = &explain.ExplainTableAccess{AccessType: "index", RowsExaminedPerScan: 2}

	tableInfo := mockIndexCandidateTableInfo("stream_runtime_log", 3_000_000, map[string]int64{
		"id":        3_000_000,
		"app_name":  100,
		"stream_id": 1000,
	})
	ctx := &AdvisorContext{AnalyzeContext: &AnalyzeContext{
		SQL:                sql,
		Stmt:               stmt,
		Schema:             testRelationDatabase(),
		VTable:             pt,
		TableInfos:         keyedTableInfos(map[string]*db.TableInfo{"stream_runtime_log": tableInfo}),
		Language:           "en",
		OptimizationConfig: DefaultOptimizationConfig(),
	}}

	issues := handleMissingIndexByNew(ctx, pt, tableInfo, pt.WhereDNF.Conjuncts, nil)
	if len(issues) != 1 || len(issues[0].Suggestions) != 1 {
		t.Fatalf("issues = %#v, want one actionable composite-index suggestion", issues)
	}
	suggestion := issues[0].Suggestions[0]
	if got, want := suggestion.IndexColumns, []string{"stream_id", "app_name"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("index columns = %v, want %v", got, want)
	}
	if len(suggestion.Actions) != 1 || !strings.Contains(suggestion.Actions[0].SQL, "(`stream_id`, `app_name`)") {
		t.Fatalf("actions = %#v, want executable composite-index DDL", suggestion.Actions)
	}
}

func TestHandleMissingIndex_AdmitsLowDistinctRatioCompositeForEvaluation(t *testing.T) {
	const sql = "SELECT id FROM events WHERE enabled = 1 AND status = 'ready'"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL: %v", err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	pt, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(testRelationDatabase()).WithColumnProvider(indexSuggestionColumnProvider{
		"events": {"id", "enabled", "status"},
	}).BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build virtual table: %v", err)
	}
	pt.TableAccess = &explain.ExplainTableAccess{AccessType: "ALL", RowsExaminedPerScan: 3_000_000}

	tableInfo := mockIndexCandidateTableInfo("events", 3_000_000, map[string]int64{
		"id":      3_000_000,
		"enabled": 2,
		"status":  4,
	})
	ctx := &AdvisorContext{AnalyzeContext: &AnalyzeContext{
		SQL:                sql,
		Stmt:               stmt,
		Schema:             testRelationDatabase(),
		VTable:             pt,
		TableInfos:         keyedTableInfos(map[string]*db.TableInfo{"events": tableInfo}),
		Language:           "en",
		OptimizationConfig: DefaultOptimizationConfig(),
	}}

	issues := handleMissingIndexByNew(ctx, pt, tableInfo, pt.WhereDNF.Conjuncts, nil)
	if len(issues) != 1 || issues[0].Type != IssueFullTableScan || len(issues[0].Suggestions) == 0 {
		t.Fatalf("legal low-NDV composite must reach evaluation: %+v", issues)
	}
	got := make([][]string, 0, len(issues[0].Suggestions))
	for _, suggestion := range issues[0].Suggestions {
		got = append(got, suggestion.IndexColumns)
	}
	want := [][]string{{"status", "enabled"}, {"status", "enabled", "id"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("narrow and covering columns=%v, want %v", got, want)
	}
}

func TestHandleMissingIndex_AggregateAliasAndRangeAlternatives(t *testing.T) {
	const sql = "SELECT sku, SUM(qty * price) AS item_total FROM order_items WHERE qty >= 2 AND price >= 10 GROUP BY sku ORDER BY item_total DESC LIMIT 50"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL: %v", err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	pt, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(testRelationDatabase()).WithColumnProvider(indexSuggestionColumnProvider{
		"order_items": {"id", "order_id", "sku", "qty", "price", "created_at"},
	}).BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build virtual table: %v", err)
	}
	pt.TableAccess = &explain.ExplainTableAccess{AccessType: "ALL", RowsExaminedPerScan: 2992006}

	tableInfo := mockIndexCandidateTableInfo("order_items", 2992006, map[string]int64{
		"sku":   93565,
		"qty":   5,
		"price": 35415,
	})
	ctx := &AdvisorContext{AnalyzeContext: &AnalyzeContext{
		SQL:                sql,
		Stmt:               stmt,
		Schema:             testRelationDatabase(),
		VTable:             pt,
		TableInfos:         keyedTableInfos(map[string]*db.TableInfo{"order_items": tableInfo}),
		Language:           "en",
		OptimizationConfig: DefaultOptimizationConfig(),
	}}
	issues := handleMissingIndexByNew(ctx, pt, tableInfo, pt.WhereDNF.Conjuncts, nil)
	if len(issues) != 1 {
		t.Fatalf("issues = %d, want one issue containing alternatives", len(issues))
	}
	if len(issues[0].Suggestions) < 2 {
		t.Fatalf("suggestions = %d, want range-leading alternatives", len(issues[0].Suggestions))
	}

	want := map[string]bool{
		"price,qty,sku": false,
		"qty,price,sku": false,
	}
	for _, suggestion := range issues[0].Suggestions {
		if strings.Contains(suggestion.Reason, "eliminates filesort") || strings.Contains(suggestion.Reason, "filtered via ICP") {
			t.Fatalf("aggregate ordering was incorrectly satisfied: %s", suggestion.Reason)
		}
		columns := strings.ToLower(strings.Join(suggestion.IndexColumns, ","))
		if strings.Contains(columns, "item_total") || strings.Contains(suggestion.Actions[0].SQL, "item_total") {
			t.Fatalf("aggregate alias leaked into executable suggestion: %#v", suggestion)
		}
		if _, ok := want[columns]; ok {
			want[columns] = true
		}
	}
	for columns, found := range want {
		if !found {
			t.Fatalf("missing candidate %s; suggestions=%#v", columns, issues[0].Suggestions)
		}
	}
}

func TestGetColumnSelectivity_ReturnsClampedDistinctRatio(t *testing.T) {
	tableInfo := mockIndexCandidateTableInfo("items", 100, map[string]int64{
		"normal": 25,
		"capped": 200,
	})
	if got := getColumnSelectivity(tableInfo, "normal"); got != 0.25 {
		t.Fatalf("normal distinct ratio = %v, want 0.25", got)
	}
	if got := getColumnSelectivity(tableInfo, "capped"); got != 1 {
		t.Fatalf("capped distinct ratio = %v, want 1", got)
	}
	if got := getColumnSelectivity(tableInfo, "missing"); got != 0 {
		t.Fatalf("missing-column distinct ratio = %v, want 0", got)
	}
}

func mockIndexCandidateTableInfo(table string, rows int64, columns map[string]int64) *db.TableInfo {
	meta := &db.TableMeta{Name: table, Rows: rows}
	stats := &db.TableStats{Table: table, TotalRows: rows}
	for name, distinct := range columns {
		meta.Columns = append(meta.Columns, &db.TableColumnMeta{Name: name, NameL: strings.ToLower(name), DataType: "bigint"})
		stats.Columns = append(stats.Columns, &db.ColumnStats{Name: name, DataType: "bigint", DistinctCount: distinct})
	}
	stats.InitColumnsMap()
	return &db.TableInfo{Meta: meta, Stats: stats}
}

func TestJoinRuleCheckJoinIndex_DedupIssueColumns(t *testing.T) {
	rule := &JoinRule{}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")
	pt.Schema = parser.NewCIStr(testRelationDatabase())
	pt.TableAccess = &explain.ExplainTableAccess{
		AccessType:          "ALL",
		RowsExaminedPerScan: 1000,
	}
	pt.JoinFields = explain.NewVirtualFieldSet()

	newJoinCol := func(name string) *parser.ColumnName {
		return &parser.ColumnName{
			Table: parser.NewCIStr("logs"),
			Name:  parser.NewCIStr(name),
		}
	}
	pt.JoinFields.Add(explain.NewVirtualField(newJoinCol("log_text"), explain.VFieldJoinOn))
	pt.JoinFields.Add(explain.NewVirtualField(newJoinCol("log_text"), explain.VFieldJoinOn))
	pt.JoinFields.Add(explain.NewVirtualField(newJoinCol("created_at"), explain.VFieldJoinOn))
	pt.JoinFields.Add(explain.NewVirtualField(newJoinCol("created_at"), explain.VFieldJoinOn))

	ctx := &AnalyzeContext{
		Language:           "en",
		Schema:             testRelationDatabase(),
		OptimizationConfig: DefaultOptimizationConfig(),
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"logs": {
				ColIndexes: map[string][]*db.TableIndexInfo{},
			},
		}),
	}

	issues := rule.checkJoinIndex(ctx, pt, 0)
	if len(issues) != 1 {
		t.Fatalf("expected 1 issue, got %d", len(issues))
	}

	got := issues[0].Columns
	want := []string{"log_text", "created_at"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("issue columns = %v, want %v", got, want)
	}
}

func TestJoinRuleCheckJoinIndex_DedupSameColumnsAcrossJoinIDs(t *testing.T) {
	rule := &JoinRule{}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")
	pt.Schema = parser.NewCIStr(testRelationDatabase())
	pt.TableAccess = &explain.ExplainTableAccess{
		AccessType:          "ALL",
		RowsExaminedPerScan: 1000,
	}
	pt.JoinFields = explain.NewVirtualFieldSet()

	newJoinCol := func(name string) *parser.ColumnName {
		return &parser.ColumnName{
			Table: parser.NewCIStr("logs"),
			Name:  parser.NewCIStr(name),
		}
	}
	addJoinField := func(joinID int, col string) {
		vf := explain.NewVirtualField(newJoinCol(col), explain.VFieldJoinOn)
		vf.JoinID = joinID
		pt.JoinFields.Add(vf)
	}

	addJoinField(1, "a")
	addJoinField(1, "b")
	addJoinField(2, "a")
	addJoinField(2, "b")

	ctx := &AnalyzeContext{
		Language:           "en",
		Schema:             testRelationDatabase(),
		OptimizationConfig: DefaultOptimizationConfig(),
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"logs": {
				ColIndexes: map[string][]*db.TableIndexInfo{},
			},
		}),
	}

	issues := rule.checkJoinIndex(ctx, pt, 0)
	if len(issues) != 1 {
		t.Fatalf("expected 1 issue, got %d", len(issues))
	}

	got := strings.ToLower(strings.Join(issues[0].Columns, ","))
	if got != "a,b" {
		t.Fatalf("issue columns = %q, want %q", got, "a,b")
	}
}

func TestJoinRuleCheckJoinIndex_KeepLongestWhenPrefixCovered(t *testing.T) {
	rule := &JoinRule{}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")
	pt.Schema = parser.NewCIStr(testRelationDatabase())
	pt.TableAccess = &explain.ExplainTableAccess{
		AccessType:          "ALL",
		RowsExaminedPerScan: 1000,
	}
	pt.JoinFields = explain.NewVirtualFieldSet()

	newJoinCol := func(name string) *parser.ColumnName {
		return &parser.ColumnName{
			Table: parser.NewCIStr("logs"),
			Name:  parser.NewCIStr(name),
		}
	}
	addJoinField := func(joinID int, col string) {
		vf := explain.NewVirtualField(newJoinCol(col), explain.VFieldJoinOn)
		vf.JoinID = joinID
		pt.JoinFields.Add(vf)
	}

	// joinID=1 -> (a)
	addJoinField(1, "a")
	// joinID=2 -> (a,b)
	addJoinField(2, "a")
	addJoinField(2, "b")
	// joinID=3 -> (a,b,c)
	addJoinField(3, "a")
	addJoinField(3, "b")
	addJoinField(3, "c")
	// joinID=4 -> (a,d) 非前缀覆盖，需保留
	addJoinField(4, "a")
	addJoinField(4, "d")

	ctx := &AnalyzeContext{
		Language:           "en",
		Schema:             testRelationDatabase(),
		OptimizationConfig: DefaultOptimizationConfig(),
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"logs": {
				ColIndexes: map[string][]*db.TableIndexInfo{},
			},
		}),
	}

	issues := rule.checkJoinIndex(ctx, pt, 0)
	if len(issues) != 2 {
		t.Fatalf("expected 2 issues, got %d", len(issues))
	}

	got := map[string]bool{}
	for _, issue := range issues {
		got[strings.ToLower(strings.Join(issue.Columns, ","))] = true
	}

	if !got["a,b,c"] || !got["a,d"] {
		t.Fatalf("unexpected issue columns set: %+v", got)
	}
	if got["a"] || got["a,b"] {
		t.Fatalf("prefix-covered candidates should be removed, got: %+v", got)
	}
}

func TestJoinRuleCheckJoinIndex_MultiColumnJoinNeedsAllColumnsCovered(t *testing.T) {
	rule := &JoinRule{}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")
	pt.Schema = parser.NewCIStr(testRelationDatabase())
	pt.TableAccess = &explain.ExplainTableAccess{
		AccessType:          "ALL",
		RowsExaminedPerScan: 1000,
	}
	pt.JoinFields = explain.NewVirtualFieldSet()

	addJoinField := func(joinID int, col string) {
		vf := explain.NewVirtualField(&parser.ColumnName{
			Table: parser.NewCIStr("logs"),
			Name:  parser.NewCIStr(col),
		}, explain.VFieldJoinOn)
		vf.JoinID = joinID
		pt.JoinFields.Add(vf)
	}
	addJoinField(1, "a")
	addJoinField(1, "b")

	idxA := newTableIndexInfo("idx_a", "logs", "a")
	ctx := &AnalyzeContext{
		Language:           "en",
		Schema:             testRelationDatabase(),
		OptimizationConfig: DefaultOptimizationConfig(),
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"logs": {
				Indexes: []*db.TableIndexInfo{idxA},
				ColIndexes: map[string][]*db.TableIndexInfo{
					"a": {idxA},
				},
				CompositeIndexCols: map[string][]*db.TableIndexInfo{},
			},
		}),
	}

	issues := rule.checkJoinIndex(ctx, pt, 0)
	if len(issues) != 1 {
		t.Fatalf("expected 1 issue, got %d", len(issues))
	}
	if got := strings.ToLower(strings.Join(issues[0].Columns, ",")); got != "a,b" {
		t.Fatalf("issue columns = %q, want %q", got, "a,b")
	}
}

func TestJoinRuleCheckJoinIndex_MultiColumnJoinRequiresOneCompletePrefix(t *testing.T) {
	rule := &JoinRule{}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")
	pt.Schema = parser.NewCIStr(testRelationDatabase())
	pt.TableAccess = &explain.ExplainTableAccess{
		AccessType:          "ALL",
		RowsExaminedPerScan: 1000,
	}
	pt.JoinFields = explain.NewVirtualFieldSet()

	addJoinField := func(joinID int, col string) {
		vf := explain.NewVirtualField(&parser.ColumnName{
			Table: parser.NewCIStr("logs"),
			Name:  parser.NewCIStr(col),
		}, explain.VFieldJoinOn)
		vf.JoinID = joinID
		pt.JoinFields.Add(vf)
	}
	addJoinField(1, "a")
	addJoinField(1, "b")
	addJoinField(1, "c")

	idxAB := newTableIndexInfo("idx_a_b", "logs", "a", "b")
	idxBC := newTableIndexInfo("idx_b_c", "logs", "b", "c")
	ctx := &AnalyzeContext{
		Language:           "en",
		Schema:             testRelationDatabase(),
		OptimizationConfig: DefaultOptimizationConfig(),
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"logs": {
				Indexes: []*db.TableIndexInfo{idxAB, idxBC},
				ColIndexes: map[string][]*db.TableIndexInfo{
					"a": {idxAB},
					"b": {idxAB, idxBC},
					"c": {idxBC},
				},
				CompositeIndexCols: map[string][]*db.TableIndexInfo{
					"a": {idxAB},
					"b": {idxAB, idxBC},
					"c": {idxBC},
				},
			},
		}),
	}

	issues := rule.checkJoinIndex(ctx, pt, 0)
	if len(issues) != 1 {
		t.Fatalf("expected 1 issue, got %d", len(issues))
	}
	if got := strings.ToLower(strings.Join(issues[0].Columns, ",")); got != "a,b,c" {
		t.Fatalf("issue columns = %q, want %q", got, "a,b,c")
	}
}

func TestJoinRuleCheckJoinIndex_MultiColumnJoinAcceptsCompositeIndexInDifferentOrder(t *testing.T) {
	rule := &JoinRule{}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")
	pt.Schema = parser.NewCIStr(testRelationDatabase())
	pt.TableAccess = &explain.ExplainTableAccess{
		AccessType:          "ALL",
		RowsExaminedPerScan: 1000,
	}
	pt.JoinFields = explain.NewVirtualFieldSet()

	addJoinField := func(joinID int, col string) {
		vf := explain.NewVirtualField(&parser.ColumnName{
			Table: parser.NewCIStr("logs"),
			Name:  parser.NewCIStr(col),
		}, explain.VFieldJoinOn)
		vf.JoinID = joinID
		pt.JoinFields.Add(vf)
	}
	addJoinField(1, "a")
	addJoinField(1, "b")

	idxBA := newTableIndexInfo("idx_b_a", "logs", "b", "a")
	ctx := &AnalyzeContext{
		Language:           "en",
		Schema:             testRelationDatabase(),
		OptimizationConfig: DefaultOptimizationConfig(),
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"logs": {
				Indexes: []*db.TableIndexInfo{idxBA},
				ColIndexes: map[string][]*db.TableIndexInfo{
					"a": {idxBA},
					"b": {idxBA},
				},
				CompositeIndexCols: map[string][]*db.TableIndexInfo{
					"a": {idxBA},
					"b": {idxBA},
				},
			},
		}),
	}

	issues := rule.checkJoinIndex(ctx, pt, 0)
	if len(issues) != 0 {
		t.Fatalf("expected 0 issues, got %d", len(issues))
	}
}

func newTableIndexInfo(name string, table string, cols ...string) *db.TableIndexInfo {
	indexCols := make([]*db.IndexColMeta, 0, len(cols))
	for _, col := range cols {
		indexCols = append(indexCols, &db.IndexColMeta{
			IndexName:   name,
			ColumnName:  col,
			ColumnNameL: strings.ToLower(col),
		})
	}
	return &db.TableIndexInfo{
		Meta: &db.TableIndexMeta{
			Table:   table,
			Name:    name,
			Columns: indexCols,
		},
	}
}
