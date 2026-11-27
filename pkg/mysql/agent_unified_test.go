package mysql

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/DATA-DOG/go-sqlmock"
	"regexp"
	"sync/atomic"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestUnifiedConstructorIsLocal(t *testing.T) {
	a, err := NewAgent(context.Background(), "user:secret@tcp(127.0.0.1:1)/demo")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if a.db != nil || a.ServerVersion().Major != 0 {
		t.Fatal("constructor opened resources")
	}
	r, err := a.AnalyzeStatic(context.Background(), "SELECT id FROM orders WHERE id = NULL")
	if err != nil || r == nil || len(r.Issues) == 0 {
		t.Fatalf("static result=%+v err=%v", r, err)
	}
}

func TestUnifiedExecutionJSONFields(t *testing.T) {
	a, err := NewAgent(context.Background(), "", WithSchema("demo"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	for _, sql := range []string{"SELECT FROM", "SELECT id FROM orders", "CREATE TABLE items(id INT)"} {
		t.Run(sql, func(t *testing.T) {
			r, _ := a.Analyze(context.Background(), sql)
			if r == nil || r.Execution == nil {
				t.Fatal("missing execution report")
			}
			wire, err := json.Marshal(r.Execution)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(wire, &fields); err != nil {
				t.Fatal(err)
			}
			if len(fields) != 3 || fields["status"] == nil || fields["report_status"] == nil || fields["stages"] == nil {
				t.Fatalf("unexpected execution fields: %s", wire)
			}
		})
	}
}

func TestUnifiedOfflinePartialAndParseFailure(t *testing.T) {
	a, err := NewAgent(context.Background(), "", WithSchema("demo"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	var public analysis.Agent = a
	r, err := public.Analyze(context.Background(), "SELECT id FROM orders WHERE id = NULL")
	if err == nil || r == nil || len(r.Issues) == 0 {
		t.Fatalf("partial result=%+v err=%v", r, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = public.Analyze(ctx, "SELECT 1")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation=%v", err)
	}
}

func TestUnifiedFailureExecutionAndUnprobedBindings(t *testing.T) {
	a, _ := NewAgent(context.Background(), "", WithSchema("Demo"))
	defer a.Close()
	for _, cap := range a.Capabilities() {
		if cap.ID == analysis.CapabilityMetadata && cap.Reason != "NOT_PROBED" {
			t.Fatal(cap)
		}
	}
	r, err := a.Analyze(context.Background(), "SELECT FROM")
	if err == nil || r == nil || r.Execution.ReportStatus != "NOT_AVAILABLE" || r.Execution.Stages[0].Status != "FAILED" {
		t.Fatalf("parse=%+v %v", r, err)
	}
	if err := r.ValidateResult(); err != nil {
		t.Fatal(err)
	}
	if err := r.ValidateReferences(); err == nil {
		t.Fatal("failure accepted as report")
	}
	r, err = a.Analyze(context.Background(), "SELECT id FROM Orders WHERE id = NULL")
	if !errors.Is(err, ErrConnectionNotConfigured) || r.Execution.Status != "PARTIAL" || r.Execution.ReportStatus != "AVAILABLE" {
		t.Fatalf("partial=%+v %v", r, err)
	}
	if len(r.Tables) != 0 || len(r.Issues) != 1 || r.Issues[0].Targets[0].BindingStatus != "UNRESOLVED" {
		t.Fatal("unprobed server fabricated physical bindings")
	}
	if err := r.ValidateResult(); err != nil {
		t.Fatal(err)
	}
	r, err = a.Analyze(context.Background(), "CREATE TABLE items(id INT)")
	if err != nil || r.Execution.Status != "COMPLETED" || r.Execution.Stages[2].Status != "NOT_APPLICABLE" {
		t.Fatalf("DDL=%+v %v", r, err)
	}
	r, err = a.AnalyzeStatic(context.Background(), "SELECT id FROM Orders WHERE id = NULL")
	if err != nil || r.Execution.Stages[2].ReasonCode != "NOT_REQUESTED" {
		t.Fatalf("static=%+v %v", r, err)
	}
}

func TestUnifiedConfigurationAndRequestFreeze(t *testing.T) {
	if a, err := NewAgent(context.Background(), "not-a-dsn"); err == nil || a != nil {
		t.Fatal("invalid DSN accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewAgent(ctx, ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	a, err := NewAgent(context.Background(), "", WithSchema("demo"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	calls := 0
	r, err := a.AnalyzeStatic(context.Background(), "SELECT 1", func(o *analysis.RequestOptions) { calls++; o.Database = "other"; o.Language = "zh" })
	if err != nil || calls != 1 || r.Context.Database != "other" || r.Context.Language != "zh" {
		t.Fatalf("calls=%d result=%+v err=%v", calls, r, err)
	}
}

func TestUnifiedNativeFormatsAndStaticChecksOnce(t *testing.T) {
	for _, failure := range []string{"none", "plain", "json"} {
		t.Run(failure, func(t *testing.T) {
			a, mock := newMockConnectedAgent(t, "demo")
			a.opts.charset, a.opts.collation = "utf8mb4", "utf8mb4_bin"
			a.catalog, _ = buildLocaleCatalog(nil)
			var calls atomic.Int32
			for _, name := range a.optimizer.Registry().AllRuleNames() {
				a.optimizer.Registry().DisableRule(name)
			}
			a.optimizer.Registry().RegisterRule(countedASTRule{calls: &calls})
			mock.ExpectExec("USE").WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectQuery(regexp.QuoteMeta("SELECT VERSION()")).WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow("8.0.36"))
			plain := mock.ExpectQuery(regexp.QuoteMeta("EXPLAIN SELECT 1"))
			if failure == "plain" {
				plain.WillReturnError(errors.New("private plain failure"))
			} else {
				plain.WillReturnRows(sqlmock.NewRows([]string{"id", "select_type", "type", "Extra"}).AddRow(1, "SIMPLE", "ALL", "Using filesort; Using temporary"))
			}
			native := mock.ExpectQuery(regexp.QuoteMeta("EXPLAIN FORMAT=JSON SELECT 1"))
			if failure == "json" {
				native.WillReturnError(errors.New("private JSON failure"))
			} else {
				native.WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow("{\"query_block\":{\"select_id\":1,\"message\":\"No tables used\"}}"))
			}
			r, err := a.Analyze(context.Background(), "SELECT 1")
			if (err != nil) != (failure == "json") {
				t.Fatal(err)
			}
			if calls.Load() != 1 || len(r.Issues) != 1 {
				t.Fatal("static check duplicated or lost")
			}
			if (r.Explain == nil) != (failure == "plain") {
				t.Fatal("independent Explain evidence lost")
			}
			if err := r.ValidateResult(); err != nil {
				t.Fatal(err)
			}
			if failure != "none" && r.Execution.Stages[3].Status != "PARTIAL" {
				t.Fatal(r.Execution)
			}
			if r.Explain != nil {
				if err := r.Explain.ValidateEvidence(); err != nil {
					t.Fatal(err)
				}
				clone := r.Clone()
				en := clone.Explain.Rows[0].FieldAnalysis["native_method"].ToolTip
				a.RenderResult(clone, "zh")
				zh := clone.Explain.Rows[0].FieldAnalysis["native_method"].ToolTip
				if en == zh || zh == "" || r.Explain.Rows[0].FieldAnalysis["native_method"].ToolTip != en {
					t.Fatal("Explain clone/translation lost")
				}
				a.RenderResult(clone, "en")
				if clone.Explain.Rows[0].FieldAnalysis["native_method"].ToolTip != en {
					t.Fatal("Explain English round trip failed")
				}
			}
			// Even a connected Agent must not issue queries for the narrow static API.
			_, err = a.AnalyzeStatic(context.Background(), "SELECT 1")
			if err != nil {
				t.Fatal(err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func BenchmarkUnifiedOfflinePartial(b *testing.B) {
	a, err := NewAgent(context.Background(), "", WithSchema("demo"))
	if err != nil {
		b.Fatal(err)
	}
	defer a.Close()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r, _ := a.Analyze(context.Background(), "SELECT id FROM orders WHERE id = NULL")
		if i == 0 {
			wire, _ := json.Marshal(r)
			b.ReportMetric(float64(len(wire)), "report-bytes")
		}
	}
}

func BenchmarkUnifiedColdConstructor(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		a, err := NewAgent(context.Background(), "", WithSchema("demo"))
		if err != nil {
			b.Fatal(err)
		}
		a.Close()
	}
}

func TestUnifiedWarmStaticUsesObservedVersionWithoutIO(t *testing.T) {
	a, _ := NewAgent(context.Background(), "user:secret@tcp(127.0.0.1:1)/demo")
	defer a.Close()
	a.lifecycleMu.Lock()
	a.canonicalizerSet = true
	a.server = analysis.ServerVersion{Major: 8, Minor: 0, Raw: "8.0.36"}
	a.lifecycleMu.Unlock()
	r, err := a.AnalyzeStatic(context.Background(), "SELECT id FROM orders ORDER BY id ASC, name DESC")
	if err != nil {
		t.Fatal(err)
	}
	for _, issue := range r.Issues {
		if issue.Code == "ORDERBY_MIXED_ASC_DESC" {
			t.Fatal("MySQL 8 static report used pre-8 ordering semantics")
		}
	}
	if a.db != nil {
		t.Fatal("static method initialized a pool")
	}
}

func TestUnifiedDatabasePreflightDefersCaseSemantics(t *testing.T) {
	facts := &optimizer.OptimizeResult{TablesAnalyzed: []optimizer.RelationRef{{Database: "Demo", Table: "Orders"}, {Database: "demo", Table: "orders"}}}
	req := analysisRequest{canonicalizer: relation.MustCanonicalizer(0)}
	if err := preflightPreparedDatabase(&req, facts); err != nil {
		t.Fatalf("unprobed case mode rejected fully qualified names: %v", err)
	}
	for _, mode := range []int{0, 1, 2} {
		req.canonicalizer = relation.MustCanonicalizer(mode)
		req.sessionDatabase = ""
		err := resolvePreparedSessionDatabase(&req, facts)
		if (err != nil) != (mode == 0) {
			t.Fatalf("mode=%d err=%v", mode, err)
		}
		if mode != 0 && req.sessionDatabase != "Demo" {
			t.Fatal("display spelling lost")
		}
	}
	facts.TablesAnalyzed[0].Database = ""
	if err := preflightPreparedDatabase(&req, facts); !errors.Is(err, ErrDatabaseRequired) {
		t.Fatal("unqualified relation passed preflight")
	}
}
