package mysql

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func stagedAgent(t *testing.T) *Agent {
	t.Helper()
	agent, err := NewAgent(context.Background(), "", WithSchema("demo"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	return agent
}

func TestStagedAnalyzeRetainsStaticBeforeConnectionFailure(t *testing.T) {
	agent := stagedAgent(t)
	const sql = "SELECT id FROM orders WHERE note = NULL OR note = NULL"
	calls := 0
	agent.openResources = func(context.Context, string) (*onlineResources, error) {
		calls++
		return nil, errors.New("private-driver-details")
	}
	bundle, err := agent.Analyze(context.Background(), sql)
	if err == nil || calls != 1 || bundle == nil {
		t.Fatalf("calls=%d bundle=%+v err=%v", calls, bundle, err)
	}
	ids := map[string]bool{}
	for _, issue := range bundle.Issues {
		if issue.Code == string(optimizer.IssueWhereCompareNull) {
			if issue.ID == "" || ids[issue.ID] {
				t.Fatal("repeated NULL predicates lost their report-local IDs")
			}
			ids[issue.ID] = true
		}
	}
	if len(ids) != 2 {
		t.Fatalf("static NULL diagnoses lost: %v", ids)
	}
	if bundle.Execution.Stages[1].Status != "COMPLETED" || bundle.Execution.Stages[2].ReasonCode != "CONNECTION_UNAVAILABLE" {
		t.Fatalf("stages=%+v", bundle.Execution.Stages)
	}
	wire, marshalErr := json.Marshal(bundle)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	if strings.Contains(string(wire), "issue_identity_version") {
		t.Fatal("analysis must not expose an issue identity algorithm version")
	}
	if strings.Contains(string(wire), "private-driver-details") || strings.Contains(err.Error(), "private-driver-details") {
		t.Fatal("driver details leaked")
	}
	if err := bundle.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
}

func TestStagedAnalyzeDoesNotApplyStorageBudget(t *testing.T) {
	agent := stagedAgent(t)
	sql := "SELECT id FROM orders WHERE note = NULL /*" + strings.Repeat("x", (4<<20)+1) + "*/"
	bundle, err := agent.Analyze(context.Background(), sql, WithRequestRuleSet(&optimizer.RuleSet{Rules: []string{"where_audit.compare_null"}}))
	if err == nil || bundle == nil {
		t.Fatal("connection failure must retain the complete static report, regardless of storage size")
	}
	if len(bundle.Issues) != 1 || bundle.Issues[0].Code != string(optimizer.IssueWhereCompareNull) {
		t.Fatal("large report lost its diagnosis")
	}
	if err := bundle.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(bundle)
	if err != nil || len(wire) <= 4<<20 {
		t.Fatalf("report was truncated: bytes=%d err=%v", len(wire), err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(wire, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"findings", "artifacts"} {
		if _, ok := fields[key]; ok {
			t.Errorf("storage-only field %q must not be part of the library result", key)
		}
	}
}

func TestStagedAnalyzeDoesNotAcquireForParseFailureOrDDL(t *testing.T) {
	for _, test := range []struct {
		name, sql   string
		parseStatus string
		wantErr     bool
	}{
		{"invalid syntax", "SELECT FROM", "FAILED", true},
		{"DDL", "CREATE TABLE orders (id INT)", "COMPLETED", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			agent := stagedAgent(t)
			agent.openResources = func(context.Context, string) (*onlineResources, error) {
				t.Fatal("unexpected connection acquisition")
				return nil, nil
			}
			result, err := agent.Analyze(context.Background(), test.sql)
			if (err != nil) != test.wantErr || result.Execution.Stages[0].Status != test.parseStatus {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if !test.wantErr && result.Execution.Stages[2].Status != "NOT_APPLICABLE" {
				t.Fatal("DDL online coverage must be inapplicable")
			}
		})
	}
}

type countedASTRule struct {
	name  string
	calls *atomic.Int32
	after func()
}

func (r countedASTRule) Name() string {
	if r.name != "" {
		return r.name
	}
	return "counted_ast"
}
func (countedASTRule) SubRules() []string                   { return []string{"syntax"} }
func (countedASTRule) Requires() optimizer.AnalyzerRequires { return optimizer.RequiresAST }
func (r countedASTRule) Analyze(*optimizer.AnalyzeContext) *optimizer.RuleResult {
	r.calls.Add(1)
	if r.after != nil {
		r.after()
	}
	return &optimizer.RuleResult{Rule: r.Name(), Issues: []*optimizer.Issue{{Type: optimizer.IssueWhereCompareNull, Source: optimizer.SourceAST, Severity: analysis.SeverityWarning, Clause: "WHERE", ExplainLine: -1}}}
}

func TestStagedAnalyzeCancellationDuringStaticChecksRetainsCompletedWork(t *testing.T) {
	agent := stagedAgent(t)
	for _, name := range agent.optimizer.Registry().AllRuleNames() {
		agent.optimizer.Registry().DisableRule(name)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var checks atomic.Int32
	agent.optimizer.Registry().RegisterRule(countedASTRule{name: "cancel_after_static", calls: &checks, after: cancel})
	agent.optimizer.Registry().RegisterRule(countedASTRule{name: "after_cancellation", calls: &checks})
	agent.openResources = func(context.Context, string) (*onlineResources, error) {
		t.Fatal("connection acquired after a static check cancelled the context")
		return nil, nil
	}
	bundle, err := agent.Analyze(ctx, "SELECT 1")
	if !errors.Is(err, context.Canceled) || checks.Load() != 1 {
		t.Fatalf("checks=%d err=%v", checks.Load(), err)
	}
	if bundle == nil || len(bundle.Issues) != 1 {
		t.Fatal("cancellation lost the completed static check's diagnosis")
	}
	if bundle.Execution.Stages[1].Status != "PARTIAL" || bundle.Execution.Stages[1].ReasonCode != "CANCELLED" {
		t.Fatalf("static coverage=%+v", bundle.Execution.Stages[1])
	}
	if err := bundle.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
}

func TestStagedAnalyzeChecksAndNativeFormatsRunOnce(t *testing.T) {
	for _, test := range []struct {
		name                               string
		failJSON, failPlain, malformedJSON bool
	}{
		{name: "collected formats"},
		{name: "JSON failure retains rows", failJSON: true},
		{name: "traditional failure retains JSON", failPlain: true},
		{name: "malformed JSON retains rows", malformedJSON: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			agent := stagedAgent(t)
			var checks atomic.Int32
			for _, name := range agent.optimizer.Registry().AllRuleNames() {
				agent.optimizer.Registry().DisableRule(name)
			}
			agent.optimizer.Registry().RegisterRule(countedASTRule{calls: &checks})
			online, mock := newMockConnectedAgent(t, "demo")
			agent.opts.charset, agent.opts.collation = "utf8mb4", "utf8mb4_bin"
			const sql = "SELECT 1"
			mock.ExpectExec(regexp.QuoteMeta("USE `demo`")).WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectQuery(regexp.QuoteMeta("SELECT VERSION()")).WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow("8.0.36"))
			plain := mock.ExpectQuery(regexp.QuoteMeta("EXPLAIN " + sql))
			if test.failPlain {
				plain.WillReturnError(errors.New("private-row-error"))
			} else {
				plain.WillReturnRows(sqlmock.NewRows([]string{"id", "select_type", "Extra"}).AddRow(1, "SIMPLE", "No tables used"))
			}
			query := mock.ExpectQuery(regexp.QuoteMeta("EXPLAIN FORMAT=JSON " + sql))
			if test.failJSON {
				query.WillReturnError(errors.New("private-plan-error"))
			} else if test.malformedJSON {
				query.WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow("{malformed"))
			} else {
				query.WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(`{"query_block":{"select_id":1,"message":"No tables used"}}`))
			}
			agent.openResources = func(context.Context, string) (*onlineResources, error) {
				if checks.Load() != 1 {
					t.Fatal("connection acquisition preceded static work")
				}
				return &onlineResources{db: online.db, canonicalizer: online.canonicalizer}, nil
			}
			bundle, err := agent.Analyze(context.Background(), sql)
			if (err != nil) != (test.failJSON || test.malformedJSON) {
				t.Fatalf("analysis error=%v", err)
			}
			if checks.Load() != 1 || bundle == nil || (bundle.Explain == nil) != test.failPlain {
				t.Fatalf("checks=%d bundle=%+v", checks.Load(), bundle)
			}
			if bundle.Explain != nil && len(bundle.Explain.Rows) != 1 {
				t.Fatal("recorded rows were lost")
			}
			if (test.failPlain || test.failJSON || test.malformedJSON) && bundle.Execution.Stages[3].Status != "PARTIAL" {
				t.Fatalf("native coverage=%+v", bundle.Execution.Stages[3])
			}
			if len(bundle.Issues) != 1 || bundle.Issues[0].Code != string(optimizer.IssueWhereCompareNull) {
				t.Fatal("static diagnosis lost or duplicated")
			}
			if err := bundle.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestStagedAnalyzeCancellationAndConcurrentInvocations(t *testing.T) {
	agent := stagedAgent(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	bundle, err := agent.Analyze(ctx, "SELECT 1")
	if !errors.Is(err, context.Canceled) || bundle != nil {
		t.Fatalf("bundle=%+v err=%v", bundle, err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, err := agent.Analyze(context.Background(), "SELECT id FROM orders WHERE note = NULL")
			if err == nil || b == nil {
				t.Errorf("missing partial report: %v", err)
			}
		}()
	}
	wg.Wait()
}

func TestStagedAnalyzeConnectionCancellationRetainsStaticWork(t *testing.T) {
	agent := stagedAgent(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	agent.openResources = func(context.Context, string) (*onlineResources, error) {
		cancel()
		return nil, context.Canceled
	}
	result, err := agent.Analyze(ctx, "SELECT id FROM orders WHERE note = NULL")
	if !errors.Is(err, context.Canceled) || result == nil || result.Execution.Stages[2].ReasonCode != "CANCELLED" {
		t.Fatalf("cancellation lost completed work: %+v %v", result, err)
	}
	if len(result.Issues) != 1 || result.Issues[0].Code != string(optimizer.IssueWhereCompareNull) {
		t.Fatal("connection cancellation lost the static diagnosis")
	}
	if err := result.ValidateResult(); err != nil {
		t.Fatal(err)
	}
}

func TestStagedAnalyzeStageMessagesUseRequestLanguage(t *testing.T) {
	agent := stagedAgent(t)
	var want string
	for _, lang := range []string{"en", "zh", "unsupported-language"} {
		bundle, _ := agent.Analyze(context.Background(), "SELECT id FROM orders WHERE note = NULL", WithRequestLanguage(lang))
		if bundle == nil {
			t.Fatal("missing static report")
		}
		id := bundle.Issues[0].ID
		if want == "" {
			want = id
		} else if want != id {
			t.Fatal("language changed identity")
		}
		text := bundle.Execution.Stages[2].Message.Text
		if lang == "zh" {
			if !strings.Contains(text, "分析阶段") {
				t.Fatalf("missing Chinese translation: %s", text)
			}
		} else if !strings.HasPrefix(text, "Analysis stage") {
			t.Fatalf("missing English fallback: %s", text)
		}
	}
}

func TestPreparedSessionDatabaseUsesFrozenBindings(t *testing.T) {
	for _, test := range []struct {
		name, requestDefault, want string
		tables                     []optimizer.RelationRef
		wantErr                    bool
	}{
		{name: "explicit request", requestDefault: "demo", want: "demo"},
		{name: "one bound database", want: "demo", tables: []optimizer.RelationRef{{Database: "demo", Table: "orders"}}},
		{name: "no physical binding", wantErr: true},
		{name: "unresolved binding", tables: []optimizer.RelationRef{{Table: "orders"}}, wantErr: true},
		{name: "multiple databases", tables: []optimizer.RelationRef{{Database: "demo", Table: "orders"}, {Database: "other", Table: "orders"}}, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := analysisRequest{requestDefault: test.requestDefault, canonicalizer: relation.MustCanonicalizer(0)}
			err := resolvePreparedSessionDatabase(&req, &optimizer.OptimizeResult{TablesAnalyzed: test.tables})
			if (err != nil) != test.wantErr {
				t.Fatalf("error=%v", err)
			}
			if !test.wantErr && req.sessionDatabase != test.want {
				t.Fatalf("session database=%q want=%q", req.sessionDatabase, test.want)
			}
		})
	}
}

func BenchmarkStagedAnalyzeOfflineFailure(b *testing.B) {
	agent, err := NewAgent(context.Background(), "", WithSchema("demo"))
	if err != nil {
		b.Fatal(err)
	}
	defer agent.Close()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = agent.Analyze(context.Background(), "SELECT id FROM orders WHERE note = NULL")
	}
}
