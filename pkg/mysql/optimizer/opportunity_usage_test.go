package optimizer

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestOpportunityAccessUsesStructuredIndexNames(t *testing.T) {
	target := OpportunityTarget{Relation: RelationRef{Database: "test", Table: "orders"}, TableAlias: "o", QueryBlockID: 1}
	design := recordedDesign{Database: "test", Table: "orders", Name: "idx_orders,user"}
	plan := &cost.QueryPlanEstimate{Root: &cost.PlanNode{
		Operator: cost.PlanIndexScan,
		Details:  map[string]any{"database": "test", "table": "orders", "alias": "o"},
		UsedIndexes: []cost.IndexRef{
			{Relation: tableKey("orders"), Table: "orders", Name: "idx_other"},
			{Relation: tableKey("orders"), Table: "orders", Name: design.Name},
		},
	}}
	accesses := modelPlanEstimateFromPlan(plan).Accesses
	if !opportunityAccessUsed(target, design, accesses) {
		t.Fatal("structured multi-index evidence lost the complete index name")
	}
	fragment := design
	fragment.Name = "idx_orders"
	if opportunityAccessUsed(target, fragment, accesses) {
		t.Fatal("index-name fragment became usage evidence")
	}
	encoded, err := json.Marshal(accesses)
	if err != nil {
		t.Fatal(err)
	}
	var restored []ModelAccessSnapshot
	if err := json.Unmarshal(encoded, &restored); err != nil {
		t.Fatal(err)
	}
	if len(restored) != 1 || restored[0].IndexUsed != "idx_other,idx_orders,user" {
		t.Fatal("legacy display field changed")
	}
	if opportunityAccessUsed(target, design, restored) {
		t.Fatal("serialized display text restored private usage authority")
	}
}

func TestRecordOpportunityUsesOccurrenceIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, sql, alias string
		annotated        bool
		wrongBlock       bool
		indexName        string
		accessIndexes    []string
		want             bool
	}{
		{name: "unique_unannotated", sql: "SELECT id FROM orders o", alias: "o", want: true},
		{name: "slash_alias", sql: "SELECT o.id FROM orders o JOIN orders `o/1` ON o.id = `o/1`.id", alias: "o/1", want: true},
		{name: "comma_index", sql: "SELECT id FROM orders o", alias: "o", indexName: "idx_orders,user", want: true},
		{name: "comma_index_in_merge", sql: "SELECT id FROM orders o", alias: "o", indexName: "idx_orders,user", accessIndexes: []string{"idx_other", "idx_orders,user"}, want: true},
		{name: "index_name_fragment_is_not_usage", sql: "SELECT a.id FROM orders a JOIN orders b ON a.id=b.id", alias: "a", indexName: "idx_orders", accessIndexes: []string{"idx_orders,user"}},
		{name: "ambiguous_unannotated", sql: "SELECT id FROM orders o UNION ALL SELECT id FROM orders o", alias: "o"},
		{name: "annotated_occurrence", sql: "SELECT id FROM orders o UNION ALL SELECT id FROM orders o", alias: "o", annotated: true, want: true},
		{name: "wrong_query_block", sql: "SELECT id FROM orders o", alias: "o", annotated: true, wrongBlock: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := buildGlobalCostContext(t, tc.sql, nil)
			var table *explain.VirtualTable
			for _, candidate := range ctx.physicalTables() {
				if relationAlias(candidate) == tc.alias {
					table = candidate
					break
				}
			}
			if table == nil {
				t.Fatal("fixture target is missing")
			}
			o := newIndexOpportunity(table)
			o.Suggestions = []*Suggestion{{ID: "suggestion", Database: "test", Table: "orders", IndexColumns: []string{"user_id"}}}
			inputs := collectEvaluationInputs(nil, []*OptimizationOpportunity{o})
			name := tc.indexName
			if name == "" {
				name = "idx_orders_user"
			}
			key := relationKeyOf(table)
			candidate := &globalIndexCandidate{Relation: key, Database: key.Database, Table: key.Table, Index: &db.VirtualIndex{Name: name}, Sources: []CandidateSource{candidateSource(&inputs[0].Origin, inputs[0].Suggestion)}}
			indexes := tc.accessIndexes
			if indexes == nil {
				indexes = []string{name}
			}
			node := &cost.PlanNode{Operator: cost.PlanIndexScan, Details: map[string]any{"database": key.Database, "table": key.Table, "alias": tc.alias}}
			for _, index := range indexes {
				node.UsedIndexes = append(node.UsedIndexes, cost.IndexRef{Relation: key, Table: key.Table, Name: index})
			}
			if tc.annotated {
				block := queryBlockID(table)
				if tc.wrongBlock {
					block++
				}
				node.Details["query_block_id"] = block
			}
			plan := &cost.QueryPlanEstimate{Root: node, UsedIndexes: []cost.IndexRef{{Relation: key, Table: key.Table, Name: name}}}
			if tc.name == "index_name_fragment_is_not_usage" {
				// The candidate is used elsewhere, not by the opportunity's occurrence.
				other := &cost.PlanNode{Operator: cost.PlanIndexScan, Details: map[string]any{"database": key.Database, "table": key.Table, "alias": "b"}, UsedIndexes: plan.UsedIndexes}
				plan.Root = &cost.PlanNode{Operator: cost.PlanNestedLoopJoin, Children: []*cost.PlanNode{node, other}}
			}
			state := candidateOutcomeState{Search: &globalSearchResult{BestPlan: plan}, Recommended: []*globalIndexCandidate{candidate}}
			got := recordOpportunityUses(ctx, inputs, state)[opportunityUseKey(inputs[0])]
			if got != tc.want {
				t.Fatalf("opportunity usage = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOpportunityImprovementQuotedIdentifiers(t *testing.T) {
	for _, name := range []string{"orders", "orders,archive"} {
		t.Run(name, func(t *testing.T) {
			info := globalCostTableInfo(name, 100000, map[string]int64{"id": 100000, "user_id": 10000})
			sql := "SELECT id FROM `" + name + "` o WHERE user_id=42"
			raw, err := parser.ParseOneStmt(sql)
			if err != nil {
				t.Fatal(err)
			}
			stmt := parser.ConvertTiDBStmtToCustom(raw)
			columns := map[string][]string{name: {"id", "user_id"}}
			columns[strings.ToLower(name)] = []string{"id", "user_id"}
			canonicalizer := relation.MustCanonicalizer(1)
			vt, err := explain.NewVirtualTableBuilder().WithDefaultDatabase("test").WithCanonicalizer(canonicalizer).WithColumnProvider(globalCostColumnProvider{columns: columns}).BuildVirtualTable(stmt)
			if err != nil {
				t.Fatal(err)
			}
			ctx := &AnalyzeContext{SQL: sql, Stmt: stmt, Schema: "test", VTable: vt, TableInfos: map[relation.Key]*db.TableInfo{canonicalizer.Key("test", name): info}, OptimizationConfig: DefaultOptimizationConfig()}
			ctx.OptimizationConfig.MinImprovementPercent = 0
			o := newIndexOpportunity(ctx.physicalTables()[0])
			s := buildIndexSuggestion(&AdvisorContext{AnalyzeContext: ctx}, name, &candidateIndex{columnNames: []string{"user_id"}}, "", info)
			if s == nil {
				t.Fatal("missing index suggestion")
			}
			o.Suggestions = []*Suggestion{s}
			inputs := collectEvaluationInputs(nil, []*OptimizationOpportunity{o})
			w := computeWhatIfEvaluation(ctx, inputs)
			if len(w.SelectedSuggestions) != 1 || !w.opportunityUses[opportunityUseKey(inputs[0])] {
				t.Fatalf("selected candidate lost attribution: selected=%v uses=%v", w.SelectedSuggestions, w.opportunityUses)
			}
			facts := &OptimizeResult{SQL: sql, Database: ctx.Schema, Language: "en", Status: AnalysisStatusComplete, opportunities: []*OptimizationOpportunity{o}, TablesAnalyzed: extractRelationRefs(ctx), WhatIf: w}
			report := BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			if len(report.Issues) != 1 || report.Issues[0].Code != string(IssueIndexDesignImprovement) {
				t.Fatalf("qualified index improvement lost: issues=%+v", report.Issues)
			}
		})
	}
}
