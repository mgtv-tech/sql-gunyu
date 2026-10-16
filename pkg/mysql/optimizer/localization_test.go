package optimizer

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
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
		WhatIf: &WhatIfEvaluation{RejectedSuggestions: []WhatIfSuggestionRejection{{
			SuggestionID: "SUG_STATUS",
			Code:         WhatIfRejectionLowCardinalityIndexNotUsed,
			Reason:       "English rejection reason",
			ReasonRef:    NewMessageRef(OptWhatIfLowCardinalityCandidateIndexNotUsedReason, args),
		}}},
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
}

func TestRenderMessageUsesPersistedDefaultWhenTranslationIsMissing(t *testing.T) {
	ref := &MessageRef{ID: "OptimizerMessageThatDoesNotExist", Default: "fallback {{.Table}}", Args: map[string]interface{}{"Table": "orders"}}
	if got := RenderMessage(sqli18n.NewCatalog(), "fr", ref); got != "fallback orders" {
		t.Fatalf("RenderMessage() = %q, want fallback orders", got)
	}
}
