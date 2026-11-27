//go:build postgresql_integration

package postgresql

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgnative "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/cost/native_hypopg"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

func TestAgentHypoPGRequestBoundaries(t *testing.T) {
	const schema = "sql_gunyu_request_boundary"
	const role = "sql_gunyu_boundary_reader"
	ctx, dsn, extension := setupAgentHypoPGLive(t, true, schema)
	owner := connectAgentHypoPGLive(t, ctx, dsn, HypoPGRequired)
	pool := owner.store.SQLDB()
	pool.SetMaxOpenConns(4)
	exec := func(query string) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TABLE " + schema + ".fresh (id bigint NOT NULL, payload text NOT NULL) WITH (autovacuum_enabled=false)")
	exec("INSERT INTO " + schema + ".fresh SELECT g,repeat('x',96) FROM generate_series(1,20000) g")
	exec("CREATE ROLE " + role + " NOLOGIN")
	t.Cleanup(func() {
		clean, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		// This role is created exclusively by this test, and owns no objects.
		for _, q := range []string{"DROP OWNED BY " + role, "DROP ROLE " + role} {
			if _, err := pool.ExecContext(clean, q); err != nil {
				t.Error(err)
			}
		}
		var exists bool
		if err := pool.QueryRowContext(clean, "SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname=$1)", role).Scan(&exists); err != nil || exists {
			t.Errorf("role residue=%v err=%v", exists, err)
		}
	})
	exec("GRANT USAGE ON SCHEMA " + schema + " TO " + role)
	exec("GRANT SELECT(id) ON " + schema + ".fresh TO " + role)

	readerDSN := dsn + " role=" + role
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal("invalid test DSN")
		}
		params := u.Query()
		params.Set("role", role)
		u.RawQuery = params.Encode()
		readerDSN = u.String()
	}
	reader, err := NewAnalysisAgent(ctx, readerDSN, WithAgentConfig(testAgentConfigWithOptimization(HypoPGRequired)), WithMetadataCacheConfig(pgdb.DefaultMetadataCacheConfig()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	if err := reader.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	reader.store.SQLDB().SetMaxOpenConns(1)
	reader.store.SQLDB().SetMaxIdleConns(1)
	var effectiveRole string
	if err := reader.store.SQLDB().QueryRowContext(ctx, "SELECT current_user").Scan(&effectiveRole); err != nil || effectiveRole != role {
		t.Fatalf("restricted role not active: %v", err)
	}

	query := "SELECT id FROM " + schema + ".fresh WHERE id=NULL"

	t.Run("namespace_permission_keeps_static", func(t *testing.T) {
		exec("REVOKE USAGE ON SCHEMA " + schema + " FROM " + role)
		defer exec("GRANT USAGE ON SCHEMA " + schema + " TO " + role)
		report, err := reader.Analyze(ctx, query)
		assertBoundaryFailure(t, report, err, 2, "INSUFFICIENT_PRIVILEGES")
		if len(report.Issues) == 0 || len(report.Tables) != 0 || report.Explain != nil {
			t.Fatal("namespace denial lost static facts or fabricated catalog evidence")
		}
	})
	t.Run("statistics_permission_keeps_structure", func(t *testing.T) {
		report, err := reader.Analyze(ctx, query)
		assertBoundaryFailure(t, report, err, 2, "INSUFFICIENT_PRIVILEGES")
		if len(report.Tables) != 1 || len(report.Tables[0].Structure.Columns) != 2 || len(report.Tables[0].Statistics.Columns) != 0 || report.Tables[0].Statistics.EstimatedRows.Value != nil {
			t.Fatalf("partial metadata=%+v", report.Tables)
		}
		if len(report.Issues) == 0 || report.Explain != nil || len(report.Assessment.Evaluations) != 0 {
			t.Fatal("partial metadata lost static facts or ran later stages")
		}
		if strings.Join(report.Tables[0].Statistics.Scope, ",") != "ROW_ESTIMATE" {
			t.Fatal("incomplete statistics advertised as collected")
		}
	})
	exec("GRANT SELECT ON " + schema + ".fresh TO " + role)
	t.Run("permission_repair_and_missing_statistics", func(t *testing.T) {
		for _, lang := range []string{"en", "zh-CN"} {
			report, err := reader.Analyze(ctx, "SELECT payload FROM "+schema+".fresh WHERE id=42", analysis.WithLanguage(lang))
			if err != nil {
				t.Fatal(err)
			}
			requireAgentHypoPGValidReport(t, report)
			assertBoundaryMissingStats(t, report, lang)
			if report.Explain == nil || len(report.Assessment.Evaluations) == 0 || report.Tables[0].Statistics.EstimatedRows.Value != nil {
				t.Fatal("missing stats discarded native estimates or fabricated row count")
			}
			for _, evaluation := range report.Assessment.Evaluations {
				if evaluation.Baseline == nil || evaluation.Baseline.Context.Provider != analysis.CostProviderPostgreSQLNativeHypoPG {
					t.Fatalf("non-native cost=%+v", evaluation)
				}
			}
		}
	})
	t.Run("dml_denied_keeps_static_and_statistics", func(t *testing.T) {
		report, err := reader.Analyze(ctx, "UPDATE "+schema+".fresh SET payload='changed'")
		assertBoundaryFailure(t, report, err, 3, "INSUFFICIENT_PRIVILEGES")
		assertBoundaryMissingStats(t, report, "en")
		found := false
		for _, issue := range report.Issues {
			if issue.Rule == "PG.DML_WITHOUT_WHERE" {
				found = true
			}
		}
		if !found || report.Tables[0].References[0].Role != "WRITE" {
			t.Fatal("DML static diagnostic or WRITE target lost")
		}
	})
	t.Run("dml_native_plan_and_target_without_execution", func(t *testing.T) {
		report, err := owner.Analyze(ctx, "UPDATE "+schema+".fresh f SET payload=i.payload FROM "+schema+".items i WHERE f.id=i.id AND i.id=42")
		if err != nil {
			t.Fatal(err)
		}
		requireAgentHypoPGValidReport(t, report)
		roles := map[string]string{}
		for _, table := range report.Tables {
			for _, ref := range table.References {
				roles[table.Identity.Name] = ref.Role
			}
		}
		if roles["fresh"] != "WRITE" || roles["items"] != "READ" || report.Explain == nil {
			t.Fatalf("DML ownership=%v", roles)
		}
		if !strings.Contains(report.Explain.NativeExplain.RootNodeType, "ModifyTable") {
			t.Fatalf("DML plan=%+v", report.Explain.NativeExplain)
		}
		// A distinct value makes accidental execution observable.
		report, err = owner.Analyze(ctx, "UPDATE "+schema+".fresh SET payload='changed'")
		if err != nil {
			t.Fatal(err)
		}
		requireAgentHypoPGValidReport(t, report)
		var count, changed int
		if err := pool.QueryRowContext(ctx, "SELECT count(*),count(*) FILTER(WHERE payload<>repeat('x',96)) FROM "+schema+".fresh").Scan(&count, &changed); err != nil || count != 20000 || changed != 0 {
			t.Fatalf("DML executed: rows=%d changed=%d err=%v", count, changed, err)
		}
	})
	for _, kind := range []string{"cancel", "deadline", "server_timeout"} {
		t.Run(kind, func(t *testing.T) {
			probe := connectAgentHypoPGLive(t, ctx, dsn, HypoPGRequired)
			db := probe.store.SQLDB()
			pid := agentHypoPGLivePID(t, ctx, db)
			if kind == "server_timeout" {
				if _, err := db.ExecContext(ctx, "SET statement_timeout='1000ms'"); err != nil {
					t.Fatal(err)
				}
			}
			lock, err := pool.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := lock.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
					t.Error(err)
				}
			}()
			if _, err = lock.ExecContext(ctx, "LOCK TABLE "+schema+".fresh IN ACCESS EXCLUSIVE MODE"); err != nil {
				t.Fatal(err)
			}
			request, cancel := context.WithCancel(ctx)
			if kind == "deadline" {
				cancel()
				request, cancel = context.WithTimeout(ctx, 2*time.Second)
			}
			defer cancel()
			type outcome struct {
				report *analysis.AnalyzeResult
				err    error
			}
			done := make(chan outcome, 1)
			go func() {
				r, e := probe.Analyze(request, "SELECT * FROM "+schema+".fresh WHERE id=NULL")
				done <- outcome{r, e}
			}()
			waitBoundaryExplainLock(t, ctx, pool, pid, done)
			if kind == "cancel" {
				cancel()
			}
			var result outcome
			select {
			case result = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("request did not stop")
			}
			reason := "CANCELLED"
			if kind == "deadline" {
				reason = "DEADLINE_EXCEEDED"
				if !errors.Is(result.err, context.DeadlineExceeded) {
					t.Fatalf("deadline cause=%v", result.err)
				}
			}
			if kind == "server_timeout" {
				reason = "QUERY_CANCELLED"
				if postgresSQLState(result.err) != "57014" {
					t.Fatalf("server cause=%v", result.err)
				}
			}
			if kind == "cancel" && !errors.Is(result.err, context.Canceled) {
				t.Fatalf("cancel cause=%v", result.err)
			}
			assertBoundaryFailure(t, result.report, result.err, 3, reason)
			assertBoundaryMissingStats(t, result.report, "en")
			if len(result.report.Issues) == 0 || len(result.report.Tables) != 1 || result.report.Explain != nil {
				t.Fatal("interruption lost completed evidence")
			}
			if err := lock.Rollback(); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, "SET statement_timeout=0"); err != nil {
				t.Fatal(err)
			}
			if _, err := probe.Analyze(ctx, "SELECT id FROM "+schema+".fresh WHERE id=42"); err != nil {
				t.Fatalf("connection not reusable: %v", err)
			}
			assertAgentHypoPGLiveClean(t, ctx, db, extension.Schema, agentHypoPGLivePID(t, ctx, db))
		})
	}
	for _, mode := range []HypoPGMode{HypoPGRequired, HypoPGPreferred} {
		t.Run("cost_cancel_"+string(mode), func(t *testing.T) {
			probe := connectAgentHypoPGLive(t, ctx, dsn, mode)
			request, cancel := context.WithCancel(ctx)
			defer cancel()
			factory := &boundaryCancelFactory{Factory: pgnative.NewSQLFactory(probe.store.SQLDB()), cancel: cancel}
			probe.hypoPGProvider = pgnative.NewProvider(factory)
			pid := agentHypoPGLivePID(t, ctx, probe.store.SQLDB())
			report, err := probe.Analyze(request, "SELECT payload FROM "+schema+".items WHERE id=42")
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel error=%v", err)
			}
			requireAgentHypoPGValidReport(t, report)
			if report.Execution.Stages[5].Status != analysis.ExecutionStatusPartial || report.Execution.Stages[5].ReasonCode != "CANCELLED" || report.Explain == nil || factory.explains != 2 || factory.creates != 1 || len(report.Assessment.Evaluations) != 1 {
				t.Fatalf("partial cost execution=%+v explains=%d evaluations=%+v", report.Execution, factory.explains, report.Assessment.Evaluations)
			}

			evaluation := report.Assessment.Evaluations[0]
			var adopted []analysis.ActionDefinition
			interrupted := 0
			for _, candidate := range report.Assessment.Candidates {
				if candidate.Kind != "INDEX" {
					continue
				}
				if candidate.FinalDecision.ReasonCode == "HYPOPG_EVALUATION_INTERRUPTED" {
					interrupted++
					if candidate.Disposition != "NOT_EVALUATED" || len(candidate.EvaluationIDs) != 0 {
						t.Fatal("unattempted design acquired an evaluation")
					}
				}
				for _, action := range candidate.Actions {
					if len(evaluation.Scenario.ActionIDs) == 1 && action.ID == evaluation.Scenario.ActionIDs[0] {
						adopted = append(adopted, action)
					}
				}
			}
			if interrupted != 1 || len(adopted) != 1 {
				t.Fatalf("interrupted=%d submitted actions=%d", interrupted, len(adopted))
			}
			assertAgentHypoPGLiveEvaluation(t, evaluation, extension.Version, probe.VersionProfile().ID, 1, adopted, 1)
			assertAgentHypoPGLiveClean(t, ctx, probe.store.SQLDB(), extension.Schema, pid)
			t.Logf("HypoPG EXPLAIN=%d creates=%d completed=1 unattempted=%d", factory.explains, factory.creates, interrupted)
		})
	}
}

func assertBoundaryFailure(t *testing.T, report *analysis.AnalyzeResult, err error, stage int, reason string) {
	t.Helper()
	if err == nil || report == nil {
		t.Fatalf("expected partial failure: report=%v err=%v", report, err)
	}
	requireAgentHypoPGValidReport(t, report)
	if report.Execution.Stages[stage].Status != analysis.ExecutionStatusFailed || report.Execution.Stages[stage].ReasonCode != reason {
		t.Fatalf("execution=%+v err=%v", report.Execution, err)
	}
	for i := 0; i < stage; i++ {
		if report.Execution.Stages[i].Status != analysis.ExecutionStatusCompleted {
			t.Fatalf("completed stage lost: %+v", report.Execution)
		}
	}
	for i := stage + 1; i < len(report.Execution.Stages); i++ {
		if report.Execution.Stages[i].Status != analysis.ExecutionStatusSkipped {
			t.Fatalf("later stage ran: %+v", report.Execution)
		}
	}
}

func assertBoundaryMissingStats(t *testing.T, report *analysis.AnalyzeResult, lang string) {
	t.Helper()
	for _, notice := range report.Assessment.Limitations {
		if notice.Code == string(analysis.DiagnosticStatisticsMissing) {
			expected := "default assumptions"
			if lang == "zh-CN" {
				expected = "默认假设"
			}
			if !strings.Contains(notice.Message.Text, expected) {
				t.Fatalf("statistics message=%q", notice.Message.Text)
			}
			return
		}
	}
	t.Fatal("missing statistics limitation was discarded")
}

// Wait for a real lock wait, never infer that EXPLAIN started from a sleep.
func waitBoundaryExplainLock[T any](t *testing.T, ctx context.Context, pool *sql.DB, pid int, done <-chan T) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		if err := pool.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE pid=$1 AND wait_event_type='Lock' AND query LIKE 'EXPLAIN%')", pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		select {
		case result := <-done:
			t.Fatalf("request finished before native lock wait: %+v", result)
		case <-deadline.C:
			t.Fatal("no EXPLAIN lock wait observed")
		case <-ticker.C:
		}
	}
}

type boundaryCancelFactory struct {
	pgnative.Factory
	cancel   context.CancelFunc
	explains int
	creates  int
}

func (f *boundaryCancelFactory) Acquire(ctx context.Context) (pgnative.Session, error) {
	s, err := f.Factory.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	return &boundaryCancelSession{Session: s, factory: f}, nil
}

type boundaryCancelSession struct {
	pgnative.Session
	factory *boundaryCancelFactory
}

func (s *boundaryCancelSession) ValidatePlanningIdentity(ctx context.Context, identity pgdb.PlanningIdentity) error {
	return s.Session.(interface {
		ValidatePlanningIdentity(context.Context, pgdb.PlanningIdentity) error
	}).ValidatePlanningIdentity(ctx, identity)
}
func (s *boundaryCancelSession) SaveCandidateScope(ctx context.Context) error {
	return s.Session.(interface{ SaveCandidateScope(context.Context) error }).SaveCandidateScope(ctx)
}
func (s *boundaryCancelSession) RestoreCandidateScope(ctx context.Context) error {
	return s.Session.(interface{ RestoreCandidateScope(context.Context) error }).RestoreCandidateScope(ctx)
}
func (s *boundaryCancelSession) Explain(ctx context.Context, query, version string) (*pgexplain.NativePlan, error) {
	plan, err := s.Session.Explain(ctx, query, version)
	s.factory.explains++
	if err == nil && s.factory.explains == 2 {
		s.factory.cancel()
	}
	return plan, err
}

func (s *boundaryCancelSession) CreateIndex(ctx context.Context, ext pgnative.Extension, ddl string) (uint32, string, error) {
	s.factory.creates++
	return s.Session.CreateIndex(ctx, ext, ddl)
}
