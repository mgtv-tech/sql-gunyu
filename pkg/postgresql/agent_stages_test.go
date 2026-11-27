package postgresql

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
)

type stagedCancellationRule struct {
	name  string
	calls *atomic.Int32
	after func()
}

func (r stagedCancellationRule) Name() string                      { return r.name }
func (stagedCancellationRule) SubRules() []string                  { return nil }
func (stagedCancellationRule) Requirements() optimizer.Requirement { return optimizer.RequiresAST }
func (r stagedCancellationRule) Analyze(*optimizer.AnalyzeContext) []*analysis.Issue {
	r.calls.Add(1)
	if r.after != nil {
		r.after()
	}
	return []*analysis.Issue{{Rule: r.name, Type: "COMPLETED_STATIC_CHECK", Severity: analysis.SeverityNotice, DescriptionRef: &analysis.MessageRef{ID: "PGStageFixture", Default: "Completed static check"}}}
}

func TestStagedCancellationDuringStaticRetainsCompletedWork(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	registry := optimizer.NewRegistry(stagedCancellationRule{"A.CANCEL", &calls, cancel}, stagedCancellationRule{"B.LATE", &calls, nil})
	a, err := NewAnalysisAgent(context.Background(), "", WithRuleRegistry(registry))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	a.openResources = func(context.Context, string) (*onlineResources, error) {
		t.Fatal("cancelled static stage acquired connection")
		return nil, nil
	}
	r, err := a.Analyze(ctx, "SELECT 1")
	if !errors.Is(err, context.Canceled) || calls.Load() != 1 || r == nil || len(r.Issues) != 1 || r.Issues[0].Code != "COMPLETED_STATIC_CHECK" || r.Execution.Stages[1].Status != "PARTIAL" || r.Execution.Stages[1].ReasonCode != "CANCELLED" {
		t.Fatalf("retained=%+v error=%v calls=%d", r, err, calls.Load())
	}
	if err := r.ValidateResult(); err != nil {
		t.Fatal(err)
	}
}

func TestStageMessagesRespectLanguageAndIdentity(t *testing.T) {
	a, _ := NewAnalysisAgent(context.Background(), "")
	t.Cleanup(a.Close)
	var identity string
	for _, language := range []string{"en", "zh", "unsupported-language"} {
		r, _ := a.Analyze(context.Background(), "SELECT id FROM orders WHERE note = NULL", analysis.WithLanguage(language))
		if r == nil || len(r.Issues) != 1 {
			t.Fatal("static evidence missing")
		}
		if identity == "" {
			identity = r.Issues[0].ID
		} else if identity != r.Issues[0].ID {
			t.Fatal("language changed identity")
		}
		message := r.Execution.Stages[2].Message
		if message == nil {
			t.Fatal("stage reason missing")
		}
		if language == "zh" && !strings.Contains(message.Text, "分析阶段") || language != "zh" && !strings.HasPrefix(message.Text, "Analysis stage") {
			t.Fatalf("language=%s message=%s", language, message.Text)
		}
	}
}

func TestUnifiedExecutionAndOfflinePartial(t *testing.T) {
	a, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	for _, tc := range []struct {
		sql, status, available string
		wantError              bool
	}{
		{"SELECT FROM", "FAILED", "NOT_AVAILABLE", true},
		{"SELECT id FROM orders WHERE id = NULL", "PARTIAL", "AVAILABLE", true},
		{"CREATE TABLE items(id INT)", "COMPLETED", "AVAILABLE", false},
	} {
		t.Run(tc.sql, func(t *testing.T) {
			r, err := a.Analyze(context.Background(), tc.sql)
			if (err != nil) != tc.wantError || r == nil || r.Execution == nil {
				t.Fatalf("result=%+v error=%v", r, err)
			}
			if r.Execution.Status != tc.status || r.Execution.ReportStatus != tc.available {
				t.Fatalf("execution=%+v", r.Execution)
			}
			if err := r.ValidateResult(); err != nil {
				t.Fatal(err)
			}
			wire, marshalErr := json.Marshal(r.Execution)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(wire, &fields); err != nil {
				t.Fatal(err)
			}
			if len(fields) != 3 || fields["status"] == nil || fields["report_status"] == nil || fields["stages"] == nil {
				t.Fatalf("execution wire=%s", wire)
			}
			if tc.status == "PARTIAL" {
				if !errors.Is(err, ErrConnectionNotConfigured) || len(r.Tables) != 0 || len(r.Issues) != 1 || r.Issues[0].Type != "NULL_COMPARISON" || r.Issues[0].Targets[0].BindingStatus != "UNRESOLVED" {
					t.Fatalf("unprobed bindings=%+v error=%v", r, err)
				}
			}
			if tc.status == "FAILED" && r.ValidateReferences() == nil {
				t.Fatal("execution-only failure accepted as a report")
			}
		})
	}
	r, err := a.AnalyzeStatic(context.Background(), "SELECT id FROM orders WHERE id = NULL")
	if err != nil || r.Execution.Stages[2].ReasonCode != "NOT_REQUESTED" {
		t.Fatalf("static execution=%+v error=%v", r, err)
	}
}

func TestStagedFailuresRetainStaticAndFreezeRequest(t *testing.T) {
	a, _ := NewAnalysisAgent(context.Background(), "", WithLanguage("en"))
	t.Cleanup(a.Close)
	var opens, options atomic.Int32
	private := errors.New("private-password-and-host")
	a.openResources = func(context.Context, string) (*onlineResources, error) { opens.Add(1); return nil, private }
	r, err := a.Analyze(context.Background(), "SELECT id FROM orders WHERE id = NULL", func(o *analysis.RequestOptions) { options.Add(1); o.Language = "zh" })
	if !errors.Is(err, private) || strings.Contains(err.Error(), "private-password") || opens.Load() != 1 || options.Load() != 1 {
		t.Fatalf("open=%d options=%d err=%v", opens.Load(), options.Load(), err)
	}
	if r == nil || len(r.Issues) != 1 || r.Execution.Stages[0].Status != "COMPLETED" || r.Execution.Stages[1].Status != "COMPLETED" || r.Execution.Stages[2].Status != "FAILED" {
		t.Fatalf("report=%+v", r)
	}
	if r.Execution.Stages[2].Message == nil || !strings.Contains(r.Execution.Stages[2].Message.Text, "分析阶段") {
		t.Fatalf("stage=%+v", r.Execution.Stages[2])
	}
	english := a.RenderResult(r, "en")
	if !strings.Contains(english.Execution.Stages[2].Message.Text, "Analysis stage") || !strings.Contains(r.Execution.Stages[2].Message.Text, "分析阶段") {
		t.Fatal("stage translation lost reference or mutated input")
	}
	if err := r.ValidateResult(); err != nil {
		t.Fatal(err)
	}
}

func TestStagedParseAndDDLNeverAcquire(t *testing.T) {
	a, _ := NewAnalysisAgent(context.Background(), "")
	t.Cleanup(a.Close)
	a.openResources = func(context.Context, string) (*onlineResources, error) {
		t.Fatal("parse failure or DDL acquired a connection")
		return nil, nil
	}
	for _, sql := range []string{"SELECT FROM", "CREATE TABLE items(id INT)", "DROP TABLE items", "ALTER TABLE items DROP COLUMN id"} {
		r, _ := a.Analyze(context.Background(), sql)
		if r == nil || r.Execution == nil {
			t.Fatal("missing stage report")
		}
		if err := r.ValidateResult(); err != nil {
			t.Fatal(err)
		}
		if sql != "SELECT FROM" && r.Execution.Stages[2].Status != "NOT_APPLICABLE" {
			t.Fatalf("DDL stages=%+v", r.Execution)
		}
	}
}

func TestExplainPreflightReturnsFailureExecution(t *testing.T) {
	a, _ := NewAnalysisAgent(context.Background(), "")
	t.Cleanup(a.Close)
	a.openResources = func(context.Context, string) (*onlineResources, error) {
		t.Fatal("unsupported SQL opened connection")
		return nil, nil
	}
	for _, sql := range []string{"SHOW TABLES", "SELECT FROM", "SELECT $1", "SELECT 1; SELECT 2"} {
		r, err := a.Explain(context.Background(), sql)
		if err == nil || r == nil || r.Execution == nil || r.Execution.Stages[0].Status != "FAILED" || r.Execution.ReportStatus != "NOT_AVAILABLE" || r.NativeExplain != nil || r.ValidateEvidence() == nil {
			t.Fatalf("failed explain=%+v error=%v", r, err)
		}
		if err := r.Execution.Validate(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStagedCancellationAndConcurrentInvocations(t *testing.T) {
	a, _ := NewAnalysisAgent(context.Background(), "")
	t.Cleanup(a.Close)
	started := make(chan struct{})
	a.openResources = func(ctx context.Context, _ string) (*onlineResources, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	type outcome struct {
		r   *analysis.AnalyzeResult
		err error
	}
	done := make(chan outcome, 1)
	go func() { r, err := a.Analyze(ctx, "SELECT id FROM orders WHERE id = NULL"); done <- outcome{r, err} }()
	<-started
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := a.AnalyzeStatic(context.Background(), "SELECT id FROM orders WHERE id = NULL")
			if err != nil || r == nil || len(r.Issues) != 1 || r.Execution.Status != "COMPLETED" {
				t.Errorf("concurrent static=%+v err=%v", r, err)
			}
		}()
	}
	cancel()
	got := <-done
	wg.Wait()
	if !errors.Is(got.err, context.Canceled) || got.r == nil || len(got.r.Issues) != 1 || got.r.Execution.Stages[2].ReasonCode != "CANCELLED" || len(got.r.Tables) != 0 {
		t.Fatalf("cancelled=%+v error=%v", got.r, got.err)
	}
	if err := got.r.ValidateResult(); err != nil {
		t.Fatal(err)
	}
}

func TestStagedFailureHasNoStorageTruncation(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.connected = panicConnectedServices{}
	sql := "SELECT id FROM orders WHERE note = NULL /*" + strings.Repeat("x", (4<<20)+1) + "*/"
	report, err := agent.Analyze(context.Background(), sql, func(options *analysis.RequestOptions) {
		options.RuleNames = []string{"PG.NULL_COMPARISON"}
	})
	if !errors.Is(err, ErrConnectionNotConfigured) || report == nil || report.Execution.Status != "PARTIAL" {
		t.Fatalf("missing partial result: %v", err)
	}
	if report.Context.SQL != sql || len(report.Issues) != 1 || report.Issues[0].Code != "NULL_COMPARISON" {
		t.Fatal("large SQL lost its source or diagnostic")
	}
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(report)
	if err != nil || len(encoded) <= 4<<20 {
		t.Fatalf("report truncated: bytes=%d error=%v", len(encoded), err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"findings", "artifacts"} {
		if _, exists := wire[field]; exists {
			t.Fatalf("storage-only field %s entered library report", field)
		}
	}
}
