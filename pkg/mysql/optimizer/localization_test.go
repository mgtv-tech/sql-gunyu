package optimizer

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
)

func TestRenderResultRelocalizesPersistedIndexRecommendation(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatalf("load Chinese catalog: %v", err)
	}

	messageArgs := map[string]interface{}{"Columns": "user_id, created_at"}
	actionArgs := map[string]interface{}{"IndexName": "idx_orders_user", "Table": "orders"}
	evidence := &IndexEvidence{TableRows: 1000, Columns: []IndexColumnEvidence{{Column: "user_id", Cardinality: 500, Selectivity: 0.5}}}
	result := &OptimizeResult{
		Language: "en",
		Issues: []*Issue{{
			Message:    "Missing index",
			MessageRef: NewMessageRef(OptMissingIndexMessage, map[string]interface{}{"Table": "orders"}),
			Suggestions: []*Suggestion{{
				Message:    "Create index for columns user_id, created_at",
				MessageRef: NewMessageRef(OptSugSimpleIndexMessage, messageArgs),
				Reason:     "Create an index",
				ReasonRefs: []*MessageRef{NewMessageRef(OptSugSimpleIndexReason, nil)},
				Basis:      "table rows=1000",
				Evidence:   evidence,
				BasisRef:   indexEvidenceMessageRef(evidence),
				Index:      &IndexSpec{Table: "orders", Name: "idx_orders_user", Method: "BTREE", KeyParts: []IndexKeyPart{{Column: "user_id"}, {Column: "created_at"}}},
				Actions: []*SugAction{{
					Type:       SugCreateIndex,
					SQL:        "CREATE INDEX `idx_orders_user` ON `test`.`orders` (`user_id`, `created_at`)",
					Message:    "Create index idx_orders_user on table orders",
					MessageRef: NewMessageRef(OptSugCreateIndexActionMessage, actionArgs),
				}},
			}},
		}},
	}
	wantIndex := *result.Issues[0].Suggestions[0].Index

	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	persisted := &OptimizeResult{}
	if err := json.Unmarshal(encoded, persisted); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}

	RenderResult(persisted, catalog, "zh-CN")
	suggestion := persisted.Issues[0].Suggestions[0]
	if persisted.Language != "zh-CN" {
		t.Fatalf("language = %q, want zh-CN", persisted.Language)
	}
	if suggestion.Message == "Create index for columns user_id, created_at" {
		t.Fatalf("suggestion was not localized: %q", suggestion.Message)
	}
	if suggestion.Actions[0].Message == "Create index idx_orders_user on table orders" {
		t.Fatalf("action was not localized: %q", suggestion.Actions[0].Message)
	}
	if suggestion.Basis == "table rows=1000" {
		t.Fatalf("basis was not localized: %q", suggestion.Basis)
	}
	if !reflect.DeepEqual(*suggestion.Index, wantIndex) {
		t.Fatalf("index spec changed during rendering: got %#v want %#v", *suggestion.Index, wantIndex)
	}
}

func TestRenderResultRelocalizesPersistedWhatIfRejectionReason(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatalf("load Chinese catalog: %v", err)
	}
	args := map[string]interface{}{
		"Column":             "status",
		"Cardinality":        int64(1),
		"Rows":               int64(100000),
		"SelectivityPercent": "0.001",
	}
	result := &OptimizeResult{
		Language: "en",
		WhatIf: &WhatIfEvaluation{
			CandidateOutcome: &CandidateOutcome{
				Decision: CandidateDecisionNotRecommended, PrimaryDisposition: CandidateDispositionEvaluatedNotActionable,
				SummaryCode: "BASELINE_PLAN_RETAINED", Reasons: []CandidateReason{}, Relations: []CandidateRelationEvidence{},
				Candidates: []CandidateDecisionRecord{{
					CandidateID: "SUG_STATUS", SuggestionID: "SUG_STATUS", Kind: CandidateKindIndex,
					StageReached: CandidateStageRecommendation, Disposition: CandidateDispositionEvaluatedNotActionable,
					DecisionCode: string(WhatIfRejectionLowCardinalityIndexNotUsed), Reason: "English candidate reason",
					ReasonRef: NewMessageRef(OptWhatIfLowCardinalityCandidateIndexNotUsedReason, args),
				}},
			},
			RejectedSuggestions: []WhatIfSuggestionRejection{{
				SuggestionID: "SUG_STATUS",
				Code:         WhatIfRejectionLowCardinalityIndexNotUsed,
				Reason:       "English rejection reason",
				ReasonRef:    NewMessageRef(OptWhatIfLowCardinalityCandidateIndexNotUsedReason, args),
			}},
		},
	}

	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	persisted := &OptimizeResult{}
	if err := json.Unmarshal(encoded, persisted); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}

	RenderResult(persisted, catalog, "zh-CN")
	reason := persisted.WhatIf.RejectedSuggestions[0].Reason
	if !strings.Contains(reason, "基数较低") || !strings.Contains(reason, "100000 行") {
		t.Fatalf("candidate reason = %q, want persisted Chinese rendering", reason)
	}
	candidateReason := persisted.WhatIf.CandidateOutcome.Candidates[0].Reason
	if !strings.Contains(candidateReason, "基数较低") || !strings.Contains(candidateReason, "100000 行") {
		t.Fatalf("candidate outcome reason = %q, want persisted Chinese rendering", candidateReason)
	}
}

func TestRenderMessageUsesPersistedDefaultWhenTranslationIsMissing(t *testing.T) {
	ref := &MessageRef{ID: "OptimizerMessageThatDoesNotExist", Default: "fallback {{.Table}}", Args: map[string]interface{}{"Table": "orders"}}
	if got := RenderMessage(sqli18n.NewCatalog(), "fr", ref); got != "fallback orders" {
		t.Fatalf("RenderMessage() = %q, want fallback orders", got)
	}
}

func TestRenderResultRelocalizesCandidateOutcomeReasons(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "common", "zh.toml")); err != nil {
		t.Fatalf("load common zh catalog: %v", err)
	}

	result := &OptimizeResult{
		Language: "en",
		WhatIf: &WhatIfEvaluation{
			CandidateOutcome: &CandidateOutcome{
				Decision:           CandidateDecisionNotEvaluable,
				PrimaryDisposition: CandidateDispositionUnsupported,
				Reasons: []CandidateReason{
					{
						Code:        "SUGGESTION_INCOMPLETE",
						Disposition: CandidateDispositionUnsupported,
						Message:     "Candidate suggestion has no target table or executable action",
						MessageRef:  NewMessageRef(OptCandidateSuggestionIncomplete, nil),
					},
					{
						Code:        "UNSUPPORTED_SUGGESTION_ACTION",
						Disposition: CandidateDispositionUnsupported,
						Message:     "Candidate suggestion contains no supported index or hint mutation",
						MessageRef:  NewMessageRef(OptCandidateUnsupportedSuggestionAction, nil),
					},
					{
						Code:        "DEDUPLICATED_EQUIVALENT_CANDIDATE",
						Disposition: CandidateDispositionFilteredByPolicy,
						Message:     "An equivalent candidate was already submitted to whole-query search",
						MessageRef:  NewMessageRef(OptCandidateDeduplicatedEquivalent, nil),
					},
					{
						Code:        "VIRTUAL_INDEX_BUILD_FAILED",
						Disposition: CandidateDispositionInternalFailure,
						Table:       "orders",
						Message:     "Failed to build virtual index for candidate table orders",
						MessageRef:  NewMessageRef(OptCandidateVirtualIndexBuildFailed, map[string]any{"Table": "orders"}),
					},
					{
						Code:        "HINT_MUTATION_UNAVAILABLE",
						Disposition: CandidateDispositionUnsupported,
						Message:     "The structured index-hint mutation is unavailable",
						MessageRef:  NewMessageRef(OptCandidateHintMutationUnavailable, nil),
					},
				},
				Candidates: []CandidateDecisionRecord{
					{
						CandidateID:  "SUG_INCOMPLETE",
						DecisionCode: "SUGGESTION_INCOMPLETE",
						Reason:       "Candidate suggestion has no target table or executable action",
						ReasonRef:    NewMessageRef(OptCandidateSuggestionIncomplete, nil),
					},
				},
			},
		},
	}

	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	persisted := &OptimizeResult{}
	if err := json.Unmarshal(encoded, persisted); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}

	RenderResult(persisted, catalog, "zh-CN")

	reasons := persisted.WhatIf.CandidateOutcome.Reasons
	if len(reasons) != 5 {
		t.Fatalf("expected 5 reasons, got %d", len(reasons))
	}
	if reasons[0].Message != "候选建议缺少目标表或可执行动作" {
		t.Fatalf("reasons[0].Message = %q, want Chinese translation", reasons[0].Message)
	}
	if reasons[1].Message != "候选建议不包含受支持的索引或索引提示变更" {
		t.Fatalf("reasons[1].Message = %q, want Chinese translation", reasons[1].Message)
	}
	if reasons[2].Message != "全查询搜索中已提交等价的候选方案" {
		t.Fatalf("reasons[2].Message = %q, want Chinese translation", reasons[2].Message)
	}
	if reasons[3].Message != "构建候选表 orders 的虚拟索引失败" {
		t.Fatalf("reasons[3].Message = %q, want Chinese translation", reasons[3].Message)
	}
	if reasons[4].Message != "无法获得结构化的索引提示变更信息" {
		t.Fatalf("reasons[4].Message = %q, want Chinese translation", reasons[4].Message)
	}

	candidateRecord := persisted.WhatIf.CandidateOutcome.Candidates[0]
	if candidateRecord.Reason != "候选建议缺少目标表或可执行动作" {
		t.Fatalf("candidateRecord.Reason = %q, want Chinese translation", candidateRecord.Reason)
	}
}
