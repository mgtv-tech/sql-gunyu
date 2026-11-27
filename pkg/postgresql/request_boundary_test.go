package postgresql

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestRequestBoundaryReasons(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		reason string
	}{
		{"cancel", context.Canceled, "CANCELLED"},
		{"request deadline", context.DeadlineExceeded, "DEADLINE_EXCEEDED"},
		{"server interruption", &pgconn.PgError{Code: "57014", Message: "private server detail"}, "QUERY_CANCELLED"},
		{"catalog permission", &pgconn.PgError{Code: "42501", Message: "private server detail"}, "INSUFFICIENT_PRIVILEGES"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stages := newExecutionStages()
			stages.failed(2, fmt.Errorf("operation: %w", tc.err), "METADATA_UNAVAILABLE")
			if stages[2].ReasonCode != tc.reason {
				t.Fatalf("reason=%s want=%s", stages[2].ReasonCode, tc.reason)
			}
		})
	}
}

func TestCatalogPermissionErrorClassification(t *testing.T) {
	for _, stage := range []analysis.AnalysisStage{analysis.StageMetadata, analysis.StageBind, analysis.StageExplain} {
		cause := &pgconn.PgError{Code: "42501", Message: "private permission detail"}
		err := connectedStageError(stage, "safe operation", fmt.Errorf("catalog: %w", cause))
		var typed *analysis.AnalysisError
		if !errors.As(err, &typed) || typed.Code != analysis.ErrInsufficientPrivileges || typed.Stage != stage || !errors.Is(err, cause) || strings.Contains(err.Error(), "private") {
			t.Fatalf("stage=%s error=%v", stage, err)
		}
	}
}

func TestMissingStatisticsPublicNoticePreservesRelationAndSafeMessage(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	for _, lang := range []string{"en", "zh-CN"} {
		facts := &analysis.Result{SQL: "SELECT 1", Engine: analysis.EnginePostgreSQL, Language: lang, Status: analysis.AnalysisStatusPartial,
			Warnings: []analysis.Diagnostic{
				{Code: analysis.DiagnosticStatisticsMissing, Stage: analysis.StageMetadata, Feature: "public.a", Message: "private detail"},
				{Code: analysis.DiagnosticStatisticsMissing, Stage: analysis.StageMetadata, Feature: "public.b", Message: "private detail"},
			}}
		report := agent.buildReport(facts, "CONNECTED", analysis.RequestOptions{})
		if len(report.Assessment.Limitations) != 2 {
			t.Fatalf("lost relation notices: %+v", report.Assessment.Limitations)
		}
		for _, notice := range report.Assessment.Limitations {
			expected := "default assumptions"
			if lang == "zh-CN" {
				expected = "默认假设"
			}
			if !strings.Contains(notice.Message.Text, expected) || strings.Contains(notice.Message.Text, "private") || notice.Message.Ref.Args["Relation"] == nil {
				t.Fatalf("notice=%+v", notice)
			}
		}
	}
}
