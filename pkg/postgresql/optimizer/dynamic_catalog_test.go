package optimizer

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestDynamicCatalog(t *testing.T) {
	scenarios := migrationLoadScenarios(t, "dynamic/metadata.json")
	families := []struct {
		name string
		rule Rule
	}{
		{"dml.insert_autoincrement", identityColumnExplicitValueRule{}},
		{"groupby_orderby.orderby_column_length", orderByWideValueRule{minimumRows: 1000, minimumWidth: 256}},
		{"where_audit.check_has_index", whereColumnWithoutIndexRule{}},
		{"where_audit.check_index_val_type", predicateTypeMismatchRule{}},
		{"where_audit.combine_index_leftmost", compositeIndexLeadingColumnRule{}},
	}
	for _, family := range families {
		for _, variant := range []string{"boundary", "minimal", "negative", "nested", "nested2"} {
			id := "dynamic.legacy." + family.name + "." + variant
			t.Run(id, func(t *testing.T) {
				sql, ok := scenarios[id]
				if !ok {
					t.Fatal("missing source scenario")
				}
				ctx := migrationDynamicContext(t, sql)
				if family.name == "where_audit.combine_index_leftmost" {
					ctx.Relations[0].Indexes = append(ctx.Relations[0].Indexes, catalogTestIndex("btree", "name", "age", "city"))
				}
				want := 1
				if variant == "negative" || strings.HasPrefix(family.name, "groupby_orderby") {
					want = 0
				}
				english := ""
				for _, language := range []string{"en", "zh-CN"} {
					ctx.Language = language
					issues := NewRegistry(family.rule).Analyze(ctx)
					if len(issues) != want {
						t.Fatalf("language=%s issues=%+v want=%d conditions=%+v", language, issues, want, ctx.Statement.Conditions)
					}
					if len(issues) > 0 {
						if language == "en" {
							english = issues[0].Description.Text
						} else if issues[0].Description.Text == english {
							t.Fatal("Chinese message was not localized")
						}
					}
					for _, issue := range issues {
						if issue.Rule != family.rule.Name() || issue.Type != strings.TrimPrefix(family.rule.Name(), "PG.") || issue.Source != analysis.IssueSourceCombined || issue.Schema != "public" || issue.Table != "users" || issue.Column == "" || issue.Location == nil || issue.Description.Text == "" {
							t.Fatalf("fields=%+v", issue)
						}
						for _, suggestion := range issue.Suggestions {
							if suggestion.Action != nil {
								t.Fatalf("unproved rewrite: %+v", suggestion)
							}
						}
					}
					if !reflect.DeepEqual(issues, NewRegistry(family.rule).Analyze(ctx)) {
						t.Fatal("unstable repeated diagnostics")
					}
				}
			})
		}
	}
}
func migrationDynamicContext(t *testing.T, sql string) *AnalyzeContext {
	t.Helper()
	statement, err := parser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	var catalog []parser.RelationMetadata
	var relations []*pgdb.Relation
	for i, name := range []string{"users", "orders", "profiles", "logs"} {
		relation := testRelation(uint32(200+i), name, "id", "user_id", "account_id", "name", "nick", "age", "city", "status", "created_at", "note", "user_name", "order_id", "profile_id")
		for j := range relation.Columns {
			c := &relation.Columns[j]
			c.TypeOID = 20
			c.TypeName = "int8"
			switch c.Name {
			case "name", "nick", "city", "note", "user_name":
				c.TypeOID = 25
				c.TypeName = "text"
			case "created_at":
				c.TypeOID = 1114
				c.TypeName = "timestamp"
			}
			if c.Name == "id" && name == "users" {
				c.Identity = "d"
			}
		}
		relation.Tuples = 100000
		relation.Kind = "r"
		relation.Indexes = []pgdb.Index{catalogTestIndex("btree", "id")}
		catalog = append(catalog, parser.RelationMetadata{OID: relation.OID, Schema: relation.Schema, Name: name})
		relations = append(relations, relation)
	}
	bound, err := parser.Bind(statement, catalog, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	return &AnalyzeContext{Statement: statement, Bound: bound, Relations: relations, Language: "en", Catalog: testCatalog(t)}
}

func TestDynamicJoinCatalog(t *testing.T) {
	scenarios := migrationLoadScenarios(t, "dynamic/metadata.json")
	for _, family := range []string{"on_col_type", "on_not_index"} {
		for _, variant := range []string{"boundary", "minimal", "negative", "nested", "nested2"} {
			id := "dynamic.legacy.join_static." + family + "." + variant
			t.Run(id, func(t *testing.T) {
				ctx := migrationDynamicContext(t, scenarios[id])
				if family == "on_col_type" {
					for i := range ctx.Relations[1].Columns {
						c := &ctx.Relations[1].Columns[i]
						if c.Name == "user_id" || c.Name == "account_id" {
							c.TypeOID = 25
							c.TypeName = "text"
						}
					}
				}
				migrationJoinPlan(ctx)
				var rule Rule = joinColumnTypeMismatchRule{}
				want := 1
				if family == "on_not_index" {
					rule = joinColumnWithoutIndexRule{minimumRows: 1000, minimumWork: 10000}
					if variant == "nested2" {
						want = 2
					}
				}
				if variant == "negative" {
					want = 0
				}
				issues := NewRegistry(rule).Analyze(ctx)
				if len(issues) != want {
					t.Fatalf("issues=%+v want=%d predicates=%+v", issues, want, ctx.Statement.Predicates)
				}
				for _, issue := range issues {
					if issue.Rule != rule.Name() || issue.Source != analysis.IssueSourceCombined || issue.Schema != "public" || issue.Table == "" || issue.Column == "" || issue.Clause != "JOIN" || issue.Severity != analysis.SeverityWarning || issue.Location == nil || len(issue.Suggestions) != 0 {
						t.Fatalf("diagnostic fields=%+v", issue)
					}
				}
			})
		}
	}
}

// The native evidence intentionally uses a left-deep join: PostgreSQL can
// reorder INNER joins even when SQL contains a parenthesized right subtree.
func migrationJoinPlan(ctx *AnalyzeContext) {
	var leaves []*explain.PlanNode
	for _, binding := range ctx.Bound.Relations {
		if binding.IsCTE || binding.OID == 0 {
			continue
		}
		alias := binding.Reference.Alias.Value
		if alias == "" {
			alias = binding.Reference.Name.Value
		}
		leaves = append(leaves, &explain.PlanNode{NodeType: "Seq Scan", Schema: "public", Relation: binding.Reference.Name.Value, Alias: alias, RelationOID: binding.OID, PlanRows: 1000})
	}
	if len(leaves) == 0 {
		return
	}
	root := leaves[0]
	root.PlanRows = 10
	var conditions []explain.Condition
	for _, p := range catalogJoinPredicates(ctx.Statement) {
		if !p.ColumnComparison {
			continue
		}
		left, right := p.Column, p.RightColumn
		if physical, ok := ctx.Statement.DirectColumnProvenance(left); ok {
			left = physical
		}
		if physical, ok := ctx.Statement.DirectColumnProvenance(right); ok {
			right = physical
		}
		conditions = append(conditions, explain.Condition{Kind: "Join Filter", Expression: "(" + left.Relation.Value + "." + left.Column.Value + " = " + right.Relation.Value + "." + right.Column.Value + ")"})
	}
	for _, leaf := range leaves[1:] {
		root.ParentRelationship = "Outer"
		leaf.ParentRelationship = "Inner"
		root = &explain.PlanNode{NodeType: "Nested Loop", PlanRows: 1000, Conditions: conditions, Children: []*explain.PlanNode{root, leaf}}
	}
	ctx.Plan = &explain.NativePlan{Root: root}
}
