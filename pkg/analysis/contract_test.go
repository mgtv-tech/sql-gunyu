package analysis

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"
)

type stubAgent struct{}

var _ Agent = (*stubAgent)(nil)

func (*stubAgent) Engine() Engine                          { return EnginePostgreSQL }
func (*stubAgent) ServerVersion() ServerVersion            { return ServerVersion{} }
func (*stubAgent) VersionProfile() VersionProfile          { return VersionProfile{} }
func (*stubAgent) Capabilities() []CapabilityStatus        { return nil }
func (*stubAgent) Close()                                  {}
func (*stubAgent) InvalidateTableInfoCache(string, string) {}
func (*stubAgent) InvalidateTableCacheAll(string, string)  {}

func (*stubAgent) Explain(context.Context, string, ...RequestOption) (*ExplainResult, error) {
	return nil, nil
}

func (*stubAgent) Analyze(context.Context, string, ...RequestOption) (*AnalyzeResult, error) {
	return nil, nil
}

func (*stubAgent) AnalyzeStatic(context.Context, string, ...RequestOption) (*AnalyzeResult, error) {
	return nil, nil
}

func TestAnalyzeResultJSONContract(t *testing.T) {
	result := AnalyzeResult{
		SQL:           `SELECT "Name" FROM public.accounts`,
		Engine:        EnginePostgreSQL,
		EngineVersion: "17.2",
		Profile: VersionProfile{
			ID:                "postgresql/17/v1",
			Major:             17,
			Reference:         true,
			CostModelRevision: "pg-cost-v1",
		},
		Capabilities: []CapabilityStatus{
			{ID: CapabilityJSONExplain, Status: CapabilitySupported},
			{ID: CapabilityParameterizedSQL, Status: CapabilityUnavailable, Reason: "parameter references are not supported"},
		},
		Status: AnalysisStatusPartial,
		Issues: []*Issue{
			{
				Rule:        "PG.SELECT_STAR",
				Source:      IssueSourceAST,
				Category:    "READABILITY",
				Type:        "SELECT_STAR",
				Severity:    SeverityWarning,
				Clause:      "SELECT",
				Table:       "accounts",
				Location:    &Location{StartOffset: 7, EndOffset: 8, Line: 1, Column: 8},
				Description: "Avoid selecting every column when only a subset is needed.",
				Suggestions: []*Suggestion{{
					Type:     SuggestionRewrite,
					Priority: 7,
					Summary:  "List the required columns explicitly.",
					Reason:   "A narrower projection makes the query contract explicit.",
					Target:   &RelationRef{Schema: "public", Relation: "accounts"},
				}},
			},
		},
		NativeExplain: &NativeExplainSummary{
			Engine:        EnginePostgreSQL,
			EngineVersion: "17.2",
			TotalCost:     18.4,
			RootNodeType:  "Seq Scan",
			EstimatedRows: 42,
			Relations: []NativeRelationAccess{{
				Schema:        "public",
				Relation:      "accounts",
				Alias:         "a",
				NativeMethod:  "Seq Scan",
				EstimatedRows: 42,
			}},
		},
		TablesAnalyzed: []RelationRef{{Schema: "public", Relation: "accounts"}},
		Warnings: []Diagnostic{{
			Code:    DiagnosticCostEstimateOnly,
			Stage:   StageCost,
			Feature: "internal_cost",
			Message: "Internal cost is an estimate, not execution time.",
		}},
	}

	result.Canonicalize()
	got, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	got = append(got, '\n')
	want, err := os.ReadFile("testdata/analyze_result.json")
	if err != nil {
		t.Fatalf("read contract fixture: %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("AnalyzeResult JSON contract changed\nwant:\n%s\ngot:\n%s", want, got)
	}

	if string(got) == "" || json.Valid(got) == false {
		t.Fatal("contract output must be valid, non-empty JSON")
	}
	for _, forbidden := range []string{`"column":""`, `"action":null`, `"what_if":null`, `"unsupported":null`} {
		if contains := jsonContainsLiteral(got, forbidden); contains {
			t.Fatalf("omitempty contract emitted %s", forbidden)
		}
	}
}

func TestCanonicalizeProducesStableOrdering(t *testing.T) {
	left := unorderedContractResult(false)
	right := unorderedContractResult(true)
	left.Canonicalize()
	right.Canonicalize()

	leftJSON, err := json.Marshal(left)
	if err != nil {
		t.Fatal(err)
	}
	rightJSON, err := json.Marshal(right)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(leftJSON, rightJSON) {
		t.Fatalf("canonical JSON differs:\n%s\n%s", leftJSON, rightJSON)
	}
	if got := left.TablesAnalyzed; !reflect.DeepEqual(got, []RelationRef{{Schema: "audit", Relation: "events"}, {Schema: "public", Relation: "accounts"}}) {
		t.Fatalf("tables not sorted/deduplicated: %#v", got)
	}
	if got := left.Capabilities; got[0].ID != CapabilityJSONExplain || got[1].ID != CapabilityParameterizedSQL {
		t.Fatalf("capabilities not sorted: %#v", got)
	}
}

func TestCanonicalizeKeepsIssuesFromDistinctClauses(t *testing.T) {
	result := &AnalyzeResult{Issues: []*Issue{
		{Rule: "PG.TEST", Type: "TEST", Clause: "PLAN:0", Description: "root"},
		{Rule: "PG.TEST", Type: "TEST", Clause: "PLAN:0/0", Description: "child"},
		{Rule: "PG.TEST", Type: "TEST", Clause: "PLAN:0", Description: "duplicate root"},
	}}
	result.Canonicalize()
	if len(result.Issues) != 2 || result.Issues[0].Clause != "PLAN:0" || result.Issues[1].Clause != "PLAN:0/0" {
		t.Fatalf("issues=%#v", result.Issues)
	}
}

func TestMessageRefJSONOmitemptyAndRoundTrip(t *testing.T) {
	bare := AnalyzeResult{SQL: "SELECT 1", Engine: EnginePostgreSQL, Status: AnalysisStatusComplete}
	bare.Issues = []*Issue{{
		Rule: "PG.TEST", Source: IssueSourceAST, Category: "READABILITY", Type: "TEST",
		Severity: SeverityWarning, Description: "plain description",
		Suggestions: []*Suggestion{{
			Type: SuggestionRewrite, Summary: "plain summary",
			Action: &Action{Type: ActionOperational},
		}},
	}}
	payload, err := json.Marshal(bare)
	if err != nil {
		t.Fatalf("marshal bare result: %v", err)
	}
	for _, forbidden := range []string{`"description_ref"`, `"summary_ref"`, `"reason_ref"`, `"explanation_ref"`, `"language"`, `"priority"`, `"args":null`} {
		if jsonContainsLiteral(payload, forbidden) {
			t.Fatalf("omitempty contract emitted %s in %s", forbidden, payload)
		}
	}

	withRefs := AnalyzeResult{SQL: "SELECT 1", Engine: EnginePostgreSQL, Status: AnalysisStatusComplete, Language: "zh-CN"}
	withRefs.Issues = []*Issue{{
		Rule: "PG.TEST", Source: IssueSourceAST, Category: "READABILITY", Type: "TEST",
		Severity: SeverityWarning, Description: "描述",
		DescriptionRef: &MessageRef{ID: "PGTestDescription", Args: map[string]any{"Column": "id", "Count": 3}, Default: "default description"},
		Suggestions: []*Suggestion{{
			Type: SuggestionIndex, Priority: 9, Summary: "摘要", Reason: "原因",
			SummaryRef: &MessageRef{ID: "PGTestSummary"},
			ReasonRef:  &MessageRef{ID: "PGTestReason"},
			Action: &Action{
				Type: ActionSQL, SQL: "CREATE INDEX idx ON accounts (id)", Explanation: "说明",
				ExplanationRef: &MessageRef{ID: "PGTestAction", Default: "create only after validation"},
			},
		}},
	}}
	encoded, err := json.Marshal(withRefs)
	if err != nil {
		t.Fatalf("marshal result with refs: %v", err)
	}
	var decoded AnalyzeResult
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal result with refs: %v", err)
	}
	if decoded.Language != "zh-CN" {
		t.Fatalf("language round trip=%q", decoded.Language)
	}
	if len(decoded.Issues) != 1 || decoded.Issues[0].DescriptionRef == nil {
		t.Fatalf("description ref round trip=%#v", decoded.Issues)
	}
	if got := decoded.Issues[0].DescriptionRef; got.ID != "PGTestDescription" || got.Default != "default description" || got.Args["Column"] != "id" {
		t.Fatalf("description ref=%#v", got)
	}
	suggestion := decoded.Issues[0].Suggestions[0]
	if suggestion.Priority != 9 {
		t.Fatalf("suggestion priority round trip=%d", suggestion.Priority)
	}
	if suggestion.SummaryRef == nil || suggestion.SummaryRef.ID != "PGTestSummary" || suggestion.ReasonRef == nil || suggestion.ReasonRef.ID != "PGTestReason" {
		t.Fatalf("suggestion refs=%#v", suggestion)
	}
	if suggestion.Action == nil || suggestion.Action.ExplanationRef == nil || suggestion.Action.ExplanationRef.ID != "PGTestAction" {
		t.Fatalf("action ref=%#v", suggestion.Action)
	}
	// JSON numbers decode as float64; refs must survive that representation.
	if count, ok := suggestion.Action.ExplanationRef.Args["Count"]; ok {
		t.Fatalf("empty args must stay empty: %#v", count)
	}
	if count, ok := decoded.Issues[0].DescriptionRef.Args["Count"].(float64); !ok || count != 3 {
		t.Fatalf("numeric arg round trip=%#v", decoded.Issues[0].DescriptionRef.Args)
	}
}

func TestMessageRefAllowsPayloadsWithoutRefs(t *testing.T) {
	// MessageRef is optional, but severity must use the canonical numeric contract.
	legacy := []byte(`{"sql":"SELECT 1","engine":"POSTGRESQL","status":"COMPLETE","issues":[{"rule":"PG.TEST","source":"AST","category":"READABILITY","type":"TEST","severity":2,"description":"legacy"}]}`)
	var decoded AnalyzeResult
	if err := json.Unmarshal(legacy, &decoded); err != nil {
		t.Fatalf("legacy payload must decode: %v", err)
	}
	if len(decoded.Issues) != 1 || decoded.Issues[0].DescriptionRef != nil || decoded.Language != "" {
		t.Fatalf("legacy payload decoded with refs=%#v language=%q", decoded.Issues, decoded.Language)
	}
}

func TestSeverityRejectsLegacyStringPayload(t *testing.T) {
	legacy := []byte(`{"sql":"SELECT 1","engine":"POSTGRESQL","status":"COMPLETE","issues":[{"rule":"PG.TEST","source":"AST","category":"READABILITY","type":"TEST","severity":"WARNING","description":"legacy"}]}`)
	var decoded AnalyzeResult
	if err := json.Unmarshal(legacy, &decoded); err == nil {
		t.Fatal("legacy string severity unexpectedly decoded")
	}
}

func TestRequestOptionsResolveWithLastValueWinning(t *testing.T) {
	got := ResolveRequestOptions(
		WithLanguage("en"),
		WithOptimizationTrace(true),
		WithDiagnosticDetails(true),
		WithLanguage("zh-CN"),
	)
	if got.Language != "zh-CN" || !got.OptimizationTrace || !got.DiagnosticDetails {
		t.Fatalf("unexpected request options: %#v", got)
	}
}

func TestAnalysisErrorContract(t *testing.T) {
	cause := errors.New("sentinel")
	tests := []struct {
		name string
		code ErrorCode
	}{
		{name: "parameterized", code: ErrUnsupportedParameterizedSQL},
		{name: "server version", code: ErrUnsupportedServerVersion},
		{name: "sql shape", code: ErrUnsupportedSQLShape},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := &AnalysisError{Code: tt.code, Engine: EnginePostgreSQL, Stage: StageParse, Cause: cause}
			if !errors.Is(err, cause) {
				t.Fatal("AnalysisError must unwrap its cause")
			}
			if err.Error() == "" {
				t.Fatal("AnalysisError must have a stable fallback message")
			}
			payload, marshalErr := json.Marshal(err)
			if marshalErr != nil {
				t.Fatalf("marshal error: %v", marshalErr)
			}
			if jsonContainsLiteral(payload, "sentinel") {
				t.Fatalf("cause leaked into JSON: %s", payload)
			}
		})
	}
}

func unorderedContractResult(reverse bool) AnalyzeResult {
	capabilities := []CapabilityStatus{
		{ID: CapabilityParameterizedSQL, Status: CapabilityUnavailable},
		{ID: CapabilityJSONExplain, Status: CapabilitySupported},
		{ID: CapabilityJSONExplain, Status: CapabilitySupported},
	}
	issues := []*Issue{
		{Rule: "PG.Z", Type: "Z", Location: &Location{StartOffset: 20}},
		{Rule: "PG.A", Type: "A", Location: &Location{StartOffset: 2}},
	}
	diagnostics := []Diagnostic{
		{Code: DiagnosticNotEvaluableStats, Stage: StageCost, Feature: "z"},
		{Code: DiagnosticUnknownPlanNode, Stage: StageExplain, Feature: "a"},
	}
	if reverse {
		reverseCapabilities(capabilities)
		reverseIssues(issues)
		reverseDiagnostics(diagnostics)
	}
	return AnalyzeResult{
		Capabilities: capabilities,
		Issues:       issues,
		TablesAnalyzed: []RelationRef{
			{Schema: "public", Relation: "accounts"},
			{Schema: "audit", Relation: "events"},
			{Schema: "public", Relation: "accounts"},
		},
		Warnings: diagnostics,
	}
}

func reverseCapabilities(values []CapabilityStatus) {
	for i, j := 0, len(values)-1; i < j; i, j = i+1, j-1 {
		values[i], values[j] = values[j], values[i]
	}
}

func reverseIssues(values []*Issue) {
	for i, j := 0, len(values)-1; i < j; i, j = i+1, j-1 {
		values[i], values[j] = values[j], values[i]
	}
}

func reverseDiagnostics(values []Diagnostic) {
	for i, j := 0, len(values)-1; i < j; i, j = i+1, j-1 {
		values[i], values[j] = values[j], values[i]
	}
}

func jsonContainsLiteral(data []byte, literal string) bool {
	for i := 0; i+len(literal) <= len(data); i++ {
		if string(data[i:i+len(literal)]) == literal {
			return true
		}
	}
	return false
}
