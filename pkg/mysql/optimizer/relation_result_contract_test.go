package optimizer

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestIssueMergeKeyIncludesDatabase(t *testing.T) {
	left := &Issue{Type: IssueSelectStar, Source: SourceAST, Table: "users", Database: "db_a"}
	right := &Issue{Type: IssueSelectStar, Source: SourceAST, Table: "users", Database: "db_b"}
	if left.LocationSignature() == right.LocationSignature() {
		t.Fatal("LocationSignature must include Database so db_a.users and db_b.users stay distinct")
	}
	if left.MergeKey() == right.MergeKey() {
		t.Fatal("MergeKey must not collapse the same table name across databases")
	}

	merged := deduplicateIssues([]*Issue{left, right})
	if len(merged) != 2 {
		t.Fatalf("deduplicateIssues() = %d, want 2 issues in different databases", len(merged))
	}
}

func TestIssueJSONIncludesDatabase(t *testing.T) {
	payload, err := json.Marshal(&Issue{Type: IssueSelectStar, Table: "users", Database: "db_a"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(payload), `"database":"db_a"`) {
		t.Fatalf("Issue JSON missing database: %s", payload)
	}

	omitted, err := json.Marshal(&Issue{Type: IssueSelectStar, Table: "users"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(omitted), `"database"`) {
		t.Fatalf("empty Issue.Database must omitempty, got %s", omitted)
	}
}

func TestSuggestionCarriesRelationDatabase(t *testing.T) {
	payload, err := json.Marshal(&Suggestion{Table: "users", Database: "db_a"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(payload), `"database":"db_a"`) {
		t.Fatalf("Suggestion JSON missing database: %s", payload)
	}
}

func TestOptimizeResultTablesAnalyzedIsStructuredAndKeepsSameNameAcrossDatabases(t *testing.T) {
	result := &OptimizeResult{
		Database: "db_a",
		TablesAnalyzed: []RelationRef{
			{Database: "db_a", Table: "users"},
			{Database: "db_b", Table: "users"},
		},
	}
	payload, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), `"tables_analyzed":["users"]`) {
		t.Fatalf("TablesAnalyzed must not serialize as a bare-name list: %s", payload)
	}
	if !strings.Contains(string(payload), `"database":"db_a"`) || !strings.Contains(string(payload), `"table":"users"`) {
		t.Fatalf("TablesAnalyzed JSON missing structured relation fields: %s", payload)
	}

	merged := Merge(
		&OptimizeResult{TablesAnalyzed: []RelationRef{{Database: "db_a", Table: "users"}}},
		&OptimizeResult{TablesAnalyzed: []RelationRef{{Database: "db_b", Table: "users"}}},
	)
	got := map[RelationRef]bool{}
	for _, ref := range merged.TablesAnalyzed {
		got[ref] = true
	}
	if !got[RelationRef{Database: "db_a", Table: "users"}] || !got[RelationRef{Database: "db_b", Table: "users"}] {
		t.Fatalf("Merge must keep same table in different databases, got %#v", merged.TablesAnalyzed)
	}
}

func TestEmptyRelationRefDatabaseOmitsJSONField(t *testing.T) {
	payload, err := json.Marshal(RelationRef{Table: "users"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), `"database"`) {
		t.Fatalf("unresolved RelationRef must omit database, got %s", payload)
	}
	if !strings.Contains(string(payload), `"table":"users"`) {
		t.Fatalf("RelationRef JSON missing table: %s", payload)
	}
}

func TestIndexSpecUsesRelationDatabaseNotRequestDefault(t *testing.T) {
	ctx := &AnalyzeContext{Language: "en", Schema: "db_default", OptimizationConfig: DefaultOptimizationConfig()}
	issue := &Issue{ID: "EXP001", Database: "db_a", Table: "users", Columns: []string{"id"}}
	sugs := simpleIndexSuggestion(ctx, "users", issue)
	if len(sugs) != 1 || sugs[0].Index == nil {
		t.Fatalf("suggestion = %#v", sugs)
	}
	if sugs[0].Index.Schema != "db_a" {
		t.Fatalf("IndexSpec.Schema = %q, want relation database db_a not request default", sugs[0].Index.Schema)
	}
	if sugs[0].Database != "db_a" {
		t.Fatalf("Suggestion.Database = %q, want db_a", sugs[0].Database)
	}
	gotSQL := sugs[0].Actions[0].SQL
	if !strings.Contains(gotSQL, " ON `db_a`.`users` ") {
		t.Fatalf("index SQL must qualify the relation database, got %q", gotSQL)
	}
	if strings.Contains(gotSQL, " ON `db_default`.`users` ") || strings.Contains(gotSQL, " ON users ") {
		t.Fatalf("index SQL used request default or a bare table: %q", gotSQL)
	}
}
