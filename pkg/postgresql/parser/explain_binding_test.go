package parser

import (
	"reflect"
	"slices"
	"testing"
)

// MySQL's default database maps to an explicitly supplied PG schema search
// path here; this does not imply PostgreSQL can switch databases per request.
func TestExplainPhysicalBinding(t *testing.T) {
	catalog := []RelationMetadata{
		{OID: 11, Schema: "db_a", Name: "users"}, {OID: 12, Schema: "db_a", Name: "orders"}, {OID: 13, Schema: "db_a", Name: "shadow"},
		{OID: 21, Schema: "db_b", Name: "users"}, {OID: 22, Schema: "db_b", Name: "orders"},
		{OID: 31, Schema: "Shop", Name: "Foo"}, {OID: 32, Schema: "Shop", Name: "foo"}, {OID: 33, Schema: "Shop", Name: "Bar"},
		{OID: 41, Schema: `we"ird`, Name: "users"},
	}
	for _, tc := range []struct {
		name, sql, path string
		physical        []uint32
		ctes            int
	}{
		{"TestPhysicalTableBindsExplicitSchemaOverRequestDefault", `SELECT id FROM db_b.users`, "db_a", []uint32{21}, 0},
		{"TestUnqualifiedPhysicalTableBindsRequestDefault", `SELECT id FROM users`, "db_a", []uint32{11}, 0},
		{"TestExplicitSchemaOnlyCoversThatRelation", `SELECT u.id FROM db_b.users u JOIN orders o ON u.id=o.user_id`, "db_a", []uint32{12, 21}, 0},
		{"TestCTEAndDerivedAreNotBoundAsPhysicalDatabases", `WITH active AS (SELECT id FROM db_b.users) SELECT id FROM active`, "db_a", []uint32{21}, 1},
		{"TestDerivedTableDoesNotStealDefaultDatabaseFromInnerPhysical", `SELECT d.id FROM (SELECT id FROM users) d`, "db_a", []uint32{11}, 0},
		{"TestCTENameDoesNotBindAsPhysicalTable", `WITH users AS (SELECT id FROM orders) SELECT id FROM users`, "db_a", []uint32{12}, 1},
		{"TestUnionOutputIsNotPhysicalButBranchesBind", `SELECT id FROM db_a.users UNION SELECT id FROM orders`, "db_b", []uint32{11, 22}, 0},
		{"TestInsertTargetAndSelectSourceUseSameBinding", `INSERT INTO db_b.users(id) SELECT id FROM orders`, "db_a", []uint32{12, 21}, 0},
		{"TestUpdateTargetAndJoinSourceUseSameBinding", `UPDATE db_b.users u SET name='x' FROM orders o WHERE u.id=o.user_id`, "db_a", []uint32{12, 21}, 0},
		{"TestDeleteTargetBindsLikeSelectSource", `DELETE FROM users u USING db_b.orders o WHERE u.id=o.user_id`, "db_a", []uint32{11, 22}, 0},
		{"TestBindingHonorsLowerCaseTableNamesMode0", `SELECT id FROM "Foo"`, "Shop", []uint32{31}, 0},
		{"TestMode0FooAndFooStayDistinctPhysicalTables", `SELECT "Foo".id,foo.id FROM "Foo" JOIN foo ON "Foo".id=foo.id`, "Shop", []uint32{31, 32}, 0},
		{"TestMode0DMLTargetDoesNotCollapseOntoCTEName", `WITH foo AS (SELECT id FROM "Bar") UPDATE "Foo" SET name='x' WHERE id IN (SELECT id FROM foo)`, "Shop", []uint32{31, 33}, 1},
		{"TestBuildVirtualTableKeepsLegalBacktickDatabaseDisplay", `SELECT id FROM "we""ird".users`, "db_a", []uint32{41}, 0},
		{"TestCTEScopeDoesNotLeakFromDerivedSubqueryToSiblingJoin", `SELECT derived.id,users.id FROM (WITH users AS (SELECT 1 AS id) SELECT id FROM users) derived JOIN users ON users.id=derived.id`, "db_a", []uint32{11}, 1},
		{"TestParentCTEIsVisibleToDescendantSubquery", `WITH parent_cte AS (SELECT id FROM orders) SELECT d.id FROM (SELECT id FROM parent_cte) d`, "db_a", []uint32{12}, 1},
		{"TestCTEScopeRestoredAfterLeavingDerivedBlock", `SELECT * FROM (WITH shadow AS (SELECT 1 AS id) SELECT id FROM shadow) left_derived CROSS JOIN (SELECT id FROM shadow) right_derived`, "db_a", []uint32{13}, 1},
		{"TestRecursiveCTECanSelfReference", `WITH RECURSIVE t AS (SELECT 1 AS n UNION ALL SELECT n+1 FROM t WHERE n<3) SELECT n FROM t`, "db_a", nil, 2},
		{"TestSetOprTopLevelWITHDoesNotBindCTEAsDefaultPhysical", `WITH cte AS (SELECT id FROM orders) SELECT id FROM cte UNION SELECT id FROM users`, "db_a", []uint32{11, 12}, 1},
		{"TestSetOprNestedWITHDoesNotBindInnerCTEAsPhysical", `SELECT id FROM users UNION SELECT id FROM (WITH inner_cte AS (SELECT id FROM orders) SELECT id FROM inner_cte) nested`, "db_a", []uint32{11, 12}, 1},
		{"TestSetOprWITHShadowsPhysicalNameInOneBranchOnly", `SELECT id FROM (WITH users AS (SELECT 1 AS id) SELECT id FROM users) shadowed UNION SELECT id FROM users`, "db_a", []uint32{11}, 1},
		{"TestSetOprSiblingBranchesDoNotShareWITHScope", `SELECT id FROM (WITH shadow AS (SELECT id FROM orders) SELECT id FROM shadow) left_branch UNION SELECT id FROM shadow`, "db_a", []uint32{12, 13}, 1},
		{"TestSelectListWITHDoesNotBindCTEAsDefaultPhysical", `SELECT (WITH cte AS (SELECT id FROM orders) SELECT id FROM cte) AS x FROM users`, "db_a", []uint32{11, 12}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			bound, err := Bind(statement, catalog, []string{tc.path})
			if err != nil {
				t.Fatal(err)
			}
			var physical []uint32
			ctes := 0
			blocks := map[int]bool{}
			for _, block := range statement.QueryBlocks {
				blocks[block.ID] = true
			}
			for _, binding := range bound.Relations {
				if !blocks[binding.Reference.QueryBlockID] {
					t.Fatalf("relation lost query block: %+v", binding)
				}
				if binding.Reference.Location.StartOffset < 0 || binding.Reference.Location.EndOffset > len(tc.sql) || binding.Reference.Location.StartOffset >= binding.Reference.Location.EndOffset {
					t.Fatalf("relation source location invalid: %+v", binding.Reference)
				}
				if binding.IsCTE {
					ctes++
					if binding.OID != 0 || binding.Reference.Schema.Value != "" {
						t.Fatalf("CTE became physical: %+v", binding)
					}
					continue
				}
				physical = append(physical, binding.OID)
				found := false
				for _, relation := range catalog {
					if relation.OID == binding.OID {
						found = true
						if relation.Name != binding.Reference.Name.Value || (binding.Reference.Schema.Value != "" && relation.Schema != binding.Reference.Schema.Value) {
							t.Fatalf("display/identity drift: %+v", binding)
						}
					}
				}
				if !found {
					t.Fatalf("unrecorded physical OID=%d", binding.OID)
				}
			}
			targetByCase := map[string]uint32{"TestInsertTargetAndSelectSourceUseSameBinding": 21, "TestUpdateTargetAndJoinSourceUseSameBinding": 21, "TestDeleteTargetBindsLikeSelectSource": 11, "TestMode0DMLTargetDoesNotCollapseOntoCTEName": 31}
			targetCount := 0
			for _, binding := range bound.Relations {
				if binding.Reference.WriteTarget {
					targetCount++
					if binding.OID != targetByCase[tc.name] {
						t.Fatalf("write target scope changed: %+v", binding)
					}
				}
			}
			wantTargets := 0
			if targetByCase[tc.name] != 0 {
				wantTargets = 1
			}
			if targetCount != wantTargets {
				t.Fatalf("write targets=%d want=%d", targetCount, wantTargets)
			}

			slices.Sort(physical)
			if !reflect.DeepEqual(physical, tc.physical) || ctes != tc.ctes {
				t.Fatalf("physical=%v ctes=%d want=%v/%d", physical, ctes, tc.physical, tc.ctes)
			}
			repeat, err := Bind(statement, catalog, []string{tc.path})
			if err != nil || !reflect.DeepEqual(bound, repeat) {
				t.Fatal("binding not deterministic")
			}
		})
	}
}

func TestExplainUnqualifiedBindingRequiresSearchPath(t *testing.T) {
	statement, err := Parse(`SELECT id FROM users`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Bind(statement, []RelationMetadata{{OID: 11, Schema: "db_a", Name: "users"}}, nil)
	if err == nil {
		t.Fatal("missing search_path silently selected a physical table")
	}
	if len(statement.Relations) != 1 || statement.Relations[0].Schema.Value != "" || statement.Relations[0].Name.Value != "users" {
		t.Fatalf("unresolved spelling lost: %+v", statement.Relations)
	}
}
