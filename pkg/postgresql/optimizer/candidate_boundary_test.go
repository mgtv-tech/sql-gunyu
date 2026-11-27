package optimizer

import (
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
	"slices"
	"testing"
)

func TestProjectionDependencyCandidates(t *testing.T) {
	for _, tc := range []struct {
		name, sql     string
		keys, include []string
	}{
		{"OR sibling is not covering payload", "SELECT id FROM orders WHERE user_id=11 OR customer_id=22", []string{"customer_id", "user_id"}, []string{"id"}},
		{"wildcard does not expand catalog", "SELECT * FROM orders WHERE user_id=11", []string{"user_id"}, nil},
		{"explicit projection", "SELECT status FROM orders WHERE user_id=11", []string{"user_id"}, []string{"status"}},
		{"expression dependencies", "SELECT price*quantity AS total FROM orders WHERE user_id=11", []string{"user_id"}, []string{"price", "quantity"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, bound, relations := migrationCandidateBoundaryContext(t, tc.sql)
			groups := GenerateStatementIndexCandidates(statement, bound, relations)
			if len(groups) != 1 || len(groups[0].Candidates) != 1 {
				t.Fatalf("groups=%+v", groups)
			}
			design := groups[0].Candidates[0].Design
			if !slices.Equal(matrixKeyNames(design.Keys), tc.keys) || !slices.Equal(design.Include, tc.include) {
				t.Fatalf("design=%+v want keys=%v include=%v", design, tc.keys, tc.include)
			}
		})
	}
}

func TestSubqueryCandidateBoundaries(t *testing.T) {
	for _, tc := range []struct{ name, sql string }{
		{"membership", "SELECT o.id FROM orders o WHERE o.amount>25 AND o.user_id IN (SELECT id FROM users)"},
		{"constant list", "SELECT o.id FROM orders o WHERE o.amount>25 AND o.user_id IN (1,2,3,4,5)"},
		{"repeated inner probe", "SELECT u.id FROM users u WHERE EXISTS (SELECT 1 FROM orders o WHERE o.user_id=u.id AND o.amount>25)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, bound, relations := migrationCandidateBoundaryContext(t, tc.sql)
			groups := GenerateStatementIndexCandidates(statement, bound, relations)
			var order *IndexCandidate
			for _, group := range groups {
				if group.Relation.Name == "orders" && len(group.Candidates) == 1 {
					candidate := group.Candidates[0]
					order = &candidate
				}
			}
			if order == nil {
				t.Fatalf("subquery candidate was locally suppressed: %+v", groups)
			}
			if !slices.Equal(matrixKeyNames(order.Design.Keys), []string{"user_id", "amount"}) {
				t.Fatalf("subquery keys=%v", matrixKeyNames(order.Design.Keys))
			}
			// Population and native probe work are not design inputs: reducing the
			// relation estimate cannot turn repeated-probe candidate generation off.
			relations[0].Tuples = 59
			again := GenerateStatementIndexCandidates(statement, bound, relations)
			found := false
			for _, group := range again {
				if group.Relation.Name == "orders" {
					for _, candidate := range group.Candidates {
						found = found || candidateFingerprint(candidate) == candidateFingerprint(*order)
					}
				}
			}
			if !found {
				t.Fatal("small probe/population changed the persistent candidate")
			}
			relations[0].Indexes = []pgdb.Index{{Name: "idx_existing", AccessMethod: "btree", Valid: true, Ready: true, Live: true, KeyColumns: matrixKeyNames(order.Design.Keys), IncludeColumns: order.Design.Include}}
			for _, group := range GenerateStatementIndexCandidates(statement, bound, relations) {
				if group.Relation.Name == "orders" {
					t.Fatalf("existing exact design was duplicated: %+v", group)
				}
			}
		})
	}
}

func migrationCandidateBoundaryContext(t *testing.T, sql string) (*parser.Statement, *parser.BoundStatement, []*pgdb.Relation) {
	t.Helper()
	orders := testRelation(501, "orders", "id", "user_id", "customer_id", "status", "price", "quantity", "amount")
	users := testRelation(502, "users", "id")
	orders.Tuples = 300000
	users.Tuples = 5000
	for i := range orders.Statistics {
		orders.Statistics[i].NDistinct = 5000
	}
	statement, err := parser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := parser.Bind(statement, []parser.RelationMetadata{{OID: 501, Schema: "public", Name: "orders"}, {OID: 502, Schema: "public", Name: "users"}}, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	return statement, bound, []*pgdb.Relation{orders, users}
}

func TestSubqueryLookupSafetyBoundaries(t *testing.T) {
	for _, predicate := range []string{
		"o.user_id NOT IN (SELECT id FROM users)",
		"NOT (o.user_id IN (SELECT id FROM users))",
		"(o.user_id + 1) IN (SELECT id FROM users)",
		"o.user_id > ANY (SELECT id FROM users)",
	} {
		t.Run(predicate, func(t *testing.T) {
			statement, bound, relations := migrationCandidateBoundaryContext(t, "SELECT o.id FROM orders o WHERE o.amount>25 AND "+predicate)
			groups := GenerateStatementIndexCandidates(statement, bound, relations)
			if len(groups) != 1 || groups[0].Relation.Name != "orders" || len(groups[0].Candidates) != 1 || !slices.Equal(matrixKeyNames(groups[0].Candidates[0].Design.Keys), []string{"amount"}) {
				t.Fatalf("unsafe membership created equality lookup=%+v", groups)
			}
		})
	}
	statement, bound, relations := migrationCandidateBoundaryContext(t, "SELECT * FROM orders WHERE user_id IN (SELECT id FROM users)")
	relations[0].Indexes = []pgdb.Index{{Name: "idx_user", AccessMethod: "btree", Valid: true, Ready: true, Live: true, KeyColumns: []string{"user_id"}}}
	if groups := GenerateStatementIndexCandidates(statement, bound, relations); len(groups) != 0 {
		t.Fatalf("existing membership lookup duplicated: %+v", groups)
	}
}

func TestEmptyCatalogIndexDoesNotSuppressDesign(t *testing.T) {
	statement, bound, relations := migrationCandidateBoundaryContext(t, "SELECT * FROM orders WHERE user_id=11")
	relations[0].Indexes = []pgdb.Index{{Name: "empty_index", AccessMethod: "btree", Valid: true, Ready: true, Live: true}}
	groups := GenerateStatementIndexCandidates(statement, bound, relations)
	if len(groups) != 1 || len(groups[0].Candidates) != 1 || !slices.Equal(matrixKeyNames(groups[0].Candidates[0].Design.Keys), []string{"user_id"}) {
		t.Fatalf("empty index suppressed valid design=%+v", groups)
	}
	relations[0].Indexes = append(relations[0].Indexes, pgdb.Index{Name: "idx_user", AccessMethod: "btree", Valid: true, Ready: true, Live: true, KeyColumns: []string{"user_id"}})
	if groups := GenerateStatementIndexCandidates(statement, bound, relations); len(groups) != 0 {
		t.Fatalf("known exact index duplicated=%+v", groups)
	}
}
