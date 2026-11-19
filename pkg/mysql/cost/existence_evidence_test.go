package cost

import (
	"strings"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
	"git.imgo.tv/ft/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/require"
)

func TestExistenceProbeUsesBindingPopulation(t *testing.T) {
	scenario := indexmatrix.Select(t, "SQ09-B", false)[0]
	single := "SELECT c.id FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_id=c.id"
	full := &AccessPathEstimate{OutputRows: 1000, RowsExamined: 1000, RunCost: 100, TotalCost: 100}
	build := func(t *testing.T, sql string, configure func(map[string]*db.TableInfo), keys ...indexmatrix.Key) *existenceProbe {
		t.Helper()
		tables := make(map[string]*db.TableInfo)
		for _, info := range indexmatrix.Infos(scenario) {
			tables[info.Meta.Name] = info
		}
		configure(tables)
		parsed, err := parser.ParseOneStmt(sql)
		require.NoError(t, err)
		stmt := parser.ConvertTiDBStmtToCustom(parsed)
		stmt.SetText(sql)
		root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).
			WithCanonicalizer(relation.MustCanonicalizer(1)).WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
		require.NoError(t, err)
		query, err := BuildLogicalQuery(stmt, root)
		require.NoError(t, err)
		infos := keyedTableInfos(tables)
		// Give each named occurrence its catalog entry, including same-named tables in different databases.
		for q := query; q != nil; {
			for _, table := range q.Tables {
				infos[logicalRelationKey(table)] = tables[table.RealName]
			}
			if len(q.Subqueries) == 0 {
				break
			}
			q = q.Subqueries[0].Query
		}
		design := NewPhysicalDesign(infos)
		for _, k := range keys {
			idx, err := tables[k.Table].BuildVirtualIndex(k.Table, k.Columns, false)
			require.NoError(t, err)
			table := design.Tables[relation.Key{Database: indexmatrix.Database, Table: k.Table}]
			table.AddedIndexes = append(table.AddedIndexes, idx)
		}
		return NewInternalWhatIfBackend(nil, infos).buildExistenceProbe(query.Subqueries[0], query.Tables[0], design, RecommendationOptimizeOptions(), 5)
	}
	end := ") ORDER BY c.id LIMIT 50"
	joinKey := indexmatrix.K("orders", "customer_id")
	hist := func(rate float64, keys ...int64) *db.Histogram {
		h := &db.Histogram{DataType: "numeric", HistogramType: "singleton", SamplingRate: rate}
		for i, v := range keys {
			h.Buckets = append(h.Buckets, db.HistogramBucket{LowerBound: v, UpperBound: v, DistinctCount: 1, Frequency: float64(i+1) / float64(len(keys))})
		}
		return h
	}
	t.Run("duplicate_inner_keys_cannot_satisfy_limit", func(t *testing.T) {
		probe := build(t, single+end, func(tables map[string]*db.TableInfo) {
			for _, table := range []string{"customers", "orders"} {
				tables[table].Meta.Rows, tables[table].Stats.TotalRows = 1000, 1000
			}
			tables["customers"].GetColumnStats("id").DistinctCount = 1000
			tables["orders"].GetColumnStats("customer_id").DistinctCount = 1
		}, joinKey)
		require.NotNil(t, probe)
		require.LessOrEqual(t, probe.hit, 1.0/1000)
		require.Equal(t, int64(1000), costExistencePrefix(full, probe, 50).bindings)
	})
	t.Run("parent_key_multiplicities", func(t *testing.T) {
		sql := "SELECT c.id FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE o.tenant_id=c.tenant_id" + end
		configure := func(tables map[string]*db.TableInfo) {
			customers, orders := tables["customers"], tables["orders"]
			customers.Meta.Rows, customers.Stats.TotalRows = 1000, 1000
			orders.Meta.Rows, orders.Stats.TotalRows = 1000, 1000
			customers.GetColumnStats("tenant_id").DistinctCount = 2
			orders.GetColumnStats("tenant_id").DistinctCount = 1
			customers.Stats.Histograms["tenant_id"] = hist(1, 1, 2)
			customers.Stats.Histograms["tenant_id"].Buckets[0].Frequency = 0.999
			orders.Stats.Histograms["tenant_id"] = hist(1, 2)
		}
		key := indexmatrix.K("orders", "tenant_id")
		probe := build(t, sql, configure, key)
		require.NotNil(t, probe)
		require.InDelta(t, 0.001, probe.hit, 1e-12)
		require.Equal(t, int64(1000), costExistencePrefix(full, probe, 50).bindings)
		probe = build(t, sql, func(tables map[string]*db.TableInfo) {
			configure(tables)
			tables["customers"].Stats.Histograms = nil
		}, key)
		require.NotNil(t, probe)
		require.Equal(t, int64(1000), costExistencePrefix(full, probe, 50).bindings, "NDV alone cannot justify independent trials across repeated keys")
		probe = build(t, strings.Replace(sql, "WHERE EXISTS", "WHERE c.id > 1 AND EXISTS", 1), configure, key)
		require.NotNil(t, probe)
		require.Equal(t, int64(1000), costExistencePrefix(full, probe, 1).bindings, "the row distribution for the filtered parent is unknown")
	})
	t.Run("disjoint_complete_key_domains", func(t *testing.T) {
		probe := build(t, single+end, func(tables map[string]*db.TableInfo) {
			tables["customers"].Stats.Histograms["id"] = hist(1, 1, 3)
			tables["orders"].Stats.Histograms["customer_id"] = hist(1, 2, 4)
		}, joinKey)
		require.NotNil(t, probe)
		require.Zero(t, probe.hit)
	})
	t.Run("one_binding_is_shared_across_outer_rows", func(t *testing.T) {
		sql := "SELECT c.id FROM customers c WHERE c.tenant_id=1001 AND EXISTS (SELECT 1 FROM orders o WHERE o.tenant_id=c.tenant_id" + end
		probe := build(t, sql, func(tables map[string]*db.TableInfo) {}, indexmatrix.K("orders", "tenant_id"))
		require.NotNil(t, probe)
		require.Equal(t, int64(1000), costExistencePrefix(full, probe, 50).bindings)
	})
	t.Run("inherited_constant_reaches_deepest_relation", func(t *testing.T) {
		sql := "SELECT c.id FROM customers c WHERE c.tenant_id=1001 AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id=c.id AND o.tenant_id=c.tenant_id AND EXISTS (SELECT 1 FROM order_items i WHERE i.sku_id=o.tenant_id)" + end
		probe := build(t, sql, func(tables map[string]*db.TableInfo) {
			tables["order_items"].Stats.PageSamples = nil
			tables["order_items"].Stats.Histograms["sku_id"] = hist(1, 1002)
		}, indexmatrix.K("orders", "customer_id", "tenant_id"), indexmatrix.K("order_items", "sku_id"))
		require.NotNil(t, probe)
		require.NotNil(t, probe.child)
		require.Zero(t, probe.child.hit)
		require.Zero(t, probe.hit)
		// A bottom miss requires examining every eligible middle row.
		require.Greater(t, probe.dependentProbes, float64(0))
		require.InDelta(t, probe.cost, probe.lookup.TotalCost+probe.dependentProbes*probe.child.cost, 1e-9)
	})
	t.Run("same_spelling_in_another_schema_is_not_the_supplier", func(t *testing.T) {
		sql := "SELECT customers.id FROM firstdb.customers WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_id=firstdb.customers.id AND EXISTS (SELECT 1 FROM seconddb.customers WHERE seconddb.customers.id=o.id AND EXISTS (SELECT 1 FROM order_items i WHERE i.order_id=firstdb.customers.id))) ORDER BY customers.id LIMIT 50"
		configure := func(tables map[string]*db.TableInfo) {}
		require.NotNil(t, build(t, strings.Replace(sql, "i.order_id=firstdb.", "i.order_id=seconddb.", 1), configure, joinKey))
		require.Nil(t, build(t, sql, configure, joinKey))
	})
	for _, tc := range []struct {
		name  string
		h     *db.Histogram
		known bool
	}{
		{"complete_histogram_hole", hist(1, 1, 3), true},
		{"partial_histogram_hole", hist(0.2, 1, 3), false},
		{"missing_frequency", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := build(t, single+" AND o.priority=2"+end, func(tables map[string]*db.TableInfo) {
				orders := tables["orders"]
				orders.Stats.PageSamples = nil
				orders.GetColumnStats("priority").DistinctCount = 0
				orders.Stats.Histograms["priority"] = tc.h
			}, indexmatrix.K("orders", "customer_id", "priority"))
			if tc.known {
				require.NotNil(t, probe)
				require.Zero(t, probe.hit)
			} else {
				require.Nil(t, probe, "a default equality rate cannot qualify a row-goal candidate")
			}
		})
	}
	t.Run("zero_intermediate_matches_never_call_child", func(t *testing.T) {
		sql := single + " AND o.priority=2 AND EXISTS (SELECT 1 FROM order_items i WHERE i.order_id=o.id)" + end
		probe := build(t, sql, func(tables map[string]*db.TableInfo) {
			tables["orders"].Stats.PageSamples = nil
			tables["orders"].Stats.Histograms["priority"] = hist(1, 1, 3)
		}, indexmatrix.K("orders", "customer_id", "priority"))
		require.NotNil(t, probe)
		require.NotNil(t, probe.child)
		require.Zero(t, probe.dependentProbes)
		require.Equal(t, probe.lookup.TotalCost, probe.cost)
		require.Equal(t, float64(probe.lookup.RowsExamined), probe.rowsRead)
		require.Equal(t, probe.lookup.StartupCost, probe.plan().StartupCost)
		require.Equal(t, probe.lookup.UsedIndexes, probe.plan().UsedIndexes)
	})
}

func TestExistenceFrequencyKeepsAdjacentBigintsDistinct(t *testing.T) {
	const base = int64(1 << 53)
	s := indexmatrix.Select(t, "SQ09-B", false)[0]
	var orders *db.TableInfo
	for _, info := range indexmatrix.Infos(s) {
		if info.Meta.Name == "orders" {
			orders = info
		}
	}
	for _, dataType := range []string{"numeric", "int", "uint"} {
		orders.Stats.PageSamples = nil
		orders.Stats.Histograms["customer_id"] = &db.Histogram{DataType: dataType, HistogramType: "singleton", SamplingRate: 1,
			Buckets: []db.HistogramBucket{{LowerBound: base, UpperBound: base, DistinctCount: 1, Frequency: 1}}}
		got, known := existenceEqualityFrequency(orders, "customer_id", base+1)
		require.True(t, known)
		require.Zero(t, got, dataType)
		got, known = existenceEqualityFrequency(orders, "customer_id", base)
		require.True(t, known)
		require.Equal(t, 1.0, got)
	}
	orders.Stats.Histograms = nil
	orders.Stats.PageSamples = []*db.PageSample{{Rows: []map[string]any{{"customer_id": base}}}}
	_, known := existenceEqualityFrequency(orders, "customer_id", base+1)
	require.False(t, known, "a miss in a partial page sample is unknown")
	orders.Stats.PageSamples[0].Rows = append(orders.Stats.PageSamples[0].Rows, map[string]any{"CUSTOMER_ID": nil})
	freq, known := existenceEqualityFrequency(orders, "customer_id", base)
	require.True(t, known)
	require.Equal(t, 0.5, freq, "a differently cased NULL contributes to the denominator")
	orders.Stats.PageSamples[0].Rows = append(orders.Stats.PageSamples[0].Rows, map[string]any{"unrelated": base})
	_, known = existenceEqualityFrequency(orders, "customer_id", base)
	require.False(t, known, "incomplete row data cannot establish the population frequency")
}
