package analysis

import (
	"encoding/json"
	"strconv"
	"testing"
)

func TestSeverityPublicContract(t *testing.T) {
	tests := []struct {
		severity Severity
		value    int
		label    string
	}{
		{SeverityInfo, 0, "INFO"},
		{SeverityNotice, 1, "NOTICE"},
		{SeverityWarning, 2, "WARNING"},
		{SeverityError, 3, "ERROR"},
		{SeverityCritical, 4, "CRITICAL"},
	}
	for _, tc := range tests {
		t.Run(tc.label, func(t *testing.T) {
			if int(tc.severity) != tc.value {
				t.Fatalf("numeric value=%d, want %d", tc.severity, tc.value)
			}
			if got := tc.severity.String(); got != tc.label {
				t.Fatalf("String()=%q, want %q", got, tc.label)
			}
			payload, err := json.Marshal(tc.severity)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if got, want := string(payload), strconv.Quote(tc.label); got != want {
				t.Fatalf("JSON=%s, want %s", got, want)
			}

			var decoded Severity
			if err := json.Unmarshal(payload, &decoded); err != nil {
				t.Fatalf("unmarshal %s: %v", payload, err)
			}
			if decoded != tc.severity {
				t.Fatalf("unmarshal %s=%v, want %v", payload, decoded, tc.severity)
			}
			if !tc.severity.Valid() {
				t.Fatalf("Valid()=false for %v", tc.severity)
			}
		})
	}
}

func TestSeverityRejectsUnknownValues(t *testing.T) {
	for _, input := range []string{`-1`, `5`, `1.5`, `2.0`, `0`, `1`, `2`, `3`, `4`, `"UNKNOWN"`, `"warning"`, `true`, `null`, `{}`} {
		var severity Severity
		if err := json.Unmarshal([]byte(input), &severity); err == nil {
			t.Fatalf("unmarshal %s unexpectedly succeeded as %v", input, severity)
		}
	}
	if Severity(-1).Valid() || Severity(5).Valid() {
		t.Fatal("out-of-range severity reported valid")
	}
	if _, err := json.Marshal(Severity(99)); err == nil {
		t.Fatal("marshal invalid severity unexpectedly succeeded")
	}
	if got := Severity(99).String(); got != "UNKNOWN" {
		t.Fatalf("unknown String()=%q", got)
	}
}
