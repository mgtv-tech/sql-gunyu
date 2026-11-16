package postgresql

import (
	"context"
	"errors"

	"git.imgo.tv/ft/sql-gunyu/internal/analysisreport"
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
)

type executionStages []analysis.ExecutionStage

func newExecutionStages() executionStages {
	var stages executionStages
	for _, id := range []string{"PARSE", "STATIC_RULES", "METADATA", "NATIVE_EXPLAIN", "DYNAMIC_RULES", "COST"} {
		stages = append(stages, analysis.ExecutionStage{ID: id, Status: analysis.ExecutionStatusSkipped, ReasonCode: "DEPENDENCY_UNAVAILABLE"})
	}
	return stages
}

func (stages executionStages) set(index int, status, reason string) {
	stages[index].Status, stages[index].ReasonCode = status, reason
}

func (stages executionStages) failed(index int, err error, reason string) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		reason = "CANCELLED"
	}
	stages.set(index, analysis.ExecutionStatusFailed, reason)
}

func (agent *AnalysisAgent) finishExecution(facts *analysis.Result, sql, mode string, request analysis.RequestOptions, stages executionStages) *analysis.AnalyzeResult {
	language := agent.requestLanguage(request)
	execution := &analysis.ExecutionReport{Status: analysis.ExecutionStatusCompleted, ReportStatus: analysis.ReportStatusAvailable, Stages: stages}
	for i := range stages {
		stage := &stages[i]
		if stage.Status == analysis.ExecutionStatusFailed || stage.Status == analysis.ExecutionStatusPartial || stage.Status == analysis.ExecutionStatusSkipped && stage.ReasonCode != "NOT_REQUESTED" {
			execution.Status = analysis.ExecutionStatusPartial
		}
		if stage.Status != analysis.ExecutionStatusCompleted {
			ref := analysis.MessageRef{ID: "PGAnalysisStageIncomplete", Default: "Analysis stage {{.Stage}}: {{.Reason}}.", Args: map[string]any{"Stage": stage.ID, "Reason": stage.ReasonCode}}
			stage.Message = &analysis.Message{Ref: ref, Text: analysisreport.Render(agent.catalog, language, ref)}
		}
	}
	if facts == nil {
		execution.Status, execution.ReportStatus = analysis.ExecutionStatusFailed, analysis.ReportStatusNotAvailable
		return &analysis.AnalyzeResult{SchemaVersion: analysis.ReportSchemaVersion, Context: analysis.AnalysisContext{SQL: sql, Engine: analysis.EnginePostgreSQL, Language: language, Mode: mode}, Execution: execution}
	}
	facts.EngineVersion, facts.Profile, facts.Capabilities = agent.ServerVersion().Raw, agent.VersionProfile(), agent.Capabilities()
	if execution.Status != analysis.ExecutionStatusCompleted {
		facts.Status = analysis.AnalysisStatusPartial
	}
	report := agent.buildReport(facts, mode, request)
	report.Execution = execution
	report.Assessment.Coverage.Stages = nil
	for _, stage := range stages {
		report.Assessment.Coverage.Stages = append(report.Assessment.Coverage.Stages, analysis.CheckRecord{ID: analysis.SemanticID("check", stage.ID), Stage: stage.ID, Status: stage.Status, ReasonCode: stage.ReasonCode})
	}
	if facts.NativeExplain != nil {
		report.Explain = &analysis.ExplainResult{SQL: sql, Engine: analysis.EnginePostgreSQL, EngineVersion: facts.EngineVersion, Profile: facts.Profile, Capabilities: facts.Capabilities, NativeExplain: facts.NativeExplain, Status: analysis.AnalysisStatusComplete}
		if len(facts.NativeExplain.Limitations) > 0 {
			report.Explain.Status = analysis.AnalysisStatusPartial
			report.Explain.Unsupported = facts.NativeExplain.Limitations
		}
		report.Explain.Canonicalize()
	}
	return report
}
