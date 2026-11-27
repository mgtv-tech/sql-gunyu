package cost

import (
	"context"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/require"
)

func TestNestedExistsDriverPreservesRowOccurrences(t *testing.T) {
	scenario := indexmatrix.Select(t, "SQ09-B", false)[0]
	for _, tc := range []struct {
		name, middle, outer string
		change              *strings.Replacer
		rejected            bool
		version             string
	}{
		{name: "composite binding", middle: "o", outer: "c", change: strings.NewReplacer("c.id, c.email", "c.tenant_id")},
		{name: "first supported version", middle: "o", outer: "c", version: "8.0.16"},
		{name: "reverse leaf equality", middle: "o", outer: "c", change: strings.NewReplacer("i.order_id = o.id", "o.id = i.order_id")},
		{name: "version before EXISTS transformation", version: "8.0.15", rejected: true},
		{name: "unknown version", version: "unknown", rejected: true},
		{name: "aliases and reversed equalities", middle: "ord", outer: "buyer", change: strings.NewReplacer("AS c", "AS buyer", "AS o", "AS ord", "o.customer_id = c.id", "buyer.id = ord.customer_id", "o.tenant_id = c.tenant_id", "buyer.tenant_id = ord.tenant_id", "c.", "buyer.", "o.", "ord.")},
		{name: "self join of physical relation", middle: "o", outer: "c", change: strings.NewReplacer("customers AS c", "orders AS c", "c.email", "c.status")},
		{name: "deep binding to grandparent", change: strings.NewReplacer("i.order_id = o.id", "i.order_id = c.id"), rejected: true},
		{name: "deep offset changes existence", change: strings.NewReplacer("i.sku_id = 9001", "i.sku_id = 9001 LIMIT 1 OFFSET 1"), rejected: true},
		{name: "outer disjunct preserves extra rows", change: strings.NewReplacer("c.tenant_id = 1001\n  AND EXISTS", "c.tenant_id = 1001\n  OR EXISTS"), rejected: true},
		{name: "nonlocal residual", change: strings.NewReplacer("o.tenant_id = c.tenant_id", "o.tenant_id > c.tenant_id"), rejected: true},
		{name: "volatile local predicate", change: strings.NewReplacer("o.status = 'PAID'", "RAND() < 0.5"), rejected: true},
		{name: "volatile leaf projection", change: strings.NewReplacer("SELECT 1\n        FROM order_items", "SELECT RAND()\n        FROM order_items"), rejected: true},
		{name: "deep locking read", change: strings.NewReplacer("i.sku_id = 9001", "i.sku_id = 9001 FOR UPDATE"), rejected: true},
		{name: "straight join prevents reordering", change: strings.NewReplacer("SELECT c.id", "SELECT STRAIGHT_JOIN c.id"), rejected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := scenario.SQL
			if tc.change != nil {
				sql = tc.change.Replace(sql)
			}
			tables := make(map[string]*db.TableInfo)
			for _, info := range indexmatrix.Infos(scenario) {
				if tc.version != "" {
					info.Stats.MySQLVersion = util.ParseVersion(tc.version)
				}
				tables[info.Meta.Name] = info
			}
			stmt := testParseSQLToNode(t, sql)
			vt, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
			require.NoError(t, err)
			q, err := BuildLogicalQuery(stmt, vt)
			require.NoError(t, err)
			infos := keyedTableInfos(tables)
			b := NewInternalWhatIfBackend(nil, infos)
			design := NewPhysicalDesign(infos)
			sub := q.Subqueries[0]
			orders, err := tables["orders"].BuildVirtualIndex("orders", scenario.Keys[0].Columns, false)
			require.NoError(t, err)
			design.Tables[logicalRelationKey(sub.Query.Tables[0])].AddedIndexes = []*db.VirtualIndex{orders}
			opts := RecommendationOptimizeOptions()
			opts.PlanConstraints = BuildPlanConstraints(vt)
			base, _, err := b.optimizeSingleTable(context.Background(), q, design, opts)
			require.NoError(t, err)
			outer, _ := detachPostFilterRootOperators(base.Root)
			node, _, _ := b.buildNestedExistsDriver(context.Background(), q, outer, sub, design, opts, nil)
			if tc.rejected {
				require.Nil(t, node)
				return
			}
			require.NotNil(t, node)
			require.Equal(t, PlanOperator(PlanDuplicateWeedout), node.Operator)
			require.Equal(t, []string{tc.outer + ".id"}, node.Details["row_identity"])
			require.Equal(t, outer.OutputRows, node.OutputRows)
			require.False(t, node.Pipeline)
			require.Empty(t, node.Properties.Ordering)
			require.Len(t, node.Children, 1)
			matchingOrder := node.Children[0]
			require.Equal(t, PlanOperator(PlanFirstMatch), matchingOrder.Operator)
			require.ElementsMatch(t, []string{tc.middle + ".id"}, matchingOrder.Children[1].Properties.ParameterizedBy)
			reverse := matchingOrder.Children[0]
			require.Equal(t, PlanOperator(PlanNestedLoopJoin), reverse.Operator)
			require.ElementsMatch(t, []string{tc.middle + ".customer_id", tc.middle + ".tenant_id"}, reverse.Children[1].Properties.ParameterizedBy)
			require.Equal(t, []string{tc.middle + ".customer_id=" + tc.outer + ".id", tc.middle + ".tenant_id=" + tc.outer + ".tenant_id"}, reverse.Details["predicates"])
			require.Greater(t, node.TotalCost, matchingOrder.TotalCost)
			require.GreaterOrEqual(t, matchingOrder.RowsExamined, reverse.RowsExamined)
			if tc.name == "composite binding" {
				checkNestedExistsDriverRows(t, node)
			}
		})
	}
}

// Execute the equality predicates, row-identity key and EXISTS boundary from
// the modeled operator tree. The independent oracle below walks the original
// nested SQL from the preserved outer row. Its selected projection has duplicates.
func checkNestedExistsDriverRows(t *testing.T, node *PlanNode) {
	t.Helper()
	type row map[string]string
	customers := []row{
		{"c.id": "1", "c.tenant_id": "1001"}, {"c.id": "2", "c.tenant_id": "1001"},
		{"c.id": "3", "c.tenant_id": "1001"}, {"c.id": "4", "c.tenant_id": "1002"},
		{"c.id": "5", "c.tenant_id": "1001"},
	}
	orders := []row{
		{"o.id": "10", "o.customer_id": "1", "o.tenant_id": "1001", "o.status": "PAID"},
		{"o.id": "11", "o.customer_id": "1", "o.tenant_id": "1001", "o.status": "PAID"},
		{"o.id": "20", "o.customer_id": "2", "o.tenant_id": "1001", "o.status": "PAID"},
		{"o.id": "21", "o.customer_id": "2", "o.tenant_id": "1001", "o.status": "OPEN"},
		{"o.id": "30", "o.customer_id": "3", "o.tenant_id": "1002", "o.status": "PAID"},
		{"o.id": "40", "o.customer_id": "4", "o.tenant_id": "1002", "o.status": "PAID"},
		{"o.id": "50", "o.customer_id": "5", "o.tenant_id": "1001", "o.status": "PAID"},
	}
	items := []row{
		{"i.order_id": "10", "i.sku_id": "9001"}, {"i.order_id": "10", "i.sku_id": "9001"},
		{"i.order_id": "11", "i.sku_id": "9001"}, {"i.order_id": "20", "i.sku_id": "9002"},
		{"i.order_id": "21", "i.sku_id": "9001"}, {"i.order_id": "30", "i.sku_id": "9001"},
		{"i.order_id": "40", "i.sku_id": "9001"}, {"i.order_id": "50", "i.sku_id": "9001"},
	}
	var expected []string
	for _, c := range customers {
		if c["c.tenant_id"] != "1001" {
			continue
		}
		for _, o := range orders {
			if o["o.customer_id"] != c["c.id"] || o["o.tenant_id"] != c["c.tenant_id"] || o["o.status"] != "PAID" {
				continue
			}
			if slices.ContainsFunc(items, func(item row) bool { return item["i.order_id"] == o["o.id"] && item["i.sku_id"] == "9001" }) {
				expected = append(expected, c["c.id"])
				break
			}
		}
	}
	require.Equal(t, []string{"1", "5"}, expected)

	matches := func(predicates []string, rows ...row) bool {
		resolve := func(operand string) string {
			for _, r := range rows {
				if value, ok := r[operand]; ok {
					return value
				}
			}
			require.NotContains(t, operand, ".", "predicate references an unavailable relation")
			return operand
		}
		for _, predicate := range predicates {
			lhs, rhs, ok := strings.Cut(predicate, "=")
			require.True(t, ok)
			if resolve(lhs) != resolve(rhs) {
				return false
			}
		}
		return true
	}
	deep := node.Children[0]
	reverse := deep.Children[0]
	driver, lookup, leaf := reverse.Children[0], reverse.Children[1], deep.Children[1]
	seen := map[string]bool{}
	var actual, projected []string
	for _, o := range orders {
		if !matches(driver.Details["local_predicates"].([]string), o) {
			continue
		}
		for _, c := range customers {
			if !matches(lookup.Details["local_predicates"].([]string), c) || !matches(reverse.Details["predicates"].([]string), o, c) {
				continue
			}
			for _, item := range items {
				if !matches(leaf.Details["local_predicates"].([]string), item) || !matches(deep.Details["predicates"].([]string), o, item) {
					continue
				}
				key := c[node.Details["row_identity"].([]string)[0]]
				if !seen[key] {
					seen[key] = true
					actual = append(actual, c["c.id"])
					projected = append(projected, c["c.tenant_id"])
				}
				break
			}
		}
	}
	sort.Strings(actual)
	require.Equal(t, expected, actual)
	require.Equal(t, []string{"1001", "1001"}, projected)
}

func TestScalarLookupDoesNotBindOuterColumnAsLocalConstant(t *testing.T) {
	scenario := indexmatrix.Select(t, "SQ09-B", false)[0]
	const sql = `SELECT (SELECT i.id FROM order_items AS i WHERE o.id=i.order_id AND i.sku_id=9001 LIMIT 1) FROM orders AS o`
	tables := make(map[string]*db.TableInfo)
	for _, info := range indexmatrix.Infos(scenario) {
		tables[info.Meta.Name] = info
	}
	stmt := testParseSQLToNode(t, sql)
	vt, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
	require.NoError(t, err)
	q, err := BuildLogicalQuery(stmt, vt)
	require.NoError(t, err)
	detail := q.Subqueries[0]
	inner := detail.Query.Tables[0]
	infos := keyedTableInfos(tables)
	b := NewInternalWhatIfBackend(nil, infos)
	design := NewPhysicalDesign(infos)
	items := design.Tables[logicalRelationKey(inner)]
	items.ExistingIndexes = nil
	index, err := tables["order_items"].BuildVirtualIndex("order_items", []string{"order_id", "id", "sku_id"}, false)
	require.NoError(t, err)
	items.AddedIndexes = []*db.VirtualIndex{index}
	lookup, _, _, _ := b.chooseParameterizedLookup(inner, detail.Correlations, nil, design, &PlanNode{}, RecommendationOptimizeOptions(), 0, nil)
	require.Equal(t, index.Name, lookup.Details["index_used"])
	require.Equal(t, 1, lookup.Details["matched_prefix"], "the parent value binds i.order_id, leaving i.id between this key and the fixed SKU")
	require.NotContains(t, lookup.Details["constant_keys"], "id")
}
