package postgresql

import (
	"context"
	"encoding/json"
	"reflect"
	"sync"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
)

func TestConnectedRequestSelectionGatesIndexPostProcessing(t *testing.T) {
	statement, bound, relations := sharedMigrationCatalog(t, `SELECT * FROM fixture.users WHERE city='North'`)
	plan := &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Seq Scan", Schema: "fixture", Relation: "users", Alias: "users", PlanRows: 100, TotalCost: 2000}}
	for _, tc := range []struct {
		name, disabled string
		selection      []string
		index, star    bool
	}{
		{name: "default positive", index: true, star: true},
		{name: "empty", selection: []string{}},
		{name: "only star", selection: []string{"PG.SELECT_STAR"}, star: true},
		{name: "disabled index", disabled: "PG.INDEX_RECOMMENDATION", star: true},
		{name: "disabled namespace", disabled: "PG"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := DefaultAgentConfig()
			if tc.disabled != "" {
				config.RulePolicy.DisabledRules[tc.disabled] = true
			}
			agent, err := NewAnalysisAgent(context.Background(), "", WithAgentConfig(config))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(agent.Close)
			request := analysis.RequestOptions{RuleNames: tc.selection}
			registry, err := agent.requestRegistry(request)
			if err != nil {
				t.Fatal(err)
			}
			evidence := &optimizer.AnalyzeContext{Statement: statement, Bound: bound, Relations: relations, Plan: plan, Catalog: agent.catalog, Language: "en"}
			before, _ := json.Marshal(evidence)
			issues, _, candidates := agent.analyzeConnectedEvidence(request, registry, evidence)
			indexCount, starCount := 0, 0
			for _, issue := range issues {
				if issue.Rule == "PG.SELECT_STAR" {
					starCount++
				}
				for _, suggestion := range issue.Suggestions {
					if suggestion.Type == analysis.SuggestionIndex {
						indexCount++
					}
				}
			}
			if (len(candidates) > 0) != tc.index || (indexCount > 0) != tc.index || (starCount == 1) != tc.star {
				t.Fatalf("selection=%v disabled=%s candidates=%d index_advice=%d star=%d", tc.selection, tc.disabled, len(candidates), indexCount, starCount)
			}
			if tc.index && (len(candidates) != 1 || len(candidates[0].Candidates) != 1 || candidates[0].Candidates[0].Design.Keys[0].Name != "city") {
				t.Fatalf("default index design lost: %+v", candidates)
			}
			if tc.selection != nil && len(tc.selection) == 0 && len(issues) != 0 {
				t.Fatalf("empty selection emitted Issue: %+v", issues)
			}
			after, _ := json.Marshal(evidence)
			if string(before) != string(after) {
				t.Fatal("selection changed native baseline/catalog/AST evidence")
			}
		})
	}
}

func TestConnectedRequestExplicitIndexSelectionAndIsolation(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	statement, bound, relations := sharedMigrationCatalog(t, `SELECT * FROM fixture.users WHERE city='North'`)
	evidence := &optimizer.AnalyzeContext{Statement: statement, Bound: bound, Relations: relations, Plan: &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Seq Scan", Schema: "fixture", Relation: "users", PlanRows: 100}}, Catalog: agent.catalog, Language: "en"}
	var wait sync.WaitGroup
	for i := 0; i < 12; i++ {
		wait.Add(1)
		go func(i int) {
			defer wait.Done()
			selection := []string{"PG.INDEX_RECOMMENDATION"}
			if i%2 == 0 {
				selection = []string{"PG.SELECT_STAR"}
			}
			request := freezePostgreSQLRequest([]analysis.RequestOption{func(o *analysis.RequestOptions) { o.RuleNames = selection }})
			registry, err := agent.requestRegistry(request)
			if err != nil {
				t.Error(err)
				return
			}
			selection[0] = "caller mutation"
			for j := 0; j < 10; j++ {
				issues, _, candidates := agent.analyzeConnectedEvidence(request, registry, evidence)
				if len(issues) != 1 || issues[0].Rule != request.RuleNames[0] || (len(candidates) == 1) != (i%2 == 1) {
					t.Errorf("request stage selection leaked: %v issues=%+v candidates=%d", request.RuleNames, issues, len(candidates))
					return
				}
			}
		}(i)
	}
	wait.Wait()
	if len(agent.rulePolicy().DisabledRules) != 0 {
		t.Fatal("request changed configured rule policy")
	}
	for _, names := range [][]string{{"PG.INDEX_RECOMMENDATION", "PG.INDEX_RECOMMENDATION"}, {"PG.INDEX_RECOMMENDATION", "PG.UNKNOWN"}} {
		before := append([]string(nil), names...)
		if _, err := agent.requestRegistry(analysis.RequestOptions{RuleNames: names}); err == nil || !reflect.DeepEqual(before, names) {
			t.Fatal("invalid stage selection accepted or mutated")
		}
	}
}
