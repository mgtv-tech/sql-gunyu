package analysis

import (
	"encoding/json"
	"testing"
)

func TestRefactoredSeverityWireCompatibility(t *testing.T) {
	for level, label := range []string{"INFO", "NOTICE", "WARNING", "ERROR", "CRITICAL"} {
		raw, err := json.Marshal(Issue{Severity: Severity(level)})
		if err != nil {
			t.Fatal(err)
		}
		var wire map[string]any
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		if wire["severity"] != label {
			t.Errorf("severity=%v, want %s", wire["severity"], label)
		}
		wire["severity"] = label
		raw, _ = json.Marshal(wire)
		var restored Issue
		if err := json.Unmarshal(raw, &restored); err != nil {
			t.Error(err)
		}
	}
}
