package explain

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/stretchr/testify/require"
)

func TestPushdownKeepsSelfJoinPredicatesOnTheirOwnTableReference(t *testing.T) {
	const query = `SELECT p.id, v.id FROM events p JOIN events v
		ON v.tenant_id = p.tenant_id AND v.user_id = p.user_id
		WHERE p.event_type = 'purchase' AND v.occurred_at >= '2026-01-01' AND ABS(v.user_id) > 0`
	provider := newMockColumnProvider()
	provider.tables["events"] = []string{"id", "tenant_id", "user_id", "event_type", "occurred_at"}
	root, err := NewVirtualTableBuilder().WithColumnProvider(provider).BuildVirtualTable(parseSQLForTest(t, query))
	require.NoError(t, err)
	tables := root.AllPhysicalTables()
	require.Len(t, tables, 2)
	for _, table := range tables {
		alias := table.GetAsNameL()
		t.Run(alias, func(t *testing.T) {
			column, code, residuals := "event_type", OpConditionCodeEq, 0
			if alias == "v" {
				column, code, residuals = "occurred_at", OpConditionCodeRange, 1
			}
			require.NotNil(t, table.WhereDNF)
			require.Len(t, table.WhereDNF.Conjuncts, 1)
			conj := table.WhereDNF.Conjuncts[0]
			require.Len(t, conj.OpConditions.Data(), 1)
			condition := conj.OpConditions.Data()[0]
			require.Equal(t, column, condition.ColumnL)
			require.Equal(t, code, condition.Code)
			require.Len(t, conj.OtherConditions.Data(), residuals)
			require.Len(t, conj.Conditions, 1+residuals)
			for _, expr := range conj.Conditions {
				for _, ref := range extractColumnsFromExprCustom(expr) {
					require.NotNil(t, ref.CachedTableRef)
					require.Same(t, table.TableName, ref.CachedTableRef.Source.(*parser.TableName))
				}
			}
		})
	}
}

func TestPushdownKeepsCompleteDisjunction(t *testing.T) {
	for _, tc := range []struct {
		name, predicate string
		local           bool
	}{
		{"cross_relation_or", "u.age = 25 OR o.amount > 10", false},
		{"common_local_conjunct", "(u.age = 25 AND o.amount > 10) OR (u.age = 30 AND o.amount < 5)", true},
		{"nested_cross_relation_or", "(u.age = 25 AND o.amount > 10) OR o.amount < 5", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stmt := parseSQLForTest(t, "SELECT u.id FROM users u JOIN orders o ON o.user_id = u.id WHERE "+tc.predicate)
			root, err := NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
			require.NoError(t, err)
			for _, table := range root.AllPhysicalTables() {
				if table.GetAsNameL() != "u" {
					continue
				}
				if tc.local {
					require.NotNil(t, table.WhereDNF)
					require.Len(t, table.WhereDNF.Conjuncts, 2)
				} else {
					require.Nil(t, table.WhereDNF, "an empty projected OR arm is TRUE, not removable")
				}
			}
		})
	}
}

func TestPushdownFollowsDerivedColumnToItsOwnSource(t *testing.T) {
	const query = `SELECT a.id, b.id
		FROM (SELECT u.id, u.age AS user_age FROM users u) a
		JOIN (SELECT u.id, u.age AS user_age FROM users u) b ON a.id = b.id
		WHERE b.user_age = 25`
	stmt := parseSQLForTest(t, query).(*parser.SelectStmt)
	root, err := NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
	require.NoError(t, err)
	reference := stmt.Where.(*parser.BinaryOperationExpr).L.(*parser.ColumnNameExpr).Name.RealItem().CachedTableRef
	require.NotNil(t, reference)
	tables := root.AllPhysicalTables()
	require.Len(t, tables, 2)
	require.NotEqual(t, tables[0].QueryBlockID, tables[1].QueryBlockID)
	for _, table := range tables {
		require.Equal(t, "u", table.GetAsNameL())
		if table.TableName != reference.Source {
			require.Nil(t, table.WhereDNF)
			continue
		}
		require.NotNil(t, table.WhereDNF)
		require.Len(t, table.WhereDNF.Conjuncts, 1)
		conditions := table.WhereDNF.Conjuncts[0].OpConditions.Data()
		require.Len(t, conditions, 1)
		require.Equal(t, "age", conditions[0].ColumnL)
		require.Equal(t, OpConditionCodeEq, conditions[0].Code)
	}
}

func TestPushdownPreservesOverflow(t *testing.T) {
	root, err := NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(
		parseSQLForTest(t, "SELECT u.id FROM users u JOIN orders o ON o.user_id = u.id WHERE u.age = 25"))
	require.NoError(t, err)
	root.WhereDNF.Overflow = true
	checker := NewPushdownChecker()
	for _, table := range root.AllPhysicalTables() {
		if table.GetAsNameL() != "u" {
			continue
		}
		pushed := checker.buildPushedDNFForChild(table, root.WhereDNF, false)
		require.NotNil(t, pushed)
		require.True(t, pushed.Overflow, "partial predicates must never become complete access evidence")
		merged := checker.mergeDNFWithAnd(table.WhereDNF, pushed)
		require.True(t, merged.Overflow)
	}
}
func TestOuterJoinAndOccurrenceDependencies(t *testing.T) {
	for _, predicate := range []string{"o.amount IS NULL", "o.amount <=> NULL", "o.amount > 10 OR u.age = 25"} {
		root, err := NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(
			parseSQLForTest(t, "SELECT u.id FROM users u LEFT JOIN orders o ON o.user_id = u.id WHERE "+predicate))
		require.NoError(t, err)
		for _, table := range root.AllPhysicalTables() {
			if table.GetAsNameL() != "o" {
				continue
			}
			require.Nil(t, table.WhereDNF, "nullable-side disjunction must not become a mandatory scan predicate")
			require.True(t, table.AllColumns.Contains("amount"), "a retained residual still requires its input column")
			require.True(t, table.AllColumns.Contains("user_id"))
			require.False(t, table.AllColumns.Contains("age"), "foreign dependencies must not leak into this occurrence")
		}
	}
	root, err := NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(
		parseSQLForTest(t, "SELECT a.age FROM users a JOIN users b ON a.id = b.id WHERE b.city = 'x'"))
	require.NoError(t, err)
	for _, table := range root.AllPhysicalTables() {
		switch table.GetAsNameL() {
		case "a":
			require.True(t, table.AllColumns.Contains("age"))
			require.False(t, table.AllColumns.Contains("city"))
		case "b":
			require.True(t, table.AllColumns.Contains("city"))
			require.False(t, table.AllColumns.Contains("age"))
		}
	}
}

func TestPushdownInnerJoinOnKeepsScanLocalFilters(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		want      map[string]map[string]any
	}{
		{
			name: "local_filters_and_where",
			sql: `SELECT a.id, b.id FROM users a JOIN users b
				ON b.id = a.id AND b.age < a.age AND 18 <= a.age AND (b.age = 25)
				WHERE a.city = 'x' AND b.city = 'y'`,
			want: map[string]map[string]any{
				"a": {"age": int64(18), "city": "x"},
				"b": {"age": int64(25), "city": "y"},
			},
		},
		{
			name: "cross_occurrence_or",
			sql:  `SELECT a.id FROM users a JOIN users b ON b.id = a.id AND (a.age = 18 OR b.age = 25)`,
		},
		{
			name: "unknown_operands",
			sql:  `SELECT a.id FROM users a JOIN users b ON b.id = a.id AND a.age = ? AND b.age = NULL`,
		},
		{
			name: "ambiguous_unqualified_column",
			sql:  `SELECT a.id FROM users a JOIN users b ON b.id = a.id AND age = 25`,
		},
		{
			name: "left_join",
			sql:  `SELECT a.id FROM users a LEFT JOIN users b ON b.id = a.id AND a.age = 18 AND b.age = 25`,
		},
		{
			name: "right_join",
			sql:  `SELECT a.id FROM users a RIGHT JOIN users b ON b.id = a.id AND a.age = 18 AND b.age = 25`,
		},
		{
			name: "mixed_join_tree",
			sql: `SELECT a.id FROM (users a JOIN users b ON b.id = a.id AND b.age = 25)
				LEFT JOIN orders o ON o.user_id = a.id`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, err := NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(parseSQLForTest(t, tc.sql))
			require.NoError(t, err)
			for _, table := range root.AllPhysicalTables() {
				alias := table.GetAsNameL()
				want := tc.want[alias]
				if len(want) == 0 {
					require.Nil(t, table.WhereDNF, "unexpected local filter for %s", alias)
					continue
				}
				require.NotNil(t, table.WhereDNF, "missing local filters for %s", alias)
				require.Len(t, table.WhereDNF.Conjuncts, 1)
				conj := table.WhereDNF.Conjuncts[0]
				require.Len(t, conj.OpConditions.Data(), len(want))
				require.Len(t, conj.Conditions, len(want))
				for _, condition := range conj.OpConditions.Data() {
					require.Equal(t, want[condition.ColumnL], condition.Value, "alias %s column %s", alias, condition.ColumnL)
					cols := extractColumnsFromExprCustom(condition.Expr)
					require.Len(t, cols, 1)
					require.Equal(t, alias, cols[0].OriginalTable().L)
				}
			}
		})
	}
}
