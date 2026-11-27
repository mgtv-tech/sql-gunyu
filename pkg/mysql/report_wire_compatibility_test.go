package mysql

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
)

func TestAgentPublicReportWireCompatibility(t *testing.T) {
	catalog, err := buildLocaleCatalog(nil)
	if err != nil {
		t.Fatal(err)
	}
	agent := &Agent{opts: &agentOptions{language: "en"}, optimizer: optimizer.NewOptimizer(), catalog: catalog}
	for _, lang := range []string{"en", "zh"} {
		t.Run(lang, func(t *testing.T) {
			report, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM fixture.items", WithRequestDatabase("fixture"), analysis.WithLanguage(lang))
			if err != nil {
				t.Fatal(err)
			}
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			if len(report.Issues) == 0 {
				t.Fatal("expected a static finding")
			}
			raw, err := json.Marshal(report)
			if err != nil {
				t.Fatal(err)
			}
			var wire struct{ Issues []struct{ Severity string } }
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			if wire.Issues[0].Severity != report.Issues[0].Severity.String() {
				t.Fatal("report severity did not use the shared string contract")
			}
			var restored analysis.AnalyzeResult
			if err := json.Unmarshal(raw, &restored); err != nil {
				t.Fatal(err)
			}
			if err := restored.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestNativeExplainFieldUsesSharedSeverityWire(t *testing.T) {
	row := publicExplainRow(optimizer.ExplainRow{TableName: "item_alias", AccessType: optimizer.ExplainString{RawValue: "ALL", Results: []*optimizer.ExplainRuleResult{{Level: 3, Msg: "Full scan"}}}})
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	var restored analysis.NativeExplainRow
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.RelationLabel != "item_alias" || restored.BindingStatus != "UNRESOLVED" || restored.FieldAnalysis["native_method"].Results[0].Severity != analysis.SeverityError {
		t.Fatal("native evidence was lost or fabricated")
	}
	var wire struct {
		FieldAnalysis map[string]struct{ Results []struct{ Severity string } } `json:"field_analysis"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.FieldAnalysis["native_method"].Results[0].Severity != "ERROR" {
		t.Fatal("native severity differs from the refactored contract")
	}
}
