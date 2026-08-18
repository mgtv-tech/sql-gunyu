package postgres

import (
	"context"
	"errors"
	"regexp"
	"testing"

	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	corerule "git.imgo.tv/ft/sql-gunyu/pkg/internal/core/rule"
	postgresexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgres/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgres/optimizer"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestNewAgentCreatesPhase1Skeleton(t *testing.T) {
	agent, err := NewAgent(
		context.Background(),
		"host=127.0.0.1 user=postgres dbname=test sslmode=disable",
		WithSchema("public"),
		WithDefaultLanguage("zh"),
	)
	if err != nil {
		t.Fatalf("NewAgent() error = %v", err)
	}
	if agent == nil {
		t.Fatalf("expected agent")
	}
	if agent.opts.schema != "public" {
		t.Fatalf("unexpected schema: %q", agent.opts.schema)
	}
	if got := agent.resolveLanguage(); got != "zh" {
		t.Fatalf("unexpected language: %q", got)
	}
	agent.Close()
}

func TestAgentAnalyzeASTRunsPhase4Parser(t *testing.T) {
	agent, err := NewAgent(context.Background(), "")
	if err != nil {
		t.Fatalf("NewAgent() error = %v", err)
	}

	report, err := agent.AnalyzeAST(context.Background(), "SELECT * FROM users LIMIT 10")
	if err != nil {
		t.Fatalf("AnalyzeAST() error = %v", err)
	}
	if report == nil || report.Engine != "postgresql" {
		t.Fatalf("unexpected AnalyzeAST report: %#v", report)
	}
	if !hasIssueType(report, "select_star") || !hasIssueType(report, "limit_no_order_by") {
		t.Fatalf("expected select_star and limit_no_order_by issues, got %#v", report.Issues)
	}
}

func TestAgentAnalyzeASTLocalizesRules(t *testing.T) {
	agent, err := NewAgent(context.Background(), "", WithDefaultLanguage("zh"))
	if err != nil {
		t.Fatalf("NewAgent() error = %v", err)
	}

	report, err := agent.AnalyzeAST(context.Background(), "SELECT * FROM users LIMIT 10")
	if err != nil {
		t.Fatalf("AnalyzeAST() error = %v", err)
	}
	issue := issueByType(report, "select_star")
	if issue == nil {
		t.Fatalf("expected select_star issue, got %#v", report.Issues)
	}
	if issue.Message != "SELECT * 可能读取超过实际需要的列。" {
		t.Fatalf("unexpected localized message: %q", issue.Message)
	}
}

func TestAgentExplainSQLRequiresConnection(t *testing.T) {
	agent, err := NewAgent(context.Background(), "")
	if err != nil {
		t.Fatalf("NewAgent() error = %v", err)
	}
	if _, err := agent.ExplainSQL(context.Background(), "SELECT 1"); !errors.Is(err, postgresexplain.ErrNilDB) {
		t.Fatalf("ExplainSQL() error = %v, want ErrNilDB", err)
	}
}

func TestAgentAuditRequiresConnectionForPlannerCost(t *testing.T) {
	agent, err := NewAgent(context.Background(), "")
	if err != nil {
		t.Fatalf("NewAgent() error = %v", err)
	}
	if _, err := agent.Audit(context.Background(), "SELECT 1"); !errors.Is(err, postgresexplain.ErrNilDB) {
		t.Fatalf("Audit() error = %v, want ErrNilDB", err)
	}
}

func TestAgentExplainSQLRunsPostgreSQLExplain(t *testing.T) {
	conn, mock, cleanup := newMockPostgresAgentDB(t)
	defer cleanup()

	agent := &Agent{db: conn}
	sqlText := "SELECT * FROM users WHERE city = 'shanghai';"
	explainSQL := "EXPLAIN (FORMAT JSON, COSTS TRUE, ANALYZE FALSE) SELECT * FROM users WHERE city = 'shanghai'"
	mock.ExpectQuery(regexp.QuoteMeta(explainSQL)).
		WillReturnRows(sqlmock.NewRows([]string{"QUERY PLAN"}).AddRow(`[
			{"Plan":{"Node Type":"Seq Scan","Relation Name":"users","Filter":"(city = 'shanghai'::text)","Plan Rows":42,"Plan Width":16}}
		]`))

	result, err := agent.ExplainSQL(context.Background(), sqlText)
	if err != nil {
		t.Fatalf("ExplainSQL() error = %v", err)
	}
	if result.Plan == nil || result.Plan.NodeType != "Seq Scan" {
		t.Fatalf("unexpected plan: %#v", result.Plan)
	}
	if result.NormalizedPlan == nil || result.NormalizedPlan.Relation != "users" {
		t.Fatalf("unexpected normalized plan: %#v", result.NormalizedPlan)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sql expectations: %v", err)
	}
}

func TestAgentAuditIncludesPostgreSQLPlannerCost(t *testing.T) {
	conn, mock, cleanup := newMockPostgresAgentDB(t)
	defer cleanup()

	agent := &Agent{
		db:        conn,
		optimizer: optimizer.NewOptimizerWithConfig(nil),
	}
	sqlText := "SELECT * FROM users WHERE city = 'shanghai';"
	explainSQL := "EXPLAIN (FORMAT JSON, COSTS TRUE, ANALYZE FALSE) SELECT * FROM users WHERE city = 'shanghai'"
	mock.ExpectQuery(regexp.QuoteMeta(explainSQL)).
		WillReturnRows(sqlmock.NewRows([]string{"QUERY PLAN"}).AddRow(`[
			{"Plan":{
				"Node Type":"Seq Scan",
				"Relation Name":"users",
				"Startup Cost":0.42,
				"Total Cost":12.34,
				"Plan Rows":42,
				"Plan Width":16,
				"Filter":"(city = 'shanghai'::text)"
			}}
		]`))
	expectAgentTableMeta(mock, "users", 1234.6, []string{"city"})

	report, err := agent.Audit(context.Background(), sqlText)
	if err != nil {
		t.Fatalf("Audit() error = %v", err)
	}
	if report == nil || report.Engine != "postgresql" {
		t.Fatalf("unexpected Audit report: %#v", report)
	}
	if report.CurrentCost == nil {
		t.Fatalf("expected CurrentCost")
	}
	if report.CurrentCost.Source != "postgresql_planner" ||
		report.CurrentCost.StartupCost != 0.42 ||
		report.CurrentCost.TotalCost != 12.34 ||
		report.CurrentCost.PlanRows != 42 ||
		report.CurrentCost.PlanWidth != 16 {
		t.Fatalf("unexpected CurrentCost: %#v", report.CurrentCost)
	}
	if !hasIssueType(report, "select_star") {
		t.Fatalf("expected static select_star issue, got %#v", report.Issues)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sql expectations: %v", err)
	}
}

func TestAgentAuditRunsPostgreSQLDynamicRules(t *testing.T) {
	conn, mock, cleanup := newMockPostgresAgentDB(t)
	defer cleanup()
	catalog, err := buildLocaleCatalog(defaultOptions())
	if err != nil {
		t.Fatalf("build locale catalog: %v", err)
	}

	agent := &Agent{
		opts:      defaultOptions(),
		db:        conn,
		optimizer: optimizer.NewOptimizerWithConfig(nil),
		catalog:   catalog,
	}
	sqlText := "SELECT * FROM users WHERE city = 'shanghai';"
	explainSQL := "EXPLAIN (FORMAT JSON, COSTS TRUE, ANALYZE FALSE) SELECT * FROM users WHERE city = 'shanghai'"
	mock.ExpectQuery(regexp.QuoteMeta(explainSQL)).
		WillReturnRows(sqlmock.NewRows([]string{"QUERY PLAN"}).AddRow(`[
			{"Plan":{
				"Node Type":"Seq Scan",
				"Relation Name":"users",
				"Startup Cost":0.00,
				"Total Cost":1000.00,
				"Plan Rows":25,
				"Plan Width":16,
				"Filter":"(city = 'shanghai'::text)"
			}}
		]`))
	expectAgentTableMeta(mock, "users", 50000.0, nil)

	report, err := agent.Audit(context.Background(), sqlText, WithRequestLanguage("zh"))
	if err != nil {
		t.Fatalf("Audit() error = %v", err)
	}
	issue := issueByType(report, "pg.seq_scan_large_table")
	if issue == nil {
		t.Fatalf("expected dynamic seq scan issue, got %#v", report.Issues)
	}
	if len(issue.Suggestions) == 0 || len(issue.Suggestions[0].Actions) == 0 {
		t.Fatalf("expected dynamic index suggestion, got %#v", issue.Suggestions)
	}
	if got := issue.Suggestions[0].Actions[0].Command; got != "CREATE INDEX idx_users_city ON public.users (city)" {
		t.Fatalf("unexpected dynamic suggestion command: %q", got)
	}
	if issue.Message != "PostgreSQL 计划对大表执行顺序扫描。" {
		t.Fatalf("unexpected localized dynamic message: %q", issue.Message)
	}
	if got := issue.Suggestions[0].Message; got != "为计划中的谓词或排序列创建 PostgreSQL B-tree 索引。" {
		t.Fatalf("unexpected localized suggestion message: %q", got)
	}
	if got := report.Meta["phase"]; got != "postgresql_dynamic_rules" {
		t.Fatalf("unexpected phase metadata: %v", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sql expectations: %v", err)
	}
}

func TestAgentAuditUsesRequestScopedRuleSelector(t *testing.T) {
	conn, mock, cleanup := newMockPostgresAgentDB(t)
	defer cleanup()

	agent := &Agent{
		opts:      defaultOptions(),
		db:        conn,
		optimizer: optimizer.NewOptimizerWithConfig(nil),
	}
	sqlText := "SELECT * FROM users WHERE city = 'shanghai';"
	explainSQL := "EXPLAIN (FORMAT JSON, COSTS TRUE, ANALYZE FALSE) SELECT * FROM users WHERE city = 'shanghai'"
	mock.ExpectQuery(regexp.QuoteMeta(explainSQL)).
		WillReturnRows(sqlmock.NewRows([]string{"QUERY PLAN"}).AddRow(`[
			{"Plan":{
				"Node Type":"Seq Scan",
				"Relation Name":"users",
				"Startup Cost":0.00,
				"Total Cost":1000.00,
				"Plan Rows":25,
				"Plan Width":16,
				"Filter":"(city = 'shanghai'::text)"
			}}
		]`))
	expectAgentTableMeta(mock, "users", 50000.0, nil)

	report, err := agent.Audit(context.Background(), sqlText, WithRuleSelector(corerule.Selector{
		Exclude: []string{"pg.seq_scan_large_table"},
	}))
	if err != nil {
		t.Fatalf("Audit() error = %v", err)
	}
	if hasIssueType(report, "pg.seq_scan_large_table") {
		t.Fatalf("expected request selector to suppress seq scan rule, got %#v", report.Issues)
	}
	if !hasIssueType(report, "select_star") {
		t.Fatalf("expected static rules to remain enabled, got %#v", report.Issues)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sql expectations: %v", err)
	}
}

func TestAgentAnalyzeASTUsesRequestScopedRuleSelector(t *testing.T) {
	agent, err := NewAgent(context.Background(), "")
	if err != nil {
		t.Fatalf("NewAgent() error = %v", err)
	}

	report, err := agent.AnalyzeAST(context.Background(), "SELECT * FROM users LIMIT 10", WithRuleSelector(corerule.Selector{
		Include: []string{"select_star"},
	}))
	if err != nil {
		t.Fatalf("AnalyzeAST() error = %v", err)
	}
	if !hasIssueType(report, "select_star") {
		t.Fatalf("expected select_star issue, got %#v", report.Issues)
	}
	if hasIssueType(report, "limit_no_order_by") {
		t.Fatalf("expected include selector to suppress limit_no_order_by, got %#v", report.Issues)
	}
}

func TestBuildLocaleCatalogPrefersExplicitCatalog(t *testing.T) {
	customCatalog := sqli18n.NewCatalog()

	catalog, err := buildLocaleCatalog(&agentOptions{
		localeCatalog:    customCatalog,
		translationFiles: []string{"ignored.zh.toml"},
	})
	if err != nil {
		t.Fatalf("build locale catalog with explicit catalog: %v", err)
	}
	if catalog != customCatalog {
		t.Fatalf("expected explicit catalog to be returned")
	}
}

func TestBuildLocaleCatalogLoadsPostgreSQLBuiltins(t *testing.T) {
	catalog, err := buildLocaleCatalog(nil)
	if err != nil {
		t.Fatalf("build default locale catalog: %v", err)
	}
	if catalog == sqli18n.DefaultCatalog() {
		t.Fatalf("expected agent-scoped catalog instead of shared default catalog")
	}

	msg := &i18n.Message{ID: "PostgreSQLSupportNotImplemented", Other: "PostgreSQL support is not implemented."}
	if got := catalog.Localize("zh", msg, nil); got != "PostgreSQL 支持尚未实现。" {
		t.Fatalf("unexpected postgresql translation: %q", got)
	}
	sqlRuleMsg := &i18n.Message{ID: "SQLFactsSelectStarMessage", Other: "SELECT * may read more columns than needed."}
	if got := catalog.Localize("zh", sqlRuleMsg, nil); got != "SELECT * 可能读取超过实际需要的列。" {
		t.Fatalf("unexpected postgresql rule translation: %q", got)
	}
}

func TestResolveLanguagePrefersRequestLanguage(t *testing.T) {
	agent := &Agent{opts: &agentOptions{language: "en"}}

	got := agent.resolveLanguage(WithRequestLanguage("zh"))
	if got != "zh" {
		t.Fatalf("expected request language zh, got %q", got)
	}
}

func TestWithLanguageAliasIsBackwardCompatible(t *testing.T) {
	opts := defaultOptions()
	WithLanguage("zh")(opts)

	agent := &Agent{opts: opts}
	if got := agent.resolveLanguage(); got != "zh" {
		t.Fatalf("expected default language zh via WithLanguage alias, got %q", got)
	}
}

func hasIssueType(report *optimizer.OptimizeResult, issueType string) bool {
	return issueByType(report, issueType) != nil
}

func issueByType(report *optimizer.OptimizeResult, issueType string) *optimizer.Issue {
	for _, issue := range report.Issues {
		if issue != nil && issue.Type == issueType {
			return issue
		}
	}
	return nil
}

func newMockPostgresAgentDB(t *testing.T) (*gorm.DB, sqlmock.Sqlmock, func()) {
	t.Helper()

	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New() error = %v", err)
	}
	conn, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{
		DisableAutomaticPing: true,
	})
	if err != nil {
		_ = sqlDB.Close()
		t.Fatalf("gorm.Open() error = %v", err)
	}
	return conn, mock, func() {
		_ = sqlDB.Close()
	}
}

func expectAgentTableMeta(mock sqlmock.Sqlmock, table string, rows float64, indexedColumns []string) {
	mock.ExpectQuery("FROM pg_class").
		WithArgs("public", table).
		WillReturnRows(sqlmock.NewRows([]string{
			"schema_name",
			"table_name",
			"table_kind",
			"estimated_rows",
			"pages",
		}).AddRow("public", table, "r", rows, 42))

	mock.ExpectQuery("WITH primary_key_columns").
		WithArgs("public", table).
		WillReturnRows(sqlmock.NewRows([]string{
			"schema_name",
			"table_name",
			"column_name",
			"ordinal_position",
			"data_type",
			"nullable",
			"primary_key",
			"unique_key",
			"column_default",
			"identity_column",
			"collation_name",
		}).
			AddRow("public", table, "id", 1, "bigint", false, true, false, "", false, "").
			AddRow("public", table, "city", 2, "text", true, false, false, "", false, ""))

	indexRows := sqlmock.NewRows([]string{
		"schema_name",
		"table_name",
		"index_name",
		"index_type",
		"is_unique",
		"is_primary",
		"ordinal_position",
		"column_name",
		"op_class",
		"predicate",
		"expression",
	})
	for _, col := range indexedColumns {
		indexRows.AddRow("public", table, "idx_"+table+"_"+col, "btree", false, false, 1, col, "", "", "")
	}
	mock.ExpectQuery("FROM pg_index").
		WithArgs("public", table).
		WillReturnRows(indexRows)

	mock.ExpectQuery("FROM pg_stat_all_tables").
		WithArgs("public", table).
		WillReturnRows(sqlmock.NewRows([]string{
			"last_analyze",
			"last_auto_analyze",
			"n_mod_since_analyze",
		}).AddRow(nil, nil, 0))

	mock.ExpectQuery("FROM pg_stats").
		WithArgs("public", table).
		WillReturnRows(sqlmock.NewRows([]string{
			"schema_name",
			"table_name",
			"column_name",
			"null_fraction",
			"avg_width",
			"n_distinct",
		}).
			AddRow("public", table, "id", 0.0, 8, -1.0).
			AddRow("public", table, "city", 0.1, 16, -0.5))
}
