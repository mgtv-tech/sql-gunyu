package optimizer

import (
	"strings"
	"testing"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestWarningDDLRulesPositiveNegativeBoundaryAndLanguage(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	largeIndex := warningDDLCatalog(10000, "accounts")
	largeRewrite := warningDDLCatalog(100000, "accounts")
	small := warningDDLCatalog(9999, "accounts")
	tests := []struct {
		name, sql, rule, clause, table, column string
		ddlCatalog                             *pgdb.DDLCatalog
		source                                 analysis.IssueSource
		want                                   bool
		wantCritical                           bool
		batch                                  bool
		mutate                                 func(*parser.DDLStatement)
	}{
		{name: "rename column", sql: `ALTER TABLE accounts RENAME COLUMN email TO email_addr`, rule: "PG.RENAME_COLUMN", clause: "RENAME", table: "accounts", column: "email", source: analysis.IssueSourceAST, want: true},
		{name: "rename table", sql: `ALTER TABLE accounts RENAME TO accounts_archive`, rule: "PG.RENAME_TABLE", clause: "RENAME", table: "accounts", source: analysis.IssueSourceAST, want: true},
		{name: "rename table with catalog", sql: `ALTER TABLE accounts RENAME TO accounts_archive`, rule: "PG.RENAME_TABLE", clause: "RENAME", table: "accounts", ddlCatalog: small, source: analysis.IssueSourceCombined, want: true},
		{name: "create without pk", sql: `CREATE TABLE accounts (id int)`, rule: "PG.TABLE_WITHOUT_PRIMARY_KEY", clause: "CREATE TABLE", table: "accounts", source: analysis.IssueSourceAST, want: true},
		{name: "create with pk", sql: `CREATE TABLE accounts (id int PRIMARY KEY)`, rule: "PG.TABLE_WITHOUT_PRIMARY_KEY", want: false},
		{name: "wide pk", sql: `CREATE TABLE accounts (a int, b int, c int, d int, e int, PRIMARY KEY (a, b, c, d, e))`, rule: "PG.PRIMARY_KEY_TOO_WIDE", clause: "PRIMARY KEY", table: "accounts", source: analysis.IssueSourceAST, want: true},
		{name: "pk width boundary", sql: `CREATE TABLE accounts (a int, b int, c int, d int, PRIMARY KEY (a, b, c, d))`, rule: "PG.PRIMARY_KEY_TOO_WIDE", want: false},
		{name: "create index not concurrently", sql: `CREATE INDEX ON accounts (email)`, rule: "PG.CREATE_INDEX_NOT_CONCURRENTLY", clause: "CREATE INDEX", table: "accounts", ddlCatalog: largeIndex, source: analysis.IssueSourceCombined, want: true, wantCritical: true},
		{name: "create index concurrently", sql: `CREATE INDEX CONCURRENTLY ON accounts (email)`, rule: "PG.CREATE_INDEX_NOT_CONCURRENTLY", ddlCatalog: largeIndex, want: false},
		{name: "create index small table", sql: `CREATE INDEX ON accounts (email)`, rule: "PG.CREATE_INDEX_NOT_CONCURRENTLY", ddlCatalog: small, want: false},
		{name: "unique blocking", sql: `CREATE UNIQUE INDEX ON accounts (email)`, rule: "PG.UNIQUE_CONSTRAINT_BLOCKING_BUILD", clause: "CREATE INDEX", table: "accounts", ddlCatalog: largeIndex, source: analysis.IssueSourceCombined, want: true, wantCritical: true},
		{name: "unique concurrently", sql: `CREATE UNIQUE INDEX CONCURRENTLY ON accounts (email)`, rule: "PG.UNIQUE_CONSTRAINT_BLOCKING_BUILD", ddlCatalog: largeIndex, want: false},
		{name: "index key count ddl", sql: `CREATE INDEX ON accounts (a, b, c, d, e, f, g, h, i)`, rule: "PG.INDEX_KEY_COUNT_EXCEEDS", clause: "CREATE INDEX", table: "accounts", source: analysis.IssueSourceAST, want: true},
		{name: "index key count boundary", sql: `CREATE INDEX ON accounts (a, b, c, d, e, f, g, h)`, rule: "PG.INDEX_KEY_COUNT_EXCEEDS", want: false},
		{name: "drop index not concurrently", sql: `DROP INDEX accounts_email_idx`, rule: "PG.DROP_INDEX_NOT_CONCURRENTLY", clause: "DROP INDEX", table: "accounts_email_idx", ddlCatalog: warningDDLCatalog(10000, "accounts_email_idx"), source: analysis.IssueSourceCombined, want: true, wantCritical: true},
		{name: "drop index concurrently", sql: `DROP INDEX CONCURRENTLY accounts_email_idx`, rule: "PG.DROP_INDEX_NOT_CONCURRENTLY", ddlCatalog: warningDDLCatalog(10000, "accounts_email_idx"), want: false},
		{name: "reindex not concurrently", sql: `REINDEX TABLE accounts`, rule: "PG.REINDEX_NOT_CONCURRENTLY", clause: "REINDEX", table: "accounts", ddlCatalog: largeIndex, source: analysis.IssueSourceCombined, want: true, wantCritical: true, batch: true},
		{name: "reindex concurrently", sql: `REINDEX TABLE CONCURRENTLY accounts`, rule: "PG.REINDEX_NOT_CONCURRENTLY", ddlCatalog: largeIndex, want: false, batch: true},
		{name: "refresh blocking", sql: `REFRESH MATERIALIZED VIEW reports`, rule: "PG.REFRESH_MATVIEW_BLOCKING", clause: "REFRESH MATERIALIZED VIEW", table: "reports", source: analysis.IssueSourceAST, want: true},
		{name: "refresh concurrently", sql: `REFRESH MATERIALIZED VIEW CONCURRENTLY reports`, rule: "PG.REFRESH_MATVIEW_BLOCKING", want: false},
		{name: "cluster", sql: `CLUSTER accounts`, rule: "PG.CLUSTER_BLOCKING", clause: "CLUSTER", table: "accounts", source: analysis.IssueSourceAST, want: true, wantCritical: true},
		{name: "domain constraint", sql: `CREATE DOMAIN posint AS integer CHECK (VALUE > 0)`, rule: "PG.DOMAIN_CONSTRAINT_BLOCKING", clause: "DOMAIN", source: analysis.IssueSourceAST, want: true},
		{name: "domain without constraint", sql: `CREATE DOMAIN posint AS integer`, rule: "PG.DOMAIN_CONSTRAINT_BLOCKING", want: false},
		{name: "volatile default", sql: `ALTER TABLE accounts ADD COLUMN created_at timestamptz DEFAULT clock_timestamp()`, rule: "PG.ADD_VOLATILE_DEFAULT_REWRITE", clause: "ALTER TABLE", table: "accounts", column: "created_at", source: analysis.IssueSourceAST, want: true, mutate: setAddColumnFlag(func(command *parser.DDLCommand) { command.VolatileDefault = true })},
		{name: "stable default", sql: `ALTER TABLE accounts ADD COLUMN created_at timestamptz DEFAULT now()`, rule: "PG.ADD_VOLATILE_DEFAULT_REWRITE", want: false},
		{name: "generated stored", sql: `ALTER TABLE accounts ADD COLUMN total integer GENERATED ALWAYS AS (1) STORED`, rule: "PG.ADD_GENERATED_STORED_REWRITE", clause: "ALTER TABLE", table: "accounts", column: "total", source: analysis.IssueSourceAST, want: true, mutate: setAddColumnFlag(func(command *parser.DDLCommand) { command.GeneratedStored = true })},
		{name: "plain add column", sql: `ALTER TABLE accounts ADD COLUMN extra text`, rule: "PG.ADD_GENERATED_STORED_REWRITE", want: false},
		{name: "set not null large", sql: `ALTER TABLE accounts ALTER COLUMN email SET NOT NULL`, rule: "PG.SET_NOT_NULL_BLOCKING", clause: "ALTER TABLE", table: "accounts", column: "email", ddlCatalog: largeIndex, source: analysis.IssueSourceCombined, want: true, wantCritical: true},
		{name: "set not null small", sql: `ALTER TABLE accounts ALTER COLUMN email SET NOT NULL`, rule: "PG.SET_NOT_NULL_BLOCKING", ddlCatalog: small, want: false},
		{name: "check missing not valid", sql: `ALTER TABLE accounts ADD CONSTRAINT accounts_id_check CHECK (id > 0)`, rule: "PG.CONSTRAINT_MISSING_NOT_VALID", clause: "ALTER TABLE", table: "accounts", column: "accounts_id_check", ddlCatalog: largeIndex, source: analysis.IssueSourceCombined, want: true},
		{name: "check not valid", sql: `ALTER TABLE accounts ADD CONSTRAINT accounts_id_check CHECK (id > 0) NOT VALID`, rule: "PG.CONSTRAINT_MISSING_NOT_VALID", ddlCatalog: largeIndex, want: false},
		{name: "pk does not use not valid", sql: `ALTER TABLE accounts ADD PRIMARY KEY (id)`, rule: "PG.CONSTRAINT_MISSING_NOT_VALID", ddlCatalog: largeIndex, want: false},
		{name: "detach not concurrently", sql: `ALTER TABLE events DETACH PARTITION events_old`, rule: "PG.DETACH_PARTITION_NOT_CONCURRENTLY", clause: "ALTER TABLE", table: "events", source: analysis.IssueSourceAST, want: true},
		{name: "detach concurrently", sql: `ALTER TABLE events DETACH PARTITION events_old CONCURRENTLY`, rule: "PG.DETACH_PARTITION_NOT_CONCURRENTLY", want: false},
		{name: "attach", sql: `ALTER TABLE events ATTACH PARTITION events_2024 FOR VALUES FROM (1) TO (2)`, rule: "PG.ATTACH_PARTITION_WITHOUT_BOUND_CHECK", clause: "ALTER TABLE", table: "events", source: analysis.IssueSourceAST, want: true},
		{name: "set tablespace", sql: `ALTER TABLE accounts SET TABLESPACE pg_default`, rule: "PG.SET_TABLESPACE_REWRITE", clause: "ALTER TABLE", table: "accounts", source: analysis.IssueSourceAST, want: true, wantCritical: true},
		{name: "rls owner bypass", sql: `ALTER TABLE accounts ENABLE ROW LEVEL SECURITY`, rule: "PG.RLS_OWNER_BYPASS", clause: "ALTER TABLE", table: "accounts", source: analysis.IssueSourceAST, want: true},
		{name: "rls force", sql: `ALTER TABLE accounts ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY`, rule: "PG.RLS_OWNER_BYPASS", want: false},
		{name: "fk cascade", sql: `ALTER TABLE accounts ADD CONSTRAINT accounts_org_fk FOREIGN KEY (org_id) REFERENCES orgs(id) ON DELETE CASCADE`, rule: "PG.FOREIGN_KEY_ACTION_RISK", clause: "FOREIGN KEY", table: "accounts", source: analysis.IssueSourceAST, want: true},
		{name: "fk no action", sql: `ALTER TABLE accounts ADD CONSTRAINT accounts_org_fk FOREIGN KEY (org_id) REFERENCES orgs(id)`, rule: "PG.FOREIGN_KEY_ACTION_RISK", want: false},
		{name: "fk without child index", sql: `ALTER TABLE accounts ADD CONSTRAINT accounts_org_fk FOREIGN KEY (org_id) REFERENCES orgs(id)`, rule: "PG.FOREIGN_KEY_WITHOUT_CHILD_INDEX", clause: "FOREIGN KEY", table: "accounts", source: analysis.IssueSourceAST, want: true},
		{name: "grant public", sql: `GRANT SELECT ON accounts TO PUBLIC`, rule: "PG.GRANT_TO_PUBLIC", clause: "GRANT", source: analysis.IssueSourceAST, want: true},
		{name: "grant role", sql: `GRANT SELECT ON accounts TO app_reader`, rule: "PG.GRANT_TO_PUBLIC", want: false},
		{name: "security definer public execute", sql: `CREATE FUNCTION unsafe_fn() RETURNS integer LANGUAGE sql SECURITY DEFINER AS $$SELECT 1$$`, rule: "PG.PUBLIC_EXECUTE_SECURITY_DEFINER", clause: "CREATE FUNCTION", column: "unsafe_fn", source: analysis.IssueSourceAST, want: true},
		{name: "security invoker", sql: `CREATE FUNCTION invoker_fn() RETURNS integer LANGUAGE sql SECURITY INVOKER AS $$SELECT 1$$`, rule: "PG.PUBLIC_EXECUTE_SECURITY_DEFINER", want: false},
		{name: "ddl on large relation", sql: `CLUSTER accounts`, rule: "PG.DDL_ON_LARGE_RELATION", clause: "CLUSTER", table: "accounts", ddlCatalog: largeRewrite, source: analysis.IssueSourceCombined, want: true, wantCritical: true},
		{name: "ddl below large boundary", sql: `CLUSTER accounts`, rule: "PG.DDL_ON_LARGE_RELATION", ddlCatalog: warningDDLCatalog(9999, "accounts"), want: false},
		{name: "timetz column", sql: `CREATE TABLE accounts (id int PRIMARY KEY, t timetz)`, rule: "PG.TIME_WITH_TIME_ZONE", clause: "CREATE_TABLE", table: "accounts", source: analysis.IssueSourceAST, want: true},
		{name: "timestamptz column", sql: `CREATE TABLE accounts (id int PRIMARY KEY, t timestamptz)`, rule: "PG.TIME_WITH_TIME_ZONE", want: false},
		{name: "money column", sql: `CREATE TABLE accounts (id int PRIMARY KEY, paid money)`, rule: "PG.MONEY_TYPE", clause: "CREATE_TABLE", table: "accounts", source: analysis.IssueSourceAST, want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var statement *parser.DDLStatement
			if tc.batch {
				batch, err := parser.ParseDDLBatch(tc.sql)
				if err != nil {
					t.Fatal(err)
				}
				if len(batch.Statements) != 1 {
					t.Fatalf("batch=%#v", batch)
				}
				statement = batch.Statements[0]
			} else {
				parsed, err := parser.ParseDDL(tc.sql)
				if err != nil {
					t.Fatal(err)
				}
				statement = parsed
			}
			if tc.mutate != nil {
				tc.mutate(statement)
			}
			issue := findIssueByRule(AnalyzeCriticalDDL(statement, tc.ddlCatalog, "en", catalog), tc.rule)
			if tc.want && issue == nil {
				t.Fatalf("missing %s in %#v statement=%#v", tc.rule, AnalyzeCriticalDDL(statement, tc.ddlCatalog, "en", catalog), statement)
			}
			if !tc.want && issue != nil {
				t.Fatalf("unexpected %s: %#v", tc.rule, issue)
			}
			if issue == nil {
				return
			}
			wantSeverity := analysis.SeverityWarning
			if tc.wantCritical {
				wantSeverity = analysis.SeverityCritical
			}
			if issue.Rule != tc.rule || issue.Type != strings.TrimPrefix(tc.rule, "PG.") || issue.Category != "SAFETY" || issue.Severity != wantSeverity || issue.Source != tc.source || issue.Clause != tc.clause || issue.Table != tc.table || issue.Column != tc.column || issue.Description.Text == "" {
				t.Fatalf("fields=%#v want source=%s clause=%s table=%s column=%s", issue, tc.source, tc.clause, tc.table, tc.column)
			}
			assertNoExecutableAction(t, issue)
			chinese := findIssueByRule(AnalyzeCriticalDDL(statement, tc.ddlCatalog, "zh-CN", catalog), tc.rule)
			if chinese == nil || chinese.Description.Text == issue.Description.Text || !containsCJK(chinese.Description.Text) {
				t.Fatalf("i18n en=%q zh=%q", issue.Description.Text, chinese.Description.Text)
			}
		})
	}
}

func TestWarningDDLUsesConfiguredLargeTableBoundary(t *testing.T) {
	statement, err := parser.ParseDDL(`CLUSTER accounts`)
	if err != nil {
		t.Fatal(err)
	}
	policy := analysis.DiagnosticPolicy{
		Thresholds: analysis.DiagnosticThresholds{LargeTableRows: 20, LargeScanRows: 10, LargeSortRows: 30},
	}

	below := AnalyzeCriticalDDLWithPolicies(statement, warningDDLCatalog(19, "accounts"), "en", nil, DefaultRulePolicy(), policy)
	if findIssueByRule(below, "PG.DDL_ON_LARGE_RELATION") != nil {
		t.Fatalf("rows below configured boundary produced large-relation issue: %#v", below)
	}
	atBoundary := AnalyzeCriticalDDLWithPolicies(statement, warningDDLCatalog(20, "accounts"), "en", nil, DefaultRulePolicy(), policy)
	if findIssueByRule(atBoundary, "PG.DDL_ON_LARGE_RELATION") == nil {
		t.Fatalf("configured large boundary was not applied: %#v", atBoundary)
	}
}

func TestWarningDDLMessagesHaveChineseTranslations(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	data := map[string]any{"Table": "t", "Rows": 100000, "Column": "c", "Columns": 5, "Keys": 9, "Includes": 0, "Action": "CASCADE", "Privilege": "SELECT", "Function": "f", "Constraint": "c"}
	for _, message := range []*goi18n.Message{
		ddlOnLargeRelationDescriptionMessage,
		renameColumnDescriptionMessage,
		renameTableDescriptionMessage,
		tableWithoutPrimaryKeyDescriptionMessage,
		primaryKeyTooWideDescriptionMessage,
		createIndexNotConcurrentlyDescriptionMessage,
		uniqueConstraintBlockingBuildDescriptionMessage,
		indexKeyCountExceedsDDLDescriptionMessage,
		dropIndexNotConcurrentlyDescriptionMessage,
		reindexNotConcurrentlyDescriptionMessage,
		refreshMatviewBlockingDescriptionMessage,
		clusterBlockingDescriptionMessage,
		domainConstraintBlockingDescriptionMessage,
		addVolatileDefaultRewriteDescriptionMessage,
		addGeneratedStoredRewriteDescriptionMessage,
		setNotNullBlockingDescriptionMessage,
		constraintMissingNotValidDescriptionMessage,
		detachPartitionNotConcurrentlyDescriptionMessage,
		attachPartitionWithoutBoundCheckDescriptionMessage,
		setTablespaceRewriteDescriptionMessage,
		rlsOwnerBypassDescriptionMessage,
		foreignKeyActionRiskDescriptionMessage,
		foreignKeyWithoutChildIndexDescriptionMessage,
		grantToPublicDescriptionMessage,
		publicExecuteSecurityDefinerDescriptionMessage,
		timeWithTimeZoneDDLDescriptionMessage,
		moneyTypeDDLDescriptionMessage,
		transactionNestingDescriptionMessage,
		migrationTimeoutMissingDescriptionMessage,
		validateConstraintRequiredDescriptionMessage,
	} {
		if localize(catalog, "en", message, data) == localize(catalog, "zh-CN", message, data) {
			t.Fatalf("%s not translated", message.ID)
		}
	}
}

func setAddColumnFlag(mutate func(*parser.DDLCommand)) func(*parser.DDLStatement) {
	return func(statement *parser.DDLStatement) {
		for i := range statement.Commands {
			if statement.Commands[i].Kind == parser.DDLAddColumn {
				mutate(&statement.Commands[i])
				return
			}
		}
	}
}

func warningDDLCatalog(tuples float64, name string) *pgdb.DDLCatalog {
	return &pgdb.DDLCatalog{Relations: map[int]*pgdb.DDLRelation{
		0: {RequestOrdinal: 0, OID: 10, Schema: "public", Name: name, Kind: "r", Tuples: tuples},
	}}
}
