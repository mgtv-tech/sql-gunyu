//go:build mysql_integration

package mysql_test

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	gomysql "github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"

	"github.com/mgtv-tech/sql-gunyu/internal/mysqltestenv"
	"github.com/mgtv-tech/sql-gunyu/internal/testdbversion"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
)

const (
	fixtureGuideFile = "tests/mysql/mysqltestinit/main.go"
)

var fixtureMinRows = map[string]int64{
	"users":  50000,
	"orders": 200000,
	"logs":   200000,
}

type auditCase struct {
	Name                            string
	SQL                             string
	MinMySQLVersion                 string
	BeforeSQL                       []string
	AfterSQL                        []string
	TouchedTables                   []string
	ExpectIssue                     []*optimizer.Issue
	ExpectStaticIssueOnOlderVersion []*optimizer.Issue
	ForbidIssue                     []string
}

type mysqlAuditIntegrationEnv struct {
	schema        string
	serverVersion testdbversion.Version
	sqlDB         *sql.DB
	agent         *mysql.Agent
}

func mustNewMySQLAuditIntegrationEnv(t *testing.T) *mysqlAuditIntegrationEnv {
	t.Helper()

	dsn := mustGetMySQLTestDSN(t)
	dsnCfg, err := gomysql.ParseDSN(dsn)
	require.NoError(t, err)
	sqlDB := mustOpenSQLDB(t, dsn)

	initCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var rawVersion string
	require.NoError(t, sqlDB.QueryRowContext(initCtx, "SELECT VERSION()").Scan(&rawVersion), "query MySQL server version")
	serverVersion, err := testdbversion.Parse(testdbversion.MySQL, rawVersion)
	require.NoErrorf(t, err, "parse MySQL server version %q", rawVersion)
	ensureFixtureReady(t, initCtx, sqlDB)

	cacheCfg := db.DefaultTableInfoCacheConfig()
	agent, err := mysql.NewAgent(
		context.Background(),
		dsn,
		mysql.WithDefaultLanguage("en"),
		mysql.WithTableInfoCacheConfig(cacheCfg),
	)
	require.NoError(t, err)

	return &mysqlAuditIntegrationEnv{
		schema:        dsnCfg.DBName,
		serverVersion: serverVersion,
		sqlDB:         sqlDB,
		agent:         agent,
	}
}

func mysqlServerAtLeast(v testdbversion.Version, minVersion string) (bool, error) {
	return testdbversion.Constraint{MinInclusive: minVersion}.Match(testdbversion.MySQL, v.Raw)
}

func assertUnsupportedMySQLOnlineSyntaxCase(t *testing.T, env *mysqlAuditIntegrationEnv, c auditCase, expectedStaticIssues []*optimizer.Issue) {
	t.Helper()

	ctx, caseCancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer caseCancel()

	t.Logf("SQL (server %s lacks online syntax support): %s", env.serverVersion.Canonical(), oneLineSQL(c.SQL))
	_, err := env.agent.Analyze(ctx, c.SQL)
	var analysisErr *analysis.AnalysisError
	require.ErrorAs(t, err, &analysisErr, "online analysis should return structured AnalysisError on unsupported server syntax")
	require.Equal(t, analysis.EngineMySQL, analysisErr.Engine)
	require.Equal(t, analysis.ErrExplain, analysisErr.Code)
	require.Equal(t, analysis.StageExplain, analysisErr.Stage)

	staticResult, staticErr := env.agent.AnalyzeStatic(ctx, c.SQL)
	require.NoErrorf(t, staticErr, "offline static analysis should still succeed on server %s", env.serverVersion.Canonical())
	observed := legacyAuditView(staticResult)
	assertAuditCase(t, auditCase{
		Name:        c.Name + " (static fallback)",
		SQL:         c.SQL,
		ExpectIssue: expectedStaticIssues,
	}, observed)
	for _, recommendation := range staticResult.Recommendations {
		require.Empty(t, recommendationSQL(recommendation), "static fallback must not emit executable index DDL")
	}
	t.Logf("Static fallback result: %s", summarizeResult(observed))
}

func (env *mysqlAuditIntegrationEnv) Close() {
	if env == nil {
		return
	}
	if env.agent != nil {
		env.agent.Close()
	}
	if env.sqlDB != nil {
		_ = env.sqlDB.Close()
	}
}

func invalidateTouchedTables(env *mysqlAuditIntegrationEnv, tables []string) {
	if env == nil || env.agent == nil {
		return
	}
	for _, table := range tables {
		env.agent.InvalidateTableInfoCache(env.schema, table)
	}
}

func runMySQLAuditCase(t *testing.T, env *mysqlAuditIntegrationEnv, c auditCase) {
	t.Helper()

	if strings.TrimSpace(c.MinMySQLVersion) != "" {
		supported, err := mysqlServerAtLeast(env.serverVersion, c.MinMySQLVersion)
		require.NoError(t, err)
		if !supported {
			if len(c.ExpectStaticIssueOnOlderVersion) > 0 {
				assertUnsupportedMySQLOnlineSyntaxCase(t, env, c, c.ExpectStaticIssueOnOlderVersion)
				return
			}
			t.Skipf("case %q requires MySQL >= %s; connected server is %s", c.Name, c.MinMySQLVersion, env.serverVersion.Canonical())
		}
	}

	ctx, caseCancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer caseCancel()

	if len(c.AfterSQL) > 0 {
		t.Cleanup(func() {
			invalidateTouchedTables(env, c.TouchedTables)
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cleanupCancel()
			if err := execSQLListBestEffort(cleanupCtx, env.sqlDB, c.AfterSQL); err != nil {
				t.Errorf("cleanup after_sql failed: %v", err)
			}
			invalidateTouchedTables(env, c.TouchedTables)
		})
	}
	if len(c.BeforeSQL) > 0 || len(c.AfterSQL) > 0 {
		require.NotEmpty(t, c.TouchedTables, "cases with schema changes must declare touched tables")
		invalidateTouchedTables(env, c.TouchedTables)
	}

	execSQLList(t, ctx, env.sqlDB, c.BeforeSQL)
	invalidateTouchedTables(env, c.TouchedTables)

	t.Logf("SQL: %s", oneLineSQL(c.SQL))
	result, err := env.agent.Analyze(ctx, c.SQL)
	require.NoErrorf(t, err, "analysis failed")

	// Public Analyze no longer returns the optimizer result. Project only the
	// fields this live suite asserts, including recommendation SQL linked to the
	// issue. Do not invent a suggestion the report did not carry.
	observed := legacyAuditView(result)
	assertAuditCase(t, c, observed)
	t.Logf("Result: %s", summarizeResult(observed))
}

// legacyAuditView adapts the public report to the historical audit assertions.
func legacyAuditView(result *analysis.AnalyzeResult) *optimizer.OptimizeResult {
	if result == nil {
		return nil
	}
	sqlByIssue := map[string][]string{}
	for _, recommendation := range result.Recommendations {
		statements := recommendationSQL(recommendation)
		if len(statements) == 0 {
			continue
		}
		for _, issueID := range recommendation.IssueIDs {
			sqlByIssue[issueID] = append(sqlByIssue[issueID], statements...)
		}
	}
	out := &optimizer.OptimizeResult{}
	for _, issue := range result.Issues {
		if issue == nil {
			continue
		}
		mapped := &optimizer.Issue{
			ID: issue.ID, Rule: issue.Rule, Type: optimizer.IssueType(firstAuditText(issue.Type, issue.Code)),
			Severity: issue.Severity, Clause: issue.Clause, Table: issue.Table,
			Message: firstAuditText(issue.Message, issue.Title.Text), Detail: issue.Description.Text,
		}
		actions := []*optimizer.SugAction{}
		for _, statement := range sqlByIssue[issue.ID] {
			actions = append(actions, &optimizer.SugAction{Type: optimizer.SugCreateIndex, SQL: statement})
		}
		if len(actions) == 0 {
			for _, suggestion := range issue.Suggestions {
				if suggestion != nil && suggestion.Type == analysis.SuggestionIndex {
					actions = append(actions, &optimizer.SugAction{Type: optimizer.SugCreateIndex})
				}
			}
		}
		if len(actions) > 0 {
			mapped.Suggestions = []*optimizer.Suggestion{{Actions: actions}}
		}
		out.Issues = append(out.Issues, mapped)
	}
	return out
}

func recommendationSQL(recommendation analysis.Recommendation) []string {
	var statements []string
	for _, action := range recommendation.Actions {
		if action.Kind != "INDEX" {
			continue
		}
		if sqlText := strings.TrimSpace(action.Execution.SQL); sqlText != "" {
			statements = append(statements, sqlText)
			continue
		}
		if action.Statement == nil {
			continue
		}
		for _, line := range strings.Split(action.Statement.Text, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(strings.ToUpper(line), "CREATE INDEX ") {
				statements = append(statements, line)
			}
		}
	}
	return statements
}

func firstAuditText(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func TestLegacyAuditViewPreservesAssertedFields(t *testing.T) {
	result := &analysis.AnalyzeResult{
		Issues: []*analysis.Issue{{
			ID: "issue-users", Code: "FULL_TABLE_SCAN", Type: "FULL_TABLE_SCAN",
			Severity: analysis.SeverityWarning, Table: "users",
			Suggestions: []*analysis.Suggestion{{Type: analysis.SuggestionIndex}},
		}, {
			ID: "issue-orders", Code: "WHERE_NO_WHERE", Table: "orders",
		}},
		Recommendations: []analysis.Recommendation{{
			IssueIDs: []string{"issue-users"},
			Actions: []analysis.RecommendedAction{{
				Kind: "INDEX", Execution: analysis.ActionExecution{Availability: "AVAILABLE", SQL: "CREATE INDEX idx_users_city ON users (city)"},
			}},
		}, {
			IssueIDs: []string{"other"},
			Actions: []analysis.RecommendedAction{{
				Kind: "INDEX", Statement: &analysis.Message{Text: "review:\nCREATE INDEX idx_other ON other (id)"},
			}},
		}},
	}
	observed := legacyAuditView(result)
	if !hasExpectedIssue(observed, &optimizer.Issue{
		Type: optimizer.IssueType("FULL_TABLE_SCAN"), Severity: analysis.SeverityWarning, Table: "users",
		Suggestions: []*optimizer.Suggestion{{Actions: []*optimizer.SugAction{{
			Type: optimizer.SugCreateIndex, SQL: "CREATE INDEX idx_users_city ON users (city)",
		}}}},
	}) {
		t.Fatalf("public issue and linked SQL were not preserved: %s", summarizeResult(observed))
	}
	if !hasExpectedIssue(observed, &optimizer.Issue{Type: optimizer.IssueType("WHERE_NO_WHERE"), Table: "orders"}) {
		t.Fatal("table identity was lost")
	}
	if hasExpectedIssue(observed, &optimizer.Issue{Suggestions: []*optimizer.Suggestion{{Actions: []*optimizer.SugAction{{
		SQL: "CREATE INDEX idx_other ON other (id)",
	}}}}}) {
		t.Fatal("unrelated recommendation SQL was attached")
	}
	if hasExpectedIssue(observed, &optimizer.Issue{Type: optimizer.IssueType("FULL_TABLE_SCAN"), Suggestions: []*optimizer.Suggestion{{Actions: []*optimizer.SugAction{{
		SQL: "CREATE INDEX missing ON users (id)",
	}}}}}) {
		t.Fatal("matcher ignored suggestion SQL")
	}
	if legacyAuditView(nil) != nil {
		t.Fatal("nil report produced an observation")
	}
}

func TestExpectedCreateIndexSQLFormatsQualifiedQuotedDDL(t *testing.T) {
	require.Equal(t,
		"CREATE INDEX `idx_users_city_name` ON `test_gunyu`.`users` (`city`, `name`)",
		expectedCreateIndexSQL("test_gunyu", "idx_users_city_name", "users", "city", "name"),
	)
	require.Equal(t,
		"CREATE INDEX `idx_we``ird_col` ON `db-a`.`we``ird` (`select`)",
		expectedCreateIndexSQL("db-a", "idx_we`ird_col", "we`ird", "select"),
	)
	require.Equal(t,
		"CREATE INDEX `idx_users_age` ON `users` (`age`)",
		expectedCreateIndexSQL("", "idx_users_age", "users", "age"),
	)

	summary := summarizeExpectedIssue(&optimizer.Issue{
		Type: optimizer.IssueFullTableScan,
		Suggestions: []*optimizer.Suggestion{{
			Actions: []*optimizer.SugAction{{
				Type: optimizer.SugCreateIndex,
				SQL:  expectedCreateIndexSQL("test_gunyu", "idx_users_city_name", "users", "city", "name"),
			}},
		}},
	})
	require.Contains(t, summary, "type=FULL_TABLE_SCAN")
	require.Contains(t, summary, "suggestion_actions=[CREATE_INDEX]")
	require.Contains(t, summary, "CREATE INDEX `idx_users_city_name` ON `test_gunyu`.`users` (`city`, `name`)")
}

func assertAuditCase(t *testing.T, c auditCase, result *optimizer.OptimizeResult) {
	t.Helper()

	issueTypes := collectIssueTypes(result)

	for _, want := range c.ExpectIssue {
		require.Truef(t, hasExpectedIssue(result, want),
			"expected issue [%s], got %s", summarizeExpectedIssue(want), summarizeResult(result))
	}
	requireNonePresent(t, issueTypes, c.ForbidIssue, "issue type", result)
}

func quoteMySQLIdent(ident string) string {
	return "`" + strings.ReplaceAll(ident, "`", "``") + "`"
}

func expectedCreateIndexSQL(schema, indexName, table string, columns ...string) string {
	quotedCols := make([]string, len(columns))
	for i, col := range columns {
		quotedCols[i] = quoteMySQLIdent(col)
	}
	target := quoteMySQLIdent(table)
	if strings.TrimSpace(schema) != "" {
		target = quoteMySQLIdent(schema) + "." + target
	}
	return fmt.Sprintf("CREATE INDEX %s ON %s (%s)", quoteMySQLIdent(indexName), target, strings.Join(quotedCols, ", "))
}

func summarizeExpectedIssue(want *optimizer.Issue) string {
	if want == nil {
		return "<nil>"
	}
	var parts []string
	if want.Type != "" {
		parts = append(parts, fmt.Sprintf("type=%s", want.Type))
	}
	if want.Severity != 0 {
		parts = append(parts, fmt.Sprintf("severity=%s", want.Severity))
	}
	if strings.TrimSpace(want.Table) != "" {
		parts = append(parts, fmt.Sprintf("table=%s", strings.TrimSpace(want.Table)))
	}
	var actionTypes, actionSQLs []string
	for _, suggestion := range want.Suggestions {
		if suggestion == nil {
			continue
		}
		for _, action := range suggestion.Actions {
			if action == nil {
				continue
			}
			if action.Type != "" {
				actionTypes = append(actionTypes, string(action.Type))
			}
			if strings.TrimSpace(action.SQL) != "" {
				actionSQLs = append(actionSQLs, strings.TrimSpace(action.SQL))
			}
		}
	}
	if len(actionTypes) > 0 {
		parts = append(parts, fmt.Sprintf("suggestion_actions=%v", actionTypes))
	}
	if len(actionSQLs) > 0 {
		parts = append(parts, fmt.Sprintf("action_sql=%v", actionSQLs))
	}
	if len(parts) == 0 {
		return fmt.Sprintf("%+v", want)
	}
	return strings.Join(parts, " ")
}

func ensureFixtureReady(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()

	tables := make([]string, 0, len(fixtureMinRows))
	for table := range fixtureMinRows {
		tables = append(tables, table)
	}
	sort.Strings(tables)

	for _, table := range tables {
		minRows := fixtureMinRows[table]
		count, err := tableCount(ctx, db, table)
		require.NoErrorf(t, err,
			"fixture check failed for table %s, initialize DB first with: go run ./tests/mysql/mysqltestinit (guide: %s)", table, fixtureGuideFile)
		require.GreaterOrEqualf(t, count, minRows,
			"fixture table %s has %d rows, require >= %d, initialize DB first with: go run ./tests/mysql/mysqltestinit",
			table, count, minRows)
	}
}

func tableCount(ctx context.Context, db *sql.DB, table string) (int64, error) {
	var count int64
	query := fmt.Sprintf("SELECT COUNT(*) FROM %s", table)
	err := db.QueryRowContext(ctx, query).Scan(&count)
	return count, err
}

func requireNonePresent(t *testing.T, got map[string]bool, forbidden []string, field string, result *optimizer.OptimizeResult) {
	t.Helper()
	for _, ban := range forbidden {
		if got[normalizeToken(ban)] {
			require.Failf(t, "unexpected "+field,
				"found forbidden %q, got %s", ban, summarizeResult(result))
		}
	}
}

func hasExpectedIssue(result *optimizer.OptimizeResult, want *optimizer.Issue) bool {
	if want == nil || result == nil {
		return false
	}
	for _, got := range result.Issues {
		if issueMatchesExpected(want, got) {
			return true
		}
	}
	return false
}

func issueMatchesExpected(want, got *optimizer.Issue) bool {
	if want == nil || got == nil {
		return false
	}
	if strings.TrimSpace(want.ID) != "" && want.ID != got.ID {
		return false
	}
	if strings.TrimSpace(want.Rule) != "" && want.Rule != got.Rule {
		return false
	}
	if want.Source != "" && normalizeToken(string(want.Source)) != normalizeToken(string(got.Source)) {
		return false
	}
	if want.Category != "" && normalizeToken(string(want.Category)) != normalizeToken(string(got.Category)) {
		return false
	}
	if want.Type != "" && normalizeToken(string(want.Type)) != normalizeToken(string(got.Type)) {
		return false
	}
	if want.Severity != 0 && want.Severity != got.Severity {
		return false
	}
	if strings.TrimSpace(want.Clause) != "" && normalizeToken(want.Clause) != normalizeToken(got.Clause) {
		return false
	}
	if strings.TrimSpace(want.Table) != "" && strings.EqualFold(strings.TrimSpace(want.Table), strings.TrimSpace(got.Table)) == false {
		return false
	}
	if strings.TrimSpace(want.TableAlias) != "" && strings.EqualFold(strings.TrimSpace(want.TableAlias), strings.TrimSpace(got.TableAlias)) == false {
		return false
	}
	if len(want.Columns) > 0 && !equalNormalizedTokens(want.Columns, got.Columns) {
		return false
	}
	if want.QueryBlockID != 0 && want.QueryBlockID != got.QueryBlockID {
		return false
	}
	if strings.TrimSpace(want.PlanPath) != "" && strings.TrimSpace(want.PlanPath) != strings.TrimSpace(got.PlanPath) {
		return false
	}
	if want.ExplainLine != 0 && want.ExplainLine != got.ExplainLine {
		return false
	}
	if strings.TrimSpace(want.ExprSQL) != "" && strings.TrimSpace(want.ExprSQL) != strings.TrimSpace(got.ExprSQL) {
		return false
	}
	if want.StartOffset != 0 && want.StartOffset != got.StartOffset {
		return false
	}
	if want.EndOffset != 0 && want.EndOffset != got.EndOffset {
		return false
	}
	if want.StartLine != 0 && want.StartLine != got.StartLine {
		return false
	}
	if want.StartColumn != 0 && want.StartColumn != got.StartColumn {
		return false
	}
	if want.EndLine != 0 && want.EndLine != got.EndLine {
		return false
	}
	if want.EndColumn != 0 && want.EndColumn != got.EndColumn {
		return false
	}
	if strings.TrimSpace(want.LocationKey) != "" && strings.TrimSpace(want.LocationKey) != strings.TrimSpace(got.LocationKey) {
		return false
	}
	if strings.TrimSpace(want.Message) != "" && strings.TrimSpace(want.Message) != strings.TrimSpace(got.Message) {
		return false
	}
	if strings.TrimSpace(want.Detail) != "" && strings.TrimSpace(want.Detail) != strings.TrimSpace(got.Detail) {
		return false
	}
	if strings.TrimSpace(want.AccessType) != "" && normalizeToken(want.AccessType) != normalizeToken(got.AccessType) {
		return false
	}
	if strings.TrimSpace(want.CurrentKey) != "" && strings.TrimSpace(want.CurrentKey) != strings.TrimSpace(got.CurrentKey) {
		return false
	}
	if strings.TrimSpace(want.PossibleKeys) != "" && strings.TrimSpace(want.PossibleKeys) != strings.TrimSpace(got.PossibleKeys) {
		return false
	}
	if want.Rows != 0 && want.Rows != got.Rows {
		return false
	}
	if want.Filtered != 0 && want.Filtered != got.Filtered {
		return false
	}
	if strings.TrimSpace(want.Extra) != "" && normalizeToken(want.Extra) != normalizeToken(got.Extra) {
		return false
	}
	return suggestionsMatch(want.Suggestions, got.Suggestions)
}

func suggestionsMatch(want, got []*optimizer.Suggestion) bool {
	for _, expected := range want {
		if expected == nil {
			continue
		}
		for _, action := range expected.Actions {
			if action == nil {
				continue
			}
			if !actionFound(action, got) {
				return false
			}
		}
	}
	return true
}

func actionFound(want *optimizer.SugAction, suggestions []*optimizer.Suggestion) bool {
	for _, suggestion := range suggestions {
		if suggestion == nil {
			continue
		}
		for _, got := range suggestion.Actions {
			if got == nil {
				continue
			}
			if want.Type != "" && want.Type != got.Type {
				continue
			}
			if strings.TrimSpace(want.SQL) != "" && strings.TrimSpace(want.SQL) != strings.TrimSpace(got.SQL) {
				continue
			}
			return true
		}
	}
	return false
}

func equalNormalizedTokens(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	left := make([]string, len(a))
	right := make([]string, len(b))
	for i := range a {
		left[i] = normalizeToken(a[i])
	}
	for i := range b {
		right[i] = normalizeToken(b[i])
	}
	sort.Strings(left)
	sort.Strings(right)
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func collectIssueTypes(result *optimizer.OptimizeResult) map[string]bool {
	set := make(map[string]bool)
	if result == nil {
		return set
	}
	for _, issue := range result.Issues {
		if issue == nil {
			continue
		}
		set[normalizeToken(string(issue.Type))] = true
	}
	return set
}

func collectSuggestionActionTypes(result *optimizer.OptimizeResult) map[string]bool {
	set := make(map[string]bool)
	if result == nil {
		return set
	}
	for _, issue := range result.Issues {
		if issue == nil {
			continue
		}
		for _, suggestion := range issue.Suggestions {
			for _, action := range suggestion.Actions {
				set[normalizeToken(string(action.Type))] = true
			}
		}
	}
	return set
}

func collectSuggestionActionSQL(result *optimizer.OptimizeResult) []string {
	var sqlList []string
	if result == nil {
		return sqlList
	}
	for _, issue := range result.Issues {
		if issue == nil {
			continue
		}
		for _, suggestion := range issue.Suggestions {
			for _, action := range suggestion.Actions {
				sqlList = append(sqlList, strings.TrimSpace(action.SQL))
			}
		}
	}
	return sqlList
}

func summarizeResult(result *optimizer.OptimizeResult) string {
	issueTypes := make([]string, 0)
	for k := range collectIssueTypes(result) {
		issueTypes = append(issueTypes, k)
	}
	sort.Strings(issueTypes)

	actionTypes := make([]string, 0)
	for k := range collectSuggestionActionTypes(result) {
		actionTypes = append(actionTypes, k)
	}
	sort.Strings(actionTypes)

	actions := collectSuggestionActionSQL(result)
	return fmt.Sprintf("issues=%v suggestion_actions=%v action_sql=%v", issueTypes, actionTypes, actions)
}

func normalizeToken(v string) string {
	return strings.ToUpper(strings.TrimSpace(v))
}

func oneLineSQL(sqlText string) string {
	return strings.Join(strings.Fields(sqlText), " ")
}

func execSQLList(t *testing.T, ctx context.Context, db *sql.DB, sqlList []string) {
	t.Helper()
	require.NoError(t, execSQLListBestEffort(ctx, db, sqlList))
}

func execSQLListBestEffort(ctx context.Context, db *sql.DB, sqlList []string) error {
	for i, sqlText := range sqlList {
		stmt := strings.TrimSpace(sqlText)
		if stmt == "" {
			continue
		}
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("exec sql list failed at index %d: %s, err=%w", i, oneLineSQL(stmt), err)
		}
	}
	return nil
}

func mustGetMySQLTestDSN(t *testing.T) string {
	t.Helper()

	if testing.Short() {
		t.Skip("skip MySQL integration test in short mode")
	}
	dsn, source := mysqltestenv.IntegrationDSN()
	if dsn == "" {
		t.Skipf("set %s to run MySQL integration tests", mysqltestenv.IntegrationDSNEnv)
	}

	_, err := mysqltestenv.ValidateMutationTarget(dsn, mysqltestenv.AllowRemoteDDL())
	require.NoError(t, err, "unsafe mysql mutation target in %s", source)

	return dsn
}

func mustOpenSQLDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()

	db, err := sql.Open("mysql", dsn)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	require.NoError(t, db.PingContext(ctx))

	return db
}
