package cost

import (
	"context"
	"slices"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/require"
)

func buildPhase3LogicalQuery(t *testing.T, sql string, infos map[string]*db.TableInfo) (*LogicalQuery, map[relation.Key]*db.TableInfo) {
	t.Helper()
	parsed, err := parser.ParseOneStmt(sql)
	require.NoError(t, err)
	stmt := parser.ConvertTiDBStmtToCustom(parsed)
	keyed := make(map[relation.Key]*db.TableInfo, len(infos))
	for name, info := range infos {
		if info.Meta.Schema == "" {
			info.Meta.Schema = "test"
		}
		if info.Meta.Engine == "" {
			info.Meta.Engine = "InnoDB"
		}
		if info.Stats != nil && info.Stats.MySQLVersion.Major == 0 {
			v := util.ParseVersion("8.0.36")
			info.Stats.MySQLVersion = v
			info.Stats.OptimizerSwitches = db.DefaultOptimizerSwitchesFor(&v)
		}
		keyed[relation.Key{Database: info.Meta.Schema, Table: name}] = info
	}
	defaultDB := "test"
	for rk := range keyed {
		defaultDB = rk.Database
		break
	}
	vt, err := explain.NewVirtualTableBuilder().
		WithDefaultDatabase(defaultDB).
		WithCanonicalizer(relation.MustCanonicalizer(1)).
		WithColumnProvider(indexmatrix.Provider{Tables: infos}).
		BuildVirtualTable(stmt)
	require.NoError(t, err)
	q, err := BuildLogicalQuery(stmt, vt)
	require.NoError(t, err)
	return q, keyed
}

func makePhase3TypedTable(name string, rows int64, cols []*db.TableColumnMeta, colStats []*db.ColumnStats) *db.TableInfo {
	info := createTestTableInfo(name, rows)
	info.Meta.Schema = "test"
	info.Meta.Engine = "InnoDB"
	v := util.ParseVersion("8.0.36")
	info.Stats.MySQLVersion = v
	info.Stats.OptimizerSwitches = db.ParseOptimizerSwitchFor(indexmatrix.DefaultOptimizerSwitchString(v), &v)
	info.Meta.Columns = nil
	info.Meta.ColumnMap = collections.NewMap[string, *db.TableColumnMeta]()
	info.Meta.Indexes = collections.NewMap[string, *db.TableIndexMeta]()
	info.Columns = nil
	info.Stats.Columns = nil
	for i, c := range cols {
		c.TableSchema = "test"
		c.TableName = name
		c.OrdinalPosition = uint64(i + 1)
		info.Meta.Columns = append(info.Meta.Columns, c)
		info.Meta.ColumnMap.Set(c.NameL, c)
		cs := colStats[i]
		info.Columns = append(info.Columns, &db.TableColumnInfo{Meta: c, Stats: cs})
		info.Stats.Columns = append(info.Stats.Columns, cs)
	}
	info.Stats.InitColumnsMap()
	pkMeta := &db.TableIndexMeta{
		Name: "PRIMARY", Table: name,
		Columns: []*db.IndexColMeta{{
			IndexName: "PRIMARY", ColumnName: "id", ColumnNameL: "id",
			SeqInIndex: 1, IsPrimary: true, IsUnique: true, Cardinality: rows,
		}},
	}
	pkStats := &db.IndexStats{
		Name: "PRIMARY", IsPrimary: true, IsUnique: true,
		Cardinality: rows, PrefixCardinalities: []int64{rows},
		Columns:    []*db.IndexColumn{{Name: "id", NameL: "id", Position: 1}},
		IndexPages: max(rows/64, 1) + 1, LeafPages: max(rows/64, 1), TreeHeight: 2, KeyLength: 8,
	}
	full := true
	pkIdx := (&db.TableIndexInfo{Meta: pkMeta, Stats: pkStats}).WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
		"id": {FullWidth: &full, Collation: "A", IndexType: "BTREE"},
	})
	info.Meta.Indexes.Set("PRIMARY", pkIdx.Meta)
	info.Indexes = []*db.TableIndexInfo{pkIdx}
	info.Stats.Indexes = []*db.IndexStats{pkIdx.Stats}
	info.FirstColIndexes = map[string][]*db.TableIndexInfo{"id": {pkIdx}}
	info.ColIndexes = map[string][]*db.TableIndexInfo{"id": {pkIdx}}
	return info
}

func addPhase3CandidateIndex(t *testing.T, design *PhysicalDesign, infos map[relation.Key]*db.TableInfo, table string, cols []string) *db.VirtualIndex {
	t.Helper()
	rk := relation.Key{Database: "test", Table: table}
	idx, err := infos[rk].BuildVirtualIndex(table, cols, false)
	require.NoError(t, err)
	design.Tables[rk].AddedIndexes = append(design.Tables[rk].AddedIndexes, idx)
	return idx
}

func TestPhase4_ScopedObservedEvidenceFourScopesAndIndexSwapFallback(t *testing.T) {
	scenario := indexmatrix.Select(t, "SQ09-B", false)[0]
	infos := map[string]*db.TableInfo{}
	for _, info := range indexmatrix.Infos(scenario) {
		infos[info.Meta.Name] = info
	}
	keyed := keyedTableInfos(infos)
	q, _ := buildPhase3LogicalQuery(t, scenario.SQL, infos)
	opts := RecommendationOptimizeOptions()
	opts.PlanConstraints = BuildPlanConstraints(q.Root)

	// Build a valid 3-level OrderedProbeProfile matching SQ09-B (customers -> orders -> order_items).
	snap := OrderedProbeStatisticsIdentity(keyed)
	profile := OrderedProbeProfile{
		StatisticsIdentity: snap,
		OuterKey:           []string{"id"},
		MiddleKey:          []string{"id"},
		Required:           50,
		Levels: []ProbeLevel{
			{
				Relation: relation.Key{Database: indexmatrix.Database, Table: "customers"},
				Filters:  []ProbeFilter{{Column: "tenant_id", Kind: "integer", Value: "1001"}},
			},
			{
				Relation: relation.Key{Database: indexmatrix.Database, Table: "orders"},
				Filters:  []ProbeFilter{{Column: "status", Kind: "string", Value: "PAID"}},
				Links: []ProbeLink{
					{Column: "customer_id", ParentColumn: "id"},
					{Column: "tenant_id", ParentColumn: "tenant_id"},
				},
			},
			{
				Relation: relation.Key{Database: indexmatrix.Database, Table: "order_items"},
				Filters:  []ProbeFilter{{Column: "sku_id", Kind: "integer", Value: "9001"}},
				Links:    []ProbeLink{{Column: "order_id", ParentColumn: "id"}},
			},
		},
		Full:   ProbeWorkCounts{Bindings: 1000, Hits: 200, MiddleMisses: 100, LeafProbes: 1800},
		Prefix: ProbeWorkCounts{Bindings: 250, Hits: 50, MiddleMisses: 25, LeafProbes: 450},
		Build: &MaterializeBuildCounts{
			EligibleRows: 5000, MatchingRows: 1000, JoinedRows: 1200, DistinctKeys: 200,
		},
	}
	v := util.ParseVersion("8.0.36")
	dbCtx := &db.DBContext{Context: WithOrderedProbeProfile(context.Background(), profile), Version: v}
	b := NewInternalWhatIfBackend(dbCtx, keyed)

	// Scope 1: LogicalHits
	obs := b.scopedObservedEvidence(q, opts)
	require.NotNil(t, obs)
	hits, bindings := obs.LogicalHits()
	require.Equal(t, int64(200), hits)
	require.Equal(t, int64(1000), bindings)
	require.False(t, obs.IsEmpty())
	require.True(t, obs.HasBuild())

	// Scope 2: OrderedOuterPrefix (forward exact match vs reverse order)
	fwd := obs.OrderedOuterPrefix(50, true)
	require.True(t, fwd.ExactRank)
	require.True(t, fwd.MeasuredWork)
	require.Equal(t, int64(250), fwd.Counts.Bindings)
	require.Equal(t, int64(50), fwd.Counts.Hits)

	// Scope 3: MeasuredInnerWork matches when orders(customer_id, tenant_id, status) has PK(id) ASC suffix,
	// and falls back (Matched == false + estimatedCensusLookupWarning) when What-If adds a different suffix column
	// changing witness traversal order!
	designMatch := NewPhysicalDesign(keyed)
	ordKey := relation.Key{Database: indexmatrix.Database, Table: "orders"}
	matchIdx, err := keyed[ordKey].BuildVirtualIndex("orders", []string{"customer_id", "tenant_id", "status"}, false)
	require.NoError(t, err)
	designMatch.Tables[ordKey].AddedIndexes = []*db.VirtualIndex{matchIdx}

	probeMatch := b.buildExistenceProbe(q.Subqueries[0], q.Tables[0], designMatch, opts, maxExistenceProbeDepth)
	require.NotNil(t, probeMatch)
	innerMatch := obs.MeasuredInnerWork(probeMatch, designMatch)
	require.True(t, innerMatch.Matched, "matching witness-order index must satisfy Scope 3 MeasuredInnerWork")

	// Swap middle index to orders(customer_id, tenant_id, status, created_at) which changes witness order!
	designAlt := NewPhysicalDesign(keyed)
	altIdx, err := keyed[ordKey].BuildVirtualIndex("orders", []string{"customer_id", "tenant_id", "status", "created_at"}, false)
	require.NoError(t, err)
	designAlt.Tables[ordKey].AddedIndexes = []*db.VirtualIndex{altIdx}

	probeAlt := b.buildExistenceProbe(q.Subqueries[0], q.Tables[0], designAlt, opts, maxExistenceProbeDepth)
	require.NotNil(t, probeAlt)
	innerAlt := obs.MeasuredInnerWork(probeAlt, designAlt)
	require.False(t, innerAlt.Matched, "index altering witness order must fail Scope 3 MeasuredInnerWork")
	dummyNode := &PlanNode{Details: map[string]any{}}
	warns := innerAlt.ApplyPlanDetailsAndWarnings(dummyNode, fwd, nil)
	require.Contains(t, warns, estimatedCensusLookupWarning, "Scope 3 mismatch must emit estimatedCensusLookupWarning")
	// Scope 1 logical hits remain intact even after inner index swap.
	hitsAfter, _ := obs.LogicalHits()
	require.Equal(t, int64(200), hitsAfter)

	// Scope 4: MaterializeBuildCounts
	driver, ok := b.orderedExistenceDriver(q, designMatch, opts)
	require.True(t, ok)
	buildSpec, ok := obs.MaterializeBuildCounts(driver)
	require.True(t, ok)
	require.NotNil(t, buildSpec)
	require.Equal(t, int64(200), buildSpec.Counts.DistinctKeys)
}

func TestPhase3_OuterRowIdentityAndSemiJoinScopeInvariants(t *testing.T) {
	makeSchema := func(bHasPK bool, bEngine string) map[string]*db.TableInfo {
		aInfo := makePhase3TypedTable("a", 1000,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
				{Name: "dim_id", NameL: "dim_id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
			},
			[]*db.ColumnStats{{Name: "id", DistinctCount: 1000}, {Name: "dim_id", DistinctCount: 50}},
		)
		bInfo := makePhase3TypedTable("b", 5000,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: bHasPK},
				{Name: "a_id", NameL: "a_id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
			},
			[]*db.ColumnStats{{Name: "id", DistinctCount: 5000}, {Name: "a_id", DistinctCount: 1000}},
		)
		bInfo.Meta.Engine = bEngine
		if !bHasPK {
			bInfo.Indexes = nil
			bInfo.Stats.Indexes = nil
			bInfo.Meta.Indexes = collections.NewMap[string, *db.TableIndexMeta]()
			bInfo.FirstColIndexes = map[string][]*db.TableIndexInfo{}
			bInfo.ColIndexes = map[string][]*db.TableIndexInfo{}
		}
		dimInfo := makePhase3TypedTable("dim", 50,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
			},
			[]*db.ColumnStats{{Name: "id", DistinctCount: 50}},
		)
		cInfo := makePhase3TypedTable("c", 10000,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
				{Name: "a_id", NameL: "a_id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
				{Name: "tag", NameL: "tag", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
			},
			[]*db.ColumnStats{{Name: "id", DistinctCount: 10000}, {Name: "a_id", DistinctCount: 1000}, {Name: "tag", DistinctCount: 100}},
		)
		return map[string]*db.TableInfo{"a": aInfo, "b": bInfo, "dim": dimInfo, "c": cInfo}
	}

	t.Run("multi_table_INNER_JOIN_collects_composite_PK_and_sums_width", func(t *testing.T) {
		infos := makeSchema(true, "InnoDB")
		// 1:N join (b.a_id = a.id where a.id is PK): b determines a, so b.id alone
		// is a multiplicity-preserving superkey (and NEVER collapses to a.id!).
		q1N, keyed1N := buildPhase3LogicalQuery(t,
			"SELECT a.id FROM a INNER JOIN b ON b.a_id = a.id WHERE EXISTS (SELECT 1 FROM c WHERE c.a_id = a.id AND c.tag = 1)",
			infos)
		id1N := NewInternalWhatIfBackend(nil, keyed1N).buildOuterRowIdentity(q1N, NewPhysicalDesign(keyed1N))
		require.True(t, id1N.Valid)
		require.Equal(t, []string{"b.id"}, id1N.KeyColumns, "1:N join preserves child PK b.id (never collapsing to parent a.id)")
		require.Equal(t, uint64(8), id1N.TotalKeyBytes)

		// M:N join (a.dim_id = b.a_id where neither column is unique): BOTH PKs are required!
		qMN, keyedMN := buildPhase3LogicalQuery(t,
			"SELECT a.id FROM a INNER JOIN b ON a.dim_id = b.a_id WHERE EXISTS (SELECT 1 FROM c WHERE c.a_id = a.id AND c.tag = 1)",
			makeSchema(true, "InnoDB"))
		idMN := NewInternalWhatIfBackend(nil, keyedMN).buildOuterRowIdentity(qMN, NewPhysicalDesign(keyedMN))
		require.True(t, idMN.Valid)
		require.Equal(t, []string{"a.id", "b.id"}, idMN.KeyColumns)
		require.Equal(t, uint64(16), idMN.TotalKeyBytes, "bigint(8) + bigint(8) = 16 bytes")
	})

	t.Run("N_to_1_dimension_table_uniquely_determined_by_PK_is_omitted", func(t *testing.T) {
		infos := makeSchema(true, "InnoDB")
		q, keyed := buildPhase3LogicalQuery(t,
			"SELECT a.id FROM a INNER JOIN dim ON a.dim_id = dim.id WHERE EXISTS (SELECT 1 FROM c WHERE c.a_id = a.id AND c.tag = 1)",
			infos)
		b := NewInternalWhatIfBackend(nil, keyed)
		id := b.buildOuterRowIdentity(q, NewPhysicalDesign(keyed))
		require.True(t, id.Valid)
		require.Equal(t, []string{"a.id"}, id.KeyColumns, "N:1 dimension table dim(PK=id) cannot amplify row multiplicity beyond a")
		require.Equal(t, uint64(8), id.TotalKeyBytes)
	})

	t.Run("self_join_preserves_distinct_table_instance_aliases", func(t *testing.T) {
		infos := makeSchema(true, "InnoDB")
		q, keyed := buildPhase3LogicalQuery(t,
			"SELECT a1.id FROM a a1 INNER JOIN a a2 ON a1.dim_id = a2.dim_id WHERE EXISTS (SELECT 1 FROM c WHERE c.a_id = a1.id AND c.tag = 1)",
			infos)
		b := NewInternalWhatIfBackend(nil, keyed)
		id := b.buildOuterRowIdentity(q, NewPhysicalDesign(keyed))
		require.True(t, id.Valid)
		require.Equal(t, []string{"a1.id", "a2.id"}, id.KeyColumns)
		require.Equal(t, uint64(16), id.TotalKeyBytes)
	})

	t.Run("counterexamples_outer_join_missing_PK_MyISAM_and_anti_join", func(t *testing.T) {
		// LEFT JOIN -> OuterRowIdentity.Valid == false
		qLeft, keyedLeft := buildPhase3LogicalQuery(t,
			"SELECT a.id FROM a LEFT JOIN b ON b.a_id = a.id WHERE EXISTS (SELECT 1 FROM c WHERE c.a_id = a.id AND c.tag = 1)",
			makeSchema(true, "InnoDB"))
		require.False(t, NewInternalWhatIfBackend(nil, keyedLeft).buildOuterRowIdentity(qLeft, NewPhysicalDesign(keyedLeft)).Valid)

		// RIGHT JOIN -> OuterRowIdentity.Valid == false
		qRight, keyedRight := buildPhase3LogicalQuery(t,
			"SELECT a.id FROM a RIGHT JOIN b ON b.a_id = a.id WHERE EXISTS (SELECT 1 FROM c WHERE c.a_id = a.id AND c.tag = 1)",
			makeSchema(true, "InnoDB"))
		require.False(t, NewInternalWhatIfBackend(nil, keyedRight).buildOuterRowIdentity(qRight, NewPhysicalDesign(keyedRight)).Valid)

		// 3-table INNER JOIN + LEFT JOIN (JoinTree outer join) -> OuterRowIdentity.Valid == false
		q3, keyed3 := buildPhase3LogicalQuery(t,
			"SELECT a.id FROM a INNER JOIN dim ON a.dim_id = dim.id LEFT JOIN b ON b.a_id = a.id WHERE EXISTS (SELECT 1 FROM c WHERE c.a_id = a.id AND c.tag = 1)",
			makeSchema(true, "InnoDB"))
		require.False(t, NewInternalWhatIfBackend(nil, keyed3).buildOuterRowIdentity(q3, NewPhysicalDesign(keyed3)).Valid)

		// Missing PK on contributing table b -> OuterRowIdentity.Valid == false
		qNoPK, keyedNoPK := buildPhase3LogicalQuery(t,
			"SELECT a.id FROM a INNER JOIN b ON b.a_id = a.id WHERE EXISTS (SELECT 1 FROM c WHERE c.a_id = a.id AND c.tag = 1)",
			makeSchema(false, "InnoDB"))
		require.False(t, NewInternalWhatIfBackend(nil, keyedNoPK).buildOuterRowIdentity(qNoPK, NewPhysicalDesign(keyedNoPK)).Valid)

		// Non-InnoDB MyISAM contributing table b -> OuterRowIdentity.Valid == false
		qMyISAM, keyedMyISAM := buildPhase3LogicalQuery(t,
			"SELECT a.id FROM a INNER JOIN b ON b.a_id = a.id WHERE EXISTS (SELECT 1 FROM c WHERE c.a_id = a.id AND c.tag = 1)",
			makeSchema(true, "MyISAM"))
		require.False(t, NewInternalWhatIfBackend(nil, keyedMyISAM).buildOuterRowIdentity(qMyISAM, NewPhysicalDesign(keyedMyISAM)).Valid)

		// NOT EXISTS -> SemiJoinAnti permanently strips LooseScan and Weedout
		qAnti, keyedAnti := buildPhase3LogicalQuery(t,
			"SELECT a.id FROM a WHERE NOT EXISTS (SELECT 1 FROM c WHERE c.a_id = a.id AND c.tag = 1)",
			makeSchema(true, "InnoDB"))
		bAnti := NewInternalWhatIfBackend(nil, keyedAnti)
		scopeAnti := bAnti.buildSemiJoinScope(qAnti, &PlanNode{}, qAnti.Subqueries[0], NewPhysicalDesign(keyedAnti), RecommendationOptimizeOptions())
		require.NotNil(t, scopeAnti)
		require.Equal(t, SemiJoinAnti, scopeAnti.RootEdge.Polarity)
		require.Zero(t, scopeAnti.RootEdge.AllowedStrategies&(db.SemijoinLooseScan|db.SemijoinWeedout))
	})
}

func TestPhase3_MultiTableInnerJoinReverseWeedoutAndSmallDatasetOracle(t *testing.T) {
	makeTables := func(bHasPK bool) map[string]*db.TableInfo {
		aInfo := makePhase3TypedTable("a", 10000,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
				{Name: "region", NameL: "region", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
			},
			[]*db.ColumnStats{{Name: "id", DistinctCount: 10000}, {Name: "region", DistinctCount: 10}},
		)
		bInfo := makePhase3TypedTable("b", 50000,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: bHasPK},
				{Name: "a_id", NameL: "a_id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
			},
			[]*db.ColumnStats{{Name: "id", DistinctCount: 50000}, {Name: "a_id", DistinctCount: 10000}},
		)
		if !bHasPK {
			bInfo.Indexes = nil
			bInfo.Stats.Indexes = nil
			bInfo.Meta.Indexes = collections.NewMap[string, *db.TableIndexMeta]()
			bInfo.FirstColIndexes = map[string][]*db.TableIndexInfo{}
			bInfo.ColIndexes = map[string][]*db.TableIndexInfo{}
		}
		cInfo := makePhase3TypedTable("c", 200000,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
				{Name: "a_id", NameL: "a_id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
				{Name: "tag", NameL: "tag", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
			},
			[]*db.ColumnStats{{Name: "id", DistinctCount: 200000}, {Name: "a_id", DistinctCount: 10000}, {Name: "tag", DistinctCount: 10000}},
		)
		// Highly selective tag = 777: 1 out of 2000 sampled rows -> ~100 witnesses out of 200,000.
		samples := make([]map[string]any, 2000)
		for i := range samples {
			tag := int64(1 + (i % 500))
			if i == 0 {
				tag = 777
			}
			samples[i] = map[string]any{"tag": tag, "a_id": int64(1 + i)}
		}
		cInfo.Stats.PageSamples = []*db.PageSample{{Rows: samples}}
		return map[string]*db.TableInfo{"a": aInfo, "b": bInfo, "c": cInfo}
	}

	t.Run("multi_table_INNER_JOIN_wins_with_composite_row_identity_and_oracle_preserves_2_rows", func(t *testing.T) {
		infos := makeTables(true)
		sql := "SELECT a.id FROM a INNER JOIN b ON b.a_id = a.id WHERE EXISTS (SELECT 1 FROM c WHERE c.a_id = a.id AND c.tag = 777)"
		q, keyed := buildPhase3LogicalQuery(t, sql, infos)
		backend := NewInternalWhatIfBackend(nil, keyed)

		baseDesign := NewPhysicalDesign(keyed)
		addPhase3CandidateIndex(t, baseDesign, keyed, "b", []string{"a_id"})
		basePlan, err := backend.Optimize(context.Background(), q, baseDesign, RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.True(t, basePlan.Valid)

		candDesign := NewPhysicalDesign(keyed)
		addPhase3CandidateIndex(t, candDesign, keyed, "b", []string{"a_id"})
		addPhase3CandidateIndex(t, candDesign, keyed, "c", []string{"tag", "a_id"})
		candPlan, err := backend.Optimize(context.Background(), q, candDesign, RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.True(t, candPlan.Valid)

		weedout := findCorrelatedSubqueryTestPlanNode(candPlan.Root, PlanDuplicateWeedout)
		require.NotNil(t, weedout, "highly selective inner C over large A INNER JOIN B should adopt multi-table ReverseWitnessWeedout, got %s", candPlan.Root)
		require.Equal(t, true, weedout.Details["multi_table_outer_identity"])
		rowID, ok := weedout.Details["row_identity"].([]string)
		require.True(t, ok)
		// For 1:N join (b.a_id = a.id), b.id uniquely identifies every (a, b) row instance
		// (strictly preserving both rows of A(1) JOIN B(2), unlike naive a.id deduplication).
		require.Equal(t, []string{"b.id"}, rowID)
		require.Equal(t, uint64(8), weedout.Details["temp_key_bytes"])
		require.Less(t, candPlan.TotalCost, basePlan.TotalCost)

		// Offline small-dataset enumerator oracle:
		// A(1 row: id=1) JOIN B(2 rows: id=10,a_id=1; id=20,a_id=1) + EXISTS C(3 matching witnesses for a_id=1).
		type row map[string]int64
		tableA := []row{{"a.id": 1}}
		tableB := []row{{"b.id": 10, "b.a_id": 1}, {"b.id": 20, "b.a_id": 1}}
		tableC := []row{
			{"c.id": 100, "c.a_id": 1, "c.tag": 777},
			{"c.id": 101, "c.a_id": 1, "c.tag": 777},
			{"c.id": 102, "c.a_id": 1, "c.tag": 777},
		}
		// Ground-truth SQL output: every (a, b) join pair that has >=1 witness in C.
		var sqlOracle []int64
		for _, ra := range tableA {
			for _, rb := range tableB {
				if rb["b.a_id"] != ra["a.id"] {
					continue
				}
				exists := false
				for _, rc := range tableC {
					if rc["c.a_id"] == ra["a.id"] && rc["c.tag"] == 777 {
						exists = true
						break
					}
				}
				if exists {
					sqlOracle = append(sqlOracle, ra["a.id"])
				}
			}
		}
		require.Equal(t, []int64{1, 1}, sqlOracle, "ground truth SQL must emit 2 rows")

		// Execute modeled reverse-weedout operator tree using the plan's row_identity keys.
		seen := make(map[int64]bool)
		var weedoutOut []int64
		for _, rc := range tableC {
			if rc["c.tag"] != 777 {
				continue
			}
			for _, ra := range tableA {
				if ra["a.id"] != rc["c.a_id"] {
					continue
				}
				for _, rb := range tableB {
					if rb["b.a_id"] != ra["a.id"] {
						continue
					}
					merged := row{"a.id": ra["a.id"], "b.id": rb["b.id"]}
					key := merged[rowID[0]]
					if !seen[key] {
						seen[key] = true
						weedoutOut = append(weedoutOut, ra["a.id"])
					}
				}
			}
		}
		require.Equal(t, sqlOracle, weedoutOut, "OuterRowIdentity Weedout must match SQL ground truth (2 rows, not 1)")
	})

	t.Run("counterexample_LEFT_JOIN_and_missing_PK_forbid_multi_table_reverse_weedout", func(t *testing.T) {
		// Counterexample 1: LEFT JOIN strictly forbids DuplicateWeedout / LooseScan.
		qLeft, keyedLeft := buildPhase3LogicalQuery(t,
			"SELECT a.id FROM a LEFT JOIN b ON b.a_id = a.id WHERE EXISTS (SELECT 1 FROM c WHERE c.a_id = a.id AND c.tag = 777)",
			makeTables(true))
		dLeft := NewPhysicalDesign(keyedLeft)
		addPhase3CandidateIndex(t, dLeft, keyedLeft, "b", []string{"a_id"})
		addPhase3CandidateIndex(t, dLeft, keyedLeft, "c", []string{"tag", "a_id"})
		pLeft, err := NewInternalWhatIfBackend(nil, keyedLeft).Optimize(context.Background(), qLeft, dLeft, RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.Nil(t, findCorrelatedSubqueryTestPlanNode(pLeft.Root, PlanDuplicateWeedout))
		require.Nil(t, findCorrelatedSubqueryTestPlanNode(pLeft.Root, PlanLooseScan))

		// Counterexample 2: INNER JOIN where B has no PK strictly forbids DuplicateWeedout.
		qNoPK, keyedNoPK := buildPhase3LogicalQuery(t,
			"SELECT a.id FROM a INNER JOIN b ON b.a_id = a.id WHERE EXISTS (SELECT 1 FROM c WHERE c.a_id = a.id AND c.tag = 777)",
			makeTables(false))
		dNoPK := NewPhysicalDesign(keyedNoPK)
		addPhase3CandidateIndex(t, dNoPK, keyedNoPK, "b", []string{"a_id"})
		addPhase3CandidateIndex(t, dNoPK, keyedNoPK, "c", []string{"tag", "a_id"})
		pNoPK, err := NewInternalWhatIfBackend(nil, keyedNoPK).Optimize(context.Background(), qNoPK, dNoPK, RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.Nil(t, findCorrelatedSubqueryTestPlanNode(pNoPK.Root, PlanDuplicateWeedout))
	})

	t.Run("multi_table_reverse_weedout_with_ORDER_BY_restores_blocking_PlanSort", func(t *testing.T) {
		infos := makeTables(true)
		sql := "SELECT a.id FROM a INNER JOIN b ON b.a_id = a.id WHERE EXISTS (SELECT 1 FROM c WHERE c.a_id = a.id AND c.tag = 777) ORDER BY a.id"
		q, keyed := buildPhase3LogicalQuery(t, sql, infos)
		design := NewPhysicalDesign(keyed)
		addPhase3CandidateIndex(t, design, keyed, "b", []string{"a_id"})
		addPhase3CandidateIndex(t, design, keyed, "c", []string{"tag", "a_id"})
		plan, err := NewInternalWhatIfBackend(nil, keyed).Optimize(context.Background(), q, design, RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.True(t, plan.Valid)
		weedout := findCorrelatedSubqueryTestPlanNode(plan.Root, PlanDuplicateWeedout)
		require.NotNil(t, weedout)
		sortNode := findCorrelatedSubqueryTestPlanNode(plan.Root, PlanSort)
		require.NotNil(t, sortNode, "ReverseWitnessWeedout breaks outer index order and must restore blocking PlanSort")
	})
}

func TestPhase3_ReverseDriverGeneralizedKeyTypesAndCounterexamples(t *testing.T) {
	runReverseCase := func(t *testing.T, outerCol, innerCol *db.TableColumnMeta) (*PlanNode, *PlanNode) {
		t.Helper()
		pInfo := makePhase3TypedTable("accounts", 20000,
			[]*db.TableColumnMeta{outerCol},
			[]*db.ColumnStats{{Name: outerCol.NameL, DistinctCount: 20000}},
		)
		// Replace PRIMARY index column to outerCol.NameL.
		pPKMeta := &db.TableIndexMeta{
			Name: "PRIMARY", Table: "accounts",
			Columns: []*db.IndexColMeta{{
				IndexName: "PRIMARY", ColumnName: outerCol.Name, ColumnNameL: outerCol.NameL,
				SeqInIndex: 1, IsPrimary: true, IsUnique: true, Cardinality: 20000,
			}},
		}
		pPKStats := &db.IndexStats{
			Name: "PRIMARY", IsPrimary: true, IsUnique: true, Cardinality: 20000, PrefixCardinalities: []int64{20000},
			Columns:    []*db.IndexColumn{{Name: outerCol.Name, NameL: outerCol.NameL, Position: 1}},
			IndexPages: 200, LeafPages: 199, TreeHeight: 2, KeyLength: 16,
		}
		full := true
		pPK := (&db.TableIndexInfo{Meta: pPKMeta, Stats: pPKStats}).WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
			outerCol.NameL: {FullWidth: &full, Collation: "A", IndexType: "BTREE"},
		})
		pInfo.Meta.Indexes.Set("PRIMARY", pPK.Meta)
		pInfo.Indexes = []*db.TableIndexInfo{pPK}
		pInfo.Stats.Indexes = []*db.IndexStats{pPK.Stats}
		pInfo.FirstColIndexes = map[string][]*db.TableIndexInfo{outerCol.NameL: {pPK}}
		pInfo.ColIndexes = map[string][]*db.TableIndexInfo{outerCol.NameL: {pPK}}

		cInfo := makePhase3TypedTable("ledgers", 200000,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
				innerCol,
				{Name: "tag", NameL: "tag", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
			},
			[]*db.ColumnStats{
				{Name: "id", DistinctCount: 200000},
				{Name: innerCol.NameL, DistinctCount: 20000},
				{Name: "tag", DistinctCount: 10000},
			},
		)
		samples := make([]map[string]any, 1000)
		for i := range samples {
			tag := int64(1 + (i % 500))
			if i == 0 {
				tag = 999
			}
			samples[i] = map[string]any{"tag": tag}
		}
		cInfo.Stats.PageSamples = []*db.PageSample{{Rows: samples}}

		q, keyed := buildPhase3LogicalQuery(t,
			"SELECT a.k FROM accounts a WHERE EXISTS (SELECT 1 FROM ledgers l WHERE l.k = a.k AND l.tag = 999)",
			map[string]*db.TableInfo{"accounts": pInfo, "ledgers": cInfo})
		b := NewInternalWhatIfBackend(nil, keyed)
		design := NewPhysicalDesign(keyed)
		addPhase3CandidateIndex(t, design, keyed, "ledgers", []string{"tag", "k"})
		addPhase3CandidateIndex(t, design, keyed, "ledgers", []string{"k", "tag"})
		opts := RecommendationOptimizeOptions()
		outer := &PlanNode{Operator: PlanTableScan, OutputRows: 20000, CostRows: 20000, TotalCost: 5000, RowsExamined: 20000}
		loose := b.buildCorrelatedLooseScanSubqueryPlan(q, outer, q.Subqueries[0], design, opts)
		weedout, _ := b.mergedExistsCandidates(context.Background(), q, outer, design, opts)
		return loose, weedout
	}

	t.Run("varchar_same_collation_enables_reverse_loosescan_and_weedout", func(t *testing.T) {
		outerCol := &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterOctetLength: 128, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci", PrimaryKey: true}
		innerCol := &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterOctetLength: 128, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"}
		loose, weedout := runReverseCase(t, outerCol, innerCol)
		require.NotNil(t, loose, "same-collation varchar PK must enable reverse LooseScan")
		require.NotNil(t, weedout, "same-collation varchar PK must enable reverse DuplicateWeedout")
		require.True(t, slices.Equal([]string{"a.k"}, weedout.Details["row_identity"].([]string)))
	})

	t.Run("datetime_and_same_scale_decimal_enable_reverse_drivers", func(t *testing.T) {
		dtOuter := &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "datetime", ColumnType: "datetime", DataTypeClass: db.ColumnDataTypeOther, PrimaryKey: true}
		dtInner := &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "datetime", ColumnType: "datetime", DataTypeClass: db.ColumnDataTypeOther}
		looseDT, weedDT := runReverseCase(t, dtOuter, dtInner)
		require.NotNil(t, looseDT)
		require.NotNil(t, weedDT)

		decOuter := &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "decimal", ColumnType: "decimal(10,2)", DataTypeClass: db.ColumnDataTypeFloat, NumericPrecision: 10, PrimaryKey: true}
		decInner := &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "decimal", ColumnType: "decimal(12,2)", DataTypeClass: db.ColumnDataTypeFloat, NumericPrecision: 12}
		looseDec, weedDec := runReverseCase(t, decOuter, decInner)
		require.NotNil(t, looseDec)
		require.NotNil(t, weedDec)
	})

	t.Run("counterexamples_cross_collation_decimal_scale_mismatch_and_nullable_rejected", func(t *testing.T) {
		// Cross-collation varchar
		v1 := &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci", PrimaryKey: true}
		v2 := &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_bin"}
		l1, w1 := runReverseCase(t, v1, v2)
		require.Nil(t, l1)
		require.Nil(t, w1)

		// Decimal scale mismatch
		d1 := &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "decimal", ColumnType: "decimal(10,2)", DataTypeClass: db.ColumnDataTypeFloat, PrimaryKey: true}
		d2 := &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "decimal", ColumnType: "decimal(10,4)", DataTypeClass: db.ColumnDataTypeFloat}
		l2, w2 := runReverseCase(t, d1, d2)
		require.Nil(t, l2)
		require.Nil(t, w2)

		// Nullable inner correlation column
		n1 := &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci", PrimaryKey: true}
		n2 := &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci", IsNullable: true}
		l3, w3 := runReverseCase(t, n1, n2)
		require.Nil(t, l3)
		require.Nil(t, w3)
	})
}
