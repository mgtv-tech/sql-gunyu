package optimizer

import (
	"reflect"
	"strings"
	"testing"

	pgquery "github.com/pganalyze/pg_query_go/v6"
)

func TestIndexColumnDesign(t *testing.T) {
	for _, tc := range []struct {
		name          string
		input         RecommendationInput
		keys, include []string
		safe          bool
	}{
		{"duplicate physical columns", RecommendationInput{Table: TableModel{Schema: "public", Name: "logs", Columns: []ColumnModel{{Name: "log_text", Type: "text", NDistinct: 100}, {Name: "created_at", Type: "timestamptz", NDistinct: 10}}}, EqualityColumns: []string{"log_text", "log_text", "created_at", "created_at"}}, []string{"log_text", "created_at"}, nil, true},
		{"quoted case remains distinct", RecommendationInput{Table: TableModel{Schema: "public", Name: "logs", Columns: []ColumnModel{{Name: "name", Type: "text", NDistinct: 100}, {Name: "Name", Type: "text", NDistinct: 10}}}, EqualityColumns: []string{"name", "Name", "name"}}, []string{"name", "Name"}, nil, true},
		{"unknown aggregate alias rejected", RecommendationInput{Table: TableModel{Schema: "public", Name: "items", Columns: []ColumnModel{{Name: "qty", Type: "int4"}, {Name: "price", Type: "numeric"}}}, EqualityColumns: []string{"qty", "item_total"}}, []string{"item_total", "qty"}, nil, false},
		{"low NDV composite admitted", RecommendationInput{Table: TableModel{Schema: "public", Name: "events", Columns: []ColumnModel{{Name: "id", Type: "int8", NDistinct: 3000000}, {Name: "enabled", Type: "boolean", NDistinct: 2}, {Name: "status", Type: "text", NDistinct: 4}}}, EqualityColumns: []string{"enabled", "status"}, ProjectionColumns: []string{"id"}}, []string{"status", "enabled"}, []string{"id"}, true},
		{"selective composite and explicit PG tie key", RecommendationInput{Table: TableModel{Schema: "public", Name: "logs", Columns: []ColumnModel{{Name: "id", Type: "int8", NDistinct: 3000000}, {Name: "app_name", Type: "text", NDistinct: 100}, {Name: "stream_id", Type: "text", NDistinct: 1000}}}, EqualityColumns: []string{"app_name", "stream_id"}, OrderColumns: []IndexColumn{{Name: "id", Direction: DirectionDesc}}}, []string{"stream_id", "app_name", "id"}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := GenerateIndexCandidates(tc.input)
			if len(got) != 1 || got[0].Safe != tc.safe {
				t.Fatalf("candidate=%+v", got)
			}
			if !reflect.DeepEqual(matrixKeyNames(got[0].Design.Keys), tc.keys) || !equalStringList(got[0].Design.Include, tc.include) {
				t.Fatalf("design=%+v", got[0].Design)
			}
			if !tc.safe {
				if got[0].Suggestion.Action != nil || !strings.Contains(got[0].Reason, "known table column") {
					t.Fatalf("unknown physical column became executable: %+v", got[0])
				}
				return
			}
			if got[0].Suggestion.Action == nil {
				t.Fatal("safe physical design lacks DDL")
			}
			tree, err := pgquery.Parse(got[0].Suggestion.Action.SQL)
			if err != nil {
				t.Fatal(err)
			}
			index := tree.GetStmts()[0].GetStmt().GetIndexStmt()
			if index == nil || len(index.GetIndexParams()) != len(tc.keys) {
				t.Fatal("DDL key count differs from physical design")
			}
			for i, node := range index.GetIndexParams() {
				if node.GetIndexElem().GetName() != tc.keys[i] {
					t.Fatal("rendered identifier normalization changed physical key")
				}
			}
		})
	}
}

func equalStringList(left, right []string) bool {
	return strings.Join(left, "\x00") == strings.Join(right, "\x00")
}
