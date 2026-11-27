package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestQueryReviewDefaultRegistryInventoryAndMissingEvidence(t *testing.T) {
	want := map[string]Requirement{
		"PG.FILTER_COLUMN_WITHOUT_USABLE_INDEX": RequiresBoth,
		"PG.PARTITION_KEY_NOT_FILTERED":         RequiresBoth,
		"PG.OR_TO_SCALAR_ARRAY_CANDIDATE":       RequiresAST,
		"PG.OUTER_JOIN_FILTER_REJECTS_NULLS":    RequiresMetadata,
		"PG.MIXED_JOIN_SYNTAX":                  RequiresAST,
		"PG.NATURAL_JOIN_SCHEMA_COUPLING":       RequiresMetadata,
		"PG.UNUSED_OUTER_JOIN":                  RequiresMetadata,
		"PG.LIMIT_ORDER_NOT_UNIQUE":             RequiresMetadata,
		"PG.REDUNDANT_GROUP_BY_EQUALITY":        RequiresMetadata,
		"PG.HAVING_ROW_FILTER_CANDIDATE":        RequiresMetadata,
		"PG.COUNT_NULLABLE_COLUMN":              RequiresMetadata,
		"PG.NULLABLE_SUM_RESULT":                RequiresMetadata,
		"PG.REDUNDANT_DISTINCT":                 RequiresMetadata,
		"PG.DUPLICATE_OUTPUT_ALIAS":             RequiresAST,
		"PG.DATE_LITERAL_IMPLICIT_CAST":         RequiresMetadata,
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
