//go:build postgresql_integration

package postgresql

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgnative "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/cost/native_hypopg"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

func TestAgentHypoPGIndexCandidateAttribution(t *testing.T) {
	const schema = "sql_gunyu_index_attribution"
	ctx, dsn, extension := setupAgentHypoPGLive(t, true, schema)
	agent := connectAgentHypoPGLive(t, ctx, dsn, HypoPGRequired)
	pool := agent.store.SQLDB()
	for _, sql := range []string{
		"CREATE TABLE " + schema + ".accounts (id bigint PRIMARY KEY)",
		"INSERT INTO " + schema + ".accounts SELECT g FROM generate_series(1,4000) g",
		"CREATE TABLE " + schema + ".events (id bigint PRIMARY KEY, account_id bigint NOT NULL, tenant_id int NOT NULL, kind int NOT NULL, event_key bigint, event_score int, payload text NOT NULL)",
		"INSERT INTO " + schema + ".events SELECT g, g%400+1, g%251, (g/251)%4, g, g%907, repeat('p',64) FROM generate_series(1,24000) g",
		"VACUUM (ANALYZE) " + schema + ".accounts",
		"VACUUM (ANALYZE) " + schema + ".events",
	} {
		if _, err := pool.ExecContext(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		check, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var indexes string
		query := `SELECT coalesce(string_agg(indexname, ',' ORDER BY indexname), '') FROM pg_catalog.pg_indexes WHERE schemaname=$1`
		err := pool.QueryRowContext(check, query, schema).Scan(&indexes)
		if err != nil || indexes != "accounts_pkey,events_pkey" {
			t.Errorf("fixture physical indexes changed: names=%q err=%v", indexes, err)
		}
	})

	analyze := func(t *testing.T, sql string, options ...analysis.RequestOption) *analysis.AnalyzeResult {
		t.Helper()
		pid := agentHypoPGLivePID(t, ctx, pool)
		report, err := agent.Analyze(ctx, sql, options...)
		if err != nil {
			t.Fatal(err)
		}
		if report.Execution.Stages[5].Status != analysis.ExecutionStatusCompleted || report.Assessment.NativePlan == nil {
			t.Fatalf("native evaluation did not complete: %+v", report.Execution)
		}
		assertAgentHypoPGLiveClean(t, ctx, pool, extension.Schema, pid)
		wire, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		var decoded analysis.AnalyzeResult
		if err := json.Unmarshal(wire, &decoded); err != nil {
			t.Fatal(err)
		}
		if err := decoded.ValidateResult(); err != nil {
			t.Fatal(err)
		}
		return &decoded
	}
	observe := func(t *testing.T, sql string, options ...analysis.RequestOption) (*analysis.AnalyzeResult, *pgCandidatePlanObserver) {
		t.Helper()
		factory := &pgCandidatePlanObserver{Factory: pgnative.NewSQLFactory(pool)}
		original := agent.hypoPGProvider
		agent.hypoPGProvider = pgnative.NewProvider(factory)
		defer func() { agent.hypoPGProvider = original }()
		report := analyze(t, sql, options...)
		requirePgObservedCandidatePlans(t, report, factory)
		return report, factory
	}
	t.Run("ordered_covering_design_is_value_independent", func(t *testing.T) {
		const selectEvents = "SELECT e.tenant_id, e.payload, e.event_key, e.payload FROM " + schema + ".events e WHERE "
		const orderEvents = " ORDER BY e.event_key DESC NULLS LAST LIMIT 5"
		wantKeys := []analysis.IndexKeyPart{
			{Column: "tenant_id", Direction: "ASC", NullOrdering: "NULLS LAST"},
			{Column: "kind", Direction: "ASC", NullOrdering: "NULLS LAST"},
			{Column: "event_key", Direction: "DESC", NullOrdering: "NULLS LAST"},
		}
		var first *analysis.IndexDefinition
		for _, predicate := range []string{
			"e.kind=1 AND e.event_key>=10000 AND e.tenant_id=42",
			"e.tenant_id=73 AND e.event_key>=11000 AND e.kind=2",
		} {
			report := analyze(t, selectEvents+predicate+orderEvents)
			a := requirePgIndexAction(t, report, schema, "events", wantKeys, []string{"payload"})
			if first == nil {
				first = a.Index
			} else if first.Name != a.Index.Name || !slices.Equal(first.Keys, a.Index.Keys) || !slices.Equal(first.Include, a.Index.Include) {
				t.Fatalf("changing literals or predicate order altered the persistent design: %v -> %v", first, a.Index)
			}
			if len(report.Assessment.Evaluations) != 3 {
				t.Fatalf("ordered design evaluations=%+v", report.Assessment.Evaluations)
			}
			at := slices.IndexFunc(report.Assessment.Evaluations, func(e analysis.EvaluationReport) bool {
				return slices.Equal(e.Scenario.ActionIDs, []string{a.ID})
			})
			if at < 0 {
				t.Fatal("preferred covering layout lost its independent comparison")
			}
			checkPgScenario(t, report.Assessment.Evaluations[at], []string{a.ID}, []string{a.ID})
		}
	})

	t.Run("left_join_lookup_belongs_to_inner_table", func(t *testing.T) {
		const from = "SELECT a.id,e.payload FROM " + schema + ".accounts a LEFT JOIN " + schema + ".events e ON "
		const tail = " WHERE a.id=42 ORDER BY e.event_key DESC NULLS LAST LIMIT 5"
		var names []string
		for _, on := range []string{
			"e.account_id=a.id AND e.kind=1 AND e.event_key>=10000 AND e.event_score BETWEEN 300 AND 800",
			"e.event_score BETWEEN 200 AND 900 AND e.event_key>=11000 AND e.kind=2 AND a.id=e.account_id",
		} {
			report, native := observe(t, from+on+tail)
			refs := requirePgNativeOccurrences(t, report, map[string]pgExpectedOccurrence{
				"a": {"accounts", "qb:0"}, "e": {"events", "qb:0"},
			})
			if refs["a"].IndexUsed != "accounts_pkey" || len(report.Assessment.Evaluations) != 3 ||
				len(native.plans) != 4 || len(native.indexNames) != 3 {
				t.Fatalf("expected left join baseline and three isolated alternatives: refs=%+v plans=%d creates=%d", refs, len(native.plans), len(native.indexNames))
			}
			first := pgAscendingKeys("account_id", "kind", "event_key", "event_score")
			first[2].Direction = "DESC"
			second := slices.Clone(first)
			second[2], second[3] = second[3], second[2]
			actions := []analysis.ActionDefinition{
				requirePgIndexAction(t, report, schema, "events", first, []string{"payload"}),
				requirePgIndexAction(t, report, schema, "events", first, nil),
				requirePgIndexAction(t, report, schema, "events", second, []string{"payload"}),
			}
			var current []string
			for _, action := range actions {
				current = append(current, action.Index.Name)
				requirePgCandidateSource(t, report, action, refs["e"])
				root, name := requirePgObservedSingle(t, report, native, action, 3)
				requirePgHypotheticalAccess(t, root, "e", schema, "events", name)
				requirePgPhysicalAccess(t, root, "a", "accounts_pkey")
			}
			if names != nil && !slices.Equal(names, current) {
				t.Fatalf("predicate order or values changed designs: %v vs %v", names, current)
			}
			names = current
		}
	})

	t.Run("self_join_keeps_separate_designs_for_both_occurrences", func(t *testing.T) {
		query := "SELECT a.event_key,b.payload FROM " + schema + ".events a JOIN " + schema + ".events b ON b.account_id=a.event_key WHERE a.tenant_id=42 AND a.event_key BETWEEN 1 AND 500 AND b.kind=1"
		report, native := observe(t, query)
		refs := requirePgNativeOccurrences(t, report, map[string]pgExpectedOccurrence{
			"a": {"events", "qb:0"}, "b": {"events", "qb:0"},
		})
		outer := requirePgIndexAction(t, report, schema, "events", pgAscendingKeys("event_key", "tenant_id"), nil)
		cover := requirePgIndexAction(t, report, schema, "events", pgAscendingKeys("account_id", "kind"), []string{"payload"})
		narrow := requirePgIndexAction(t, report, schema, "events", pgAscendingKeys("account_id", "kind"), nil)
		if refs["a"].Target.ReferenceID == refs["b"].Target.ReferenceID ||
			outer.Target.TableID != refs["a"].Target.TableID || cover.Target.TableID != refs["b"].Target.TableID ||
			outer.Target.ReferenceID != "" || cover.Target.ReferenceID != "" ||
			len(report.Assessment.Evaluations) != 5 || len(native.plans) != 6 || len(native.indexNames) != 7 {
			t.Fatalf("self join lost designs, native references, or eligible combinations: outer=%+v inner=%+v refs=%+v plans=%d creates=%d",
				outer, cover, refs, len(native.plans), len(native.indexNames))
		}
		requirePgCandidateSource(t, report, outer, refs["a"])
		root, name := requirePgObservedSingle(t, report, native, outer, 3)
		requirePgHypotheticalAccess(t, root, "a", schema, "events", name)
		requirePgPhysicalAccess(t, root, "b", "")
		for _, action := range []analysis.ActionDefinition{cover, narrow} {
			requirePgCandidateSource(t, report, action, refs["b"])
			root, name := requirePgObservedSingle(t, report, native, action, 3)
			requirePgHypotheticalAccess(t, root, "b", schema, "events", name)
			requirePgPhysicalAccess(t, root, "a", "")
		}
		for _, e := range report.Assessment.Evaluations {
			if len(e.Scenario.ActionIDs) == 1 {
				continue
			}
			inner := cover.ID
			if slices.Contains(e.Scenario.ActionIDs, narrow.ID) {
				inner = narrow.ID
			}
			checkPgScenario(t, e, []string{outer.ID, inner}, []string{outer.ID, inner})
		}
	})

	t.Run("correlated_scalar_adopts_only_at_inner_access", func(t *testing.T) {
		const correlated = "(SELECT avg(i.id) FROM " + schema + ".events i WHERE i.account_id=o.account_id AND i.kind=1 AND i.event_key>=1000 AND i.event_score>100)"
		const outer = " FROM " + schema + ".events o WHERE o.id BETWEEN 1 AND 8"
		for _, tc := range []struct{ name, sql string }{
			{"projection", "SELECT o.id," + correlated + outer},
			{"filter", "SELECT o.id" + outer + " AND o.event_key < " + correlated},
		} {
			t.Run(tc.name, func(t *testing.T) {
				report, native := observe(t, tc.sql)
				refs := requirePgNativeOccurrences(t, report, map[string]pgExpectedOccurrence{
					"o": {"events", "qb:0"}, "i": {"events", "qb:1"},
				})
				if refs["o"].IndexUsed != "events_pkey" || refs["i"].Target.TableID != refs["o"].Target.TableID ||
					len(report.Assessment.Evaluations) != 3 || len(native.plans) != 4 || len(native.indexNames) != 3 {
					t.Fatalf("correlated lookup lost separate occurrence or designs: refs=%+v plans=%d creates=%d", refs, len(native.plans), len(native.indexNames))
				}
				first := pgAscendingKeys("account_id", "kind", "event_score", "event_key")
				second := pgAscendingKeys("account_id", "kind", "event_key", "event_score")
				for _, action := range []analysis.ActionDefinition{
					requirePgIndexAction(t, report, schema, "events", first, []string{"id"}),
					requirePgIndexAction(t, report, schema, "events", first, nil),
					requirePgIndexAction(t, report, schema, "events", second, []string{"id"}),
				} {
					requirePgCandidateSource(t, report, action, refs["i"])
					root, name := requirePgObservedSingle(t, report, native, action, 3)
					requirePgHypotheticalAccess(t, root, "i", schema, "events", name)
					requirePgPhysicalAccess(t, root, "o", "events_pkey")
				}
			})
		}
	})

	t.Run("correlated_order_by_prefers_the_ordered_range", func(t *testing.T) {
		const subquery = "(SELECT i.id FROM " + schema + ".events i WHERE i.account_id=o.account_id AND i.kind=1 " +
			"AND i.event_score>100 AND i.event_key>=1000 ORDER BY i.event_key DESC NULLS LAST LIMIT 1)"
		report, native := observe(t, "SELECT o.id,"+subquery+" FROM "+schema+".events o WHERE o.id BETWEEN 1 AND 8")
		refs := requirePgNativeOccurrences(t, report, map[string]pgExpectedOccurrence{
			"o": {"events", "qb:0"}, "i": {"events", "qb:1"},
		})
		first := pgAscendingKeys("account_id", "kind", "event_key", "event_score")
		first[2].Direction = "DESC"
		second := slices.Clone(first)
		second[2], second[3] = second[3], second[2]
		ordered := requirePgIndexAction(t, report, schema, "events", first, []string{"id"})
		alternate := requirePgIndexAction(t, report, schema, "events", second, []string{"id"})
		if len(native.plans) != 4 || len(native.indexNames) != 3 {
			t.Fatalf("expected three isolated range designs: plans=%d creates=%d", len(native.plans), len(native.indexNames))
		}
		var costs []float64
		for _, action := range []analysis.ActionDefinition{ordered, alternate} {
			requirePgCandidateSource(t, report, action, refs["i"])
			root, name := requirePgObservedSingle(t, report, native, action, 3)
			requirePgHypotheticalAccess(t, root, "i", schema, "events", name)
			requirePgPhysicalAccess(t, root, "o", "events_pkey")
			costs = append(costs, root.TotalCost)
		}
		if costs[0] >= costs[1] {
			t.Fatalf("the order-compatible range should have lower whole-query cost, got %v", costs)
		}
		t.Logf("whole-query native costs: order-compatible=%g alternative=%g", costs[0], costs[1])
	})

	t.Run("identical_design_retains_both_query_block_sources", func(t *testing.T) {
		const query = "SELECT (SELECT i.account_id FROM " + schema + ".events i WHERE i.account_id=42 LIMIT 1)," +
			"(SELECT j.account_id FROM " + schema + ".events j WHERE j.account_id=43 LIMIT 1)"
		report, native := observe(t, query)
		refs := requirePgNativeOccurrences(t, report, map[string]pgExpectedOccurrence{
			"i": {"events", "qb:1"}, "j": {"events", "qb:2"},
		})
		action := requirePgIndexAction(t, report, schema, "events", pgAscendingKeys("account_id"), nil)
		if len(report.Assessment.Evaluations) != 1 || len(native.plans) != 2 || len(native.indexNames) != 1 {
			t.Fatalf("equivalent physical designs ran more than once: plans=%d creates=%d", len(native.plans), len(native.indexNames))
		}
		candidate := slices.IndexFunc(report.Assessment.Candidates, func(c analysis.CandidateReport) bool {
			return len(c.Actions) == 1 && c.Actions[0].ID == action.ID
		})
		if candidate < 0 {
			t.Fatal("missing shared physical design")
		}
		var sourceIDs []string
		for _, source := range report.Assessment.Candidates[candidate].Targets {
			sourceIDs = append(sourceIDs, source.ReferenceID)
		}
		want := []string{refs["i"].Target.ReferenceID, refs["j"].Target.ReferenceID}
		slices.Sort(sourceIDs)
		slices.Sort(want)
		if !slices.Equal(sourceIDs, want) {
			t.Fatalf("deduplicating the physical design lost source references: got %v, want %v", sourceIDs, want)
		}
		root, name := requirePgObservedSingle(t, report, native, action, 1)
		for _, alias := range []string{"i", "j"} {
			requirePgHypotheticalAccess(t, root, alias, schema, "events", name)
		}
	})

	t.Run("two_improvements_keep_distinct_single_and_combined_costs", func(t *testing.T) {
		query := "SELECT a.id FROM " + schema + ".items a WHERE a.id=4242 UNION ALL " +
			"(SELECT e.tenant_id FROM " + schema + ".events e WHERE e.tenant_id=42 AND e.kind=1 ORDER BY e.tenant_id)"
		report, observed := observe(t, query, analysis.WithLanguage("zh-CN"))
		left := requirePgIndexAction(t, report, schema, "items", pgAscendingKeys("id"), nil)
		right := requirePgIndexAction(t, report, schema, "events", pgAscendingKeys("tenant_id", "kind"), nil)
		if len(report.Assessment.Evaluations) != 3 || len(observed.plans) != 4 || len(observed.indexDDL) != 4 {
			t.Fatalf("expected both independent costs and their combination: %+v", report.Assessment.Evaluations)
		}
		var leftCost, rightCost, combinedCost, baselineCost float64
		var combined analysis.EvaluationReport
		for _, e := range report.Assessment.Evaluations {
			switch {
			case slices.Equal(e.Scenario.ActionIDs, []string{left.ID}):
				leftCost = checkPgScenario(t, e, []string{left.ID}, []string{left.ID})
			case slices.Equal(e.Scenario.ActionIDs, []string{right.ID}):
				rightCost = checkPgScenario(t, e, []string{right.ID}, []string{right.ID})
			default:
				combinedCost = checkPgScenario(t, e, []string{left.ID, right.ID}, []string{left.ID, right.ID})
				combined = e
			}
			if baselineCost == 0 {
				baselineCost = e.Baseline.Plan.Summary.TotalCost
			} else if baselineCost != e.Baseline.Plan.Summary.TotalCost {
				t.Fatal("candidate evaluations did not share the whole-query baseline")
			}
			if !e.Comparable() || len(e.Comparison.Metrics) != 1 || e.Comparison.Metrics[0].Metric != "NATIVE_PLANNER_COST" {
				t.Fatalf("missing comparison identity or native cost metric: %+v", e)
			}
		}
		if combinedCost <= 0 || combinedCost >= leftCost || combinedCost >= rightCost || leftCost == rightCost {
			t.Fatalf("costs must remain distinct by action set: left=%g right=%g combined=%g", leftCost, rightCost, combinedCost)
		}
		baseline := observed.plans[0].Root
		if baselineCost != baseline.TotalCost || *combined.Baseline.Plan.Summary.OutputRows != float64(baseline.PlanRows) {
			t.Fatal("selected recommendation did not retain the observed native baseline")
		}
		if len(report.Recommendations) != 1 {
			t.Fatalf("expected one advisory recommendation for the exact pair: %+v", report.Recommendations)
		}
		assertHypoPGCombinationBenefit(t, report.Recommendations[0], combined)
		if !strings.Contains(report.Recommendations[0].Summary.Text, "整句规划成本") {
			t.Fatal("request language override did not render the whole-query benefit")
		}
		for _, c := range report.Assessment.Candidates {
			if c.FinalDecision.EvaluationID == combined.ID || !slices.Contains(c.EvaluationIDs, combined.ID) ||
				c.FinalDecision.ReasonCode != "HYPOPG_COST_REDUCED" {
				t.Fatalf("combined recommendation overwrote independent evidence: %+v", c)
			}
		}
		t.Logf("native planner cost baseline=%g left=%g right=%g pair=%g; EXPLAINs=%d hypothetical creations=%d",
			baselineCost, leftCost, rightCost, combinedCost, len(observed.plans), len(observed.indexDDL))
	})
}

func pgAscendingKeys(columns ...string) []analysis.IndexKeyPart {
	keys := make([]analysis.IndexKeyPart, 0, len(columns))
	for _, column := range columns {
		keys = append(keys, analysis.IndexKeyPart{Column: column, Direction: "ASC", NullOrdering: "NULLS LAST"})
	}
	return keys
}

func requirePgIndexAction(t *testing.T, report *analysis.AnalyzeResult, schema, name string, keys []analysis.IndexKeyPart, include []string) analysis.ActionDefinition {
	t.Helper()
	columns := make([]string, 0, len(keys))
	for _, key := range keys {
		columns = append(columns, key.Column)
	}
	var tableID string
	for _, table := range report.Tables {
		if table.Identity.Schema == schema && table.Identity.Name == name {
			tableID = table.ID
		}
	}
	if tableID == "" {
		t.Fatalf("table snapshot missing: %s.%s", schema, name)
	}
	var result analysis.ActionDefinition
	for _, candidate := range report.Assessment.Candidates {
		for _, action := range candidate.Actions {
			if action.Index == nil || action.Target.TableID != tableID {
				continue
			}
			if !slices.Equal(action.Index.Keys, keys) || !slices.Equal(action.Index.Include, include) {
				continue
			}
			if result.ID != "" || action.Target.BindingStatus != "BOUND" || action.Index.Method != "btree" || !slices.Equal(action.Target.Columns, columns) {
				t.Fatalf("unexpected candidate for %s.%s: keys=%+v include=%v want keys=%+v include=%v", schema, name, action.Index.Keys, action.Index.Include, keys, include)
			}
			result = action
			var evaluationIDs []string
			for _, e := range report.Assessment.Evaluations {
				if slices.Contains(e.Scenario.ActionIDs, action.ID) && slices.Contains(e.Scenario.CandidateIDs, candidate.ID) {
					evaluationIDs = append(evaluationIDs, e.ID)
				}
			}
			slices.Sort(evaluationIDs)
			if len(evaluationIDs) == 0 || !slices.Equal(evaluationIDs, candidate.EvaluationIDs) {
				t.Fatalf("candidate evaluation links disagree: %v vs %v", candidate.EvaluationIDs, evaluationIDs)
			}
		}
	}
	if result.ID == "" {
		t.Fatalf("index action missing for %s.%s", schema, name)
	}
	return result
}

type pgExpectedOccurrence struct{ table, block string }

func requirePgNativeOccurrences(t *testing.T, report *analysis.AnalyzeResult, expected map[string]pgExpectedOccurrence) map[string]analysis.NativeAccess {
	t.Helper()
	references := make(map[string]analysis.TableReference)
	owners := make(map[string]analysis.TableSnapshot)
	for _, table := range report.Tables {
		for _, ref := range table.References {
			references[ref.ID], owners[ref.ID] = ref, table
		}
	}
	accesses := make(map[string]analysis.NativeAccess)
	paths := make(map[string]bool)
	for _, access := range report.Assessment.NativePlan.Accesses {
		target := access.Target
		want, ok := expected[target.Alias]
		ref, owner := references[target.ReferenceID], owners[target.ReferenceID]
		if !ok || accesses[target.Alias].ID != "" || target.BindingStatus != "BOUND" || target.TableID != owner.ID ||
			owner.Identity.Name != want.table || ref.Alias != target.Alias || ref.QueryBlockID != want.block ||
			target.QueryBlockID != want.block || target.Location == nil || ref.Location == nil || *target.Location != *ref.Location ||
			access.PlanPath == "" || paths[access.PlanPath] {
			t.Fatalf("native access lost occurrence binding: %+v ref=%+v owner=%+v", access, ref, owner.Identity)
		}
		paths[access.PlanPath], accesses[target.Alias] = true, access
	}
	if len(accesses) != len(expected) {
		t.Fatalf("accesses=%+v expected=%v", accesses, expected)
	}
	return accesses
}

func checkPgScenario(t *testing.T, e analysis.EvaluationReport, submitted, adopted []string) float64 {
	t.Helper()
	slices.Sort(submitted)
	slices.Sort(adopted)
	if e.Status != string(analysis.WhatIfComplete) || e.Comparison == nil || e.Comparison.Cost == nil ||
		e.Baseline == nil || e.Baseline.Plan == nil || e.Candidate == nil || e.Candidate.Plan == nil ||
		e.Candidate.Context.Provider != analysis.CostProviderPostgreSQLNativeHypoPG ||
		e.Baseline.Context != e.Candidate.Context || e.Scenario.Scope != analysis.CostScopeWholeQuery ||
		e.Scenario.IndependentEvaluation != (len(submitted) == 1) ||
		!slices.Equal(e.Scenario.ActionIDs, submitted) || !slices.Equal(e.Candidate.UsedActionIDs, adopted) ||
		len(e.Baseline.UsedActionIDs) != 0 || len(e.Scenario.Changes) != len(submitted) {
		t.Fatalf("evaluation lost applied/used actions or whole-query context: %+v", e)
	}
	changed := make([]string, 0, len(e.Scenario.Changes))
	for _, change := range e.Scenario.Changes {
		if change.Kind != "ADD_INDEX" {
			t.Fatalf("unexpected scenario change: %+v", change)
		}
		changed = append(changed, change.ActionID)
	}
	slices.Sort(changed)
	if !slices.Equal(changed, submitted) {
		t.Fatalf("submitted actions do not match the scenario changes: %v vs %v", submitted, changed)
	}
	before, after := e.Baseline.Plan.Summary, e.Candidate.Plan.Summary
	ratio := after.TotalCost / before.TotalCost
	cost := e.Comparison.Cost
	if before.OutputRows == nil || after.OutputRows == nil || before.TotalCost <= after.TotalCost || after.TotalCost <= 0 ||
		cost.ModelCostRatio == nil || math.Abs(*cost.ModelCostRatio-ratio) > 1e-12 ||
		cost.ModelCostReductionPercent == nil || math.Abs(*cost.ModelCostReductionPercent-(1-ratio)*100) > 1e-12 ||
		cost.Interpretation != analysis.CostInterpretationRelativeNativePlannerCostOnly {
		t.Fatalf("comparison does not represent this action set's native cost: before=%+v after=%+v comparison=%+v", before, after, cost)
	}
	return after.TotalCost
}

type pgCandidatePlanObserver struct {
	pgnative.Factory
	indexNames []string
	indexDDL   []string
	plans      []*pgexplain.NativePlan
	submitted  []int
}

func (f *pgCandidatePlanObserver) Acquire(ctx context.Context) (pgnative.Session, error) {
	session, err := f.Factory.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	return &pgObservedSession{Session: session, observer: f}, nil
}

type pgObservedSession struct {
	pgnative.Session
	observer *pgCandidatePlanObserver
}

func (s *pgObservedSession) ValidatePlanningIdentity(ctx context.Context, expected pgdb.PlanningIdentity) error {
	return s.Session.(interface {
		ValidatePlanningIdentity(context.Context, pgdb.PlanningIdentity) error
	}).ValidatePlanningIdentity(ctx, expected)
}

func (s *pgObservedSession) CreateIndex(ctx context.Context, extension pgnative.Extension, ddl string) (uint32, string, error) {
	oid, name, err := s.Session.CreateIndex(ctx, extension, ddl)
	if err == nil {
		s.observer.indexNames = append(s.observer.indexNames, name)
		s.observer.indexDDL = append(s.observer.indexDDL, ddl)
	}
	return oid, name, err
}

func requirePgObservedSingle(t *testing.T, report *analysis.AnalyzeResult, native *pgCandidatePlanObserver, action analysis.ActionDefinition, singles int) (*pgexplain.PlanNode, string) {
	t.Helper()
	at := slices.IndexFunc(report.Assessment.Evaluations, func(e analysis.EvaluationReport) bool {
		return slices.Equal(e.Scenario.ActionIDs, []string{action.ID})
	})
	if at < 0 {
		t.Fatalf("independent evaluation not found for %+v", action.Index)
	}
	e := report.Assessment.Evaluations[at]
	checkPgScenario(t, e, []string{action.ID}, []string{action.ID})
	if !slices.Equal(e.Candidate.UsedIndexes, []string{action.Index.Name}) {
		t.Fatalf("adoption refers to a different design: %+v", e.Candidate)
	}
	// The provider issues all single-design EXPLAINs before any pair.
	prefix := `CREATE INDEX "` + action.Index.Name + `" ON `
	for i, ddl := range native.indexDDL[:singles] {
		if strings.HasPrefix(ddl, prefix) {
			return native.plans[i+1].Root, native.indexNames[i]
		}
	}
	t.Fatalf("no submitted DDL for %+v", action.Index)
	return nil, ""
}

func requirePgHypotheticalAccess(t *testing.T, root *pgexplain.PlanNode, alias, schema, table, name string) {
	t.Helper()
	access := pgAccessByAlias(root, alias)
	if access == nil || access.Schema != schema || access.Relation != table || !slices.Equal(pgIndexesInAccess(access), []string{name}) {
		t.Fatalf("hypothetical index %q not used at %s.%s alias %s: %+v", name, schema, table, alias, access)
	}
}

func requirePgPhysicalAccess(t *testing.T, root *pgexplain.PlanNode, alias, index string) {
	t.Helper()
	access := pgAccessByAlias(root, alias)
	var want []string
	if index != "" {
		want = []string{index}
	}
	if access == nil || !slices.Equal(pgIndexesInAccess(access), want) {
		t.Fatalf("physical access for alias %s did not keep %s: %+v", alias, index, access)
	}
}

func requirePgCandidateSource(t *testing.T, report *analysis.AnalyzeResult, action analysis.ActionDefinition, access analysis.NativeAccess) {
	t.Helper()
	for _, candidate := range report.Assessment.Candidates {
		if len(candidate.Actions) != 1 || candidate.Actions[0].ID != action.ID {
			continue
		}
		if len(candidate.Targets) != 1 || action.Target.ReferenceID != "" {
			t.Fatalf("expected a physical action with one source: %+v", candidate)
		}
		got, want := candidate.Targets[0], access.Target
		if got.TableID != want.TableID || got.ReferenceID != want.ReferenceID || got.QueryBlockID != want.QueryBlockID ||
			got.Alias != want.Alias || got.Location == nil || want.Location == nil || *got.Location != *want.Location {
			t.Fatalf("candidate source=%+v, want %+v", got, want)
		}
		for _, issue := range report.Issues {
			if issue.Rule != "PG.SEQUENTIAL_SCAN" || !slices.Contains(candidate.IssueIDs, issue.ID) {
				continue
			}
			if !slices.ContainsFunc(issue.Targets, func(target analysis.SQLTarget) bool { return target.PlanPath == access.PlanPath }) {
				t.Fatalf("candidate source attached to a different scan: %+v", issue)
			}
		}
		return
	}
	t.Fatalf("candidate missing for %s", action.ID)
}

func (s *pgObservedSession) Explain(ctx context.Context, sql, version string) (*pgexplain.NativePlan, error) {
	plan, err := s.Session.Explain(ctx, sql, version)
	if err == nil {
		s.observer.plans = append(s.observer.plans, plan)
		s.observer.submitted = append(s.observer.submitted, len(s.observer.indexNames))
	}
	return plan, err
}

func requirePgObservedCandidatePlans(t *testing.T, report *analysis.AnalyzeResult, observer *pgCandidatePlanObserver) {
	t.Helper()
	tables := make(map[string]analysis.TableSnapshot)
	for _, table := range report.Tables {
		tables[table.ID] = table
	}
	actions := map[string]string{}
	for _, candidate := range report.Assessment.Candidates {
		for _, action := range candidate.Actions {
			if action.Index != nil {
				table := tables[action.Target.TableID].Identity
				key := fmt.Sprintf(`CREATE INDEX "%s" ON "%s"."%s"`, action.Index.Name, table.Schema, table.Name)
				actions[key] = action.ID
			}
		}
	}
	if len(observer.plans) > 0 && len(report.Assessment.Evaluations) != len(observer.plans)-1 {
		t.Fatalf("public evaluations=%d, candidate EXPLAINs=%d", len(report.Assessment.Evaluations), len(observer.plans)-1)
	}
	for i, plan := range observer.plans {
		if i == 0 {
			continue
		}
		var actionIDs []string
		byNativeName := map[string]string{}
		for j := observer.submitted[i-1]; j < observer.submitted[i]; j++ {
			key, _, _ := strings.Cut(observer.indexDDL[j], " USING ")
			id := actions[key]
			if id == "" {
				t.Fatalf("no public action for submitted design %s", key)
			}
			actionIDs = append(actionIDs, id)
			byNativeName[observer.indexNames[j]] = id
		}
		slices.Sort(actionIDs)
		n := slices.IndexFunc(report.Assessment.Evaluations, func(e analysis.EvaluationReport) bool {
			return slices.Equal(e.Scenario.ActionIDs, actionIDs)
		})
		if n < 0 {
			t.Fatalf("no evaluation for submitted set %v", actionIDs)
		}
		e := report.Assessment.Evaluations[n]
		accesses := make(map[string]analysis.NativeAccess)
		for _, a := range e.Candidate.NativeAccesses {
			accesses[a.PlanPath] = a
		}
		var check func(*pgexplain.PlanNode, *pgexplain.PlanNode)
		check = func(node, owner *pgexplain.PlanNode) {
			if node.Relation != "" {
				owner = node
			}
			if node.Relation != "" || node.IndexName != "" {
				a := accesses[node.Path]
				wantKind := ""
				wantAction := byNativeName[node.IndexName]
				if node.IndexName != "" {
					wantKind = "PHYSICAL"
					if wantAction != "" {
						wantKind = "HYPOTHETICAL"
					}
				}
				if owner == nil || a.PhysicalRelation == nil || a.PhysicalRelation.Schema != owner.Schema ||
					a.PhysicalRelation.Relation != owner.Relation || a.RelationLabel != owner.Alias ||
					a.NativeMethod != node.NodeType || a.IndexUsed != node.IndexName ||
					a.IndexKind != wantKind || a.ActionID != wantAction {
					t.Fatalf("evaluation %s path %s: access=%+v, want %s %q action %q", e.ID, node.Path, a, node.NodeType, node.IndexName, wantAction)
				}
				var refs []analysis.TableReference
				for _, table := range tables {
					if table.Identity.Schema != owner.Schema || table.Identity.Name != owner.Relation {
						continue
					}
					for _, ref := range table.References {
						if ref.Alias == owner.Alias || (ref.Alias == "" && owner.Relation == owner.Alias) {
							refs = append(refs, ref)
						}
					}
				}
				if len(refs) == 1 {
					ref := refs[0]
					if a.Target.BindingStatus != "BOUND" || ref.ID != a.Target.ReferenceID ||
						ref.QueryBlockID != a.Target.QueryBlockID || a.Target.Location == nil || *ref.Location != *a.Target.Location {
						t.Fatalf("evaluation %s path %s: wrong SQL occurrence %+v, expected %+v", e.ID, node.Path, a.Target, ref)
					}
				} else if a.Target.BindingStatus != "UNRESOLVED" || a.BindingReason == "" {
					t.Fatalf("evaluation %s path %s: unproved SQL occurrence %+v", e.ID, node.Path, a)
				}
				delete(accesses, node.Path)
			}
			for _, child := range node.Children {
				check(child, owner)
			}
		}
		check(plan.Root, nil)
		if len(accesses) != 0 || e.Candidate.Plan.Summary.TotalCost != plan.Root.TotalCost ||
			e.Candidate.Plan.Summary.OutputRows == nil || *e.Candidate.Plan.Summary.OutputRows != float64(plan.Root.PlanRows) {
			t.Fatalf("evaluation %s diverges from its EXPLAIN: unmatched accesses=%v", e.ID, accesses)
		}
	}
}

func pgAccessByAlias(node *pgexplain.PlanNode, alias string) *pgexplain.PlanNode {
	if node == nil {
		return nil
	}
	if node.Relation != "" && node.Alias == alias {
		return node
	}
	for _, child := range node.Children {
		if found := pgAccessByAlias(child, alias); found != nil {
			return found
		}
	}
	return nil
}

func pgIndexesInAccess(node *pgexplain.PlanNode) []string {
	var names []string
	if node.IndexName != "" {
		names = append(names, node.IndexName)
	}
	if strings.HasPrefix(node.NodeType, "Bitmap") {
		for _, child := range node.Children {
			if strings.HasPrefix(child.NodeType, "Bitmap") {
				names = append(names, pgIndexesInAccess(child)...)
			}
		}
	}
	return names
}
