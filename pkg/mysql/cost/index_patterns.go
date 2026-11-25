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
	CorrelatedProbeKey              []string // Ancestor-bound equality columns for forward correlated-EXISTS probing.
	CorrelatedLocal                 []string // Local equality columns for independent correlated-EXISTS driving.
	CorrelatedKey                   []string // Ancestor-bound equality columns for correlated-EXISTS driving.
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
	corrProbe := canonicalIndexColumns(false, pattern.CorrelatedProbeKey)
	corrLocal := canonicalIndexColumns(false, pattern.CorrelatedLocal)
	corrKey := canonicalIndexColumns(false, pattern.CorrelatedKey)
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
	add(corrProbe)
	add(eq)
	if len(corrLocal) > 0 && len(corrKey) > 0 && hasDistinctColumn(corrLocal, corrKey) {
		// An inner correlated-EXISTS relation can be driven from its local
		// equalities before probing its ancestor on the correlation keys.
		add(corrLocal, corrKey, required)
		add(corrLocal, corrKey)
	}
	if len(corrProbe) > 0 {
		// Forward correlated-EXISTS probe shapes always lead with the
		// ancestor-bound correlation key(s), never emitting reverse
		// filter-leading shapes on versions/engines without semijoin driving.
		add(corrProbe, eq)
		add(corrProbe, eq, required)
	}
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
		if len(corrProbe) > 0 {
			add(corrProbe, eq, r)
			add(corrProbe, eq, r, required)
			add(corrProbe, r, eq, required)
		}
	}
	if len(ranges) > 0 && len(join) > 0 {
		// Keep partial-prefix and non-range-leading covering probe shapes
		// competing alongside full range-extended shapes (within the 16-shape cap).
		add(join, eq)
		add(join, eq, required)
	}
	if len(pattern.In) > 0 && len(pattern.TopNOrder) > 0 {
		// IN can span multiple key ranges. Keep a competing design that visits
		// rows in ORDER BY order and applies IN after the ordering keys.
		add(canonicalIndexColumns(true, pattern.Equality, pattern.TopNOrder, pattern.In))
	}
	return result
}

func hasDistinctColumn(base, extra []string) bool {
	seen := make(map[string]bool, len(base))
	for _, col := range base {
		seen[col] = true
	}
	for _, col := range extra {
		if !seen[col] {
			return true
		}
	}
	return false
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
