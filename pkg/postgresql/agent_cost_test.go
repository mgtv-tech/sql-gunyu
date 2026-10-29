package postgresql

import (
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	pgexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer"
)

func TestAgentBuildsInternalWholeQueryWhatIfWithRequestIdentity(t *testing.T) {
	agent, err := newAnalysisAgentForVersion(defaultAgentOptions(), "17.10", 170010)
	if err != nil {
		t.Fatal(err)
	}
	planning := pgdb.PlanningContext{
		ServerVersionNum: 170010, ServerVersion: "17.10", DatabaseOID: 7, EffectiveRoleOID: 11,
		PlannerSettings: []pgdb.PlannerSetting{{Name: "seq_page_cost", Setting: "1"}, {Name: "random_page_cost", Setting: "4"}},
	}
	relation := &pgdb.Relation{
		OID: 42, Schema: "public", Name: "items", Pages: 100, Tuples: 10000,
		Columns:    []pgdb.Column{{Name: "id", TypeName: "int8"}, {Name: "payload", TypeName: "text"}},
		Statistics: []pgdb.ColumnStatistics{{Column: "id", NDistinct: -1, AverageWidth: 8}, {Column: "payload", AverageWidth: 32}},
	}
	design := pgoptimizer.CandidateDesign{
		Name: "idx_items_id", Schema: "public", Table: "items", AccessMethod: pgoptimizer.AccessMethodBTree,
		Keys: []pgoptimizer.IndexColumn{{Name: "id", Direction: pgoptimizer.DirectionAsc, Nulls: pgoptimizer.NullsLast}}, Include: []string{"payload"},
	}
	ddl, err := pgoptimizer.RenderCreateIndex(design)
	if err != nil {
		t.Fatal(err)
	}
	candidates := []pgoptimizer.RelationCandidates{{Relation: relation, Candidates: []pgoptimizer.IndexCandidate{{
		Design: design, Safe: true, Suggestion: &analysis.Suggestion{ID: "PG.INDEX.idx_items_id", Action: &analysis.Action{Type: analysis.ActionSQL, SQL: ddl}},
	}}}}
	identity := planning.Identity(agent.profile.ID, pgdb.SnapshotDigest([]*pgdb.Relation{relation}))
	plan := &pgexplain.NativePlan{Version: "17.10", Root: &pgexplain.PlanNode{
		NodeType: "Seq Scan", Known: true, RelationOID: 42, Schema: "public", Relation: "items", PlanRows: 1,
		Conditions: []pgexplain.Condition{{Kind: "Filter", Expression: "id = 1"}},
	}}
	got, err := agent.evaluateInternalWhatIf(planning, identity, plan, []*pgdb.Relation{relation}, candidates)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Provider != analysis.CostProviderPostgreSQLInternal || got.Scope != analysis.CostScopeWholeQuery || got.ModelIdentity.CatalogStatisticsDigest != identity.SnapshotDigest || len(got.SelectedSuggestions) != 1 {
		t.Fatalf("what-if=%#v", got)
	}
	report := agent.buildReport(&analysis.Result{Engine: analysis.EnginePostgreSQL, Language: "en", Status: analysis.AnalysisStatusComplete, WhatIf: got}, "CONNECTED", analysis.RequestOptions{})
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(report.Assessment.Evaluations) != len(got.Candidates) {
		t.Fatal("report lost candidate comparisons")
	}
	for _, evaluation := range report.Assessment.Evaluations {
		if evaluation.Baseline == nil || evaluation.Candidate == nil || evaluation.Baseline.Plan == nil || evaluation.Candidate.Plan == nil || evaluation.Comparison == nil {
			t.Fatal("report lost baseline or candidate evidence")
		}
		if evaluation.Baseline.Context.Provider != got.Provider || evaluation.Baseline.Context.ModelIdentity.CatalogStatisticsDigest != identity.SnapshotDigest || evaluation.Baseline.Plan.Summary.TotalCost != got.Baseline.Cost {
			t.Fatal("report changed model identity or baseline cost")
		}
	}
}
