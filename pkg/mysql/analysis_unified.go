package mysql

import (
	"context"
	"errors"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

var errInvalidAnalysisReport = errors.New("analysis report reference contract failed")

func (a *Agent) analyzeUnified(ctx context.Context, sql string, staticOnly bool, opts ...RequestOption) (*analysis.AnalyzeResult, error) {
	// Freeze request options once; option functions may have caller-owned state.
	req, err := a.prepareRequest(opts...)
	if err != nil {
		return nil, err
	}
	bundle, err := a.runPreparedAnalysis(ctx, sql, staticOnly, req)
	if bundle == nil {
		return nil, err
	}
	result := bundle.Report
	reportStatus := analysis.ReportStatusAvailable
	if result == nil {
		reportStatus = analysis.ReportStatusNotAvailable
		if errors.Is(err, errInvalidAnalysisReport) {
			reportStatus = analysis.ReportStatusInvalid
		}
		result = &analysis.AnalyzeResult{SchemaVersion: analysis.ReportSchemaVersion, Context: analysis.AnalysisContext{SQL: sql, Engine: analysis.EngineMySQL, Language: req.language}}
	}
	result.Explain = bundle.Explain
	result.Execution = executionReport(bundle.Stages, reportStatus)
	if err != nil && result.Execution.Status == analysis.ExecutionStatusCompleted {
		result.Execution.Status = analysis.ExecutionStatusPartial
	}
	if reportStatus == analysis.ReportStatusAvailable && result.Execution.Status != analysis.ExecutionStatusCompleted {
		result.Summary.Status = analysis.AnalysisStatusPartial
	}
	return result, err
}

func executionReport(stages []analysis.ExecutionStage, reportStatus string) *analysis.ExecutionReport {
	result := &analysis.ExecutionReport{Status: analysis.ExecutionStatusCompleted, ReportStatus: reportStatus, Stages: stages}
	for _, stage := range stages {
		if stage.Status == analysis.ExecutionStatusFailed || stage.Status == analysis.ExecutionStatusPartial || (stage.Status == analysis.ExecutionStatusSkipped && stage.ReasonCode != "NOT_REQUESTED") {
			result.Status = analysis.ExecutionStatusPartial
		}
	}
	if reportStatus != analysis.ReportStatusAvailable {
		result.Status = analysis.ExecutionStatusFailed
	}
	return result
}
