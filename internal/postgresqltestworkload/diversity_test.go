package postgresqltestworkload

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"

	pgparser "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
	pgquery "github.com/pganalyze/pg_query_go/v6"
	"gopkg.in/yaml.v3"
)

func TestDiversityInventoryAndMySQLProvenance(t *testing.T) {
	wantIDs := strings.Fields(`PG-DIV-JOIN-CORR PG-DIV-NESTED-EXISTS
PG-DIV-CTE-SCALARS PG-DIV-CTE-MATERIALIZED PG-DIV-CTE-INLINED
PG-DIV-SELF-JOIN PG-DIV-CTE-WINDOW-UNION PG-DIV-MULTI-DISTINCT
PG-DIV-OUTER-ANTI PG-DIV-OUTER-WHERE PG-DIV-IN-HAVING PG-DIV-DERIVED-HAVING
PG-DIV-UNION-ALL-AGG PG-DIV-UNION-DISTINCT-AGG PG-DIV-SLIDING-WINDOW
PG-DIV-PER-GROUP-TOPN PG-DIV-KEYSET-OR PG-DIV-KEYSET-ROW PG-DIV-ROW-RANGE
PG-DIV-RECURSIVE-TREE PG-DIV-DEEP-DERIVED PG-DIV-NOT-IN-NULL
PG-DIV-NOT-IN-GUARDED PG-DIV-NOT-EXISTS`)
	var mysql struct {
		Cases []struct{ ID string }
	}
	data, err := os.ReadFile("../../tests/mysql/workloads/canonical.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(data, &mysql); err != nil {
		t.Fatal(err)
	}
	sources := make(map[string]bool)
	for _, definition := range mysql.Cases {
		sources[definition.ID] = true
	}
	data, err = os.ReadFile("../../tests/mysql/testdata/scenarios/static/robustness.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &mysql); err != nil {
		t.Fatal(err)
	}
	for _, definition := range mysql.Cases {
		sources[definition.ID] = true
	}
	var gotIDs []string
	for _, definition := range DiversityCases() {
		gotIDs = append(gotIDs, definition.ID)
		if !sources[definition.Source] {
			t.Errorf("%s has unknown MySQL source %q", definition.ID, definition.Source)
		}
		if definition.ExpectedRows == nil {
			t.Errorf("%s must explicitly distinguish an empty result from an absent oracle", definition.ID)
		}
		width := 0
		for _, row := range definition.ExpectedRows {
			if width == 0 {
				width = len(row)
			}
			if width == 0 || len(row) != width {
				t.Errorf("%s has inconsistent oracle row width: %v", definition.ID, row)
			}
		}
	}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("diversity inventory changed\nwant %v\ngot  %v", wantIDs, gotIDs)
	}
}

func TestDiversitySetupHasOnlyScopedCreateAndInsert(t *testing.T) {
	wantTables := []string{"pg_div_accounts", "pg_div_orders", "pg_div_logs", "pg_div_employees", "pg_div_contractors", "pg_div_nodes"}
	var created, inserted []string
	for _, sql := range DiversitySetupSQL() {
		if strings.Contains(sql, DiversityNull) {
			t.Fatal("seed contains the reserved NULL marker")
		}
		tree, err := pgquery.Parse(sql)
		if err != nil || len(tree.GetStmts()) != 1 {
			t.Fatalf("setup must be a single statement: %v", err)
		}
		node := tree.GetStmts()[0].GetStmt()
		var relation *pgquery.RangeVar
		switch {
		case node.GetCreateStmt() != nil:
			relation = node.GetCreateStmt().GetRelation()
			created = append(created, relation.GetRelname())
		case node.GetInsertStmt() != nil:
			relation = node.GetInsertStmt().GetRelation()
			inserted = append(inserted, relation.GetRelname())
		default:
			t.Fatalf("setup contains an operation outside CREATE TABLE / INSERT: %s", sql)
		}
		if relation.GetSchemaname() != "" || relation.GetCatalogname() != "" {
			t.Fatalf("setup escapes caller-selected schema: %+v", relation)
		}
	}
	if !reflect.DeepEqual(created, wantTables) || !reflect.DeepEqual(inserted, wantTables) {
		t.Fatalf("tables created=%v inserted=%v", created, inserted)
	}
}

func diversityCatalog() []pgparser.RelationMetadata {
	var result []pgparser.RelationMetadata
	for i, name := range []string{"pg_div_accounts", "pg_div_orders", "pg_div_logs", "pg_div_employees", "pg_div_contractors", "pg_div_nodes"} {
		result = append(result, pgparser.RelationMetadata{OID: uint32(100 + i), NamespaceOID: 42, Schema: "diversity", Name: name})
	}
	return result
}

func TestDiversityQueryBlocksAndBindings(t *testing.T) {
	// Each count is derived from the written SQL structure, not captured AST.
	// A set operation has its own root and two separate branch namespaces.
	wantBlocks := map[string]int{
		"PG-DIV-JOIN-CORR": 2, "PG-DIV-NESTED-EXISTS": 3,
		"PG-DIV-CTE-SCALARS": 5, "PG-DIV-CTE-MATERIALIZED": 5, "PG-DIV-CTE-INLINED": 5,
		"PG-DIV-SELF-JOIN": 1, "PG-DIV-CTE-WINDOW-UNION": 4, "PG-DIV-MULTI-DISTINCT": 1,
		"PG-DIV-OUTER-ANTI": 1, "PG-DIV-OUTER-WHERE": 1, "PG-DIV-IN-HAVING": 2, "PG-DIV-DERIVED-HAVING": 2,
		"PG-DIV-UNION-ALL-AGG": 4, "PG-DIV-UNION-DISTINCT-AGG": 4,
		"PG-DIV-SLIDING-WINDOW": 1, "PG-DIV-PER-GROUP-TOPN": 2,
		"PG-DIV-KEYSET-OR": 1, "PG-DIV-KEYSET-ROW": 1, "PG-DIV-ROW-RANGE": 1,
		"PG-DIV-RECURSIVE-TREE": 4, "PG-DIV-DEEP-DERIVED": 5,
		"PG-DIV-NOT-IN-NULL": 2, "PG-DIV-NOT-IN-GUARDED": 2, "PG-DIV-NOT-EXISTS": 2,
	}
	// These multisets enumerate base-table occurrences in the written SQL.
	// Self joins and recursive anchor/member reads count separately; reading a
	// CTE three times does not introduce three additional physical relations.
	wantPhysicalRelations := map[string][]string{
		"PG-DIV-JOIN-CORR":          {"pg_div_accounts", "pg_div_orders", "pg_div_logs"},
		"PG-DIV-NESTED-EXISTS":      {"pg_div_accounts", "pg_div_orders", "pg_div_logs"},
		"PG-DIV-CTE-SCALARS":        {"pg_div_accounts", "pg_div_orders"},
		"PG-DIV-CTE-MATERIALIZED":   {"pg_div_accounts", "pg_div_orders"},
		"PG-DIV-CTE-INLINED":        {"pg_div_accounts", "pg_div_orders"},
		"PG-DIV-SELF-JOIN":          {"pg_div_orders", "pg_div_orders"},
		"PG-DIV-CTE-WINDOW-UNION":   {"pg_div_employees", "pg_div_contractors"},
		"PG-DIV-MULTI-DISTINCT":     {"pg_div_accounts", "pg_div_orders", "pg_div_logs"},
		"PG-DIV-OUTER-ANTI":         {"pg_div_accounts", "pg_div_logs"},
		"PG-DIV-OUTER-WHERE":        {"pg_div_accounts", "pg_div_logs"},
		"PG-DIV-IN-HAVING":          {"pg_div_accounts", "pg_div_orders"},
		"PG-DIV-DERIVED-HAVING":     {"pg_div_accounts", "pg_div_orders"},
		"PG-DIV-UNION-ALL-AGG":      {"pg_div_orders", "pg_div_logs"},
		"PG-DIV-UNION-DISTINCT-AGG": {"pg_div_orders", "pg_div_logs"},
		"PG-DIV-SLIDING-WINDOW":     {"pg_div_orders"},
		"PG-DIV-PER-GROUP-TOPN":     {"pg_div_orders", "pg_div_accounts"},
		"PG-DIV-KEYSET-OR":          {"pg_div_orders"},
		"PG-DIV-KEYSET-ROW":         {"pg_div_orders"},
		"PG-DIV-ROW-RANGE":          {"pg_div_orders"},
		"PG-DIV-RECURSIVE-TREE":     {"pg_div_nodes", "pg_div_nodes"},
		"PG-DIV-DEEP-DERIVED":       {"pg_div_accounts", "pg_div_orders"},
		"PG-DIV-NOT-IN-NULL":        {"pg_div_accounts", "pg_div_logs"},
		"PG-DIV-NOT-IN-GUARDED":     {"pg_div_accounts", "pg_div_logs"},
		"PG-DIV-NOT-EXISTS":         {"pg_div_accounts", "pg_div_logs"},
	}
	catalog := diversityCatalog()
	wantOIDs := make(map[string]uint32)
	for _, relation := range catalog {
		wantOIDs[relation.Name] = relation.OID
	}
	for _, definition := range DiversityCases() {
		t.Run(definition.ID, func(t *testing.T) {
			statement, err := pgparser.Parse(definition.SQL)
			if err != nil {
				t.Fatal(err)
			}
			if statement.Kind != pgparser.StatementSelect || len(statement.RowLocks) != 0 {
				t.Fatalf("oracle query must be a read-only SELECT: kind=%s locks=%v", statement.Kind, statement.RowLocks)
			}
			if len(statement.QueryBlocks) != wantBlocks[definition.ID] {
				t.Fatalf("query blocks=%+v, want %d", statement.QueryBlocks, wantBlocks[definition.ID])
			}
			parents := make(map[int]int)
			for _, block := range statement.QueryBlocks {
				parents[block.ID] = block.ParentID
				if block.ID == 0 && (block.ParentID != -1 || block.Origin != pgparser.QueryBlockRoot) {
					t.Fatalf("root ownership=%+v", block)
				}
			}
			for id, parent := range parents {
				if id != 0 {
					if _, present := parents[parent]; !present || id == parent {
						t.Fatalf("invalid namespace ancestry: %v", parents)
					}
				}
			}
			bound, err := pgparser.Bind(statement, catalog, []string{"diversity"})
			if err != nil {
				t.Fatal(err)
			}
			var physicalRelations []string
			for _, binding := range bound.Relations {
				if _, exists := parents[binding.Reference.QueryBlockID]; !exists {
					t.Fatalf("relation has unknown query block: %+v", binding)
				}
				if !binding.IsCTE && (binding.OID == 0 || binding.OID != wantOIDs[binding.Reference.Name.Value]) {
					t.Fatalf("physical relation identity lost: %+v", binding)
				}
				if !binding.IsCTE {
					physicalRelations = append(physicalRelations, binding.Reference.Name.Value)
				}
			}
			wantRelations, exists := wantPhysicalRelations[definition.ID]
			if !exists || len(wantRelations) == 0 {
				t.Fatal("SQL case has no independently declared physical relation multiset")
			}
			wantRelations = append([]string(nil), wantRelations...)
			sort.Strings(wantRelations)
			sort.Strings(physicalRelations)
			if !reflect.DeepEqual(physicalRelations, wantRelations) {
				t.Fatalf("physical relation occurrences changed\nwant %v\ngot  %v", wantRelations, physicalRelations)
			}
			// Reordering the catalog must not change name binding or CTE ownership.
			reversed := append([]pgparser.RelationMetadata(nil), catalog...)
			for i, j := 0, len(reversed)-1; i < j; i, j = i+1, j-1 {
				reversed[i], reversed[j] = reversed[j], reversed[i]
			}
			again, err := pgparser.Bind(statement, reversed, []string{"diversity"})
			if err != nil || !reflect.DeepEqual(bound.Relations, again.Relations) {
				t.Fatalf("catalog order changed bindings: error=%v", err)
			}
			if definition.Ordered {
				rootOrder := false
				for _, term := range statement.OrderByTerms {
					rootOrder = rootOrder || term.QueryBlockID == 0
				}
				if !rootOrder {
					t.Fatal("ordered oracle lacks an outer ORDER BY")
				}
			}
		})
	}
}

func TestDiversityCorrelationCTEAndAliasOwnership(t *testing.T) {
	for _, definition := range DiversityCases() {
		switch definition.ID {
		case "PG-DIV-JOIN-CORR", "PG-DIV-NESTED-EXISTS", "PG-DIV-SELF-JOIN",
			"PG-DIV-CTE-SCALARS", "PG-DIV-CTE-MATERIALIZED", "PG-DIV-CTE-INLINED", "PG-DIV-CTE-WINDOW-UNION":
		default:
			continue
		}
		t.Run(definition.ID, func(t *testing.T) {
			statement, err := pgparser.Parse(definition.SQL)
			if err != nil {
				t.Fatal(err)
			}
			bound, err := pgparser.Bind(statement, diversityCatalog(), []string{"diversity"})
			if err != nil {
				t.Fatal(err)
			}
			byAlias := make(map[string]pgparser.RelationBinding)
			for _, binding := range bound.Relations {
				byAlias[binding.Reference.Alias.Value] = binding
			}
			switch definition.ID {
			case "PG-DIV-JOIN-CORR", "PG-DIV-NESTED-EXISTS":
				a, o, l := byAlias["a"], byAlias["o"], byAlias["l"]
				if a.OID != 100 || o.OID != 101 || l.OID != 102 || a.Reference.QueryBlockID != 0 || l.Reference.QueryBlockID == 0 {
					t.Fatalf("correlated relation identities=%+v", byAlias)
				}
				wantParent := 0
				if definition.ID == "PG-DIV-NESTED-EXISTS" {
					wantParent = o.Reference.QueryBlockID
					if wantParent == 0 {
						t.Fatal("nested order reference escaped its EXISTS namespace")
					}
				}
				if statement.QueryBlocks[l.Reference.QueryBlockID].ParentID != wantParent {
					t.Fatalf("log correlation parent=%+v", statement.QueryBlocks)
				}
				outerReferences := make(map[string]bool)
				for _, predicate := range statement.Predicates {
					if predicate.Column.QueryBlockID == l.Reference.QueryBlockID && predicate.ColumnComparison {
						outerReferences[predicate.RightColumn.Relation.Value] = true
					}
				}
				if !outerReferences["a"] || !outerReferences["o"] {
					t.Fatalf("lost cross-level/cross-relation correlation: %v", outerReferences)
				}
			case "PG-DIV-SELF-JOIN":
				if len(bound.Relations) != 2 || byAlias["recent"].OID != 101 || byAlias["previous"].OID != 101 {
					t.Fatalf("self-join aliases collapsed: %+v", bound.Relations)
				}
			case "PG-DIV-CTE-WINDOW-UNION":
				if len(statement.CTEDefinitions) != 1 || len(statement.SetOperations) != 1 || !byAlias["c1"].IsCTE || !byAlias["c2"].IsCTE {
					t.Fatalf("combined CTE/set ownership lost: definitions=%+v bindings=%+v", statement.CTEDefinitions, bound.Relations)
				}
			default:
				if len(statement.CTEDefinitions) != 1 {
					t.Fatalf("shared CTE definitions=%+v", statement.CTEDefinitions)
				}
				wantMode := map[string]string{"PG-DIV-CTE-SCALARS": "DEFAULT", "PG-DIV-CTE-MATERIALIZED": "MATERIALIZED", "PG-DIV-CTE-INLINED": "NOT MATERIALIZED"}[definition.ID]
				if statement.CTEDefinitions[0].Materialization != wantMode {
					t.Fatalf("materialization=%s want %s", statement.CTEDefinitions[0].Materialization, wantMode)
				}
				blocks := make(map[int]bool)
				for _, alias := range []string{"p1", "p2", "p3"} {
					binding := byAlias[alias]
					if !binding.IsCTE || binding.Reference.Name.Value != "paid" || binding.Reference.QueryBlockID == 0 {
						t.Fatalf("scalar consumer %s binding=%+v", alias, binding)
					}
					blocks[binding.Reference.QueryBlockID] = true
				}
				if len(blocks) != 3 {
					t.Fatalf("scalar consumers share a query block: %v", blocks)
				}
			}
		})
	}
}

func TestDiversitySemanticOracleContrasts(t *testing.T) {
	byID := make(map[string]DiversityCase)
	for _, definition := range DiversityCases() {
		byID[definition.ID] = definition
	}
	for _, pair := range [][2]string{{"PG-DIV-CTE-SCALARS", "PG-DIV-CTE-MATERIALIZED"}, {"PG-DIV-CTE-SCALARS", "PG-DIV-CTE-INLINED"}, {"PG-DIV-KEYSET-OR", "PG-DIV-KEYSET-ROW"}, {"PG-DIV-NOT-IN-GUARDED", "PG-DIV-NOT-EXISTS"}} {
		if !reflect.DeepEqual(byID[pair[0]].ExpectedRows, byID[pair[1]].ExpectedRows) {
			t.Errorf("semantics-preserving pair %v has different result oracles", pair)
		}
	}
	for _, pair := range [][2]string{{"PG-DIV-OUTER-ANTI", "PG-DIV-OUTER-WHERE"}, {"PG-DIV-UNION-ALL-AGG", "PG-DIV-UNION-DISTINCT-AGG"}, {"PG-DIV-NOT-IN-NULL", "PG-DIV-NOT-EXISTS"}} {
		if reflect.DeepEqual(byID[pair[0]].ExpectedRows, byID[pair[1]].ExpectedRows) {
			t.Errorf("semantically different pair %v lost its distinguishing data", pair)
		}
	}
	// Repeat calls must not share mutable oracle slices with their callers.
	first := DiversityCases()
	first[0].ExpectedRows[0][0] = "mutated"
	if DiversityCases()[0].ExpectedRows[0][0] != "1" {
		t.Fatal("one consumer corrupted another consumer's result oracle")
	}
}

func TestDiversityRobustnessRetainsPostgreSQLInputContract(t *testing.T) {
	// Adapt MySQL robustness 51-58 without importing MySQL placeholder or
	// backslash-escape behavior into the PostgreSQL public parser contract.
	for _, sql := range []string{"SELEEEECT * FROM pg_div_accounts", "SELECT FROM WHERE"} {
		_, err := pgparser.Parse(sql)
		var syntax *pgparser.SyntaxError
		if !errors.As(err, &syntax) {
			t.Fatalf("SQL %q error=%v, want SyntaxError", sql, err)
		}
	}
	_, err := pgparser.Parse("SELECT 1; SELECT 2;")
	var multiple *pgparser.MultipleStatementsError
	if !errors.As(err, &multiple) || multiple.Count != 2 {
		t.Fatalf("multiple-statement contract=%v", err)
	}
	const parameterSQL = "SELECT id FROM pg_div_accounts WHERE id=$1 AND region=$2"
	_, err = pgparser.Parse(parameterSQL)
	var parameter *pgparser.ParameterizedSQLError
	if !errors.As(err, &parameter) || parameter.Number != 1 || parameter.Location.StartOffset != strings.Index(parameterSQL, "$1") {
		t.Fatalf("parameter rejection must retain number/location: %v", err)
	}
	const sql = "/* header */ SELECT \"a\".id FROM \"pg_div_accounts\" AS \"a\" -- comment\n WHERE \"a\".region='O''Connor' ORDER BY \"a\".id"
	statement, err := pgparser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	if len(statement.Relations) != 1 || !statement.Relations[0].Name.Quoted || !statement.Relations[0].Alias.Quoted || statement.Relations[0].Name.Value != "pg_div_accounts" {
		t.Fatalf("quoted/commented SQL relation=%+v", statement.Relations)
	}
	var clauses []string
	for _, predicate := range statement.Predicates {
		if predicate.Column.Column.Value == "region" {
			location := predicate.Column.Location
			if sql[location.StartOffset:location.EndOffset] != `"a".region` || location.Line != 2 {
				t.Fatalf("comment/newline displaced predicate location: %+v", location)
			}
			clauses = append(clauses, predicate.Operator)
		}
	}
	sort.Strings(clauses)
	if !reflect.DeepEqual(clauses, []string{"="}) {
		t.Fatalf("escaped literal lost equality predicate: %v", clauses)
	}
}
