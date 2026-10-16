package analysis

import (
	"fmt"
	"strings"
)

// DiagnosticThresholds defines Agent-scoped row-count boundaries used by
// evidence-based diagnostics. Each threshold is an inclusive lower bound.
// A zero value is resolved from DefaultDiagnosticPolicy during Agent creation.
type DiagnosticThresholds struct {
	LargeTableRows int64 `json:"large_table_rows"`
	LargeScanRows  int64 `json:"large_scan_rows"`
	LargeSortRows  int64 `json:"large_sort_rows"`
}

// SeverityPolicy contains final severity overrides keyed by a diagnostic's
// stable type or rule name. A type override takes precedence over a rule
// override when both are present.
type SeverityPolicy struct {
	Overrides map[string]Severity `json:"overrides,omitempty"`
}

// DiagnosticPolicy is the immutable, Agent-scoped diagnostic configuration.
// It is copied into an Agent and applies to every request handled by that Agent.
type DiagnosticPolicy struct {
	Thresholds DiagnosticThresholds `json:"thresholds"`
	Severity   SeverityPolicy       `json:"severity"`
}

// DefaultDiagnosticPolicy returns a fresh policy with the cross-database
// defaults. The returned map is never shared with another policy.
func DefaultDiagnosticPolicy() DiagnosticPolicy {
	return DiagnosticPolicy{
		Thresholds: DiagnosticThresholds{
			LargeTableRows: 10_000,
			LargeScanRows:  1_000,
			LargeSortRows:  10_000,
		},
		Severity: SeverityPolicy{Overrides: make(map[string]Severity)},
	}
}

// Validate checks explicitly configured values. Zero thresholds are allowed as
// unspecified values and are filled by Resolve. Negative thresholds, empty
// override keys, and severities outside the public 0..4 range are rejected.
func (policy DiagnosticPolicy) Validate() error {
	if policy.Thresholds.LargeTableRows < 0 {
		return fmt.Errorf("large table rows must not be negative")
	}
	if policy.Thresholds.LargeScanRows < 0 {
		return fmt.Errorf("large scan rows must not be negative")
	}
	if policy.Thresholds.LargeSortRows < 0 {
		return fmt.Errorf("large sort rows must not be negative")
	}
	for key, severity := range policy.Severity.Overrides {
		if strings.TrimSpace(key) == "" {
			return fmt.Errorf("severity override key must not be empty")
		}
		if severity < SeverityInfo || severity > SeverityCritical {
			return fmt.Errorf("severity override %q is outside [0,4]", key)
		}
	}
	return nil
}

// Resolve validates the policy, fills zero thresholds from the defaults, and
// returns a defensive deep copy suitable for freezing inside an Agent.
func (policy DiagnosticPolicy) Resolve() (DiagnosticPolicy, error) {
	if err := policy.Validate(); err != nil {
		return DiagnosticPolicy{}, err
	}
	resolved := policy.Clone()
	defaults := DefaultDiagnosticPolicy()
	if resolved.Thresholds.LargeTableRows == 0 {
		resolved.Thresholds.LargeTableRows = defaults.Thresholds.LargeTableRows
	}
	if resolved.Thresholds.LargeScanRows == 0 {
		resolved.Thresholds.LargeScanRows = defaults.Thresholds.LargeScanRows
	}
	if resolved.Thresholds.LargeSortRows == 0 {
		resolved.Thresholds.LargeSortRows = defaults.Thresholds.LargeSortRows
	}
	return resolved, nil
}

// Clone returns a defensive deep copy of the policy.
func (policy DiagnosticPolicy) Clone() DiagnosticPolicy {
	clone := policy
	if policy.Severity.Overrides == nil {
		clone.Severity.Overrides = nil
		return clone
	}
	clone.Severity.Overrides = make(map[string]Severity, len(policy.Severity.Overrides))
	for key, severity := range policy.Severity.Overrides {
		clone.Severity.Overrides[key] = severity
	}
	return clone
}
