package optimizer

import (
	"strings"

	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
)

func localized(ctx *AnalyzeContext, msg *goi18n.Message, args map[string]any) (string, *MessageRef) {
	text := ""
	if ctx != nil {
		text = ctx.Localize(msg, args)
	}
	return text, NewMessageRef(msg, args)
}

// NewMessageRef creates a persistable reference to a sql-gunyu message.
func NewMessageRef(message *goi18n.Message, args map[string]interface{}) *MessageRef {
	if message == nil || strings.TrimSpace(message.ID) == "" {
		return nil
	}
	ref := &MessageRef{ID: message.ID, Default: message.Other}
	if len(args) > 0 {
		ref.Args = make(map[string]interface{}, len(args))
		for key, value := range args {
			ref.Args[key] = value
		}
	}
	return ref
}

// RenderMessage renders a persisted reference using the supplied sql-gunyu
// catalog. Translation templates remain owned by sql-gunyu.
func RenderMessage(catalog *sqli18n.Catalog, lang string, ref *MessageRef) string {
	if ref == nil || strings.TrimSpace(ref.ID) == "" {
		return ""
	}
	return sqli18n.LocalizeWithCatalog(catalog, lang, &goi18n.Message{
		ID:    ref.ID,
		Other: ref.Default,
	}, ref.Args)
}

// RenderResult refreshes all display strings for which structured references
// are available. It mutates and returns result so persisted results can be
// localized without re-running SQL analysis.
func RenderResult(result *OptimizeResult, catalog *sqli18n.Catalog, lang string) *OptimizeResult {
	if result == nil {
		return nil
	}
	result.Language = lang
	if result.WhatIf != nil {
		result.WhatIf.Warnings = renderDiagnosticTexts(catalog, lang, result.WhatIf.Warnings, result.WhatIf.WarningRefs)
		result.WhatIf.Unsupported = renderDiagnosticTexts(catalog, lang, result.WhatIf.Unsupported, result.WhatIf.UnsupportedRefs)
		if result.WhatIf.CandidateOutcome != nil {
			for i := range result.WhatIf.CandidateOutcome.Reasons {
				reason := &result.WhatIf.CandidateOutcome.Reasons[i]
				if text := RenderMessage(catalog, lang, reason.MessageRef); text != "" {
					reason.Message = text
				}
			}
			for i := range result.WhatIf.CandidateOutcome.Candidates {
				candidate := &result.WhatIf.CandidateOutcome.Candidates[i]
				if text := RenderMessage(catalog, lang, candidate.ReasonRef); text != "" {
					candidate.Reason = text
				}
			}
		}
		for i := range result.WhatIf.RejectedSuggestions {
			rejection := &result.WhatIf.RejectedSuggestions[i]
			if text := RenderMessage(catalog, lang, rejection.ReasonRef); text != "" {
				rejection.Reason = text
			}
		}
	}
	for _, issue := range result.Issues {
		if issue == nil {
			continue
		}
		if text := RenderMessage(catalog, lang, issue.MessageRef); text != "" {
			issue.Message = text
		}
		if text := RenderMessage(catalog, lang, issue.DetailRef); text != "" {
			issue.Detail = text
		}
		for _, suggestion := range issue.Suggestions {
			renderSuggestion(suggestion, catalog, lang)
		}
	}
	return result
}

func renderSuggestion(suggestion *Suggestion, catalog *sqli18n.Catalog, lang string) {
	if suggestion == nil {
		return
	}
	if text := RenderMessage(catalog, lang, suggestion.MessageRef); text != "" {
		suggestion.Message = text
	}
	if len(suggestion.ReasonRefs) > 0 {
		parts := make([]string, 0, len(suggestion.ReasonRefs))
		for _, ref := range suggestion.ReasonRefs {
			if text := RenderMessage(catalog, lang, ref); text != "" {
				parts = append(parts, text)
			}
		}
		if len(parts) > 0 {
			suggestion.Reason = strings.Join(parts, "; ")
		}
	}
	if text := RenderMessage(catalog, lang, suggestion.RiskRef); text != "" {
		suggestion.Risk = text
	}
	if text := RenderMessage(catalog, lang, suggestion.BasisRef); text != "" {
		suggestion.Basis = text
	} else if suggestion.Evidence != nil {
		suggestion.Basis = renderIndexEvidence(catalog, lang, suggestion.Evidence)
	}
	for _, action := range suggestion.Actions {
		if action == nil {
			continue
		}
		if text := RenderMessage(catalog, lang, action.MessageRef); text != "" {
			action.Message = text
		}
	}
}

func renderIndexEvidence(catalog *sqli18n.Catalog, lang string, evidence *IndexEvidence) string {
	if evidence == nil || evidence.TableRows <= 0 {
		return ""
	}
	return RenderMessage(catalog, lang, indexEvidenceMessageRef(evidence))
}

func indexEvidenceMessageRef(evidence *IndexEvidence) *MessageRef {
	if evidence == nil || evidence.TableRows <= 0 {
		return nil
	}
	columns := make([]map[string]interface{}, 0, len(evidence.Columns))
	for _, column := range evidence.Columns {
		columns = append(columns, map[string]interface{}{
			"Column":      column.Column,
			"Cardinality": column.Cardinality,
			"Selectivity": column.Selectivity * 100,
		})
	}
	return NewMessageRef(OptIndexBasisSummary, map[string]interface{}{
		"Rows":    evidence.TableRows,
		"Columns": columns,
	})
}
