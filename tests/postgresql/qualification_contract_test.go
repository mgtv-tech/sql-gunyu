package postgresql_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	pgoptimizer "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
	pgparser "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

type qualificationMigrationCase struct {
	id, sql string
	indexes []pgoptimizer.CandidateDesign
}

// Exercise the source's 13 SQL and index definitions with the PostgreSQL binder and renderer.
func qualificationMigrationCases() []qualificationMigrationCase {
	index := func(table, name string, columns ...string) pgoptimizer.CandidateDesign {
		result := pgoptimizer.CandidateDesign{Name: name, Schema: "fixture", Table: table, AccessMethod: pgoptimizer.AccessMethodBTree}
		for _, column := range columns {
			result.Keys = append(result.Keys, pgoptimizer.IndexColumn{Name: column})
		}
		return result
	}
	branchA := "SELECT o.id FROM p3d_orders o JOIN p3d_items i ON i.sku_id=o.user_id WHERE o.note LIKE 'prefix-a%' AND o.amount>15 AND i.price>=10 AND i.price<22"
	branchB := "SELECT o.id FROM p3d_orders o JOIN p3d_items i ON i.sku_id=o.user_id WHERE o.note LIKE 'prefix-b%' AND o.amount BETWEEN 40 AND 90 AND i.qty=5 AND i.price<18"
	union := "SELECT COUNT(*) FROM (" + branchA + " UNION " + branchB + ") u"
	complement := "SELECT id FROM p3d_items WHERE sku_id=42 UNION SELECT id FROM p3d_items WHERE price=7"
	return []qualificationMigrationCase{
		{"low_ndv_covering", "SELECT status FROM p3d_orders WHERE status=1", []pgoptimizer.CandidateDesign{index("p3d_orders", "p3d_status", "status")}},
		{"high_ndv_unhelpful", "SELECT note FROM p3d_orders WHERE serial_no>=1", []pgoptimizer.CandidateDesign{index("p3d_orders", "p3d_serial", "serial_no")}},
		{"skew_noncovering", "SELECT note FROM p3d_orders WHERE status=0", []pgoptimizer.CandidateDesign{index("p3d_orders", "p3d_status", "status")}},
		{"skew_covering", "SELECT note FROM p3d_orders WHERE status=0", []pgoptimizer.CandidateDesign{index("p3d_orders", "p3d_status_note", "status", "note")}},
		{"join_branch_a", branchA, []pgoptimizer.CandidateDesign{index("p3d_items", "p3d_price", "price")}},
		{"join_branch_b", branchB, []pgoptimizer.CandidateDesign{index("p3d_items", "p3d_sku", "sku_id")}},
		{"union_sku", union, []pgoptimizer.CandidateDesign{index("p3d_items", "p3d_sku", "sku_id")}},
		{"union_price", union, []pgoptimizer.CandidateDesign{index("p3d_items", "p3d_price", "price")}},
		{"union_both", union, []pgoptimizer.CandidateDesign{index("p3d_items", "p3d_sku", "sku_id"), index("p3d_items", "p3d_price", "price")}},
		{"union_composite", union, []pgoptimizer.CandidateDesign{index("p3d_items", "p3d_sku_price_qty", "sku_id", "price", "qty")}},
		{"complement_sku", complement, []pgoptimizer.CandidateDesign{index("p3d_items", "p3d_sku", "sku_id")}},
		{"complement_price", complement, []pgoptimizer.CandidateDesign{index("p3d_items", "p3d_price", "price")}},
		{"complement_both", complement, []pgoptimizer.CandidateDesign{index("p3d_items", "p3d_sku", "sku_id"), index("p3d_items", "p3d_price", "price")}},
	}
}

func TestSQLDiversityQualificationDesignContracts(t *testing.T) {
	root := filepath.Join("..", "mysql", "mysqlplanbench")
	source, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, "qualification_contract_test.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	ast.Inspect(source, func(node ast.Node) bool {
		declaration, ok := node.(*ast.ValueSpec)
		if !ok || len(declaration.Names) != 1 || declaration.Names[0].Name != "qualificationDesignIDs" || len(declaration.Values) != 1 {
			return true
		}
		literal, ok := declaration.Values[0].(*ast.CompositeLit)
		if !ok {
			t.Fatal("source qualification IDs no longer form an explicit map")
		}
		for _, element := range literal.Elts {
			pair := element.(*ast.KeyValueExpr)
			key, keyErr := strconv.Unquote(pair.Key.(*ast.BasicLit).Value)
			value, valueErr := strconv.Unquote(pair.Value.(*ast.BasicLit).Value)
			if keyErr != nil || valueErr != nil || value == "" || ids[key] != "" {
				t.Fatal("source qualification ID is invalid or duplicated")
			}
			ids[key] = value
		}
		return false
	})
	definitions := qualificationMigrationCases()
	sourceSQL, sourceIndexes := qualificationMigrationSourceDefinitions(t, filepath.Join(root, "qualification_fixture_test.go"))
	if len(definitions) != 13 || len(ids) != 13 {
		t.Fatal("source 13-design inventory changed")
	}
	seen := map[string]bool{}
	for _, definition := range definitions {
		id := ids[definition.id]
		if id == "" || seen[id] {
			t.Fatalf("source stable design ID missing/duplicated for %s", definition.id)
		}
		seen[id] = true
		t.Run(id, func(t *testing.T) {
			if !sourceSQL[definition.sql] {
				t.Fatal("migrated SQL no longer matches a source qualification definition")
			}
			statement, err := pgparser.Parse(definition.sql)
			if err != nil || statement.Kind != pgparser.StatementSelect || len(definition.indexes) == 0 || len(definition.indexes) > 2 {
				t.Fatalf("invalid source SQL/design bounds: %v", err)
			}
			bound, err := pgparser.Bind(statement, []pgparser.RelationMetadata{{OID: 1, Schema: "fixture", Name: "p3d_orders"}, {OID: 2, Schema: "fixture", Name: "p3d_items"}}, []string{"fixture"})
			if err != nil {
				t.Fatal(err)
			}
			physical := 1
			if strings.HasPrefix(definition.id, "join_") || strings.HasPrefix(definition.id, "complement_") {
				physical = 2
			} else if strings.HasPrefix(definition.id, "union_") {
				physical = 4
			}
			if len(bound.Relations) != physical {
				t.Fatalf("source physical occurrences=%d want=%d", len(bound.Relations), physical)
			}
			for _, design := range definition.indexes {
				var columns []string
				for _, key := range design.Keys {
					columns = append(columns, key.Name)
				}
				if !sourceIndexes[design.Table+"/"+design.Name+"/"+strings.Join(columns, ",")] {
					t.Fatalf("migrated index no longer matches the source key order: %#v", design)
				}
				if _, err := pgoptimizer.RenderCreateIndex(design); err != nil {
					t.Fatalf("source index definition is not valid PG DDL: %v", err)
				}
			}
		})
	}
	for _, table := range []string{"p3d_orders", "p3d_items"} {
		var values []string
		for id := 1; id <= 200; id++ {
			if table == "p3d_items" {
				values = append(values, fmt.Sprintf("(%d,%d,%d,%d)", id, id%300, (id/7)%50, id%5+1))
				continue
			}
			status, prefix := 0, "prefix-a"
			if id%20 == 0 {
				status = 1
			}
			if id%3 == 0 {
				prefix = "prefix-b"
			}
			note := fmt.Sprintf("'%s-%04d'", prefix, id)
			if id%97 == 0 {
				note = "NULL"
			}
			values = append(values, fmt.Sprintf("(%d,%d,%d,%d,%d,%s)", id, id%200, status, id, id%100, note))
		}
		statement, err := pgparser.Parse("INSERT INTO " + table + " VALUES " + strings.Join(values, ","))
		if err != nil || statement.Kind != pgparser.StatementInsert || len(statement.InsertRowValueCounts) != 200 {
			t.Fatalf("source 200-row fixture insert for %s lost structure: %v", table, err)
		}
	}
}

func qualificationMigrationSourceDefinitions(t *testing.T, path string) (map[string]bool, map[string]bool) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	constants := map[string]string{}
	literal := func(expression ast.Expr) (string, bool) {
		value, ok := expression.(*ast.BasicLit)
		if !ok || value.Kind != token.STRING {
			return "", false
		}
		text, err := strconv.Unquote(value.Value)
		return text, err == nil
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch item := node.(type) {
		case *ast.ValueSpec:
			if len(item.Names) == 1 && len(item.Values) == 1 {
				if value, ok := literal(item.Values[0]); ok {
					constants[item.Names[0].Name] = value
				}
			}
		case *ast.AssignStmt:
			if len(item.Lhs) == 1 && len(item.Rhs) == 1 {
				name, isName := item.Lhs[0].(*ast.Ident)
				if value, ok := literal(item.Rhs[0]); ok && isName {
					constants[name.Name] = value
				}
			}
		}
		return true
	})
	var evaluate func(ast.Expr) (string, bool)
	evaluate = func(expression ast.Expr) (string, bool) {
		if value, ok := literal(expression); ok {
			return value, true
		}
		switch item := expression.(type) {
		case *ast.Ident:
			value, ok := constants[item.Name]
			return value, ok
		case *ast.BinaryExpr:
			left, leftOK := evaluate(item.X)
			right, rightOK := evaluate(item.Y)
			return left + right, item.Op == token.ADD && leftOK && rightOK
		}
		return "", false
	}
	sql, indexes := map[string]bool{}, map[string]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		switch item := node.(type) {
		case *ast.KeyValueExpr:
			key, ok := item.Key.(*ast.Ident)
			if ok && key.Name == "SQL" {
				if value, ok := evaluate(item.Value); ok {
					sql[value] = true
				}
			}
		case *ast.CallExpr:
			name, ok := item.Fun.(*ast.Ident)
			if !ok || name.Name != "index" || len(item.Args) < 3 {
				break
			}
			var parts []string
			for _, argument := range item.Args {
				value, ok := evaluate(argument)
				if !ok {
					t.Fatal("source candidate index is no longer explicitly reviewable")
				}
				parts = append(parts, value)
			}
			indexes[parts[0]+"/"+parts[1]+"/"+strings.Join(parts[2:], ",")] = true
		}
		return true
	})
	return sql, indexes
}
