// Package analysisinput holds engine computation inputs before report assembly.
package analysisinput

import "github.com/mgtv-tech/sql-gunyu/pkg/analysis"

// Action is emitted only when an engine can render a safe action.
type Action struct {
	Type        analysis.ActionType `json:"type"`
	SQL         string              `json:"sql,omitempty"`
	Explanation string              `json:"explanation,omitempty"`
	// ExplanationRef identifies the message template that produced Explanation.
	ExplanationRef *analysis.MessageRef `json:"explanation_ref,omitempty"`
}

// Suggestion explains a recommendation and optionally carries a safe action.
type Suggestion struct {
	ID       string                  `json:"id,omitempty"`
	Type     analysis.SuggestionType `json:"type"`
	Priority int                     `json:"priority,omitempty"`
	Summary  string                  `json:"summary"`
	Reason   string                  `json:"reason,omitempty"`
	Target   *analysis.RelationRef   `json:"target,omitempty"`
	Action   *Action                 `json:"action,omitempty"`
	// SummaryRef identifies the message template that produced Summary.
	SummaryRef *analysis.MessageRef `json:"summary_ref,omitempty"`
	// ReasonRef identifies the message template that produced Reason.
	ReasonRef *analysis.MessageRef `json:"reason_ref,omitempty"`
}

// Issue is an engine-neutral diagnostic summary. Rule evidence and triggering
// logic remain engine-specific.
type Issue struct {
	// Targets and Evidence retain already observed structural scope and evidence.
	// They are request-local inputs, not an extension of the legacy JSON shape.
	Targets     []analysis.SQLTarget   `json:"-"`
	Evidence    []analysis.EvidenceRef `json:"-"`
	Rule        string                 `json:"rule"`
	Source      analysis.IssueSource   `json:"source"`
	Category    string                 `json:"category"`
	Type        string                 `json:"type"`
	Severity    analysis.Severity      `json:"severity"`
	Clause      string                 `json:"clause,omitempty"`
	Schema      string                 `json:"schema,omitempty"`
	Table       string                 `json:"table,omitempty"`
	Column      string                 `json:"column,omitempty"`
	Location    *analysis.Location     `json:"location,omitempty"`
	Description string                 `json:"description"`
	// DescriptionRef identifies the message template that produced Description.
	DescriptionRef *analysis.MessageRef `json:"description_ref,omitempty"`
	Suggestions    []*Suggestion        `json:"suggestions,omitempty"`
}

// Result holds engine computation facts before public report assembly.
type Result struct {
	// Recording carries request-local observations, not persisted legacy facts.
	Recording     *Recording      `json:"-"`
	SQL           string          `json:"sql"`
	Engine        analysis.Engine `json:"engine"`
	EngineVersion string          `json:"engine_version,omitempty"`
	// Language records the language used to materialize the message text.
	Language        string                         `json:"language,omitempty"`
	Database        string                         `json:"database,omitempty"`
	DefaultSchema   string                         `json:"default_schema,omitempty"`
	Profile         analysis.VersionProfile        `json:"profile"`
	Capabilities    []analysis.CapabilityStatus    `json:"capabilities,omitempty"`
	Status          analysis.AnalysisStatus        `json:"status"`
	Issues          []*Issue                       `json:"issues,omitempty"`
	NativeExplain   *analysis.NativeExplainSummary `json:"native_explain,omitempty"`
	WhatIf          *analysis.WhatIfEvaluation     `json:"what_if,omitempty"`
	LogicalRewrites *analysis.LogicalRewriteReport `json:"logical_rewrites,omitempty"`
	TablesAnalyzed  []analysis.RelationRef         `json:"tables_analyzed,omitempty"`
	Warnings        []analysis.Diagnostic          `json:"warnings,omitempty"`
	Unsupported     []analysis.Diagnostic          `json:"unsupported,omitempty"`
}

// Recording retains evidence at its owning pipeline boundary.
type Recording struct {
	PolicyIdentity  string
	Stages          []analysis.CheckRecord
	Checks          []analysis.CheckRecord
	Findings        []*Issue
	Tables          []analysis.TableSnapshot
	IndexCandidates []RecordedIndexCandidate
}

// RecordedIndexCandidate preserves a design without parsing rendered SQL.
type RecordedIndexCandidate struct {
	SuggestionID string
	Target       analysis.SQLTarget
	Design       analysis.IndexDefinition
	Safe         bool
}
