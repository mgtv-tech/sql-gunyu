package optimizer

import (
	"reflect"
	"strings"
	"testing"
	"unicode"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestCriticalGovernanceRulesPositiveNegativeBoundaryAndStableFields(t *testing.T) {
	accounts := testDDLCatalog()
	partitioned := partitionedParentCatalog("RANGE (tenant_id)")
	hashPartitioned := partitionedParentCatalog("HASH (tenant_id, id)")
	wide := wideIndexCatalog()
	matviewMissing := matviewCatalog(nil)
	matviewUnique := matviewCatalog([]pgdb.DDLConstraint{{OID: 7, Name: "reports_id_key", Kind: "u", Columns: []string{"id"}}})
	matviewPrimary := matviewCatalog([]pgdb.DDLConstraint{{OID: 8, Name: "reports_pkey", Kind: "p", Columns: []string{"id"}}})
	regular := testDDLCatalog()

	tests := []struct {
		name, sql, rule, clause, table string
		ddlCatalog                     *pgdb.DDLCatalog
		source                         analysis.IssueSource
		want                           bool
	}{
		{name: "copy server file from", sql: `COPY accounts FROM '/tmp/accounts.csv'`, rule: "PG.COPY_SERVER_FILE", clause: "COPY", table: "accounts", source: analysis.IssueSourceAST, want: true},
		{name: "copy server file to", sql: `COPY public.accounts TO '/tmp/out.csv'`, rule: "PG.COPY_SERVER_FILE", clause: "COPY", table: "accounts", source: analysis.IssueSourceAST, want: true},
		{name: "copy stdin is not server file", sql: `COPY accounts FROM STDIN`, rule: "PG.COPY_SERVER_FILE", want: false},
		{name: "copy stdout is not server file", sql: `COPY accounts TO STDOUT`, rule: "PG.COPY_SERVER_FILE", want: false},
		{name: "copy program is not server file", sql: `COPY accounts FROM PROGRAM 'rm -rf /tmp/x'`, rule: "PG.COPY_SERVER_FILE", want: false},
		{name: "copy program", sql: `COPY accounts FROM PROGRAM 'rm -rf /tmp/x'`, rule: "PG.COPY_PROGRAM", clause: "COPY", table: "accounts", source: analysis.IssueSourceAST, want: true},
		{name: "copy to program", sql: `COPY accounts TO PROGRAM 'gzip > /tmp/a.gz'`, rule: "PG.COPY_PROGRAM", clause: "COPY", table: "accounts", source: analysis.IssueSourceAST, want: true},
		{name: "copy file is not program", sql: `COPY accounts FROM '/tmp/accounts.csv'`, rule: "PG.COPY_PROGRAM", want: false},
		{name: "copy stdin is not program", sql: `COPY accounts FROM STDIN`, rule: "PG.COPY_PROGRAM", want: false},
		{name: "vacuum full", sql: `VACUUM FULL accounts`, rule: "PG.VACUUM_FULL_LOCK", clause: "VACUUM", table: "accounts", source: analysis.IssueSourceAST, want: true},
		{name: "vacuum full with catalog", sql: `VACUUM FULL accounts`, rule: "PG.VACUUM_FULL_LOCK", clause: "VACUUM", table: "accounts", ddlCatalog: accounts, source: analysis.IssueSourceCombined, want: true},
		{name: "set logged", sql: `ALTER TABLE accounts SET LOGGED`, rule: "PG.SET_LOGGED_UNLOGGED_REWRITE", clause: "ALTER TABLE", table: "accounts", source: analysis.IssueSourceAST, want: true},
		{name: "set unlogged rewrite", sql: `ALTER TABLE accounts SET UNLOGGED`, rule: "PG.SET_LOGGED_UNLOGGED_REWRITE", clause: "ALTER TABLE", table: "accounts", ddlCatalog: accounts, source: analysis.IssueSourceCombined, want: true},
		{name: "truncate cascade", sql: `TRUNCATE accounts CASCADE`, rule: "PG.TRUNCATE_CASCADE", clause: "TRUNCATE", table: "accounts", source: analysis.IssueSourceAST, want: true},
		{name: "truncate without cascade is not cascade rule", sql: `TRUNCATE accounts`, rule: "PG.TRUNCATE_CASCADE", want: false},
		{name: "drop cascade", sql: `DROP TABLE accounts CASCADE`, rule: "PG.DROP_CASCADE", clause: "DROP", table: "accounts", source: analysis.IssueSourceAST, want: true},
		{name: "drop without cascade is not cascade rule", sql: `DROP TABLE accounts`, rule: "PG.DROP_CASCADE", want: false},
		{name: "partitioned index concurrently", sql: `CREATE INDEX CONCURRENTLY idx ON accounts (email)`, rule: "PG.PARTITIONED_INDEX_CONCURRENTLY", clause: "CREATE INDEX", table: "accounts", ddlCatalog: partitioned, source: analysis.IssueSourceCombined, want: true},
		{name: "concurrent index without catalog does not fire", sql: `CREATE INDEX CONCURRENTLY idx ON accounts (email)`, rule: "PG.PARTITIONED_INDEX_CONCURRENTLY", want: false},
		{name: "concurrent index on regular table", sql: `CREATE INDEX CONCURRENTLY idx ON accounts (email)`, rule: "PG.PARTITIONED_INDEX_CONCURRENTLY", ddlCatalog: regular, want: false},
		{name: "nonconcurrent partitioned index", sql: `CREATE INDEX idx ON accounts (email)`, rule: "PG.PARTITIONED_INDEX_CONCURRENTLY", ddlCatalog: partitioned, want: false},
		{name: "refresh concurrently without catalog", sql: `REFRESH MATERIALIZED VIEW CONCURRENTLY reports`, rule: "PG.REFRESH_MATVIEW_CONCURRENTLY_INVALID", clause: "REFRESH MATERIALIZED VIEW", table: "reports", source: analysis.IssueSourceAST, want: true},
		{name: "refresh concurrently missing unique", sql: `REFRESH MATERIALIZED VIEW CONCURRENTLY reports`, rule: "PG.REFRESH_MATVIEW_CONCURRENTLY_INVALID", clause: "REFRESH MATERIALIZED VIEW", table: "reports", ddlCatalog: matviewMissing, source: analysis.IssueSourceCombined, want: true},
		{name: "refresh concurrently with unique", sql: `REFRESH MATERIALIZED VIEW CONCURRENTLY reports`, rule: "PG.REFRESH_MATVIEW_CONCURRENTLY_INVALID", ddlCatalog: matviewUnique, want: false},
		{name: "refresh concurrently with primary", sql: `REFRESH MATERIALIZED VIEW CONCURRENTLY reports`, rule: "PG.REFRESH_MATVIEW_CONCURRENTLY_INVALID", ddlCatalog: matviewPrimary, want: false},
		{name: "expression index random", sql: `CREATE INDEX ON accounts ((random()))`, rule: "PG.EXPRESSION_INDEX_VOLATILITY", clause: "CREATE INDEX", table: "accounts", source: analysis.IssueSourceAST, want: true},
		{name: "expression index now predicate", sql: `CREATE INDEX ON accounts (email) WHERE created_at > now()`, rule: "PG.EXPRESSION_INDEX_VOLATILITY", clause: "CREATE INDEX", table: "accounts", source: analysis.IssueSourceAST, want: true},
		{name: "lower expression is immutable", sql: `CREATE INDEX ON accounts ((lower(email)))`, rule: "PG.EXPRESSION_INDEX_VOLATILITY", want: false},
		{name: "abs expression is immutable", sql: `CREATE INDEX ON accounts ((abs(id)))`, rule: "PG.EXPRESSION_INDEX_VOLATILITY", want: false},
		{name: "unknown user function without catalog", sql: `CREATE INDEX ON accounts ((my_volatile(email)))`, rule: "PG.EXPRESSION_INDEX_VOLATILITY", want: false},
		{name: "btree text too wide", sql: `CREATE INDEX ON accounts (email)`, rule: "PG.INDEX_TUPLE_TOO_WIDE", clause: "CREATE INDEX", table: "accounts", ddlCatalog: wide, source: analysis.IssueSourceCombined, want: true},
		{name: "include text counts toward width", sql: `CREATE INDEX ON accounts (id) INCLUDE (email)`, rule: "PG.INDEX_TUPLE_TOO_WIDE", clause: "CREATE INDEX", table: "accounts", ddlCatalog: wide, source: analysis.IssueSourceCombined, want: true},
		{name: "wide index without catalog", sql: `CREATE INDEX ON accounts (email)`, rule: "PG.INDEX_TUPLE_TOO_WIDE", want: false},
		{name: "hash ignores width", sql: `CREATE INDEX ON accounts USING hash (email)`, rule: "PG.INDEX_TUPLE_TOO_WIDE", ddlCatalog: wide, want: false},
		{name: "gin ignores width", sql: `CREATE INDEX ON accounts USING gin (payload)`, rule: "PG.INDEX_TUPLE_TOO_WIDE", ddlCatalog: wide, want: false},
		{name: "gist ignores width", sql: `CREATE INDEX ON accounts USING gist (email)`, rule: "PG.INDEX_TUPLE_TOO_WIDE", ddlCatalog: wide, want: false},
		{name: "narrow btree varchar", sql: `CREATE INDEX ON accounts (tag)`, rule: "PG.INDEX_TUPLE_TOO_WIDE", ddlCatalog: wide, want: false},
		{name: "partition unique missing key", sql: `CREATE UNIQUE INDEX ON accounts (id)`, rule: "PG.PARTITION_KEY_MISSING_FROM_UNIQUE", clause: "CREATE INDEX", table: "accounts", ddlCatalog: partitioned, source: analysis.IssueSourceCombined, want: true},
		{name: "partition unique includes key", sql: `CREATE UNIQUE INDEX ON accounts (tenant_id, id)`, rule: "PG.PARTITION_KEY_MISSING_FROM_UNIQUE", ddlCatalog: partitioned, want: false},
		{name: "partition unique without catalog", sql: `CREATE UNIQUE INDEX ON accounts (id)`, rule: "PG.PARTITION_KEY_MISSING_FROM_UNIQUE", want: false},
		{name: "non unique partitioned index", sql: `CREATE INDEX ON accounts (id)`, rule: "PG.PARTITION_KEY_MISSING_FROM_UNIQUE", ddlCatalog: partitioned, want: false},
		{name: "non partitioned unique", sql: `CREATE UNIQUE INDEX ON accounts (id)`, rule: "PG.PARTITION_KEY_MISSING_FROM_UNIQUE", ddlCatalog: regular, want: false},
		{name: "hash partition missing second key", sql: `CREATE UNIQUE INDEX ON accounts (tenant_id)`, rule: "PG.PARTITION_KEY_MISSING_FROM_UNIQUE", clause: "CREATE INDEX", table: "accounts", ddlCatalog: hashPartitioned, source: analysis.IssueSourceCombined, want: true},
		{name: "add primary key missing partition key", sql: `ALTER TABLE accounts ADD PRIMARY KEY (id)`, rule: "PG.PARTITION_KEY_MISSING_FROM_UNIQUE", clause: "ALTER TABLE", table: "accounts", ddlCatalog: partitioned, source: analysis.IssueSourceCombined, want: true},
		{name: "add unique includes partition key", sql: `ALTER TABLE accounts ADD UNIQUE (tenant_id)`, rule: "PG.PARTITION_KEY_MISSING_FROM_UNIQUE", ddlCatalog: partitioned, want: false},
		{name: "create extension", sql: `CREATE EXTENSION hstore`, rule: "PG.CREATE_EXTENSION_TRUST_BOUNDARY", clause: "CREATE EXTENSION", source: analysis.IssueSourceAST, want: true},
		{name: "create extension with schema still fires", sql: `CREATE EXTENSION hstore SCHEMA public`, rule: "PG.CREATE_EXTENSION_TRUST_BOUNDARY", clause: "CREATE EXTENSION", source: analysis.IssueSourceAST, want: true},
		{name: "security definer without search path", sql: `CREATE FUNCTION unsafe_fn() RETURNS integer LANGUAGE sql SECURITY DEFINER AS $$SELECT 1$$`, rule: "PG.SECURITY_DEFINER_UNSAFE_SEARCH_PATH", clause: "CREATE FUNCTION", source: analysis.IssueSourceAST, want: true},
		{name: "security definer procedure", sql: `CREATE PROCEDURE unsafe_proc() LANGUAGE sql SECURITY DEFINER AS $$SELECT 1$$`, rule: "PG.SECURITY_DEFINER_UNSAFE_SEARCH_PATH", clause: "CREATE FUNCTION", source: analysis.IssueSourceAST, want: true},
		{name: "security definer with search path", sql: `CREATE FUNCTION safe_fn() RETURNS integer LANGUAGE sql SECURITY DEFINER SET search_path TO pg_catalog AS $$SELECT 1$$`, rule: "PG.SECURITY_DEFINER_UNSAFE_SEARCH_PATH", want: false},
		{name: "security invoker", sql: `CREATE FUNCTION invoker_fn() RETURNS integer LANGUAGE sql SECURITY INVOKER AS $$SELECT 1$$`, rule: "PG.SECURITY_DEFINER_UNSAFE_SEARCH_PATH", want: false},
		{name: "unlogged create table", sql: `CREATE UNLOGGED TABLE cache (id int)`, rule: "PG.UNLOGGED_DURABILITY", clause: "CREATE TABLE", table: "cache", source: analysis.IssueSourceAST, want: true},
		{name: "alter set unlogged durability", sql: `ALTER TABLE accounts SET UNLOGGED`, rule: "PG.UNLOGGED_DURABILITY", clause: "ALTER TABLE", table: "accounts", source: analysis.IssueSourceAST, want: true},
		{name: "alter set logged is not unlogged durability", sql: `ALTER TABLE accounts SET LOGGED`, rule: "PG.UNLOGGED_DURABILITY", want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := parser.ParseDDL(tc.sql)
			if !tc.want {
				if err != nil {
					t.Fatalf("ParseDDL: %v", err)
				}
				if findIssueByRule(AnalyzeCriticalDDL(statement, tc.ddlCatalog, "en", nil), tc.rule) != nil {
					t.Fatalf("unexpected %s in %#v", tc.rule, AnalyzeCriticalDDL(statement, tc.ddlCatalog, "en", nil))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			issues := AnalyzeCriticalDDL(statement, tc.ddlCatalog, "en", nil)
			issue := findIssueByRule(issues, tc.rule)
			if issue == nil {
				t.Fatalf("issues=%#v statement=%#v", issues, statement)
			}
			if issue.Rule != tc.rule || issue.Type != strings.TrimPrefix(tc.rule, "PG.") || issue.Severity != analysis.SeverityCritical || issue.Category != "SAFETY" || issue.Clause != tc.clause || issue.Source != tc.source || issue.Description.Text == "" {
				t.Fatalf("stable fields=%#v want clause=%s source=%s", issue, tc.clause, tc.source)
			}
			if tc.table != "" && issue.Table != tc.table {
				t.Fatalf("table=%q want %q issue=%#v", issue.Table, tc.table, issue)
			}
			assertNoExecutableAction(t, issue)
		})
	}
}

func TestCriticalGovernanceTruncateAndDropCascadeCoexistWithBaseRules(t *testing.T) {
	truncate, err := parser.ParseDDL(`TRUNCATE accounts CASCADE`)
	if err != nil {
		t.Fatal(err)
	}
	truncateIssues := AnalyzeCriticalDDL(truncate, nil, "en", nil)
	if findIssueByRule(truncateIssues, "PG.TRUNCATE_STATEMENT") == nil || findIssueByRule(truncateIssues, "PG.TRUNCATE_CASCADE") == nil {
		t.Fatalf("CASCADE truncate issues=%#v", truncateIssues)
	}
	plainTruncate, err := parser.ParseDDL(`TRUNCATE accounts`)
	if err != nil {
		t.Fatal(err)
	}
	plainIssues := AnalyzeCriticalDDL(plainTruncate, nil, "en", nil)
	if findIssueByRule(plainIssues, "PG.TRUNCATE_STATEMENT") == nil || findIssueByRule(plainIssues, "PG.TRUNCATE_CASCADE") != nil {
		t.Fatalf("plain truncate issues=%#v", plainIssues)
	}

	drop, err := parser.ParseDDL(`DROP TABLE accounts CASCADE`)
	if err != nil {
		t.Fatal(err)
	}
	dropIssues := AnalyzeCriticalDDL(drop, testDDLCatalog(), "en", nil)
	if findIssueByRule(dropIssues, "PG.DROP_TABLE") == nil || findIssueByRule(dropIssues, "PG.DROP_CASCADE") == nil {
		t.Fatalf("CASCADE drop issues=%#v", dropIssues)
	}
	if findIssueByRule(dropIssues, "PG.DROP_CASCADE").Source != analysis.IssueSourceCombined {
		t.Fatalf("catalog drop cascade source=%#v", findIssueByRule(dropIssues, "PG.DROP_CASCADE"))
	}
	plainDrop, err := parser.ParseDDL(`DROP TABLE accounts`)
	if err != nil {
		t.Fatal(err)
	}
	plainDropIssues := AnalyzeCriticalDDL(plainDrop, nil, "en", nil)
	if findIssueByRule(plainDropIssues, "PG.DROP_TABLE") == nil || findIssueByRule(plainDropIssues, "PG.DROP_CASCADE") != nil {
		t.Fatalf("plain drop issues=%#v", plainDropIssues)
	}
}

func TestCopyProgramDescriptionOmitsCommandText(t *testing.T) {
	for _, sql := range []string{
		`COPY accounts FROM PROGRAM 'rm -rf /tmp/secret'`,
		`COPY accounts FROM PROGRAM 'cat /etc/passwd'`,
	} {
		t.Run(sql, func(t *testing.T) {
			statement, err := parser.ParseDDL(sql)
			if err != nil {
				t.Fatal(err)
			}
			issue := findIssueByRule(AnalyzeCriticalDDL(statement, nil, "en", nil), "PG.COPY_PROGRAM")
			if issue == nil {
				t.Fatalf("issues missing COPY_PROGRAM")
			}
			if strings.Contains(issue.Description.Text, "rm -rf") || strings.Contains(issue.Description.Text, "cat /etc/passwd") || strings.Contains(issue.Description.Text, "/tmp/secret") || strings.Contains(issue.Description.Text, "/etc/passwd") {
				t.Fatalf("description echoed program text: %q", issue.Description.Text)
			}
			assertNoExecutableAction(t, issue)
		})
	}
}

func TestRefreshMatviewConcurrentlyWithoutCatalogDoesNotClaimMissing(t *testing.T) {
	statement, err := parser.ParseDDL(`REFRESH MATERIALIZED VIEW CONCURRENTLY reports`)
	if err != nil {
		t.Fatal(err)
	}
	issue := findIssueByRule(AnalyzeCriticalDDL(statement, nil, "en", nil), "PG.REFRESH_MATVIEW_CONCURRENTLY_INVALID")
	if issue == nil || issue.Source != analysis.IssueSourceAST {
		t.Fatalf("offline refresh=%#v", issue)
	}
	lower := strings.ToLower(issue.Description.Text)
	if strings.Contains(lower, "is missing") || strings.Contains(lower, "does not have") || strings.Contains(lower, "no unique") {
		t.Fatalf("without catalog must not claim unique index is missing: %q", issue.Description.Text)
	}
	if !strings.Contains(lower, "verif") {
		t.Fatalf("without catalog must require unique index verification: %q", issue.Description.Text)
	}
	assertNoExecutableAction(t, issue)

	empty := findIssueByRule(AnalyzeCriticalDDL(statement, &pgdb.DDLCatalog{Relations: map[int]*pgdb.DDLRelation{}}, "en", nil), "PG.REFRESH_MATVIEW_CONCURRENTLY_INVALID")
	if empty == nil || empty.Source != analysis.IssueSourceAST {
		t.Fatalf("missing ordinal must stay AST: %#v", empty)
	}
}

func TestPartitionKeyExpressionCannotProveMissingUnique(t *testing.T) {
	catalog := partitionedParentCatalog("RANGE ((tenant_id % 4))")
	statement, err := parser.ParseDDL(`CREATE UNIQUE INDEX ON accounts (id)`)
	if err != nil {
		t.Fatal(err)
	}
	if findIssueByRule(AnalyzeCriticalDDL(statement, catalog, "en", nil), "PG.PARTITION_KEY_MISSING_FROM_UNIQUE") != nil {
		t.Fatal("expression partition keys cannot be proven")
	}
}

func TestIndexTupleTooWideTypmodBoundaryAndTypeNames(t *testing.T) {
	statement, err := parser.ParseDDL(`CREATE INDEX ON accounts (code)`)
	if err != nil {
		t.Fatal(err)
	}
	boundary := wideIndexCatalog()
	boundary.Relations[0].Columns = []pgdb.DDLColumn{
		{AttributeNumber: 1, Name: "code", TypeName: "varchar", TypeModifier: 2708},
	}
	if findIssueByRule(AnalyzeCriticalDDL(statement, boundary, "en", nil), "PG.INDEX_TUPLE_TOO_WIDE") != nil {
		t.Fatal("(typmod-4)==2704 must not fire")
	}
	over := wideIndexCatalog()
	over.Relations[0].Columns = []pgdb.DDLColumn{
		{AttributeNumber: 1, Name: "code", TypeName: "varchar", TypeModifier: 2709},
	}
	if findIssueByRule(AnalyzeCriticalDDL(statement, over, "en", nil), "PG.INDEX_TUPLE_TOO_WIDE") == nil {
		t.Fatal("(typmod-4)>2704 must fire")
	}

	sumSQL, err := parser.ParseDDL(`CREATE INDEX ON accounts (tag, note)`)
	if err != nil {
		t.Fatal(err)
	}
	sumCatalog := wideIndexCatalog()
	sumCatalog.Relations[0].Columns = []pgdb.DDLColumn{
		{AttributeNumber: 1, Name: "tag", TypeName: "varchar", TypeModifier: 2004},
		{AttributeNumber: 2, Name: "note", TypeName: "varchar", TypeModifier: 2004},
	}
	if findIssueByRule(AnalyzeCriticalDDL(sumSQL, sumCatalog, "en", nil), "PG.INDEX_TUPLE_TOO_WIDE") == nil {
		t.Fatal("sum of known max widths >2704 must fire")
	}

	for _, typeName := range []string{"text", "bytea", "json", "jsonb", "xml"} {
		t.Run(typeName, func(t *testing.T) {
			sql, err := parser.ParseDDL(`CREATE INDEX ON accounts (payload)`)
			if err != nil {
				t.Fatal(err)
			}
			catalog := wideIndexCatalog()
			catalog.Relations[0].Columns = []pgdb.DDLColumn{{AttributeNumber: 1, Name: "payload", TypeName: typeName}}
			issue := findIssueByRule(AnalyzeCriticalDDL(sql, catalog, "en", nil), "PG.INDEX_TUPLE_TOO_WIDE")
			if issue == nil || issue.Source != analysis.IssueSourceCombined {
				t.Fatalf("%s width issue=%#v", typeName, issue)
			}
		})
	}

	charSQL, err := parser.ParseDDL(`CREATE INDEX ON accounts (label)`)
	if err != nil {
		t.Fatal(err)
	}
	charCatalog := wideIndexCatalog()
	charCatalog.Relations[0].Columns = []pgdb.DDLColumn{
		{AttributeNumber: 1, Name: "label", TypeName: "char", TypeModifier: 4000},
	}
	if findIssueByRule(AnalyzeCriticalDDL(charSQL, charCatalog, "en", nil), "PG.INDEX_TUPLE_TOO_WIDE") == nil {
		t.Fatal("wide char typmod must fire")
	}
}

func TestSetUnloggedFiresRewriteAndDurability(t *testing.T) {
	statement, err := parser.ParseDDL(`ALTER TABLE accounts SET UNLOGGED`)
	if err != nil {
		t.Fatal(err)
	}
	issues := AnalyzeCriticalDDL(statement, testDDLCatalog(), "en", nil)
	if findIssueByRule(issues, "PG.SET_LOGGED_UNLOGGED_REWRITE") == nil || findIssueByRule(issues, "PG.UNLOGGED_DURABILITY") == nil {
		t.Fatalf("issues=%#v", issues)
	}
}

func TestQuotedGovernanceTargetsStayInStableFields(t *testing.T) {
	statement, err := parser.ParseDDL(`COPY "My Schema"."Odd.Name" FROM '/tmp/out.csv'`)
	if err != nil {
		t.Fatal(err)
	}
	issue := findIssueByRule(AnalyzeCriticalDDL(statement, nil, "en", nil), "PG.COPY_SERVER_FILE")
	if issue == nil || issue.Table != "Odd.Name" || issue.Schema != "My Schema" {
		t.Fatalf("quoted copy issue=%#v", issue)
	}
}

func TestCriticalGovernanceRulesLanguageOverride(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql, rule string
		ddl             *pgdb.DDLCatalog
	}{
		{name: "copy file", sql: `COPY accounts FROM '/tmp/accounts.csv'`, rule: "PG.COPY_SERVER_FILE"},
		{name: "copy program", sql: `COPY accounts FROM PROGRAM 'rm -rf /tmp/x'`, rule: "PG.COPY_PROGRAM"},
		{name: "vacuum full", sql: `VACUUM FULL accounts`, rule: "PG.VACUUM_FULL_LOCK"},
		{name: "set logged", sql: `ALTER TABLE accounts SET LOGGED`, rule: "PG.SET_LOGGED_UNLOGGED_REWRITE"},
		{name: "truncate cascade", sql: `TRUNCATE accounts CASCADE`, rule: "PG.TRUNCATE_CASCADE"},
		{name: "drop cascade", sql: `DROP TABLE accounts CASCADE`, rule: "PG.DROP_CASCADE"},
		{name: "partitioned concurrently", sql: `CREATE INDEX CONCURRENTLY idx ON accounts (email)`, rule: "PG.PARTITIONED_INDEX_CONCURRENTLY", ddl: partitionedParentCatalog("RANGE (tenant_id)")},
		{name: "refresh concurrently", sql: `REFRESH MATERIALIZED VIEW CONCURRENTLY reports`, rule: "PG.REFRESH_MATVIEW_CONCURRENTLY_INVALID"},
		{name: "expression volatility", sql: `CREATE INDEX ON accounts ((random()))`, rule: "PG.EXPRESSION_INDEX_VOLATILITY"},
		{name: "index too wide", sql: `CREATE INDEX ON accounts (email)`, rule: "PG.INDEX_TUPLE_TOO_WIDE", ddl: wideIndexCatalog()},
		{name: "partition unique", sql: `CREATE UNIQUE INDEX ON accounts (id)`, rule: "PG.PARTITION_KEY_MISSING_FROM_UNIQUE", ddl: partitionedParentCatalog("RANGE (tenant_id)")},
		{name: "create extension", sql: `CREATE EXTENSION hstore`, rule: "PG.CREATE_EXTENSION_TRUST_BOUNDARY"},
		{name: "security definer", sql: `CREATE FUNCTION unsafe_fn() RETURNS integer LANGUAGE sql SECURITY DEFINER AS $$SELECT 1$$`, rule: "PG.SECURITY_DEFINER_UNSAFE_SEARCH_PATH"},
		{name: "unlogged table", sql: `CREATE UNLOGGED TABLE cache (id int)`, rule: "PG.UNLOGGED_DURABILITY"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := parser.ParseDDL(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			english := findIssueByRule(AnalyzeCriticalDDL(statement, tc.ddl, "en", catalog), tc.rule)
			chinese := findIssueByRule(AnalyzeCriticalDDL(statement, tc.ddl, "zh-CN", catalog), tc.rule)
			override := findIssueByRule(AnalyzeCriticalDDL(statement, tc.ddl, "zh", catalog), tc.rule)
			if english == nil || chinese == nil || override == nil {
				t.Fatalf("missing issue en=%#v zh-CN=%#v zh=%#v", english, chinese, override)
			}
			if english.Description.Text == "" || english.Description.Text == chinese.Description.Text || override.Description.Text != chinese.Description.Text {
				t.Fatalf("English=%q Chinese=%q override=%q", english.Description.Text, chinese.Description.Text, override.Description.Text)
			}
			if !containsCJK(chinese.Description.Text) {
				t.Fatalf("Chinese description must contain CJK: %q", chinese.Description.Text)
			}
			if tc.rule == "PG.COPY_PROGRAM" && (strings.Contains(chinese.Description.Text, "rm -rf") || strings.Contains(english.Description.Text, "rm -rf")) {
				t.Fatalf("language variants echoed program text")
			}
			assertNoExecutableAction(t, english)
		})
	}
}

func TestCriticalGovernanceRulesAreDeterministic(t *testing.T) {
	statement, err := parser.ParseDDL(`DROP TABLE "My Table" CASCADE`)
	if err != nil {
		t.Fatal(err)
	}
	first := AnalyzeCriticalDDL(statement, testDDLCatalog(), "en", nil)
	second := AnalyzeCriticalDDL(statement, testDDLCatalog(), "en", nil)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("unstable issues first=%#v second=%#v", first, second)
	}
}

func partitionedParentCatalog(keyDefinition string) *pgdb.DDLCatalog {
	return &pgdb.DDLCatalog{Relations: map[int]*pgdb.DDLRelation{
		0: {
			RequestOrdinal: 0, OID: 20, Schema: "public", Name: "accounts", Kind: "p", Persistence: "p",
			Columns: []pgdb.DDLColumn{
				{AttributeNumber: 1, Name: "tenant_id", TypeName: "int4"},
				{AttributeNumber: 2, Name: "id", TypeName: "int4"},
				{AttributeNumber: 3, Name: "email", TypeName: "text"},
			},
			Partitions: []pgdb.Partition{{KeyDefinition: keyDefinition}},
		},
	}}
}

func wideIndexCatalog() *pgdb.DDLCatalog {
	return &pgdb.DDLCatalog{Relations: map[int]*pgdb.DDLRelation{
		0: {
			RequestOrdinal: 0, OID: 10, Schema: "public", Name: "accounts", Kind: "r",
			Columns: []pgdb.DDLColumn{
				{AttributeNumber: 1, Name: "id", TypeName: "int4"},
				{AttributeNumber: 2, Name: "email", TypeName: "text"},
				{AttributeNumber: 3, Name: "payload", TypeName: "jsonb"},
				{AttributeNumber: 4, Name: "tag", TypeName: "varchar", TypeModifier: 104},
				{AttributeNumber: 5, Name: "code", TypeName: "varchar", TypeModifier: 10000},
				{AttributeNumber: 6, Name: "note", TypeName: "varchar", TypeModifier: 2004},
			},
		},
	}}
}

func matviewCatalog(constraints []pgdb.DDLConstraint) *pgdb.DDLCatalog {
	return &pgdb.DDLCatalog{Relations: map[int]*pgdb.DDLRelation{
		0: {
			RequestOrdinal: 0, OID: 30, Schema: "public", Name: "reports", Kind: "m",
			Constraints: constraints,
		},
	}}
}

func assertNoExecutableAction(t *testing.T, issue *analysis.Issue) {
	t.Helper()
	for _, suggestion := range issue.Suggestions {
		if suggestion != nil && suggestion.Action != nil {
			t.Fatalf("critical rule must not emit an executable action: %#v", suggestion)
		}
	}
}

func containsCJK(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}
