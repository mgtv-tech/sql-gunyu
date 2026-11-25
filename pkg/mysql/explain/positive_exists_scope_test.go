package explain

import (
	"testing"
)

func buildVTableForScopeTest(t *testing.T, sql string) *VirtualTable {
	t.Helper()
	stmt := parseSQLForTest(t, sql)
	vt, err := NewVirtualTableBuilder().BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build virtual table for %q failed: %v", sql, err)
	}
	return vt
}

func assertPhysicalExistsScope(t *testing.T, vt *VirtualTable, want map[string]bool) {
	t.Helper()
	got := make(map[string]bool)
	for _, pt := range vt.AllPhysicalTables() {
		name := pt.GetNameL()
		if name == "" {
			name = pt.GetRealNameL()
		}
		got[name] = pt.InPositiveExists()
	}
	for name, expected := range want {
		actual, ok := got[name]
		if !ok {
			t.Fatalf("physical table %q not found in %v", name, got)
		}
		if actual != expected {
			t.Errorf("physical table %q InPositiveExists() = %v, want %v", name, actual, expected)
		}
	}
}

func TestMarkPositiveExistsScope_DerivedTableInMultiTableJoin(t *testing.T) {
	tests := []struct {
		name string
		sql  string
		want map[string]bool
	}{
		{
			name: "three_physical_tables_join_in_positive_exists",
			sql: `SELECT * FROM a WHERE EXISTS (
				SELECT 1 FROM t1
				JOIN t2 ON t1.id = t2.t1_id
				JOIN t3 ON t2.id = t3.t2_id
				WHERE t1.a_id = a.id
			)`,
			want: map[string]bool{
				"a":  false,
				"t1": true,
				"t2": true,
				"t3": true,
			},
		},
		{
			name: "derived_table_in_middle_of_three_table_join",
			sql: `SELECT * FROM a WHERE EXISTS (
				SELECT 1 FROM t1
				JOIN (SELECT * FROM d) dt ON t1.id = dt.id
				JOIN t2 ON t2.id = t1.id
				WHERE t1.a_id = a.id
			)`,
			want: map[string]bool{
				"a":  false,
				"t1": true,
				"t2": true,
				"d":  false,
			},
		},
		{
			name: "derived_table_on_left_of_three_table_join",
			sql: `SELECT * FROM a WHERE EXISTS (
				SELECT 1 FROM (SELECT * FROM d) dt
				JOIN t1 ON t1.id = dt.id
				JOIN t2 ON t2.id = t1.id
				WHERE t1.a_id = a.id
			)`,
			want: map[string]bool{
				"a":  false,
				"t1": true,
				"t2": true,
				"d":  false,
			},
		},
		{
			name: "derived_table_on_right_of_three_table_join",
			sql: `SELECT * FROM a WHERE EXISTS (
				SELECT 1 FROM t1
				JOIN t2 ON t2.id = t1.id
				JOIN (SELECT * FROM d) dt ON dt.id = t2.id
				WHERE t1.a_id = a.id
			)`,
			want: map[string]bool{
				"a":  false,
				"t1": true,
				"t2": true,
				"d":  false,
			},
		},
		{
			name: "union_derived_table_in_three_table_join",
			sql: `SELECT * FROM a WHERE EXISTS (
				SELECT 1 FROM t1
				JOIN (SELECT id FROM d1 UNION SELECT id FROM d2) dt ON t1.id = dt.id
				JOIN t2 ON t2.id = t1.id
				WHERE t1.a_id = a.id
			)`,
			want: map[string]bool{
				"a":  false,
				"t1": true,
				"t2": true,
				"d1": false,
				"d2": false,
			},
		},
		{
			name: "single_union_derived_table_in_exists",
			sql: `SELECT * FROM a WHERE EXISTS (
				SELECT 1 FROM (SELECT id FROM d1 UNION SELECT id FROM d2) dt
				WHERE dt.id = a.id
			)`,
			want: map[string]bool{
				"a":  false,
				"d1": false,
				"d2": false,
			},
		},
		{
			name: "nested_positive_exists_inside_derived_table_reenters_scope",
			sql: `SELECT * FROM a WHERE EXISTS (
				SELECT 1 FROM t1
				JOIN (
					SELECT * FROM d
					WHERE EXISTS (SELECT 1 FROM inner_e WHERE inner_e.d_id = d.id)
				) dt ON t1.id = dt.id
				JOIN t2 ON t2.id = t1.id
				WHERE t1.a_id = a.id
			)`,
			want: map[string]bool{
				"a":       false,
				"t1":      true,
				"t2":      true,
				"d":       false,
				"inner_e": true,
			},
		},
		{
			name: "not_exists_three_table_join_stays_false",
			sql: `SELECT * FROM a WHERE NOT EXISTS (
				SELECT 1 FROM t1
				JOIN (SELECT * FROM d) dt ON t1.id = dt.id
				JOIN t2 ON t2.id = t1.id
				WHERE t1.a_id = a.id
			)`,
			want: map[string]bool{
				"a":  false,
				"t1": false,
				"t2": false,
				"d":  false,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			vt := buildVTableForScopeTest(t, tc.sql)
			assertPhysicalExistsScope(t, vt, tc.want)

			// Verify every intermediate VTableJoin node inherits its enclosing query block ID.
			var checkJoinBlocks func(node *VirtualTable, expectedBlockID int)
			checkJoinBlocks = func(node *VirtualTable, expectedBlockID int) {
				if node == nil {
					return
				}
				if node.Type == VTableJoin {
					if node.QueryBlockID == 0 {
						t.Errorf("VTableJoin %q has QueryBlockID == 0, want %d", node.GetNameO(), expectedBlockID)
					} else if expectedBlockID != 0 && node.QueryBlockID != expectedBlockID {
						t.Errorf("VTableJoin %q has QueryBlockID == %d, want %d", node.GetNameO(), node.QueryBlockID, expectedBlockID)
					}
				}
				nextBlockID := expectedBlockID
				if node.QueryBlockID != 0 {
					nextBlockID = node.QueryBlockID
				}
				for _, cte := range node.CTEDefs {
					checkJoinBlocks(cte, cte.QueryBlockID)
				}
				for _, child := range node.Children {
					childExpected := nextBlockID
					if child != nil && (child.Type == VTableSubquery || child.Type == VTableUnion || child.Type == VTableCTE || (child.QueryBlockID != 0 && child.QueryBlockID != nextBlockID)) {
						childExpected = child.QueryBlockID
					}
					checkJoinBlocks(child, childExpected)
				}
				for _, sub := range node.SelectSubs {
					checkJoinBlocks(sub, sub.QueryBlockID)
				}
				for _, sub := range node.WhereSubs {
					checkJoinBlocks(sub, sub.QueryBlockID)
				}
			}
			checkJoinBlocks(vt, vt.QueryBlockID)
		})
	}
}
