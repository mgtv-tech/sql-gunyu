package optimizer

import (
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestCriticalDDLRulesStayOutOfQueryRegistryAndCoverDedicatedEntry(t *testing.T) {
	want := []string{
		"PG.TRUNCATE_STATEMENT", "PG.DROP_COLUMN", "PG.DROP_TABLE",
		"PG.DROP_DATABASE", "PG.ALTER_COLUMN_TYPE", "PG.DROP_CONSTRAINT",
		"PG.COPY_SERVER_FILE", "PG.COPY_PROGRAM", "PG.VACUUM_FULL_LOCK",
		"PG.SET_LOGGED_UNLOGGED_REWRITE", "PG.TRUNCATE_CASCADE", "PG.DROP_CASCADE",
		"PG.PARTITIONED_INDEX_CONCURRENTLY", "PG.REFRESH_MATVIEW_CONCURRENTLY_INVALID",
		"PG.EXPRESSION_INDEX_VOLATILITY", "PG.INDEX_TUPLE_TOO_WIDE",
		"PG.PARTITION_KEY_MISSING_FROM_UNIQUE", "PG.CREATE_EXTENSION_TRUST_BOUNDARY",
		"PG.SECURITY_DEFINER_UNSAFE_SEARCH_PATH", "PG.UNLOGGED_DURABILITY",
		"PG.CONCURRENT_INDEX_IN_TRANSACTION", "PG.TRANSACTION_LEFT_OPEN",
		"PG.ENUM_VALUE_USED_BEFORE_COMMIT", "PG.RLS_ENABLED_WITHOUT_POLICY",
	}
	seen := map[string]bool{}
	for _, rule := range NewDefaultRegistry().rules {
		seen[rule.Name()] = true
	}
	for _, name := range want {
		if seen[name] {
			t.Fatalf("%s must not be registered on the query path", name)
		}
	}
	statement, err := parser.ParseDDL(`TRUNCATE accounts`)
	if err != nil {
		t.Fatal(err)
	}
	issues := AnalyzeCriticalDDL(statement, nil, "en", nil)
	if findIssueByRule(issues, "PG.TRUNCATE_STATEMENT") == nil {
		t.Fatalf("dedicated AnalyzeCriticalDDL missed TRUNCATE: %#v", issues)
	}
}

func TestCriticalDDLPositiveNegativeBoundaryAndStableFields(t *testing.T) {
	catalog := testDDLCatalog()
	tests := []struct {
		name, sql, rule, clause, table, column string
		ddlCatalog                             *pgdb.DDLCatalog
		want                                   int
	}{
		{name: "truncate", sql: `TRUNCATE public.accounts`, rule: "PG.TRUNCATE_STATEMENT", clause: "TRUNCATE", table: "accounts", want: 1, ddlCatalog: catalog},
		{name: "truncate if catalog missing still fires", sql: `TRUNCATE accounts`, rule: "PG.TRUNCATE_STATEMENT", clause: "TRUNCATE", table: "accounts", want: 1},
		{name: "delete is not truncate", sql: `DELETE FROM accounts`, rule: "PG.TRUNCATE_STATEMENT", want: -1},
		{name: "drop column", sql: `ALTER TABLE accounts DROP COLUMN email`, rule: "PG.DROP_COLUMN", clause: "ALTER TABLE", table: "accounts", column: "email", want: 1, ddlCatalog: catalog},
		{name: "drop column if exists", sql: `ALTER TABLE accounts DROP COLUMN IF EXISTS email`, rule: "PG.DROP_COLUMN", clause: "ALTER TABLE", table: "accounts", column: "email", want: 1, ddlCatalog: catalog},
		{name: "add column negative", sql: `ALTER TABLE accounts ADD COLUMN email text`, rule: "PG.DROP_COLUMN", want: -1},
		{name: "drop table", sql: `DROP TABLE IF EXISTS accounts`, rule: "PG.DROP_TABLE", clause: "DROP TABLE", table: "accounts", want: 1, ddlCatalog: catalog},
		{name: "drop table cascade still diagnostic", sql: `DROP TABLE accounts CASCADE`, rule: "PG.DROP_TABLE", clause: "DROP TABLE", table: "accounts", want: 1, ddlCatalog: catalog},
		{name: "drop database", sql: `DROP DATABASE appdb`, rule: "PG.DROP_DATABASE", clause: "DROP DATABASE", table: "appdb", want: 1, ddlCatalog: catalog},
		{name: "drop database if exists", sql: `DROP DATABASE IF EXISTS appdb`, rule: "PG.DROP_DATABASE", clause: "DROP DATABASE", table: "appdb", want: 1},
		{name: "alter type", sql: `ALTER TABLE accounts ALTER COLUMN amount TYPE numeric`, rule: "PG.ALTER_COLUMN_TYPE", clause: "ALTER TABLE", table: "accounts", column: "amount", want: 1, ddlCatalog: catalog},
		{name: "alter type using", sql: `ALTER TABLE accounts ALTER COLUMN amount TYPE integer USING amount::integer`, rule: "PG.ALTER_COLUMN_TYPE", clause: "ALTER TABLE", table: "accounts", column: "amount", want: 1, ddlCatalog: catalog},
		{name: "alter type unknown catalog still fires", sql: `ALTER TABLE accounts ALTER COLUMN amount TYPE mystery`, rule: "PG.ALTER_COLUMN_TYPE", clause: "ALTER TABLE", table: "accounts", column: "amount", want: 1},
		{name: "drop constraint", sql: `ALTER TABLE accounts DROP CONSTRAINT accounts_pkey`, rule: "PG.DROP_CONSTRAINT", clause: "ALTER TABLE", table: "accounts", want: 1, ddlCatalog: catalog},
		{name: "drop not null", sql: `ALTER TABLE accounts ALTER COLUMN email DROP NOT NULL`, rule: "PG.DROP_CONSTRAINT", clause: "ALTER TABLE", table: "accounts", column: "email", want: 1, ddlCatalog: catalog},
		{name: "set not null negative", sql: `ALTER TABLE accounts ALTER COLUMN email SET NOT NULL`, rule: "PG.DROP_CONSTRAINT", want: -1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := parser.ParseDDL(tc.sql)
			if tc.want < 0 {
				if err == nil {
					issues := AnalyzeCriticalDDL(statement, tc.ddlCatalog, "en", nil)
					if findIssueByRule(issues, tc.rule) != nil {
						t.Fatalf("unexpected issue: %#v", issues)
					}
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
			source := analysis.IssueSourceAST
			if tc.ddlCatalog != nil && tc.rule != "PG.DROP_DATABASE" {
				source = analysis.IssueSourceCombined
			}
			if issue.Rule != tc.rule || issue.Type != strings.TrimPrefix(tc.rule, "PG.") || issue.Severity != analysis.SeverityCritical || issue.Category != "SAFETY" || issue.Clause != tc.clause || issue.Table != tc.table || issue.Column != tc.column || issue.Location == nil || issue.Description.Text == "" || issue.Source != source {
				t.Fatalf("stable fields=%#v want source=%s table=%s column=%s", issue, source, tc.table, tc.column)
			}
			for _, suggestion := range issue.Suggestions {
				if suggestion != nil && suggestion.Action != nil {
					t.Fatalf("critical DDL must not emit an executable action: %#v", suggestion)
				}
			}
			if tc.rule == "PG.TRUNCATE_STATEMENT" && strings.Contains(strings.ToLower(issue.Description.Text), "replace with delete") {
				t.Fatalf("must not recommend DELETE replacement: %#v", issue)
			}
			if tc.rule == "PG.DROP_CONSTRAINT" && strings.Contains(strings.ToLower(issue.Description.Text), "drop index") {
				t.Fatalf("must not mislabel constraint drop as index drop: %q", issue.Description.Text)
			}
			if tc.rule == "PG.ALTER_COLUMN_TYPE" && tc.ddlCatalog == nil && (strings.Contains(strings.ToLower(issue.Description.Text), "will rewrite") || strings.Contains(strings.ToLower(issue.Description.Text), "binary compatible")) {
				t.Fatalf("unknown type must degrade rewrite claims: %q", issue.Description.Text)
			}
			if tc.rule == "PG.DROP_DATABASE" && issue.Schema != "" {
				t.Fatalf("DROP DATABASE must not invent a schema lookup: %#v", issue)
			}
		})
	}
}

func TestCriticalDDLMixedAlterReportsOnlyCriticalCommands(t *testing.T) {
	statement, err := parser.ParseDDL(`ALTER TABLE accounts DROP COLUMN email, ADD COLUMN extra text, ALTER COLUMN amount TYPE numeric, DROP CONSTRAINT accounts_pkey`)
	if err != nil {
		t.Fatal(err)
	}
	issues := AnalyzeCriticalDDL(statement, testDDLCatalog(), "en", nil)
	if findIssueByRule(issues, "PG.DROP_COLUMN") == nil || findIssueByRule(issues, "PG.ALTER_COLUMN_TYPE") == nil || findIssueByRule(issues, "PG.DROP_CONSTRAINT") == nil {
		t.Fatalf("issues=%#v", issues)
	}
	for _, issue := range issues {
		for _, suggestion := range issue.Suggestions {
			if suggestion != nil && suggestion.Action != nil {
				t.Fatalf("action=%#v", suggestion)
			}
		}
	}
}

func TestCriticalDDLDropDatabaseIgnoresCatalogSnapshot(t *testing.T) {
	statement, err := parser.ParseDDL(`DROP DATABASE appdb`)
	if err != nil {
		t.Fatal(err)
	}
	offline := AnalyzeCriticalDDL(statement, nil, "en", nil)
	withCatalog := AnalyzeCriticalDDL(statement, testDDLCatalog(), "en", nil)
	if len(offline) != 1 || len(withCatalog) != 1 || offline[0].Rule != "PG.DROP_DATABASE" || withCatalog[0].Table != "appdb" || withCatalog[0].Source != analysis.IssueSourceAST {
		t.Fatalf("offline=%#v catalog=%#v", offline, withCatalog)
	}
}

func TestCriticalDDLLanguageOverride(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql, rule string
		ddl             *pgdb.DDLCatalog
		forbiddenZH     string
	}{
		{name: "drop table missing catalog", sql: `DROP TABLE accounts`, rule: "PG.DROP_TABLE", forbiddenZH: "Catalog evidence is unavailable"},
		{name: "drop column catalog dependents", sql: `ALTER TABLE accounts DROP COLUMN email`, ddl: testDDLCatalog(), rule: "PG.DROP_COLUMN", forbiddenZH: "The connected catalog found"},
		{name: "alter type unknown coercion", sql: `ALTER TABLE accounts ALTER COLUMN amount TYPE mystery`, rule: "PG.ALTER_COLUMN_TYPE", forbiddenZH: "Binary coercion and rewrite requirements are unknown"},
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
			if tc.forbiddenZH != "" && strings.Contains(chinese.Description.Text, tc.forbiddenZH) {
				t.Fatalf("Chinese retained English catalog/coercion fragment %q: %q", tc.forbiddenZH, chinese.Description.Text)
			}
		})
	}
}

func TestCriticalDDLTruncateOnlyAndCascadeFragments(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	only, err := parser.ParseDDL(`TRUNCATE ONLY public.accounts`)
	if err != nil {
		t.Fatal(err)
	}
	english := findIssueByRule(AnalyzeCriticalDDL(only, nil, "en", catalog), "PG.TRUNCATE_STATEMENT")
	chinese := findIssueByRule(AnalyzeCriticalDDL(only, nil, "zh-CN", catalog), "PG.TRUNCATE_STATEMENT")
	if english == nil || chinese == nil || english.Description.Text == chinese.Description.Text {
		t.Fatalf("ONLY truncate English=%q Chinese=%q", english.Description.Text, chinese.Description.Text)
	}
	if !strings.Contains(english.Description.Text, "ONLY") || !strings.Contains(chinese.Description.Text, "ONLY") {
		t.Fatalf("inheritance/ONLY scope missing: English=%q Chinese=%q", english.Description.Text, chinese.Description.Text)
	}
	if strings.Contains(english.Description.Text, "explicitly uses CASCADE") || strings.Contains(chinese.Description.Text, "显式使用了 CASCADE") {
		t.Fatalf("ONLY without CASCADE leaked cascade fragment: English=%q Chinese=%q", english.Description.Text, chinese.Description.Text)
	}
	for _, suggestion := range english.Suggestions {
		if suggestion != nil && suggestion.Action != nil {
			t.Fatalf("action=%#v", suggestion)
		}
	}

	cascaded, err := parser.ParseDDL(`TRUNCATE accounts CASCADE`)
	if err != nil {
		t.Fatal(err)
	}
	enCascade := findIssueByRule(AnalyzeCriticalDDL(cascaded, nil, "en", catalog), "PG.TRUNCATE_STATEMENT")
	zhCascade := findIssueByRule(AnalyzeCriticalDDL(cascaded, nil, "zh-CN", catalog), "PG.TRUNCATE_STATEMENT")
	if enCascade == nil || zhCascade == nil || enCascade.Description.Text == zhCascade.Description.Text {
		t.Fatalf("CASCADE truncate English=%q Chinese=%q", enCascade.Description.Text, zhCascade.Description.Text)
	}
	if !strings.Contains(enCascade.Description.Text, "explicitly uses CASCADE") {
		t.Fatalf("English cascade fragment missing: %q", enCascade.Description.Text)
	}
	if strings.Contains(zhCascade.Description.Text, "explicitly uses CASCADE") || !strings.Contains(zhCascade.Description.Text, "CASCADE") {
		t.Fatalf("Chinese cascade fragment mixed/missing: %q", zhCascade.Description.Text)
	}
	for _, suggestion := range enCascade.Suggestions {
		if suggestion != nil && suggestion.Action != nil {
			t.Fatalf("action=%#v", suggestion)
		}
	}
}

func TestAnalyzeCriticalDDLNilStatement(t *testing.T) {
	if got := AnalyzeCriticalDDL(nil, nil, "en", nil); len(got) != 0 {
		t.Fatalf("issues=%#v", got)
	}
}

func testDDLCatalog() *pgdb.DDLCatalog {
	return &pgdb.DDLCatalog{Relations: map[int]*pgdb.DDLRelation{
		0: {
			RequestOrdinal: 0, OID: 10, Schema: "public", Name: "accounts", Kind: "r", Persistence: "p", Tuples: 1000, DependentObjects: 2,
			Columns: []pgdb.DDLColumn{
				{AttributeNumber: 1, Name: "email", TypeOID: 25, TypeName: "text", DependentObjects: 1},
				{AttributeNumber: 2, Name: "amount", TypeOID: 1700, TypeName: "numeric", TypeModifier: 655366, DependentObjects: 0},
			},
			Constraints: []pgdb.DDLConstraint{
				{OID: 99, Name: "accounts_pkey", Kind: "p", Columns: []string{"id"}, DependentObjects: 3},
			},
		},
	}}
}

func TestCriticalDDLDropNotNullOmitsColumnDependencies(t *testing.T) {
	statement, err := parser.ParseDDL(`ALTER TABLE accounts ALTER COLUMN email DROP NOT NULL`)
	if err != nil {
		t.Fatal(err)
	}
	catalog := testDDLCatalog()
	catalog.Relations[0].Columns[0].NotNull = true
	catalog.Relations[0].Columns[0].DependentObjects = 99
	catalog.Relations[0].Columns[0].Dependencies = []string{"view reports"}
	issue := findIssueByRule(AnalyzeCriticalDDL(statement, catalog, "en", nil), "PG.DROP_CONSTRAINT")
	if issue == nil {
		t.Fatal("expected DROP NOT NULL")
	}
	if strings.Contains(issue.Description.Text, "view reports") || strings.Contains(issue.Description.Text, "99") {
		t.Fatalf("DROP NOT NULL must not display whole-column dependencies: %q", issue.Description.Text)
	}
}

func TestCriticalDDLForeignKeyDoesNotClaimBackingIndex(t *testing.T) {
	statement, err := parser.ParseDDL(`ALTER TABLE accounts DROP CONSTRAINT accounts_owner_fk`)
	if err != nil {
		t.Fatal(err)
	}
	catalog := testDDLCatalog()
	catalog.Relations[0].Constraints = []pgdb.DDLConstraint{
		{OID: 50, Name: "accounts_owner_fk", Kind: "f", Columns: []string{"owner_id"}, BackingIndex: "accounts_owner_id_idx", DependentObjects: 0},
		{OID: 99, Name: "accounts_pkey", Kind: "p", Columns: []string{"id"}, BackingIndex: "accounts_pkey", DependentObjects: 3, Dependencies: []string{"view reports", "table orders", "index accounts_pkey"}},
	}
	fk := findIssueByRule(AnalyzeCriticalDDL(statement, catalog, "en", nil), "PG.DROP_CONSTRAINT")
	if fk == nil {
		t.Fatal("expected FK drop")
	}
	lower := strings.ToLower(fk.Description.Text)
	if strings.Contains(lower, "backing index") || strings.Contains(fk.Description.Text, "accounts_owner_id_idx") {
		t.Fatalf("FK conindid must not be described as a constraint backing index: %q", fk.Description.Text)
	}

	pkSQL, err := parser.ParseDDL(`ALTER TABLE accounts DROP CONSTRAINT accounts_pkey`)
	if err != nil {
		t.Fatal(err)
	}
	pk := findIssueByRule(AnalyzeCriticalDDL(pkSQL, catalog, "en", nil), "PG.DROP_CONSTRAINT")
	if pk == nil || !strings.Contains(pk.Description.Text, "accounts_pkey") || !strings.Contains(pk.Description.Text, "3") {
		t.Fatalf("PK backing index must appear and affect dependency count: %#v", pk)
	}
}

func TestCriticalDDLQuotedSchemaTableDisplay(t *testing.T) {
	statement, err := parser.ParseDDL(`DROP TABLE "My Schema"."Odd.Name"`)
	if err != nil {
		t.Fatal(err)
	}
	issue := findIssueByRule(AnalyzeCriticalDDL(statement, nil, "en", nil), "PG.DROP_TABLE")
	if issue == nil {
		t.Fatal("expected drop table")
	}
	if !strings.Contains(issue.Description.Text, `"Odd.Name"`) || !strings.Contains(issue.Description.Text, `"My Schema"`) {
		t.Fatalf("quoted display missing: table=%q schema=%q desc=%q", issue.Table, issue.Schema, issue.Description.Text)
	}
}

func TestCriticalDDLSourceEnrichmentConsistent(t *testing.T) {
	sql := `DROP TABLE accounts`
	statement, err := parser.ParseDDL(sql)
	if err != nil {
		t.Fatal(err)
	}
	offline := findIssueByRule(AnalyzeCriticalDDL(statement, nil, "en", nil), "PG.DROP_TABLE")
	combined := findIssueByRule(AnalyzeCriticalDDL(statement, testDDLCatalog(), "en", nil), "PG.DROP_TABLE")
	missing := findIssueByRule(AnalyzeCriticalDDL(statement, &pgdb.DDLCatalog{Relations: map[int]*pgdb.DDLRelation{}}, "en", nil), "PG.DROP_TABLE")
	if offline == nil || offline.Source != analysis.IssueSourceAST {
		t.Fatalf("offline=%#v", offline)
	}
	if combined == nil || combined.Source != analysis.IssueSourceCombined {
		t.Fatalf("combined=%#v", combined)
	}
	if missing == nil || missing.Source != analysis.IssueSourceAST {
		t.Fatalf("missing ordinal must stay AST: %#v", missing)
	}
	dropDB, err := parser.ParseDDL(`DROP DATABASE appdb`)
	if err != nil {
		t.Fatal(err)
	}
	dbIssue := findIssueByRule(AnalyzeCriticalDDL(dropDB, testDDLCatalog(), "en", nil), "PG.DROP_DATABASE")
	if dbIssue == nil || dbIssue.Source != analysis.IssueSourceAST {
		t.Fatalf("DROP DATABASE source=%#v", dbIssue)
	}
}

func TestCriticalDDLRelationHitChildMissingIsCombined(t *testing.T) {
	statement, err := parser.ParseDDL(`ALTER TABLE accounts DROP COLUMN missing_col`)
	if err != nil {
		t.Fatal(err)
	}
	issue := findIssueByRule(AnalyzeCriticalDDL(statement, testDDLCatalog(), "en", nil), "PG.DROP_COLUMN")
	if issue == nil || issue.Source != analysis.IssueSourceCombined {
		t.Fatalf("relation hit with missing column must stay COMBINED: %#v", issue)
	}
	if !strings.Contains(strings.ToLower(issue.Description.Text), "not present") && !strings.Contains(strings.ToLower(issue.Description.Text), "unavailable") {
		t.Fatalf("missing-child description=%q", issue.Description.Text)
	}
}
