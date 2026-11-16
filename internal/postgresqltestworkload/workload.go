// Package postgresqltestworkload defines the shared, versioned SQL workload
// used by PostgreSQL integration tests, offline replay, and physical-plan
// benchmarks.
package postgresqltestworkload

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	"gopkg.in/yaml.v3"
)

const (
	// FormatVersion is the only canonical workload format understood by this
	// test suite.
	FormatVersion = 1

	CostClassCalibrated30Percent  CostClass = "CALIBRATED_30_PERCENT"
	CostClassDirectionAndShape    CostClass = "DIRECTION_AND_SHAPE"
	CostClassLowConfidence        CostClass = "LOW_CONFIDENCE"
	CostClassNotEvaluableStats    CostClass = "NOT_EVALUABLE_STATS"
	CostClassNotEvaluableOp       CostClass = "NOT_EVALUABLE_OPERATOR"
	CostClassNotEvaluableOverflow CostClass = "NOT_EVALUABLE_OVERFLOW"
)

var (
	canonicalIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]*$`)
	canonicalCaseID     = regexp.MustCompile(`^[A-Z0-9]+(?:-[A-Z0-9]+)*$`)
)

// CostClass identifies the strength of a canonical case's cost assertion.
type CostClass string

// Manifest is the single source of truth shared by PostgreSQL recommendation,
// cost, replay, and real-database tests.
type Manifest struct {
	Version int              `yaml:"version" json:"version"`
	Cases   []CaseDefinition `yaml:"cases" json:"cases"`
}

// CaseDefinition describes one stable SQL shape and its physical designs.
type CaseDefinition struct {
	ID               string           `yaml:"id" json:"id"`
	Title            string           `yaml:"title" json:"title"`
	Tags             []string         `yaml:"tags,omitempty" json:"tags,omitempty"`
	Profiles         []string         `yaml:"profiles" json:"profiles"`
	SQL              string           `yaml:"sql" json:"sql"`
	Tables           []string         `yaml:"tables,omitempty" json:"tables,omitempty"`
	CandidateIndexes []CandidateIndex `yaml:"candidate_indexes,omitempty" json:"candidate_indexes,omitempty"`
	Expected         Expected         `yaml:"expected" json:"expected"`
}

// CandidateIndex is a value-independent persistent PostgreSQL index design.
type CandidateIndex struct {
	Table   string     `yaml:"table" json:"table"`
	Name    string     `yaml:"name" json:"name"`
	Method  string     `yaml:"method" json:"method"`
	Keys    []IndexKey `yaml:"keys" json:"keys"`
	Include []string   `yaml:"include,omitempty" json:"include,omitempty"`
}

// IndexKey preserves PostgreSQL B-tree direction and NULL placement.
type IndexKey struct {
	Column    string `yaml:"column" json:"column"`
	Direction string `yaml:"direction" json:"direction"`
	Nulls     string `yaml:"nulls" json:"nulls"`
}

// Expected holds stable gates that apply across every test layer.
type Expected struct {
	Recommendation               string    `yaml:"recommendation" json:"recommendation"`
	CostClass                    CostClass `yaml:"cost_class" json:"cost_class"`
	OutputRowsEqual              bool      `yaml:"output_rows_equal" json:"output_rows_equal"`
	NativeCandidateIndexRequired bool      `yaml:"native_candidate_index_required" json:"native_candidate_index_required"`
	NativeCandidateUnusedReason  string    `yaml:"native_candidate_unused_reason,omitempty" json:"native_candidate_unused_reason,omitempty"`
	ReasonCode                   string    `yaml:"reason_code,omitempty" json:"reason_code,omitempty"`
	NativeBaselineRoot           string    `yaml:"native_baseline_root,omitempty" json:"native_baseline_root,omitempty"`
	NoCandidateReason            string    `yaml:"no_candidate_reason,omitempty" json:"no_candidate_reason,omitempty"`
}

// Load strictly decodes and validates a canonical manifest.
func Load(reader io.Reader) (*Manifest, error) {
	decoder := yaml.NewDecoder(reader)
	decoder.KnownFields(true)
	var manifest Manifest
	if err := decoder.Decode(&manifest); err != nil {
		return nil, fmt.Errorf("decode PostgreSQL canonical manifest: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("decode PostgreSQL canonical manifest: multiple YAML documents")
		}
		return nil, fmt.Errorf("decode PostgreSQL canonical manifest trailer: %w", err)
	}
	if err := manifest.Validate(); err != nil {
		return nil, err
	}
	return &manifest, nil
}

// Validate checks cross-field invariants that YAML decoding cannot express.
func (manifest Manifest) Validate() error {
	if manifest.Version != FormatVersion {
		return fmt.Errorf("PostgreSQL canonical manifest version %d is unsupported; want %d", manifest.Version, FormatVersion)
	}
	if len(manifest.Cases) == 0 {
		return fmt.Errorf("PostgreSQL canonical manifest has no cases")
	}
	seenIDs := make(map[string]struct{}, len(manifest.Cases))
	for i := range manifest.Cases {
		caseDefinition := &manifest.Cases[i]
		if _, duplicate := seenIDs[caseDefinition.ID]; duplicate {
			return fmt.Errorf("duplicate case ID %q", caseDefinition.ID)
		}
		seenIDs[caseDefinition.ID] = struct{}{}
		if err := caseDefinition.validate(); err != nil {
			return fmt.Errorf("case %q: %w", caseDefinition.ID, err)
		}
	}
	return nil
}

func (caseDefinition CaseDefinition) validate() error {
	if !canonicalCaseID.MatchString(caseDefinition.ID) {
		return fmt.Errorf("invalid case ID %q", caseDefinition.ID)
	}
	if strings.TrimSpace(caseDefinition.Title) == "" {
		return fmt.Errorf("title is empty")
	}
	if strings.TrimSpace(caseDefinition.SQL) == "" {
		return fmt.Errorf("SQL is empty")
	}
	tree, err := pgquery.Parse(caseDefinition.SQL)
	if err != nil {
		return fmt.Errorf("SQL does not parse as PostgreSQL: %w", err)
	}
	if len(tree.GetStmts()) != 1 {
		return fmt.Errorf("SQL must contain exactly one statement")
	}
	if len(caseDefinition.Profiles) == 0 {
		return fmt.Errorf("profiles are empty")
	}
	seenProfiles := make(map[string]struct{}, len(caseDefinition.Profiles))
	for _, profile := range caseDefinition.Profiles {
		if profile != "postgresql/16/v1" && profile != "postgresql/17/v1" {
			return fmt.Errorf("unknown profile %q", profile)
		}
		if _, duplicate := seenProfiles[profile]; duplicate {
			return fmt.Errorf("duplicate profile %q", profile)
		}
		seenProfiles[profile] = struct{}{}
	}
	declaredTables := make(map[string]struct{}, len(caseDefinition.Tables))
	for _, table := range caseDefinition.Tables {
		if err := validateIdentifier("table identifier", table); err != nil {
			return err
		}
		if _, duplicate := declaredTables[table]; duplicate {
			return fmt.Errorf("duplicate table %q", table)
		}
		declaredTables[table] = struct{}{}
	}
	for i := range caseDefinition.CandidateIndexes {
		candidate := caseDefinition.CandidateIndexes[i]
		if _, declared := declaredTables[candidate.Table]; !declared {
			return fmt.Errorf("candidate %q targets undeclared table %q", candidate.Name, candidate.Table)
		}
		if err := candidate.validate(); err != nil {
			return fmt.Errorf("candidate %q: %w", candidate.Name, err)
		}
	}
	if !validCostClass(caseDefinition.Expected.CostClass) {
		return fmt.Errorf("unknown cost class %q", caseDefinition.Expected.CostClass)
	}
	if caseDefinition.Expected.CostClass == CostClassCalibrated30Percent {
		if !caseDefinition.Expected.OutputRowsEqual {
			return fmt.Errorf("CALIBRATED_30_PERCENT requires output_rows_equal")
		}
		if !caseDefinition.Expected.NativeCandidateIndexRequired {
			return fmt.Errorf("CALIBRATED_30_PERCENT requires native_candidate_index_required")
		}
	}
	if len(caseDefinition.CandidateIndexes) > 0 && strings.TrimSpace(caseDefinition.Expected.NoCandidateReason) != "" {
		return fmt.Errorf("no_candidate_reason is only valid without candidate indexes")
	}
	if caseDefinition.Expected.NativeCandidateIndexRequired && len(caseDefinition.CandidateIndexes) == 0 {
		return fmt.Errorf("native_candidate_index_required requires candidate indexes")
	}
	unusedReason := strings.TrimSpace(caseDefinition.Expected.NativeCandidateUnusedReason)
	if len(caseDefinition.CandidateIndexes) > 0 && !caseDefinition.Expected.NativeCandidateIndexRequired {
		if unusedReason == "" {
			return fmt.Errorf("candidate indexes without required adoption need native_candidate_unused_reason")
		}
	} else if unusedReason != "" {
		return fmt.Errorf("native_candidate_unused_reason requires candidates and is incompatible with required adoption")
	}
	return nil
}

func (candidate CandidateIndex) validate() error {
	if err := validateIdentifier("candidate table identifier", candidate.Table); err != nil {
		return err
	}
	if err := validateIdentifier("index identifier", candidate.Name); err != nil {
		return err
	}
	switch candidate.Method {
	case "btree", "gin", "gist", "spgist", "brin", "hash":
	default:
		return fmt.Errorf("unknown PostgreSQL access method %q", candidate.Method)
	}
	if len(candidate.Keys) == 0 {
		return fmt.Errorf("index keys are empty")
	}
	seen := make(map[string]string, len(candidate.Keys)+len(candidate.Include))
	for _, key := range candidate.Keys {
		if err := validateIdentifier("key column identifier", key.Column); err != nil {
			return err
		}
		if previous := seen[key.Column]; previous != "" {
			return fmt.Errorf("duplicate key column %q", key.Column)
		}
		seen[key.Column] = "key"
		if key.Direction != "ASC" && key.Direction != "DESC" {
			return fmt.Errorf("invalid key direction %q", key.Direction)
		}
		if key.Nulls != "FIRST" && key.Nulls != "LAST" {
			return fmt.Errorf("invalid key NULL ordering %q", key.Nulls)
		}
	}
	for _, column := range candidate.Include {
		if err := validateIdentifier("INCLUDE column identifier", column); err != nil {
			return err
		}
		switch seen[column] {
		case "key":
			return fmt.Errorf("column %q is both a key and INCLUDE column", column)
		case "include":
			return fmt.Errorf("duplicate INCLUDE column %q", column)
		}
		seen[column] = "include"
	}
	return nil
}

func validateIdentifier(kind, value string) error {
	if !utf8.ValidString(value) || !canonicalIdentifier.MatchString(value) || len(value) > 63 {
		return fmt.Errorf("invalid %s %q", kind, value)
	}
	return nil
}

func validCostClass(value CostClass) bool {
	switch value {
	case CostClassCalibrated30Percent, CostClassDirectionAndShape, CostClassLowConfidence,
		CostClassNotEvaluableStats, CostClassNotEvaluableOp, CostClassNotEvaluableOverflow:
		return true
	default:
		return false
	}
}

// Fingerprint returns a stable physical-design identity. JSON struct field
// order is fixed and no maps participate in the digest.
func (candidate CandidateIndex) Fingerprint() string {
	encoded, err := json.Marshal(candidate)
	if err != nil {
		panic(err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}
