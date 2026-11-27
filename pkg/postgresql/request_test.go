package postgresql

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestRequestSelectionValidationAndFreeze(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.connected = panicConnectedServices{}
	for _, rules := range [][]string{{""}, {"PG.UNKNOWN"}, {"PG.SELECT_STAR", "PG.SELECT_STAR"}} {
		t.Run("invalid_selection", func(t *testing.T) {
			option := func(request *analysis.RequestOptions) { request.RuleNames = rules }
			if result, err := agent.Analyze(context.Background(), "SELECT * FROM users", option); err == nil || result != nil {
				t.Fatal("invalid selection reached connected pipeline")
			}
			if result, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM users", option); err == nil || result != nil {
				t.Fatal("invalid selection accepted offline")
			}
		})
	}
	sentinel := errors.New("selection sentinel")
	if _, err := agent.AnalyzeStatic(context.Background(), "SELECT 1", func(request *analysis.RequestOptions) { request.RuleSelectionError = sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("lost selection cause: %v", err)
	}
	calls := 0
	result, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM users", func(request *analysis.RequestOptions) {
		calls++
		request.Language = "zh-CN"
		request.RuleNames = []string{"PG.SELECT_STAR"}
	})
	if err != nil || calls != 1 || result.Context.Language != "zh-CN" || len(result.Issues) != 1 || result.Issues[0].Rule != "PG.SELECT_STAR" {
		t.Fatalf("request was not frozen once: calls=%d result=%+v err=%v", calls, result, err)
	}
}

func TestRequestSelectionsRemainIndependent(t *testing.T) {
	config := DefaultAgentConfig()
	config.RulePolicy.DisabledRules["PG.DML_WITHOUT_WHERE"] = true
	agent, err := NewAnalysisAgent(context.Background(), "", WithAgentConfig(config))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	var wait sync.WaitGroup
	for i := 0; i < 12; i++ {
		wait.Add(1)
		go func(i int) {
			defer wait.Done()
			rules := []string{"PG.SELECT_STAR"}
			want := 1
			if i%2 == 0 {
				rules = []string{}
				want = 0
			}
			for j := 0; j < 8; j++ {
				report, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM users", func(request *analysis.RequestOptions) { request.RuleNames = rules })
				if err != nil || report == nil || len(report.Issues) != want {
					t.Errorf("request selection leaked: expected=%d err=%v", want, err)
					return
				}
			}
		}(i)
	}
	wait.Wait()
	report, err := agent.AnalyzeStatic(context.Background(), "DELETE FROM users", func(request *analysis.RequestOptions) { request.RuleNames = []string{"PG.DML_WITHOUT_WHERE"} })
	if err != nil || len(report.Issues) != 0 {
		t.Fatal("request selection bypassed disabled rule policy")
	}
	report, err = agent.AnalyzeStatic(context.Background(), "SELECT * FROM users")
	if err != nil || len(report.Issues) == 0 {
		t.Fatal("request selection mutated agent defaults")
	}
}

func TestDDLRequestFrozenOnce(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.connected = panicConnectedServices{}
	for _, tc := range []struct {
		name, sql string
		run       func(context.Context, string, ...analysis.RequestOption) (*analysis.AnalyzeResult, error)
	}{
		{"ddl", `DROP TABLE fixture.items`, agent.AnalyzeDDL},
		{"ddl_batch", `BEGIN; DROP TABLE fixture.items;`, agent.AnalyzeDDLBatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			r, err := tc.run(context.Background(), tc.sql, func(o *analysis.RequestOptions) { calls++; o.Language = "zh-CN"; o.DiagnosticDetails = true })
			if err != nil {
				t.Fatal(err)
			}
			if calls != 1 || r.Context.Language != "zh-CN" || r.Diagnostics == nil {
				t.Fatalf("request evaluated %d times, context=%+v", calls, r.Context)
			}
		})
	}
}

func TestRequestReporting(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		details, trace       bool
		requested, effective string
	}{{"summary", false, false, "SUMMARY", "SUMMARY"}, {"details", true, false, "DETAILS", "DETAILS"}, {"trace", false, true, "SUMMARY", "DETAILS"}} {
		t.Run(tc.name, func(t *testing.T) {
			agent, err := NewAnalysisAgent(context.Background(), "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(agent.Close)
			report, err := agent.AnalyzeStatic(context.Background(), `SELECT * FROM users WHERE id=1`, analysis.WithDiagnosticDetails(tc.details), analysis.WithOptimizationTrace(tc.trace), analysis.WithExecutableRewrites(true))
			if err != nil {
				t.Fatal(err)
			}
			if string(report.Context.Recording.RequestedLevel) != tc.requested || string(report.Context.Recording.EffectiveLevel) != tc.effective {
				t.Fatalf("recording=%+v", report.Context.Recording)
			}
			assertSharedMigrationNoExecutable(t, report)
		})
	}
}
