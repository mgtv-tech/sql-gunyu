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

func TestAnalyzeResultTablesUseStructuredIdentity(t *testing.T) {
	first := UncollectedTable(EngineMySQL, "db_a", "users")
	second := UncollectedTable(EngineMySQL, "db_b", "users")
	result := AnalyzeResult{Tables: []TableSnapshot{second, first}}
	result.Canonicalize()
	if len(result.Tables) != 2 || result.Tables[0].ID >= result.Tables[1].ID {
		t.Fatalf("tables not sorted by identity: %#v", result.Tables)
	}
	if err := result.ValidateReferences(); err != nil {
		t.Fatalf("distinct table identities rejected: %v", err)
	}
	payload, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var decoded AnalyzeResult
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded.Tables, result.Tables) {
		t.Fatalf("table snapshots changed during JSON round trip: %#v", decoded.Tables)
	}
	if strings.Contains(string(payload), "tables_analyzed") {
		t.Fatalf("obsolete table list leaked: %s", payload)
	}
	result.Tables = append(result.Tables, first)
	result.Canonicalize()
	if err := result.ValidateReferences(); err == nil || !strings.Contains(err.Error(), "duplicate identity") {
		t.Fatalf("duplicate table identity must be rejected, got %v", err)
	}
}

func TestIssueTargetsKeepSameTableInDifferentDatabasesDistinct(t *testing.T) {
	first := UncollectedTable(EngineMySQL, "db_a", "users")
	second := UncollectedTable(EngineMySQL, "db_b", "users")
	result := &AnalyzeResult{Tables: []TableSnapshot{first, second}, Issues: []*Issue{
		{ID: SemanticID("issue", "MYSQL.SELECT_STAR", first.ID), Rule: "MYSQL.SELECT_STAR", Code: "SELECT_STAR", Targets: []SQLTarget{{TableID: first.ID, BindingStatus: "RESOLVED"}}, Description: PlainMessage("first schema")},
		{ID: SemanticID("issue", "MYSQL.SELECT_STAR", second.ID), Rule: "MYSQL.SELECT_STAR", Code: "SELECT_STAR", Targets: []SQLTarget{{TableID: second.ID, BindingStatus: "RESOLVED"}}, Description: PlainMessage("second schema")},
	}}
	result.Canonicalize()
	if len(result.Issues) != 2 || result.Issues[0].ID == result.Issues[1].ID || result.Issues[0].Targets[0].TableID == result.Issues[1].Targets[0].TableID {
		t.Fatalf("issues across databases were collapsed: %#v", result.Issues)
	}
	if err := result.ValidateReferences(); err != nil {
		t.Fatalf("cross-schema targets rejected: %v", err)
	}
}

func TestIssueTargetReferencesMustResolveToTheirOwner(t *testing.T) {
	first := UncollectedTable(EngineMySQL, "db_a", "users")
	first.References = []TableReference{{ID: "reference-a", QueryBlockID: "query-1", Role: "SOURCE"}}
	second := UncollectedTable(EngineMySQL, "db_b", "users")
	for _, tc := range []struct {
		name   string
		target SQLTarget
		want   string
	}{
		{"valid", SQLTarget{TableID: first.ID, ReferenceID: "reference-a", BindingStatus: "RESOLVED"}, ""},
		{"missing table", SQLTarget{TableID: "missing", BindingStatus: "RESOLVED"}, "unresolved TABLE reference"},
		{"missing reference", SQLTarget{TableID: first.ID, ReferenceID: "missing", BindingStatus: "RESOLVED"}, "unresolved TABLE_REFERENCE reference"},
		{"foreign reference", SQLTarget{TableID: second.ID, ReferenceID: "reference-a", BindingStatus: "RESOLVED"}, "belongs to another table"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := &AnalyzeResult{Tables: []TableSnapshot{first, second}, Issues: []*Issue{{ID: "issue-test", Targets: []SQLTarget{tc.target}}}}
			result.Canonicalize()
			err := result.ValidateReferences()
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidateReferences() = %v, want %q", err, tc.want)
			}
		})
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

func TestCanonicalizePreservesRelationScopedSuggestionTarget(t *testing.T) {
	result := &AnalyzeResult{Issues: []*Issue{{
		Schema: "db_a",
		Table:  "users",
		Suggestions: []*Suggestion{{
			Type:    SuggestionIndex,
			Summary: "Add an index on users.",
			Target:  &RelationRef{Schema: "db_a", Relation: "users"},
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

func TestCanonicalizeDoesNotInferSuggestionBinding(t *testing.T) {
	result := &AnalyzeResult{Issues: []*Issue{{ID: "unresolved-issue", Schema: "db_a", Table: "users", Targets: []SQLTarget{{BindingStatus: BindingUnresolved}}, Suggestions: []*Suggestion{{Type: SuggestionIndex, Summary: "Review index coverage."}}}}}
	result.Canonicalize()
	if result.Issues[0].Suggestions[0].Target != nil || result.Issues[0].Targets[0].TableID != "" || result.Issues[0].Targets[0].BindingStatus != BindingUnresolved {
		t.Fatalf("canonicalization inferred a physical binding: %#v", result.Issues[0])
	}
}
