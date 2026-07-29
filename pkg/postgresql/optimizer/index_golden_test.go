package optimizer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	pgquery "github.com/pganalyze/pg_query_go/v6"
)

type indexGoldenCase struct {
	ID         string `json:"id"`
	GoldenFile string `json:"golden_file"`
}

type normalizedIndexCandidate struct {
	Design         normalizedIndexDesign `json:"design"`
	Safe           bool                  `json:"safe"`
	Reason         string                `json:"reason"`
	SuggestionID   string                `json:"suggestion_id,omitempty"`
	Action         string                `json:"action,omitempty"`
	DiagnosticCode string                `json:"diagnostic_code,omitempty"`
}

type normalizedIndexDesign struct {
	Name         string        `json:"name"`
	Schema       string        `json:"schema"`
	Table        string        `json:"table"`
	AccessMethod AccessMethod  `json:"method"`
	Keys         []IndexColumn `json:"keys"`
	Include      []string      `json:"include,omitempty"`
	Predicate    string        `json:"predicate,omitempty"`
	Expression   string        `json:"expression,omitempty"`
}

func TestIndexRecommendationGolden(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "index_recommendation.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest []indexGoldenCase
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	inputs := indexGoldenInputs()
	if len(manifest) != len(inputs) {
		t.Fatalf("index golden manifest has %d cases; inputs have %d", len(manifest), len(inputs))
	}
	seen := make(map[string]struct{}, len(manifest))
	for _, test := range manifest {
		t.Run(test.ID, func(t *testing.T) {
			if _, duplicate := seen[test.ID]; duplicate {
				t.Fatalf("duplicate golden ID %q", test.ID)
			}
			seen[test.ID] = struct{}{}
			input, ok := inputs[test.ID]
			if !ok {
				t.Fatalf("golden manifest case %q has no input", test.ID)
			}
			left := normalizeIndexCandidates(GenerateIndexCandidates(input))
			reversed := input
			reversed.Table.Columns = reverseColumns(input.Table.Columns)
			reversed.Table.ExistingIndexes = reverseIndexes(input.Table.ExistingIndexes)
			right := normalizeIndexCandidates(GenerateIndexCandidates(reversed))
			if !reflect.DeepEqual(left, right) {
				t.Fatalf("candidate depends on metadata order\nleft=%#v\nright=%#v", left, right)
			}
			encoded, err := json.MarshalIndent(left, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			encoded = append(encoded, '\n')
			want, err := os.ReadFile(filepath.Join("testdata", "index_recommendation", test.GoldenFile))
			if err != nil {
				t.Fatalf("read index golden: %v\ngot:\n%s", err, encoded)
			}
			var normalizedWant []normalizedIndexCandidate
			if err := json.Unmarshal(want, &normalizedWant); err != nil {
				t.Fatalf("decode index golden: %v", err)
			}
			canonicalWant, err := json.MarshalIndent(normalizedWant, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			canonicalWant = append(canonicalWant, '\n')
			if string(encoded) != string(canonicalWant) {
				t.Fatalf("index golden mismatch\nwant:\n%s\ngot:\n%s", want, encoded)
			}
			for _, candidate := range left {
				if candidate.Safe {
					tree, parseErr := pgquery.Parse(candidate.Action)
					if parseErr != nil || len(tree.GetStmts()) != 1 || tree.GetStmts()[0].GetStmt().GetIndexStmt() == nil {
						t.Fatalf("safe action is not one CREATE INDEX: action=%q tree=%#v error=%v", candidate.Action, tree, parseErr)
					}
				} else if candidate.Action != "" {
					t.Fatalf("unsafe candidate has executable action %q", candidate.Action)
				}
			}
		})
	}
	for id := range inputs {
		if _, ok := seen[id]; !ok {
			t.Errorf("input %q is absent from index golden manifest", id)
		}
	}
}

func indexGoldenInputs() map[string]RecommendationInput {
	orders := TableModel{Schema: "sales", Name: "pg_orders", Columns: []ColumnModel{
		{Name: "tenant_id", Type: "int8", NDistinct: 1000},
		{Name: "created_at", Type: "timestamptz", NDistinct: 500000},
		{Name: "id", Type: "int8", NDistinct: 1000000},
		{Name: "amount", Type: "numeric", NDistinct: 200000},
	}}
	base := RecommendationInput{
		Table: orders, EqualityColumns: []string{"tenant_id"}, RangeColumns: []string{"created_at"},
		ProjectionColumns: []string{"id", "amount"},
	}
	wrongOrder := base
	wrongOrder.Table.ExistingIndexes = []IndexModel{{
		Name: "idx_wrong_order", AccessMethod: AccessMethodBTree, Valid: true,
		Keys:    []IndexColumn{{Name: "created_at", Direction: DirectionAsc, Nulls: NullsLast}, {Name: "tenant_id", Direction: DirectionAsc, Nulls: NullsLast}},
		Include: []string{"id", "amount"},
	}}
	wrongDirection := base
	wrongDirection.Table.ExistingIndexes = []IndexModel{{
		Name: "idx_wrong_direction", AccessMethod: AccessMethodBTree, Valid: true,
		Keys:    []IndexColumn{{Name: "tenant_id", Direction: DirectionAsc, Nulls: NullsLast}, {Name: "created_at", Direction: DirectionDesc, Nulls: NullsFirst}},
		Include: []string{"id", "amount"},
	}}
	partial := base
	partial.PartialPredicate = "tenant_id = 42"
	partial.PredicateProvenStable = true
	gin := base
	gin.PreferredAccessMethod = AccessMethodGIN
	return map[string]RecommendationInput{
		"PG-IDX-S3-01": base,
		"PG-IDX-E1-04": wrongOrder,
		"PG-IDX-E1-05": wrongDirection,
		"PG-IDX-P1-02": partial,
		"PG-IDX-A1-01": gin,
	}
}

func normalizeIndexCandidates(values []IndexCandidate) []normalizedIndexCandidate {
	result := make([]normalizedIndexCandidate, 0, len(values))
	for _, value := range values {
		candidate := normalizedIndexCandidate{
			Design: normalizedIndexDesign{
				Name: value.Design.Name, Schema: value.Design.Schema, Table: value.Design.Table,
				AccessMethod: value.Design.AccessMethod, Keys: value.Design.Keys, Include: value.Design.Include,
				Predicate: value.Design.Predicate, Expression: value.Design.Expression,
			},
			Safe: value.Safe, Reason: value.Reason, DiagnosticCode: string(value.Diagnostic.Code),
		}
		if value.Suggestion != nil {
			candidate.SuggestionID = value.Suggestion.ID
			if value.Suggestion.Action != nil {
				candidate.Action = value.Suggestion.Action.SQL
			}
		}
		result = append(result, candidate)
	}
	return result
}

func reverseColumns(values []ColumnModel) []ColumnModel {
	result := append([]ColumnModel(nil), values...)
	for left, right := 0, len(result)-1; left < right; left, right = left+1, right-1 {
		result[left], result[right] = result[right], result[left]
	}
	return result
}

func reverseIndexes(values []IndexModel) []IndexModel {
	result := append([]IndexModel(nil), values...)
	for left, right := 0, len(result)-1; left < right; left, right = left+1, right-1 {
		result[left], result[right] = result[right], result[left]
	}
	return result
}
