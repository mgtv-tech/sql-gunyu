package optimizer

import (
	"reflect"
	"testing"

	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestExplainDerivedPredicateCandidateProvenance(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		keys      map[string][]string
	}{
		{"renamed twice", `SELECT d.user_id FROM (SELECT s.uid AS user_id,s.u_age AS user_age FROM (SELECT u.id AS uid,u.age AS u_age FROM users u) s) d WHERE d.user_age>18`, map[string][]string{"users": {"age"}}},
		{"separate derived branches", `SELECT * FROM (SELECT u.id AS uid,u.name AS uname FROM users u) du JOIN (SELECT o.user_id AS ouid,o.amount AS oamount FROM orders o) doo ON du.uid=doo.ouid WHERE du.uname='alice' AND doo.oamount>100`, map[string][]string{"users": {"id", "name"}, "orders": {"user_id", "amount"}}},
		{"plain CTE", `WITH chosen AS (SELECT u.id AS uid,u.age AS uage FROM users u) SELECT c.uid FROM chosen c WHERE c.uage=20`, map[string][]string{"users": {"age"}}},
		{"cross schema derived", `SELECT * FROM (SELECT u.id,u.name FROM db_a.users u) du JOIN (SELECT o.id,o.status FROM db_b.orders o) doo ON du.id=doo.id WHERE du.name='bob' AND doo.status='paid'`, map[string][]string{"db_a.users": {"id", "name"}, "db_b.orders": {"id", "status"}}},
		{"outer preserved input", `SELECT u.id FROM users u LEFT JOIN orders o ON o.user_id=u.id WHERE u.age>18`, map[string][]string{"users": {"id", "age"}, "orders": {"user_id"}}},
		{"nullable derived rejecting filter", `SELECT u.id FROM users u LEFT JOIN (SELECT user_id,amount FROM orders) d ON d.user_id=u.id WHERE d.amount>50`, map[string][]string{"users": {"id"}, "orders": {"user_id", "amount"}}},
		{"derived inner and outer local filters", `SELECT d.id FROM (SELECT id,name,age FROM users WHERE age>18)d WHERE d.name='test'`, map[string][]string{"users": {"name", "age"}}},
		{"aggregate CTE barrier", `WITH a AS (SELECT u.id,COUNT(*) AS cnt FROM users u GROUP BY u.id),b AS (SELECT id,cnt FROM a) SELECT * FROM b WHERE cnt>5`, map[string][]string{}},
		{"derived LIMIT barrier", `SELECT id FROM users WHERE id IN (SELECT d.user_id FROM (SELECT user_id,amount FROM orders LIMIT 3) d WHERE d.amount>50)`, map[string][]string{"users": {"id"}}},
		{"correlated outer alias", `SELECT u.id FROM users u WHERE EXISTS (SELECT 1 FROM orders o WHERE o.user_id=u.id AND o.amount>50)`, map[string][]string{"users": {"id"}, "orders": {"user_id", "amount"}}},
		{"derived alias shadows outer physical", `SELECT d.id FROM users d WHERE EXISTS (SELECT 1 FROM (SELECT amount FROM orders LIMIT 3) d WHERE d.amount>50)`, map[string][]string{}},
		{"CTE alias shadows outer physical", `SELECT d.id FROM users d WHERE EXISTS (WITH q AS MATERIALIZED (SELECT amount FROM orders) SELECT 1 FROM q d WHERE d.amount>50)`, map[string][]string{}},
		{"function alias shadows outer physical", `SELECT u.id FROM users u WHERE EXISTS(SELECT 1 FROM generate_series(1,2) AS u(id) WHERE u.id=1)`, map[string][]string{}},
		{"tablefunc alias shadows outer physical", `SELECT u.id FROM users u WHERE EXISTS(SELECT 1 FROM XMLTABLE('/rows/row' PASSING ('<rows/>'::xml) COLUMNS id int PATH '@id') AS u WHERE u.id=1)`, map[string][]string{}},
		{"group alias shadows outer physical", `SELECT d.id FROM users d WHERE EXISTS (SELECT 1 FROM (SELECT amount FROM orders GROUP BY amount) d WHERE d.amount>50)`, map[string][]string{}},
		{"unqualified ambiguous derived sibling", `SELECT id FROM users u CROSS JOIN (SELECT id FROM orders) d WHERE id=1`, map[string][]string{}},
		{"unqualified self join ambiguous", `SELECT * FROM users a JOIN users b ON true WHERE age=1`, map[string][]string{}},
		{"physical renamed column barrier", `SELECT * FROM users u(renamed) WHERE u.renamed=1`, map[string][]string{}},
		{"using both physical operands", `SELECT * FROM users u JOIN orders o USING(id)`, map[string][]string{"users": {"id"}, "orders": {"id"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := parser.Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			bound, err := parser.Bind(statement, []parser.RelationMetadata{{OID: 701, Schema: "public", Name: "users"}, {OID: 702, Schema: "public", Name: "orders"}, {OID: 703, Schema: "db_a", Name: "users"}, {OID: 704, Schema: "db_b", Name: "orders"}}, []string{"public"})
			if err != nil {
				t.Fatal(err)
			}
			relations := []*pgdb.Relation{testRelation(701, "users", "id", "age", "name", "amount", "renamed"), testRelation(702, "orders", "id", "user_id", "amount")}
			a, b := testRelation(703, "users", "id", "name"), testRelation(704, "orders", "id", "status")
			a.Schema, b.Schema = "db_a", "db_b"
			relations = append(relations, a, b)
			got := map[string][]string{}
			for _, group := range GenerateStatementIndexCandidates(statement, bound, relations) {
				if len(group.Candidates) != 1 {
					t.Fatalf("candidate alternatives=%+v", group)
				}
				name := group.Relation.Name
				if group.Relation.Schema != "public" {
					name = group.Relation.Schema + "." + name
				}
				got[name] = matrixKeyNames(group.Candidates[0].Design.Keys)
			}
			if !reflect.DeepEqual(got, tc.keys) {
				t.Fatalf("physical keys=%v want=%v", got, tc.keys)
			}
		})
	}
}
