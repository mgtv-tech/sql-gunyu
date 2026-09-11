package optimizer

import (
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
)

func TestQueryReviewDefaultRegistryInventoryAndMissingEvidence(t *testing.T) {
	want := map[string]Requirement{
		"PG.FILTER_COLUMN_WITHOUT_USABLE_INDEX": RequiresBoth,
		"PG.PARTITION_KEY_NOT_FILTERED":         RequiresBoth,
		"PG.OR_TO_SCALAR_ARRAY_CANDIDATE":       RequiresAST,
		"PG.OUTER_JOIN_FILTER_REJECTS_NULLS":    RequiresAST,
		"PG.MIXED_JOIN_SYNTAX":                  RequiresAST,
		"PG.NATURAL_JOIN_SCHEMA_COUPLING":       RequiresAST,
		"PG.UNUSED_OUTER_JOIN":                  RequiresAST,
		"PG.LIMIT_ORDER_NOT_UNIQUE":             RequiresAST,
		"PG.REDUNDANT_GROUP_BY_EQUALITY":        RequiresAST,
		"PG.HAVING_ROW_FILTER_CANDIDATE":        RequiresAST,
		"PG.COUNT_NULLABLE_COLUMN":              RequiresAST,
		"PG.NULLABLE_SUM_RESULT":                RequiresAST,
		"PG.REDUNDANT_DISTINCT":                 RequiresAST,
		"PG.DUPLICATE_OUTPUT_ALIAS":             RequiresAST,
		"PG.DATE_LITERAL_IMPLICIT_CAST":         RequiresAST,
	}
	seen := make(map[string]int)
	for _, rule := range NewDefaultRegistry().rules {
		requirement, expected := want[rule.Name()]
		if !expected {
			continue
		}
		seen[rule.Name()]++
		if rule.Requirements() != requirement {
			t.Errorf("%s minimum evidence=%s, want %s", rule.Name(), rule.Requirements(), requirement)
		}
		for _, ctx := range []*AnalyzeContext{nil, {}, {Statement: &parser.Statement{}}} {
			if got := rule.Analyze(ctx); len(got) != 0 {
				t.Errorf("%s missing evidence produced %#v", rule.Name(), got)
			}
		}
	}
	for name := range want {
		if seen[name] != 1 {
			t.Errorf("%s registered %d times", name, seen[name])
		}
	}
}
