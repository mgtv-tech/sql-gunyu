package optimizer

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// RenderCreateIndex renders executable PostgreSQL DDL from a safe structured
// B-tree design. It never performs SQL string substitution on user SQL.
func RenderCreateIndex(design CandidateDesign) (string, error) {
	if design.Name == "" || design.Table == "" {
		return "", fmt.Errorf("PostgreSQL index name and table are required")
	}
	for _, identifier := range []string{design.Name, design.Table, design.Schema} {
		if identifier != "" && !validRenderedIdentifier(identifier) {
			return "", fmt.Errorf("invalid PostgreSQL index or relation identifier")
		}
	}
	if design.AccessMethod != AccessMethodBTree {
		return "", fmt.Errorf("automatic renderer supports only PostgreSQL B-tree indexes")
	}
	if len(design.Keys) == 0 {
		return "", fmt.Errorf("PostgreSQL B-tree index requires at least one key")
	}
	if len(design.Keys)+len(design.Include) > maxPostgreSQLIndexColumns {
		return "", fmt.Errorf("PostgreSQL indexes support at most %d key and INCLUDE columns", maxPostgreSQLIndexColumns)
	}
	if design.Predicate != "" || design.Expression != "" {
		return "", fmt.Errorf("partial/expression SQL requires a separately proven structured renderer")
	}
	keys := make([]string, 0, len(design.Keys))
	seen := make(map[string]struct{}, len(design.Keys)+len(design.Include))
	for _, raw := range design.Keys {
		key := normalizeIndexColumn(raw)
		if !validRenderedIdentifier(key.Name) {
			return "", fmt.Errorf("invalid PostgreSQL index key identifier")
		}
		if key.Direction != DirectionAsc && key.Direction != DirectionDesc {
			return "", fmt.Errorf("invalid PostgreSQL index direction %q", key.Direction)
		}
		if key.Nulls != NullsFirst && key.Nulls != NullsLast {
			return "", fmt.Errorf("invalid PostgreSQL NULL ordering %q", key.Nulls)
		}
		if _, duplicate := seen[key.Name]; duplicate {
			return "", fmt.Errorf("duplicate PostgreSQL index column %q", key.Name)
		}
		seen[key.Name] = struct{}{}
		keys = append(keys, quotePGIdentifier(key.Name)+" "+string(key.Direction)+" "+string(key.Nulls))
	}
	include := make([]string, 0, len(design.Include))
	for _, column := range design.Include {
		if !validRenderedIdentifier(column) {
			return "", fmt.Errorf("invalid PostgreSQL INCLUDE column identifier")
		}
		if _, duplicate := seen[column]; duplicate {
			return "", fmt.Errorf("duplicate PostgreSQL index/INCLUDE column %q", column)
		}
		seen[column] = struct{}{}
		include = append(include, quotePGIdentifier(column))
	}
	table := quotePGIdentifier(design.Table)
	if design.Schema != "" {
		table = quotePGIdentifier(design.Schema) + "." + table
	}
	result := "CREATE INDEX " + quotePGIdentifier(design.Name) + " ON " + table + " USING btree (" + strings.Join(keys, ", ") + ")"
	if len(include) > 0 {
		result += " INCLUDE (" + strings.Join(include, ", ") + ")"
	}
	return result, nil
}

// The structured renderer targets the default PostgreSQL identifier limit used
// by generated index names. Reject truncation rather than silently targeting a
// different identifier; catalog SQL uses bound parameters instead.
func validRenderedIdentifier(identifier string) bool {
	return identifier != "" && len(identifier) <= defaultIdentifierByteMaximum &&
		utf8.ValidString(identifier) && !strings.ContainsRune(identifier, 0)
}

func quotePGIdentifier(identifier string) string {
	return `"` + strings.ReplaceAll(identifier, `"`, `""`) + `"`
}
