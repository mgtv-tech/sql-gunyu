//go:build soak

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReportRejectsIncompleteRun(t *testing.T) {
	out := t.TempDir()
	if e := os.WriteFile(filepath.Join(out, "telemetry.jsonl"), []byte("{\"kind\":\"config\",\"duration_seconds\":9000}\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := generateReport(out); e == nil || !strings.Contains(e.Error(), "not finished") {
		t.Fatalf("incomplete run must not produce a final report: %v", e)
	}
	if _, e := os.Stat(filepath.Join(out, "summary.json")); !os.IsNotExist(e) {
		t.Fatalf("summary unexpectedly exists: %v", e)
	}
}
