package parser

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// RelationMetadata is the binder-facing PostgreSQL catalog identity.
type RelationMetadata struct {
	OID          uint32
	NamespaceOID uint32
	Schema       string
	Name         string
	// Columns is optional catalog order; nil means column metadata is unavailable.
	Columns []ColumnMetadata
}

// RelationBinding associates one source reference with an OID or CTE scope.
type RelationBinding struct {
	Reference    RelationRef
	OID          uint32
	NamespaceOID uint32
	IsCTE        bool
}

// BoundStatement is a PostgreSQL statement with relation identities resolved.
type BoundStatement struct {
	Statement *Statement
	Relations []RelationBinding
	// Outputs contains SELECT output bindings. Incomplete scopes never imply
	// missing catalog columns are absent. This evidence is not a wire AST field.
	Outputs map[int]OutputBinding `json:"-"`
}

// Bind resolves explicit schemas and unqualified relations in search_path
// order, while retaining CTE shadowing and aliases.
func Bind(statement *Statement, catalog []RelationMetadata, searchPath []string) (*BoundStatement, error) {
	if statement == nil {
		return nil, fmt.Errorf("bind PostgreSQL statement: statement is nil")
	}
	result := &BoundStatement{Statement: statement, Relations: make([]RelationBinding, 0, len(statement.Relations))}
	cteReferences := ResolveCTEReferences(statement)
	for index, reference := range statement.Relations {
		if !validBindingIdentifier(reference.Name.Value) || (reference.Schema.Value != "" && !validBindingIdentifier(reference.Schema.Value)) {
			return nil, fmt.Errorf("bind PostgreSQL relation: invalid physical identifier")
		}
		if cteReferences[index] >= 0 {
			result.Relations = append(result.Relations, RelationBinding{Reference: reference, IsCTE: true})
			continue
		}
		matches := resolveRelation(reference, catalog, searchPath)
		if len(matches) == 0 {
			return nil, fmt.Errorf("bind PostgreSQL relation %q: not found in effective search_path", reference.Name.Value)
		}
		if len(matches) > 1 {
			return nil, fmt.Errorf("bind PostgreSQL relation %q: ambiguous catalog identity", reference.Name.Value)
		}
		match := matches[0]
		result.Relations = append(result.Relations, RelationBinding{
			Reference: reference, OID: match.OID, NamespaceOID: match.NamespaceOID,
		})
	}
	sort.SliceStable(result.Relations, func(i, j int) bool {
		return result.Relations[i].Reference.Location.StartOffset < result.Relations[j].Reference.Location.StartOffset
	})
	result.Outputs = bindStatementOutputs(result, catalog)
	return result, nil
}

func validBindingIdentifier(value string) bool {
	return value != "" && len(value) <= 63 && utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}

func queryBlockParents(blocks []QueryBlock) map[int]int {
	result := make(map[int]int, len(blocks))
	for _, block := range blocks {
		result[block.ID] = block.ParentID
	}
	if len(result) == 0 {
		result[0] = -1
	}
	return result
}

func resolveRelation(reference RelationRef, catalog []RelationMetadata, searchPath []string) []RelationMetadata {
	if reference.Schema.Value != "" {
		return matchingRelations(catalog, reference.Schema.Value, reference.Name.Value)
	}
	for _, schema := range searchPath {
		matches := matchingRelations(catalog, schema, reference.Name.Value)
		if len(matches) > 0 {
			return matches
		}
	}
	return nil
}

func matchingRelations(catalog []RelationMetadata, schema, name string) []RelationMetadata {
	result := make([]RelationMetadata, 0, 1)
	for _, relation := range catalog {
		if relation.Schema == schema && relation.Name == name {
			result = append(result, relation)
		}
	}
	return result
}
