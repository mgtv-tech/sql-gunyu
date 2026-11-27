package postgresql

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestAnalyzeDDLOfflineLanguageConfigAndNoActions(t *testing.T) {
	ctx := context.Background()
	agent, err := NewAnalysisAgent(ctx, "", WithLanguage("zh-CN"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.connected = panicConnectedServices{}

	english, err := agent.AnalyzeDDL(ctx, `DROP TABLE accounts`, analysis.WithLanguage("en"))
	if err != nil {
		t.Fatal(err)
	}
	if english.Summary.Status != analysis.AnalysisStatusComplete || english.Context.Engine != analysis.EnginePostgreSQL || english.Assessment.NativePlan != nil || len(english.Assessment.Evaluations) != 0 {
		t.Fatalf("result=%#v", english)
	}
	issue := findAnalyzeDDLIssue(english.Issues, "PG.DROP_TABLE")
	if issue == nil || issue.Source != analysis.IssueSourceAST || issue.Severity != analysis.SeverityCritical || issue.Type != "DROP_TABLE" || issue.Table != "accounts" || issue.Location == nil || issue.Description.Text == "" {
		t.Fatalf("issue=%#v", issue)
	}
	for _, suggestion := range issue.Suggestions {
		if suggestion != nil && suggestion.Action != nil {
			t.Fatalf("suggestions=%#v", issue.Suggestions)
		}
	}

	chinese, err := agent.AnalyzeDDL(ctx, `DROP TABLE accounts`)
	if err != nil {
		t.Fatal(err)
	}
	zhIssue := findAnalyzeDDLIssue(chinese.Issues, "PG.DROP_TABLE")
	if zhIssue == nil || zhIssue.Description.Text == "" || zhIssue.Description.Text == issue.Description.Text {
		t.Fatalf("request/default language English=%q Chinese=%q", issue.Description.Text, zhIssue.Description.Text)
	}

	database, err := agent.AnalyzeDDL(ctx, `DROP DATABASE appdb`, analysis.WithLanguage("en"))
	if err != nil {
		t.Fatal(err)
	}
	dropDB := findAnalyzeDDLIssue(database.Issues, "PG.DROP_DATABASE")
	if dropDB == nil || dropDB.Source != analysis.IssueSourceAST || dropDB.Table != "appdb" || dropDB.Schema != "" {
		t.Fatalf("DROP DATABASE issue=%#v", dropDB)
	}

	warning, err := agent.AnalyzeDDL(ctx, `CREATE TABLE audit_events (id int)`, analysis.WithLanguage("en"))
	if err != nil {
		t.Fatal(err)
	}
	withoutPrimaryKey := findAnalyzeDDLIssue(warning.Issues, "PG.TABLE_WITHOUT_PRIMARY_KEY")
	if withoutPrimaryKey == nil || withoutPrimaryKey.Severity != analysis.SeverityWarning {
		t.Fatalf("TABLE_WITHOUT_PRIMARY_KEY issue=%#v", withoutPrimaryKey)
	}
}

func TestAnalyzeDDLRejectsQuerySQLAndMultipleStatements(t *testing.T) {
	ctx := context.Background()
	agent, err := NewAnalysisAgent(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	_, err = agent.AnalyzeDDL(ctx, `SELECT 1`)
	var unsupported *parser.UnsupportedStatementError
	if !errors.As(err, &unsupported) {
		t.Fatalf("SELECT through AnalyzeDDL err=%v", err)
	}
	_, err = agent.AnalyzeDDL(ctx, `DROP TABLE a; DROP TABLE b`)
	var multiple *parser.MultipleStatementsError
	if !errors.As(err, &multiple) {
		t.Fatalf("batch err=%v", err)
	}
}

func TestAnalyzeDDLCoversRemainingCriticalRules(t *testing.T) {
	ctx := context.Background()
	agent, err := NewAnalysisAgent(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.connected = panicConnectedServices{}
	for _, tc := range []struct {
		sql, rule string
	}{
		{`TRUNCATE accounts`, "PG.TRUNCATE_STATEMENT"},
		{`ALTER TABLE accounts DROP COLUMN email`, "PG.DROP_COLUMN"},
		{`ALTER TABLE accounts ALTER COLUMN amount TYPE numeric`, "PG.ALTER_COLUMN_TYPE"},
		{`ALTER TABLE accounts DROP CONSTRAINT accounts_pkey`, "PG.DROP_CONSTRAINT"},
		{`ALTER TABLE accounts ALTER COLUMN email DROP NOT NULL`, "PG.DROP_CONSTRAINT"},
	} {
		t.Run(tc.rule+" "+tc.sql, func(t *testing.T) {
			result, err := agent.AnalyzeDDL(ctx, tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			issue := findAnalyzeDDLIssue(result.Issues, tc.rule)
			if issue == nil || issue.Severity != analysis.SeverityCritical || issue.Location == nil || strings.TrimSpace(issue.Description.Text) == "" {
				t.Fatalf("issues=%#v", result.Issues)
			}
			for _, suggestion := range issue.Suggestions {
				if suggestion != nil && suggestion.Action != nil {
					t.Fatalf("action=%#v", suggestion)
				}
			}
		})
	}
}

func findAnalyzeDDLIssue(issues []*analysis.Issue, rule string) *analysis.Issue {
	for _, issue := range issues {
		if issue != nil && issue.Rule == rule {
			return issue
		}
	}
	return nil
}

func TestAnalyzeDDLContextCanceled(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = agent.AnalyzeDDL(ctx, `DROP TABLE accounts`)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
}

func TestAnalyzeDDLMixedAlterIsPartial(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.connected = panicConnectedServices{}
	result, err := agent.AnalyzeDDL(context.Background(), `ALTER TABLE accounts DROP COLUMN email, ALTER COLUMN email SET STORAGE PLAIN`)
	if err != nil {
		t.Fatal(err)
	}
	if result.Summary.Status != analysis.AnalysisStatusPartial {
		t.Fatalf("status=%s issues=%#v unsupported=%#v", result.Summary.Status, result.Issues, result.Assessment.Limitations)
	}
	if findAnalyzeDDLIssue(result.Issues, "PG.DROP_COLUMN") == nil {
		t.Fatalf("critical command missing: %#v", result.Issues)
	}
	if len(result.Assessment.Limitations) == 0 {
		t.Fatalf("mixed unknown ALTER must record unsupported nodes: %#v", result)
	}
	if result.Assessment.NativePlan != nil {
		t.Fatalf("AnalyzeDDL must not EXPLAIN: %#v", result.Assessment.NativePlan)
	}
}

func TestAnalyzeDDLDropDatabaseSkipsCatalogOnConnectedStore(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.store = &pgdb.Store{}
	result, err := agent.AnalyzeDDL(context.Background(), `DROP DATABASE appdb`)
	if err != nil {
		t.Fatalf("DROP DATABASE must not collect catalog: %v", err)
	}
	if findAnalyzeDDLIssue(result.Issues, "PG.DROP_DATABASE") == nil || result.Assessment.NativePlan != nil {
		t.Fatalf("result=%#v", result)
	}
	dropped, err := agent.AnalyzeDDL(context.Background(), `DROP TABLE accounts`)
	if err != nil {
		t.Fatalf("nil-database collector failure must stay non-fatal: %v", err)
	}
	if dropped.Summary.Status != analysis.AnalysisStatusPartial {
		t.Fatalf("status=%s", dropped.Summary.Status)
	}
	issue := findAnalyzeDDLIssue(dropped.Issues, "PG.DROP_TABLE")
	if issue == nil || issue.Source != analysis.IssueSourceAST {
		t.Fatalf("PARTIAL AST missing: %#v", dropped)
	}
	if len(dropped.Assessment.Limitations) == 0 || dropped.Assessment.Limitations[0].Code != string(analysis.DiagnosticMetadataUnavailable) || dropped.Assessment.Limitations[0].Message.Ref.Args["stage"] != string(analysis.StageMetadata) || dropped.Assessment.Limitations[0].Message.Ref.Args["feature"] != "ddl_catalog" {
		t.Fatalf("metadata warning=%#v", dropped.Assessment.Limitations)
	}
}

func TestAnalyzeDDLCatalogFailureKeepsASTPartial(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.collectDDLCatalog = func(ctx context.Context, requests []pgdb.DDLRelationRequest, targetTypes []string) (*pgdb.DDLCatalog, error) {
		return nil, errors.New("catalog unavailable")
	}
	result, err := agent.AnalyzeDDL(context.Background(), `DROP TABLE accounts`)
	if err != nil {
		t.Fatalf("catalog failure must not drop the AST result: %v", err)
	}
	if result.Summary.Status != analysis.AnalysisStatusPartial {
		t.Fatalf("status=%s", result.Summary.Status)
	}
	issue := findAnalyzeDDLIssue(result.Issues, "PG.DROP_TABLE")
	if issue == nil || issue.Source != analysis.IssueSourceAST {
		t.Fatalf("AST issue missing: %#v", result.Issues)
	}
	if len(result.Assessment.Limitations) == 0 || result.Assessment.Limitations[0].Code != string(analysis.DiagnosticMetadataUnavailable) || result.Assessment.Limitations[0].Message.Ref.Args["stage"] != string(analysis.StageMetadata) || result.Assessment.Limitations[0].Message.Ref.Args["feature"] != "ddl_catalog" {
		t.Fatalf("metadata warning=%#v", result.Assessment.Limitations)
	}
	raw, err := json.Marshal(result.Assessment.Limitations[0])
	if err != nil {
		t.Fatal(err)
	}
	encoded := string(raw)
	for _, fragment := range []string{`"code":"METADATA_UNAVAILABLE"`, `"stage":"METADATA"`, `"feature":"ddl_catalog"`} {
		if !strings.Contains(encoded, fragment) {
			t.Fatalf("warning JSON missing %s: %s", fragment, encoded)
		}
	}
}

func TestAnalyzeDDLConnectedCollectorSuccess(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	var gotRequests []pgdb.DDLRelationRequest
	agent.collectDDLCatalog = func(ctx context.Context, requests []pgdb.DDLRelationRequest, targetTypes []string) (*pgdb.DDLCatalog, error) {
		gotRequests = append([]pgdb.DDLRelationRequest(nil), requests...)
		return &pgdb.DDLCatalog{Relations: map[int]*pgdb.DDLRelation{
			0: {RequestOrdinal: 0, OID: 10, Schema: "public", Name: "accounts", Kind: "r", Tuples: 1000, DependentObjects: 2, Dependencies: []string{"view reports"}},
		}}, nil
	}
	result, err := agent.AnalyzeDDL(context.Background(), `DROP TABLE public.accounts`)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotRequests) != 1 || gotRequests[0].Schema != "public" || gotRequests[0].Name != "accounts" {
		t.Fatalf("collector requests=%#v", gotRequests)
	}
	issue := findAnalyzeDDLIssue(result.Issues, "PG.DROP_TABLE")
	if issue == nil || issue.Source != analysis.IssueSourceCombined || result.Assessment.NativePlan != nil {
		t.Fatalf("connected success=%#v", result)
	}
}

func TestAnalyzeDDLUsesAgentDiagnosticPolicy(t *testing.T) {
	policy := analysis.DefaultDiagnosticPolicy()
	policy.Thresholds.LargeTableRows = 20
	agent, err := NewAnalysisAgent(context.Background(), "", WithAgentConfig(testAgentConfigWithDiagnosticPolicy(policy)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.collectDDLCatalog = func(context.Context, []pgdb.DDLRelationRequest, []string) (*pgdb.DDLCatalog, error) {
		return &pgdb.DDLCatalog{Relations: map[int]*pgdb.DDLRelation{
			0: {RequestOrdinal: 0, OID: 10, Schema: "public", Name: "accounts", Kind: "r", Tuples: 20},
		}}, nil
	}

	result, err := agent.AnalyzeDDL(context.Background(), `CLUSTER public.accounts`)
	if err != nil {
		t.Fatal(err)
	}
	if findAnalyzeDDLIssue(result.Issues, "PG.DDL_ON_LARGE_RELATION") == nil {
		t.Fatalf("configured large boundary was not applied to DDL: %#v", result.Issues)
	}
}

func TestAnalyzeDDLDropDatabaseDoesNotCallCollector(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	called := false
	agent.collectDDLCatalog = func(ctx context.Context, requests []pgdb.DDLRelationRequest, targetTypes []string) (*pgdb.DDLCatalog, error) {
		called = true
		return nil, errors.New("must not collect")
	}
	result, err := agent.AnalyzeDDL(context.Background(), `DROP DATABASE appdb`)
	if err != nil || called {
		t.Fatalf("DROP DATABASE collector called=%v err=%v", called, err)
	}
	if findAnalyzeDDLIssue(result.Issues, "PG.DROP_DATABASE") == nil {
		t.Fatalf("issues=%#v", result.Issues)
	}
}
