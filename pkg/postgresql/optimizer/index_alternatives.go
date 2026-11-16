package optimizer

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"slices"
)

// generateIndexAlternatives keeps the original design first and considers one
// key-only design, one reordered equality prefix and one alternate leading
// range. Existing-index and physical safety checks apply to each design.
func generateIndexAlternatives(input RecommendationInput) []IndexCandidate {
	input.RangeColumns = orderedRangeColumns(input)
	keys := buildIndexKeys(input)
	candidates := generateIndexCandidate(input, keys, "")
	if len(keys) == 0 || input.PartialPredicate != "" || input.Expression != "" ||
		(input.PreferredAccessMethod != "" && input.PreferredAccessMethod != AccessMethodBTree) {
		return candidates
	}

	if len(candidates) > 0 && len(candidates[0].Design.Include) > 0 {
		narrow := input
		narrow.ProjectionColumns = nil
		if alternate := generateIndexCandidate(narrow, keys, "_narrow"); len(alternate) == 1 && alternate[0].Safe {
			candidates = append(candidates, alternate[0])
		}
	}
	if reordered := reorderEqualityKeys(input, keys); reordered != nil {
		if alternate := generateIndexCandidate(input, reordered, "_alt"); len(alternate) == 1 && alternate[0].Safe {
			candidates = append(candidates, alternate[0])
		}
	}
	if reordered := reorderRangeKeys(input, keys); reordered != nil {
		if alternate := generateIndexCandidate(input, reordered, "_range"); len(alternate) == 1 && alternate[0].Safe {
			candidates = append(candidates, alternate[0])
		}
	}
	return candidates
}

func rangeKey(input RecommendationInput, name string) bool {
	return slices.Contains(input.RangeColumns, name) && !slices.Contains(input.LookupEqualityColumns, name) &&
		!slices.Contains(input.EqualityColumns, name)
}

func orderedRangeColumns(input RecommendationInput) []string {
	if len(input.RangeColumns) < 2 {
		return input.RangeColumns
	}
	ranges := stableEqualityColumns(input.RangeColumns, input.Table.Columns)
	for _, order := range input.OrderColumns {
		if slices.Contains(input.LookupEqualityColumns, order.Name) || slices.Contains(input.EqualityColumns, order.Name) {
			continue
		}
		// Give the first non-equality ORDER BY key precedence if it is
		// also a range key. The alternative still tests another range first.
		if at := slices.Index(ranges, order.Name); at > 0 {
			copy(ranges[1:at+1], ranges[:at])
			ranges[0] = order.Name
		}
		break
	}
	return ranges
}

func reorderRangeKeys(input RecommendationInput, keys []IndexColumn) []IndexColumn {
	first := -1
	for i, key := range keys {
		if !rangeKey(input, key.Name) {
			continue
		}
		if first >= 0 {
			reordered := slices.Clone(keys)
			reordered[first], reordered[i] = reordered[i], reordered[first]
			return reordered
		}
		first = i
	}
	return nil
}

// mergeIndexAlternatives deduplicates designs from repeated occurrences.
// Different INCLUDE lists can share a key-derived name, so disambiguate
// those names using the physical definition before asking HypoPG to use them.
func mergeIndexAlternatives(candidates []IndexCandidate) []IndexCandidate {
	if len(candidates) < 2 {
		return candidates
	}
	seen := make(map[string]int, len(candidates))
	names := make(map[string]int, len(candidates))
	unique := candidates[:0]
	for _, candidate := range candidates {
		if at, exists := seen[candidate.Suggestion.ID]; exists {
			unique[at].sources = append(unique[at].sources, candidate.sources...)
			continue
		}
		seen[candidate.Suggestion.ID] = len(unique)
		unique = append(unique, candidate)
		if candidate.Safe {
			names[candidate.Design.Name]++
		}
	}
	renamed := false
	for i := range unique {
		candidate := &unique[i]
		slices.SortFunc(candidate.sources, func(a, b IndexCandidateSource) int {
			if order := cmp.Compare(a.Reference.Location.StartOffset, b.Reference.Location.StartOffset); order != 0 {
				return order
			}
			return cmp.Compare(a.OccurrencePath, b.OccurrencePath)
		})
		if !candidate.Safe || names[candidate.Design.Name] < 2 {
			continue
		}
		design := candidate.Design
		digest := sha256.Sum256([]byte(candidate.Suggestion.ID))
		design.Name = generatedIndexNameWithSuffix(design.Table, design.Keys, "_"+hex.EncodeToString(digest[:6]))
		ddl, err := RenderCreateIndex(design)
		if err == nil {
			candidate.Design = design
			candidate.Suggestion.Action.SQL = ddl
			renamed = true
		}
	}
	if renamed {
		SortIndexCandidates(unique)
	}
	return unique
}

func reorderEqualityKeys(input RecommendationInput, keys []IndexColumn) []IndexColumn {
	first := -1
	for i, key := range keys {
		if !slices.Contains(input.EqualityColumns, key.Name) || slices.Contains(input.LookupEqualityColumns, key.Name) {
			continue
		}
		// Preserve explicit ORDER BY, including its direction and NULL order.
		if slices.ContainsFunc(input.OrderColumns, func(order IndexColumn) bool { return order.Name == key.Name }) {
			return nil
		}
		if first >= 0 {
			reordered := slices.Clone(keys)
			reordered[first], reordered[i] = reordered[i], reordered[first]
			return reordered
		}
		first = i
	}
	return nil
}
