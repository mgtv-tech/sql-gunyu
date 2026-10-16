package analysis

import "testing"

func TestDefaultDiagnosticPolicy(t *testing.T) {
	policy := DefaultDiagnosticPolicy()
	if policy.Thresholds.LargeTableRows != 10_000 ||
		policy.Thresholds.LargeScanRows != 1_000 ||
		policy.Thresholds.LargeSortRows != 10_000 {
		t.Fatalf("unexpected defaults: %+v", policy.Thresholds)
	}
	if policy.Severity.Overrides == nil {
		t.Fatal("default overrides map is nil")
	}
	other := DefaultDiagnosticPolicy()
	policy.Severity.Overrides["RULE"] = SeverityCritical
	if _, ok := other.Severity.Overrides["RULE"]; ok {
		t.Fatal("DefaultDiagnosticPolicy shared the overrides map")
	}
}

func TestDiagnosticPolicyResolveDefaultsAndClone(t *testing.T) {
	input := DiagnosticPolicy{
		Thresholds: DiagnosticThresholds{LargeTableRows: 25_000},
		Severity:   SeverityPolicy{Overrides: map[string]Severity{"FULL_TABLE_SCAN": SeverityCritical}},
	}
	resolved, err := input.Resolve()
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if resolved.Thresholds.LargeTableRows != 25_000 || resolved.Thresholds.LargeScanRows != 1_000 || resolved.Thresholds.LargeSortRows != 10_000 {
		t.Fatalf("resolved thresholds = %+v", resolved.Thresholds)
	}
	input.Severity.Overrides["FULL_TABLE_SCAN"] = SeverityInfo
	if got := resolved.Severity.Overrides["FULL_TABLE_SCAN"]; got != SeverityCritical {
		t.Fatalf("resolved policy retained caller map: got %s", got)
	}
	clone := resolved.Clone()
	clone.Severity.Overrides["FULL_TABLE_SCAN"] = SeverityNotice
	if got := resolved.Severity.Overrides["FULL_TABLE_SCAN"]; got != SeverityCritical {
		t.Fatalf("Clone() shared override map: got %s", got)
	}
}

func TestDiagnosticPolicyValidate(t *testing.T) {
	if err := (DiagnosticPolicy{}).Validate(); err != nil {
		t.Fatalf("zero policy should be resolvable: %v", err)
	}
	tests := []DiagnosticPolicy{
		{Thresholds: DiagnosticThresholds{LargeTableRows: -1}},
		{Thresholds: DiagnosticThresholds{LargeScanRows: -1}},
		{Thresholds: DiagnosticThresholds{LargeSortRows: -1}},
		{Severity: SeverityPolicy{Overrides: map[string]Severity{"": SeverityWarning}}},
		{Severity: SeverityPolicy{Overrides: map[string]Severity{"RULE": Severity(5)}}},
	}
	for _, policy := range tests {
		if err := policy.Validate(); err == nil {
			t.Fatalf("Validate(%+v) succeeded, want error", policy)
		}
	}
}
