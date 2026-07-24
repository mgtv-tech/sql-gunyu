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
		Language: "en",
		Config:   DefaultOptimizeConfig(),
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
	wantSQL := "CREATE INDEX idx_logs_log_text_created_at ON logs (log_text, created_at)"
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
	ctx := &AdvisorContext{
		AnalyzeContext: &AnalyzeContext{
			Language: "en",
			Config:   DefaultOptimizeConfig(),
		},
	}
	candidate := &candidateIndex{
		columnNames: []string{"log_text", "LOG_TEXT", "created_at", "created_at"},
		joinCols:    "log_text,log_text,created_at,created_at",
	}

	sug := buildIndexSuggestion(ctx, "logs", candidate, nil, &db.TableInfo{})
	if sug == nil {
		t.Fatal("expected suggestion not nil")
	}
	if len(sug.Actions) != 1 {
		t.Fatalf("expected 1 action, got %d", len(sug.Actions))
	}

	gotSQL := sug.Actions[0].SQL
	wantSQL := "CREATE INDEX idx_logs_log_text_created_at ON logs (log_text, created_at)"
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

func TestJoinRuleCheckJoinIndex_DedupIssueColumns(t *testing.T) {
	rule := &JoinRule{}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")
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
		Language: "en",
		Config:   DefaultOptimizeConfig(),
		TableInfos: map[string]*db.TableInfo{
			"logs": {
				ColIndexes: map[string][]*db.TableIndexInfo{},
			},
		},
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
		Language: "en",
		Config:   DefaultOptimizeConfig(),
		TableInfos: map[string]*db.TableInfo{
			"logs": {
				ColIndexes: map[string][]*db.TableIndexInfo{},
			},
		},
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
		Language: "en",
		Config:   DefaultOptimizeConfig(),
		TableInfos: map[string]*db.TableInfo{
			"logs": {
				ColIndexes: map[string][]*db.TableIndexInfo{},
			},
		},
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
		Language: "en",
		Config:   DefaultOptimizeConfig(),
		TableInfos: map[string]*db.TableInfo{
			"logs": {
				Indexes: []*db.TableIndexInfo{idxA},
				ColIndexes: map[string][]*db.TableIndexInfo{
					"a": {idxA},
				},
				CompositeIndexCols: map[string][]*db.TableIndexInfo{},
			},
		},
	}

	issues := rule.checkJoinIndex(ctx, pt, 0)
	if len(issues) != 1 {
		t.Fatalf("expected 1 issue, got %d", len(issues))
	}
	if got := strings.ToLower(strings.Join(issues[0].Columns, ",")); got != "a,b" {
		t.Fatalf("issue columns = %q, want %q", got, "a,b")
	}
}

func TestJoinRuleCheckJoinIndex_MultiColumnJoinCanCombinePrefixCoverageAcrossIndexes(t *testing.T) {
	rule := &JoinRule{}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")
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
		Language: "en",
		Config:   DefaultOptimizeConfig(),
		TableInfos: map[string]*db.TableInfo{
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
		},
	}

	issues := rule.checkJoinIndex(ctx, pt, 0)
	if len(issues) != 0 {
		t.Fatalf("expected 0 issues, got %d", len(issues))
	}
}

func TestJoinRuleCheckJoinIndex_MultiColumnJoinAcceptsCompositeIndexInDifferentOrder(t *testing.T) {
	rule := &JoinRule{}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")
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
		Language: "en",
		Config:   DefaultOptimizeConfig(),
		TableInfos: map[string]*db.TableInfo{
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
		},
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
