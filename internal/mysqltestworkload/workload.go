// Package mysqltestworkload defines the shared, versioned SQL workload used by
// MySQL integration tests, offline replay, and physical-plan benchmarks.
package mysqltestworkload

import (
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// FormatVersion is the canonical workload manifest format understood by this repository.
const FormatVersion = 1

// Manifest is a versioned collection of reusable MySQL test cases.
type Manifest struct {
	Version int    `json:"version" yaml:"version"`
	Cases   []Case `json:"cases" yaml:"cases"`
}

// Case describes one canonical SQL statement and its candidate physical design.
type Case struct {
	ID               string           `json:"id" yaml:"id"`
	Title            string           `json:"title" yaml:"title"`
	Tags             []string         `json:"tags" yaml:"tags"`
	Tables           []string         `json:"tables" yaml:"tables"`
	SQL              string           `json:"sql" yaml:"sql"`
	CandidateIndexes []CandidateIndex `json:"candidate_indexes" yaml:"candidate_indexes"`
}

// CandidateIndex is an index design evaluated for a canonical workload case.
type CandidateIndex struct {
	Table   string   `json:"table" yaml:"table"`
	Name    string   `json:"name" yaml:"name"`
	Columns []string `json:"columns" yaml:"columns"`
	Unique  bool     `json:"unique,omitempty" yaml:"unique,omitempty"`
}

// Load reads and validates a canonical workload manifest.
func Load(path string) (Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, err
	}
	manifest, err := Decode(data)
	if err != nil {
		return Manifest{}, fmt.Errorf("decode %s: %w", path, err)
	}
	return manifest, nil
}

// Decode parses and validates a canonical workload manifest.
func Decode(data []byte) (Manifest, error) {
	var manifest Manifest
	if err := yaml.Unmarshal(data, &manifest); err != nil {
		return Manifest{}, err
	}
	if err := normalizeAndValidate(&manifest); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

// ValidateCase normalizes and validates a standalone case embedded in another artifact.
func ValidateCase(caseDef Case) (Case, error) {
	manifest := Manifest{Version: FormatVersion, Cases: []Case{caseDef}}
	if err := normalizeAndValidate(&manifest); err != nil {
		return Case{}, err
	}
	return manifest.Cases[0], nil
}

func normalizeAndValidate(manifest *Manifest) error {
	if manifest.Version != FormatVersion {
		return fmt.Errorf("format version=%d, want %d", manifest.Version, FormatVersion)
	}
	if len(manifest.Cases) == 0 {
		return fmt.Errorf("manifest requires at least one case")
	}
	seenCases := make(map[string]bool, len(manifest.Cases))
	for i := range manifest.Cases {
		caseDef := &manifest.Cases[i]
		caseDef.ID = strings.TrimSpace(caseDef.ID)
		caseDef.Title = strings.TrimSpace(caseDef.Title)
		caseDef.SQL = strings.TrimSpace(caseDef.SQL)
		if caseDef.ID == "" || caseDef.Title == "" || caseDef.SQL == "" {
			return fmt.Errorf("case %d requires id, title, and sql", i+1)
		}
		if seenCases[caseDef.ID] {
			return fmt.Errorf("duplicate case id %q", caseDef.ID)
		}
		seenCases[caseDef.ID] = true
		if err := normalizeUniqueStrings(&caseDef.Tags, "tag", caseDef.ID); err != nil {
			return err
		}
		if len(caseDef.Tags) == 0 {
			return fmt.Errorf("case %s requires at least one tag", caseDef.ID)
		}
		if err := normalizeUniqueStrings(&caseDef.Tables, "table", caseDef.ID); err != nil {
			return err
		}
		if len(caseDef.Tables) == 0 {
			return fmt.Errorf("case %s requires at least one table", caseDef.ID)
		}
		if len(caseDef.CandidateIndexes) == 0 {
			return fmt.Errorf("case %s requires at least one candidate index", caseDef.ID)
		}
		declaredTables := make(map[string]bool, len(caseDef.Tables))
		for _, table := range caseDef.Tables {
			declaredTables[strings.ToLower(table)] = true
		}
		seenNames := make(map[string]bool, len(caseDef.CandidateIndexes))
		seenDesigns := make(map[string]bool, len(caseDef.CandidateIndexes))
		for j := range caseDef.CandidateIndexes {
			index := &caseDef.CandidateIndexes[j]
			index.Table = strings.TrimSpace(index.Table)
			index.Name = strings.TrimSpace(index.Name)
			if index.Table == "" || index.Name == "" || len(index.Columns) == 0 {
				return fmt.Errorf("case %s candidate index %d requires table, name, and columns", caseDef.ID, j+1)
			}
			if !declaredTables[strings.ToLower(index.Table)] {
				return fmt.Errorf("case %s candidate index %s table %s is not declared in tables", caseDef.ID, index.Name, index.Table)
			}
			if err := normalizeUniqueStrings(&index.Columns, "column", caseDef.ID+"/"+index.Name); err != nil {
				return err
			}
			for _, column := range index.Columns {
				upper := strings.ToUpper(column)
				if strings.ContainsAny(column, "()") || strings.HasSuffix(upper, " ASC") || strings.HasSuffix(upper, " DESC") {
					return fmt.Errorf("case %s index %s uses unsupported prefix length or direction syntax in column %q", caseDef.ID, index.Name, column)
				}
			}
			nameKey := strings.ToLower(index.Name)
			if seenNames[nameKey] {
				return fmt.Errorf("case %s uses duplicate candidate index name %q", caseDef.ID, index.Name)
			}
			seenNames[nameKey] = true
			designColumns := append([]string(nil), index.Columns...)
			for k := range designColumns {
				designColumns[k] = strings.ToLower(designColumns[k])
			}
			designKey := fmt.Sprintf("%s|%t|%s", strings.ToLower(index.Table), index.Unique, strings.Join(designColumns, ","))
			if seenDesigns[designKey] {
				return fmt.Errorf("case %s contains duplicate candidate design %s(%s)", caseDef.ID, index.Table, strings.Join(index.Columns, ","))
			}
			seenDesigns[designKey] = true
		}
	}
	return nil
}

func normalizeUniqueStrings(values *[]string, label, owner string) error {
	seen := make(map[string]bool, len(*values))
	for i := range *values {
		(*values)[i] = strings.TrimSpace((*values)[i])
		key := strings.ToLower((*values)[i])
		if key == "" || seen[key] {
			return fmt.Errorf("%s contains an empty or duplicate %s %q", owner, label, (*values)[i])
		}
		seen[key] = true
	}
	return nil
}
