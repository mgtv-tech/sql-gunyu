package optimizer

import (
	"reflect"
	"testing"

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

	sug := buildIndexSuggestion(ctx, "logs", candidate, nil, nil, &db.TableInfo{})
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
