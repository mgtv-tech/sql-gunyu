package cost

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/require"
)

func TestExistingPrefixAndProposedFullKeyCompete(t *testing.T) {
	tables := orderTestTables()
	backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
	cols := []string{"tenant_id", "status"}
	full, prefix := true, false
	existing := func(width *bool, directions []string) *db.VirtualIndex {
		meta := readOrderTestIndex(t, "ix_catalog", cols, directions, []*bool{&full, width}, "BTREE")
		return db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{meta})[0]
	}
	proposed, err := tables["orders"].BuildVirtualIndex("orders", cols, false)
	require.NoError(t, err)
	partial := existing(&prefix, []string{"A", "A"})
	knownFull := existing(&full, []string{"A", "A"})
	unknownMeta := db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{
		readOrderTestIndex(t, "ix_unknown", cols, []string{"", ""}, []*bool{nil, nil}, ""),
	})[0]
	const sql = "SELECT id FROM orders WHERE tenant_id=1001 ORDER BY status LIMIT 2"
	for _, tc := range []struct {
		name      string
		catalog   *db.VirtualIndex
		survivors int
	}{
		{"known prefix", partial, 2},
		{"full ascending duplicate", knownFull, 1},
		{"different physical direction", existing(&full, []string{"A", "D"}), 2},
		{"unknown catalog metadata", unknownMeta, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := NewPhysicalDesign(keyedTableInfos(tables))
			key := relation.Key{Database: indexmatrix.Database, Table: "orders"}
			td := d.Tables[key]
			td.ExistingIndexes = []*db.VirtualIndex{tc.catalog}
			td.AddedIndexes = []*db.VirtualIndex{proposed}
			require.Len(t, d.AvailableIndexes(key), tc.survivors)
		})
	}
	before := optimizeOrderTest(t, backend, tables, sql, partial)
	after := optimizeOrderTest(t, backend, tables, sql, partial, proposed)
	require.True(t, before.Valid, "%v", before.Unsupported)
	require.True(t, after.Valid, "%v", after.Unsupported)
	require.Equal(t, int64(2), before.OutputRows)
	require.Equal(t, before.OutputRows, after.OutputRows)
	require.NotNil(t, findCorrelatedSubqueryTestPlanNode(before.Root, PlanSort))
	require.Nil(t, findCorrelatedSubqueryTestPlanNode(after.Root, PlanSort))
	require.Equal(t, proposed.Name, after.UsedIndexes[0].Name)
	require.Less(t, after.TotalCost, before.TotalCost)
	require.Less(t, after.RowsExamined, before.RowsExamined)
	t.Logf("same-column full key: output %d/%d, examined %d/%d, cost %.4f/%.4f", before.OutputRows, after.OutputRows, before.RowsExamined, after.RowsExamined, before.TotalCost, after.TotalCost)
	duplicate := optimizeOrderTest(t, backend, tables, sql, knownFull, proposed)
	require.True(t, duplicate.Valid)
	require.Equal(t, knownFull.Name, duplicate.UsedIndexes[0].Name)
	require.Nil(t, findCorrelatedSubqueryTestPlanNode(duplicate.Root, PlanSort))
}

func TestExistingNonEquivalentIndexWithSameNameDoesNotSuppressProposedFullKey(t *testing.T) {
	tables := orderTestTables()
	backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
	cols := []string{"tenant_id", "status"}
	const collidingName = "idx_orders_tenant_id_status"
	full, prefix := true, false
	existing := func(width *bool, directions []string, method string) *db.VirtualIndex {
		meta := readOrderTestIndex(t, collidingName, cols, directions, []*bool{&full, width}, method)
		return db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{meta})[0]
	}

	// Build a hypothetical index whose Name deliberately collides with the existing index.
	proposed, err := db.CreateVirtualIndex("orders", cols, nil, false)
	require.NoError(t, err)
	require.Equal(t, collidingName, proposed.Name)
	key := relation.Key{Database: indexmatrix.Database, Table: "orders"}
	const sql = "SELECT id FROM orders WHERE tenant_id=1001 ORDER BY status LIMIT 2"

	for _, tc := range []struct {
		name      string
		catalog   *db.VirtualIndex
		survivors int
	}{
		{"same-name prefix index", existing(&prefix, []string{"A", "A"}, "BTREE"), 2},
		{"same-name desc index", existing(&full, []string{"A", "D"}, "BTREE"), 2},
		{"same-name hash index", existing(&full, []string{"A", "A"}, "HASH"), 2},
		{"same-name unknown catalog metadata", existing(nil, []string{"", ""}, ""), 2},
		{"same-name full ascending duplicate counterexample", existing(&full, []string{"A", "A"}, "BTREE"), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := NewPhysicalDesign(keyedTableInfos(tables))
			base.Tables[key].ExistingIndexes = []*db.VirtualIndex{tc.catalog}

			withProposed := base.Clone()
			withProposed.Tables[key].AddedIndexes = []*db.VirtualIndex{proposed}

			avail := withProposed.AvailableIndexes(key)
			require.Len(t, avail, tc.survivors)
			require.Equal(t, collidingName, proposed.Name, "AvailableIndexes must not mutate caller VirtualIndex in place")
			if tc.survivors == 2 {
				require.NotEqual(t, avail[0].Name, avail[1].Name, "available indexes on one table must have distinct names")
				require.NotEqual(t, base.Fingerprint(), withProposed.Fingerprint(), "adding non-duplicate hypothetical key must change design fingerprint")
			} else {
				require.Equal(t, base.Fingerprint(), withProposed.Fingerprint(), "duplicate full-width ascending key must keep baseline fingerprint")
			}
		})
	}

	partial := existing(&prefix, []string{"A", "A"}, "BTREE")
	before := optimizeOrderTest(t, backend, tables, sql, partial)
	after := optimizeOrderTest(t, backend, tables, sql, partial, proposed)
	require.True(t, before.Valid, "%v", before.Unsupported)
	require.True(t, after.Valid, "%v", after.Unsupported)
	require.Equal(t, before.OutputRows, after.OutputRows)
	require.NotNil(t, findCorrelatedSubqueryTestPlanNode(before.Root, PlanSort))
	require.Nil(t, findCorrelatedSubqueryTestPlanNode(after.Root, PlanSort))
	require.NotEqual(t, collidingName, after.UsedIndexes[0].Name, "winning hypothetical index must have a disambiguated name distinct from existing prefix index")
	require.Less(t, after.TotalCost, before.TotalCost)
	require.Less(t, after.RowsExamined, before.RowsExamined)
}
