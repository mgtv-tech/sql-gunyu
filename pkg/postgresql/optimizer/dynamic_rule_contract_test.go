package optimizer

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// Native evidence is synthetic and reviewed here; the live migration test
// separately checks PostgreSQL's actual plans and results for these SQL forms.
func TestLiveRuleContracts(t *testing.T) {
	scenarios := migrationLoadScenarios(t, "live/rules.json")
	families := []string{"groupby-orderby-orderby-column-length", "join-buffer", "join-driver-table", "join-full-scan", "join-no-index", "sort-group-filesort", "sort-group-temp-table", "subquery-dependent", "subquery-materialize", "subquery-max-count", "subquery-max-nested", "subquery-no-scalar-subquery", "subquery-not-in-null", "subquery-to-join", "table-index-full-scan", "table-index-implicit-conversion", "table-index-poor-selectivity"}
	for _, family := range families {
		for _, variant := range []string{"boundary", "complex1", "complex2", "minimal", "negative"} {
			id := "dynamic.live.p3-rule-" + family + "-" + variant
			t.Run(id, func(t *testing.T) {
				sql, ok := scenarios[id]
				if !ok {
					t.Fatal("missing source scenario")
				}
				sql = strings.ReplaceAll(sql, "STRAIGHT_JOIN", "JOIN")
				if id == "dynamic.live.p3-rule-subquery-materialize-negative" {
					sql = strings.TrimSuffix(sql, ")")
				} // historical source contains an unmatched closing parenthesis.
				statement, err := parser.Parse(sql)
				if err != nil {
					t.Fatal(err)
				}
				catalog, relations := migrationCommerceCatalog()
				bound, err := parser.Bind(statement, catalog, []string{"public"})
				if err != nil {
					t.Fatal(err)
				}
				ctx := &AnalyzeContext{Statement: statement, Bound: bound, Relations: relations, Language: "en", Catalog: testCatalog(t)}
				migrationJoinPlan(ctx)
				rule, want := migrationLiveRuleEvidence(t, ctx, family, variant)
				english := ""
				for _, language := range []string{"en", "zh-CN"} {
					ctx.Language = language
					issues := NewRegistry(rule).Analyze(ctx)
					if len(issues) != want {
						t.Fatalf("%s issues=%+v want=%d", rule.Name(), issues, want)
					}
					if len(issues) > 0 {
						if language == "en" {
							english = issues[0].Description.Text
						} else if issues[0].Description.Text == english {
							t.Fatal("Chinese message was not localized")
						}
					}
					for _, issue := range issues {
						if issue.Rule != rule.Name() || issue.Type != strings.TrimPrefix(rule.Name(), "PG.") || issue.Description.Text == "" || issue.Source == "" || issue.Category == "" || issue.Clause == "" {
							t.Fatalf("incomplete public fields=%+v", issue)
						}
						for _, suggestion := range issue.Suggestions {
							if suggestion.Action != nil {
								t.Fatalf("rule inferred executable rewrite=%+v", suggestion)
							}
						}
					}
					if !reflect.DeepEqual(issues, NewRegistry(rule).Analyze(ctx)) {
						t.Fatal("unstable output")
					}
				}
			})
		}
	}
}
func migrationLiveRuleEvidence(t *testing.T, ctx *AnalyzeContext, family, variant string) (Rule, int) {
	t.Helper()
	want := 1
	if variant == "negative" {
		want = 0
	}
	leaf := &explain.PlanNode{NodeType: "Seq Scan", Schema: "public", Relation: "orders", Alias: "orders", PlanRows: 100000, TotalCost: 2000}
	switch family {
	case "groupby-orderby-orderby-column-length":
		term := ctx.Statement.OrderByTerms[0]
		alias := term.Column.Relation.Value
		if alias == "" {
			alias = "wide_note"
			if variant == "negative" {
				alias = "tenant"
			}
		}
		scan := &explain.PlanNode{NodeType: "Seq Scan", Schema: "public", Relation: "wide_note", Alias: alias, PlanRows: 100000}
		ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Sort", PlanRows: 100000, SortKeys: []explain.SortKey{{Expression: alias + "." + term.Column.Column.Value}}, Children: []*explain.PlanNode{scan}}}
		return orderByWideValueRule{minimumRows: 1000, minimumWidth: 256}, want
	case "join-buffer", "join-driver-table":
		// PostgreSQL has no STRAIGHT_JOIN or MySQL join buffer. The portable
		// concern is an oversized build side, proven by its native Hash child.
		buildRows := int64(100000)
		if variant == "negative" || family == "join-driver-table" && variant == "boundary" {
			buildRows = 10
			want = 0
		}
		ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Hash Join", Children: []*explain.PlanNode{{NodeType: "Hash", Children: []*explain.PlanNode{{NodeType: "Seq Scan", Schema: "public", Relation: "orders", PlanRows: buildRows, PlanWidth: 1024}}}}}}
		return hashJoinBuildSideLargeRule{minimumRows: 10000, minimumBytes: 64 << 20}, want
	case "join-full-scan":
		want = 0
		walkPlan(ctx.Plan.Root, func(n *explain.PlanNode) {
			if n.NodeType == "Seq Scan" {
				if variant == "negative" {
					n.NodeType = "Index Scan"
				} else {
					want++
				}
			}
		})
		return sequentialScanRule{minimumRows: 1000}, want
	case "join-no-index":
		if variant == "complex1" {
			want = 2
		}
		if variant == "negative" {
			ctx.Relations[3].Indexes = append(ctx.Relations[3].Indexes, catalogTestIndex("btree", "order_id"))
		}
		return joinColumnWithoutIndexRule{minimumRows: 1000, minimumWork: 10000}, want
	case "sort-group-filesort":
		if variant == "negative" {
			ctx.Plan = &explain.NativePlan{Root: leaf}
		} else {
			ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Sort", PlanRows: 100000, Children: []*explain.PlanNode{leaf}}}
		}
		return explicitSortRule{minimumRows: 1000}, want
	case "sort-group-temp-table":
		if variant == "negative" {
			ctx.Plan = &explain.NativePlan{Root: leaf}
		} else {
			ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Aggregate", PlanRows: 4, Children: []*explain.PlanNode{leaf}}}
		}
		return largeAggregationRule{minimumInputRows: 1000}, want
	case "subquery-dependent":
		leaf.ParentRelationship = "SubPlan"
		if variant == "negative" {
			leaf.ParentRelationship = "InitPlan"
			leaf.TotalCost = 10
		}
		ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Seq Scan", Schema: "public", Relation: "customer", Children: []*explain.PlanNode{leaf}}}
		return highCostSubplanRule{minimumCost: 1000}, want
	case "subquery-materialize":
		if variant == "negative" {
			ctx.Plan = &explain.NativePlan{Root: leaf}
		} else {
			ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Materialize", PlanRows: 10000, Children: []*explain.PlanNode{leaf}}}
		}
		return largeMaterializationRule{minimumRows: 1000}, want
	case "subquery-max-count":
		if variant == "boundary" {
			want = 0
		}
		return subqueryCountExceedsRule{maximumCount: 10}, want
	case "subquery-max-nested":
		if variant == "boundary" {
			want = 0
		}
		return subqueryDepthExceedsRule{maximumDepth: 3}, want
	case "subquery-no-scalar-subquery":
		if variant == "complex1" {
			return scalarSubqueryProjectionRule{}, want
		}
		return scalarSubqueryPredicateRule{}, want
	case "subquery-not-in-null":
		return notInSubqueryNullSemanticsRule{}, want
	case "subquery-to-join":
		// Unqualified or simply filtered IN is now reviewable without
		// asserting local ownership or an executable equivalent JOIN.
		want = 0
		if variant == "complex2" || variant == "minimal" || variant == "boundary" {
			want = 1
		}
		return subqueryToJoinCandidateRule{}, want
	case "table-index-full-scan":
		if variant == "boundary" {
			leaf.Relation = "tenant"
			leaf.Alias = "tenant"
			leaf.PlanRows = 1
			ctx.Relations[0].Tuples = 50
		}
		if variant == "negative" {
			leaf.NodeType = "Index Scan"
		}
		ctx.Plan = &explain.NativePlan{Root: leaf}
		return sequentialScanRule{minimumRows: 1000}, want
	case "table-index-implicit-conversion":
		want = 0
		if variant == "complex1" {
			want = 1
			return joinColumnTypeMismatchRule{}, want
		}
		return predicateTypeMismatchRule{}, want
	case "table-index-poor-selectivity":
		leaf.NodeType = "Index Scan"
		leaf.Conditions = []explain.Condition{{Kind: "Index Cond", Expression: "(status = 'completed'::text)"}}
		if variant == "negative" || variant == "boundary" {
			leaf.PlanRows = 1
			want = 0
		}
		ctx.Plan = &explain.NativePlan{Root: leaf}
		return poorIndexScanSelectivityRule{minimumTableRows: 10000, minimumOutputRows: 1000, minimumFraction: 0.3}, want
	}
	t.Fatalf("unmapped source family %s", family)
	return nil, 0
}
