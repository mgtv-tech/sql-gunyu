package explain

import (
	"testing"

	"github.com/stretchr/testify/require"
)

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
