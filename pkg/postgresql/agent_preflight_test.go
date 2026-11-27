package postgresql

import (
	"context"
	"errors"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"testing"
	"time"
)

func TestPreflightCancellationDoesNotAcquireResources(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if agent, err := NewAnalysisAgent(ctx, ""); agent != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled constructor: agent=%v error=%v", agent, err)
	}
	if agent, err := NewAnalysisAgent(context.Background(), "not-a-dsn"); agent != nil || err == nil {
		t.Fatalf("invalid DSN accepted: agent=%v error=%v", agent, err)
	}
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.connected = panicConnectedServices{}
	for _, method := range []struct {
		name string
		run  func(context.Context, string, ...analysis.RequestOption) (*analysis.AnalyzeResult, error)
	}{
		{"Analyze", agent.Analyze}, {"AnalyzeStatic", agent.AnalyzeStatic},
	} {
		t.Run(method.name, func(t *testing.T) {
			report, err := method.run(ctx, "SELECT 1")
			if report != nil || !errors.Is(err, context.Canceled) || agent.store != nil {
				t.Fatalf("cancelled request: report=%v error=%v", report, err)
			}
		})
	}
}

func TestPreflightSafety(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.connected = panicConnectedServices{}
	for _, tc := range []struct {
		id, sql string
		code    analysis.ErrorCode
	}{{"matrix.reject.parse", "SELECT FROM", analysis.ErrParseError}} {
		t.Run(tc.id, func(t *testing.T) {
			result, err := agent.AnalyzeStatic(context.Background(), tc.sql)
			var structured *analysis.AnalysisError
			if result == nil || result.Execution == nil || result.Execution.Status != "FAILED" || result.Execution.ReportStatus != "NOT_AVAILABLE" || result.ValidateResult() != nil || !errors.As(err, &structured) || structured.Code != tc.code || structured.Stage != analysis.StageParse {
				t.Fatalf("result=%+v error=%v", result, err)
			}
		})
	}
	for _, kind := range []string{"canceled", "deadline"} {
		t.Run("analyze.session."+kind, func(t *testing.T) {
			var ctx context.Context
			var cancel context.CancelFunc
			want := context.Canceled
			if kind == "deadline" {
				ctx, cancel = context.WithDeadline(context.Background(), time.Unix(0, 0))
				want = context.DeadlineExceeded
			} else {
				ctx, cancel = context.WithCancel(context.Background())
				cancel()
			}
			defer cancel()
			result, err := agent.Analyze(ctx, `SELECT * FROM users WHERE id=1`)
			if result != nil || !errors.Is(err, want) {
				t.Fatalf("result=%+v error=%v", result, err)
			}
		})
	}
	t.Run("matrix.safety.ddl", func(t *testing.T) {
		report, err := agent.AnalyzeDDL(context.Background(), `CREATE TABLE new_items(id bigint NOT NULL PRIMARY KEY)`)
		if err != nil {
			t.Fatal(err)
		}
		if report.Assessment.NativePlan != nil || len(report.Assessment.Evaluations) != 0 {
			t.Fatal("DDL analysis must neither execute caller DDL nor fabricate executable actions")
		}
	})
}
