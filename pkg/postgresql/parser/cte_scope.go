package parser

// ResolveCTEReferences classifies the statement's relation references using
// lexical WITH visibility. Each result corresponds to Statement.Relations at
// the same index and contains an index into Statement.CTEDefinitions, or -1
// when the reference is not proven to name a visible CTE. Qualified relations
// and DML write targets always require physical relation resolution.
func ResolveCTEReferences(statement *Statement) []int {
	if statement == nil {
		return nil
	}
	result := make([]int, len(statement.Relations))
	for i := range result {
		result[i] = -1
	}
	if len(statement.CTEDefinitions) == 0 {
		return result
	}

	parents := queryBlockParents(statement.QueryBlocks)
	byScope := make(map[int]map[string]int)
	bodies := make(map[int]int)
	for index, definition := range statement.CTEDefinitions {
		if definition.DefinitionQueryBlockID < 0 || definition.DefinitionQueryBlockID == definition.QueryBlockID {
			continue
		}
		if byScope[definition.QueryBlockID] == nil {
			byScope[definition.QueryBlockID] = make(map[string]int)
		}
		names := byScope[definition.QueryBlockID]
		if _, duplicate := names[definition.Name.Value]; duplicate {
			// Duplicate names in one WITH are invalid, not evidence for choosing
			// an arbitrary definition or falling through to an outer scope.
			names[definition.Name.Value] = -1
		} else {
			names[definition.Name.Value] = index
		}
		bodies[definition.DefinitionQueryBlockID] = index
	}
	for index, reference := range statement.Relations {
		if reference.WriteTarget || reference.Schema.Value != "" || reference.Catalog.Value != "" {
			continue
		}
		// Walking outward through a CTE body introduces that body's WITH
		// position as the visibility boundary for a nonrecursive WITH.
		bodyOrdinals := make(map[int]int)
		block := reference.QueryBlockID
		for remaining := len(parents) + 1; block >= 0 && remaining > 0; remaining-- {
			if body, exists := bodies[block]; exists {
				definition := statement.CTEDefinitions[body]
				bodyOrdinals[definition.QueryBlockID] = definition.WithOrdinal
			}
			if candidate, exists := byScope[block][reference.Name.Value]; exists {
				if candidate < 0 {
					break
				}
				definition := statement.CTEDefinitions[candidate]
				ordinal, inBody := bodyOrdinals[block]
				if definition.WithRecursive || !inBody || definition.WithOrdinal < ordinal {
					result[index] = candidate
					break
				}
			}
			parent, exists := parents[block]
			if !exists {
				break
			}
			block = parent
		}
	}
	return result
}
