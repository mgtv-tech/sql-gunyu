package parser

import (
	"fmt"
	"sort"
)

// RelationMetadata is the binder-facing PostgreSQL catalog identity.
type RelationMetadata struct {
	OID          uint32
	NamespaceOID uint32
	Schema       string
	Name         string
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
}

// Bind resolves explicit schemas and unqualified relations in search_path
// order, while retaining CTE shadowing and aliases.
func Bind(statement *Statement, catalog []RelationMetadata, searchPath []string) (*BoundStatement, error) {
	if statement == nil {
		return nil, fmt.Errorf("bind PostgreSQL statement: statement is nil")
	}
	result := &BoundStatement{Statement: statement, Relations: make([]RelationBinding, 0, len(statement.Relations))}
	for _, reference := range statement.Relations {
		if reference.Schema.Value == "" && visibleCTE(statement, reference.QueryBlockID, reference.Name.Value) {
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
	return result, nil
}

func visibleCTE(statement *Statement, queryBlockID int, name string) bool {
	if statement == nil {
		return false
	}
	if len(statement.CTEDefinitions) == 0 {
		for _, cte := range statement.CTEs {
			if cte.Value == name {
				return true
			}
		}
		return false
	}
	parents := queryBlockParents(statement.QueryBlocks)
	for block := queryBlockID; block >= 0; {
		for _, cte := range statement.CTEDefinitions {
			if cte.QueryBlockID == block && cte.Name.Value == name {
				return true
			}
		}
		parent, ok := parents[block]
		if !ok || parent < 0 {
			break
		}
		block = parent
	}
	return false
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
