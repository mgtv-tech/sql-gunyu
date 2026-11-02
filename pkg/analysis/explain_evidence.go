package analysis

import (
	"fmt"
	"math"
)

// ValidateEvidence validates this sidecar independently of any analysis report.
// It rejects execution-only failures, while allowing empty native row sets when
// the engine explicitly returned a native summary (for example SELECT 1).
func (r *ExplainResult) ValidateEvidence() error {
	if r == nil {
		return fmt.Errorf("nil explain evidence")
	}
	if err := r.Execution.Validate(); err != nil {
		return err
	}
	if r.Engine != EngineMySQL && r.Engine != EnginePostgreSQL {
		return fmt.Errorf("invalid explain engine")
	}
	if r.NativeExplain == nil && len(r.Rows) == 0 {
		return fmt.Errorf("native explain evidence unavailable")
	}
	if r.NativeExplain != nil && r.NativeExplain.Engine != r.Engine {
		return fmt.Errorf("native explain engine mismatch")
	}
	for _, row := range r.Rows {
		if row.RowsExamined < 0 || math.IsNaN(row.Filtered) || math.IsInf(row.Filtered, 0) || row.Filtered < 0 || row.Filtered > 100 {
			return fmt.Errorf("invalid native row metric")
		}
	}
	return nil
}

// Clone returns an isolated snapshot including row annotations and message args.
func (r *ExplainResult) Clone() *ExplainResult {
	if r == nil {
		return nil
	}
	return (&AnalyzeResult{Explain: r}).Clone().Explain
}

// RenderMessages localizes recorded references without running a query.
func (r *ExplainResult) RenderMessages(language string, render func(MessageRef, string) string) {
	if r != nil {
		(&AnalyzeResult{Explain: r}).RenderMessages(language, render)
	}
}
