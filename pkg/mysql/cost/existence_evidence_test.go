package cost

import (
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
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
	for _, tc := range []struct {
		name, predicate, collation string
		rows                       []map[string]any
		wantProbe                  bool
	}{
		{"binary_pad_space", "('READY ') = o.status", "utf8mb4_bin",
			[]map[string]any{{"status": "READY"}, {"status": "ready"}, {"status": nil}}, true},
		{"binary_no_pad", "o.status = 'READY '", "utf8mb4_0900_bin",
			[]map[string]any{{"status": "READY"}, {"status": []byte("READY ")}, {"status": nil}}, true},
		{"trailing_space_is_significant", "o.status = 'READY '", "utf8mb4_0900_bin",
			[]map[string]any{{"status": "READY"}}, false},
		{"utf8mb4_0900_ai_ci_ascii_case_insensitive", "o.status = 'READY'", "utf8mb4_0900_ai_ci",
			[]map[string]any{{"status": "ready"}, {"status": "Ready"}, {"status": "PAID"}, {"status": nil}}, true},
		{"utf8mb4_0900_ai_ci_no_pad_trailing_space", "o.status = 'READY '", "utf8mb4_0900_ai_ci",
			[]map[string]any{{"status": "ready"}, {"status": "READY"}}, false},
		{"utf8mb4_0900_ai_ci_non_ascii_sample_falls_back", "o.status = 'READY'", "utf8mb4_0900_ai_ci",
			[]map[string]any{{"status": "READY"}, {"status": "café"}}, false},
		{"utf8mb4_0900_ai_ci_non_ascii_literal_falls_back", "o.status = 'café'", "utf8mb4_0900_ai_ci",
			[]map[string]any{{"status": "café"}}, false},
		{"utf8mb4_0900_ai_ci_control_char_falls_back", "o.status = 'READY'", "utf8mb4_0900_ai_ci",
			[]map[string]any{{"status": "READY"}, {"status": "READY\x00"}}, false},
		{"unknown_collation", "o.status = 'READY'", "", []map[string]any{{"status": "READY"}}, false},
		{"unsupported_collation", "o.status = 'READY'", "utf8mb4_general_ci", []map[string]any{{"status": "READY"}}, false},
		{"explicit_collation", "o.status = ('READY' COLLATE utf8mb4_general_ci)", "utf8mb4_bin",
			[]map[string]any{{"status": "READY"}}, false},
		{"binary_literal", "o.status = _binary'READY'", "utf8mb4_bin",
			[]map[string]any{{"status": "READY"}}, false},
		{"unobserved_value", "o.status = 'READY'", "utf8mb4_bin", []map[string]any{{"status": "ready "}}, false},
		{"missing_column", "o.status = 'READY'", "utf8mb4_bin", []map[string]any{{"status": "READY"}, {}}, false},
		{"invalid_text", "o.status = 'READY'", "utf8mb4_bin", []map[string]any{{"status": "READY"}, {"status": []byte{0xff}}}, false},
		{"sample_missing", "o.status = 'READY'", "utf8mb4_bin", nil, false},
	} {
		t.Run("string_sample/"+tc.name, func(t *testing.T) {
			probe := build(t, single+" AND "+tc.predicate+end, func(tables map[string]*db.TableInfo) {
				orders := tables["orders"]
				delete(orders.Stats.Histograms, "status")
				orders.GetColumn("status").CollationName = tc.collation
				orders.Stats.PageSamples = []*db.PageSample{{Rows: tc.rows, RecordCount: len(tc.rows)}}
			}, indexmatrix.K("orders", "customer_id", "status"))
			if tc.wantProbe {
				require.NotNil(t, probe, "observed values under the column collation should qualify the probe")
				require.Equal(t, 2, probe.lookup.Details["matched_prefix"])
				require.Positive(t, probe.hit)
			} else {
				require.Nil(t, probe, "insufficient equality evidence must leave the regular candidate available")
			}
		})
	}
	t.Run("sample_frequency_uses_full_values_and_counts_nulls", func(t *testing.T) {
		var orders *db.TableInfo
		for _, info := range indexmatrix.Infos(scenario) {
			if info.Meta.Name == "orders" {
				orders = info
			}
		}
		require.NotNil(t, orders)
		delete(orders.Stats.Histograms, "status")
		prefix := strings.Repeat("界", MaxStringCompareLength)
		value := prefix + "A"
		literal := parser.NewValueExpr(value)
		literal.SetType(&parser.FieldType{Charset: "utf8mb4"})
		column := parser.NewColumnNameExpr(parser.NewColumnName("", "orders", "status"))
		predicate := &explain.OpCondition{ColumnL: "status", Value: value,
			Expr: &parser.BinaryOperationExpr{Op: parser.OpEQ, L: column, R: literal}}
		orders.Stats.PageSamples = []*db.PageSample{{Rows: []map[string]any{
			{"STATUS": value + " "}, {"status": []byte(value)}, {"status": prefix + "B"}, {"status": nil},
		}}}
		for _, tc := range []struct {
			collation string
			want      float64
		}{{"utf8mb4_bin", 0.5}, {"utf8mb4_0900_bin", 0.25}} {
			orders.GetColumn("status").CollationName = tc.collation
			got, known := existenceLocalEqualityFrequency(orders, predicate)
			require.True(t, known, tc.collation)
			require.Equal(t, tc.want, got, tc.collation)
		}

		// Verify utf8mb4_0900_ai_ci ASCII case-insensitive NO PAD frequency counting
		// (including NULLs in denominator) and CHAR column handling.
		asciiLit := parser.NewValueExpr("READY")
		asciiLit.SetType(&parser.FieldType{Charset: "utf8mb4"})
		asciiPred := &explain.OpCondition{ColumnL: "status", Value: "READY",
			Expr: &parser.BinaryOperationExpr{Op: parser.OpEQ, L: column, R: asciiLit}}
		orders.Stats.PageSamples = []*db.PageSample{{Rows: []map[string]any{
			{"status": "ready"}, {"status": []byte("Ready")}, {"status": "READY "}, {"status": nil},
		}}}
		orders.GetColumn("status").DataType = "varchar"
		orders.GetColumn("status").CollationName = "utf8mb4_0900_ai_ci"
		got, known := existenceLocalEqualityFrequency(orders, asciiPred)
		require.True(t, known)
		require.Equal(t, 0.5, got)

		// CHAR column is safe for PAD SPACE utf8mb4_bin, but conservatively falls back for NO PAD.
		orders.GetColumn("status").DataType = "char"
		_, known = existenceLocalEqualityFrequency(orders, asciiPred)
		require.False(t, known)
		orders.GetColumn("status").CollationName = "utf8mb4_bin"
		orders.Stats.PageSamples = []*db.PageSample{{Rows: []map[string]any{
			{"status": "READY "}, {"status": "READY"}, {"status": "ready"}, {"status": nil},
		}}}
		got, known = existenceLocalEqualityFrequency(orders, asciiPred)
		require.True(t, known)
		require.Equal(t, 0.5, got)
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

func TestExistenceDomainOverlapScalesByInnerMass(t *testing.T) {
	scenario := indexmatrix.Select(t, "SQ09-B", false)[0]
	tables := make(map[string]*db.TableInfo)
	for _, info := range indexmatrix.Infos(scenario) {
		tables[info.Meta.Name] = info
	}
	customers, orders := tables["customers"], tables["orders"]
	customers.Meta.Rows, customers.Stats.TotalRows = 1000, 1000
	orders.Meta.Rows, orders.Stats.TotalRows = 10000, 10000
	customers.GetColumnStats("id").DistinctCount = 10
	orders.GetColumnStats("customer_id").DistinctCount = 11

	// Outer has keys 1..10 uniformly (parentMass = 1.0 over keys 1..10).
	// Inner has 100 rows across keys 1..10 (10 rows per key, innerMass = 0.01)
	// and 9,900 rows on key 999 outside the outer domain.
	parentHist := &db.Histogram{DataType: "numeric", HistogramType: "singleton", SamplingRate: 1}
	innerHist := &db.Histogram{DataType: "numeric", HistogramType: "singleton", SamplingRate: 1}
	for i := 1; i <= 10; i++ {
		parentHist.Buckets = append(parentHist.Buckets, db.HistogramBucket{
			LowerBound: int64(i), UpperBound: int64(i), DistinctCount: 1, Frequency: float64(i) / 10.0,
		})
		innerHist.Buckets = append(innerHist.Buckets, db.HistogramBucket{
			LowerBound: int64(i), UpperBound: int64(i), DistinctCount: 1, Frequency: float64(i) * 0.001,
		})
	}
	innerHist.Buckets = append(innerHist.Buckets, db.HistogramBucket{
		LowerBound: int64(999), UpperBound: int64(999), DistinctCount: 1, Frequency: 1.0,
	})
	customers.Stats.Histograms["id"] = parentHist
	orders.Stats.Histograms["customer_id"] = innerHist

	keys, parentMass, innerMass, known := completeIntegerDomainOverlap(parentHist, innerHist)
	require.True(t, known)
	require.Equal(t, 10, keys)
	require.InDelta(t, 1.0, parentMass, 1e-12)
	require.InDelta(t, 0.01, innerMass, 1e-12)

	const sql = "SELECT c.id FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id)"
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
	design := NewPhysicalDesign(infos)
	idx, err := orders.BuildVirtualIndex("orders", []string{"customer_id"}, false)
	require.NoError(t, err)
	design.Tables[relation.Key{Database: indexmatrix.Database, Table: "orders"}].AddedIndexes = []*db.VirtualIndex{idx}

	b := NewInternalWhatIfBackend(nil, infos)
	pop := b.parameterizedExistenceLookupWithNested(query.Subqueries[0], query.Tables[0], query.Subqueries[0].Query.Tables[0],
		nil, nil, true, design, RecommendationOptimizeOptions(), nil)
	require.NotNil(t, pop)
	require.InDelta(t, 1.0, pop.coverage, 1e-12)
	require.InDelta(t, 10.0, pop.mean, 1e-9, "mean must scale by innerMass (100/10=10), not inflate by 100x to 1000")
}

func TestExistencePrefixIndexRejectedFromExactMatchedPrefix(t *testing.T) {
	scenario := indexmatrix.Select(t, "SQ09-B", false)[0]
	tables := make(map[string]*db.TableInfo)
	for _, info := range indexmatrix.Infos(scenario) {
		tables[info.Meta.Name] = info
	}
	orders := tables["orders"]
	statusCol := orders.GetColumn("status")
	statusCol.CharacterSetName = "utf8mb4"
	statusCol.CollationName = "utf8mb4_0900_bin"
	orders.Stats.PageSamples = []*db.PageSample{{Rows: []map[string]any{{"status": "PAID"}, {"status": "PENDING"}}}}

	const sql = "SELECT c.id FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 'PAID')"
	parsed, err := parser.ParseOneStmt(sql)
	require.NoError(t, err)
	stmt := parser.ConvertTiDBStmtToCustom(parsed)
	stmt.SetText(sql)
	root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).
		WithCanonicalizer(relation.MustCanonicalizer(1)).WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
	require.NoError(t, err)
	query, err := BuildLogicalQuery(stmt, root)
	require.NoError(t, err)

	makeIndex := func(name string, fullStatus bool) *db.VirtualIndex {
		fullTrue, fullFalse := true, false
		statusFlag := &fullFalse
		if fullStatus {
			statusFlag = &fullTrue
		}
		metaIdx := &db.TableIndexMeta{
			Table: "orders", Name: name,
			Columns: []*db.IndexColMeta{
				{IndexName: name, ColumnName: "customer_id", ColumnNameL: "customer_id", SeqInIndex: 1, Cardinality: 10000},
				{IndexName: name, ColumnName: "status", ColumnNameL: "status", SeqInIndex: 2, Cardinality: 20000},
			},
		}
		statsIdx := &db.IndexStats{
			Name: name, Cardinality: 20000, PrefixCardinalities: []int64{10000, 20000},
			Columns: []*db.IndexColumn{
				{Name: "customer_id", NameL: "customer_id", Position: 1},
				{Name: "status", NameL: "status", Position: 2},
			},
		}
		idxInfo := (&db.TableIndexInfo{Meta: metaIdx, Stats: statsIdx}).WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
			"customer_id": {FullWidth: &fullTrue, Collation: "A", IndexType: "BTREE"},
			"status":      {FullWidth: statusFlag, Collation: "A", IndexType: "BTREE"},
		})
		vi := db.NewVirtualIndex("orders", name, []string{"customer_id", "status"}, idxInfo.Stats)
		vi.Exist = true
		// Attach catalog parts by copying via TableInfo.Indexes -> NewPhysicalDesign.
		orders.Indexes = append(orders.Indexes, idxInfo)
		return vi
	}

	// Prefix index (customer_id, status(4)) must NOT satisfy matched_prefix == 2;
	// under 4-stage binding it binds only customer_id (matched_prefix == 1), leaves
	// status as a TableResidualPred (non-covering), and downgrades to EvidenceHeuristic.
	makeIndex("idx_prefix_status", false)
	infos := keyedTableInfos(tables)
	designPrefix := NewPhysicalDesign(infos)
	b := NewInternalWhatIfBackend(nil, infos)
	popPrefix := b.parameterizedExistenceLookupWithNested(query.Subqueries[0], query.Tables[0], query.Subqueries[0].Query.Tables[0],
		nil, nil, true, designPrefix, RecommendationOptimizeOptions(), nil)
	require.NotNil(t, popPrefix, "prefix index should bind customer_id with status as a residual filter")
	require.Equal(t, 1, popPrefix.lookup.Details["matched_prefix"], "prefix index status(4) must not be treated as exact full-width matched_prefix == 2")
	require.Equal(t, false, popPrefix.lookup.Details["local_predicates_covered"])
	require.NotNil(t, popPrefix.binding)
	require.False(t, popPrefix.binding.CoveringProbe)
	require.Len(t, popPrefix.binding.TableResidualPreds, 1)
	require.Equal(t, EvidenceHeuristic, popPrefix.tier, "partial prefix lookup must not qualify for statistical LIMIT early-stop")

	lookupPrefix, _, _, _ := b.chooseBoundRef(query.Subqueries[0].Query.Tables[0], query.Subqueries[0].Correlations, nil,
		designPrefix, &PlanNode{}, RecommendationOptimizeOptions(), 0, nil, nil)
	require.Equal(t, 1, lookupPrefix.Details["matched_prefix"], "chooseBoundRef must stop prefix before prefix-only status(4)")
	require.Equal(t, false, lookupPrefix.Details["local_predicates_covered"])

	// Full-width index (customer_id, status) MUST satisfy matched_prefix == 2 and cost less.
	makeIndex("idx_full_status", true)
	designFull := NewPhysicalDesign(infos)
	popFull := b.parameterizedExistenceLookupWithNested(query.Subqueries[0], query.Tables[0], query.Subqueries[0].Query.Tables[0],
		nil, nil, true, designFull, RecommendationOptimizeOptions(), nil)
	require.NotNil(t, popFull, "full-width index must satisfy exact matched_prefix == 2")
	require.Equal(t, 2, popFull.lookup.Details["matched_prefix"])
	require.Equal(t, true, popFull.lookup.Details["local_predicates_covered"])
	require.Equal(t, EvidenceStatistical, popFull.tier)
	require.Less(t, popFull.lookup.TotalCost, popPrefix.lookup.TotalCost)
}

func TestExistenceCompositePrimaryKeyConstantFoldingEnablesEarlyStop(t *testing.T) {
	scenario := indexmatrix.Select(t, "SQ09-B", false)[0]
	build := func(t *testing.T, sql string) *existenceProbe {
		t.Helper()
		tables := make(map[string]*db.TableInfo)
		for _, info := range indexmatrix.Infos(scenario) {
			tables[info.Meta.Name] = info
		}
		customers, orders := tables["customers"], tables["orders"]
		customers.Meta.Rows, customers.Stats.TotalRows = 10000, 10000
		orders.Meta.Rows, orders.Stats.TotalRows = 50000, 50000
		// Replace single-column PK(id) with composite PK(tenant_id, id) where
		// id repeats across tenants (NDV = 1000 < 10000), but is strictly unique
		// once tenant_id = 1001 is fixed.
		customers.GetColumnStats("id").DistinctCount = 1000
		customers.Stats.Histograms["tenant_id"] = &db.Histogram{DataType: "numeric", HistogramType: "singleton", SamplingRate: 1, Buckets: []db.HistogramBucket{
			{LowerBound: int64(1001), UpperBound: int64(1001), DistinctCount: 1, Frequency: 0.1},
			{LowerBound: int64(1002), UpperBound: int64(1002), DistinctCount: 1, Frequency: 1.0},
		}}
		orders.GetColumnStats("customer_id").DistinctCount = 1000
		compPKMeta := &db.TableIndexMeta{
			Table: "customers", Name: "PRIMARY",
			Columns: []*db.IndexColMeta{
				{IndexName: "PRIMARY", ColumnName: "tenant_id", ColumnNameL: "tenant_id", IsPrimary: true, IsUnique: true, SeqInIndex: 1, Cardinality: 10},
				{IndexName: "PRIMARY", ColumnName: "id", ColumnNameL: "id", IsPrimary: true, IsUnique: true, SeqInIndex: 2, Cardinality: 10000},
			},
		}
		compPKStats := &db.IndexStats{
			Name: "PRIMARY", IsPrimary: true, IsUnique: true, Cardinality: 10000, PrefixCardinalities: []int64{10, 10000},
			Columns: []*db.IndexColumn{
				{Name: "tenant_id", NameL: "tenant_id", Position: 1},
				{Name: "id", NameL: "id", Position: 2},
			},
		}
		customers.Indexes = []*db.TableIndexInfo{{Meta: compPKMeta, Stats: compPKStats}}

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
		design := NewPhysicalDesign(infos)
		idx, err := orders.BuildVirtualIndex("orders", []string{"customer_id"}, false)
		require.NoError(t, err)
		design.Tables[relation.Key{Database: indexmatrix.Database, Table: "orders"}].AddedIndexes = []*db.VirtualIndex{idx}
		b := NewInternalWhatIfBackend(nil, infos)
		return b.buildExistenceProbe(query.Subqueries[0], query.Tables[0], design, RecommendationOptimizeOptions(), 5)
	}

	full := &AccessPathEstimate{OutputRows: 1000, RowsExamined: 1000, RunCost: 100, TotalCost: 100}

	// Qualifying variant: tenant_id = 1001 folds the leading column of composite PK(tenant_id, id),
	// making id strictly unique in the filtered stream and enabling LIMIT early stop.
	probeFixed := build(t, "SELECT c.id FROM customers c WHERE c.tenant_id = 1001 AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id) ORDER BY c.id LIMIT 10")
	require.NotNil(t, probeFixed)
	require.False(t, probeFixed.repeatedBindings, "composite PK(tenant_id, id) with fixed tenant_id=1001 proves id is unique")
	require.Less(t, costExistencePrefix(full, probeFixed, 10).bindings, int64(1000), "unique residual PK suffix must allow LIMIT early stop")

	// Counterexample: without fixing tenant_id, id can repeat across tenants -> no early stop.
	probeUnfixed := build(t, "SELECT c.id FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id) ORDER BY c.id LIMIT 10")
	require.NotNil(t, probeUnfixed)
	require.True(t, probeUnfixed.repeatedBindings, "without fixing tenant_id, id is not unique under composite PK(tenant_id, id)")
	require.Equal(t, int64(1000), costExistencePrefix(full, probeUnfixed, 10).bindings)
}

func TestExistenceStringCorrelationKeys(t *testing.T) {
	scenario := indexmatrix.Select(t, "SQ09-B", false)[0]
	const sql = "SELECT c.id FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_code = c.customer_code)"

	run := func(t *testing.T, outerCol, innerCol *db.TableColumnMeta, outerUnique, innerFullWidth bool, outerNDV, innerNDV int64) *existenceLookupPopulation {
		t.Helper()
		tables := make(map[string]*db.TableInfo)
		for _, info := range indexmatrix.Infos(scenario) {
			tables[info.Meta.Name] = info
		}
		customers, orders := tables["customers"], tables["orders"]
		customers.Meta.Rows, customers.Stats.TotalRows = 1000, 1000
		orders.Meta.Rows, orders.Stats.TotalRows = 2000, 2000
		customers.Meta.Columns = append(customers.Meta.Columns, outerCol)
		if customers.Meta.ColumnMap != nil {
			customers.Meta.ColumnMap.Set(outerCol.NameL, outerCol)
		}
		orders.Meta.Columns = append(orders.Meta.Columns, innerCol)
		if orders.Meta.ColumnMap != nil {
			orders.Meta.ColumnMap.Set(innerCol.NameL, innerCol)
		}
		customers.Stats.Columns = append(customers.Stats.Columns, &db.ColumnStats{Name: "customer_code", DistinctCount: outerNDV})
		customers.Stats.InitColumnsMap()
		orders.Stats.Columns = append(orders.Stats.Columns, &db.ColumnStats{Name: "customer_code", DistinctCount: innerNDV})
		orders.Stats.InitColumnsMap()

		if outerUnique {
			fullTrue := true
			ukMeta := &db.TableIndexMeta{
				Table: "customers", Name: "uk_customer_code",
				Columns: []*db.IndexColMeta{{
					IndexName: "uk_customer_code", ColumnName: "customer_code", ColumnNameL: "customer_code",
					IsUnique: true, SeqInIndex: 1, Cardinality: outerNDV,
				}},
			}
			ukStats := &db.IndexStats{
				Name: "uk_customer_code", IsUnique: true, Cardinality: outerNDV, PrefixCardinalities: []int64{outerNDV},
				Columns: []*db.IndexColumn{{Name: "customer_code", NameL: "customer_code", Position: 1}},
			}
			customers.Indexes = append(customers.Indexes, (&db.TableIndexInfo{Meta: ukMeta, Stats: ukStats}).WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
				"customer_code": {FullWidth: &fullTrue, Collation: "A", IndexType: "BTREE"},
			}))
		}

		widthFlag := innerFullWidth
		idxMeta := &db.TableIndexMeta{
			Table: "orders", Name: "idx_orders_customer_code",
			Columns: []*db.IndexColMeta{{
				IndexName: "idx_orders_customer_code", ColumnName: "customer_code", ColumnNameL: "customer_code",
				SeqInIndex: 1, Cardinality: innerNDV,
			}},
		}
		idxStats := &db.IndexStats{
			Name: "idx_orders_customer_code", Cardinality: innerNDV, PrefixCardinalities: []int64{innerNDV},
			Columns: []*db.IndexColumn{{Name: "customer_code", NameL: "customer_code", Position: 1}},
		}
		orders.Indexes = append(orders.Indexes, (&db.TableIndexInfo{Meta: idxMeta, Stats: idxStats}).WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
			"customer_code": {FullWidth: &widthFlag, Collation: "A", IndexType: "BTREE"},
		}))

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
		design := NewPhysicalDesign(infos)
		b := NewInternalWhatIfBackend(nil, infos)
		return b.parameterizedExistenceLookupWithNested(query.Subqueries[0], query.Tables[0], query.Subqueries[0].Query.Tables[0],
			nil, nil, true, design, RecommendationOptimizeOptions(), nil)
	}

	makeCol := func(dataType, charset, collation string, nullable bool) *db.TableColumnMeta {
		return &db.TableColumnMeta{
			Name:             "customer_code",
			NameL:            "customer_code",
			DataType:         dataType,
			ColumnType:       dataType + "(64)",
			DataTypeClass:    db.ColumnDataTypeString,
			CharacterSetName: charset,
			CollationName:    collation,
			IsNullable:       nullable,
		}
	}

	t.Run("qualifying_unique_varchar", func(t *testing.T) {
		pop := run(t,
			makeCol("varchar", "utf8mb4", "utf8mb4_0900_ai_ci", false),
			makeCol("varchar", "utf8mb4", "utf8mb4_0900_ai_ci", false),
			true, true, 1000, 500)
		require.NotNil(t, pop)
		require.Equal(t, 1, pop.lookup.Details["matched_prefix"])
		require.False(t, pop.repeatedBindings)
		require.InDelta(t, 0.5, pop.coverage, 1e-12)
		require.InDelta(t, 2.0, pop.mean, 1e-12)
	})

	t.Run("qualifying_repeated_varchar", func(t *testing.T) {
		pop := run(t,
			makeCol("varchar", "utf8mb4", "utf8mb4_0900_ai_ci", false),
			makeCol("varchar", "utf8mb4", "utf8mb4_0900_ai_ci", false),
			false, true, 250, 500)
		require.NotNil(t, pop)
		require.True(t, pop.repeatedBindings)
		require.InDelta(t, 1.0, pop.coverage, 1e-12)
		require.InDelta(t, 8.0, pop.mean, 1e-12)
	})

	t.Run("qualifying_char", func(t *testing.T) {
		pop := run(t,
			makeCol("char", "utf8mb4", "utf8mb4_bin", false),
			makeCol("char", "utf8mb4", "utf8mb4_bin", false),
			true, true, 1000, 500)
		require.NotNil(t, pop)
		require.InDelta(t, 0.5, pop.coverage, 1e-12)
		require.InDelta(t, 2.0, pop.mean, 1e-12)
	})

	for _, tc := range []struct {
		name           string
		outer, inner   *db.TableColumnMeta
		innerFullWidth bool
	}{
		{
			name:           "collation_mismatch",
			outer:          makeCol("varchar", "utf8mb4", "utf8mb4_0900_ai_ci", false),
			inner:          makeCol("varchar", "utf8mb4", "utf8mb4_bin", false),
			innerFullWidth: true,
		},
		{
			name:           "charset_mismatch",
			outer:          makeCol("varchar", "utf8mb4", "utf8mb4_bin", false),
			inner:          makeCol("varchar", "latin1", "latin1_bin", false),
			innerFullWidth: true,
		},
		{
			name:           "missing_collation",
			outer:          makeCol("varchar", "utf8mb4", "", false),
			inner:          makeCol("varchar", "utf8mb4", "", false),
			innerFullWidth: true,
		},
		{
			name:           "char_vs_varchar",
			outer:          makeCol("char", "utf8mb4", "utf8mb4_bin", false),
			inner:          makeCol("varchar", "utf8mb4", "utf8mb4_bin", false),
			innerFullWidth: true,
		},
		{
			name:           "prefix_index_rejected",
			outer:          makeCol("varchar", "utf8mb4", "utf8mb4_0900_ai_ci", false),
			inner:          makeCol("varchar", "utf8mb4", "utf8mb4_0900_ai_ci", false),
			innerFullWidth: false,
		},
	} {
		t.Run("counterexample/"+tc.name, func(t *testing.T) {
			pop := run(t, tc.outer, tc.inner, true, tc.innerFullWidth, 1000, 500)
			require.Nil(t, pop)
		})
	}

	t.Run("nullable_correlation_downgrades_to_heuristic_no_early_stop", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			outer, inner *db.TableColumnMeta
		}{
			{
				name:  "nullable_inner",
				outer: makeCol("varchar", "utf8mb4", "utf8mb4_0900_ai_ci", false),
				inner: makeCol("varchar", "utf8mb4", "utf8mb4_0900_ai_ci", true),
			},
			{
				name:  "nullable_outer",
				outer: makeCol("varchar", "utf8mb4", "utf8mb4_0900_ai_ci", true),
				inner: makeCol("varchar", "utf8mb4", "utf8mb4_0900_ai_ci", false),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pop := run(t, tc.outer, tc.inner, true, true, 1000, 500)
				require.NotNil(t, pop)
				require.True(t, pop.hasNullableSide)
				require.Equal(t, EvidenceHeuristic, pop.tier)
			})
		}
	})
}

func TestEstimateExistencePopulationPure(t *testing.T) {
	makeInfo := func(rows int64, col string, ndv int64) *db.TableInfo {
		stats := &db.TableStats{
			TotalRows: rows,
			Columns:   []*db.ColumnStats{{Name: col, DistinctCount: ndv}},
		}
		stats.InitColumnsMap()
		return &db.TableInfo{
			Meta:  &db.TableMeta{Rows: rows},
			Stats: stats,
		}
	}

	t.Run("ndv_coverage_and_mean", func(t *testing.T) {
		req := existenceLookupRequest{
			parentInfo: makeInfo(1000, "k", 400),
			info:       makeInfo(2000, "k", 200),
		}
		spec := &existenceLookupSpec{
			parentKey:         "k",
			innerKey:          "k",
			parentSelectivity: 1,
			innerSelectivity:  0.5, // filteredRows = 1000
		}
		pop := estimateExistencePopulation(req, spec, &PlanNode{}, false)
		require.NotNil(t, pop)
		require.True(t, pop.repeatedBindings)
		require.InDelta(t, 0.5, pop.coverage, 1e-12) // min(200, 1000) / 400
		require.InDelta(t, 2.5, pop.mean, 1e-12)     // 1000 / 400
	})

	t.Run("unique_equality_caps_mean_by_coverage", func(t *testing.T) {
		req := existenceLookupRequest{
			parentInfo: makeInfo(1000, "k", 400),
			info:       makeInfo(2000, "k", 200),
		}
		spec := &existenceLookupSpec{
			parentKey:         "k",
			innerKey:          "k",
			parentSelectivity: 1,
			innerSelectivity:  0.5,
		}
		lookup := &PlanNode{Details: map[string]any{"ref_fanout_basis": "unique_equality"}}
		pop := estimateExistencePopulation(req, spec, lookup, false)
		require.NotNil(t, pop)
		require.InDelta(t, 0.5, pop.coverage, 1e-12)
		require.InDelta(t, 0.5, pop.mean, 1e-12)
	})

	t.Run("zero_filtered_rows_short_circuits", func(t *testing.T) {
		req := existenceLookupRequest{
			parentInfo: makeInfo(1000, "k", 400),
			info:       makeInfo(2000, "k", 200),
		}
		spec := &existenceLookupSpec{
			parentKey:         "k",
			innerKey:          "k",
			parentSelectivity: 1,
			innerSelectivity:  0,
		}
		pop := estimateExistencePopulation(req, spec, &PlanNode{}, false)
		require.NotNil(t, pop)
		require.Zero(t, pop.mean)
	})

	t.Run("missing_inner_ndv_returns_nil", func(t *testing.T) {
		req := existenceLookupRequest{
			parentInfo: makeInfo(1000, "k", 400),
			info:       makeInfo(2000, "k", 0),
		}
		spec := &existenceLookupSpec{
			parentKey:         "k",
			innerKey:          "k",
			parentSelectivity: 1,
			innerSelectivity:  1,
		}
		require.Nil(t, estimateExistencePopulation(req, spec, &PlanNode{}, false))
	})
}
