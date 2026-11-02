package analysis

import (
	"encoding/json"
	"testing"
)

func TestExecutionStatusWireValues(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  string
	}{
		{ExecutionStatusCompleted, `"COMPLETED"`},
		{ExecutionStatusPartial, `"PARTIAL"`},
		{ExecutionStatusFailed, `"FAILED"`},
		{ExecutionStatusSkipped, `"SKIPPED"`},
		{ExecutionStatusNotApplicable, `"NOT_APPLICABLE"`},
		{ReportStatusAvailable, `"AVAILABLE"`},
		{ReportStatusNotAvailable, `"NOT_AVAILABLE"`},
		{ReportStatusInvalid, `"INVALID"`},
	} {
		t.Run(tc.want, func(t *testing.T) {
			wire, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			if string(wire) != tc.want {
				t.Fatalf("status JSON = %s, want %s", wire, tc.want)
			}
		})
	}
}

func failureExecution() *ExecutionReport {
	e := &ExecutionReport{Status: "FAILED", ReportStatus: "NOT_AVAILABLE"}
	for _, id := range []string{"PARSE", "STATIC_RULES", "METADATA", "NATIVE_EXPLAIN", "DYNAMIC_RULES", "COST"} {
		e.Stages = append(e.Stages, ExecutionStage{ID: id, Status: "SKIPPED", ReasonCode: "DEPENDENCY_UNAVAILABLE"})
	}
	e.Stages[0].Status, e.Stages[0].ReasonCode = "FAILED", "PARSE_FAILED"
	e.Stages[0].Message = &Message{Text: "failure", Ref: MessageRef{ID: "stage", Args: map[string]any{"reason": "parse"}, Default: "failure"}}
	return e
}

func TestExecutionFailureRoundTripCloneAndRender(t *testing.T) {
	r := &AnalyzeResult{SchemaVersion: ReportSchemaVersion, Execution: failureExecution()}
	if err := r.ValidateResult(); err != nil {
		t.Fatal(err)
	}
	if err := r.ValidateReferences(); err == nil {
		t.Fatal("execution-only failure accepted as a report")
	}
	wire, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var decoded AnalyzeResult
	if err := json.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := decoded.ValidateResult(); err != nil {
		t.Fatal(err)
	}
	clone := decoded.Clone()
	clone.Execution.Stages[0].Message.Ref.Args["reason"] = "changed"
	clone.RenderMessages("zh", func(MessageRef, string) string { return "localized" })
	if decoded.Execution.Stages[0].Message.Ref.Args["reason"] != "parse" || decoded.Execution.Stages[0].Message.Text != "failure" {
		t.Fatal("clone aliased execution")
	}
	if clone.Execution.Stages[0].Message.Text != "localized" {
		t.Fatal("execution was not rendered")
	}
	r.Recommendations = []Recommendation{{}}
	if r.ValidateResult() == nil {
		t.Fatal("failure allowed executable report payload")
	}
}

func TestExecutionRejectsInconsistentStages(t *testing.T) {
	for _, mutate := range []func(*ExecutionReport){
		func(e *ExecutionReport) { e.Status = "COMPLETED" },
		func(e *ExecutionReport) { e.ReportStatus = "unknown" },
		func(e *ExecutionReport) { e.Stages[1].ID = "PARSE" },
		func(e *ExecutionReport) { e.Stages = e.Stages[:5] },
		func(e *ExecutionReport) { e.Stages[0].Status = "unknown" },
	} {
		e := failureExecution()
		mutate(e)
		if e.Validate() == nil {
			t.Fatalf("invalid execution accepted: %+v", e)
		}
	}
}

func TestExecutionOnlyRejectsLatentConclusions(t *testing.T) {
	for _, status := range []string{ReportStatusNotAvailable, ReportStatusInvalid} {
		for _, mutate := range []func(*AnalyzeResult){
			func(r *AnalyzeResult) { r.Summary.Status = AnalysisStatusComplete },
			func(r *AnalyzeResult) { r.Summary.Conclusion.Ref.ID = "healthy" },
			func(r *AnalyzeResult) { r.Summary.Conclusion.Ref.Default = "No issues found" },
			func(r *AnalyzeResult) { r.Summary.Conclusion.Ref.Args = map[string]any{"count": 0} },
			func(r *AnalyzeResult) {
				r.Summary.CandidateDispositions = []DispositionCount{{Disposition: "RECOMMENDED", Count: 1}}
			},
		} {
			r := &AnalyzeResult{Execution: failureExecution()}
			r.Execution.ReportStatus = status
			mutate(r)
			if r.ValidateResult() == nil {
				t.Errorf("failure accepted latent conclusion: %+v", r.Summary)
			}
			r.RenderMessages("zh", func(ref MessageRef, _ string) string { return ref.Default })
			if r.ValidateResult() == nil {
				t.Errorf("rendering made an invalid failure acceptable: %+v", r.Summary)
			}
		}
	}
	r := &AnalyzeResult{Execution: failureExecution()}
	if err := r.ValidateResult(); err != nil {
		t.Fatal(err)
	}
	r.RenderMessages("zh", func(ref MessageRef, _ string) string { return ref.Default })
	if err := r.ValidateResult(); err != nil {
		t.Fatal(err)
	}
	if r.Summary.Conclusion.Text != "" {
		t.Fatal("rendering invented a conclusion")
	}
}

func TestExplainEvidenceIndependentOfReport(t *testing.T) {
	r := &AnalyzeResult{Execution: failureExecution(), Explain: &ExplainResult{Engine: EngineMySQL, NativeExplain: &NativeExplainSummary{Engine: EngineMySQL}}}
	r.Explain.Rows = []NativeExplainRow{{Filtered: 50, FieldAnalysis: map[string]ExplainFieldAnalysis{
		"extra": {ToolTipRefs: []MessageRef{{ID: "tip", Default: "tip"}}, Results: []ExplainFieldResult{{Message: "old", MessageRef: &MessageRef{ID: "rule", Default: "rule"}}}},
	}}}

	if err := r.Explain.ValidateEvidence(); err != nil {
		t.Fatal(err)
	}
	if r.ValidateReferences() == nil {
		t.Fatal("invalid report accepted")
	}
	clone := r.Explain.Clone()
	clone.RenderMessages("zh", func(ref MessageRef, _ string) string { return "translated-" + ref.ID })
	field := clone.Rows[0].FieldAnalysis["extra"]
	if field.ToolTip != "translated-tip" || field.Results[0].Message != "translated-rule" {
		t.Fatal(field)
	}
	if r.Explain.Rows[0].FieldAnalysis["extra"].Results[0].Message != "old" {
		t.Fatal("sidecar clone aliased")
	}
	clone.Rows[0].Filtered = 101
	if clone.ValidateEvidence() == nil {
		t.Fatal("invalid metric accepted")
	}
}
