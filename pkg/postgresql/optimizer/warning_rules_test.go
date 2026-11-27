package optimizer

import (
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestExtraRuntimeWarningRulesPositiveAndNegative(t *testing.T) {
	tests := []struct {
		name, rule, positive string
		negative             string
	}{
		{"filter", "PG.ROWS_REMOVED_BY_FILTER",
			`{"Node Type":"Seq Scan","Actual Loops":1,"Actual Rows":100,"Plan Rows":10000,"Rows Removed by Filter":1000}`,
			`{"Node Type":"Index Scan","Actual Loops":1,"Actual Rows":100,"Plan Rows":10000,"Rows Removed by Filter":1000}`},
		{"join filter", "PG.JOIN_FILTER_DISCARDS_MANY",
			`{"Node Type":"Nested Loop","Join Filter":"(true)","Actual Loops":1,"Rows Removed by Join Filter":1000}`,
			`{"Node Type":"Nested Loop","Join Filter":"(true)","Actual Loops":1,"Rows Removed by Join Filter":10}`},
		{"cte loops", "PG.CTE_SCAN_HIGH_LOOPS",
			`{"Node Type":"CTE Scan","Actual Loops":10,"Actual Rows":1000}`,
			`{"Node Type":"CTE Scan","Actual Loops":2,"Actual Rows":1000}`},
		{"fanout", "PG.PARTITION_FANOUT",
			`{"Node Type":"Append","Plans":[` + strings.Repeat(`{"Node Type":"Seq Scan"},`, 32) + `{"Node Type":"Seq Scan"}]}`,
			`{"Node Type":"Append","Plans":[{"Node Type":"Seq Scan"},{"Node Type":"Seq Scan"}]}`},
		{"temp io", "PG.HIGH_TEMP_IO",
			`{"Node Type":"Sort","Actual Loops":1,"Temp Written Blocks":2000}`,
			`{"Node Type":"Sort","Actual Loops":1,"Temp Written Blocks":10}`},
		{"gather bottleneck", "PG.GATHER_SINGLE_NODE_BOTTLENECK",
			`{"Node Type":"Gather","Actual Loops":1,"Plans":[{"Node Type":"Sort","Actual Loops":1,"Actual Rows":10000,"Plan Rows":10000}]}`,
			`{"Node Type":"Gather","Actual Loops":1,"Plans":[{"Node Type":"Sort","Actual Loops":1,"Actual Rows":9999,"Plan Rows":9999}]}`},
		{"shared buffers", "PG.HIGH_SHARED_BUFFER_READS",
			`{"Node Type":"Seq Scan","Actual Loops":1,"Actual Rows":10,"Shared Hit Blocks":10000}`,
			`{"Node Type":"Seq Scan","Actual Loops":1,"Actual Rows":200,"Shared Hit Blocks":10000}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rule := warningRuleByName(t, tc.rule)
			positive := NewRegistry(rule).Analyze(&AnalyzeContext{Plan: planWithRoot(t, tc.positive), Language: "en"})
			if len(positive) != 1 || positive[0].Rule != tc.rule || positive[0].Severity != analysis.SeverityWarning {
				t.Fatalf("positive=%#v", positive)
			}
			if got := NewRegistry(rule).Analyze(&AnalyzeContext{Plan: planWithRoot(t, tc.negative), Language: "en"}); len(got) != 0 {
				t.Fatalf("negative=%#v", got)
			}
		})
	}
}

func TestCatalogAndIdentifierWarningRules(t *testing.T) {
	ctx := queryDMLContext(t, `SELECT e.id FROM events e`)
	ctx.Relations[0].Indexes = []pgdb.Index{
		{Name: "events_a", Live: true, Valid: true, AccessMethod: "btree", KeyColumns: []string{"id"}},
		{Name: "events_b", Live: true, Valid: true, AccessMethod: "btree", KeyColumns: []string{"id"}},
	}
	dup := warningRuleByName(t, "PG.DUPLICATE_INDEX")
	if got := NewRegistry(dup).Analyze(ctx); len(got) != 1 {
		t.Fatalf("duplicate=%#v", got)
	}
	ctx.Relations[0].Indexes = nil
	for i := 0; i < 17; i++ {
		ctx.Relations[0].Indexes = append(ctx.Relations[0].Indexes, pgdb.Index{Name: "idx", Live: true, KeyColumns: []string{"id"}})
	}
	if got := NewRegistry(warningRuleByName(t, "PG.INDEX_COUNT_EXCEEDS")).Analyze(ctx); len(got) != 1 {
		t.Fatalf("index count=%#v", got)
	}
	money := queryDMLContext(t, `SELECT 1::money`)
	if got := NewRegistry(warningRuleByName(t, "PG.MONEY_TYPE")).Analyze(money); len(got) != 1 {
		t.Fatalf("money=%#v facts=%#v", got, money.Statement.QueryDMLFacts)
	}
	quoted := queryDMLContext(t, `SELECT id FROM events`)
	quoted.Statement.Relations[0].Name = parser.Identifier{Value: "Events", Original: `"Events"`, Quoted: true}
	if got := NewRegistry(warningRuleByName(t, "PG.QUOTED_MIXED_CASE_IDENTIFIER")).Analyze(quoted); len(got) != 1 {
		t.Fatalf("quoted=%#v", got)
	}
}

func TestTriggerExecutionOverheadPositiveNegativeAndLanguage(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	rule := warningRuleByName(t, "PG.TRIGGER_EXECUTION_OVERHEAD")
	positivePlan, err := explain.Decode([]byte(`[{"Plan":{"Node Type":"Result","Actual Loops":1},"Triggers":[{"Trigger Name":"audit_row","Time":1000,"Calls":10}]}]`), "17.2")
	if err != nil {
		t.Fatal(err)
	}
	english := NewRegistry(rule).Analyze(&AnalyzeContext{Plan: positivePlan, Language: "en", Catalog: catalog})
	if len(english) != 1 || english[0].Rule != "PG.TRIGGER_EXECUTION_OVERHEAD" || english[0].Source != analysis.IssueSourceExplain || english[0].Severity != analysis.SeverityWarning || english[0].Type != "TRIGGER_EXECUTION_OVERHEAD" {
		t.Fatalf("positive=%#v", english)
	}
	assertNoExecutableAction(t, english[0])
	chinese := NewRegistry(rule).Analyze(&AnalyzeContext{Plan: positivePlan, Language: "zh-CN", Catalog: catalog})
	if len(chinese) != 1 || chinese[0].Description.Text == english[0].Description.Text || !containsCJK(chinese[0].Description.Text) {
		t.Fatalf("i18n en=%q zh=%q", english[0].Description.Text, chinese[0].Description.Text)
	}
	boundaryPlan, err := explain.Decode([]byte(`[{"Plan":{"Node Type":"Result","Actual Loops":1},"Triggers":[{"Trigger Name":"audit_row","Time":999,"Calls":9999}]}]`), "17.2")
	if err != nil {
		t.Fatal(err)
	}
	if got := NewRegistry(rule).Analyze(&AnalyzeContext{Plan: boundaryPlan, Language: "en"}); len(got) != 0 {
		t.Fatalf("boundary=%#v", got)
	}
	callsPlan, err := explain.Decode([]byte(`[{"Plan":{"Node Type":"Result","Actual Loops":1},"Triggers":[{"Trigger Name":"busy","Time":1,"Calls":10000}]}]`), "17.2")
	if err != nil {
		t.Fatal(err)
	}
	if got := NewRegistry(rule).Analyze(&AnalyzeContext{Plan: callsPlan, Language: "en"}); len(got) != 1 {
		t.Fatalf("calls=%#v", got)
	}
}

func TestCatalogWarningRulesPositiveNegativeBoundaryAndLanguage(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	longName := strings.Repeat("a", 64)
	shortName := strings.Repeat("a", 63)
	wideKeys := make([]string, 9)
	for i := range wideKeys {
		wideKeys[i] = "c" + strings.Repeat("x", i)
	}
	includeKeys := make([]string, 17)
	for i := range includeKeys {
		includeKeys[i] = "i" + strings.Repeat("x", i)
	}
	partitions := make([]pgdb.Partition, 65)
	for i := range partitions {
		partitions[i] = pgdb.Partition{Name: "p" + strings.Repeat("x", i%10), Bound: "FOR VALUES FROM (1) TO (2)"}
	}
	tests := []struct {
		name, rule, sql string
		relation        *pgdb.Relation
		want            bool
		source          analysis.IssueSource
		category        string
	}{
		{name: "wide keys", rule: "PG.INDEX_KEY_COUNT_EXCEEDS", sql: `SELECT e.id FROM events e`,
			relation: &pgdb.Relation{OID: 10, Schema: "public", Name: "events", Indexes: []pgdb.Index{{Name: "events_wide", Live: true, KeyColumns: wideKeys}}},
			want:     true, source: analysis.IssueSourceCombined, category: "SCHEMA"},
		{name: "wide include", rule: "PG.INDEX_KEY_COUNT_EXCEEDS", sql: `SELECT e.id FROM events e`,
			relation: &pgdb.Relation{OID: 10, Schema: "public", Name: "events", Indexes: []pgdb.Index{{Name: "events_cover", Live: true, KeyColumns: []string{"id"}, IncludeColumns: includeKeys}}},
			want:     true, source: analysis.IssueSourceCombined, category: "SCHEMA"},
		{name: "key boundary", rule: "PG.INDEX_KEY_COUNT_EXCEEDS", sql: `SELECT e.id FROM events e`,
			relation: &pgdb.Relation{OID: 10, Schema: "public", Name: "events", Indexes: []pgdb.Index{{Name: "events_ok", Live: true, KeyColumns: wideKeys[:8]}}},
			want:     false},
		{name: "nullable unique", rule: "PG.NULLABLE_UNIQUE_SEMANTICS", sql: `SELECT e.id FROM events e`,
			relation: &pgdb.Relation{OID: 10, Schema: "public", Name: "events", Columns: []pgdb.Column{{Name: "email", Nullable: true}}, Indexes: []pgdb.Index{{Name: "events_email_key", Live: true, Unique: true, KeyColumns: []string{"email"}}}},
			want:     true, source: analysis.IssueSourceCombined, category: "SCHEMA"},
		{name: "nulls not distinct", rule: "PG.NULLABLE_UNIQUE_SEMANTICS", sql: `SELECT e.id FROM events e`,
			relation: &pgdb.Relation{OID: 10, Schema: "public", Name: "events", Columns: []pgdb.Column{{Name: "email", Nullable: true}}, Indexes: []pgdb.Index{{Name: "events_email_key", Live: true, Unique: true, NullsNotDistinct: true, KeyColumns: []string{"email"}}}},
			want:     false},
		{name: "not-null unique", rule: "PG.NULLABLE_UNIQUE_SEMANTICS", sql: `SELECT e.id FROM events e`,
			relation: &pgdb.Relation{OID: 10, Schema: "public", Name: "events", Columns: []pgdb.Column{{Name: "email", Nullable: false}}, Indexes: []pgdb.Index{{Name: "events_email_key", Live: true, Unique: true, KeyColumns: []string{"email"}}}},
			want:     false},
		{name: "replica full", rule: "PG.REPLICA_IDENTITY_FULL_COST", sql: `SELECT e.id FROM events e`,
			relation: &pgdb.Relation{OID: 10, Schema: "public", Name: "events", Tuples: 10000, ReplicaIdentity: "f"},
			want:     true, source: analysis.IssueSourceCombined, category: "REPLICATION"},
		{name: "replica full boundary", rule: "PG.REPLICA_IDENTITY_FULL_COST", sql: `SELECT e.id FROM events e`,
			relation: &pgdb.Relation{OID: 10, Schema: "public", Name: "events", Tuples: 9999, ReplicaIdentity: "f"},
			want:     false},
		{name: "replica default", rule: "PG.REPLICA_IDENTITY_FULL_COST", sql: `SELECT e.id FROM events e`,
			relation: &pgdb.Relation{OID: 10, Schema: "public", Name: "events", Tuples: 10000, ReplicaIdentity: "d"},
			want:     false},
		{name: "partition count", rule: "PG.PARTITION_COUNT_EXCEEDS", sql: `SELECT e.id FROM events e`,
			relation: &pgdb.Relation{OID: 10, Schema: "public", Name: "events", PartitionInventory: partitions},
			want:     true, source: analysis.IssueSourceCombined, category: "SCHEMA"},
		{name: "partition count boundary", rule: "PG.PARTITION_COUNT_EXCEEDS", sql: `SELECT e.id FROM events e`,
			relation: &pgdb.Relation{OID: 10, Schema: "public", Name: "events", PartitionInventory: partitions[:64]},
			want:     false},
		{name: "default partition", rule: "PG.DEFAULT_PARTITION_GROWTH", sql: `SELECT e.id FROM events e`,
			relation: &pgdb.Relation{OID: 10, Schema: "public", Name: "events", Tuples: 10000, PartitionInventory: []pgdb.Partition{{Name: "events_default", Bound: "DEFAULT"}}},
			want:     true, source: analysis.IssueSourceCombined, category: "SCHEMA"},
		{name: "default partition small", rule: "PG.DEFAULT_PARTITION_GROWTH", sql: `SELECT e.id FROM events e`,
			relation: &pgdb.Relation{OID: 10, Schema: "public", Name: "events", Tuples: 9999, PartitionInventory: []pgdb.Partition{{Name: "events_default", Bound: "DEFAULT"}}},
			want:     false},
		{name: "identity int2", rule: "PG.IDENTITY_RANGE_TOO_SMALL", sql: `SELECT e.id FROM events e`,
			relation: &pgdb.Relation{OID: 10, Schema: "public", Name: "events", Tuples: 20000, Columns: []pgdb.Column{{Name: "id", TypeOID: 21, TypeName: "int2", Identity: "a"}}},
			want:     true, source: analysis.IssueSourceCombined, category: "SCHEMA"},
		{name: "identity int2 boundary", rule: "PG.IDENTITY_RANGE_TOO_SMALL", sql: `SELECT e.id FROM events e`,
			relation: &pgdb.Relation{OID: 10, Schema: "public", Name: "events", Tuples: 19999, Columns: []pgdb.Column{{Name: "id", TypeOID: 21, TypeName: "int2", Identity: "a"}}},
			want:     false},
		{name: "identity bigint", rule: "PG.IDENTITY_RANGE_TOO_SMALL", sql: `SELECT e.id FROM events e`,
			relation: &pgdb.Relation{OID: 10, Schema: "public", Name: "events", Tuples: 20000, Columns: []pgdb.Column{{Name: "id", TypeOID: 20, TypeName: "int8", Identity: "a"}}},
			want:     false},
		{name: "long identifier", rule: "PG.IDENTIFIER_TOO_LONG", sql: "SELECT 1 FROM " + longName,
			want: true, source: analysis.IssueSourceAST, category: "MAINTAINABILITY"},
		{name: "identifier boundary", rule: "PG.IDENTIFIER_TOO_LONG", sql: "SELECT 1 FROM " + shortName, want: false},
		{name: "timetz", rule: "PG.TIME_WITH_TIME_ZONE", sql: `SELECT 1::timetz`, want: true, source: analysis.IssueSourceAST, category: "SCHEMA"},
		{name: "timestamptz not timetz", rule: "PG.TIME_WITH_TIME_ZONE", sql: `SELECT 1::timestamptz`, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := parser.Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			ctx := &AnalyzeContext{Statement: statement, Language: "en", Catalog: catalog}
			if tc.relation != nil {
				ctx.Relations = []*pgdb.Relation{tc.relation}
			}
			rule := warningRuleByName(t, tc.rule)
			issue := findIssueByRule(NewRegistry(rule).Analyze(ctx), tc.rule)
			if tc.want && issue == nil {
				t.Fatalf("missing %s", tc.rule)
			}
			if !tc.want && issue != nil {
				t.Fatalf("unexpected %s: %#v", tc.rule, issue)
			}
			if issue == nil {
				return
			}
			if issue.Source != tc.source || issue.Category != tc.category || issue.Severity != analysis.SeverityWarning || issue.Type != strings.TrimPrefix(tc.rule, "PG.") || issue.Description.Text == "" {
				t.Fatalf("fields=%#v", issue)
			}
			assertNoExecutableAction(t, issue)
			zh := findIssueByRule(NewRegistry(rule).Analyze(&AnalyzeContext{Statement: statement, Relations: ctx.Relations, Language: "zh-CN", Catalog: catalog}), tc.rule)
			if zh == nil || zh.Description.Text == issue.Description.Text || !containsCJK(zh.Description.Text) {
				t.Fatalf("i18n en=%q zh=%q", issue.Description.Text, zh.Description.Text)
			}
		})
	}
}

func TestWarningRuleMessagesHaveChineseTranslations(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	data := map[string]any{"Node": "Seq Scan", "Path": "0", "Removed": 1000, "Loops": 1, "Rows": 1000, "Children": 32, "Blocks": 2000, "Calls": 10, "TimeMS": 1000, "Table": "public.t", "Left": "a", "Right": "b", "Count": 17, "Maximum": 16, "Index": "i", "Keys": 9, "Includes": 0, "Column": "id", "Partition": "p", "Type": "integer", "Name": "Foo", "Bytes": 70}
	for key, group := range extraRuntimeMessages {
		for _, message := range group {
			if localize(catalog, "en", message, data) == localize(catalog, "zh-CN", message, data) {
				t.Fatalf("%s not translated", key)
			}
		}
	}
	for key, group := range catalogWarningMessages {
		for _, message := range group {
			if localize(catalog, "en", message, data) == localize(catalog, "zh-CN", message, data) {
				t.Fatalf("%s not translated", key)
			}
		}
	}
	for key, group := range identifierWarningMessages {
		for _, message := range group {
			if localize(catalog, "en", message, data) == localize(catalog, "zh-CN", message, data) {
				t.Fatalf("%s not translated", key)
			}
		}
	}
}

func warningRuleByName(t *testing.T, name string) Rule {
	t.Helper()
	for _, rule := range NewDefaultRegistry().rules {
		if rule.Name() == name {
			return rule
		}
	}
	t.Fatalf("missing %s", name)
	return nil
}
