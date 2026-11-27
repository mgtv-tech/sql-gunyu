package cost

import (
	"context"
	"fmt"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/require"
)

func TestExistingIndexOrderKeyEvidence(t *testing.T) {
	tables := orderTestTables()
	backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
	known := func(b bool) *bool { return &b }
	for _, tc := range []struct {
		name          string
		keys, dirs    []string
		widths        []*bool
		order, where  string
		valid, sorted bool
	}{
		{"full forward", []string{"tenant_id", "status"}, []string{"A", "A"}, []*bool{known(true), known(true)}, "status ASC", "tenant_id=1001", true, false},
		{"full backward", []string{"tenant_id", "status"}, []string{"D", "A"}, []*bool{known(true), known(true)}, "status DESC", "tenant_id=1001", true, false},
		{"truncated cannot order abcZ and abcA", []string{"tenant_id", "status"}, []string{"A", "A"}, []*bool{known(true), known(false)}, "status DESC", "tenant_id=1001", true, true},
		{"old width missing", []string{"tenant_id", "status"}, []string{"", ""}, []*bool{nil, nil}, "status ASC", "tenant_id=1001", false, false},
		{"fixed truncated leading field", []string{"status", "priority", "tenant_id"}, []string{"D", "D", "A"}, []*bool{known(false), known(true), known(true)}, "priority ASC,tenant_id DESC", "status='PAID'", true, true},
		{"fixed full leading field", []string{"status", "priority", "tenant_id"}, []string{"D", "D", "A"}, []*bool{known(true), known(true), known(true)}, "priority ASC,tenant_id DESC", "status='PAID'", true, false},
		{"direction mismatch", []string{"status", "priority", "tenant_id"}, []string{"A", "D", "A"}, []*bool{known(true), known(true), known(true)}, "priority DESC,tenant_id DESC", "status='PAID'", true, true},
		{"later gap defeats uncertain first key", []string{"status", "priority", "tenant_id"}, []string{"", "", ""}, []*bool{nil, nil, nil}, "status,tenant_id", "id>0", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			index := db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{readOrderTestIndex(t, "ix_order", tc.keys, tc.dirs, tc.widths, "BTREE")})[0]
			sql := fmt.Sprintf("SELECT id FROM orders AS purchase FORCE INDEX (ix_order) WHERE %s ORDER BY %s LIMIT 2", tc.where, tc.order)
			plan := optimizeOrderTest(t, backend, tables, sql, index)
			require.Equal(t, tc.valid, plan.Valid, "%s: %v", sql, plan.Unsupported)
			if !tc.valid {
				require.True(t, plan.UnsupportedScope)
				return
			}
			require.Equal(t, int64(2), plan.OutputRows)
			require.Equal(t, tc.sorted, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanSort) != nil)
			if !tc.sorted {
				require.Equal(t, "ix_order", plan.UsedIndexes[0].Name)
				require.NotEmpty(t, plan.Root.Properties.Ordering)
			}
		})
	}
}

func readOrderTestIndex(t *testing.T, name string, cols, dirs []string, widths []*bool, method string) *db.TableIndexInfo {
	t.Helper()
	conn, mock, closeDB := newShadowMockDB(t)
	t.Cleanup(closeDB)
	rows := sqlmock.NewRows([]string{"index_name", "column_name", "is_unique", "is_primary", "seq_in_index", "cardinality", "full_width", "key_direction", "index_type"})
	for i, k := range cols {
		var width any
		if widths[i] != nil {
			width = *widths[i]
		}
		rows.AddRow(name, k, name == "PRIMARY", name == "PRIMARY", i+1, 100, width, dirs[i], method)
	}
	mock.ExpectQuery("SELECT.*FROM INFORMATION_SCHEMA.STATISTICS").WithArgs(indexmatrix.Database, "orders").WillReturnRows(rows)
	meta, err := db.GetIndexMeta(context.Background(), conn, indexmatrix.Database, "orders")
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	return &db.TableIndexInfo{Meta: meta.Get(name)}
}

func orderTestTables() map[string]*db.TableInfo {
	scenario := indexmatrix.ReviewCasesByPrefix("SQ09")[0]
	tables := map[string]*db.TableInfo{}
	for _, info := range indexmatrix.Infos(scenario) {
		tables[info.Meta.Name] = info
	}
	return tables
}

func optimizeOrderTest(t *testing.T, backend *InternalWhatIfBackend, tables map[string]*db.TableInfo, sql string, indexes ...*db.VirtualIndex) *QueryPlanEstimate {
	t.Helper()
	stmt := testParseSQLToNode(t, sql)
	stmt.SetText(sql)
	root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
	require.NoError(t, err)
	q, err := BuildLogicalQuery(stmt, root)
	require.NoError(t, err)
	d := NewPhysicalDesign(keyedTableInfos(tables))
	if indexes != nil {
		td := d.Tables[logicalRelationKey(q.Tables[0])]
		td.ExistingIndexes = nil
		for _, index := range indexes {
			if index.Exist {
				td.ExistingIndexes = append(td.ExistingIndexes, index)
			} else {
				td.AddedIndexes = append(td.AddedIndexes, index)
			}
		}
	}
	opts := RecommendationOptimizeOptions()
	opts.PlanConstraints = BuildPlanConstraints(root)
	plan, err := backend.Optimize(context.Background(), q, d, opts)
	require.NoError(t, err)
	return plan
}

func TestExistingOrderEvidenceCacheAndMethod(t *testing.T) {
	tables := orderTestTables()
	orders := tables["orders"]
	cache := newContractPlanCache(t, &OptimizationCacheConfig{MaxEntries: 16})
	query := "SELECT id FROM orders FORCE INDEX (ix_order) WHERE tenant_id=1001 ORDER BY status DESC LIMIT 2"
	full, prefix := true, false
	var fullCost float64
	for _, tc := range []struct {
		name, method, engine, direction string
		width                           *bool
		valid, sorted                   bool
		scan                            string
	}{
		{"full BTREE", "BTREE", "InnoDB", "A", &full, true, false, "BACKWARD"},
		{"prefix", "BTREE", "InnoDB", "A", &prefix, true, true, ""},
		{"historical missing width", "BTREE", "InnoDB", "A", nil, false, false, ""},
		{"descending", "BTREE", "InnoDB", "D", &full, true, false, "FORWARD"},
		{"HASH", "HASH", "MEMORY", "", &full, true, true, ""},
		{"unknown MEMORY method", "", "MEMORY", "", &full, false, false, ""},
		{"known MEMORY method", "BTREE", "MEMORY", "", &full, true, false, ""},
		{"full BTREE revisited", "BTREE", "InnoDB", "A", &full, true, false, "BACKWARD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orders.Meta.Engine = tc.engine
			idx := readOrderTestIndex(t, "ix_order", []string{"tenant_id", "status"}, []string{"", tc.direction}, []*bool{nil, tc.width}, tc.method)
			index := db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{idx})[0]
			backend := NewInternalWhatIfBackendWithCache(nil, keyedTableInfos(tables), cache)
			p := optimizeOrderTest(t, backend, tables, query, index)
			require.Equal(t, tc.valid, p.Valid, "%v", p.Unsupported)
			if !tc.valid {
				require.True(t, p.UnsupportedScope)
				return
			}
			require.Equal(t, tc.sorted, findCorrelatedSubqueryTestPlanNode(p.Root, PlanSort) != nil)
			if tc.name == "full BTREE" {
				fullCost = p.TotalCost
			}
			if tc.name == "prefix" {
				require.Greater(t, p.TotalCost, fullCost, "the sorted alternative reads the full qualifying population")
			}
			if !tc.sorted {
				require.Equal(t, int64(2), p.OutputRows)
				leaf := findCorrelatedSubqueryTestPlanNode(p.Root, PlanIndexScan)
				require.NotNil(t, leaf)
				if tc.scan != "" {
					require.Equal(t, tc.scan, leaf.Details["scan_direction"])
				}
			}
		})
	}
	require.Greater(t, cache.stats().Hits, int64(0))
}

func TestExistingOrderUncompetitiveUnknown(t *testing.T) {
	tables := orderTestTables()
	orders := tables["orders"]
	index := readOrderTestIndex(t, "ix_order", []string{"status"}, []string{""}, []*bool{nil}, "")
	unknown := db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{index})[0]
	backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
	p := optimizeOrderTest(t, backend, tables, "SELECT id FROM orders WHERE id=17 ORDER BY status LIMIT 2", orders.PrimaryIndex(), unknown)
	require.True(t, p.Valid, "%v", p.Unsupported)
	require.Equal(t, "PRIMARY", p.UsedIndexes[0].Name)
	require.Equal(t, int64(1), p.OutputRows)
}

func TestInnoDBImplicitPrimaryOrder(t *testing.T) {
	tables := orderTestTables()
	orders := tables["orders"]
	full := true
	index := db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{readOrderTestIndex(t, "ix_order", []string{"tenant_id", "status"}, []string{"A", "A"}, []*bool{&full, &full}, "BTREE")})[0]
	for _, tc := range []struct {
		name, pkDir, switches, order, scan string
		valid, sorted                      bool
	}{
		{"descending clustered key", "D", "on", "status ASC,id DESC", "FORWARD", true, false},
		{"reverse traversal", "D", "on", "status DESC,id ASC", "BACKWARD", true, false},
		{"opposing directions", "D", "on", "status ASC,id ASC", "", true, true},
		{"index extensions disabled", "D", "off", "status ASC,id DESC", "", true, true},
		{"old primary key direction missing", "", "on", "status ASC,id DESC", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orders.Stats.OptimizerSwitches = db.ParseOptimizerSwitch("use_index_extensions=" + tc.switches)
			orders.Indexes[0].Meta = readOrderTestIndex(t, "PRIMARY", []string{"id"}, []string{tc.pkDir}, []*bool{&full}, "BTREE").Meta
			backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
			sql := "SELECT id FROM orders FORCE INDEX(ix_order) WHERE tenant_id=1001 ORDER BY " + tc.order + " LIMIT 2"
			check := func(p *QueryPlanEstimate) {
				require.Equal(t, tc.valid, p.Valid, "%v", p.Unsupported)
				if !tc.valid {
					require.True(t, p.UnsupportedScope)
					return
				}
				require.Equal(t, tc.sorted, findCorrelatedSubqueryTestPlanNode(p.Root, PlanSort) != nil)
				if tc.scan != "" {
					leaf := findCorrelatedSubqueryTestPlanNode(p.Root, PlanIndexScan)
					require.NotNil(t, leaf)
					require.Equal(t, tc.scan, leaf.Details["scan_direction"])
				}
			}
			check(optimizeOrderTest(t, backend, tables, sql, index, orders.PrimaryIndex()))
			// A proposed ascending secondary key also inherits the real PK direction.
			hyp := *index
			hyp.Exist = false
			check(optimizeOrderTest(t, backend, tables, sql, &hyp, orders.PrimaryIndex()))
		})
	}
}

func TestOrderMethodAndPartitionBoundaries(t *testing.T) {
	full, prefix := true, false
	for _, tc := range []struct {
		name, engine, method       string
		cols, dirs                 []string
		widths                     []*bool
		where, order               string
		partitioned, valid, sorted bool
	}{
		{"integer HASH", "MEMORY", "HASH", []string{"priority"}, []string{""}, []*bool{nil}, "id>0", "priority", false, true, true},
		{"old integer on hash-capable engine", "MEMORY", "", []string{"priority"}, []string{""}, []*bool{nil}, "id>0", "priority", false, false, false},
		{"partitioned full fields", "InnoDB", "BTREE", []string{"status", "priority"}, []string{"A", "A"}, []*bool{&full, &full}, "status='PAID'", "priority", true, true, false},
		{"partitioned prefix field", "InnoDB", "BTREE", []string{"status", "priority"}, []string{"A", "A"}, []*bool{&prefix, &full}, "status='PAID'", "priority", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tables := orderTestTables()
			orders := tables["orders"]
			orders.Meta.Engine = tc.engine
			if tc.partitioned {
				orders.Meta.Partitions = []*db.PartitionMeta{{Name: "p0", Rows: orders.GetTableRows()}}
			}
			index := db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{readOrderTestIndex(t, "key1", tc.cols, tc.dirs, tc.widths, tc.method)})[0]
			backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
			p := optimizeOrderTest(t, backend, tables, "SELECT id FROM orders FORCE INDEX(key1) WHERE "+tc.where+" ORDER BY "+tc.order+" LIMIT 2", index)
			require.Equal(t, tc.valid, p.Valid, "%v", p.Unsupported)
			if !tc.valid {
				require.True(t, p.UnsupportedScope)
				return
			}
			require.Equal(t, tc.sorted, findCorrelatedSubqueryTestPlanNode(p.Root, PlanSort) != nil)
		})
	}
}

func TestWhereSubqueryOrderUnknownGate(t *testing.T) {
	full := true
	unknownIdx := func(t *testing.T, name string, cols []string) *db.VirtualIndex {
		t.Helper()
		dirs := make([]string, len(cols))
		widths := make([]*bool, len(cols))
		return db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{
			readOrderTestIndex(t, name, cols, dirs, widths, "BTREE"),
		})[0]
	}
	confirmedIdx := func(t *testing.T, name string, cols []string) *db.VirtualIndex {
		t.Helper()
		dirs := make([]string, len(cols))
		widths := make([]*bool, len(cols))
		for i := range cols {
			dirs[i] = "A"
			widths[i] = &full
		}
		return db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{
			readOrderTestIndex(t, name, cols, dirs, widths, "BTREE"),
		})[0]
	}

	t.Run("not exists with limit triggers missing order evidence", func(t *testing.T) {
		tables := orderTestTables()
		backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
		ix := unknownIdx(t, "ix_order", []string{"tenant_id", "status"})
		sql := "SELECT id FROM orders FORCE INDEX (ix_order) WHERE tenant_id = 1001 AND NOT EXISTS (SELECT 1 FROM customers c WHERE c.id = orders.customer_id AND c.region = 'NORTH') ORDER BY status ASC LIMIT 2"
		p := optimizeOrderTest(t, backend, tables, sql, ix)
		require.False(t, p.Valid, "unknown index order metadata must block quantitative comparison when optimistic ordering beats sorted plan")
		require.True(t, p.UnsupportedScope)
		require.Contains(t, p.Unsupported, missingIndexOrderEvidence)
	})

	t.Run("not exists without limit triggers missing order evidence", func(t *testing.T) {
		tables := orderTestTables()
		backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
		ix := unknownIdx(t, "ix_order", []string{"tenant_id", "status"})
		sql := "SELECT id FROM orders FORCE INDEX (ix_order) WHERE tenant_id = 1001 AND NOT EXISTS (SELECT 1 FROM customers c WHERE c.id = orders.customer_id AND c.region = 'NORTH') ORDER BY status ASC"
		p := optimizeOrderTest(t, backend, tables, sql, ix)
		require.False(t, p.Valid, "unknown index order metadata must also gate non-LIMIT order-preserving WHERE subquery queries")
		require.True(t, p.UnsupportedScope)
		require.Contains(t, p.Unsupported, missingIndexOrderEvidence)
	})

	t.Run("order-breaking hash semijoin does not fail on unknown index order metadata", func(t *testing.T) {
		tables := orderTestTables()
		backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
		ix := unknownIdx(t, "ix_order", []string{"tenant_id", "status"})
		sql := "SELECT id FROM orders FORCE INDEX (ix_order) WHERE tenant_id = 1001 AND customer_id IN (SELECT c.id FROM customers c WHERE c.region = 'NORTH') ORDER BY status ASC"
		p := optimizeOrderTest(t, backend, tables, sql, ix)
		require.True(t, p.Valid, "%v", p.Unsupported)
		require.False(t, p.UnsupportedScope)
		require.NotNil(t, findCorrelatedSubqueryTestPlanNode(p.Root, PlanSort))
	})

	t.Run("confirmed full-width index eliminates sort under not exists", func(t *testing.T) {
		tables := orderTestTables()
		backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
		ix := confirmedIdx(t, "ix_order", []string{"tenant_id", "status"})
		sql := "SELECT id FROM orders FORCE INDEX (ix_order) WHERE tenant_id = 1001 AND NOT EXISTS (SELECT 1 FROM customers c WHERE c.id = orders.customer_id AND c.region = 'NORTH') ORDER BY status ASC LIMIT 2"
		p := optimizeOrderTest(t, backend, tables, sql, ix)
		require.True(t, p.Valid, "%v", p.Unsupported)
		require.False(t, p.UnsupportedScope)
		require.Nil(t, findCorrelatedSubqueryTestPlanNode(p.Root, PlanSort))
		require.Equal(t, "ix_order", p.UsedIndexes[0].Name)
	})

	t.Run("uncompetitive unknown index does not fail when confirmed primary wins", func(t *testing.T) {
		tables := orderTestTables()
		orders := tables["orders"]
		backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
		ix := unknownIdx(t, "ix_status_unknown", []string{"status"})
		sql := "SELECT id FROM orders WHERE id = 17 AND NOT EXISTS (SELECT 1 FROM customers c WHERE c.id = orders.customer_id AND c.region = 'NORTH') ORDER BY status ASC LIMIT 2"
		p := optimizeOrderTest(t, backend, tables, sql, ix, orders.PrimaryIndex())
		require.True(t, p.Valid, "%v", p.Unsupported)
		require.False(t, p.UnsupportedScope)
		require.Equal(t, "PRIMARY", p.UsedIndexes[0].Name)
	})

	t.Run("cheaper confirmed ordered index dominates earlier unknown index", func(t *testing.T) {
		tables := orderTestTables()
		backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
		ixUnknown := unknownIdx(t, "ix_a_unknown", []string{"status", "created_at"})
		ixConfirmed := confirmedIdx(t, "ix_z_confirmed", []string{"tenant_id", "status", "created_at"})
		sql := "SELECT id FROM orders WHERE tenant_id = 1001 AND status = 'PAID' AND NOT EXISTS (SELECT 1 FROM customers c WHERE c.id = orders.customer_id AND c.region = 'NORTH') ORDER BY created_at DESC LIMIT 2"
		p := optimizeOrderTest(t, backend, tables, sql, ixUnknown, ixConfirmed)
		require.True(t, p.Valid, "%v", p.Unsupported)
		require.False(t, p.UnsupportedScope)
		require.Nil(t, findCorrelatedSubqueryTestPlanNode(p.Root, PlanSort))
		require.Equal(t, "ix_z_confirmed", p.UsedIndexes[0].Name)
	})
}

func TestWhereSubqueryMultiPartitionRetainsSort(t *testing.T) {
	full := true
	makePartitionedTables := func() map[string]*db.TableInfo {
		tables := orderTestTables()
		orders := tables["orders"]
		perPart := orders.GetTableRows() / 4
		orders.Meta.Partitions = []*db.PartitionMeta{
			{Name: "p0", Method: "HASH", Expression: "id", Rows: perPart},
			{Name: "p1", Method: "HASH", Expression: "id", Rows: perPart},
			{Name: "p2", Method: "HASH", Expression: "id", Rows: perPart},
			{Name: "p3", Method: "HASH", Expression: "id", Rows: orders.GetTableRows() - 3*perPart},
		}
		return tables
	}

	t.Run("multi-partition scan with not exists retains PlanSort", func(t *testing.T) {
		tables := makePartitionedTables()
		backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
		ix := db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{
			readOrderTestIndex(t, "ix_order", []string{"tenant_id", "status"}, []string{"A", "A"}, []*bool{&full, &full}, "BTREE"),
		})[0]
		sql := "SELECT id FROM orders FORCE INDEX (ix_order) WHERE tenant_id = 1001 AND NOT EXISTS (SELECT 1 FROM customers c WHERE c.id = orders.customer_id AND c.region = 'NORTH') ORDER BY status ASC LIMIT 2"
		p := optimizeOrderTest(t, backend, tables, sql, ix)
		require.True(t, p.Valid, "%v", p.Unsupported)
		require.False(t, p.UnsupportedScope)
		require.NotNil(t, findCorrelatedSubqueryTestPlanNode(p.Root, PlanSort), "multi-partition index scan must not eliminate PlanSort")
		leaf := findCorrelatedSubqueryTestPlanNode(p.Root, PlanIndexScan)
		require.NotNil(t, leaf)
		require.Empty(t, leaf.Properties.Ordering)
	})

	t.Run("multi-partition scan with exists retains PlanSort", func(t *testing.T) {
		tables := makePartitionedTables()
		backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
		ix := db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{
			readOrderTestIndex(t, "ix_order", []string{"tenant_id", "status"}, []string{"A", "A"}, []*bool{&full, &full}, "BTREE"),
		})[0]
		sql := "SELECT id FROM orders FORCE INDEX (ix_order) WHERE tenant_id = 1001 AND EXISTS (SELECT 1 FROM order_items i WHERE i.order_id = orders.id AND i.sku_id = 9001) ORDER BY status ASC LIMIT 2"
		p := optimizeOrderTest(t, backend, tables, sql, ix)
		require.True(t, p.Valid, "%v", p.Unsupported)
		require.False(t, p.UnsupportedScope)
		require.NotNil(t, findCorrelatedSubqueryTestPlanNode(p.Root, PlanSort), "multi-partition index scan must not eliminate PlanSort under EXISTS")
	})

	t.Run("single pruned partition eliminates PlanSort under not exists", func(t *testing.T) {
		tables := makePartitionedTables()
		backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
		ix := db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{
			readOrderTestIndex(t, "ix_order", []string{"tenant_id", "status"}, []string{"A", "A"}, []*bool{&full, &full}, "BTREE"),
		})[0]
		sql := "SELECT id FROM orders PARTITION (p0) FORCE INDEX (ix_order) WHERE tenant_id = 1001 AND NOT EXISTS (SELECT 1 FROM customers c WHERE c.id = orders.customer_id AND c.region = 'NORTH') ORDER BY status ASC LIMIT 2"
		p := optimizeOrderTest(t, backend, tables, sql, ix)
		require.True(t, p.Valid, "%v", p.Unsupported)
		require.False(t, p.UnsupportedScope)
		require.Nil(t, findCorrelatedSubqueryTestPlanNode(p.Root, PlanSort), "single-partition scan with confirmed full-width index should eliminate PlanSort")
	})

	t.Run("multi-partition unknown index metadata does not fail with missing order evidence", func(t *testing.T) {
		tables := makePartitionedTables()
		backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
		ix := db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{
			readOrderTestIndex(t, "ix_order", []string{"tenant_id", "status"}, []string{"", ""}, []*bool{nil, nil}, "BTREE"),
		})[0]
		sql := "SELECT id FROM orders FORCE INDEX (ix_order) WHERE tenant_id = 1001 AND NOT EXISTS (SELECT 1 FROM customers c WHERE c.id = orders.customer_id AND c.region = 'NORTH') ORDER BY status ASC LIMIT 2"
		p := optimizeOrderTest(t, backend, tables, sql, ix)
		require.True(t, p.Valid, "%v", p.Unsupported)
		require.False(t, p.UnsupportedScope)
		require.NotNil(t, findCorrelatedSubqueryTestPlanNode(p.Root, PlanSort))
	})
}
