package optimizer

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func queryDMLRule(t *testing.T, name string) Rule {
	t.Helper()
	for _, rule := range QueryDMLRules() {
		if rule.Name() == name {
			return rule
		}
	}
	t.Fatalf("missing rule %s", name)
	return nil
}

func queryDMLContext(t *testing.T, sql string) *AnalyzeContext {
	t.Helper()
	statement, err := parser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	identities := []parser.RelationMetadata{
		{OID: 10, NamespaceOID: 20, Schema: "public", Name: "events"},
		{OID: 11, NamespaceOID: 20, Schema: "public", Name: "archive"},
	}
	bound, err := parser.Bind(statement, identities, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	return &AnalyzeContext{
		Statement: statement, Bound: bound, Language: "en", BuiltinOperatorsVisible: true,
		Relations: []*pgdb.Relation{
			{
				OID: 10, NamespaceOID: 20, Schema: "public", Name: "events", Kind: "r",
				Columns: []pgdb.Column{
					{AttributeNumber: 1, Name: "id", TypeOID: 23, Nullable: false},
					{AttributeNumber: 2, Name: "tenant_id", TypeOID: 23, Nullable: false},
					{AttributeNumber: 3, Name: "payload", TypeOID: 25, Nullable: true},
				},
				Indexes: []pgdb.Index{
					{Name: "events_pkey", Primary: true, Unique: true, Valid: true, Ready: true, Live: true, KeyColumns: []string{"id"}},
					{Name: "events_tenant_idx", Valid: true, Ready: true, Live: true, KeyColumns: []string{"tenant_id"}},
				},
			},
			{OID: 11, NamespaceOID: 20, Schema: "public", Name: "archive", Kind: "r", Columns: []pgdb.Column{{AttributeNumber: 1, Name: "id", TypeOID: 23}}},
		},
	}
}

func TestQueryDMLASTRulesPositiveNegativeAndStableFields(t *testing.T) {
	tests := []struct {
		name, sql, rule, clause string
		want                    int
		source                  analysis.IssueSource
	}{
		{name: "row number without order", sql: `SELECT row_number() OVER () FROM events`, rule: "PG.WINDOW_ORDER_REQUIRED", clause: "SELECT", want: 1},
		{name: "row number with order", sql: `SELECT row_number() OVER (ORDER BY id) FROM events`, rule: "PG.WINDOW_ORDER_REQUIRED", want: 0},
		{name: "named window supplies order", sql: `SELECT rank() OVER w FROM events WINDOW w AS (ORDER BY id)`, rule: "PG.WINDOW_ORDER_REQUIRED", want: 0},
		{name: "last_value default frame", sql: `SELECT last_value(id) OVER (ORDER BY id) FROM events`, rule: "PG.WINDOW_FRAME_SURPRISE", clause: "SELECT", want: 1},
		{name: "last_value explicit frame", sql: `SELECT last_value(id) OVER (ORDER BY id ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING) FROM events`, rule: "PG.WINDOW_FRAME_SURPRISE", want: 0},
		{name: "rank default frame not surprise", sql: `SELECT rank() OVER (ORDER BY id) FROM events`, rule: "PG.WINDOW_FRAME_SURPRISE", want: 0},
		{name: "data modifying cte", sql: `WITH gone AS (DELETE FROM events RETURNING id) SELECT * FROM gone`, rule: "PG.DATA_MODIFYING_CTE", clause: "WITH", want: 1},
		{name: "read cte", sql: `WITH recent AS (SELECT id FROM events) SELECT * FROM recent`, rule: "PG.DATA_MODIFYING_CTE", want: 0},
		{name: "random filter", sql: `SELECT id FROM events WHERE random() < 0.1`, rule: "PG.VOLATILE_FUNCTION_FILTER", clause: "WHERE", want: 1},
		{name: "now is stable", sql: `SELECT id FROM events WHERE now() > now()`, rule: "PG.VOLATILE_FUNCTION_FILTER", want: 0},
		{name: "random projection", sql: `SELECT random() FROM events`, rule: "PG.VOLATILE_FUNCTION_FILTER", want: 0},
		{name: "ctid where", sql: `SELECT id FROM events WHERE ctid = '(0,1)'`, rule: "PG.CTID_REFERENCE", clause: "WHERE", want: 1},
		{name: "ordinary id", sql: `SELECT id FROM events WHERE id = 1`, rule: "PG.CTID_REFERENCE", want: 0},
		{name: "update primary key", sql: `UPDATE events SET id = 2 WHERE tenant_id = 1`, rule: "PG.UPDATE_KEY_COLUMN", clause: "SET", want: 1, source: analysis.IssueSourceCombined},
		{name: "update non-key", sql: `UPDATE events SET payload = 'x' WHERE id = 1`, rule: "PG.UPDATE_KEY_COLUMN", want: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := queryDMLContext(t, tc.sql)
			rule := queryDMLRule(t, tc.rule)
			issues := NewRegistry(rule).Analyze(ctx)
			if len(issues) != tc.want {
				t.Fatalf("issues=%#v facts=%#v", issues, ctx.Statement.QueryDMLFacts)
			}
			for _, issue := range issues {
				source := tc.source
				if source == "" {
					source = analysis.IssueSourceAST
				}
				assertQueryDMLIssue(t, rule, issue, tc.clause, source)
			}
		})
	}
}

func TestQueryDMLCombinedRulesNeedPlanEvidence(t *testing.T) {
	tests := []struct {
		name, sql, rule, plan string
		want                  int
		clause                string
		source                analysis.IssueSource
	}{
		{
			name: "large window input", rule: "PG.WINDOW_PARTITION_TOO_LARGE", clause: "WINDOW", source: analysis.IssueSourceCombined,
			sql:  `SELECT row_number() OVER (ORDER BY id) FROM events`,
			plan: `{"Node Type":"WindowAgg","Plan Rows":10,"Plans":[{"Node Type":"Sort","Plan Rows":10000}]}`,
			want: 1,
		},
		{
			name: "window input below threshold", rule: "PG.WINDOW_PARTITION_TOO_LARGE",
			sql:  `SELECT row_number() OVER (ORDER BY id) FROM events`,
			plan: `{"Node Type":"WindowAgg","Plan Rows":10,"Plans":[{"Node Type":"Sort","Plan Rows":9999}]}`,
		},
		{
			name: "no windowagg", rule: "PG.WINDOW_PARTITION_TOO_LARGE",
			sql:  `SELECT row_number() OVER (ORDER BY id) FROM events`,
			plan: `{"Node Type":"Seq Scan","Relation Name":"events","Plan Rows":10000}`,
		},
		{
			name: "lateral nested loop seq scan", rule: "PG.LATERAL_HIGH_FREQUENCY", clause: "FROM", source: analysis.IssueSourceCombined,
			sql:  `SELECT e.id FROM events e CROSS JOIN LATERAL (SELECT 1) s`,
			plan: `{"Node Type":"Nested Loop","Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Relation Name":"events","Alias":"e","Plan Rows":1000},{"Node Type":"Subquery Scan","Parent Relationship":"Inner","Alias":"s","Plan Rows":1}]}`,
			want: 1,
		},
		{
			name: "lateral index lookup", rule: "PG.LATERAL_HIGH_FREQUENCY",
			sql:  `SELECT e.id FROM events e CROSS JOIN LATERAL (SELECT 1) s`,
			plan: `{"Node Type":"Nested Loop","Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Relation Name":"events","Alias":"e","Plan Rows":1000},{"Node Type":"Index Scan","Parent Relationship":"Inner","Alias":"s","Plan Rows":1}]}`,
		},
		{
			name: "hash join not nested loop", rule: "PG.LATERAL_HIGH_FREQUENCY",
			sql:  `SELECT e.id FROM events e CROSS JOIN LATERAL (SELECT 1) s`,
			plan: `{"Node Type":"Hash Join","Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Plan Rows":10000},{"Node Type":"Hash","Parent Relationship":"Inner","Plan Rows":1}]}`,
		},
		{
			name: "reused materialized with filter", rule: "PG.REUSED_MATERIALIZED_CTE", clause: "WITH", source: analysis.IssueSourceCombined,
			sql:  `WITH recent AS MATERIALIZED (SELECT id FROM events) SELECT r1.id FROM recent r1 JOIN recent r2 ON r1.id = r2.id`,
			plan: `{"Node Type":"Nested Loop","Plans":[{"Node Type":"CTE Scan","CTE Name":"recent","Alias":"r1","Plan Rows":10,"Filter":"(id > 0)"},{"Node Type":"CTE Scan","CTE Name":"recent","Alias":"r2","Plan Rows":10}]}`,
			want: 1,
		},
		{
			name: "reused materialized without filter", rule: "PG.REUSED_MATERIALIZED_CTE",
			sql:  `WITH recent AS MATERIALIZED (SELECT id FROM events) SELECT r1.id FROM recent r1 JOIN recent r2 ON r1.id = r2.id`,
			plan: `{"Node Type":"Nested Loop","Plans":[{"Node Type":"CTE Scan","CTE Name":"recent","Alias":"r1","Plan Rows":10},{"Node Type":"CTE Scan","CTE Name":"recent","Alias":"r2","Plan Rows":10}]}`,
		},
		{
			name: "not materialized repeated scans", rule: "PG.NOT_MATERIALIZED_RECOMPUTATION", clause: "WITH", source: analysis.IssueSourceCombined,
			sql:  `WITH recent AS NOT MATERIALIZED (SELECT id FROM events) SELECT r1.id FROM recent r1 JOIN recent r2 ON r1.id = r2.id`,
			plan: `{"Node Type":"Nested Loop","Plans":[{"Node Type":"CTE Scan","CTE Name":"recent","Alias":"r1","Plan Rows":10},{"Node Type":"CTE Scan","CTE Name":"recent","Alias":"r2","Plan Rows":10}]}`,
			want: 1,
		},
		{
			name: "not materialized single scan", rule: "PG.NOT_MATERIALIZED_RECOMPUTATION",
			sql:  `WITH recent AS NOT MATERIALIZED (SELECT id FROM events) SELECT r1.id FROM recent r1 JOIN recent r2 ON r1.id = r2.id`,
			plan: `{"Node Type":"CTE Scan","CTE Name":"recent","Alias":"r1","Plan Rows":10}`,
		},
		{
			name: "insert select exceeds", rule: "PG.INSERT_SELECT_ROWS_EXCEEDS", clause: "INSERT", source: analysis.IssueSourceCombined,
			sql:  `INSERT INTO archive(id) SELECT id FROM events`,
			plan: `{"Node Type":"ModifyTable","Operation":"Insert","Schema":"public","Relation Name":"archive","Alias":"archive","Plan Rows":8,"Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Schema":"public","Relation Name":"events","Alias":"events","Plan Rows":1001}]}`,
			want: 1,
		},
		{
			name: "insert select threshold", rule: "PG.INSERT_SELECT_ROWS_EXCEEDS",
			sql:  `INSERT INTO archive(id) SELECT id FROM events`,
			plan: `{"Node Type":"ModifyTable","Operation":"Insert","Schema":"public","Relation Name":"archive","Alias":"archive","Plan Rows":8,"Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Schema":"public","Relation Name":"events","Alias":"events","Plan Rows":1000}]}`,
		},
		{
			name: "insert values not select", rule: "PG.INSERT_SELECT_ROWS_EXCEEDS",
			sql:  `INSERT INTO archive(id) VALUES (1)`,
			plan: `{"Node Type":"ModifyTable","Operation":"Insert","Schema":"public","Relation Name":"archive","Alias":"archive","Plan Rows":1,"Plans":[{"Node Type":"Result","Parent Relationship":"Outer","Plan Rows":1001}]}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := queryDMLContext(t, tc.sql)
			ctx.Plan = planWithRoot(t, tc.plan)
			rule := queryDMLRule(t, tc.rule)
			issues := NewRegistry(rule).Analyze(ctx)
			if len(issues) != tc.want {
				t.Fatalf("issues=%#v", issues)
			}
			for _, issue := range issues {
				assertQueryDMLIssue(t, rule, issue, tc.clause, tc.source)
			}
		})
	}
}

func TestQueryDMLRulesMissingEvidenceAndCustomThresholds(t *testing.T) {
	for _, rule := range QueryDMLRules() {
		if got := rule.Analyze(nil); len(got) != 0 {
			t.Fatalf("%s nil context=%#v", rule.Name(), got)
		}
		if got := rule.Analyze(&AnalyzeContext{}); len(got) != 0 {
			t.Fatalf("%s empty context=%#v", rule.Name(), got)
		}
	}
	ctx := queryDMLContext(t, `INSERT INTO archive(id) SELECT id FROM events`)
	ctx.Plan = planWithRoot(t, `{"Node Type":"ModifyTable","Operation":"Insert","Schema":"public","Relation Name":"archive","Alias":"archive","Plan Rows":8,"Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Schema":"public","Relation Name":"events","Alias":"events","Plan Rows":51}]}`)
	if got := NewRegistry(insertSelectRowsExceedsRule{maximumRows: 50}).Analyze(ctx); len(got) != 1 {
		t.Fatalf("custom insert threshold 51>50=%#v", got)
	}
	if got := NewRegistry(insertSelectRowsExceedsRule{maximumRows: 51}).Analyze(ctx); len(got) != 0 {
		t.Fatalf("custom insert threshold 51==51=%#v", got)
	}
	window := queryDMLContext(t, `SELECT row_number() OVER (ORDER BY id) FROM events`)
	window.Plan = planWithRoot(t, `{"Node Type":"WindowAgg","Plans":[{"Node Type":"Sort","Plan Rows":50}]}`)
	if got := NewRegistry(windowPartitionTooLargeRule{minimumRows: 50}).Analyze(window); len(got) != 1 {
		t.Fatalf("custom window threshold=%#v", got)
	}
	key := queryDMLContext(t, `UPDATE events SET id = 2 WHERE tenant_id = 1`)
	key.Relations = nil
	if got := NewRegistry(updateKeyColumnRule{}).Analyze(key); len(got) != 0 {
		t.Fatalf("update key without catalog=%#v", got)
	}
}

func TestQueryDMLRulesDeterministicLocalizedAndRegistryIntegrated(t *testing.T) {
	ctx := queryDMLContext(t, `SELECT row_number() OVER (), last_value(id) OVER (ORDER BY id), ctid FROM events WHERE random() < 0.1`)
	rules := QueryDMLRules()
	first := NewRegistry(rules...).Analyze(ctx)
	second := NewRegistry(rules...).Analyze(ctx)
	if !reflect.DeepEqual(first, second) || len(first) < 3 {
		t.Fatalf("unstable issues first=%#v second=%#v", first, second)
	}
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	ctx.Catalog, ctx.Language = catalog, "zh-CN"
	chinese := NewRegistry(rules...).Analyze(ctx)
	if len(chinese) != len(first) {
		t.Fatalf("localized count=%d want=%d", len(chinese), len(first))
	}
	for index := range first {
		if first[index].Description.Text == chinese[index].Description.Text || chinese[index].Description.Text == "" {
			t.Fatalf("translation not selected English=%q Chinese=%q", first[index].Description.Text, chinese[index].Description.Text)
		}
	}
	ctx.Language = "zh"
	if got := NewRegistry(rules...).Analyze(ctx); len(got) != len(chinese) || got[0].Description.Text != chinese[0].Description.Text {
		t.Fatalf("zh override=%#v", got)
	}
	for _, ruleName := range []string{"PG.WINDOW_ORDER_REQUIRED", "PG.WINDOW_FRAME_SURPRISE", "PG.VOLATILE_FUNCTION_FILTER", "PG.CTID_REFERENCE"} {
		count := 0
		for _, issue := range NewDefaultRegistry().Analyze(queryDMLContext(t, ctx.Statement.SQL)) {
			if issue.Rule == ruleName {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("default registry %s count=%d sql=%s", ruleName, count, ctx.Statement.SQL)
		}
	}
}

func TestQueryDMLRuleMessagesHaveChineseTranslations(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	data := map[string]any{"Function": "last_value", "Rows": 10000, "Name": "recent", "Operation": "DELETE", "Clause": "WHERE", "Column": "id", "Index": "events_pkey", "Maximum": 1000}
	for _, rule := range QueryDMLRules() {
		for _, message := range queryDMLMessages[strings.TrimPrefix(rule.Name(), "PG.")] {
			t.Run(message.ID, func(t *testing.T) {
				english := localize(catalog, "en", message, data)
				chinese := localize(catalog, "zh-CN", message, data)
				if english == "" || chinese == "" || english == chinese {
					t.Fatalf("English=%q Chinese=%q", english, chinese)
				}
			})
		}
	}
}

func assertQueryDMLIssue(t *testing.T, rule Rule, issue *analysis.Issue, clause string, source analysis.IssueSource) {
	t.Helper()
	if issue.Rule != rule.Name() || issue.Source != source || issue.Type != strings.TrimPrefix(rule.Name(), "PG.") || issue.Severity != analysis.SeverityWarning || issue.Description.Text == "" {
		t.Fatalf("stable fields=%#v", issue)
	}
	if clause != "" && issue.Clause != clause {
		t.Fatalf("clause=%q want=%q issue=%#v", issue.Clause, clause, issue)
	}
	if source == analysis.IssueSourceAST && (issue.Location == nil || issue.Location.EndOffset <= issue.Location.StartOffset) {
		t.Fatalf("missing location=%#v", issue)
	}
	if len(issue.Suggestions) != 1 || issue.Suggestions[0].ID != rule.SubRules()[0] || issue.Suggestions[0].Action != nil || issue.Suggestions[0].Summary == "" || issue.Suggestions[0].Reason == "" {
		t.Fatalf("suggestion=%#v", issue.Suggestions)
	}
}
