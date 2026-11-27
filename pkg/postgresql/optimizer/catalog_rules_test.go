package optimizer

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func catalogTestContext() *AnalyzeContext {
	statement := &parser.Statement{
		Kind: parser.StatementSelect, Location: parser.Location{StartOffset: 0, EndOffset: 100, Line: 1, Column: 1},
		QueryBlocks: []parser.QueryBlock{{ID: 0, ParentID: -1, Origin: parser.QueryBlockRoot}},
	}
	relation := &pgdb.Relation{
		OID: 10, Schema: "public", Name: "events", Tuples: 1000,
		Columns: []pgdb.Column{
			{AttributeNumber: 1, Name: "id", TypeOID: 23, TypeName: "int4"},
			{AttributeNumber: 2, Name: "payload", TypeOID: 3802, TypeName: "jsonb"},
			{AttributeNumber: 3, Name: "label", TypeOID: 25, TypeName: "text", CollationOID: 100},
		},
		Statistics: []pgdb.ColumnStatistics{{Column: "label", AverageWidth: 256}},
	}
	ref := parser.RelationRef{Name: parser.Identifier{Value: "events"}, Alias: parser.Identifier{Value: "e"}}
	statement.Relations = []parser.RelationRef{ref}
	return &AnalyzeContext{
		Statement: statement, Bound: &parser.BoundStatement{Statement: statement, Relations: []parser.RelationBinding{{Reference: ref, OID: 10}}},
		Relations: []*pgdb.Relation{relation}, Language: "en",
		Plan: &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Seq Scan", Schema: "public", Relation: "events", Alias: "e", PlanRows: 1000}},
	}
}

func catalogTestRef(alias, name string) parser.ColumnReference {
	return parser.ColumnReference{Relation: parser.Identifier{Value: alias}, Column: parser.Identifier{Value: name}, Location: parser.Location{StartOffset: 20, EndOffset: 25, Line: 1, Column: 21}}
}

func catalogTestJoin() *AnalyzeContext {
	ctx := catalogTestContext()
	relation := &pgdb.Relation{OID: 11, Schema: "public", Name: "accounts", Tuples: 1000,
		Columns: []pgdb.Column{{AttributeNumber: 1, Name: "id", TypeOID: 23, TypeName: "int4"}, {AttributeNumber: 2, Name: "label", TypeOID: 25, TypeName: "text", CollationOID: 101}}}
	ref := parser.RelationRef{Name: parser.Identifier{Value: "accounts"}, Alias: parser.Identifier{Value: "a"}}
	ctx.Relations = append(ctx.Relations, relation)
	ctx.Statement.Relations = append(ctx.Statement.Relations, ref)
	ctx.Bound.Relations = append(ctx.Bound.Relations, parser.RelationBinding{Reference: ref, OID: 11})
	left, right := catalogTestRef("e", "id"), catalogTestRef("a", "id")
	right.Location = parser.Location{StartOffset: 28, EndOffset: 32, Line: 1, Column: 29}
	ctx.Statement.Predicates = []parser.Predicate{{Column: left, RightColumn: right, Operator: "=", Kind: parser.PredicateEquality, ColumnComparison: true, Location: left.Location}}
	ctx.Statement.JoinClauses = []parser.JoinClause{{}}
	outer := ctx.Plan.Root
	outer.ParentRelationship = "Outer"
	outer.PlanRows = 10
	inner := &explain.PlanNode{NodeType: "Seq Scan", Schema: "public", Relation: "accounts", Alias: "a", PlanRows: 1000, ParentRelationship: "Inner"}
	ctx.Plan.Root = &explain.PlanNode{NodeType: "Nested Loop", PlanRows: 1000, Children: []*explain.PlanNode{outer, inner}, Conditions: []explain.Condition{{Kind: "Join Filter", Expression: "(e.id = a.id)"}}}
	return ctx
}

func catalogTestWide() *AnalyzeContext {
	ctx := catalogTestContext()
	ref := catalogTestRef("e", "label")
	ctx.Statement.OrderByTerms = []parser.ClauseTerm{{Kind: parser.ClauseTermColumn, Column: ref, Location: ref.Location}}
	ctx.Plan.Root = &explain.PlanNode{NodeType: "Sort", PlanRows: 1000, SortKeys: []explain.SortKey{{Expression: "e.label"}}, Children: []*explain.PlanNode{ctx.Plan.Root}}
	return ctx
}

func catalogTestJSONB() *AnalyzeContext {
	ctx := catalogTestContext()
	ref := catalogTestRef("e", "payload")
	ctx.Statement.WherePresent = true
	ctx.Statement.Predicates = []parser.Predicate{{Column: ref, Operator: "@>", Location: ref.Location}}
	ctx.Plan.Root.Conditions = []explain.Condition{{Kind: "Filter", Expression: `(payload @> '{"active": true}'::jsonb)`}}
	return ctx
}

func catalogAssertIssue(t *testing.T, issues []*analysis.Issue, rule, table, column, clause, category string, want bool) {
	t.Helper()
	if !want {
		if len(issues) != 0 {
			t.Fatalf("unexpected issues: %#v", issues)
		}
		return
	}
	if len(issues) != 1 {
		t.Fatalf("issues=%#v", issues)
	}
	issue := issues[0]
	if issue.Rule != rule || issue.Type != strings.TrimPrefix(rule, "PG.") || issue.Source != analysis.IssueSourceCombined || issue.Category != category || issue.Severity != analysis.SeverityWarning || issue.Schema != "public" || issue.Table != table || issue.Column != column || issue.Clause != clause {
		t.Fatalf("semantic fields=%#v", issue)
	}
	if issue.Location == nil || issue.Location.EndOffset <= issue.Location.StartOffset || issue.Location.Line != 1 || issue.Description.Text == "" || strings.Contains(issue.Description.Text, "{{") || len(issue.Suggestions) != 0 {
		t.Fatalf("location, localization, or diagnostic-only contract=%#v", issue)
	}
}

func TestCatalogOrderByWideValueEvidence(t *testing.T) {
	rule := orderByWideValueRule{minimumRows: 1000, minimumWidth: 256}
	tests := []struct {
		name   string
		mutate func(*AnalyzeContext)
		want   bool
	}{
		{"at thresholds", func(*AnalyzeContext) {}, true},
		{"incremental", func(c *AnalyzeContext) { c.Plan.Root.NodeType = "Incremental Sort" }, true},
		{"direction and null ordering", func(c *AnalyzeContext) { c.Plan.Root.SortKeys[0].Expression = "e.label DESC NULLS FIRST" }, true},
		{"rows below", func(c *AnalyzeContext) { c.Plan.Root.PlanRows = 999 }, false},
		{"width below", func(c *AnalyzeContext) { c.Relations[0].Statistics[0].AverageWidth = 255 }, false},
		{"missing statistics", func(c *AnalyzeContext) { c.Relations[0].Statistics = nil }, false},
		{"inherited statistics", func(c *AnalyzeContext) { c.Relations[0].Statistics[0].Inherited = true }, false},
		{"index ordered", func(c *AnalyzeContext) { c.Plan.Root.NodeType = "Index Scan" }, false},
		{"other sort key", func(c *AnalyzeContext) { c.Plan.Root.SortKeys[0].Expression = "e.id" }, false},
		{"sort expression", func(c *AnalyzeContext) { c.Plan.Root.SortKeys[0].Expression = "lower(e.label)" }, false},
		{"AST expression", func(c *AnalyzeContext) { c.Statement.OrderByTerms[0].Kind = parser.ClauseTermFunction }, false},
		{"missing relation subtree", func(c *AnalyzeContext) { c.Plan.Root.Children = nil }, false},
		{"wrong schema", func(c *AnalyzeContext) { c.Plan.Root.Children[0].Schema = "archive" }, false},
		{"wrong alias", func(c *AnalyzeContext) { c.Plan.Root.Children[0].Alias = "other" }, false},
		{"wrong OID", func(c *AnalyzeContext) { c.Plan.Root.Children[0].RelationOID = 99 }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := catalogTestWide()
			tt.mutate(ctx)
			catalogAssertIssue(t, NewRegistry(rule).Analyze(ctx), rule.Name(), "events", "label", "ORDER_BY", "PERFORMANCE", tt.want)
		})
	}
	if got := NewRegistry(orderByWideValueRule{}).Analyze(catalogTestWide()); len(got) != 0 {
		t.Fatalf("disabled thresholds=%#v", got)
	}
}

func TestCatalogJoinColumnTypeMismatchFamilies(t *testing.T) {
	rule := joinColumnTypeMismatchRule{}
	tests := []struct {
		name        string
		left, right uint32
		want        bool
	}{
		{"integer and text", 23, 25, true}, {"uuid and integer", 2950, 23, true}, {"same integer", 23, 23, false},
		{"cross integer", 21, 20, false}, {"numeric and float", 1700, 701, false}, {"text and varchar", 25, 1043, false},
		{"bpchar and text", 1042, 25, false}, {"date and timestamp", 1082, 1114, false}, {"timestamp and timestamptz", 1114, 1184, false},
		{"unknown OID", 0, 23, false}, {"domain or extension", 90000, 23, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := catalogTestJoin()
			ctx.Relations[0].Columns[0].TypeOID = tt.left
			ctx.Relations[1].Columns[0].TypeOID = tt.right
			catalogAssertIssue(t, NewRegistry(rule).Analyze(ctx), rule.Name(), "events", "id", "JOIN", "CORRECTNESS", tt.want)
		})
	}
	for _, tt := range []struct {
		name   string
		mutate func(*AnalyzeContext)
		want   bool
	}{
		{"no clause or plan ownership", func(c *AnalyzeContext) { c.Plan = nil }, false},
		{"projection comparison", func(c *AnalyzeContext) { c.Plan.Root.Conditions = nil }, false},
		{"function operand", func(c *AnalyzeContext) { c.Statement.Predicates[0].ColumnComparison = false }, false},
		{"different native comparison", func(c *AnalyzeContext) { c.Plan.Root.Conditions[0].Expression = "(e.id = a.other)" }, false},
		{"native cast", func(c *AnalyzeContext) { c.Plan.Root.Conditions[0].Expression = "((e.id)::text = a.id)" }, false},
		{"native reversed equality", func(c *AnalyzeContext) { c.Plan.Root.Conditions[0].Expression = "(a.id = e.id)" }, true},
		{"retained unqualified ON", func(c *AnalyzeContext) {
			c.Plan = nil
			c.Statement.Predicates[0].Column.Relation.Value = ""
			c.Relations[1].Columns[0].Name = "other"
			c.Statement.Predicates[0].RightColumn.Column.Value = "other"
			c.Statement.JoinClauses[0].UnqualifiedColumns = []parser.ColumnReference{c.Statement.Predicates[0].Column}
		}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := catalogTestJoin()
			ctx.Relations[1].Columns[0].TypeOID = 25
			tt.mutate(ctx)
			catalogAssertIssue(t, NewRegistry(rule).Analyze(ctx), rule.Name(), "events", "id", "JOIN", "CORRECTNESS", tt.want)
		})
	}
}

func TestCatalogSelectWithoutFilterEvidence(t *testing.T) {
	rule := selectWithoutFilterRule{minimumTableRows: 1000, minimumScanRows: 500}
	for _, tt := range []struct {
		name   string
		mutate func(*AnalyzeContext)
		want   bool
	}{
		{"at thresholds", func(*AnalyzeContext) {}, true},
		{"where", func(c *AnalyzeContext) { c.Statement.WherePresent = true }, false},
		{"DML", func(c *AnalyzeContext) { c.Statement.Kind = parser.StatementUpdate }, false},
		{"small relation", func(c *AnalyzeContext) { c.Relations[0].Tuples = 999 }, false},
		{"unknown cardinality", func(c *AnalyzeContext) { c.Relations[0].Tuples = -1 }, false},
		{"NaN cardinality", func(c *AnalyzeContext) { c.Relations[0].Tuples = math.NaN() }, false},
		{"infinite cardinality", func(c *AnalyzeContext) { c.Relations[0].Tuples = math.Inf(1) }, false},
		{"at scan threshold", func(c *AnalyzeContext) { c.Plan.Root.PlanRows = 500 }, true},
		{"small scan", func(c *AnalyzeContext) { c.Plan.Root.PlanRows = 499 }, false},
		{"index scan", func(c *AnalyzeContext) { c.Plan.Root.NodeType = "Index Scan" }, false},
		{"wrong relation", func(c *AnalyzeContext) { c.Plan.Root.Relation = "accounts" }, false},
		{"parallel scan", func(c *AnalyzeContext) { c.Plan.Root.NodeType = "Parallel Seq Scan" }, true},
		{"set root", func(c *AnalyzeContext) { c.Statement.SetOperations = []parser.SetOperationTerm{{Operation: "UNION"}} }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := catalogTestContext()
			tt.mutate(ctx)
			catalogAssertIssue(t, NewRegistry(rule).Analyze(ctx), rule.Name(), "events", "", "WHERE", "PERFORMANCE", tt.want)
		})
	}
}

func catalogTestIndex(method string, keys ...string) pgdb.Index {
	return pgdb.Index{AccessMethod: method, KeyColumns: keys, Valid: true, Ready: true, Live: true}
}

func TestCatalogJoinColumnWithoutIndexDirectionAndCoverage(t *testing.T) {
	rule := joinColumnWithoutIndexRule{minimumRows: 1000, minimumWork: 10000}
	for _, tt := range []struct {
		name   string
		mutate func(*AnalyzeContext)
		want   bool
	}{
		{"at work threshold", func(*AnalyzeContext) {}, true},
		{"hash join", func(c *AnalyzeContext) { c.Plan.Root.NodeType = "Hash Join" }, false},
		{"small inner", func(c *AnalyzeContext) { c.Plan.Root.Children[1].PlanRows = 999 }, false},
		{"below work threshold", func(c *AnalyzeContext) { c.Plan.Root.Children[0].PlanRows = 9 }, false},
		{"one outer row", func(c *AnalyzeContext) { c.Plan.Root.Children[0].PlanRows = 1 }, false},
		{"unknown direction", func(c *AnalyzeContext) { c.Plan.Root.Children[1].ParentRelationship = "" }, false},
		{"materialized inner", func(c *AnalyzeContext) {
			inner := c.Plan.Root.Children[1]
			inner.ParentRelationship = "Outer"
			c.Plan.Root.Children[1] = &explain.PlanNode{NodeType: "Materialize", ParentRelationship: "Inner", PlanRows: 1000, Children: []*explain.PlanNode{inner}}
		}, false},
		{"memoized inner", func(c *AnalyzeContext) { c.Plan.Root.Children[1].NodeType = "Memoize" }, false},
		{"index inner", func(c *AnalyzeContext) { c.Plan.Root.Children[1].NodeType = "Index Scan" }, false},
		{"usable prefix", func(c *AnalyzeContext) {
			c.Relations[1].Indexes = []pgdb.Index{catalogTestIndex("btree", "id", "label")}
		}, false},
		{"nonprefix key", func(c *AnalyzeContext) {
			c.Relations[1].Indexes = []pgdb.Index{catalogTestIndex("btree", "label", "id")}
		}, true},
		{"include only", func(c *AnalyzeContext) {
			idx := catalogTestIndex("btree", "label")
			idx.IncludeColumns = []string{"id"}
			c.Relations[1].Indexes = []pgdb.Index{idx}
		}, true},
		{"only outer indexed", func(c *AnalyzeContext) { c.Relations[0].Indexes = []pgdb.Index{catalogTestIndex("btree", "id")} }, true},
		{"invalid prefix", func(c *AnalyzeContext) {
			idx := catalogTestIndex("btree", "id")
			idx.Valid = false
			c.Relations[1].Indexes = []pgdb.Index{idx}
		}, true},
		{"not ready prefix", func(c *AnalyzeContext) {
			idx := catalogTestIndex("btree", "id")
			idx.Ready = false
			c.Relations[1].Indexes = []pgdb.Index{idx}
		}, true},
		{"not live prefix", func(c *AnalyzeContext) {
			idx := catalogTestIndex("btree", "id")
			idx.Live = false
			c.Relations[1].Indexes = []pgdb.Index{idx}
		}, true},
		{"partial uncertain", func(c *AnalyzeContext) {
			idx := catalogTestIndex("btree", "id")
			idx.Predicate = "id > 0"
			c.Relations[1].Indexes = []pgdb.Index{idx}
		}, false},
		{"expression uncertain", func(c *AnalyzeContext) {
			idx := catalogTestIndex("btree", "")
			idx.Expression = "(id + 1)"
			c.Relations[1].Indexes = []pgdb.Index{idx}
		}, false},
		{"no join condition", func(c *AnalyzeContext) { c.Plan.Root.Conditions = nil }, false},
		{"range comparison", func(c *AnalyzeContext) { c.Statement.Predicates[0].Operator = ">" }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := catalogTestJoin()
			tt.mutate(ctx)
			catalogAssertIssue(t, NewRegistry(rule).Analyze(ctx), rule.Name(), "accounts", "id", "JOIN", "PERFORMANCE", tt.want)
		})
	}
}

func TestCatalogJSONBGINOperatorCoverage(t *testing.T) {
	rule := jsonbGINCandidateRule{minimumRows: 1000}
	for _, tt := range []struct {
		name   string
		mutate func(*AnalyzeContext)
		want   bool
	}{
		{"at thresholds", func(*AnalyzeContext) {}, true},
		{"json not jsonb", func(c *AnalyzeContext) { c.Relations[0].Columns[1].TypeOID = 114 }, false},
		{"unknown type", func(c *AnalyzeContext) { c.Relations[0].Columns[1].TypeOID = 0 }, false},
		{"small scan", func(c *AnalyzeContext) { c.Plan.Root.PlanRows = 999 }, false},
		{"small relation", func(c *AnalyzeContext) { c.Relations[0].Tuples = 999 }, false},
		{"no filter projection only", func(c *AnalyzeContext) { c.Plan.Root.Conditions = nil }, false},
		{"not Filter", func(c *AnalyzeContext) { c.Plan.Root.Conditions[0].Kind = "Index Cond" }, false},
		{"right column operand", func(c *AnalyzeContext) { c.Plan.Root.Conditions[0].Expression = "('{}'::jsonb @> payload)" }, false},
		{"extraction expression", func(c *AnalyzeContext) { c.Plan.Root.Conditions[0].Expression = "((payload -> 'x') @> '{}'::jsonb)" }, false},
		{"different column prefix", func(c *AnalyzeContext) { c.Plan.Root.Conditions[0].Expression = "(payload_other @> '{}'::jsonb)" }, false},
		{"unsupported contained by", func(c *AnalyzeContext) { c.Statement.Predicates[0].Operator = "<@" }, false},
		{"unsupported jsonpath", func(c *AnalyzeContext) { c.Statement.Predicates[0].Operator = "@?" }, false},
		{"supported jsonb ops", func(c *AnalyzeContext) {
			idx := catalogTestIndex("gin", "payload")
			idx.OperatorClasses = []string{"jsonb_ops"}
			c.Relations[0].Indexes = []pgdb.Index{idx}
		}, false},
		{"path ops containment", func(c *AnalyzeContext) {
			idx := catalogTestIndex("gin", "payload")
			idx.OperatorClasses = []string{"jsonb_path_ops"}
			c.Relations[0].Indexes = []pgdb.Index{idx}
		}, false},
		{"GIN second key", func(c *AnalyzeContext) {
			idx := catalogTestIndex("gin", "label", "payload")
			idx.OperatorClasses = []string{"text_ops", "jsonb_ops"}
			c.Relations[0].Indexes = []pgdb.Index{idx}
		}, false},
		{"unknown opclass", func(c *AnalyzeContext) {
			idx := catalogTestIndex("gin", "payload")
			idx.OperatorClasses = []string{"custom_ops"}
			c.Relations[0].Indexes = []pgdb.Index{idx}
		}, false},
		{"missing opclass", func(c *AnalyzeContext) { c.Relations[0].Indexes = []pgdb.Index{catalogTestIndex("gin", "payload")} }, false},
		{"invalid GIN", func(c *AnalyzeContext) {
			idx := catalogTestIndex("gin", "payload")
			idx.Valid = false
			c.Relations[0].Indexes = []pgdb.Index{idx}
		}, true},
		{"GIN other column", func(c *AnalyzeContext) { c.Relations[0].Indexes = []pgdb.Index{catalogTestIndex("gin", "label")} }, true},
		{"btree not GIN", func(c *AnalyzeContext) { c.Relations[0].Indexes = []pgdb.Index{catalogTestIndex("btree", "payload")} }, true},
		{"partial uncertain", func(c *AnalyzeContext) {
			idx := catalogTestIndex("gin", "payload")
			idx.Predicate = "id > 0"
			c.Relations[0].Indexes = []pgdb.Index{idx}
		}, false},
		{"expression uncertain", func(c *AnalyzeContext) {
			idx := catalogTestIndex("gin", "")
			idx.Expression = "(payload -> 'x')"
			c.Relations[0].Indexes = []pgdb.Index{idx}
		}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := catalogTestJSONB()
			tt.mutate(ctx)
			catalogAssertIssue(t, NewRegistry(rule).Analyze(ctx), rule.Name(), "events", "payload", "FILTER", "PERFORMANCE", tt.want)
		})
	}
	for _, op := range []string{"?", "?|", "?&"} {
		t.Run("path ops cannot cover "+op, func(t *testing.T) {
			ctx := catalogTestJSONB()
			ctx.Statement.Predicates[0].Operator = op
			ctx.Plan.Root.Conditions[0].Expression = "(payload " + op + " 'key')"
			idx := catalogTestIndex("gin", "payload")
			idx.OperatorClasses = []string{"jsonb_path_ops"}
			ctx.Relations[0].Indexes = []pgdb.Index{idx}
			catalogAssertIssue(t, NewRegistry(rule).Analyze(ctx), rule.Name(), "events", "payload", "FILTER", "PERFORMANCE", true)
		})
	}
}

func TestCatalogCollationMismatchDirectColumns(t *testing.T) {
	rule := collationMismatchRule{}
	for _, tt := range []struct {
		name   string
		mutate func(*AnalyzeContext)
		want   bool
	}{
		{"unequal nonzero", func(*AnalyzeContext) {}, true},
		{"no plan needed", func(c *AnalyzeContext) { c.Plan = nil }, true},
		{"equal", func(c *AnalyzeContext) { c.Relations[1].Columns[1].CollationOID = 100 }, false},
		{"left noncollatable", func(c *AnalyzeContext) { c.Relations[0].Columns[2].CollationOID = 0 }, false},
		{"right noncollatable", func(c *AnalyzeContext) { c.Relations[1].Columns[1].CollationOID = 0 }, false},
		{"function or explicit collate", func(c *AnalyzeContext) { c.Statement.Predicates[0].ColumnComparison = false }, false},
		{"noncomparison", func(c *AnalyzeContext) { c.Statement.Predicates[0].Operator = "||" }, false},
		{"unresolved right", func(c *AnalyzeContext) { c.Statement.Predicates[0].RightColumn.Column.Value = "missing" }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := catalogTestJoin()
			ctx.Statement.Predicates[0].Column.Column.Value = "label"
			ctx.Statement.Predicates[0].RightColumn.Column.Value = "label"
			tt.mutate(ctx)
			catalogAssertIssue(t, NewRegistry(rule).Analyze(ctx), rule.Name(), "events", "label", "EXPRESSION", "CORRECTNESS", tt.want)
		})
	}
}

func TestCatalogRulesMissingOrAmbiguousBindingAndDeterminism(t *testing.T) {
	rule := orderByWideValueRule{minimumRows: 1000, minimumWidth: 256}
	for _, tt := range []struct {
		name   string
		mutate func(*AnalyzeContext)
	}{
		{"no bound", func(c *AnalyzeContext) { c.Bound = nil }},
		{"wrong bound statement", func(c *AnalyzeContext) { c.Bound.Statement = &parser.Statement{} }},
		{"no catalog", func(c *AnalyzeContext) { c.Relations = nil }},
		{"unresolved relation", func(c *AnalyzeContext) { c.Bound.Relations[0].OID = 0 }},
		{"CTE", func(c *AnalyzeContext) { c.Bound.Relations[0].IsCTE = true }},
		{"nested query block", func(c *AnalyzeContext) {
			c.Statement.QueryBlocks = append(c.Statement.QueryBlocks, parser.QueryBlock{ID: 1, ParentID: 0})
		}},
		{"nested reference", func(c *AnalyzeContext) { c.Statement.OrderByTerms[0].Column.QueryBlockID = 1 }},
		{"alias hides relation name", func(c *AnalyzeContext) { c.Statement.OrderByTerms[0].Column.Relation.Value = "events" }},
		{"schema qualification cannot use alias", func(c *AnalyzeContext) { c.Statement.OrderByTerms[0].Column.Schema.Value = "public" }},
		{"ambiguous alias", func(c *AnalyzeContext) { c.Bound.Relations = append(c.Bound.Relations, c.Bound.Relations[0]) }},
		{"duplicate metadata OID", func(c *AnalyzeContext) { c.Relations = append(c.Relations, c.Relations[0]) }},
		{"ambiguous unqualified self join", func(c *AnalyzeContext) {
			c.Statement.OrderByTerms[0].Column.Relation.Value = ""
			binding := c.Bound.Relations[0]
			binding.Reference.Alias.Value = "other"
			c.Bound.Relations = append(c.Bound.Relations, binding)
		}},
		{"unknown metadata competing scope", func(c *AnalyzeContext) {
			c.Statement.OrderByTerms[0].Column.Relation.Value = ""
			c.Bound.Relations = append(c.Bound.Relations, parser.RelationBinding{OID: 99})
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := catalogTestWide()
			tt.mutate(ctx)
			if got := NewRegistry(rule).Analyze(ctx); len(got) != 0 {
				t.Fatalf("unproven evidence=%#v", got)
			}
		})
	}
	ctx := catalogTestJoin()
	registry := NewRegistry(joinColumnWithoutIndexRule{minimumRows: 1000, minimumWork: 10000})
	before, _ := json.Marshal(ctx)
	first := registry.Analyze(ctx)
	for i := 0; i < 5; i++ {
		if got := registry.Analyze(ctx); !reflect.DeepEqual(got, first) {
			t.Fatalf("nondeterministic output=%#v", got)
		}
	}
	after, _ := json.Marshal(ctx)
	if string(before) != string(after) {
		t.Fatal("analysis mutated shared evidence")
	}
	ctx.Relations[0], ctx.Relations[1] = ctx.Relations[1], ctx.Relations[0]
	ctx.Bound.Relations[0], ctx.Bound.Relations[1] = ctx.Bound.Relations[1], ctx.Bound.Relations[0]
	if got := registry.Analyze(ctx); !reflect.DeepEqual(got, first) {
		t.Fatalf("catalog order changed output=%#v", got)
	}
	ctx.Statement.Predicates = append(ctx.Statement.Predicates, ctx.Statement.Predicates[0])
	if got := registry.Analyze(ctx); len(got) != 1 {
		t.Fatalf("duplicate diagnostic=%#v", got)
	}
}

func TestCatalogColumnResolutionRejectsIncompleteAndDuplicateNamespaces(t *testing.T) {
	for _, name := range []string{"incomplete catalog", "duplicate alias with disjoint columns"} {
		t.Run(name, func(t *testing.T) {
			ctx := catalogTestJoin()
			ref := catalogTestRef("", "label")
			if name == "incomplete catalog" {
				ctx.Relations[1].Columns = nil
			} else {
				ctx.Bound.Relations[1].Reference.Alias.Value = "e"
				ctx.Relations[1].Columns = []pgdb.Column{{AttributeNumber: 1, Name: "other"}}
				ref.Relation.Value = "e"
			}
			if _, ok := resolveCatalogColumn(ctx, ref); ok {
				t.Fatal("resolved an incomplete or ambiguous namespace")
			}
		})
	}
	ctx := catalogTestWide()
	ctx.Relations[0].Columns[2].Name = "Label"
	ctx.Relations[0].Statistics[0].Column = "Label"
	ctx.Statement.OrderByTerms[0].Column.Column.Value = "Label"
	ctx.Statement.OrderByTerms[0].Column.Column.Quoted = true
	ctx.Plan.Root.SortKeys[0].Expression = `e."Label"`
	rule := orderByWideValueRule{minimumRows: 1000, minimumWidth: 256}
	catalogAssertIssue(t, NewRegistry(rule).Analyze(ctx), rule.Name(), "events", "Label", "ORDER_BY", "PERFORMANCE", true)
}

func BenchmarkCatalogRules(b *testing.B) {
	registry := NewRegistry(
		orderByWideValueRule{minimumRows: 1000, minimumWidth: 256},
		joinColumnTypeMismatchRule{}, selectWithoutFilterRule{minimumTableRows: 1000, minimumScanRows: 1000},
		joinColumnWithoutIndexRule{minimumRows: 1000, minimumWork: 10000},
		jsonbGINCandidateRule{minimumRows: 1000}, collationMismatchRule{},
	)
	for _, name := range []string{"wide_sort", "nested_loop", "jsonb_filter"} {
		b.Run(name, func(b *testing.B) {
			var ctx *AnalyzeContext
			switch name {
			case "wide_sort":
				ctx = catalogTestWide()
			case "nested_loop":
				ctx = catalogTestJoin()
			default:
				ctx = catalogTestJSONB()
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				registry.Analyze(ctx)
			}
		})
	}
}

func TestCatalogRulesLocalizationAndRequirements(t *testing.T) {
	collation := catalogTestJoin()
	collation.Statement.Predicates[0].Column.Column.Value = "label"
	collation.Statement.Predicates[0].RightColumn.Column.Value = "label"
	types := catalogTestJoin()
	types.Relations[1].Columns[0].TypeOID = 25
	for _, tt := range []struct {
		rule        Rule
		ctx         *AnalyzeContext
		id          string
		requirement Requirement
	}{
		{orderByWideValueRule{minimumRows: 1000, minimumWidth: 256}, catalogTestWide(), "PGOrderByWideValueDescription", RequiresBoth},
		{joinColumnTypeMismatchRule{}, types, "PGJoinColumnTypeMismatchDescription", RequiresMetadata},
		{selectWithoutFilterRule{minimumTableRows: 1000, minimumScanRows: 1000}, catalogTestContext(), "PGSelectWithoutFilterDescription", RequiresBoth},
		{joinColumnWithoutIndexRule{minimumRows: 1000, minimumWork: 10000}, catalogTestJoin(), "PGJoinColumnWithoutIndexDescription", RequiresBoth},
		{jsonbGINCandidateRule{minimumRows: 1000}, catalogTestJSONB(), "PGJSONBGINCandidateDescription", RequiresBoth},
		{collationMismatchRule{}, collation, "PGCollationMismatchDescription", RequiresMetadata},
	} {
		t.Run(tt.rule.Name(), func(t *testing.T) {
			if tt.rule.Requirements() != tt.requirement || len(tt.rule.SubRules()) != 0 {
				t.Fatalf("rule contract=%#v", tt.rule)
			}
			catalog := sqli18n.NewCatalog()
			translations := fstest.MapFS{"zh.toml": &fstest.MapFile{Data: []byte("[" + tt.id + "]\nother = \"catalog-test-zh\"\n")}}
			if err := catalog.LoadTranslateFileFS(translations, "zh.toml"); err != nil {
				t.Fatal(err)
			}
			tt.ctx.Catalog = catalog
			tt.ctx.Language = ""
			english := NewRegistry(tt.rule).Analyze(tt.ctx)
			if len(english) != 1 || english[0].Description.Text == "catalog-test-zh" {
				t.Fatalf("default English=%#v", english)
			}
			tt.ctx.Language = "zh-CN"
			chinese := NewRegistry(tt.rule).Analyze(tt.ctx)
			if len(chinese) != 1 || chinese[0].Description.Text != "catalog-test-zh" {
				t.Fatalf("request language=%#v", chinese)
			}
			tt.ctx.Language = "en"
			if again := NewRegistry(tt.rule).Analyze(tt.ctx); !reflect.DeepEqual(again, english) {
				t.Fatalf("language leaked=%#v", again)
			}
			if got := tt.rule.Analyze(nil); len(got) != 0 {
				t.Fatalf("nil evidence=%#v", got)
			}
		})
	}
}
