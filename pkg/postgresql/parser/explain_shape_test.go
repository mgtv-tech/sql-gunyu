package parser

import (
	"reflect"
	"testing"
)

// Source SQL is retained with reviewed PostgreSQL dialect changes only:
// UPDATE/DELETE scope uses PG syntax; HAVING aliases become their expressions;
// SUBSTRING_INDEX/UNSIGNED become split_part/bigint; FORCE INDEX is omitted.
func TestExplainStatementShape(t *testing.T) {
	catalog := []RelationMetadata{{OID: 11, Schema: "public", Name: "users"}, {OID: 12, Schema: "public", Name: "orders"}, {OID: 13, Schema: "public", Name: "logs"}}
	for _, tc := range []struct {
		name, sql string
		kind      StatementKind
		physical  map[string]int
		nested    bool
	}{
		{"TestExplain_Join", "\n\t\tSELECT u.name, o.amount, o.status\n\t\tFROM users u\n\t\tJOIN orders o ON u.id = o.user_id\n\t\tWHERE u.age > 25 AND o.amount > 100\n\t\tORDER BY o.amount DESC\n\t\tLIMIT 10\n\t", StatementSelect, map[string]int{"orders": 1, "users": 1}, false},
		{"TestExplain_IndexMerge", "SELECT * FROM users WHERE age = 25 OR city = 'Beijing';", StatementSelect, map[string]int{"users": 1}, false},
		{"TestExplain_DerivedTable", "SELECT * FROM (SELECT id, name, age FROM users WHERE age > 30) AS active_users WHERE active_users.age < 50", StatementSelect, map[string]int{"users": 1}, true},
		{"TestExplain_AggregateFunction", "SELECT city, COUNT(*) as cnt, AVG(age) as avg_age FROM users GROUP BY city ORDER BY cnt DESC", StatementSelect, map[string]int{"users": 1}, false},
		{"TestExplain_LargeJoin", "\n\t\tSELECT u.name, COUNT(o.id) as order_count, SUM(o.amount) as total_amount\n\t\tFROM users u\n\t\tLEFT JOIN orders o ON u.id = o.user_id\n\t\tWHERE u.age BETWEEN 20 AND 50\n\t\tGROUP BY u.id, u.name\n\t\tHAVING COUNT(o.id) > 0\n\t\tORDER BY total_amount DESC\n\t\tLIMIT 100\n\t", StatementSelect, map[string]int{"orders": 1, "users": 1}, false},
		{"TestExplain_SimpleSelect", "SELECT * FROM users WHERE id = 1", StatementSelect, map[string]int{"users": 1}, false},
		{"TestExplain_SelectWithIndex", "SELECT * FROM users WHERE age = 25", StatementSelect, map[string]int{"users": 1}, false},
		{"TestExplain_JoinQuery", "SELECT u.name, o.amount FROM users u JOIN orders o ON u.id = o.user_id WHERE u.age > 25 LIMIT 10", StatementSelect, map[string]int{"orders": 1, "users": 1}, false},
		{"TestExplain_SubqueryInWhere", "SELECT * FROM users WHERE id IN (SELECT user_id FROM orders WHERE amount > 100) LIMIT 10", StatementSelect, map[string]int{"orders": 1, "users": 1}, true},
		{"TestExplain_ExistsSubquery", "SELECT * FROM users u WHERE EXISTS (SELECT 1 FROM orders o WHERE o.user_id = u.id) LIMIT 10", StatementSelect, map[string]int{"orders": 1, "users": 1}, true},
		{"TestExplain_OrderBy", "SELECT * FROM users ORDER BY age DESC LIMIT 10", StatementSelect, map[string]int{"users": 1}, false},
		{"TestExplain_GroupByWithHaving", "SELECT city, COUNT(*) as cnt FROM users GROUP BY city HAVING COUNT(*) > 10", StatementSelect, map[string]int{"users": 1}, false},
		{"TestExplain_Distinct", "SELECT DISTINCT city FROM users", StatementSelect, map[string]int{"users": 1}, false},
		{"TestExplain_DeleteStatement", "DELETE FROM logs WHERE id = 999999999", StatementDelete, map[string]int{"logs": 1}, false},
		{"TestExplain_UpdateStatement", "UPDATE users SET name = 'test' WHERE id = 999999999", StatementUpdate, map[string]int{"users": 1}, false},
		{"TestExplain_InsertStatement", "INSERT INTO logs (log_text) VALUES ('test log')", StatementInsert, map[string]int{"logs": 1}, false},
		{"TestExplain_MultiLevelNestedSubquery", "\n\t\tSELECT \n\t\t\tderived.user_id,\n\t\t\tderived.user_name,\n\t\t\tderived.total_orders,\n\t\t\tderived.avg_age,\n\t\t\t-- Level 3: 标量子查询 - 计算该用户的最大订单金额\n\t\t\t(\n\t\t\t\tSELECT MAX(o2.amount)\n\t\t\t\tFROM orders o2\n\t\t\t\tWHERE o2.user_id = derived.user_id\n\t\t\t\t  AND o2.id IN (\n\t\t\t\t\t-- 嵌套：只统计有日志记录的订单\n\t\t\t\t\tSELECT CAST(split_part(log_text, ':', 2) AS bigint)\n\t\t\t\t\tFROM logs\n\t\t\t\t\tWHERE log_text LIKE 'order:%:%'\n\t\t\t\t\t  AND id > 500\n\t\t\t\t  )\n\t\t\t) AS max_order_amount\n\t\tFROM (\n\t\t\t-- Level 2: 派生表 - 聚合用户订单信息\n\t\t\tSELECT \n\t\t\t\tu.id AS user_id,\n\t\t\t\tu.name AS user_name,\n\t\t\t\tCOUNT(DISTINCT o.id) AS total_orders,\n\t\t\t\tAVG(u.age) AS avg_age,\n\t\t\t\tSUM(o.amount) AS total_amount\n\t\t\tFROM users u\n\t\t\tINNER JOIN orders o ON u.id = o.user_id\n\t\t\tWHERE u.age > 18\n\t\t\t  AND o.amount > 50\n\t\t\tGROUP BY u.id, u.name\n\t\t\tHAVING COUNT(o.id) >= 2\n\t\t) AS derived\n\t\t-- Level 4: EXISTS 子查询 - 验证用户有相关日志\n\t\tWHERE EXISTS (\n\t\t\tSELECT 1\n\t\t\tFROM logs l\n\t\t\tWHERE l.log_text LIKE CONCAT('user:', derived.user_id, '%')\n\t\t\t  AND l.id > 1000\n\t\t\t  -- Level 5: IN 子查询 - 验证用户在活跃用户列表中\n\t\t\t  AND derived.user_id IN (\n\t\t\t\tSELECT DISTINCT o3.user_id\n\t\t\t\tFROM orders o3\n\t\t\t\tWHERE o3.amount > 100\n\t\t\t\t  -- 再嵌套一层：验证订单状态在特定日志中\n\t\t\t\t  AND o3.id IN (\n\t\t\t\t\tSELECT CAST(split_part(log_text, ':', -1) AS bigint)\n\t\t\t\t\tFROM logs\n\t\t\t\t\tWHERE log_text LIKE 'order:%:completed'\n\t\t\t\t\t  AND id > 800\n\t\t\t\t  )\n\t\t\t  )\n\t\t)\n\t\tORDER BY derived.total_orders DESC, derived.total_amount DESC\n\t\tLIMIT 20\n\t", StatementSelect, map[string]int{"users": 1, "orders": 3, "logs": 3}, true},
		{"TestExplain_DeepNestedSubqueryWithJoin", "\n\t\tSELECT u.id, u.name, COUNT(o.id) as order_count\n\t\tFROM users u\n\t\tJOIN orders o ON u.id = o.user_id\n\t\tWHERE u.age > 20\n\t\t  AND EXISTS (\n\t\t\tSELECT 1\n\t\t\tFROM logs l\n\t\t\tWHERE l.id > 1000\n\t\t\t  AND l.log_text LIKE CONCAT('user:', u.id, '%')\n\t\t\t  AND u.id IN (\n\t\t\t\tSELECT DISTINCT user_id\n\t\t\t\tFROM orders\n\t\t\t\tWHERE amount > 50\n\t\t\t\t  AND status = 'completed'\n\t\t\t  )\n\t\t  )\n\t\tGROUP BY u.id, u.name\n\t\tHAVING COUNT(o.id) >= 1\n\t\tORDER BY order_count DESC\n\t\tLIMIT 10\n\t", StatementSelect, map[string]int{"users": 1, "orders": 2, "logs": 1}, true},
		{"TestExplain_MixedNestedSubquery", "\n\t\tSELECT *\n\t\tFROM (\n\t\t\tSELECT u.id, u.name, u.city\n\t\t\tFROM users u\n\t\t\tWHERE u.id IN (\n\t\t\t\tSELECT DISTINCT user_id\n\t\t\t\tFROM orders\n\t\t\t\tWHERE amount > 50\n\t\t\t)\n\t\t) AS active_users\n\t\tWHERE active_users.city IN (\n\t\t\tSELECT DISTINCT city\n\t\t\tFROM users\n\t\t\tWHERE age > 30\n\t\t)\n\t\tLIMIT 15\n\t", StatementSelect, map[string]int{"users": 2, "orders": 1}, true},
		{"TestExplain_UnionQuery", "SELECT id, name FROM users WHERE age < 20 UNION SELECT id, name FROM users WHERE age > 60", StatementSelect, map[string]int{"users": 2}, true},
		{"TestExplain_UnionQueryWithSubquery", "\n\t\tSELECT id, name FROM users WHERE EXISTS (SELECT 1 FROM orders WHERE user_id = users.id AND amount > 100)\n\t\tUNION\n\t\tSELECT id, name FROM users WHERE id IN (SELECT user_id FROM orders WHERE status = 'completed')\n\t", StatementSelect, map[string]int{"users": 2, "orders": 2}, true},
		{"TestExplain_UnionQueryWithJoin", "(SELECT u.id, u.name, o.amount FROM users u JOIN orders o ON u.id = o.user_id WHERE u.age > 30 LIMIT 10) UNION (SELECT u.id, u.name, o.amount FROM users u JOIN orders o ON u.id = o.user_id WHERE o.amount > 500 LIMIT 10)", StatementSelect, map[string]int{"users": 2, "orders": 2}, true},
		{"TestExplain_SubqueryInSelectList", "\n\t\tSELECT\n\t\t\tu.name,\n\t\t\t(SELECT COUNT(*) FROM orders o WHERE o.user_id = u.id) as order_count,\n\t\t\t(SELECT SUM(amount) FROM orders o WHERE o.user_id = u.id) as total_amount\n\t\tFROM users u\n\t", StatementSelect, map[string]int{"users": 1, "orders": 2}, true},
		{"TestExplain_UnionSubqueryAsDerivedTable", "SELECT *\nFROM (\n    SELECT\n        id,\n        user_id,\n        amount,\n        status,\n        created_at,\n        'order' AS source\n    FROM orders\n    WHERE status = 'paid'\n    UNION ALL\n    SELECT\n        id,\n        NULL AS user_id,\n        NULL AS amount,\n        NULL AS status,\n        created_at,\n        'log' AS source\n    FROM logs\n    WHERE log_text LIKE '%order%'\n) AS u\nWHERE u.created_at >= '2024-01-01'\nORDER BY u.created_at DESC\nLIMIT 20;", StatementSelect, map[string]int{"orders": 1, "logs": 1}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			bound, err := Bind(statement, catalog, []string{"public"})
			if err != nil {
				t.Fatal(err)
			}
			if statement.Kind != tc.kind {
				t.Fatalf("kind=%s want=%s", statement.Kind, tc.kind)
			}
			physical := map[string]int{}
			blocks := map[int]QueryBlock{}
			for _, block := range statement.QueryBlocks {
				blocks[block.ID] = block
			}
			targets := 0
			for _, binding := range bound.Relations {
				if binding.IsCTE || binding.OID == 0 {
					t.Fatalf("physical relation became unresolved=%+v", binding)
				}
				physical[binding.Reference.Name.Value]++
				if _, ok := blocks[binding.Reference.QueryBlockID]; !ok {
					t.Fatalf("relation missing query block=%+v", binding)
				}
				if binding.Reference.WriteTarget {
					targets++
				}
			}
			if !reflect.DeepEqual(physical, tc.physical) {
				t.Fatalf("physical=%v want=%v", physical, tc.physical)
			}
			if tc.nested && len(blocks) < 2 {
				t.Fatal("nested SQL collapsed into root block")
			}
			wantTargets := 0
			if tc.kind != StatementSelect {
				wantTargets = 1
			}
			if targets != wantTargets {
				t.Fatalf("write targets=%d want=%d", targets, wantTargets)
			}
			for _, column := range statement.ProjectionColumns {
				if _, ok := blocks[column.QueryBlockID]; !ok {
					t.Fatalf("projection missing block=%+v", column)
				}
			}
			again, err := Parse(tc.sql)
			if err != nil || !reflect.DeepEqual(statement, again) {
				t.Fatal("statement semantic facts are unstable")
			}
		})
	}
}
