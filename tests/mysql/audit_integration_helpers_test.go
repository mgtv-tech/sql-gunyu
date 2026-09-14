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

	"git.imgo.tv/ft/sql-gunyu/internal/mysqltestenv"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer"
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
	Name          string
	SQL           string
	BeforeSQL     []string
	AfterSQL      []string
	TouchedTables []string
	ExpectIssue   []*optimizer.Issue
	ForbidIssue   []string
}

type mysqlAuditIntegrationEnv struct {
	schema string
	sqlDB  *sql.DB
	agent  *mysql.Agent
}

func mustNewMySQLAuditIntegrationEnv(t *testing.T) *mysqlAuditIntegrationEnv {
	t.Helper()

	dsn := mustGetMySQLTestDSN(t)
	dsnCfg, err := gomysql.ParseDSN(dsn)
	require.NoError(t, err)
	sqlDB := mustOpenSQLDB(t, dsn)

	initCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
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
		schema: dsnCfg.DBName,
		sqlDB:  sqlDB,
		agent:  agent,
	}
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

	assertAuditCase(t, c, result)
	t.Logf("Result: %s", summarizeResult(result))
}

func assertAuditCase(t *testing.T, c auditCase, result *optimizer.OptimizeResult) {
	t.Helper()

	issueTypes := collectIssueTypes(result)

	for _, want := range c.ExpectIssue {
		require.Truef(t, hasExpectedIssue(result, want),
			"expected issue %+v, got %s", want, summarizeResult(result))
	}
	requireNonePresent(t, issueTypes, c.ForbidIssue, "issue type", result)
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
	return true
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
