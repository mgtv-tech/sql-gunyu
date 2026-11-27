package postgresqltestworkload

import (
	"encoding/json"
	"fmt"
	goast "go/ast"
	goparser "go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	pgparser "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
	pgquery "github.com/pganalyze/pg_query_go/v6"
)

func TestRealStatsSourceAndAST(t *testing.T) {
	source := realStatsSourceCases(t)
	cases := RealStatsMigrationCases()
	if len(source) != 43 || len(cases) != 43 {
		t.Fatalf("source=%d migration=%d want43", len(source), len(cases))
	}
	for i, definition := range cases {
		t.Run(definition.ID, func(t *testing.T) {
			ordinal := i + 1
			if definition.ID != fmt.Sprintf("PG-MIG-REALSTATS-%03d", ordinal) || definition.SourceFile != "pkg/mysql/cost/cost_realdb_integration_test.go" || definition.Source != "TestEstimateCost_WithRealStats/"+source[i].name || definition.OriginalSQL != source[i].sql || !reflect.DeepEqual(definition.IndexColumns, source[i].columns) {
				t.Fatal("source ID/SQL/index contract was removed, reordered or substituted")
			}
			wantSQL := source[i].sql
			if ordinal == 29 || ordinal == 30 {
				wantSQL = strings.Replace(wantSQL, "HAVING cnt", "HAVING COUNT(*)", 1)
			}
			switch ordinal {
			case 31, 32, 33, 35, 36, 37:
				wantSQL += ", id"
			case 34:
				wantSQL = strings.Replace(wantSQL, "ORDER BY age LIMIT 100", "ORDER BY age, id LIMIT 100", 1)
			case 39, 40, 42, 43:
				wantSQL += ", city"
			}
			if definition.SQL != wantSQL || definition.Adaptation == "" || definition.Ordered != (ordinal >= 31) {
				t.Fatal("migration changed a source predicate, projection, constant or undeclared ordering")
			}
			statement, err := pgparser.Parse(definition.SQL)
			if err != nil {
				t.Fatal(err)
			}
			if statement.Kind != pgparser.StatementSelect || len(statement.QueryBlocks) != 1 || len(statement.DMLScopes) != 0 || len(statement.CTEDefinitions) != 0 || len(statement.Relations) != 1 {
				t.Fatalf("single-source SELECT shape changed: %+v", statement)
			}
			bound, err := pgparser.Bind(statement, []pgparser.RelationMetadata{{OID: 901, NamespaceOID: 90, Schema: "fixture", Name: "cost_test_users"}}, []string{"fixture"})
			if err != nil || len(bound.Relations) != 1 || bound.Relations[0].IsCTE || bound.Relations[0].OID != 901 || bound.Relations[0].NamespaceOID != 90 || bound.Relations[0].Reference.QueryBlockID != 0 {
				t.Fatalf("physical table/query block binding: %+v %v", bound, err)
			}
			groupKeys := 0
			if ordinal >= 24 && ordinal <= 30 || ordinal >= 38 {
				groupKeys = 1
			}
			if ordinal == 27 || ordinal == 41 {
				groupKeys = 2
			}
			if len(statement.GroupByTerms) != groupKeys {
				t.Fatalf("GROUP BY keys=%d want=%d", len(statement.GroupByTerms), groupKeys)
			}
			orderKeys := 0
			if ordinal >= 31 {
				orderKeys = 2
			}
			if ordinal == 35 || ordinal == 36 {
				orderKeys = 3
			}
			if ordinal == 38 {
				orderKeys = 1
			}
			if len(statement.OrderByTerms) != orderKeys {
				t.Fatalf("ORDER BY keys=%d want=%d", len(statement.OrderByTerms), orderKeys)
			}
			var nodes []string
			if groupKeys > 0 {
				nodes = append(nodes, "Aggregate")
			}
			if ordinal == 34 {
				nodes = append(nodes, "Limit")
			}
			if strings.Join(definition.NativeNodes, ",") != strings.Join(nodes, ",") {
				t.Fatalf("native relational operators=%v want=%v", definition.NativeNodes, nodes)
			}
		})
	}
}

func TestRealStatsIndependentOracleAnchors(t *testing.T) {
	cases := RealStatsMigrationCases()
	// Hand-counted from the cartesian seed, duplicate blocks, and three explicit
	// HAVING/NULL groups. These anchors do not call the oracle's predicate code.
	counts := []int{130, 904, 430, 3, 453, 93, 10, 401, 30, 1518, 1003, 730, 1203, 102, 1208, 1415, 1, 3384, 304, 150, 41, 1262, 606, 14, 102, 12, 45, 14, 10, 10, 3760, 3760, 304, 100, 3760, 3760, 1814, 14, 14, 12, 45, 14, 11}
	for i, definition := range cases {
		if len(definition.ExpectedRows) != counts[i] || counts[i] == 0 {
			t.Errorf("%s rows=%d want independent count=%d", definition.ID, len(definition.ExpectedRows), counts[i])
		}
		columns := 5
		if i+1 >= 24 && i+1 <= 30 || i+1 >= 38 {
			columns = 2
		}
		if i+1 == 27 || i+1 == 41 || i+1 == 42 {
			columns = 3
		}
		if i+1 == 28 {
			columns = 4
		}
		for _, row := range definition.ExpectedRows {
			if len(row) != columns {
				t.Fatalf("%s projection width=%d want%d", definition.ID, len(row), columns)
			}
		}
	}
	if got := cases[16].ExpectedRows; !reflect.DeepEqual(got, [][]string{{"4", "1", "Beijing", "0", "2024-01-01T00:00:00Z"}}) {
		t.Fatalf("single matching tuple=%v", got)
	}
	find := func(ordinal int, key string) []string {
		t.Helper()
		for _, row := range cases[ordinal-1].ExpectedRows {
			if row[0] == key {
				return row
			}
		}
		return nil
	}
	for _, anchor := range []struct {
		ordinal int
		key     string
		want    []string
	}{
		{24, "Beijing", []string{"Beijing", "304"}},
		{24, "Shanghai", []string{"Shanghai", "607"}},
		{24, DiversityNull, []string{DiversityNull, "3"}},
		{25, DiversityNull, []string{DiversityNull, "12"}},
		{25, "0", []string{"0", "334"}},
		{25, "25", []string{"25", "130"}},
		{28, "Beijing", []string{"Beijing", "50.0000000000000000", "100", "0"}},
		{28, "Shanghai", []string{"Shanghai", "75.0000000000000000", "100", "0"}},
		{28, "Guangzhou", []string{"Guangzhou", "25.0000000000000000", "100", "0"}},
		{28, "OnlyNull", []string{"OnlyNull", DiversityNull, DiversityNull, DiversityNull}},
		{29, "Boundary100", nil},
		{30, "Boundary10", nil},
		{30, "Shanghai", []string{"Shanghai", "453"}},
		{43, "Boundary100", []string{"Boundary100", "100"}},
	} {
		if got := find(anchor.ordinal, anchor.key); !reflect.DeepEqual(got, anchor.want) {
			t.Errorf("case%d %q=%v want%v", anchor.ordinal, anchor.key, got, anchor.want)
		}
	}
	page := cases[33].ExpectedRows
	if page[0][0] != "2" || page[99][0] != "3602" {
		t.Fatalf("LIMIT tie boundaries first=%v last=%v", page[0], page[99])
	}
	for _, row := range page {
		if row[1] != "0" || row[3] != "1" {
			t.Fatalf("LIMIT page did not stop inside the 111 equal-age peers: %v", row)
		}
	}
	for i := 0; i < 12; i++ {
		if cases[31].ExpectedRows[i][1] != DiversityNull || cases[30].ExpectedRows[3760-12+i][1] != DiversityNull {
			t.Fatal("PostgreSQL ASC/DESC default NULL ordering lost")
		}
	}
	if rows := cases[41].ExpectedRows; rows[0][0] != "OnlyNull" || rows[1][0] != "Boundary10" || rows[2][0] != "Shanghai" || rows[len(rows)-1][0] != "Guangzhou" {
		t.Fatalf("AVG NULL/descending/tie order=%v", rows)
	}
}

func TestRealStatsSeedAndIsolation(t *testing.T) {
	seed := realStatsMigrationSeed()
	if len(seed) != RealStatsMigrationSeedCount() || len(seed) != 3760 {
		t.Fatalf("seed rows=%d want3760", len(seed))
	}
	ages, statuses := map[int]bool{}, map[int]bool{}
	var nulls, duplicatePairs int
	seen := map[realStatsSeedRow]bool{}
	for i, row := range seed {
		if row.id != i+1 || row.city == DiversityNull {
			t.Fatal("invalid seed identity or NULL sentinel collision")
		}
		if row.ageNull {
			nulls++
		} else {
			ages[row.age] = true
		}
		if !row.statusNull {
			statuses[row.status] = true
		}
		row.id = 0
		if seen[row] {
			duplicatePairs++
		}
		seen[row] = true
	}
	if len(ages) != 101 || !ages[0] || !ages[100] || len(statuses) != 3 || nulls != 12 || duplicatePairs == 0 {
		t.Fatalf("seed dimensions ages=%d statuses=%d nulls=%d duplicates=%d", len(ages), len(statuses), nulls, duplicatePairs)
	}
	inserted := 0
	for i, sql := range RealStatsMigrationSetupSQL() {
		parsed, err := pgquery.Parse(sql)
		if err != nil || len(parsed.GetStmts()) != 1 || strings.Contains(sql, DiversityNull) {
			t.Fatalf("invalid setup statement %d: %v", i, err)
		}
		if i == 0 {
			create := parsed.Stmts[0].Stmt.GetCreateStmt()
			if create == nil || create.Relation.Relname != "cost_test_users" || create.Relation.Schemaname != "" || len(create.TableElts) != 5 {
				t.Fatal("setup must create only the original five-column table in caller schema")
			}
			continue
		}
		insert := parsed.Stmts[0].Stmt.GetInsertStmt()
		if insert == nil || insert.Relation.Relname != "cost_test_users" || insert.Relation.Schemaname != "" || len(insert.Cols) != 5 {
			t.Fatal("setup escaped its controlled INSERT target")
		}
		values := insert.SelectStmt.GetSelectStmt().ValuesLists
		inserted += len(values)
		for _, values := range values {
			if len(values.GetList().Items) != 5 {
				t.Fatal("setup row width differs from original table")
			}
		}
	}
	if inserted != 3760 {
		t.Fatalf("setup inserted=%d want3760", inserted)
	}
	first, second := RealStatsMigrationCases(), RealStatsMigrationCases()
	first[0].ExpectedRows[0][0] = "changed"
	first[0].IndexColumns[0] = "changed"
	first[23].NativeNodes[0] = "changed"
	if second[0].ExpectedRows[0][0] == "changed" || second[0].IndexColumns[0] != "age" || second[23].NativeNodes[0] != "Aggregate" || !reflect.DeepEqual(second, RealStatsMigrationCases()) {
		t.Fatal("corpus returns shared mutable slices or unstable oracle order")
	}
}

type realStatsSourceCase struct {
	name, sql string
	columns   []string
}

func realStatsSourceCases(t *testing.T) []realStatsSourceCase {
	t.Helper()
	file, err := goparser.ParseFile(token.NewFileSet(), filepath.Join("..", "..", "pkg", "mysql", "cost", "cost_realdb_integration_test.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var result []realStatsSourceCase
	for _, declaration := range file.Decls {
		fn, ok := declaration.(*goast.FuncDecl)
		if !ok || fn.Name.Name != "TestEstimateCost_WithRealStats" {
			continue
		}
		goast.Inspect(fn.Body, func(node goast.Node) bool {
			assignment, ok := node.(*goast.AssignStmt)
			if !ok || len(assignment.Lhs) != 1 || len(assignment.Rhs) != 1 {
				return true
			}
			name, ok := assignment.Lhs[0].(*goast.Ident)
			if !ok || name.Name != "testCases" {
				return true
			}
			array, ok := assignment.Rhs[0].(*goast.CompositeLit)
			if !ok {
				t.Fatal("source testCases is no longer a literal table")
			}
			unquote := func(expression goast.Expr) string {
				t.Helper()
				literal, ok := expression.(*goast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					t.Fatal("source SQL must be a reviewed string literal")
				}
				value, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatal(err)
				}
				return value
			}
			for _, element := range array.Elts {
				entry := realStatsSourceCase{}
				for _, property := range element.(*goast.CompositeLit).Elts {
					kv := property.(*goast.KeyValueExpr)
					switch kv.Key.(*goast.Ident).Name {
					case "name":
						entry.name = unquote(kv.Value)
					case "query":
						entry.sql = unquote(kv.Value)
					case "indexColumns":
						for _, column := range kv.Value.(*goast.CompositeLit).Elts {
							entry.columns = append(entry.columns, unquote(column))
						}
					}
				}
				result = append(result, entry)
			}
			return false
		})
	}
	return result
}

func TestRealStatsSQLLedger(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "tests", "postgresql", "source_coverage", "sql_cases", "realstats.json"))
	if err != nil {
		t.Fatal(err)
	}
	var ledger []struct {
		SourceFile     string              `json:"source_file"`
		SourceID       string              `json:"source_id"`
		PGCaseID       string              `json:"pg_case_id"`
		Scope          string              `json:"scope"`
		Classification string              `json:"classification"`
		Reason         string              `json:"reason"`
		PGTests        []migrationEvidence `json:"pg_tests"`
	}
	// Keep the SQL and native plan evidence separate from the parent model calibration.
	if err := json.Unmarshal(data, &ledger); err != nil {
		t.Fatal(err)
	}
	cases := RealStatsMigrationCases()
	if len(ledger) != len(cases) {
		t.Fatal("SQL ledger omitted source rows")
	}
	expectedEvidence := []migrationEvidence{
		{File: "internal/postgresqltestworkload/realstats_oracle_test.go", Test: "TestRealStatsSourceAndAST"},
		{File: "tests/postgresql/realstats_integration_test.go", Test: "TestRealStatsNativeSemantics"},
	}
	for i, entry := range ledger {
		if entry.SourceFile != cases[i].SourceFile || entry.SourceID != cases[i].Source || entry.PGCaseID != cases[i].ID || entry.Scope != "SQL_SEMANTICS_AND_NATIVE_STRUCTURE" || entry.Classification != "ported" {
			t.Fatalf("invalid native SQL classification: %+v", entry)
		}
		if strings.TrimSpace(entry.Reason) == "" || len(entry.PGTests) != len(expectedEvidence) {
			t.Fatal("missing native SQL scope evidence")
		}
		for j, evidence := range entry.PGTests {
			if evidence.File != expectedEvidence[j].File || evidence.Test != expectedEvidence[j].Test+"/"+entry.PGCaseID || evidence.Assertion == "" || !migrationTestFunctions(t, filepath.Join("..", "..", evidence.File))[strings.Split(evidence.Test, "/")[0]] {
				t.Fatalf("missing SQL evidence: %+v", evidence)
			}
		}
	}
	parentData, err := os.ReadFile(filepath.Join("..", "..", "tests", "postgresql", "source_coverage", "cost_planbench.json"))
	if err != nil {
		t.Fatal(err)
	}
	var parents []migrationEntry
	if err := json.Unmarshal(parentData, &parents); err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, parent := range parents {
		if parent.SourceFile != cases[0].SourceFile || parent.SourceID != "TestEstimateCost_WithRealStats" {
			continue
		}
		found++
		if parent.Classification != "out_of_scope" || parent.ScopeBoundary != "internal_cost_model" || len(parent.PGTests) != len(expectedEvidence) {
			t.Fatalf("parent must retain native evidence and exclude internal calibration: %+v", parent)
		}
		for i, evidence := range parent.PGTests {
			if evidence.File != expectedEvidence[i].File || evidence.Test != expectedEvidence[i].Test || evidence.Assertion == "" {
				t.Fatalf("missing parent SQL evidence: %+v", evidence)
			}
		}
	}
	if found != 1 {
		t.Fatalf("parent calibration inventory occurrences=%d want=1", found)
	}
}
