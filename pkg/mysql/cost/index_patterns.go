package cost

import (
	"sort"
	"strings"
)

// IndexPattern contains column roles from one bound relation occurrence and
// conjunct. It deliberately accepts no literals or selectivity estimates.
type IndexPattern struct {
	Join, Equality, Range, Required []string
	In                              []string // Positive IN columns, in the filter prefix order.
	TopNOrder                       []string // Complete column ordering for an ORDER BY with LIMIT.
}

// PatternIndexAlternatives enumerates a bounded set of competing B-tree
// designs. Suffix columns are payload, not a claim of additional range access.
// At most three range leaders and sixteen shapes are produced per pattern.
func PatternIndexAlternatives(pattern IndexPattern, maxColumns int) [][]string {
	if maxColumns <= 0 {
		return nil
	}
	join := canonicalIndexColumns(false, pattern.Join)
	eq := canonicalIndexColumns(true, pattern.Equality, pattern.In)
	ranges := canonicalIndexColumns(false, pattern.Range)
	required := canonicalIndexColumns(false, pattern.Required)
	var result [][]string
	seen := map[string]bool{}
	add := func(parts ...[]string) {
		cols := []string{}
		used := map[string]bool{}
		for _, part := range parts {
			for _, col := range part {
				if !used[col] {
					used[col] = true
					cols = append(cols, col)
				}
			}
		}
		// Do not silently turn an over-wide covering proposal into a different design.
		if len(cols) == 0 || len(cols) > maxColumns || len(result) >= 16 {
			return
		}
		key := strings.Join(cols, ",")
		if seen[key] {
			return
		}
		seen[key] = true
		result = append(result, cols)
	}
	add(join)
	add(eq)
	if len(ranges) == 0 {
		add(eq, join)
		add(join, eq)
		add(eq, join, required)
		add(join, eq, required)
	}
	if len(ranges) > 3 {
		ranges = ranges[:3]
	}
	for _, column := range ranges {
		r := []string{column}
		add(eq, r)
		add(eq, r, join, required)
		if len(join) > 0 {
			add(join, eq, r)
			add(join, eq, r, required)
			add(join, r, eq, required)
		}
	}
	if len(pattern.In) > 0 && len(pattern.TopNOrder) > 0 {
		// IN can span multiple key ranges. Keep a competing design that visits
		// rows in ORDER BY order and applies IN after the ordering keys.
		add(canonicalIndexColumns(true, pattern.Equality, pattern.TopNOrder, pattern.In))
	}
	return result
}

func canonicalIndexColumns(ordered bool, inputs ...[]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, input := range inputs {
		for _, col := range input {
			col = strings.ToLower(strings.TrimSpace(col))
			if col != "" && !seen[col] {
				seen[col] = true
				out = append(out, col)
			}
		}
	}
	if !ordered {
		sort.Strings(out)
	}
	return out
}
