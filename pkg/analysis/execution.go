package analysis

import "fmt"

const (
	// ExecutionStatusCompleted means the execution or stage completed.
	ExecutionStatusCompleted = "COMPLETED"
	// ExecutionStatusPartial means the execution or stage is incomplete.
	ExecutionStatusPartial = "PARTIAL"
	// ExecutionStatusFailed means the execution or stage failed.
	ExecutionStatusFailed = "FAILED"
	// ExecutionStatusSkipped means a stage was not run; it is not an overall status.
	ExecutionStatusSkipped = "SKIPPED"
	// ExecutionStatusNotApplicable means a stage does not apply; it is not an overall status.
	ExecutionStatusNotApplicable = "NOT_APPLICABLE"
)

const (
	// ReportStatusAvailable means a usable report exists, not that SQL execution is authorized.
	ReportStatusAvailable = "AVAILABLE"
	// ReportStatusNotAvailable means no usable report was produced.
	ReportStatusNotAvailable = "NOT_AVAILABLE"
	// ReportStatusInvalid means the produced report failed validation.
	ReportStatusInvalid = "INVALID"
)

// ExecutionStage records work performed, independently of diagnostic severity.
type ExecutionStage struct {
	ID         string   `json:"id"`
	Status     string   `json:"status"`
	ReasonCode string   `json:"reason_code,omitempty"`
	Message    *Message `json:"message,omitempty"`
}

// ExecutionReport is authoritative for stage execution. Absence on a historical
// report means unknown execution, not success. AVAILABLE does not authorize SQL.
type ExecutionReport struct {
	Status       string           `json:"status"`
	ReportStatus string           `json:"report_status"`
	Stages       []ExecutionStage `json:"stages"`
}

// Validate checks the six-stage execution contract, not report references.
func (e *ExecutionReport) Validate() error {
	if e == nil {
		return nil
	}
	switch e.Status {
	case ExecutionStatusCompleted, ExecutionStatusPartial, ExecutionStatusFailed:
	default:
		return fmt.Errorf("invalid execution status %q", e.Status)
	}
	switch e.ReportStatus {
	case ReportStatusAvailable, ReportStatusNotAvailable, ReportStatusInvalid:
	default:
		return fmt.Errorf("invalid report status %q", e.ReportStatus)
	}
	ids := []string{"PARSE", "STATIC_RULES", "METADATA", "NATIVE_EXPLAIN", "DYNAMIC_RULES", "COST"}
	if len(e.Stages) != len(ids) {
		return fmt.Errorf("execution must contain six stages")
	}
	for i, stage := range e.Stages {
		if stage.ID != ids[i] {
			return fmt.Errorf("invalid execution stage %q", stage.ID)
		}
		switch stage.Status {
		case ExecutionStatusCompleted, ExecutionStatusNotApplicable:
		case ExecutionStatusSkipped:
			if e.Status == ExecutionStatusCompleted && stage.ReasonCode != "NOT_REQUESTED" {
				return fmt.Errorf("skipped dependency in completed execution")
			}
			if stage.ReasonCode == "" {
				return fmt.Errorf("skipped stage requires reason")
			}
		case ExecutionStatusPartial, ExecutionStatusFailed:
			if e.Status == ExecutionStatusCompleted {
				return fmt.Errorf("incomplete stage in completed execution")
			}
			if stage.ReasonCode == "" {
				return fmt.Errorf("incomplete stage requires reason")
			}
		default:
			return fmt.Errorf("invalid stage status %q", stage.Status)
		}
	}
	if e.Status == ExecutionStatusCompleted && e.ReportStatus == ReportStatusInvalid {
		return fmt.Errorf("invalid report in completed execution")
	}
	return nil
}

// ValidateResult distinguishes execution-only failures from usable reports.
// Explain is independent and may be omitted by a consumer's documented projection.
func (r *AnalyzeResult) ValidateResult() error {
	if r == nil {
		return fmt.Errorf("nil analysis result")
	}
	if err := r.Execution.Validate(); err != nil {
		return err
	}
	if r.Execution != nil && r.Execution.ReportStatus != ReportStatusAvailable {
		conclusion := r.Summary.Conclusion
		if r.Summary.Status != "" || len(r.Summary.CandidateDispositions) != 0 ||
			conclusion.Ref.ID != "" || conclusion.Ref.Default != "" || len(conclusion.Ref.Args) != 0 {
			return fmt.Errorf("unavailable report contains report conclusions")
		}
		if r.Execution.Status != ExecutionStatusFailed || len(r.Recommendations) != 0 || len(r.Issues) != 0 || len(r.Tables) != 0 || len(r.Assessment.Candidates) != 0 || len(r.Assessment.Evaluations) != 0 || r.Diagnostics != nil || r.Summary.IssueCount != 0 || r.Summary.RecommendationCount != 0 || r.Summary.Conclusion.Text != "" {
			return fmt.Errorf("unavailable report contains report conclusions")
		}
		return nil
	}
	return r.ValidateReferences()
}
