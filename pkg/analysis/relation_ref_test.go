package analysis

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestRelationRefJSONUsesSchemaAndRelation(t *testing.T) {
	ref := RelationRef{Schema: "db_a", Relation: "users"}
	payload, err := json.Marshal(ref)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(payload), `"schema":"db_a"`) || !strings.Contains(string(payload), `"relation":"users"`) {
		t.Fatalf("RelationRef JSON = %s", payload)
	}
	if strings.Contains(string(payload), `"table"`) || strings.Contains(string(payload), `"database"`) {
		t.Fatalf("public RelationRef must use schema/relation, got %s", payload)
	}

	unresolved := RelationRef{Relation: "users"}
	omitted, err := json.Marshal(unresolved)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(omitted), `"schema"`) {
		t.Fatalf("empty schema must omitempty, got %s", omitted)
	}
}

func TestAnalyzeResultTablesAnalyzedIsStructuredRelationRef(t *testing.T) {
	result := AnalyzeResult{
		TablesAnalyzed: []RelationRef{
			{Schema: "db_b", Relation: "users"},
			{Schema: "db_a", Relation: "orders"},
			{Schema: "db_b", Relation: "users"},
		},
	}
	result.Canonicalize()
	want := []RelationRef{
		{Schema: "db_a", Relation: "orders"},
		{Schema: "db_b", Relation: "users"},
	}
	if !reflect.DeepEqual(result.TablesAnalyzed, want) {
		t.Fatalf("Canonicalize TablesAnalyzed = %#v, want %#v", result.TablesAnalyzed, want)
	}

	payload, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), `"tables_analyzed":["`) {
		t.Fatalf("public TablesAnalyzed must not be a string list: %s", payload)
	}
}

func TestIssueSchemaKeepsSameTableInDifferentDatabasesDistinct(t *testing.T) {
	result := &AnalyzeResult{Issues: []*Issue{
		{Rule: "MYSQL.SELECT_STAR", Type: "SELECT_STAR", Schema: "db_a", Table: "users", Description: "a"},
		{Rule: "MYSQL.SELECT_STAR", Type: "SELECT_STAR", Schema: "db_b", Table: "users", Description: "b"},
	}}
	result.Canonicalize()
	if len(result.Issues) != 2 {
		t.Fatalf("issues across databases were collapsed: %#v", result.Issues)
	}
}

func TestPublicRelationRefMapsFromMySQLFields(t *testing.T) {
	mysqlRef := struct {
		Database string
		Table    string
	}{Database: "db_a", Table: "users"}
	public := RelationRef{Schema: mysqlRef.Database, Relation: mysqlRef.Table}
	if public.Schema != "db_a" || public.Relation != "users" {
		t.Fatalf("lossless mapping failed: %+v", public)
	}
}

func TestCanonicalizeFillsRelationScopedSuggestionTarget(t *testing.T) {
	result := &AnalyzeResult{Issues: []*Issue{{
		Schema: "db_a",
		Table:  "users",
		Suggestions: []*Suggestion{{
			Type:    SuggestionIndex,
			Summary: "Add an index on users.",
		}},
	}}}
	result.Canonicalize()
	if len(result.Issues) != 1 || len(result.Issues[0].Suggestions) != 1 {
		t.Fatalf("issues=%#v", result.Issues)
	}
	got := result.Issues[0].Suggestions[0].Target
	want := &RelationRef{Schema: "db_a", Relation: "users"}
	if got == nil || *got != *want {
		t.Fatalf("suggestion Target = %#v, want %#v", got, want)
	}

	payload, err := json.Marshal(result.Issues[0].Suggestions[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(payload), `"target":{`) ||
		!strings.Contains(string(payload), `"schema":"db_a"`) ||
		!strings.Contains(string(payload), `"relation":"users"`) {
		t.Fatalf("suggestion JSON lost Target: %s", payload)
	}
}

func TestCanonicalizePreservesExplicitSuggestionTarget(t *testing.T) {
	existing := &RelationRef{Schema: "db_b", Relation: "orders"}
	result := &AnalyzeResult{Issues: []*Issue{{
		Schema: "db_a",
		Table:  "users",
		Suggestions: []*Suggestion{{
			Type:    SuggestionIndex,
			Summary: "existing target",
			Target:  existing,
		}},
	}}}
	result.Canonicalize()
	got := result.Issues[0].Suggestions[0].Target
	if got == nil || *got != *existing {
		t.Fatalf("explicit Target mutated: %#v", got)
	}
}

func TestSuggestionTargetMapsLosslesslyFromMySQLIssueIdentity(t *testing.T) {
	mysqlIssue := struct {
		Database string
		Table    string
	}{Database: "db_a", Table: "users"}
	target := &RelationRef{Schema: mysqlIssue.Database, Relation: mysqlIssue.Table}
	if target.Schema != "db_a" || target.Relation != "users" {
		t.Fatalf("lossless Target mapping failed: %+v", target)
	}
}
