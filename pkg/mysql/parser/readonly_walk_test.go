package parser

import (
	"sync"
	"testing"
)

func parseCustomResultSet(t *testing.T, sqlText string) ResultSetNode {
	t.Helper()
	tidbStmt, err := ParseOneStmt(sqlText)
	if err != nil {
		t.Fatalf("parse SQL %q: %v", sqlText, err)
	}
	rs, ok := ConvertTiDBStmtToCustom(tidbStmt).(ResultSetNode)
	if !ok {
		t.Fatalf("converted statement %T does not implement ResultSetNode", tidbStmt)
	}
	return rs
}

func TestWalkReadOnlyCoversWindowsDerivedCTEsAndSetOps(t *testing.T) {
	t.Run("window function arguments partition and order", func(t *testing.T) {
		rs := parseCustomResultSet(t,
			"SELECT a.id FROM t1 a WHERE EXISTS (SELECT SUM(a.amount) OVER (PARTITION BY a.dept ORDER BY b.created_at) FROM t2 b)")
		stmt := rs.(*SelectStmt)
		var localCols, nestedCols []string
		WalkExprColumnsScopedReadOnly(stmt.Where, func(col *ColumnName, nested bool) {
			name := col.Table.L + "." + col.Name.L
			if nested {
				nestedCols = append(nestedCols, name)
			} else {
				localCols = append(localCols, name)
			}
		})
		if len(localCols) != 0 {
			t.Fatalf("localCols = %v, want empty", localCols)
		}
		want := []string{"a.amount", "a.dept", "b.created_at"}
		if len(nestedCols) != len(want) {
			t.Fatalf("nestedCols = %v, want %v", nestedCols, want)
		}
		for i := range want {
			if nestedCols[i] != want[i] {
				t.Fatalf("nestedCols[%d] = %q, want %q (all=%v)", i, nestedCols[i], want[i], nestedCols)
			}
		}
	})

	t.Run("derived table in FROM and CTE and UNION ORDER BY", func(t *testing.T) {
		rs := parseCustomResultSet(t,
			"WITH c AS (SELECT x.k FROM t_cte x) SELECT d.id FROM (SELECT s.id FROM t_sub s WHERE s.flag = 1) d JOIN t_join j ON j.id = d.id")
		var cols []string
		WalkResultSetColumnsReadOnly(rs, func(col *ColumnName) {
			cols = append(cols, col.Table.L+"."+col.Name.L)
		})
		for _, want := range []string{"x.k", "d.id", "s.id", "s.flag", "j.id"} {
			found := false
			for _, got := range cols {
				if got == want {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("missing column %q in walked columns %v", want, cols)
			}
		}

		unionRS := parseCustomResultSet(t, "SELECT u1.a FROM t1 u1 UNION ALL SELECT u2.b FROM t2 u2 ORDER BY a")
		var unionCols []string
		WalkResultSetColumnsReadOnly(unionRS, func(col *ColumnName) {
			unionCols = append(unionCols, col.Name.L)
		})
		if len(unionCols) != 3 || unionCols[0] != "a" || unionCols[1] != "b" || unionCols[2] != "a" {
			t.Fatalf("unionCols = %v, want [a b a]", unionCols)
		}
	})

	t.Run("scoped walk distinguishes current block and nested subquery", func(t *testing.T) {
		rs := parseCustomResultSet(t,
			"SELECT o.id FROM orders o WHERE o.status = 1 AND EXISTS (SELECT 1 FROM items i WHERE i.order_id = o.id AND sku_id = 9)")
		stmt := rs.(*SelectStmt)
		var local, nested []string
		WalkExprColumnsScopedReadOnly(stmt.Where, func(col *ColumnName, inNested bool) {
			if inNested {
				nested = append(nested, col.Name.L)
			} else {
				local = append(local, col.Name.L)
			}
		})
		if len(local) != 1 || local[0] != "status" {
			t.Fatalf("local = %v, want [status]", local)
		}
		if len(nested) != 3 || nested[0] != "order_id" || nested[1] != "id" || nested[2] != "sku_id" {
			t.Fatalf("nested = %v, want [order_id id sku_id]", nested)
		}
	})

	t.Run("IN value list with nil Sel does not panic", func(t *testing.T) {
		rs := parseCustomResultSet(t, "SELECT a.id FROM t1 a WHERE a.x IN (1, 2, a.y)")
		stmt := rs.(*SelectStmt)
		var cols []string
		WalkExprColumnsReadOnly(stmt.Where, func(col *ColumnName) {
			cols = append(cols, col.Name.L)
		})
		if len(cols) != 2 || cols[0] != "x" || cols[1] != "y" {
			t.Fatalf("cols = %v, want [x y]", cols)
		}
	})

	t.Run("CaseExpr preserves source order Value then WhenClauses then ElseClause", func(t *testing.T) {
		rs := parseCustomResultSet(t,
			"SELECT CASE t.v WHEN t.w1 THEN t.r1 WHEN t.w2 THEN t.r2 ELSE t.e END FROM tbl t")
		stmt := rs.(*SelectStmt)
		var cols []string
		WalkExprColumnsReadOnly(stmt.Fields.Fields[0].Expr, func(col *ColumnName) {
			cols = append(cols, col.Name.L)
		})
		want := []string{"v", "w1", "r1", "w2", "r2", "e"}
		if len(cols) != len(want) {
			t.Fatalf("CaseExpr cols = %v, want %v", cols, want)
		}
		for i := range want {
			if cols[i] != want[i] {
				t.Fatalf("CaseExpr cols[%d] = %q, want %q (all=%v)", i, cols[i], want[i], cols)
			}
		}
	})

	t.Run("ValuesExpr and DefaultExpr columns are visited", func(t *testing.T) {
		expr := &BinaryOperationExpr{
			Op: OpPlus,
			L:  NewValuesExpr(NewColumnNameExpr(NewColumnName("", "t", "val_col"))),
			R:  NewDefaultExpr(NewColumnName("", "t", "def_col")),
		}
		var cols []string
		WalkExprColumnsReadOnly(expr, func(col *ColumnName) {
			cols = append(cols, col.Name.L)
		})
		want := []string{"val_col", "def_col"}
		if len(cols) != len(want) || cols[0] != want[0] || cols[1] != want[1] {
			t.Fatalf("ValuesExpr/DefaultExpr cols = %v, want %v", cols, want)
		}
	})

	t.Run("SelectStmt and SetOprStmt Limit expressions are visited", func(t *testing.T) {
		sel := parseCustomResultSet(t, "SELECT t.a FROM tbl t LIMIT 10 OFFSET 5").(*SelectStmt)
		sel.Limit = &Limit{
			Count:  NewColumnNameExpr(NewColumnName("", "t", "lim_cnt")),
			Offset: NewColumnNameExpr(NewColumnName("", "t", "lim_off")),
		}
		var selCols []string
		WalkResultSetColumnsReadOnly(sel, func(col *ColumnName) {
			selCols = append(selCols, col.Name.L)
		})
		wantSel := []string{"a", "lim_cnt", "lim_off"}
		if len(selCols) != len(wantSel) || selCols[0] != wantSel[0] || selCols[1] != wantSel[1] || selCols[2] != wantSel[2] {
			t.Fatalf("SelectStmt Limit cols = %v, want %v", selCols, wantSel)
		}

		setOpr := parseCustomResultSet(t, "SELECT t1.a FROM tbl1 t1 UNION ALL SELECT t2.b FROM tbl2 t2 LIMIT 10").(*SetOprStmt)
		setOpr.Limit = &Limit{
			Count:  NewColumnNameExpr(NewColumnName("", "", "union_cnt")),
			Offset: NewColumnNameExpr(NewColumnName("", "", "union_off")),
		}
		var unionCols []string
		WalkResultSetColumnsReadOnly(setOpr, func(col *ColumnName) {
			unionCols = append(unionCols, col.Name.L)
		})
		wantUnion := []string{"a", "b", "union_cnt", "union_off"}
		if len(unionCols) != len(wantUnion) {
			t.Fatalf("SetOprStmt Limit cols = %v, want %v", unionCols, wantUnion)
		}
		for i := range wantUnion {
			if unionCols[i] != wantUnion[i] {
				t.Fatalf("SetOprStmt Limit cols[%d] = %q, want %q (all=%v)", i, unionCols[i], wantUnion[i], unionCols)
			}
		}
	})

	t.Run("TableSource SubqueryExpr and direct Join/TableSource/SubqueryExpr are visited", func(t *testing.T) {
		inner := parseCustomResultSet(t, "SELECT d.x FROM t_inner d WHERE d.y = 1").(*SelectStmt)
		subExpr := &SubqueryExpr{Query: inner}
		ts := &TableSource{Source: subExpr}
		join := &Join{
			Left:  ts,
			Right: &TableSource{Source: &TableName{Name: NewCIStr("t_outer")}},
			On:    &OnCondition{Expr: &BinaryOperationExpr{Op: OpEQ, L: NewColumnNameExpr(NewColumnName("", "d", "x")), R: NewColumnNameExpr(NewColumnName("", "t_outer", "id"))}},
		}

		var fromSub []string
		WalkResultSetColumnsReadOnly(subExpr, func(col *ColumnName) { fromSub = append(fromSub, col.Name.L) })
		if len(fromSub) != 2 || fromSub[0] != "x" || fromSub[1] != "y" {
			t.Fatalf("direct SubqueryExpr cols = %v, want [x y]", fromSub)
		}

		var fromTS []string
		WalkResultSetColumnsReadOnly(ts, func(col *ColumnName) { fromTS = append(fromTS, col.Name.L) })
		if len(fromTS) != 2 || fromTS[0] != "x" || fromTS[1] != "y" {
			t.Fatalf("direct TableSource(SubqueryExpr) cols = %v, want [x y]", fromTS)
		}

		var fromJoin []string
		WalkResultSetColumnsReadOnly(join, func(col *ColumnName) { fromJoin = append(fromJoin, col.Name.L) })
		wantJoin := []string{"x", "y", "x", "id"}
		if len(fromJoin) != len(wantJoin) {
			t.Fatalf("direct Join cols = %v, want %v", fromJoin, wantJoin)
		}
		for i := range wantJoin {
			if fromJoin[i] != wantJoin[i] {
				t.Fatalf("direct Join cols[%d] = %q, want %q (all=%v)", i, fromJoin[i], wantJoin[i], fromJoin)
			}
		}
	})

	t.Run("concurrent read-only traversal is race-free", func(t *testing.T) {
		rs := parseCustomResultSet(t,
			"SELECT a.id FROM t1 a WHERE a.x = 1 AND EXISTS (SELECT SUM(a.y) OVER (PARTITION BY a.z) FROM t2 b WHERE b.id = a.id)")
		var wg sync.WaitGroup
		for range 16 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				count := 0
				WalkResultSetColumnsReadOnly(rs, func(*ColumnName) { count++ })
				if count != 6 {
					t.Errorf("column count = %d, want 6", count)
				}
			}()
		}
		wg.Wait()
	})
}
