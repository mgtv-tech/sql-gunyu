//go:build postgresql_integration

package postgresql

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgnative "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/cost/native_hypopg"
)

func TestAgentHypoPGIndexAlternativesAndBudget(t *testing.T) {
	const schema = "sql_gunyu_index_alternatives"
	ctx, dsn, extension := setupAgentHypoPGLive(t, true, schema)
	agent := connectAgentHypoPGLive(t, ctx, dsn, HypoPGRequired)
	pool := agent.store.SQLDB()
	exec := func(t *testing.T, query string) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	analyze := func(t *testing.T, query string) (*analysis.AnalyzeResult, *pgCandidatePlanObserver) {
		t.Helper()
		factory := &pgCandidatePlanObserver{Factory: pgnative.NewSQLFactory(pool)}
		original := agent.hypoPGProvider
		agent.hypoPGProvider = pgnative.NewProvider(factory)
		defer func() { agent.hypoPGProvider = original }()
		pid := agentHypoPGLivePID(t, ctx, pool)
		report, err := agent.Analyze(ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		assertAgentHypoPGLiveClean(t, ctx, pool, extension.Schema, pid)
		requireAgentHypoPGValidReport(t, report)
		wire, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		var decoded analysis.AnalyzeResult
		if err := json.Unmarshal(wire, &decoded); err != nil {
			t.Fatal(err)
		}
		return &decoded, factory
	}

	t.Run("same_table_layouts_are_evaluated_independently", func(t *testing.T) {
		const table = schema + ".events"
		exec(t, "CREATE TABLE "+table+" (tenant_id int, kind int, event_key int, payload text)")
		exec(t, "INSERT INTO "+table+" SELECT g%251,(g/251)%4,g,repeat('p',64) FROM generate_series(1,24000) g")
		exec(t, "VACUUM (ANALYZE) "+table)
		var designs map[string]string
		for _, predicate := range []string{
			"tenant_id=42 AND kind=1 AND event_key>=10000",
			"kind=2 AND event_key>=11000 AND tenant_id=73",
		} {
			report, native := analyze(t, "SELECT payload, event_key FROM "+table+" WHERE "+predicate+" ORDER BY event_key DESC NULLS LAST LIMIT 5")
			if report.Execution.Stages[5].Status != analysis.ExecutionStatusCompleted || len(report.Tables) != 1 ||
				len(report.Assessment.Evaluations) != 3 ||
				len(native.plans) != 4 || len(native.indexNames) != 3 {
				t.Fatalf("expected three separate HypoPG designs and one baseline: stage=%+v candidates=%d evaluations=%d plans=%d creates=%d",
					report.Execution.Stages[5], len(report.Assessment.Candidates), len(report.Assessment.Evaluations), len(native.plans), len(native.indexNames))
			}

			want := map[string][]string{
				"tenant_id,kind,event_key|payload": {"tenant_id", "kind", "event_key"},
				"tenant_id,kind,event_key|":        {"tenant_id", "kind", "event_key"},
				"kind,tenant_id,event_key|payload": {"kind", "tenant_id", "event_key"},
			}
			byAction := make(map[string]string)
			current := make(map[string]string)
			names := make(map[string]bool)
			for _, candidate := range report.Assessment.Candidates {
				if candidate.Kind != "INDEX" {
					continue
				}
				if len(candidate.Actions) != 1 || len(candidate.EvaluationIDs) != 1 || candidate.Disposition != "ADVISORY_ONLY" {
					t.Fatalf("layout is missing its own evaluation: %+v", candidate)
				}
				action := candidate.Actions[0]
				if action.Index == nil || action.Target.TableID != report.Tables[0].ID || names[action.Index.Name] {
					t.Fatalf("layout lost table identity or has a duplicate name: %+v", action)
				}
				names[action.Index.Name] = true
				var cols []string
				for _, key := range action.Index.Keys {
					cols = append(cols, key.Column)
				}
				shape := strings.Join(cols, ",") + "|" + strings.Join(action.Index.Include, ",")
				expected, ok := want[shape]
				if !ok || !slices.Equal(action.Target.Columns, expected) ||
					action.Index.Keys[2].Direction != "DESC" || action.Index.Keys[2].NullOrdering != "NULLS LAST" {
					t.Fatalf("unexpected physical design: %+v (%s)", action, shape)
				}
				delete(want, shape)
				byAction[action.ID], current[shape] = shape, action.Index.Name
			}
			if len(want) != 0 {
				t.Fatalf("missing structured index designs: %v", want)
			}
			for _, e := range report.Assessment.Evaluations {
				if len(e.Scenario.ActionIDs) != 1 || byAction[e.Scenario.ActionIDs[0]] == "" {
					t.Fatalf("alternative layout was combined with a competing layout: %+v", e)
				}
				id := e.Scenario.ActionIDs[0]
				checkPgScenario(t, e, []string{id}, []string{id})
				if !slices.Equal(e.Candidate.UsedIndexes, []string{current[byAction[id]]}) {
					t.Fatalf("native adoption attributed to another same-table design: %+v", e.Candidate)
				}
			}
			if designs != nil {
				for shape, name := range current {
					if designs[shape] != name {
						t.Fatalf("literals or predicate order changed designs: %v vs %v", designs, current)
					}
				}
			}
			designs = current
		}
	})

	t.Run("default_budget_names_the_unsearched_design", func(t *testing.T) {
		var branches []string
		for i := 1; i <= 9; i++ {
			table := fmt.Sprintf("%s.budget_%02d", schema, i)
			columns := "id int, tag int"
			if i == 9 {
				columns = "id int PRIMARY KEY, tag int"
			}
			exec(t, "CREATE TABLE "+table+" ("+columns+")")
			exec(t, "INSERT INTO "+table+" SELECT g,g%37 FROM generate_series(1,2000) g")
			exec(t, "ANALYZE "+table)
			// An explicit leading order key keeps this budget fixture at one
			// design per branch, including the branch with an existing PK.
			branches = append(branches, "(SELECT id FROM "+table+" WHERE id=42 AND tag=5 ORDER BY id)")
		}
		report, native := analyze(t, strings.Join(branches, " UNION ALL "))
		stage := report.Execution.Stages[5]
		if stage.Status != analysis.ExecutionStatusPartial || stage.ReasonCode != "SEARCH_INCOMPLETE" ||
			len(report.Assessment.Candidates) != 9 || len(report.Assessment.Evaluations) != 10 ||
			len(native.plans) != 11 || len(native.indexNames) != 12 {
			t.Fatalf("search did not enforce 8 singles and 2 pairs: stage=%+v candidates=%d evaluations=%d plans=%d creates=%d",
				stage, len(report.Assessment.Candidates), len(report.Assessment.Evaluations), len(native.plans), len(native.indexNames))
		}
		var target string
		for _, table := range report.Tables {
			if table.Identity.Name == "budget_09" {
				target = table.ID
			}
		}
		var omittedID string
		for _, candidate := range report.Assessment.Candidates {
			if len(candidate.Actions) != 1 || candidate.Actions[0].Index == nil {
				t.Fatalf("search lost its structured design: %+v", candidate)
			}
			if candidate.Actions[0].Target.TableID == target {
				if candidate.Disposition != "NOT_EVALUATED" || candidate.FinalDecision.ReasonCode != "SEARCH_INCOMPLETE" ||
					len(candidate.EvaluationIDs) != 0 || len(candidate.IssueIDs) != 0 {
					t.Fatalf("excluded design does not have the budget reason and native-only target: %+v", candidate)
				}
				omittedID = candidate.ID
			} else if candidate.Disposition != "ADVISORY_ONLY" || len(candidate.EvaluationIDs) == 0 {
				t.Fatalf("budget changed an evaluated candidate: %+v", candidate)
			}
		}
		if omittedID == "" || !slices.ContainsFunc(report.Assessment.Limitations, func(n analysis.Notice) bool { return n.Code == "SEARCH_INCOMPLETE" }) {
			t.Fatal("missing skipped design or overall budget notice")
		}
		chinese := agent.RenderResult(report, "zh-CN")
		if !slices.ContainsFunc(chinese.Assessment.Candidates, func(c analysis.CandidateReport) bool {
			return c.ID == omittedID && strings.Contains(c.FinalDecision.Message.Text, "尚未评估")
		}) || !slices.ContainsFunc(chinese.Assessment.Limitations, func(n analysis.Notice) bool {
			return n.Code == "SEARCH_INCOMPLETE" && strings.Contains(n.Message.Text, "搜索预算")
		}) {
			t.Fatal("budget reason did not survive report rendering in Chinese")
		}
		var unexpectedIndexes int
		err := pool.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_indexes
			WHERE schemaname=$1 AND NOT (tablename='budget_09' AND indexname='budget_09_pkey')`, schema).Scan(&unexpectedIndexes)
		if err != nil || unexpectedIndexes != 0 {
			t.Fatalf("unexpected physical indexes: count=%d err=%v", unexpectedIndexes, err)
		}
	})
}
