package optimizer

import (
	"strings"
	"testing"
	"testing/fstest"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func queryJoinTestContext(t *testing.T, sql string, relations ...*pgdb.Relation) *AnalyzeContext {
	t.Helper()
	statement, err := parser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	metadata := make([]parser.RelationMetadata, 0, len(relations))
	for _, relation := range relations {
		metadata = append(metadata, parser.RelationMetadata{OID: relation.OID, NamespaceOID: relation.NamespaceOID, Schema: relation.Schema, Name: relation.Name})
	}
	bound, err := parser.Bind(statement, metadata, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	return &AnalyzeContext{Statement: statement, Bound: bound, Relations: relations, Language: "en"}
}

func queryJoinRelation(oid uint32, name string, columns []pgdb.Column, indexes ...pgdb.Index) *pgdb.Relation {
	return &pgdb.Relation{OID: oid, NamespaceOID: 1, Schema: "public", Name: name, Columns: columns, Indexes: indexes}
}

func queryJoinColumn(number int16, name, typeName string, typeOID uint32, nullable bool, collationOID uint32, collation string) pgdb.Column {
	return pgdb.Column{AttributeNumber: number, Name: name, TypeName: typeName, TypeOID: typeOID, Nullable: nullable, CollationOID: collationOID, CollationName: collation}
}

func queryJoinUnique(keys []string, opclasses, collations []string, nullsNotDistinct bool) pgdb.Index {
	builtin := make([]bool, len(keys))
	collationOIDs := make([]uint32, len(keys))
	for i := range keys {
		builtin[i] = true
		if i < len(collations) && collations[i] != "" {
			collationOIDs[i] = 100
		}
	}
	return pgdb.Index{
		AccessMethod: "btree", Unique: true, UniqueImmediate: true, Valid: true, Ready: true, Live: true,
		NullsNotDistinct: nullsNotDistinct, KeyColumns: keys, OperatorClasses: opclasses, Collations: collations,
		OperatorClassBuiltinDefault: builtin, CollationOIDs: collationOIDs,
	}
}

func queryJoinIssues(ctx *AnalyzeContext, ruleName string) []*analysis.Issue {
	var selected Rule
	for _, rule := range QueryJoinRules() {
		if rule.Name() == ruleName {
			selected = rule
			break
		}
	}
	if selected == nil {
		panic("query join rule not found: " + ruleName)
	}
	return NewRegistry(selected).Analyze(ctx)
}

func TestOuterJoinFilterRejectsNullsEvidenceAndStableFields(t *testing.T) {
	accounts := queryJoinRelation(10, "accounts", []pgdb.Column{
		queryJoinColumn(1, "id", "int4", 23, false, 0, ""),
	})
	orders := queryJoinRelation(11, "orders", []pgdb.Column{
		queryJoinColumn(1, "account_id", "int4", 23, false, 0, ""),
		queryJoinColumn(2, "state", "text", 25, true, 100, "en_US"),
	})
	for _, tc := range []struct {
		name string
		sql  string
		want int
	}{
		{name: "left nullable side", sql: `SELECT a.id FROM accounts a LEFT JOIN orders o ON o.account_id = a.id WHERE o.state IS NOT NULL`, want: 1},
		{name: "negated is null", sql: `SELECT a.id FROM accounts a LEFT JOIN orders o ON o.account_id = a.id WHERE NOT (o.state IS NULL)`, want: 1},
		{name: "preserved side", sql: `SELECT a.id FROM accounts a LEFT JOIN orders o ON o.account_id = a.id WHERE a.id > 0`},
		{name: "null accepting", sql: `SELECT a.id FROM accounts a LEFT JOIN orders o ON o.account_id = a.id WHERE o.state IS NULL`},
		{name: "mixed or", sql: `SELECT a.id FROM accounts a LEFT JOIN orders o ON o.account_id = a.id WHERE o.state = 'open' OR a.id = 1`},
		{name: "all rejecting or", sql: `SELECT a.id FROM accounts a LEFT JOIN orders o ON o.account_id = a.id WHERE o.state IS NOT NULL OR o.account_id IS NOT NULL`, want: 1},
		{name: "unresolved bare operator", sql: `SELECT a.id FROM accounts a LEFT JOIN orders o ON o.account_id = a.id WHERE o.state = 'open'`},
		{name: "explicit pg catalog operator", sql: `SELECT a.id FROM accounts a LEFT JOIN orders o ON o.account_id = a.id WHERE o.state OPERATOR(pg_catalog.=) 'open'`, want: 1},
		{name: "explicit unsupported signature", sql: `SELECT a.id FROM accounts a LEFT JOIN orders o ON o.account_id = a.id WHERE o.state OPERATOR(pg_catalog.=) 1`},
		{name: "right nullable side", sql: `SELECT o.account_id FROM accounts a RIGHT JOIN orders o ON o.account_id = a.id WHERE a.id IS NOT NULL`, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := queryJoinTestContext(t, tc.sql, accounts, orders)
			issues := queryJoinIssues(ctx, "PG.OUTER_JOIN_FILTER_REJECTS_NULLS")
			if len(issues) != tc.want {
				t.Fatalf("issues=%+v facts=%+v", issues, ctx.Statement.QueryJoinFacts)
			}
			if len(issues) == 1 {
				issue := issues[0]
				if issue.Rule != "PG.OUTER_JOIN_FILTER_REJECTS_NULLS" || issue.Type != "OUTER_JOIN_FILTER_REJECTS_NULLS" || issue.Source != analysis.IssueSourceCombined || issue.Category != "CORRECTNESS" || issue.Severity != analysis.SeverityWarning || issue.Clause != "WHERE" || issue.Location == nil || issue.Location.EndOffset <= issue.Location.StartOffset || issue.Description.Text == "" || len(issue.Suggestions) != 1 || issue.Suggestions[0].Action != nil {
					t.Fatalf("stable fields=%+v", issue)
				}
			}
		})
	}

	ctx := queryJoinTestContext(t, `SELECT a.id FROM accounts a LEFT JOIN orders o ON o.account_id = a.id WHERE o.state = 'open'`, accounts, orders)
	ctx.BuiltinOperatorsVisible = true
	if issues := queryJoinIssues(ctx, "PG.OUTER_JOIN_FILTER_REJECTS_NULLS"); len(issues) != 1 {
		t.Fatalf("proven builtin operator not used: %+v", issues)
	}
	ctx = queryJoinTestContext(t, `SELECT a.id FROM accounts a LEFT JOIN orders o ON o.account_id = a.id WHERE o.state = 1`, accounts, orders)
	ctx.BuiltinOperatorsVisible = true
	if issues := queryJoinIssues(ctx, "PG.OUTER_JOIN_FILTER_REJECTS_NULLS"); len(issues) != 0 {
		t.Fatalf("unsupported mixed builtin signature used: %+v", issues)
	}

	ctx = queryJoinTestContext(t, `SELECT a.id FROM accounts a LEFT JOIN orders o ON o.account_id = a.id WHERE o.state IS NOT NULL`, accounts, orders)
	ctx.Relations = ctx.Relations[:1]
	if issues := queryJoinIssues(ctx, "PG.OUTER_JOIN_FILTER_REJECTS_NULLS"); len(issues) != 0 {
		t.Fatalf("partial catalog proved null rejection: %+v", issues)
	}
	ctx = queryJoinTestContext(t, `SELECT a.id FROM accounts a LEFT JOIN orders o ON o.account_id = a.id WHERE o.state OPERATOR(pg_catalog.=) 'open'`, accounts, orders)
	ctx.Relations[1].Columns[1].TypeOID = 90000
	if issues := queryJoinIssues(ctx, "PG.OUTER_JOIN_FILTER_REJECTS_NULLS"); len(issues) != 0 {
		t.Fatalf("extension operator semantics treated as strict: %+v", issues)
	}
	ctx = queryJoinTestContext(t, `SELECT a.id FROM accounts a FULL JOIN orders o ON o.account_id = a.id WHERE a.id IS NOT NULL`, accounts, orders)
	issues := queryJoinIssues(ctx, "PG.OUTER_JOIN_FILTER_REJECTS_NULLS")
	if len(issues) != 1 || strings.Contains(issues[0].Description.Text, "INNER JOIN") {
		t.Fatalf("FULL join filter message overclaimed equivalence: %+v", issues)
	}
}

func TestNaturalJoinSchemaCouplingRequiresCompleteCatalogAndListsExactKeys(t *testing.T) {
	left := queryJoinRelation(10, "accounts", []pgdb.Column{
		queryJoinColumn(1, "id", "int4", 23, false, 0, ""),
		queryJoinColumn(2, "tenant_id", "int4", 23, false, 0, ""),
		queryJoinColumn(3, "label", "text", 25, true, 100, "en_US"),
	})
	right := queryJoinRelation(11, "profiles", []pgdb.Column{
		queryJoinColumn(1, "tenant_id", "int4", 23, false, 0, ""),
		queryJoinColumn(2, "id", "int4", 23, false, 0, ""),
		queryJoinColumn(3, "bio", "text", 25, true, 100, "en_US"),
	})
	ctx := queryJoinTestContext(t, `SELECT a.id FROM accounts a NATURAL JOIN profiles p`, left, right)
	issues := queryJoinIssues(ctx, "PG.NATURAL_JOIN_SCHEMA_COUPLING")
	if len(issues) != 1 || !strings.Contains(issues[0].Description.Text, "id, tenant_id") || strings.Contains(issues[0].Description.Text, "bio") {
		t.Fatalf("exact natural keys=%+v", issues)
	}
	issue := issues[0]
	if issue.Source != analysis.IssueSourceCombined || issue.Category != "MAINTAINABILITY" || issue.Severity != analysis.SeverityNotice || issue.Clause != "JOIN" || issue.Schema != "public" || issue.Table != "profiles" || issue.Column != "id, tenant_id" || issue.Location == nil || len(issue.Suggestions) != 1 || issue.Suggestions[0].Action != nil {
		t.Fatalf("stable fields=%+v", issue)
	}
	ctx.Relations = ctx.Relations[:1]
	if got := queryJoinIssues(ctx, "PG.NATURAL_JOIN_SCHEMA_COUPLING"); len(got) != 0 {
		t.Fatalf("partial catalog natural keys=%+v", got)
	}
	ctx = queryJoinTestContext(t, `SELECT a.account_key FROM accounts a(account_key, tenant_id, label) NATURAL JOIN profiles p(tenant_id, profile_id, bio)`, left, right)
	if got := queryJoinIssues(ctx, "PG.NATURAL_JOIN_SCHEMA_COUPLING"); len(got) != 0 {
		t.Fatalf("relation alias columns treated as catalog names=%+v", got)
	}
}

func TestUnusedOuterJoinReferenceAndMultiplicityProof(t *testing.T) {
	accounts := queryJoinRelation(10, "accounts", []pgdb.Column{
		queryJoinColumn(1, "id", "int4", 23, false, 0, ""),
	})
	orders := queryJoinRelation(11, "orders", []pgdb.Column{
		queryJoinColumn(1, "account_id", "int4", 23, true, 0, ""),
		queryJoinColumn(2, "state", "text", 25, true, 100, "en_US"),
		queryJoinColumn(3, "other_id", "int4", 23, false, 0, ""),
	})
	baseSQL := `SELECT a.id FROM accounts a LEFT JOIN orders o ON o.account_id = a.id`
	ctx := queryJoinTestContext(t, baseSQL, accounts, orders)
	issues := queryJoinIssues(ctx, "PG.UNUSED_OUTER_JOIN")
	if len(issues) != 1 || !strings.Contains(issues[0].Description.Text, "may multiply") {
		t.Fatalf("unproven review=%+v", issues)
	}
	if issues[0].Severity != analysis.SeverityInfo || issues[0].Clause != "JOIN" || issues[0].Table != "orders" || issues[0].Column != "" || len(issues[0].Suggestions) != 1 || issues[0].Suggestions[0].Action != nil {
		t.Fatalf("stable fields=%+v", issues[0])
	}

	orders.Indexes = []pgdb.Index{queryJoinUnique([]string{"account_id"}, []string{"int4_ops"}, []string{""}, false)}
	ctx = queryJoinTestContext(t, baseSQL, accounts, orders)
	issues = queryJoinIssues(ctx, "PG.UNUSED_OUTER_JOIN")
	if len(issues) != 1 || !strings.Contains(issues[0].Description.Text, "may multiply") {
		t.Fatalf("bare equality without operator precedence proof=%+v", issues)
	}
	ctx = queryJoinTestContext(t, baseSQL, accounts, orders)
	ctx.BuiltinOperatorsVisible = true
	issues = queryJoinIssues(ctx, "PG.UNUSED_OUTER_JOIN")
	if len(issues) != 1 || !strings.Contains(issues[0].Description.Text, "at most one") {
		t.Fatalf("nullable equality uniqueness not recognized=%+v", issues)
	}
	orders.Indexes[0].OperatorClasses = []string{"custom_ops"}
	orders.Indexes[0].OperatorClassBuiltinDefault[0] = false
	ctx = queryJoinTestContext(t, baseSQL, accounts, orders)
	issues = queryJoinIssues(ctx, "PG.UNUSED_OUTER_JOIN")
	if len(issues) != 1 || !strings.Contains(issues[0].Description.Text, "may multiply") {
		t.Fatalf("custom opclass used as proof=%+v", issues)
	}
	orders.Indexes[0].OperatorClasses = []string{"int4_ops"}
	ctx = queryJoinTestContext(t, baseSQL, accounts, orders)
	issues = queryJoinIssues(ctx, "PG.UNUSED_OUTER_JOIN")
	if len(issues) != 1 || !strings.Contains(issues[0].Description.Text, "may multiply") {
		t.Fatalf("same-name non-builtin opclass used as proof=%+v", issues)
	}

	orders.Indexes[0].OperatorClasses = []string{"int4_ops"}
	orders.Indexes[0].OperatorClassBuiltinDefault[0] = true
	ctx = queryJoinTestContext(t, `SELECT a.id FROM accounts a LEFT JOIN orders o ON o.account_id OPERATOR(pg_catalog.=) a.id`, accounts, orders)
	issues = queryJoinIssues(ctx, "PG.UNUSED_OUTER_JOIN")
	if len(issues) != 1 || !strings.Contains(issues[0].Description.Text, "at most one") {
		t.Fatalf("explicit builtin equality not recognized=%+v", issues)
	}
	ctx = queryJoinTestContext(t, `SELECT a.id FROM accounts a LEFT JOIN orders o ON o.account_id = o.other_id`, accounts, orders)
	issues = queryJoinIssues(ctx, "PG.UNUSED_OUTER_JOIN")
	if len(issues) != 1 || !strings.Contains(issues[0].Description.Text, "may multiply") {
		t.Fatalf("same-side equality used as multiplicity proof=%+v", issues)
	}

	ctx = queryJoinTestContext(t, `SELECT a.account_key FROM accounts a(account_key) LEFT JOIN orders o ON o.account_id = a.account_key`, accounts, orders)
	if got := queryJoinIssues(ctx, "PG.UNUSED_OUTER_JOIN"); len(got) != 0 {
		t.Fatalf("relation alias columns used with physical catalog=%+v", got)
	}

	for _, sql := range []string{
		`SELECT a.id, o.state FROM accounts a LEFT JOIN orders o ON o.account_id = a.id`,
		`SELECT a.id FROM accounts a LEFT JOIN orders o ON o.account_id = a.id WHERE o.state IS NULL`,
		`SELECT * FROM accounts a LEFT JOIN orders o ON o.account_id = a.id`,
		`SELECT o FROM accounts a LEFT JOIN orders o ON o.account_id = a.id`,
		`SELECT a.id FROM accounts a LEFT JOIN orders o ON o.account_id = a.id FOR UPDATE`,
	} {
		ctx = queryJoinTestContext(t, sql, accounts, orders)
		if got := queryJoinIssues(ctx, "PG.UNUSED_OUTER_JOIN"); len(got) != 0 {
			t.Fatalf("referenced relation reported for %q: %+v", sql, got)
		}
	}
}

func TestLimitOrderNotUniqueNullableCompositeAndCatalogBoundaries(t *testing.T) {
	columns := []pgdb.Column{
		queryJoinColumn(1, "id", "int4", 23, false, 0, ""),
		queryJoinColumn(2, "tenant_id", "int4", 23, false, 0, ""),
		queryJoinColumn(3, "code", "text", 25, true, 100, "en_US"),
	}
	base := queryJoinRelation(10, "items", columns)
	for _, tc := range []struct {
		name    string
		sql     string
		indexes []pgdb.Index
		want    int
	}{
		{name: "no unique order", sql: `SELECT id FROM items ORDER BY tenant_id LIMIT 10`, want: 1},
		{name: "nonnull unique", sql: `SELECT id FROM items ORDER BY id LIMIT 10`, indexes: []pgdb.Index{queryJoinUnique([]string{"id"}, []string{"int4_ops"}, []string{""}, false)}},
		{name: "nullable unique has peers", sql: `SELECT id FROM items ORDER BY code LIMIT 10`, indexes: []pgdb.Index{queryJoinUnique([]string{"code"}, []string{"text_ops"}, []string{"en_US"}, false)}, want: 1},
		{name: "nulls not distinct", sql: `SELECT id FROM items ORDER BY code LIMIT 10`, indexes: []pgdb.Index{queryJoinUnique([]string{"code"}, []string{"text_ops"}, []string{"en_US"}, true)}},
		{name: "composite covered", sql: `SELECT id FROM items ORDER BY tenant_id, code LIMIT 10`, indexes: []pgdb.Index{queryJoinUnique([]string{"tenant_id", "code"}, []string{"int4_ops", "text_ops"}, []string{"", "en_US"}, true)}},
		{name: "composite incomplete", sql: `SELECT id FROM items ORDER BY tenant_id LIMIT 10`, indexes: []pgdb.Index{queryJoinUnique([]string{"tenant_id", "code"}, []string{"int4_ops", "text_ops"}, []string{"", "en_US"}, true)}, want: 1},
		{name: "custom ordering expression suppressed", sql: `SELECT id FROM items ORDER BY lower(code) LIMIT 10`},
		{name: "sort using suppressed", sql: `SELECT id FROM items ORDER BY code USING > LIMIT 10`},
		{name: "limit all is not pagination", sql: `SELECT id FROM items ORDER BY tenant_id LIMIT ALL`},
		{name: "limit zero has no page", sql: `SELECT id FROM items ORDER BY tenant_id LIMIT 0`},
		{name: "distinct output shape suppressed", sql: `SELECT DISTINCT tenant_id, id FROM items ORDER BY tenant_id LIMIT 10`},
		{name: "SRF output shape suppressed", sql: `SELECT id, generate_series(1, 2) FROM items ORDER BY id LIMIT 10`, indexes: []pgdb.Index{queryJoinUnique([]string{"id"}, []string{"int4_ops"}, []string{""}, false)}},
		{name: "global aggregate output suppressed", sql: `SELECT count(*) FROM items ORDER BY count(*) LIMIT 10`},
		{name: "different collation cannot prove", sql: `SELECT id FROM items ORDER BY code LIMIT 10`, indexes: []pgdb.Index{queryJoinUnique([]string{"code"}, []string{"text_ops"}, []string{"C"}, true)}, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			relation := *base
			relation.Columns = append([]pgdb.Column(nil), base.Columns...)
			relation.Indexes = append([]pgdb.Index(nil), tc.indexes...)
			ctx := queryJoinTestContext(t, tc.sql, &relation)
			issues := queryJoinIssues(ctx, "PG.LIMIT_ORDER_NOT_UNIQUE")
			if len(issues) != tc.want {
				t.Fatalf("issues=%+v facts=%+v", issues, ctx.Statement.QueryJoinFacts)
			}
			if len(issues) == 1 && (issues[0].Source != analysis.IssueSourceCombined || issues[0].Severity != analysis.SeverityWarning || issues[0].Category != "CORRECTNESS" || issues[0].Clause != "ORDER_BY" || len(issues[0].Suggestions) != 1 || issues[0].Suggestions[0].Action != nil) {
				t.Fatalf("stable fields=%+v", issues[0])
			}
		})
	}
	ctx := queryJoinTestContext(t, `SELECT id FROM items ORDER BY tenant_id LIMIT 10`, base)
	ctx.Relations = nil
	if got := queryJoinIssues(ctx, "PG.LIMIT_ORDER_NOT_UNIQUE"); len(got) != 0 {
		t.Fatalf("missing catalog inferred nonunique=%+v", got)
	}

	custom := *base
	custom.Indexes = []pgdb.Index{queryJoinUnique([]string{"id"}, []string{"custom_ops"}, []string{""}, false)}
	custom.Indexes[0].OperatorClassBuiltinDefault[0] = false
	ctx = queryJoinTestContext(t, `SELECT id FROM items ORDER BY id LIMIT 10`, &custom)
	if got := queryJoinIssues(ctx, "PG.LIMIT_ORDER_NOT_UNIQUE"); len(got) != 1 {
		t.Fatalf("custom opclass proved ordering uniqueness=%+v", got)
	}
	sameNameCustom := *base
	sameNameCustom.Indexes = []pgdb.Index{queryJoinUnique([]string{"id"}, []string{"int4_ops"}, []string{""}, false)}
	sameNameCustom.Indexes[0].OperatorClassBuiltinDefault[0] = false
	ctx = queryJoinTestContext(t, `SELECT id FROM items ORDER BY id LIMIT 10`, &sameNameCustom)
	if got := queryJoinIssues(ctx, "PG.LIMIT_ORDER_NOT_UNIQUE"); len(got) != 1 {
		t.Fatalf("same-name custom opclass proved ordering uniqueness=%+v", got)
	}
	collationCollision := *base
	collationCollision.Indexes = []pgdb.Index{queryJoinUnique([]string{"code"}, []string{"text_ops"}, []string{"en_US"}, true)}
	collationCollision.Indexes[0].CollationOIDs[0] = 101
	ctx = queryJoinTestContext(t, `SELECT id FROM items ORDER BY code LIMIT 10`, &collationCollision)
	if got := queryJoinIssues(ctx, "PG.LIMIT_ORDER_NOT_UNIQUE"); len(got) != 1 {
		t.Fatalf("same-name different collation OID proved uniqueness=%+v", got)
	}

	left := queryJoinRelation(20, "left_items", []pgdb.Column{queryJoinColumn(1, "id", "int4", 23, false, 0, "")}, queryJoinUnique([]string{"id"}, []string{"int4_ops"}, []string{""}, false))
	right := queryJoinRelation(21, "right_items", []pgdb.Column{queryJoinColumn(1, "id", "int4", 23, false, 0, "")}, queryJoinUnique([]string{"id"}, []string{"int4_ops"}, []string{""}, false))
	ctx = queryJoinTestContext(t, `SELECT l.id FROM left_items l JOIN right_items r ON r.id = l.id ORDER BY l.id LIMIT 10`, left, right)
	if got := queryJoinIssues(ctx, "PG.LIMIT_ORDER_NOT_UNIQUE"); len(got) != 1 {
		t.Fatalf("one relation identity ignored join multiplicity=%+v", got)
	}
	ctx = queryJoinTestContext(t, `SELECT l.id FROM left_items l JOIN right_items r ON r.id = l.id ORDER BY l.id, r.id LIMIT 10`, left, right)
	if got := queryJoinIssues(ctx, "PG.LIMIT_ORDER_NOT_UNIQUE"); len(got) != 0 {
		t.Fatalf("complete joined row identity not proved=%+v", got)
	}
}

func TestLimitOrderNotUniqueKeepsNestedQueryScope(t *testing.T) {
	accounts := queryJoinRelation(10, "accounts", []pgdb.Column{queryJoinColumn(1, "id", "int4", 23, false, 0, "")})
	items := queryJoinRelation(11, "items", []pgdb.Column{
		queryJoinColumn(1, "id", "int4", 23, false, 0, ""),
		queryJoinColumn(2, "tenant_id", "int4", 23, false, 0, ""),
	})
	ctx := queryJoinTestContext(t, `SELECT a.id FROM accounts a WHERE EXISTS (SELECT 1 FROM items i ORDER BY i.tenant_id LIMIT 10)`, accounts, items)
	issues := queryJoinIssues(ctx, "PG.LIMIT_ORDER_NOT_UNIQUE")
	if len(issues) != 1 || issues[0].Table != "items" || issues[0].Column != "tenant_id" || issues[0].Location == nil || ctx.Statement.SQL[issues[0].Location.StartOffset:issues[0].Location.EndOffset] != "i.tenant_id" {
		t.Fatalf("nested scope issue=%+v facts=%+v", issues, ctx.Statement.QueryJoinFacts)
	}
}

func TestRedundantDistinctProofIsSingleRelationAndNullSafe(t *testing.T) {
	columns := []pgdb.Column{
		queryJoinColumn(1, "id", "int4", 23, false, 0, ""),
		queryJoinColumn(2, "code", "text", 25, true, 100, "en_US"),
	}
	for _, tc := range []struct {
		name    string
		sql     string
		indexes []pgdb.Index
		want    int
	}{
		{name: "projected primary identity", sql: `SELECT DISTINCT id FROM items`, indexes: []pgdb.Index{queryJoinUnique([]string{"id"}, []string{"int4_ops"}, []string{""}, false)}, want: 1},
		{name: "identity plus expression skipped", sql: `SELECT DISTINCT id, lower(code) FROM items`, indexes: []pgdb.Index{queryJoinUnique([]string{"id"}, []string{"int4_ops"}, []string{""}, false)}},
		{name: "identity plus SRF skipped", sql: `SELECT DISTINCT id, generate_series(1, 2) FROM items`, indexes: []pgdb.Index{queryJoinUnique([]string{"id"}, []string{"int4_ops"}, []string{""}, false)}},
		{name: "star includes identity", sql: `SELECT DISTINCT * FROM items`, indexes: []pgdb.Index{queryJoinUnique([]string{"id"}, []string{"int4_ops"}, []string{""}, false)}, want: 1},
		{name: "identity not projected", sql: `SELECT DISTINCT code FROM items`, indexes: []pgdb.Index{queryJoinUnique([]string{"id"}, []string{"int4_ops"}, []string{""}, false)}},
		{name: "nullable unique", sql: `SELECT DISTINCT code FROM items`, indexes: []pgdb.Index{queryJoinUnique([]string{"code"}, []string{"text_ops"}, []string{"en_US"}, false)}},
		{name: "nullable nulls not distinct", sql: `SELECT DISTINCT code FROM items`, indexes: []pgdb.Index{queryJoinUnique([]string{"code"}, []string{"text_ops"}, []string{"en_US"}, true)}, want: 1},
		{name: "distinct on excluded", sql: `SELECT DISTINCT ON (id) id FROM items ORDER BY id`, indexes: []pgdb.Index{queryJoinUnique([]string{"id"}, []string{"int4_ops"}, []string{""}, false)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			relation := queryJoinRelation(10, "items", append([]pgdb.Column(nil), columns...), tc.indexes...)
			ctx := queryJoinTestContext(t, tc.sql, relation)
			issues := queryJoinIssues(ctx, "PG.REDUNDANT_DISTINCT")
			if len(issues) != tc.want {
				t.Fatalf("issues=%+v facts=%+v", issues, ctx.Statement.QueryJoinFacts)
			}
			if len(issues) == 1 && (issues[0].Severity != analysis.SeverityInfo || issues[0].Clause != "SELECT" || issues[0].Source != analysis.IssueSourceCombined || len(issues[0].Suggestions) != 1 || issues[0].Suggestions[0].Action != nil) {
				t.Fatalf("stable fields=%+v", issues[0])
			}
		})
	}

	items := queryJoinRelation(10, "items", columns, queryJoinUnique([]string{"id"}, []string{"int4_ops"}, []string{""}, false))
	tags := queryJoinRelation(11, "tags", []pgdb.Column{queryJoinColumn(1, "item_id", "int4", 23, false, 0, "")})
	ctx := queryJoinTestContext(t, `SELECT DISTINCT i.id FROM items i JOIN tags t ON t.item_id = i.id`, items, tags)
	if got := queryJoinIssues(ctx, "PG.REDUNDANT_DISTINCT"); len(got) != 0 {
		t.Fatalf("join amplification ignored=%+v", got)
	}
}

func TestQueryJoinRulesTolerateMissingContexts(t *testing.T) {
	for _, rule := range QueryJoinRules() {
		if issues := rule.Analyze(nil); len(issues) != 0 {
			t.Fatalf("%s nil context issues=%+v", rule.Name(), issues)
		}
		if issues := rule.Analyze(&AnalyzeContext{}); len(issues) != 0 {
			t.Fatalf("%s empty context issues=%+v", rule.Name(), issues)
		}
		if issues := rule.Analyze(&AnalyzeContext{Statement: &parser.Statement{}}); len(issues) != 0 {
			t.Fatalf("%s empty statement issues=%+v", rule.Name(), issues)
		}
	}
}

func TestQueryJoinUniqueImmediateProofBoundaries(t *testing.T) {
	for _, immediate := range []bool{true, false} {
		items := queryJoinRelation(10, "items", []pgdb.Column{queryJoinColumn(1, "id", "int4", 23, false, 0, "")}, queryJoinUnique([]string{"id"}, []string{"int4_ops"}, []string{""}, false))
		items.Indexes[0].UniqueImmediate = immediate
		ctx := queryJoinTestContext(t, `SELECT DISTINCT id FROM items`, items)
		if got := queryJoinIssues(ctx, "PG.REDUNDANT_DISTINCT"); (len(got) == 1) != immediate {
			t.Fatalf("DISTINCT immediate=%v issues=%+v", immediate, got)
		}
		ctx = queryJoinTestContext(t, `SELECT id FROM items ORDER BY id LIMIT 10`, items)
		if got := queryJoinIssues(ctx, "PG.LIMIT_ORDER_NOT_UNIQUE"); (len(got) == 0) != immediate {
			t.Fatalf("pagination immediate=%v issues=%+v", immediate, got)
		}
		ctx = queryJoinTestContext(t, `SELECT a.id FROM items a LEFT JOIN items b ON a.id OPERATOR(pg_catalog.=) b.id`, items)
		got := queryJoinIssues(ctx, "PG.UNUSED_OUTER_JOIN")
		if len(got) != 1 || strings.Contains(got[0].Description.Text, "at most one") != immediate {
			t.Fatalf("outer join immediate=%v issues=%+v", immediate, got)
		}
	}
}

func TestOuterJoinFilterRejectsNullsRequiresEveryORBranchProof(t *testing.T) {
	left := queryJoinRelation(10, "l", []pgdb.Column{queryJoinColumn(1, "id", "int4", 23, false, 0, ""), queryJoinColumn(2, "left_only", "int4", 23, false, 0, "")})
	right := queryJoinRelation(11, "r", []pgdb.Column{queryJoinColumn(1, "id", "int4", 23, false, 0, ""), queryJoinColumn(2, "right_only", "text", 25, true, 100, "en_US")})
	for _, predicate := range []string{
		`right_only IS NOT NULL OR left_only IS NOT NULL`,
		`left_only IS NOT NULL OR right_only IS NOT NULL`,
		`r.right_only = 'x' OR r.right_only = 1`,
		`r.right_only = 1 OR r.right_only = 'x'`,
		`r.right_only = 'x' OR l.left_only = 1`,
	} {
		ctx := queryJoinTestContext(t, `SELECT l.id FROM l LEFT JOIN r ON l.id=r.id WHERE `+predicate, left, right)
		ctx.BuiltinOperatorsVisible = true
		if got := queryJoinIssues(ctx, "PG.OUTER_JOIN_FILTER_REJECTS_NULLS"); len(got) != 0 {
			t.Fatalf("predicate %s: %+v", predicate, got)
		}
	}
}

func TestRedundantDistinctSkipsRepeatedGroupingSets(t *testing.T) {
	items := queryJoinRelation(10, "items", []pgdb.Column{queryJoinColumn(1, "id", "int4", 23, false, 0, "")}, queryJoinUnique([]string{"id"}, []string{"int4_ops"}, []string{""}, false))
	ctx := queryJoinTestContext(t, `SELECT DISTINCT id FROM items GROUP BY GROUPING SETS ((id), (id))`, items)
	if got := queryJoinIssues(ctx, "PG.REDUNDANT_DISTINCT"); len(got) != 0 {
		t.Fatalf("duplicate grouping set rows ignored: %+v", got)
	}
}

func TestQueryJoinInheritedRowsCannotUseParentUniqueIndex(t *testing.T) {
	items := queryJoinRelation(10, "items", []pgdb.Column{queryJoinColumn(1, "id", "int4", 23, false, 0, "")}, queryJoinUnique([]string{"id"}, []string{"int4_ops"}, []string{""}, false))
	items.HasSubclasses = true
	ctx := queryJoinTestContext(t, `SELECT DISTINCT id FROM items`, items)
	if got := queryJoinIssues(ctx, "PG.REDUNDANT_DISTINCT"); len(got) != 0 {
		t.Fatalf("parent key proved inherited DISTINCT: %+v", got)
	}
	ctx = queryJoinTestContext(t, `SELECT id FROM items ORDER BY id LIMIT 10`, items)
	if got := queryJoinIssues(ctx, "PG.LIMIT_ORDER_NOT_UNIQUE"); len(got) != 1 {
		t.Fatalf("parent key proved inherited pagination: %+v", got)
	}
	ctx = queryJoinTestContext(t, `SELECT a.id FROM items a LEFT JOIN items b ON a.id OPERATOR(pg_catalog.=) b.id`, items)
	if got := queryJoinIssues(ctx, "PG.UNUSED_OUTER_JOIN"); len(got) != 1 || !strings.Contains(got[0].Description.Text, "may multiply") {
		t.Fatalf("parent key proved inherited join multiplicity: %+v", got)
	}
}

func TestUnusedOuterJoinExternalReferenceBoundaries(t *testing.T) {
	items := queryJoinRelation(10, "items", []pgdb.Column{queryJoinColumn(1, "id", "int4", 23, false, 0, "")}, queryJoinUnique([]string{"id"}, []string{"int4_ops"}, []string{""}, false))
	for _, sql := range []string{
		`SELECT a.id, (SELECT b.id) FROM items a LEFT JOIN items b ON a.id=b.id`,
		`SELECT a.id FROM items a LEFT JOIN items b ON a.id=b.id WHERE EXISTS (SELECT 1 WHERE b.id IS NULL)`,
		`SELECT DISTINCT ON (b.id) a.id FROM items a LEFT JOIN items b ON a.id=b.id`,
		`SELECT a.id, row_number() OVER w FROM items a LEFT JOIN items b ON a.id=b.id WINDOW w AS (ORDER BY b.id)`,
		`SELECT a.id FROM items a LEFT JOIN items b ON a.id=b.id LEFT JOIN items c ON c.id=b.id`,
	} {
		ctx := queryJoinTestContext(t, sql, items)
		for _, issue := range queryJoinIssues(ctx, "PG.UNUSED_OUTER_JOIN") {
			if issue.Location != nil && issue.Location.StartOffset == strings.Index(sql, "items b") {
				t.Fatalf("referenced b considered unused in %q: %+v", sql, issue)
			}
		}
	}
}

func TestLimitOrderNotUniqueOutputAliasDoesNotBindBaseKey(t *testing.T) {
	items := queryJoinRelation(10, "items", []pgdb.Column{queryJoinColumn(1, "id", "int4", 23, false, 0, ""), queryJoinColumn(2, "value", "int4", 23, false, 0, "")}, queryJoinUnique([]string{"id"}, []string{"int4_ops"}, []string{""}, false))
	ctx := queryJoinTestContext(t, `SELECT value AS id FROM items ORDER BY id LIMIT 10`, items)
	for _, fact := range ctx.Statement.QueryJoinFacts {
		if fact.Kind == parser.QueryJoinLimitOrder && fact.ExpressionsComplete {
			t.Fatalf("output alias treated as base identity: %+v", fact)
		}
	}
	if got := queryJoinIssues(ctx, "PG.LIMIT_ORDER_NOT_UNIQUE"); len(got) != 0 {
		t.Fatalf("unresolved output-alias order reported: %+v", got)
	}
}

func TestRedundantDistinctBuiltinBPCharOperatorClass(t *testing.T) {
	items := queryJoinRelation(10, "items", []pgdb.Column{queryJoinColumn(1, "code", "bpchar", 1042, false, 100, "en_US")}, queryJoinUnique([]string{"code"}, []string{"bpchar_ops"}, []string{"en_US"}, false))
	ctx := queryJoinTestContext(t, `SELECT DISTINCT code FROM items`, items)
	if got := queryJoinIssues(ctx, "PG.REDUNDANT_DISTINCT"); len(got) != 1 {
		t.Fatalf("builtin bpchar key not recognized: %+v", got)
	}
	items.Indexes[0].OperatorClasses[0] = "text_ops"
	if got := queryJoinIssues(ctx, "PG.REDUNDANT_DISTINCT"); len(got) != 0 {
		t.Fatalf("bpchar treated as text semantics: %+v", got)
	}
}

func TestQueryJoinMessagesHaveChineseTranslations(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	messages := []*goi18n.Message{
		outerJoinFilterRejectsNullsDescriptionMessage, outerJoinFilterRejectsNullsSummaryMessage, outerJoinFilterRejectsNullsReasonMessage,
		naturalJoinSchemaCouplingDescriptionMessage, naturalJoinSchemaCouplingSummaryMessage, naturalJoinSchemaCouplingReasonMessage,
		unusedOuterJoinUnprovenDescriptionMessage, unusedOuterJoinProvenDescriptionMessage, unusedOuterJoinSummaryMessage, unusedOuterJoinReasonMessage,
		limitOrderNotUniqueDescriptionMessage, limitOrderNotUniqueSummaryMessage, limitOrderNotUniqueReasonMessage,
		redundantDistinctDescriptionMessage, redundantDistinctSummaryMessage, redundantDistinctReasonMessage,
	}
	data := map[string]any{"Column": "id", "Table": "items", "JoinType": "LEFT", "Keys": "id"}
	for _, message := range messages {
		en := localize(catalog, "en", message, data)
		zh := localize(catalog, "zh-CN", message, data)
		if en == "" || zh == "" || en == zh || strings.Contains(en, "{{") || strings.Contains(zh, "{{") {
			t.Fatalf("%s English=%q Chinese=%q", message.ID, en, zh)
		}
	}
}

func TestQueryJoinMessagesRespectChineseCatalog(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	translations := `
[PGOuterJoinFilterRejectsNullsDescription]
other = "中文外连接 {{.Column}}"
[PGOuterJoinFilterRejectsNullsSummary]
other = "中文复核连接"
[PGOuterJoinFilterRejectsNullsReason]
other = "中文空值扩展"
`
	if err := catalog.LoadTranslateFileFS(fstest.MapFS{"zh.toml": {Data: []byte(translations)}}, "zh.toml"); err != nil {
		t.Fatal(err)
	}
	accounts := queryJoinRelation(10, "accounts", []pgdb.Column{queryJoinColumn(1, "id", "int4", 23, false, 0, "")})
	orders := queryJoinRelation(11, "orders", []pgdb.Column{
		queryJoinColumn(1, "account_id", "int4", 23, false, 0, ""), queryJoinColumn(2, "state", "text", 25, true, 100, "en_US"),
	})
	ctx := queryJoinTestContext(t, `SELECT a.id FROM accounts a LEFT JOIN orders o ON o.account_id = a.id WHERE o.state IS NOT NULL`, accounts, orders)
	ctx.Catalog, ctx.Language = catalog, "zh-CN"
	issues := queryJoinIssues(ctx, "PG.OUTER_JOIN_FILTER_REJECTS_NULLS")
	if len(issues) != 1 || !strings.Contains(issues[0].Description.Text, "中文外连接") || issues[0].Suggestions[0].Summary != "中文复核连接" || issues[0].Suggestions[0].Reason != "中文空值扩展" {
		t.Fatalf("translated issue=%+v", issues)
	}
}
