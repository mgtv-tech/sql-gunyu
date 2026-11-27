package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

func TestAnalyzeFallsBackToASTOnlyForAlterTable(t *testing.T) {
	sql := "ALTER TABLE orders ADD INDEX idx_user_id (user_id)"
	result, err := NewOptimizer().Analyze(&db.DBContext{Language: "zh"}, sql)
	if err != nil {
		t.Fatalf("Analyze() error = %v", err)
	}
	if result == nil {
		t.Fatal("Analyze() result is nil")
	}
	if result.SQL != sql {
		t.Fatalf("Analyze() SQL = %q, want %q", result.SQL, sql)
	}
	if result.NativeExplain != nil {
		t.Fatalf("Analyze() NativeExplain = %#v, want nil for AST-only fallback", result.NativeExplain)
	}
	if result.WhatIf == nil || result.WhatIf.Status != StatusNotEvaluableUnsupported || result.WhatIf.CandidateOutcome == nil {
		t.Fatalf("Analyze() WhatIf = %#v, want explicit unsupported outcome", result.WhatIf)
	}
	if result.WhatIf.CandidateOutcome.Decision != CandidateDecisionNotEvaluable ||
		result.WhatIf.CandidateOutcome.PrimaryDisposition != CandidateDispositionUnsupported {
		t.Fatalf("Analyze() candidate outcome = %#v, want unsupported decision", result.WhatIf.CandidateOutcome)
	}
	if len(result.TablesAnalyzed) != 0 {
		t.Fatalf("Analyze() TablesAnalyzed = %v, want empty for unsupported EXPLAIN statement", result.TablesAnalyzed)
	}
}
