// Package testkit loads engine-neutral offline acceptance inputs and assertions.
package testkit

import "encoding/json"

// ScenarioGroup keeps related cases together without sharing mutable run state.
type ScenarioGroup struct {
	SchemaVersion int        `json:"schema_version"`
	Cases         []Scenario `json:"cases"`
}

// Scenario is an offline acceptance case or an explicitly live-only contract.
type Scenario struct {
	SchemaVersion        int              `json:"schema_version"`
	ID                   string           `json:"id"`
	Description          string           `json:"description"`
	Tags                 []string         `json:"tags"`
	Input                Input            `json:"input"`
	Expectations         map[string][]Run `json:"expectations,omitempty"`
	Provenance           Provenance       `json:"provenance"`
	RetainedLiveContract json.RawMessage  `json:"retained_live_contract,omitempty"`
	Path                 string           `json:"-"`
}

// Provenance distinguishes reviewed synthetic inputs from recorded observations.
type Provenance struct {
	Kind      string `json:"kind"`
	Rationale string `json:"rationale"`
	LegacyID  string `json:"legacy_id,omitempty"`
}

// LiveContract retains the live executor's assertions and historical evidence.
// Historical observations are not current acceptance results.
type LiveContract struct {
	ExpectedRules         []string `json:"expected_rules"`
	UnexpectedRules       []string `json:"unexpected_rules"`
	ExpectedTable         string   `json:"expected_table,omitempty"`
	ExpectedColumns       []string `json:"expected_columns,omitempty"`
	HistoricalVerdict     string   `json:"historical_verdict"`
	HistoricalActualRules []string `json:"historical_actual_rules"`
	HistoricalReason      string   `json:"historical_reason"`
}

// Input references shared evidence; no product decisions belong here.
type Input struct {
	SQL                string          `json:"sql"`
	Database           string          `json:"database,omitempty"`
	Version            string          `json:"version,omitempty"`
	CatalogRef         string          `json:"catalog_ref,omitempty"`
	StatisticsRef      string          `json:"statistics_ref,omitempty"`
	VariantRef         string          `json:"variant_ref,omitempty"`
	Relations          []string        `json:"relations,omitempty"`
	Explain            json.RawMessage `json:"explain,omitempty"`
	Fault              string          `json:"fault,omitempty"`
	Execution          string          `json:"execution,omitempty"`
	ForbiddenFunctions []string        `json:"forbidden_functions,omitempty"`
}

// Run contains independent language/options and suite-specific expectations.
type Run struct {
	AgentDatabase      *string     `json:"agent_database,omitempty"`
	RequestDatabases   []string    `json:"request_databases,omitempty"`
	AgentRules         []string    `json:"agent_rules,omitempty"`
	DiagnosticDetails  bool        `json:"diagnostic_details,omitempty"`
	OptimizationTrace  bool        `json:"optimization_trace,omitempty"`
	ExecutableRewrites bool        `json:"executable_rewrites,omitempty"`
	ID                 string      `json:"id"`
	Language           string      `json:"language,omitempty"`
	AgentLanguage      string      `json:"agent_language,omitempty"`
	Rules              []string    `json:"rules,omitempty"`
	Assertions         []Assertion `json:"assertions"`
}

// Assertion supports a deliberately small, strictly validated vocabulary.
type Assertion struct {
	ID     string               `json:"id"`
	Kind   string               `json:"kind"`
	Select map[string]string    `json:"select,omitempty"`
	Count  *Count               `json:"count,omitempty"`
	Fields map[string]Predicate `json:"fields,omitempty"`
	Exact  []map[string]string  `json:"exact"`
	Error  *string              `json:"error,omitempty"`
}

// Count makes cardinality explicit, including exact empty collections.
type Count struct {
	Eq  *int `json:"eq,omitempty"`
	GTE *int `json:"gte,omitempty"`
}

// Predicate does not normalize strings or evaluate arbitrary expressions.
type Predicate struct {
	Eq          json.RawMessage `json:"eq,omitempty"`
	Contains    *string         `json:"contains,omitempty"`
	NotContains *string         `json:"not_contains,omitempty"`
	Present     *bool           `json:"present,omitempty"`
}

// Observation keeps the semantic issue view separate from serialized public output.
type Observation struct {
	Tables          []map[string]any
	Candidates      []map[string]any
	Recommendations []map[string]any
	Issues          []map[string]any
	Wire            json.RawMessage
	Error           string
	Calls           int
}
