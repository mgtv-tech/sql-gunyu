//go:build postgresql_integration

package postgresql

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	pgtestenv "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestenv"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgnative "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/cost/native_hypopg"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

func TestAgentHypoPGRequiredOnRealServer(t *testing.T) {
	const primary = "sql_gunyu_hypopg_agent"
	const other = "sql_gunyu_hypopg_agent_small"
	ctx, dsn, extension := setupAgentHypoPGLive(t, true, primary, other)
	agent := connectAgentHypoPGLive(t, ctx, dsn, HypoPGRequired)
	pool := agent.store.SQLDB()

	usedSQL := "SELECT payload FROM " + primary + ".items WHERE id = 4242"
	unusedSQL := "SELECT payload FROM " + other + ".items WHERE id = 3"
	check := func(t *testing.T, query string) *analysis.AnalyzeResult {
		t.Helper()
		pid := agentHypoPGLivePID(t, ctx, pool)
		result, err := agent.Analyze(ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		if result.Execution.Stages[5].Status != analysis.ExecutionStatusCompleted || result.Assessment.NativePlan == nil {
			t.Fatalf("native or what-if stage missing: %+v", result.Execution)
		}
		assertAgentHypoPGLiveClean(t, ctx, pool, extension.Schema, pid)
		requireAgentHypoPGValidReport(t, result)
		return result
	}

	checkStandaloneLayouts := func(t *testing.T, result *analysis.AnalyzeResult, schema string, used bool) {
		t.Helper()
		if len(result.Tables) != 1 || result.Tables[0].Identity.Schema != schema ||
			len(result.Assessment.Candidates) != 2 || len(result.Assessment.Evaluations) != 2 {
			t.Fatalf("expected narrow and covering actions on %s: %+v", schema, result.Assessment)
		}
		seen := make(map[bool]bool)
		for _, candidate := range result.Assessment.Candidates {
			if len(candidate.Actions) != 1 || len(candidate.EvaluationIDs) != 1 {
				t.Fatalf("expected one action and evaluation: %+v", candidate)
			}
			action := candidate.Actions[0]
			if action.Index == nil || action.Target.TableID != result.Tables[0].ID || !slices.Equal(action.Index.Keys, pgAscendingKeys("id")) {
				t.Fatalf("incorrect single-table action: %+v", action)
			}
			covering := len(action.Index.Include) != 0
			if seen[covering] || (covering && !slices.Equal(action.Index.Include, []string{"payload"})) {
				t.Fatalf("expected distinct narrow and covering layouts: %+v", action)
			}
			seen[covering] = true
			at := slices.IndexFunc(result.Assessment.Evaluations, func(e analysis.EvaluationReport) bool {
				return e.ID == candidate.EvaluationIDs[0]
			})
			if at < 0 {
				t.Fatalf("missing evaluation for action %s", action.ID)
			}
			e := result.Assessment.Evaluations[at]
			var adopted []analysis.ActionDefinition
			if used {
				adopted = []analysis.ActionDefinition{action}
			}
			if !slices.Equal(e.Scenario.ActionIDs, []string{action.ID}) {
				t.Fatalf("independent action was not retained in the scenario: %+v", e.Scenario)
			}
			assertAgentHypoPGLiveEvaluation(t, e, extension.Version, agent.VersionProfile().ID, 1, adopted, 1)
		}
	}

	t.Run("adopted", func(t *testing.T) {
		result := check(t, usedSQL)
		checkStandaloneLayouts(t, result, primary, true)
	})

	t.Run("retained_baseline", func(t *testing.T) {
		result := check(t, unusedSQL)
		checkStandaloneLayouts(t, result, other, false)
	})

	t.Run("combination_with_same_named_indexes", func(t *testing.T) {
		result := check(t, "SELECT id FROM "+primary+".items WHERE id=4242 UNION ALL SELECT id FROM "+other+".items WHERE id=3")
		actions := agentHypoPGIndexActions(t, result)
		large, small := actions[primary], actions[other]
		if len(actions) != 2 || large.Index.Name != small.Index.Name || large.ID == small.ID || len(result.Assessment.Evaluations) != 3 {
			t.Fatalf("expected two distinct actions with the same index name and three evaluations: %v, evaluations=%d", actions, len(result.Assessment.Evaluations))
		}
		var combined, largeOnly, smallOnly *analysis.EvaluationReport
		for i := range result.Assessment.Evaluations {
			evaluation := &result.Assessment.Evaluations[i]
			switch {
			case len(evaluation.Scenario.ActionIDs) == 2 && slices.Contains(evaluation.Scenario.ActionIDs, large.ID) && slices.Contains(evaluation.Scenario.ActionIDs, small.ID):
				combined = evaluation
			case slices.Equal(evaluation.Scenario.ActionIDs, []string{large.ID}):
				largeOnly = evaluation
			case slices.Equal(evaluation.Scenario.ActionIDs, []string{small.ID}):
				smallOnly = evaluation
			}
		}
		if combined == nil || largeOnly == nil || smallOnly == nil {
			t.Fatalf("missing independent or combination scenario: %+v", result.Assessment.Evaluations)
		}
		assertAgentHypoPGLiveEvaluation(t, *combined, extension.Version, agent.VersionProfile().ID, 2, []analysis.ActionDefinition{large}, 2)
		assertAgentHypoPGLiveEvaluation(t, *largeOnly, extension.Version, agent.VersionProfile().ID, 1, []analysis.ActionDefinition{large}, 2)
		assertAgentHypoPGLiveEvaluation(t, *smallOnly, extension.Version, agent.VersionProfile().ID, 1, nil, 2)
		if combined.Candidate.Plan.Summary.TotalCost != largeOnly.Candidate.Plan.Summary.TotalCost {
			t.Fatal("an unused member changed the independent candidate cost")
		}
		for _, rec := range result.Recommendations {
			if len(rec.Actions) > 1 || rec.Benefit.Status == "QUANTIFIED" {
				t.Fatalf("a pair with an unused member became a quantified proposal: %+v", rec)
			}
		}
	})

	for _, tc := range []struct {
		name string
		mode HypoPGMode
	}{{"required", HypoPGRequired}, {"preferred", HypoPGPreferred}} {
		t.Run("candidate_explain_failure_cleans_reused_backend/"+tc.name, func(t *testing.T) {
			faultAgent := connectAgentHypoPGLive(t, ctx, dsn, tc.mode)
			faultPool := faultAgent.store.SQLDB()
			fault := &agentHypoPGFailCandidateExplain{Factory: pgnative.NewSQLFactory(faultPool)}
			original := faultAgent.hypoPGProvider
			faultAgent.hypoPGProvider = pgnative.NewProvider(fault)
			pid := agentHypoPGLivePID(t, ctx, faultPool)
			query := "SELECT id FROM " + primary + ".items WHERE id=4242 UNION ALL SELECT id FROM " + other + ".items WHERE id=3"
			result, err := faultAgent.Analyze(ctx, query, analysis.WithLanguage("zh-CN"))
			if !fault.triggered || fault.explains != 4 || fault.creates != 4 || fault.saves != 1 || fault.restores != 1 {
				t.Fatalf("expected one baseline, two singles and a pair after the fault: %+v", fault)
			}
			if tc.mode == HypoPGRequired {
				var typed *analysis.AnalysisError
				var pgErr *pgconn.PgError
				if !errors.As(err, &typed) || typed.Code != analysis.ErrProviderUnavailable || typed.Stage != analysis.StageProvider ||
					!errors.As(err, &pgErr) || pgErr.Code != "42703" {
					t.Fatalf("expected a typed provider error wrapping PostgreSQL undefined-column, got %v", err)
				}
			} else if err != nil {
				t.Fatalf("preferred mode did not degrade to a partial report: %v", err)
			}
			if result == nil || result.Execution.Stages[5].Status != analysis.ExecutionStatusPartial ||
				result.Execution.Stages[5].ReasonCode != "HYPOPG_SCENARIO_FAILED" ||
				result.Assessment.NativePlan == nil || len(result.Assessment.Evaluations) != 3 {
				t.Fatalf("missing partial native evaluations: %+v", result)
			}
			requireAgentHypoPGValidReport(t, result)
			actions := agentHypoPGIndexActions(t, result)
			var completedSingle, failedSingle, pair bool
			for _, e := range result.Assessment.Evaluations {
				switch {
				case len(e.Scenario.ActionIDs) == 2:
					pair = true
					assertAgentHypoPGLiveEvaluation(t, e, extension.Version, faultAgent.VersionProfile().ID, 2, []analysis.ActionDefinition{actions[primary]}, 2)
				case e.Status == "FAILED":
					failedSingle = true
					if e.Decision.ReasonCode != "HYPOPG_CANDIDATE_EXPLAIN_FAILED" || e.Decision.Message.Text != "PostgreSQL 未返回此场景可用的候选 EXPLAIN。" ||
						e.Baseline == nil || *e.Baseline.Plan.Summary.OutputRows != 2 || e.Candidate != nil || e.Comparison != nil ||
						len(e.Scenario.ActionIDs) != 1 || len(e.Scenario.Changes) != 1 {
						t.Fatalf("failed attempt lost real baseline or leaked a comparison: %+v", e)
					}
				default:
					completedSingle = true
					var adopted []analysis.ActionDefinition
					if slices.Equal(e.Scenario.ActionIDs, []string{actions[primary].ID}) {
						adopted = []analysis.ActionDefinition{actions[primary]}
					}
					assertAgentHypoPGLiveEvaluation(t, e, extension.Version, faultAgent.VersionProfile().ID, 1, adopted, 2)
				}
			}
			if !completedSingle || !failedSingle || !pair {
				t.Fatal("did not retain the successful single, failed single, and recovered pair")
			}
			assertAgentHypoPGLiveClean(t, ctx, faultPool, extension.Schema, pid)
			faultAgent.hypoPGProvider = original
			reused, err := faultAgent.Analyze(ctx, usedSQL)
			if err != nil {
				t.Fatal(err)
			}
			checkStandaloneLayouts(t, reused, primary, true)
			assertAgentHypoPGLiveClean(t, ctx, faultPool, extension.Schema, pid)
		})
	}

	for _, drift := range []struct{ name, parameter, value string }{
		{name: "search_path", parameter: "search_path", value: primary},
		{name: "planner_settings", parameter: "seq_page_cost", value: "97"},
		{name: "rls_context", parameter: "row_security", value: "off"},
	} {
		t.Run("reject_changed_"+drift.name, func(t *testing.T) {
			cfg, err := pgx.ParseConfig(dsn)
			if err != nil {
				t.Fatal("could not parse disposable PostgreSQL DSN")
			}
			cfg.RuntimeParams[drift.parameter] = drift.value
			otherPool := stdlib.OpenDB(*cfg)
			t.Cleanup(func() {
				if err := otherPool.Close(); err != nil {
					t.Error(err)
				}
			})
			otherPool.SetMaxOpenConns(1)
			otherPool.SetMaxIdleConns(1)
			pid := agentHypoPGLivePID(t, ctx, otherPool)
			original := agent.hypoPGProvider
			t.Cleanup(func() { agent.hypoPGProvider = original })
			agent.hypoPGProvider = pgnative.NewProvider(pgnative.NewSQLFactory(otherPool))
			result, err := agent.Analyze(ctx, usedSQL)
			var mismatch *pgdb.PlanningContextMismatchError
			if !errors.As(err, &mismatch) || mismatch.Field != drift.name {
				t.Fatalf("expected planning identity mismatch for %s, got %v", drift.name, err)
			}
			assertAgentHypoPGRequiredFailure(t, result, err)
			assertAgentHypoPGLiveClean(t, ctx, otherPool, extension.Schema, pid)
		})
	}
}

func TestAgentHypoPGOnRealServerWithoutExtension(t *testing.T) {
	const schema = "sql_gunyu_hypopg_agent_missing"
	ctx, dsn, _ := setupAgentHypoPGLive(t, false, schema)
	query := "SELECT payload FROM " + schema + ".items WHERE id = 4242"
	t.Run("required", func(t *testing.T) {
		agent := connectAgentHypoPGLive(t, ctx, dsn, HypoPGRequired)
		result, err := agent.Analyze(ctx, query)
		assertAgentHypoPGRequiredFailure(t, result, err)
	})
	t.Run("preferred", func(t *testing.T) {
		agent := connectAgentHypoPGLive(t, ctx, dsn, HypoPGPreferred)
		result, err := agent.Analyze(ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		requireAgentHypoPGValidReport(t, result)
		if result.Execution.Stages[5].ReasonCode != "HYPOPG_UNAVAILABLE" ||
			result.Assessment.NativePlan == nil || len(result.Assessment.Candidates) == 0 ||
			len(result.Assessment.Evaluations) != 1 {
			t.Fatalf("preferred mode lost baseline or candidate evidence: %+v", result)
		}
		eval := result.Assessment.Evaluations[0]
		if eval.Status != string(analysis.WhatIfNotEvaluable) || eval.Baseline != nil || eval.Candidate != nil {
			t.Fatalf("unexpected preferred-mode comparison: %+v", eval)
		}
	})
}

func assertAgentHypoPGRequiredFailure(t *testing.T, result *analysis.AnalyzeResult, err error) {
	t.Helper()
	var typed *analysis.AnalysisError
	if !errors.As(err, &typed) || typed.Code != analysis.ErrProviderUnavailable || typed.Stage != analysis.StageProvider {
		t.Fatalf("expected a typed HypoPG provider error, got %v", err)
	}
	if result == nil || result.Execution.Status != analysis.ExecutionStatusPartial ||
		result.Execution.Stages[5].Status != analysis.ExecutionStatusFailed ||
		result.Assessment.NativePlan == nil || len(result.Assessment.Candidates) == 0 || len(result.Assessment.Evaluations) != 0 {
		t.Fatalf("failed evaluation lost native evidence or exposed partial costs: %+v", result)
	}
	requireAgentHypoPGValidReport(t, result)
}

func requireAgentHypoPGValidReport(t *testing.T, result *analysis.AnalyzeResult) {
	t.Helper()
	wire, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var decoded analysis.AnalyzeResult
	if err := json.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := decoded.ValidateResult(); err != nil {
		t.Fatalf("invalid public report after JSON round trip: %v", err)
	}
	for _, eval := range decoded.Assessment.Evaluations {
		for _, id := range eval.Scenario.CandidateIDs {
			if !slices.ContainsFunc(decoded.Assessment.Candidates, func(c analysis.CandidateReport) bool {
				return c.ID == id && slices.Contains(c.EvaluationIDs, eval.ID)
			}) {
				t.Fatalf("candidate %s does not link back to evaluation %s", id, eval.ID)
			}
		}
	}
}

func agentHypoPGIndexActions(t *testing.T, result *analysis.AnalyzeResult) map[string]analysis.ActionDefinition {
	t.Helper()
	schemas := make(map[string]string)
	for _, table := range result.Tables {
		schemas[table.ID] = table.Identity.Schema
	}
	actions := make(map[string]analysis.ActionDefinition)
	for _, candidate := range result.Assessment.Candidates {
		for _, action := range candidate.Actions {
			if action.Index == nil {
				continue
			}
			schema := schemas[action.Target.TableID]
			if schema == "" || actions[schema].ID != "" || len(action.Index.Keys) != 1 || action.Index.Keys[0].Column != "id" {
				t.Fatalf("unexpected action binding or design: schema=%s action=%+v", schema, action)
			}
			actions[schema] = action
		}
	}
	return actions
}

func assertAgentHypoPGLiveEvaluation(t *testing.T, e analysis.EvaluationReport, ext, profile string, submitted int, adopted []analysis.ActionDefinition, rows float64) {
	t.Helper()
	if e.Status != string(analysis.WhatIfComplete) || e.Baseline == nil || e.Candidate == nil ||
		e.Comparison == nil || e.Comparison.Status != "COMPARABLE" ||
		e.Scenario.Scope != analysis.CostScopeWholeQuery || len(e.Scenario.ActionIDs) != submitted || len(e.Scenario.CandidateIDs) != submitted || len(e.Scenario.Changes) != submitted {
		t.Fatalf("incomplete native evaluation: %+v", e)
	}
	if e.Baseline.Context != e.Candidate.Context || len(e.Baseline.UsedActionIDs) != 0 || len(e.Baseline.UsedIndexes) != 0 {
		t.Fatalf("baseline has incomparable context or hypothetical indexes: %+v", e.Baseline)
	}
	identity := e.Baseline.Context.ModelIdentity
	if e.Baseline.Context.Provider != analysis.CostProviderPostgreSQLNativeHypoPG ||
		identity.Provider != analysis.CostProviderPostgreSQLNativeHypoPG || identity.Unit != "POSTGRESQL_NATIVE_COST" ||
		identity.ExtensionVersion != ext || identity.Profile != profile || identity.DatabaseOID == 0 ||
		identity.EffectiveRoleOID == 0 || identity.PlannerSettingsDigest == "" || identity.SearchPathDigest == "" {
		t.Fatalf("incomplete native cost identity: %+v", identity)
	}
	if e.Baseline.Plan == nil || e.Candidate.Plan == nil {
		t.Fatalf("missing plan estimates: %+v", e)
	}
	before, after := e.Baseline.Plan.Summary, e.Candidate.Plan.Summary
	for _, summary := range []analysis.PlanSummary{before, after} {
		if summary.OutputRows == nil || *summary.OutputRows != rows || summary.TotalCost <= 0 || math.IsNaN(summary.TotalCost) || math.IsInf(summary.TotalCost, 0) {
			t.Fatalf("incorrect native row or cost estimate: %+v, want rows %.0f", summary, rows)
		}
	}
	var used, names []string
	for _, action := range adopted {
		used = append(used, action.ID)
		names = append(names, action.Index.Name)
	}
	slices.Sort(used)
	slices.Sort(names)
	if !slices.Equal(e.Candidate.UsedActionIDs, used) || !slices.Equal(e.Candidate.UsedIndexes, names) {
		t.Fatalf("used actions=%v indexes=%v, want actions=%v indexes=%v", e.Candidate.UsedActionIDs, e.Candidate.UsedIndexes, used, names)
	}
	if len(adopted) == 0 && before.TotalCost != after.TotalCost || len(adopted) > 0 && after.TotalCost >= before.TotalCost {
		t.Fatalf("unexpected cost direction: %.2f -> %.2f for adopted actions %v", before.TotalCost, after.TotalCost, used)
	}
	reason := "HYPOPG_INDEX_NOT_ADOPTED"
	if len(adopted) > 0 {
		reason = "HYPOPG_COST_REDUCED"
	}
	if e.Decision.ReasonCode != reason {
		t.Fatalf("unexpected disposition for adoption %v: %+v", used, e.Decision)
	}
}

func connectAgentHypoPGLive(t *testing.T, ctx context.Context, dsn string, mode HypoPGMode) *AnalysisAgent {
	t.Helper()
	agent, err := NewAnalysisAgent(ctx, dsn, WithAgentConfig(testAgentConfigWithOptimization(mode)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	if err := agent.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	pool := agent.store.SQLDB()
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(1)
	return agent
}

func setupAgentHypoPGLive(t *testing.T, installed bool, schemas ...string) (context.Context, string, pgnative.Extension) {
	t.Helper()
	dsn, _ := pgtestenv.IntegrationDSN()
	if dsn == "" {
		t.Skipf("set %s for disposable PostgreSQL", pgtestenv.IntegrationDSNEnv)
	}
	for _, schema := range schemas {
		if err := pgtestenv.ValidateMutationTarget(dsn, schema, pgtestenv.AllowRemoteDDL()); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	setup, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := setup.Close(); err != nil {
			t.Error(err)
		}
	})
	planning, err := pgdb.CapturePlanningContext(ctx, setup)
	if err != nil {
		t.Fatal(err)
	}
	if err := pgtestenv.ValidateServerMajor(planning.ServerVersionNum / 10000); err != nil {
		t.Fatal(err)
	}
	var extension pgnative.Extension
	err = setup.QueryRowContext(ctx, `SELECT n.nspname, e.extversion FROM pg_catalog.pg_extension e
		JOIN pg_catalog.pg_namespace n ON n.oid=e.extnamespace WHERE e.extname='hypopg'`).Scan(&extension.Schema, &extension.Version)
	switch {
	case installed && err != nil:
		t.Fatalf("required HypoPG must be installed: %v", err)
	case !installed && !errors.Is(err, sql.ErrNoRows):
		t.Fatalf("missing-extension acceptance requires a disposable database without HypoPG (probe: %v)", err)
	}
	t.Logf("PostgreSQL %s, HypoPG %q", planning.ServerVersion, extension.Version)
	for i, schema := range schemas {
		// CREATE SCHEMA without IF NOT EXISTS refuses to overwrite preexisting objects.
		if _, err := setup.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
			defer stop()
			if _, err := setup.ExecContext(cleanup, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
				t.Error(err)
			}
			audit, err := sql.Open("pgx", dsn)
			if err != nil {
				t.Error(err)
				return
			}
			defer func() {
				if err := audit.Close(); err != nil {
					t.Error(err)
				}
			}()
			var exists bool
			err = audit.QueryRowContext(cleanup, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_namespace WHERE nspname=$1)`, schema).Scan(&exists)
			if err != nil || exists {
				t.Errorf("schema %s residue after cleanup: exists=%v err=%v", schema, exists, err)
			}
		})
		count := 20000
		if i > 0 {
			count = 16
		}
		for _, query := range []string{
			"CREATE TABLE " + schema + ".items (id bigint NOT NULL, payload text NOT NULL)",
			fmt.Sprintf("INSERT INTO %s.items SELECT g, repeat('x', 96) FROM generate_series(1,%d) AS g", schema, count),
			"VACUUM (ANALYZE) " + schema + ".items",
		} {
			if _, err := setup.ExecContext(ctx, query); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() {
			check, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			var indexes int
			err := setup.QueryRowContext(check, `SELECT count(*) FROM pg_catalog.pg_index WHERE indrelid=pg_catalog.to_regclass($1)`, schema+".items").Scan(&indexes)
			if err != nil || indexes != 0 {
				t.Errorf("physical index residue before schema cleanup: count=%d err=%v", indexes, err)
			}
		})
	}
	return ctx, dsn, extension
}

func agentHypoPGLivePID(t *testing.T, ctx context.Context, pool *sql.DB) int {
	t.Helper()
	var pid int
	if err := pool.QueryRowContext(ctx, "SELECT pg_catalog.pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return pid
}

func assertAgentHypoPGLiveClean(t *testing.T, ctx context.Context, pool *sql.DB, schema string, expectedPID int) {
	t.Helper()
	view := pgx.Identifier{schema, "hypopg_list_indexes"}.Sanitize()
	var pid, indexes int
	if err := pool.QueryRowContext(ctx, "SELECT pg_catalog.pg_backend_pid(), count(*) FROM "+view).Scan(&pid, &indexes); err != nil {
		t.Fatal(err)
	}
	if pid != expectedPID || indexes != 0 {
		t.Fatalf("backend cleanup: pid=%d want=%d, hypothetical indexes=%d", pid, expectedPID, indexes)
	}
}

// This seam injects a server error only after the real extension created an
// index. The production provider still handles rollback, reset and release.
type agentHypoPGFailCandidateExplain struct {
	pgnative.Factory
	triggered bool
	explains  int
	creates   int
	saves     int
	restores  int
}

func (factory *agentHypoPGFailCandidateExplain) Acquire(ctx context.Context) (pgnative.Session, error) {
	session, err := factory.Factory.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	return &agentHypoPGFailingSession{Session: session, fault: factory}, nil
}

type agentHypoPGFailingSession struct {
	pgnative.Session
	fault   *agentHypoPGFailCandidateExplain
	created bool
}

func (s *agentHypoPGFailingSession) ValidatePlanningIdentity(ctx context.Context, expected pgdb.PlanningIdentity) error {
	return s.Session.(interface {
		ValidatePlanningIdentity(context.Context, pgdb.PlanningIdentity) error
	}).ValidatePlanningIdentity(ctx, expected)
}

func (s *agentHypoPGFailingSession) SaveCandidateScope(ctx context.Context) error {
	s.fault.saves++
	return s.Session.(interface{ SaveCandidateScope(context.Context) error }).SaveCandidateScope(ctx)
}

func (s *agentHypoPGFailingSession) RestoreCandidateScope(ctx context.Context) error {
	s.fault.restores++
	return s.Session.(interface{ RestoreCandidateScope(context.Context) error }).RestoreCandidateScope(ctx)
}

func (s *agentHypoPGFailingSession) CreateIndex(ctx context.Context, extension pgnative.Extension, ddl string) (uint32, string, error) {
	s.fault.creates++
	oid, name, err := s.Session.CreateIndex(ctx, extension, ddl)
	s.created = err == nil && oid != 0 && name != ""
	return oid, name, err
}

func (s *agentHypoPGFailingSession) Explain(ctx context.Context, query, version string) (*pgexplain.NativePlan, error) {
	s.fault.explains++
	if s.created && s.fault.explains == 3 {
		s.fault.triggered = true
		query = "SELECT missing_hypopg_test_column"
	}
	return s.Session.Explain(ctx, query, version)
}
