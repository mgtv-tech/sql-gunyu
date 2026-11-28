package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/stretchr/testify/require"
)

type scripted struct {
	analysis.Agent // unexpected calls (including a second Explain) fail the test.
	step           func(context.Context, string) (*analysis.AnalyzeResult, error)
}

func (a scripted) Analyze(ctx context.Context, q string, _ ...analysis.RequestOption) (*analysis.AnalyzeResult, error) {
	return a.step(ctx, q)
}

func completed(issues ...*analysis.Issue) *analysis.AnalyzeResult {
	return &analysis.AnalyzeResult{Execution: &analysis.ExecutionReport{Status: "COMPLETED", ReportStatus: "AVAILABLE"}, Issues: issues}
}
func TestGateAndIncompletePrecedence(t *testing.T) {
	issues := []*analysis.Issue{}
	for sev := analysis.SeverityInfo; sev <= analysis.SeverityCritical; sev++ {
		issues = append(issues, &analysis.Issue{Code: "EXAMPLE", Severity: sev})
	}
	for _, g := range []struct {
		name      string
		threshold analysis.Severity
		want      int
	}{
		{"INFO", 0, 5}, {"NOTICE", 1, 4}, {"WARNING", 2, 3}, {"ERROR", 3, 2}, {"CRITICAL", 4, 1}, {"none", 0, 0},
	} {
		c := options{mode: "analyze", dialect: "mysql", lang: "en", timeout: time.Second, gate: g.name, threshold: g.threshold}
		a := scripted{step: func(_ context.Context, q string) (*analysis.AnalyzeResult, error) {
			if q == "bad;" {
				return nil, &analysis.AnalysisError{Code: analysis.ErrParseError, Stage: analysis.StageParse}
			}
			return completed(issues...), nil
		}}
		b, code := audit(context.Background(), c, strings.NewReader("good;"), a)
		expected := 0
		if g.want > 0 {
			expected = 1
		}
		require.Equal(t, expected, code)
		require.Equal(t, g.want, b.Summary.Blocking)
		b, code = audit(context.Background(), c, strings.NewReader("good;bad;good;"), a)
		require.Equal(t, 2, code)
		require.Equal(t, summary{"INCOMPLETE", "INDETERMINATE", 3, 2, 0, 1, 10, 2 * g.want}, b.Summary)
		require.Equal(t, "PARSE_ERROR", b.Statements[1].Errors[0].Code)
	}
}
func TestTimeoutRetainsEvidenceAndContinues(t *testing.T) {
	c := options{mode: "analyze", dialect: "postgresql", gate: "ERROR", threshold: 3, timeout: 25 * time.Millisecond, lang: "zh"}
	a := scripted{step: func(ctx context.Context, q string) (*analysis.AnalyzeResult, error) {
		_, ok := ctx.Deadline()
		require.True(t, ok)
		if q == "SELECT 2;" {
			require.NoError(t, ctx.Err())
			return completed(), nil
		}
		<-ctx.Done()
		r := completed(&analysis.Issue{Code: "F1", Severity: analysis.SeverityError})
		r.Execution.Status = "PARTIAL"
		r.Execution.Stages = []analysis.ExecutionStage{{ID: "STATIC_RULES", Status: "COMPLETED"}, {ID: "NATIVE_EXPLAIN", Status: "FAILED", ReasonCode: "TIMEOUT"}}
		return r, errors.Join(ctx.Err(), errors.New("fake-user:secret@driver"))
	}}
	b, code := audit(context.Background(), c, strings.NewReader("SELECT 1;SELECT 2;"), a)
	require.Equal(t, 2, code)
	require.Equal(t, summary{"INCOMPLETE", "INDETERMINATE", 2, 1, 1, 0, 1, 1}, b.Summary)
	s := b.Statements[0]
	require.Equal(t, "TIMEOUT", s.Errors[0].Code)
	require.Nil(t, s.Explain)
	require.Nil(t, s.Recommendations)
	require.Len(t, s.Stages, 2)
	for _, format := range []string{"json", "html"} {
		var out bytes.Buffer
		c.format = format
		require.NoError(t, render(&out, c, b))
		require.NotContains(t, out.String(), "secret")
		require.Contains(t, out.String(), "单条语句分析超时")
	}
}
func TestCancelStopsBatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	a := scripted{step: func(ctx context.Context, _ string) (*analysis.AnalyzeResult, error) {
		calls++
		cancel()
		return completed(), ctx.Err()
	}}
	b, code := audit(ctx, options{mode: "analyze", timeout: time.Second, lang: "en"}, strings.NewReader("SELECT 1;SELECT 2;"), a)
	require.Equal(t, 1, calls)
	require.Equal(t, 2, code)
	require.Equal(t, 1, b.Summary.Partial)
	require.Equal(t, "CANCELLED", b.Errors[0].Code)
}

func TestReportsProjectSameFrozenEvidence(t *testing.T) {
	base, cand, pct := 100., 0., 100.
	r := completed(&analysis.Issue{Code: "FROZEN", Severity: analysis.SeverityWarning, Description: analysis.Message{Text: "<b>finding</b>"}})
	r.Explain = &analysis.ExplainResult{SQL: "dedicated SQL must be omitted", NativeExplain: &analysis.NativeExplainSummary{RootNodeType: "Seq Scan", Relations: []analysis.NativeRelationAccess{{Relation: "<users>", NativeMethod: "Seq Scan"}}}}
	r.Recommendations = []analysis.Recommendation{{Title: analysis.Message{Text: "Review index pair"}, Actions: []analysis.RecommendedAction{
		{ID: "a", Execution: analysis.ActionExecution{Availability: "ADVISORY_ONLY", SQL: "hidden ddl"}, Preconditions: []analysis.ActionPrecondition{{Message: analysis.Message{Text: "Review privileges"}}}},
		{ID: "b", Execution: analysis.ActionExecution{Availability: "AVAILABLE", SQL: "reviewable ddl"}},
	}, Benefit: analysis.RecommendationBenefit{Status: "QUANTIFIED", Assessments: []analysis.BenefitAssessment{
		{Basis: "INTERNAL_MODEL", Scope: analysis.BenefitScope{Kind: "WHOLE_QUERY"}, ActionIDs: []string{"a", "b"}, Metrics: []analysis.MetricComparison{
			{Status: "COMPARABLE", Baseline: &base, Candidate: &cand, ReductionPercent: &pct},
			{Status: "UNAVAILABLE", ReductionPercent: &pct},
		}},
	}}}}
	for _, lang := range []string{"en", "zh"} {
		c := options{mode: "analyze", dialect: "mysql", lang: lang, timeout: time.Second, gate: "WARNING", threshold: 2}
		b, code := audit(context.Background(), c, strings.NewReader("SELECT '<script>biz()</script>';"), scripted{step: func(context.Context, string) (*analysis.AnalyzeResult, error) { return r, nil }})
		require.Equal(t, 1, code)
		for _, format := range []string{"html", "json"} {
			c.format = format
			var out bytes.Buffer
			require.NoError(t, render(&out, c, b))
			v := out.String()
			for _, part := range []string{"FROZEN", "reviewable ddl", "Review privileges", "Seq Scan"} {
				require.Contains(t, v, part)
			}
			require.NotContains(t, v, "hidden ddl")
			require.NotContains(t, v, r.Explain.SQL)
			if format == "json" {
				require.True(t, json.Valid(out.Bytes()))
				require.NotContains(t, v, "biz()")
			} else {
				require.Contains(t, v, "&lt;script&gt;biz()&lt;/script&gt;")
				require.Contains(t, v, "100 → 0")
				require.Equal(t, 1, strings.Count(v, "100%"))
				require.Contains(t, v, tr(lang, "Action set"))
			}
		}
	}
	require.Equal(t, "hidden ddl", r.Recommendations[0].Actions[0].Execution.SQL)
}
