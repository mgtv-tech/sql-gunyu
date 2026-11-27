package optimizer

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// MySQL's historical keys combine lookup keys and coverage. PostgreSQL stores
// coverage separately in INCLUDE; these assertions retain that distinction.
func TestLiveIndexCandidates(t *testing.T) {
	tests := []struct {
		id            string
		table         string
		keys, include []string
	}{
		{"dynamic.live.p3-idx-01-pred-eq-orders", "orders", []string{"customer_id"}, []string{"id"}},
		{"dynamic.live.p3-idx-02-pred-eq-orders-join-complex", "orders", []string{"customer_id", "tenant_id"}, []string{"amount"}},
		{"dynamic.live.p3-idx-03-pred-eq-orders-subq-complex", "orders", []string{"customer_id", "tenant_id"}, []string{"id", "amount"}},
		{"dynamic.live.p3-idx-04-pred-eq-orders-cte-complex", "orders", []string{"customer_id", "tenant_id"}, []string{"id", "amount"}},
		{"dynamic.live.p3-idx-05-pred-range-orders", "orders", []string{"status", "created_at"}, []string{"id", "amount"}},
		{"dynamic.live.p3-idx-06-pred-range-orders-join-complex", "orders", []string{"customer_id", "status", "amount"}, []string{"id"}},
		{"dynamic.live.p3-idx-07-pred-range-orders-items-complex", "orders", []string{"id", "status", "created_at"}, nil},
		{"dynamic.live.p3-idx-08-pred-range-orders-subq-complex", "orders", []string{"customer_id", "status", "created_at"}, []string{"id"}},
		{"dynamic.live.p3-idx-09-aggr-order-orders", "orders", []string{"status", "created_at"}, []string{"id"}},
		{"dynamic.live.p3-idx-10-aggr-group-orders-join-complex", "orders", []string{"customer_id", "status"}, []string{"id"}},
		{"dynamic.live.p3-idx-11-aggr-group-orders-complex", "orders", []string{"created_at"}, []string{"tenant_id", "status", "amount"}},
		{"dynamic.live.p3-idx-12-aggr-group-customer-join-complex", "orders", []string{"customer_id", "status"}, []string{"amount"}},
		{"dynamic.live.p3-idx-13-join-n4-tenant-filter", "orders", []string{"id", "customer_id", "tenant_id"}, []string{"amount"}},
		{"dynamic.live.p3-idx-14-join-n4-status-sku", "orders", []string{"id", "customer_id", "status"}, nil},
		{"dynamic.live.p3-idx-15-join-n4-tenant-region", "orders", []string{"id", "customer_id", "status"}, []string{"amount"}},
		{"dynamic.live.p3-idx-16-join-n4-created-at", "orders", []string{"id", "customer_id", "created_at"}, nil},
		{"dynamic.live.p3-idx-17-join-n4-customer-vip", "orders", []string{"id", "customer_id", "amount"}, nil},
		{"dynamic.live.p3-idx-18-join-n4-payment-method", "payment", []string{"order_id", "method"}, nil},
		{"dynamic.live.p3-idx-19-prefix-existing-customer", "customer", []string{"tenant_id"}, []string{"id"}},
		{"dynamic.live.p3-idx-20-prefix-existing-join-complex", "orders", []string{"tenant_id"}, nil},
		{"dynamic.live.p3-idx-21-prefix-existing-derived-complex", "customer", []string{"tenant_id"}, []string{"id"}},
		{"dynamic.live.p3-idx-22-prefix-existing-cte-complex", "customer", []string{"tenant_id"}, []string{"id"}},
		{"dynamic.live.p3-idx-23-low-card-status", "orders", []string{"status"}, []string{"id"}},
		{"dynamic.live.p3-idx-24-low-card-join-complex", "orders", []string{"customer_id", "status"}, []string{"id"}},
		{"dynamic.live.p3-idx-25-low-card-subq-complex", "orders", []string{"customer_id", "status"}, []string{"id", "amount"}},
		{"dynamic.live.p3-idx-26-covering-orders", "orders", []string{"customer_id"}, []string{"tenant_id"}},
		{"dynamic.live.p3-idx-27-covering-orders-join-complex", "orders", []string{"customer_id"}, []string{"tenant_id"}},
		{"dynamic.live.p3-idx-28-covering-orders-derived-complex", "orders", []string{"customer_id"}, []string{"amount"}},
		{"dynamic.live.p3-idx-29-func-orders-date", "orders", nil, nil},
		{"dynamic.live.p3-idx-30-func-orders-year-complex", "orders", []string{"customer_id"}, []string{"id"}},
		{"dynamic.live.p3-idx-31-arith-orders-amount-complex", "orders", nil, nil},
		{"dynamic.live.p3-idx-32-or-same-orders", "orders", []string{"customer_id"}, []string{"id"}},
		{"dynamic.live.p3-idx-33-or-same-orders-join-complex", "orders", []string{"customer_id"}, []string{"id"}},
		{"dynamic.live.p3-idx-34-or-diff-cols-orders-complex", "orders", []string{"customer_id", "tenant_id"}, []string{"id"}},
		{"dynamic.live.p3-idx-35-corr-scalar-complex", "orders", []string{"customer_id"}, []string{"amount"}},
		{"dynamic.live.p3-idx-36-corr-exists-complex", "orders", []string{"customer_id", "status", "amount"}, nil},
		{"dynamic.live.p3-idx-37-corr-in-complex", "orders", []string{"tenant_id", "amount"}, []string{"customer_id"}},
		{"dynamic.live.p3-idx-38-stale-orders", "stale_orders", []string{"customer_id"}, []string{"id"}},
		{"dynamic.live.p3-idx-39-stale-orders-join-complex", "stale_orders", []string{"customer_id"}, []string{"id"}},
		{"dynamic.live.p3-idx-40-stale-orders-range-complex", "stale_orders", []string{"status", "created_at"}, []string{"id", "amount"}},
		{"dynamic.live.p3-idx-41-or-and-mix-common-prefix", "orders", []string{"customer_id", "tenant_id"}, []string{"id"}},
		{"dynamic.live.p3-idx-42-or-and-mix-diff-cols", "orders", []string{"customer_id", "status", "amount"}, []string{"id"}},
		{"dynamic.live.p3-idx-43-or-nested-cnf", "orders", []string{"tenant_id", "status", "amount"}, []string{"id"}},
		{"dynamic.live.p3-idx-44-or-nested-deep", "orders", []string{"customer_id", "tenant_id", "status", "amount"}, []string{"id"}},
		{"dynamic.live.p3-idx-45-or-blocked-existing-index", "customer", []string{"email", "tenant_id"}, []string{"id"}},
		{"dynamic.live.p3-idx-46-or-existing-prefix-composite", "orders", []string{"customer_id", "status", "amount"}, []string{"id"}},
		{"dynamic.live.p3-idx-47-or-all-indexed-negative", "customer", []string{"id", "tenant_id"}, nil},
		{"dynamic.live.p3-idx-48-or-diff-table-cross", "orders", []string{"customer_id", "tenant_id"}, []string{"id"}},
		{"dynamic.live.p3-idx-49-or-join-driven-table", "order_item", []string{"order_id", "sku", "price"}, nil},
		{"dynamic.live.p3-idx-50-or-join-driver-table", "orders", []string{"customer_id", "tenant_id", "status"}, []string{"id"}},
		{"dynamic.live.p3-idx-51-or-composite-mismatch", "customer", []string{"tenant_id", "status", "created_at"}, nil},
		{"dynamic.live.p3-idx-52-or-same-col-range-multi", "orders", []string{"amount"}, []string{"id"}},
	}
	scenarios := migrationLoadScenarios(t, "live/indexes.json")
	for _, tc := range tests {
		t.Run(tc.id, func(t *testing.T) {
			sql := scenarios[tc.id]
			sql = strings.ReplaceAll(sql, "YEAR(o.created_at)", "EXTRACT(YEAR FROM o.created_at)")
			stmt, err := parser.Parse(sql)
			if err != nil {
				t.Fatal(err)
			}
			catalog, relations := migrationCommerceCatalog()
			bound, err := parser.Bind(stmt, catalog, []string{"public"})
			if err != nil {
				t.Fatal(err)
			}
			groups := GenerateStatementIndexCandidates(stmt, bound, relations)
			var candidates []IndexCandidate
			for _, g := range groups {
				if g.Relation.Name == tc.table {
					candidates = append(candidates, g.Candidates...)
				}
			}
			if len(candidates) == 0 {
				if len(tc.keys) != 0 {
					t.Fatalf("no candidate for %s", tc.table)
				}
				return
			}
			if len(candidates) != 1 {
				t.Fatalf("candidate count %d: %#v", len(candidates), candidates)
			}
			got := candidates[0]
			if !reflect.DeepEqual(matrixKeyNames(got.Design.Keys), tc.keys) || !slices.Equal(got.Design.Include, tc.include) {
				t.Fatalf("shape %s keys=%q include=%q", tc.table, matrixKeyNames(got.Design.Keys), got.Design.Include)
			}
			if !got.Safe || got.Design.Table != tc.table || got.Design.Schema != "public" || got.Design.Predicate != "" || got.Design.AccessMethod != AccessMethodBTree {
				t.Fatalf("unsafe or wrong physical target: %#v", got)
			}
			if got.Suggestion == nil || got.Suggestion.Action == nil || !strings.HasPrefix(got.Suggestion.Action.SQL, "CREATE INDEX") {
				t.Fatalf("missing executable B-tree action: %#v", got)
			}
			repeat := GenerateStatementIndexCandidates(stmt, bound, relations)
			if !reflect.DeepEqual(groups, repeat) {
				t.Fatal("candidate output is unstable")
			}
		})
	}
}

func migrationLoadScenarios(t *testing.T, file string) map[string]string {
	t.Helper()
	data, err := os.ReadFile("../../../tests/mysql/testdata/scenarios/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var source struct {
		Cases []struct {
			ID    string `json:"id"`
			Input struct {
				SQL string `json:"sql"`
			} `json:"input"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &source); err != nil {
		t.Fatal(err)
	}
	result := make(map[string]string, len(source.Cases))
	for _, c := range source.Cases {
		result[c.ID] = c.Input.SQL
	}
	return result
}
func migrationCommerceCatalog() ([]parser.RelationMetadata, []*pgdb.Relation) {
	var catalog []parser.RelationMetadata
	var relations []*pgdb.Relation
	columns := [][]string{
		{"id", "name", "region"},
		{"id", "tenant_id", "email", "status", "created_at", "note"},
		{"id", "customer_id", "tenant_id", "status", "created_at", "amount"},
		{"id", "order_id", "sku", "qty", "price"},
		{"id", "order_id", "method"},
		{"id", "customer_id", "tenant_id", "status", "created_at", "amount"},
		{"id", "body"},
	}
	for i, name := range []string{"tenant", "customer", "orders", "order_item", "payment", "stale_orders", "wide_note"} {
		r := testRelation(uint32(100+i), name, columns[i]...)
		r.Kind = "r"
		r.Tuples = 100000
		r.Pages = 10000
		for j := range r.Columns {
			c := &r.Columns[j]
			c.TypeName = "int8"
			c.TypeOID = 20
			c.Nullable = c.Name == "email"
			switch c.Name {
			case "email", "status", "note", "region", "name", "method", "sku", "body":
				c.TypeName = "text"
				c.TypeOID = 25
			case "created_at":
				c.TypeName = "timestamp"
				c.TypeOID = 1114
			}
			s := &r.Statistics[j]
			s.NDistinct = 10000
			s.AverageWidth = 8
			switch c.Name {
			case "id":
				s.NDistinct = 100000
			case "tenant_id":
				s.NDistinct = 1000
			case "status":
				s.NDistinct = 4
			case "method":
				s.NDistinct = 5
			case "body":
				s.AverageWidth = 1024
			}
		}
		r.Indexes = []pgdb.Index{catalogTestIndex("btree", "id")}
		if name == "customer" {
			r.Indexes = append(r.Indexes, catalogTestIndex("btree", "tenant_id"))
		}
		catalog = append(catalog, parser.RelationMetadata{OID: r.OID, Schema: r.Schema, Name: r.Name})
		relations = append(relations, r)
	}
	return catalog, relations
}
