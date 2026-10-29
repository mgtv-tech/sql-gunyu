package analysis

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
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
		Context: AnalysisContext{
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
			Language: "en", Mode: "STATIC", Identity: "contract-report",
			Recording: RecordingReport{RequestedLevel: "SUMMARY", EffectiveLevel: "SUMMARY", Status: AnalysisStatusPartial, Collections: []CollectionCount{}, Omissions: []Omission{}},
		},
		Summary: AnalysisSummary{Status: AnalysisStatusPartial, IssueCount: 1, CandidateDispositions: []DispositionCount{}, Conclusion: PlainMessage("Analysis has limitations.")},
		Issues: []*Issue{
			{
				ID: "issue-select-star", Code: "SELECT_STAR",
				Rule:        "PG.SELECT_STAR",
				Source:      IssueSourceAST,
				Category:    "READABILITY",
				Type:        "SELECT_STAR",
				Severity:    SeverityWarning,
				Clause:      "SELECT",
				Table:       "accounts",
				Location:    &Location{StartOffset: 7, EndOffset: 8, Line: 1, Column: 8},
				Title:       PlainMessage("Explicit projection recommended"),
				Description: PlainMessage("Avoid selecting every column when only a subset is needed."),
				Targets:     []SQLTarget{{TableID: TableID(EnginePostgreSQL, "public", "accounts"), BindingStatus: "RESOLVED"}},
				Evidence:    []EvidenceRef{}, Advice: IssueAdvice{Status: "ADVISORY_ONLY"},
				Suggestions: []*Suggestion{{
					Type:     SuggestionRewrite,
					Priority: 7,
					Summary:  "List the required columns explicitly.",
					Reason:   "A narrower projection makes the query contract explicit.",
					Target:   &RelationRef{Schema: "public", Relation: "accounts"},
				}},
			},
		},
		Tables: []TableSnapshot{UncollectedTable(EnginePostgreSQL, "public", "accounts")},
		Assessment: AssessmentReport{
			Coverage: CoverageReport{Status: AnalysisStatusPartial, Scope: []string{"AST", "NATIVE_PLAN"}, PolicyIdentity: "contract-policy", Stages: []CheckRecord{}, Checks: []CheckRecord{}, Gaps: []Notice{}},
			NativePlan: &NativePlanReport{Source: "EXPLAIN", Engine: EnginePostgreSQL, EngineVersion: "17.2", Provider: "POSTGRESQL", Unit: "NATIVE_COST", StructureStatus: "SUMMARY_ONLY", Limitations: []Notice{}, Summary: NativeExplainSummary{
				Engine:        EnginePostgreSQL,
				EngineVersion: "17.2",
				TotalCost:     float64Pointer(18.4),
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
			},
			Limitations: []Notice{{ID: "cost-estimate-only", Code: string(DiagnosticCostEstimateOnly), Message: PlainMessage("Internal cost is an estimate, not execution time."), Targets: []SQLTarget{}}},
		},
	}

	result.Canonicalize()
	if err := result.ValidateReferences(); err != nil {
		t.Fatalf("invalid contract fixture: %v", err)
	}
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
	for _, forbidden := range []string{`"column": ""`, `"action": null`, `"diagnostics"`, `"debug_trace"`, `"tables_analyzed"`, `"native_explain"`} {
		if contains := jsonContainsLiteral(got, forbidden); contains {
			t.Fatalf("omitempty contract emitted %s", forbidden)
		}
	}
	var decoded AnalyzeResult
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatalf("decode contract: %v", err)
	}
	if !reflect.DeepEqual(result, decoded) {
		t.Fatalf("report fields changed during JSON round trip: %#v", decoded)
	}
	if err := decoded.ValidateReferences(); err != nil {
		t.Fatalf("decoded references invalid: %v", err)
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
	if len(left.Tables) != 2 || left.Tables[0].ID >= left.Tables[1].ID {
		t.Fatalf("tables not sorted: %#v", left.Tables)
	}
	if got := left.Context.Capabilities; len(got) != 2 || got[0].ID != CapabilityJSONExplain || got[1].ID != CapabilityParameterizedSQL {
		t.Fatalf("capabilities not sorted/deduplicated: %#v", got)
	}
	if got := left.Issues; len(got) != 3 || got[0].ID != "issue-critical" || got[1].ID != "issue-a" || got[2].ID != "issue-z" {
		t.Fatalf("issues not sorted by severity and identity: %#v", got)
	}
	left.Canonicalize()
	again, err := json.Marshal(left)
	if err != nil || string(again) != string(leftJSON) {
		t.Fatalf("canonicalization is not idempotent: %s, %v", again, err)
	}
}

func TestCanonicalizeKeepsIssuesFromDistinctClauses(t *testing.T) {
	result := &AnalyzeResult{Issues: []*Issue{
		{ID: "issue-root", Rule: "PG.TEST", Code: "TEST", Clause: "PLAN:0", Description: PlainMessage("root")},
		{ID: "issue-child", Rule: "PG.TEST", Code: "TEST", Clause: "PLAN:0/0", Description: PlainMessage("child")},
	}}
	result.Canonicalize()
	if len(result.Issues) != 2 || result.Issues[0].Clause != "PLAN:0/0" || result.Issues[1].Clause != "PLAN:0" {
		t.Fatalf("issues=%#v", result.Issues)
	}
}

func TestMessageRefJSONOmitemptyAndRoundTrip(t *testing.T) {
	bare := AnalyzeResult{Context: AnalysisContext{SQL: "SELECT 1", Engine: EnginePostgreSQL}, Summary: AnalysisSummary{Status: AnalysisStatusComplete}}
	bare.Issues = []*Issue{{
		Rule: "PG.TEST", Source: IssueSourceAST, Category: "READABILITY", Type: "TEST",
		Severity: SeverityWarning, Description: PlainMessage("plain description"),
		Suggestions: []*Suggestion{{
			Type: SuggestionRewrite, Summary: "plain summary",
			Action: &Action{Type: ActionOperational},
		}},
	}}
	payload, err := json.Marshal(bare)
	if err != nil {
		t.Fatalf("marshal bare result: %v", err)
	}
	for _, forbidden := range []string{`"description_ref"`, `"summary_ref"`, `"reason_ref"`, `"explanation_ref"`, `"priority"`, `"args":null`} {
		if jsonContainsLiteral(payload, forbidden) {
			t.Fatalf("omitempty contract emitted %s in %s", forbidden, payload)
		}
	}

	withRefs := AnalyzeResult{Context: AnalysisContext{SQL: "SELECT 1", Engine: EnginePostgreSQL, Language: "zh-CN"}, Summary: AnalysisSummary{Status: AnalysisStatusComplete}}
	withRefs.Issues = []*Issue{{
		Rule: "PG.TEST", Source: IssueSourceAST, Category: "READABILITY", Type: "TEST",
		Severity: SeverityWarning, Description: RefsMessage("rendered description", MessageRef{ID: "PGTestDescription", Args: map[string]any{"Column": "id", "Count": 3}, Default: "default description"}),
		Suggestions: []*Suggestion{{
			Type: SuggestionIndex, Priority: 9, Summary: "rendered summary", Reason: "rendered reason",
			SummaryRef: &MessageRef{ID: "PGTestSummary"},
			ReasonRef:  &MessageRef{ID: "PGTestReason"},
			Action: &Action{
				Type: ActionSQL, SQL: "CREATE INDEX idx ON accounts (id)", Explanation: "rendered explanation",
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
	if decoded.Context.Language != "zh-CN" {
		t.Fatalf("language round trip=%q", decoded.Context.Language)
	}
	if len(decoded.Issues) != 1 || decoded.Issues[0].Description.Ref.ID == "" {
		t.Fatalf("description ref round trip=%#v", decoded.Issues)
	}
	if got := decoded.Issues[0].Description.Ref; got.ID != "PGTestDescription" || got.Default != "default description" || got.Args["Column"] != "id" {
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
	if count, ok := decoded.Issues[0].Description.Ref.Args["Count"].(float64); !ok || count != 3 {
		t.Fatalf("numeric arg round trip=%#v", decoded.Issues[0].Description.Ref.Args)
	}
}

func TestMessageAllowsPayloadsWithoutTemplateRefs(t *testing.T) {
	payload := []byte(`{"schema_version":"analysis/v2","context":{"sql":"SELECT 1","engine":"POSTGRESQL"},"summary":{"status":"COMPLETE"},"issues":[{"id":"issue-test","severity":"WARNING","description":{"text":"plain description","ref":{"id":""}}}]}`)
	var decoded AnalyzeResult
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("plain message payload must decode: %v", err)
	}
	if len(decoded.Issues) != 1 || decoded.Issues[0].Description.Text != "plain description" || decoded.Issues[0].Description.Ref.ID != "" || decoded.Issues[0].Severity != SeverityWarning || decoded.Context.Language != "" {
		t.Fatalf("plain message round trip failed: %#v", decoded)
	}
}

func TestAnalyzeResultRejectsNumericSeverityPayload(t *testing.T) {
	payload := []byte(`{"schema_version":"analysis/v2","issues":[{"id":"issue-test","severity":2,"description":{"text":"plain description","ref":{"id":""}}}]}`)
	var decoded AnalyzeResult
	if err := json.Unmarshal(payload, &decoded); err == nil {
		t.Fatal("numeric severity unexpectedly decoded")
	}
}

func TestValidateReferencesRejectsDuplicateIssueIdentityAfterCanonicalize(t *testing.T) {
	result := &AnalyzeResult{Issues: []*Issue{{ID: "same", Description: PlainMessage("first")}, {ID: "same", Description: PlainMessage("second")}}}
	result.Canonicalize()
	if err := result.ValidateReferences(); err == nil || !strings.Contains(err.Error(), "duplicate identity") {
		t.Fatalf("duplicate issue identity must be rejected, got %v", err)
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
		{ID: "issue-z", Rule: "PG.Z", Code: "Z", Severity: SeverityWarning, Location: &Location{StartOffset: 20}},
		{ID: "issue-critical", Rule: "PG.CRITICAL", Code: "CRITICAL", Severity: SeverityCritical},
		{ID: "issue-a", Rule: "PG.A", Code: "A", Severity: SeverityWarning, Location: &Location{StartOffset: 2}},
	}
	tables := []TableSnapshot{UncollectedTable(EnginePostgreSQL, "public", "accounts"), UncollectedTable(EnginePostgreSQL, "audit", "events")}
	if reverse {
		reverseCapabilities(capabilities)
		reverseIssues(issues)
		tables[0], tables[1] = tables[1], tables[0]
	}
	return AnalyzeResult{Context: AnalysisContext{Capabilities: capabilities}, Issues: issues, Tables: tables}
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

func jsonContainsLiteral(data []byte, literal string) bool {
	for i := 0; i+len(literal) <= len(data); i++ {
		if string(data[i:i+len(literal)]) == literal {
			return true
		}
	}
	return false
}

func float64Pointer(v float64) *float64 {
	return &v
}

func TestCanonicalizePreservesDistinctLimitations(t *testing.T) {
	first := Notice{ID: "same-code", Code: "MISSING_STATISTICS", Message: RefsMessage("First table statistics missing.", MessageRef{ID: "MissingStats", Args: map[string]any{"Table": "first"}}), Targets: []SQLTarget{{TableID: "first", BindingStatus: "RESOLVED"}}}
	second := Notice{ID: "same-code", Code: "MISSING_STATISTICS", Message: RefsMessage("Second table statistics missing.", MessageRef{ID: "MissingStats", Args: map[string]any{"Table": "second"}}), Targets: []SQLTarget{{TableID: "second", BindingStatus: "RESOLVED"}}}
	result := &AnalyzeResult{Assessment: AssessmentReport{Limitations: []Notice{first, second, first}}}
	result.Canonicalize()
	if !reflect.DeepEqual(result.Assessment.Limitations, []Notice{first, second}) {
		t.Fatalf("distinct limitations lost or duplicate retained: %#v", result.Assessment.Limitations)
	}
}

func TestExplainCanonicalizeProducesStableDiagnosticOrdering(t *testing.T) {
	first := Diagnostic{Code: DiagnosticNotEvaluableStats, Stage: StageCost, Feature: "z"}
	second := Diagnostic{Code: DiagnosticUnknownPlanNode, Stage: StageExplain, Feature: "a"}
	left := ExplainResult{Warnings: []Diagnostic{second, first, first}}
	right := ExplainResult{Warnings: []Diagnostic{first, second}}
	left.Canonicalize()
	right.Canonicalize()
	if len(left.Warnings) != 2 || !reflect.DeepEqual(left.Warnings, right.Warnings) {
		t.Fatalf("diagnostics not sorted/deduplicated: %#v, %#v", left.Warnings, right.Warnings)
	}
}
