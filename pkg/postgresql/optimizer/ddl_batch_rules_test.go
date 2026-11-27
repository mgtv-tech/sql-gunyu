package optimizer

import (
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestCriticalBatchRulesPositiveNegativeAndLanguage(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, sql, rule string
		want            bool
		wantWarning     bool
		ddl             *pgdb.DDLCatalog
	}{
		{name: "concurrent in txn", sql: "BEGIN;\nCREATE INDEX CONCURRENTLY idx ON accounts (id);\nCOMMIT;", rule: "PG.CONCURRENT_INDEX_IN_TRANSACTION", want: true},
		{name: "concurrent after commit", sql: "BEGIN;\nCOMMIT;\nCREATE INDEX CONCURRENTLY idx ON accounts (id);", rule: "PG.CONCURRENT_INDEX_IN_TRANSACTION", want: false},
		{name: "drop index concurrently in txn", sql: "BEGIN;\nDROP INDEX CONCURRENTLY accounts_email_idx;\nCOMMIT;", rule: "PG.CONCURRENT_INDEX_IN_TRANSACTION", want: true},
		{name: "open txn", sql: "BEGIN;\nCREATE TABLE t (id int);", rule: "PG.TRANSACTION_LEFT_OPEN", want: true},
		{name: "closed txn", sql: "BEGIN;\nCREATE TABLE t (id int);\nCOMMIT;", rule: "PG.TRANSACTION_LEFT_OPEN", want: false},
		{name: "enum used before commit", sql: "BEGIN;\nALTER TYPE mood ADD VALUE 'sad';\nSELECT 'sad'::mood;\nCOMMIT;", rule: "PG.ENUM_VALUE_USED_BEFORE_COMMIT", want: true},
		{name: "enum used after commit", sql: "BEGIN;\nALTER TYPE mood ADD VALUE 'sad';\nCOMMIT;\nSELECT 'sad'::mood;", rule: "PG.ENUM_VALUE_USED_BEFORE_COMMIT", want: false},
		{name: "rls without policy", sql: `ALTER TABLE accounts ENABLE ROW LEVEL SECURITY;`, rule: "PG.RLS_ENABLED_WITHOUT_POLICY", want: true},
		{name: "rls with later policy", sql: `ALTER TABLE accounts ENABLE ROW LEVEL SECURITY; CREATE POLICY p ON accounts USING (true);`, rule: "PG.RLS_ENABLED_WITHOUT_POLICY", want: false},
		{name: "rls catalog has policy", sql: `ALTER TABLE accounts ENABLE ROW LEVEL SECURITY;`, rule: "PG.RLS_ENABLED_WITHOUT_POLICY", want: false, ddl: rlsCatalog(1)},
		{name: "rls catalog no policy", sql: `ALTER TABLE accounts ENABLE ROW LEVEL SECURITY;`, rule: "PG.RLS_ENABLED_WITHOUT_POLICY", want: true, ddl: rlsCatalog(0)},
		{name: "nested begin", sql: "BEGIN;\nBEGIN;\nCREATE TABLE t (id int);\nCOMMIT;\nCOMMIT;", rule: "PG.TRANSACTION_NESTING", want: true, wantWarning: true},
		{name: "single begin", sql: "BEGIN;\nCREATE TABLE t (id int);\nCOMMIT;", rule: "PG.TRANSACTION_NESTING", want: false},
		{name: "timeout missing", sql: "CREATE TABLE t (id int);", rule: "PG.MIGRATION_TIMEOUT_MISSING", want: true, wantWarning: true},
		{name: "lock timeout set", sql: "SET lock_timeout TO '2s';\nCREATE TABLE t (id int);", rule: "PG.MIGRATION_TIMEOUT_MISSING", want: false},
		{name: "statement timeout set", sql: "SET statement_timeout TO '5s';\nCREATE TABLE t (id int);", rule: "PG.MIGRATION_TIMEOUT_MISSING", want: false},
		{name: "not valid without validate", sql: `ALTER TABLE accounts ADD CONSTRAINT accounts_id_check CHECK (id > 0) NOT VALID;`, rule: "PG.VALIDATE_CONSTRAINT_REQUIRED", want: true, wantWarning: true},
		{name: "not valid then validate", sql: `ALTER TABLE accounts ADD CONSTRAINT accounts_id_check CHECK (id > 0) NOT VALID; ALTER TABLE accounts VALIDATE CONSTRAINT accounts_id_check;`, rule: "PG.VALIDATE_CONSTRAINT_REQUIRED", want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			batch, err := parser.ParseDDLBatch(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			issue := findIssueByRule(AnalyzeCriticalDDLBatch(batch, tc.ddl, "en", catalog), tc.rule)
			if tc.want && issue == nil {
				t.Fatalf("missing %s in %#v", tc.rule, AnalyzeCriticalDDLBatch(batch, tc.ddl, "en", catalog))
			}
			if !tc.want && issue != nil {
				t.Fatalf("unexpected %s: %#v", tc.rule, issue)
			}
			if issue == nil {
				return
			}
			wantSeverity := analysis.SeverityCritical
			if tc.wantWarning {
				wantSeverity = analysis.SeverityWarning
			}
			if issue.Severity != wantSeverity || issue.Category != "SAFETY" || issue.Type != strings.TrimPrefix(tc.rule, "PG.") {
				t.Fatalf("fields=%#v", issue)
			}
			assertNoExecutableAction(t, issue)
			chinese := findIssueByRule(AnalyzeCriticalDDLBatch(batch, tc.ddl, "zh-CN", catalog), tc.rule)
			if chinese == nil || chinese.Description.Text == issue.Description.Text || !containsCJK(chinese.Description.Text) {
				t.Fatalf("i18n en=%q zh=%q", issue.Description.Text, chinese.Description.Text)
			}
		})
	}
}

func TestAnalyzeDDLEnableRLSSingleStatement(t *testing.T) {
	statement, err := parser.ParseDDL(`ALTER TABLE accounts ENABLE ROW LEVEL SECURITY`)
	if err != nil {
		t.Fatal(err)
	}
	issue := findIssueByRule(AnalyzeCriticalDDL(statement, nil, "en", nil), "PG.RLS_ENABLED_WITHOUT_POLICY")
	if issue == nil || issue.Source != analysis.IssueSourceAST {
		t.Fatalf("issue=%#v", issue)
	}
}

func rlsCatalog(policies int) *pgdb.DDLCatalog {
	return &pgdb.DDLCatalog{Relations: map[int]*pgdb.DDLRelation{
		0: {RequestOrdinal: 0, Schema: "public", Name: "accounts", Kind: "r", RowSecurityPolicies: policies},
	}}
}
