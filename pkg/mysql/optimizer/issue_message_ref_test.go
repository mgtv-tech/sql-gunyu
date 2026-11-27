package optimizer

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
)

func TestAnalyzeStaticIssuesCarryPersistableMessageRefs(t *testing.T) {
	cases := []struct {
		sql       string
		issueType IssueType
		message   *goi18n.Message
	}{
		{
			sql:       "SELECT * FROM t LIMIT 10",
			issueType: IssueLimitNoOrderBy,
			message:   OptLimitNoOrderByMessage,
		},
		{
			sql:       "SELECT * FROM t LIMIT 10",
			issueType: IssueSelectStar,
			message:   OptSelectStarMessage,
		},
		{
			sql:       "UPDATE t SET a = 1",
			issueType: IssueUpdateDeleteNoWhere,
			message:   OptUpdateDeleteNoWhereMessage,
		},
		{
			sql:       "SELECT * FROM t LIMIT 60000, 10",
			issueType: IssueLimitOffsetExceed,
			message:   OptLimitOffsetExceedMessage,
		},
		{
			sql:       "WITH cte AS (SELECT id FROM t) SELECT * FROM cte",
			issueType: IssueCTESingleRefMaterialize,
			message:   OptCTESingleRefMaterializeMessage,
		},
	}

	for _, tc := range cases {
		t.Run(string(tc.issueType), func(t *testing.T) {
			result, err := NewOptimizer().AnalyzeStatic(tc.sql, "en")
			if err != nil {
				t.Fatalf("AnalyzeStatic(%q) error = %v", tc.sql, err)
			}
			issue := findIssueByType(result, tc.issueType)
			if issue == nil {
				t.Fatalf("AnalyzeStatic(%q) did not produce %s", tc.sql, tc.issueType)
			}
			assertIssueMessageRef(t, issue, tc.message)
			if issue.Detail != "" {
				assertIssueDetailRef(t, issue)
			}
		})
	}
}

func TestAnalyzeStaticPersistedMessageRefRerendersChinese(t *testing.T) {
	catalog := loadMySQLChineseCatalog(t)

	result, err := NewOptimizer().AnalyzeStatic("SELECT * FROM t LIMIT 10", "en")
	if err != nil {
		t.Fatalf("AnalyzeStatic() error = %v", err)
	}
	limitIssue := findIssueByType(result, IssueLimitNoOrderBy)
	if limitIssue == nil {
		t.Fatal("expected LIMIT_NO_ORDER_BY")
	}
	starIssue := findIssueByType(result, IssueSelectStar)
	if starIssue == nil {
		t.Fatal("expected SELECT_STAR")
	}
	assertIssueMessageRef(t, limitIssue, OptLimitNoOrderByMessage)
	assertIssueMessageRef(t, starIssue, OptSelectStarMessage)
	wantLimitID := limitIssue.MessageRef.ID
	wantStarID := starIssue.MessageRef.ID
	wantLimitTable := limitIssue.Table
	wantStarTable := starIssue.Table
	englishLimit := limitIssue.Message
	englishStar := starIssue.Message
	if englishLimit == "" || englishStar == "" {
		t.Fatalf("expected English messages, got limit=%q star=%q", englishLimit, englishStar)
	}

	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	persisted := &OptimizeResult{}
	if err := json.Unmarshal(encoded, persisted); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}

	RenderResult(persisted, catalog, "zh")
	gotLimit := findIssueByType(persisted, IssueLimitNoOrderBy)
	gotStar := findIssueByType(persisted, IssueSelectStar)
	if gotLimit == nil || gotStar == nil {
		t.Fatal("persisted result lost LIMIT_NO_ORDER_BY or SELECT_STAR")
	}
	if gotLimit.Type != IssueLimitNoOrderBy || gotStar.Type != IssueSelectStar {
		t.Fatalf("issue types changed after render: %s %s", gotLimit.Type, gotStar.Type)
	}
	if gotLimit.Table != wantLimitTable || gotStar.Table != wantStarTable {
		t.Fatalf("tables changed after render: limit=%q star=%q", gotLimit.Table, gotStar.Table)
	}
	if gotLimit.MessageRef == nil || gotLimit.MessageRef.ID != wantLimitID {
		t.Fatalf("LIMIT MessageRef changed: %#v", gotLimit.MessageRef)
	}
	if gotStar.MessageRef == nil || gotStar.MessageRef.ID != wantStarID {
		t.Fatalf("SELECT_STAR MessageRef changed: %#v", gotStar.MessageRef)
	}
	wantLimitZH := catalog.Localize("zh", OptLimitNoOrderByMessage, nil)
	wantStarZH := catalog.Localize("zh", OptSelectStarMessage, nil)
	if gotLimit.Message != wantLimitZH {
		t.Fatalf("LIMIT message = %q, want %q", gotLimit.Message, wantLimitZH)
	}
	if gotStar.Message != wantStarZH {
		t.Fatalf("SELECT_STAR message = %q, want %q", gotStar.Message, wantStarZH)
	}
	if gotLimit.Message == englishLimit || gotStar.Message == englishStar {
		t.Fatalf("messages were not translated: limit=%q star=%q", gotLimit.Message, gotStar.Message)
	}
}

func TestAnalyzeStaticPersistedUpdateIssueRerendersChinese(t *testing.T) {
	catalog := loadMySQLChineseCatalog(t)

	result, err := NewOptimizer().AnalyzeStatic("UPDATE t SET a = 1", "en")
	if err != nil {
		t.Fatalf("AnalyzeStatic() error = %v", err)
	}
	issue := findIssueByType(result, IssueUpdateDeleteNoWhere)
	if issue == nil {
		t.Fatal("expected UPDATE_DELETE_NO_WHERE")
	}
	assertIssueMessageRef(t, issue, OptUpdateDeleteNoWhereMessage)
	english := issue.Message
	wantType := issue.Type
	wantTable := issue.Table
	wantCols := append([]string(nil), issue.Columns...)

	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	persisted := &OptimizeResult{}
	if err := json.Unmarshal(encoded, persisted); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}

	RenderResult(persisted, catalog, "zh")
	got := findIssueByType(persisted, IssueUpdateDeleteNoWhere)
	if got == nil {
		t.Fatal("persisted result lost UPDATE_DELETE_NO_WHERE")
	}
	if got.Type != wantType || got.Table != wantTable {
		t.Fatalf("type/table changed: type=%s table=%q", got.Type, got.Table)
	}
	if strings.Join(got.Columns, ",") != strings.Join(wantCols, ",") {
		t.Fatalf("columns changed: %v", got.Columns)
	}
	wantZH := catalog.Localize("zh", OptUpdateDeleteNoWhereMessage, map[string]any{"StatementType": "UPDATE"})
	if got.Message != wantZH {
		t.Fatalf("message = %q, want %q", got.Message, wantZH)
	}
	if got.Message == english {
		t.Fatalf("message was not translated: %q", got.Message)
	}
}

func TestWhereCheckIndexValTypeIssueCarriesMessageRef(t *testing.T) {
	// Integer vs datetime columns is a proven column-to-column mismatch; literal
	// values lose FieldType after TiDB conversion so value-vs-column checks cannot
	// fire offline.
	sql := "SELECT * FROM users WHERE id = created_at"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL failed: %v", err)
	}

	rulePolicy := DefaultRulePolicy()
	rulePolicy.DisabledRules = map[string]bool{
		"where_audit.no_where":               true,
		"where_audit.like_fuzzy_match":       true,
		"where_audit.like_no_wildcard":       true,
		"where_audit.compare_null":           true,
		"where_audit.or_diff_table":          true,
		"where_audit.op_on_column":           true,
		"where_audit.index_invalid_not":      true,
		"where_audit.index_invalid_op":       true,
		"where_audit.check_has_index":        true,
		"where_audit.combine_index_leftmost": true,
	}
	columnMap := collections.NewMap[string, *db.TableColumnMeta]()
	columnMap.Set("id", &db.TableColumnMeta{Name: "id", NameL: "id", TableName: "users", DataType: db.ColDataTypeInt})
	columnMap.Set("created_at", &db.TableColumnMeta{Name: "created_at", NameL: "created_at", TableName: "users", DataType: db.ColDataTypeDatetime})
	meta := &db.TableMeta{
		Name:      "users",
		ColumnMap: columnMap,
		Indexes:   collections.NewMap[string, *db.TableIndexMeta](),
	}
	ctx := &AnalyzeContext{
		SQL:                sql,
		Stmt:               parser.ConvertTiDBStmtToCustom(tidbStmt),
		Language:           "en",
		RulePolicy:         rulePolicy,
		OptimizationConfig: DefaultOptimizationConfig(),
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"users": {Meta: meta},
		}),
	}
	vtable, err := explain.NewVirtualTableBuilder().
		WithColumnProvider(&mockWhereProvider{cols: []string{"id", "created_at"}}).
		WithDefaultDatabase("test").
		BuildVirtualTable(ctx.Stmt)
	if err != nil {
		t.Fatalf("build virtual table: %v", err)
	}
	ctx.VTable = vtable
	ctx.AllPhyTables = vtable.AllPhysicalTables()

	issues := (&WhereAuditRule{}).Analyze(ctx).Issues
	issue := findIssueInSlice(issues, IssueWhereCheckIndexValType)
	if issue == nil {
		t.Fatalf("expected %s, got %+v", IssueWhereCheckIndexValType, issues)
	}
	assertIssueMessageRef(t, issue, OptWhereCheckIndexValTypeMessage)
	assertIssueDetailRef(t, issue)
}

func TestJoinOnColCharsetMismatchIssueCarriesMessageRef(t *testing.T) {
	tableInfos := map[string]*db.TableInfo{
		"users":  newJoinStaticTableInfo("users", []joinStaticCol{{name: "id", dataType: "varchar", columnType: "varchar(32)", charset: "utf8mb4"}}, "id"),
		"orders": newJoinStaticTableInfo("orders", []joinStaticCol{{name: "user_id", dataType: "varchar", columnType: "varchar(32)", charset: "latin1"}}, "user_id"),
	}
	ctx, sel := newJoinStaticDBCheckContext(t, "SELECT * FROM users u JOIN orders o ON u.id = o.user_id", tableInfos)

	issues := (&JoinStaticRule{}).checkJoinOnAndUsing(ctx, sel)
	issue := findIssueInSlice(issues, IssueJoinOnColCharsetMismatch)
	if issue == nil {
		t.Fatalf("expected %s, got %+v", IssueJoinOnColCharsetMismatch, issues)
	}
	assertIssueMessageRef(t, issue, OptJoinOnColCharsetMismatchMessage)
	assertIssueDetailRef(t, issue)
}

func TestInsertAutoIncrementIssueCarriesMessageRef(t *testing.T) {
	sql := "INSERT INTO users (id, name) VALUES (1, 'alice')"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL failed: %v", err)
	}
	ctx := &AnalyzeContext{
		SQL:                sql,
		Stmt:               parser.ConvertTiDBStmtToCustom(tidbStmt),
		Language:           "en",
		OptimizationConfig: DefaultOptimizationConfig(),
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"users": {
				Meta: &db.TableMeta{Name: "users"},
				Columns: []*db.TableColumnInfo{{
					Meta: &db.TableColumnMeta{Name: "id", NameL: "id", AutoIncrement: true},
				}},
			},
		}),
	}

	issues := (&DMLRule{}).Analyze(ctx).Issues
	issue := findIssueInSlice(issues, IssueInsertAutoIncrement)
	if issue == nil {
		t.Fatalf("expected %s, got %+v", IssueInsertAutoIncrement, issues)
	}
	assertIssueMessageRef(t, issue, OptInsertAutoIncrementMessage)
	assertIssueDetailRef(t, issue)
}

func TestNewMessageRefDefaultRendersEnglishFallback(t *testing.T) {
	ref := NewMessageRef(OptLimitNoOrderByMessage, nil)
	if ref == nil || ref.Default == "" {
		t.Fatal("NewMessageRef must persist English default")
	}
	got := RenderMessage(sqli18n.NewCatalog(), "fr", ref)
	if got != OptLimitNoOrderByMessage.Other {
		t.Fatalf("RenderMessage() = %q, want English default %q", got, OptLimitNoOrderByMessage.Other)
	}
}

func findIssueByType(result *OptimizeResult, issueType IssueType) *Issue {
	if result == nil {
		return nil
	}
	return findIssueInSlice(result.Issues, issueType)
}

func findIssueInSlice(issues []*Issue, issueType IssueType) *Issue {
	for _, issue := range issues {
		if issue != nil && issue.Type == issueType {
			return issue
		}
	}
	return nil
}

func assertIssueMessageRef(t *testing.T, issue *Issue, msg *goi18n.Message) {
	t.Helper()
	if issue.MessageRef == nil {
		t.Fatalf("%s MessageRef is nil", issue.Type)
	}
	if issue.MessageRef.ID != msg.ID {
		t.Fatalf("%s MessageRef.ID = %q, want %q", issue.Type, issue.MessageRef.ID, msg.ID)
	}
	if strings.TrimSpace(issue.MessageRef.Default) == "" {
		t.Fatalf("%s MessageRef.Default is empty", issue.Type)
	}
}

func assertIssueDetailRef(t *testing.T, issue *Issue) {
	t.Helper()
	if issue.DetailRef == nil {
		t.Fatalf("%s Detail is set but DetailRef is nil", issue.Type)
	}
	if strings.TrimSpace(issue.DetailRef.ID) == "" {
		t.Fatalf("%s DetailRef.ID is empty", issue.Type)
	}
	if strings.TrimSpace(issue.DetailRef.Default) == "" {
		t.Fatalf("%s DetailRef.Default is empty", issue.Type)
	}
}

func loadMySQLChineseCatalog(t *testing.T) *sqli18n.Catalog {
	t.Helper()
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatalf("load Chinese catalog: %v", err)
	}
	return catalog
}
