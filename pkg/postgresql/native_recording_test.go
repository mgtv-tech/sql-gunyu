package postgresql

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestNativeAccessBinding(t *testing.T) {
	for _, tc := range []struct {
		name, sql        string
		schemas, aliases []string
		want             []string
	}{
		{"self aliases", "SELECT a.id FROM public.users a JOIN public.users b ON a.id=b.id", []string{"public", "public"}, []string{"a", "b"}, []string{"BOUND", "BOUND"}},
		{"two schemas", "SELECT a.id FROM public.users a JOIN other.users b ON a.id=b.id", []string{"public", "other"}, []string{"a", "b"}, []string{"BOUND", "BOUND"}},
		{"unknown access", "SELECT id FROM public.users", []string{"public", "public"}, []string{"users", "orphan"}, []string{"BOUND", "UNRESOLVED"}},
		{"ambiguous nested", "SELECT a.id FROM public.users a WHERE EXISTS(SELECT 1 FROM public.users a)", []string{"public", "public"}, []string{"a", "a"}, []string{"UNRESOLVED", "UNRESOLVED"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := parser.Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			relations := []*pgdb.Relation{{OID: 1, Schema: "public", Name: "users"}, {OID: 2, Schema: "other", Name: "users"}}
			bound, err := parser.Bind(statement, []parser.RelationMetadata{{OID: 1, Schema: "public", Name: "users"}, {OID: 2, Schema: "other", Name: "users"}}, []string{"public"})
			if err != nil {
				t.Fatal(err)
			}
			plan := &pgexplain.NativePlan{Version: "16.3", Root: &pgexplain.PlanNode{NodeType: "Append", TotalCost: 42, PlanRows: 2, Known: true}}
			for i, alias := range tc.aliases {
				method, index := "Seq Scan", ""
				if i == 1 {
					method, index = "Index Scan", "users_id_idx"
				}
				plan.Root.Children = append(plan.Root.Children, &pgexplain.PlanNode{NodeType: method, IndexName: index, Schema: tc.schemas[i], Relation: "users", Alias: alias, StartupCost: 7, TotalCost: 9, PlanRows: 1, Known: true})
			}
			accesses := recordNativeAccesses(plan, bound, relations)
			if len(accesses) != 2 {
				t.Fatal(accesses)
			}
			summary := pgexplain.Summarize(plan)
			retainBoundNativeSummary(summary, accesses)
			mapped := 0
			for i, access := range accesses {
				if i == 1 && (access.NativeMethod != "Index Scan" || access.IndexUsed != "users_id_idx") {
					t.Fatal("native access method/index lost")
				}
				if access.Target.BindingStatus != tc.want[i] {
					t.Fatalf("access %d=%+v", i, access)
				}
				if access.Target.BindingStatus == "BOUND" {
					mapped++
					if access.Target.TableID == "" || access.Target.ReferenceID == "" || access.Target.QueryBlockID == "" || access.Target.Location == nil {
						t.Fatal("bound access lost ownership")
					}
				} else if access.Target.TableID != "" {
					t.Fatal("unbound access invented relation")
				}
				if access.RowsExamined != nil || *access.OutputRows != 1 || *access.StartupCost != 7 || *access.TotalCost != 9 {
					t.Fatal("native cost/rows changed scope")
				}
			}
			if len(summary.Relations) != mapped || len(summary.Limitations) != 2-mapped || *summary.TotalCost != 42 {
				t.Fatalf("summary=%+v", summary)
			}
			for _, limitation := range summary.Limitations {
				if limitation.Code != analysis.DiagnosticNotEvaluablePlan || limitation.Stage != analysis.StageExplain || limitation.Feature == "" {
					t.Fatal(limitation)
				}
			}
			agent, err := NewAnalysisAgent(context.Background(), "")
			if err != nil {
				t.Fatal(err)
			}
			defer agent.Close()
			facts := &analysis.Result{SQL: tc.sql, Engine: analysis.EnginePostgreSQL, Language: "en", Status: analysis.AnalysisStatusComplete, NativeExplain: summary, Recording: &analysis.Recording{Tables: buildPostgreSQLTableSnapshots(bound, relations), NativeAccesses: accesses}}
			report := agent.buildReport(facts, "CONNECTED", analysis.RequestOptions{})
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(report)
			if err != nil {
				t.Fatal(err)
			}
			var restored analysis.AnalyzeResult
			if err = json.Unmarshal(raw, &restored); err != nil {
				t.Fatal(err)
			}
			if err = restored.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(report.Assessment.NativePlan.Accesses, restored.Assessment.NativePlan.Accesses) {
				t.Fatal("native occurrence evidence lost in JSON")
			}
			clone := report.Clone()
			clone.Assessment.NativePlan.Accesses[0].Target.Alias = "changed"
			if report.Assessment.NativePlan.Accesses[0].Target.Alias == "changed" {
				t.Fatal("clone shared access")
			}
			clone = report.Clone()
			clone.Assessment.NativePlan.Accesses = append(clone.Assessment.NativePlan.Accesses, clone.Assessment.NativePlan.Accesses[0])
			if clone.ValidateReferences() == nil {
				t.Fatal("duplicate native access identity accepted")
			}
		})
	}
}

func TestHypoPGAccessBindingUsesSQLProvenance(t *testing.T) {
	const sql = "SELECT a.id FROM public.users a WHERE false UNION ALL " +
		"SELECT a.id FROM public.users a UNION ALL " +
		"SELECT a_1.id FROM public.users a_1 UNION ALL " +
		"SELECT b.id FROM other.users b"
	statement, err := parser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	relations := []*pgdb.Relation{{OID: 1, Schema: "public", Name: "users"}, {OID: 2, Schema: "other", Name: "users"}}
	bound, err := parser.Bind(statement, []parser.RelationMetadata{{OID: 1, Schema: "public", Name: "users"}, {OID: 2, Schema: "other", Name: "users"}}, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	whatIf := &analysis.WhatIfEvaluation{Provider: analysis.CostProviderPostgreSQLNativeHypoPG, Candidates: []analysis.CandidateCost{{}}}
	want := []struct{ schema, label, path, reason string }{
		{"other", "b", "0/0", ""},
		{"public", "a", "0/1", "AMBIGUOUS_SOURCE"},
		{"public", "a_1", "0/2", "PLANNER_ALIAS_UNCERTAIN"},
		{"", "b", "0/3", "SOURCE_NOT_BOUND"},
		{"other", "", "0/4", "SOURCE_NOT_BOUND"},
	}
	for _, node := range want {
		whatIf.Candidates[0].NativeAccesses = append(whatIf.Candidates[0].NativeAccesses, analysis.RecordedNativeAccess{Access: analysis.NativeAccess{
			PlanPath: node.path, RelationLabel: node.label, PhysicalRelation: &analysis.RelationRef{Schema: node.schema, Relation: "users"},
		}})
	}
	bindHypoPGAccesses(whatIf, bound, relations)
	for i, node := range whatIf.Candidates[0].NativeAccesses {
		a := node.Access
		if a.BindingReason != want[i].reason || a.Target.PlanPath != want[i].path {
			t.Fatalf("node %d: %+v", i, a)
		}
		if i == 0 {
			if a.Target.BindingStatus != "BOUND" || a.Target.Alias != "b" || a.Target.ReferenceID == "" ||
				a.Target.QueryBlockID == "" || a.SetBranchQueryBlockID != a.Target.QueryBlockID {
				t.Fatalf("reordered plan lost unique set branch: %+v", a)
			}
		} else if a.Target.BindingStatus != "UNRESOLVED" || a.Target.Alias != "" ||
			a.Target.ReferenceID != "" || a.Target.QueryBlockID != "" || a.SetBranchQueryBlockID != "" {
			t.Fatalf("unproved branch received a binding: %+v", a)
		}
	}
}
func TestNativeFieldSeverityAndLanguage(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()
	plan := &pgexplain.NativePlan{Root: &pgexplain.PlanNode{Path: "Plan", NodeType: "Seq Scan", Relation: "users", Alias: "u", PlanRows: 100, TotalCost: 3, Known: true}}
	ref := analysis.MessageRef{ID: "PGSelectStarDescription", Default: "Avoid selecting every column when only a subset is needed."}
	facts := &analysis.Result{Engine: analysis.EnginePostgreSQL, Language: "en", Status: analysis.AnalysisStatusComplete, NativeExplain: pgexplain.Summarize(plan), Recording: &analysis.Recording{NativeAccesses: recordNativeAccesses(plan, nil, nil)}, Issues: []*analysis.Issue{{Rule: "PG.SELECT_STAR", Type: "SELECT_STAR", Source: analysis.IssueSourceAST, Severity: analysis.SeverityError, Description: analysis.Message{Ref: ref, Text: ref.Default}, DescriptionRef: &ref, Targets: []analysis.SQLTarget{{PlanPath: "Plan", BindingStatus: "UNRESOLVED"}}}}}
	report := agent.buildReport(facts, "PROVIDED_RUNTIME_PLAN", analysis.RequestOptions{})
	access := report.Assessment.NativePlan.Accesses[0]
	if access.RelationLabel != "u" || access.Target.BindingStatus != "UNRESOLVED" || access.FieldAnalysis["native_method"].Results[0].Severity != analysis.SeverityError {
		t.Fatalf("access=%+v", access)
	}
	raw, err := json.Marshal(access)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		FieldAnalysis map[string]struct{ Results []struct{ Severity string } } `json:"field_analysis"`
	}
	if err = json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.FieldAnalysis["native_method"].Results[0].Severity != "ERROR" {
		t.Fatal(string(raw))
	}
	clone := report.Clone()
	clone = agent.RenderResult(clone, "zh")
	zh := clone.Assessment.NativePlan.Accesses[0].FieldAnalysis["native_method"].Results[0].Message
	if zh == ref.Default || zh == "" {
		t.Fatal("native field did not rerender")
	}
	if report.Assessment.NativePlan.Accesses[0].FieldAnalysis["native_method"].Results[0].Message != ref.Default {
		t.Fatal("native field clone mutated source")
	}
	clone = agent.RenderResult(clone, "en")
	if clone.Assessment.NativePlan.Accesses[0].FieldAnalysis["native_method"].Results[0].Message != ref.Default {
		t.Fatal("native field English round trip failed")
	}
}

func TestNativeAccessPreservesMissingAndZeroMetrics(t *testing.T) {
	metric := func(value float64) *float64 { return &value }
	for _, tc := range []struct {
		name, fields       string
		start, total, rows *float64
	}{
		{name: "missing"},
		{name: "explicit zero", fields: `,"Startup Cost":0,"Total Cost":0,"Plan Rows":0`, start: metric(0), total: metric(0), rows: metric(0)},
		{name: "mixed", fields: `,"Total Cost":12.5,"Plan Rows":3`, total: metric(12.5), rows: metric(3)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := pgexplain.Decode([]byte(`[{"Plan":{"Node Type":"Seq Scan","Schema":"public","Relation Name":"items"`+tc.fields+`}}]`), "17.10")
			if err != nil {
				t.Fatal(err)
			}
			accesses := recordNativeAccesses(plan, nil, nil)
			if len(accesses) != 1 {
				t.Fatalf("access count=%d", len(accesses))
			}
			got := accesses[0]
			if !reflect.DeepEqual(got.StartupCost, tc.start) || !reflect.DeepEqual(got.TotalCost, tc.total) || !reflect.DeepEqual(got.OutputRows, tc.rows) {
				raw, _ := json.Marshal(got)
				t.Fatalf("unexpected native metrics: %s", raw)
			}
		})
	}
}
