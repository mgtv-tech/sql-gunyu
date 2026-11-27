package cost

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/require"
)

func TestOrderedProbeProfileRequestIsolation(t *testing.T) {
	// Four parents. The first has two unsuccessful probes followed by a
	// success, the second has no child, the other two have one miss each.
	p := OrderedProbeProfile{
		StatisticsIdentity: "snapshot",
		OuterKey:           []string{"user_pk"},
		MiddleKey:          []string{"visit_pk"},
		Required:           1,
		Full:               ProbeWorkCounts{Bindings: 4, Hits: 1, MiddleMisses: 1, LeafProbes: 5},
		Prefix:             ProbeWorkCounts{Bindings: 1, Hits: 1, LeafProbes: 3},
		Levels: []ProbeLevel{
			{
				Relation: relation.Key{Database: "sample", Table: "user"},
				Filters:  []ProbeFilter{{Column: "zone", Kind: "string", Value: "west"}, {Column: "enabled", Kind: "integer", Value: "1"}},
			},
			{
				Relation: relation.Key{Database: "sample", Table: "visit"},
				Links:    []ProbeLink{{Column: "user_fk", ParentColumn: "user_pk"}},
			},
			{
				Relation: relation.Key{Database: "sample", Table: "tag"},
				Links:    []ProbeLink{{Column: "visit_fk", ParentColumn: "visit_pk"}},
			},
		},
	}
	d := &db.DBContext{Context: WithOrderedProbeProfile(context.Background(), p)}
	id := orderedProbeIdentity(d)
	require.NotEmpty(t, id)
	slices.Reverse(p.Levels[0].Filters)
	other := &db.DBContext{Context: WithOrderedProbeProfile(nil, p)}
	require.Equal(t, id, orderedProbeIdentity(other), "predicate order is immaterial")

	// Column names must be normalized case-insensitively without altering identity.
	upper := p.clone()
	upper.OuterKey = []string{"USER_PK"}
	upper.MiddleKey = []string{"VISIT_PK"}
	upper.Levels[0].Filters[0].Column = strings.ToUpper(upper.Levels[0].Filters[0].Column)
	upper.Levels[1].Links[0].Column = "USER_FK"
	upper.Levels[1].Links[0].ParentColumn = "USER_PK"
	upper.Levels[2].Links[0].Column = "VISIT_FK"
	upper.Levels[2].Links[0].ParentColumn = "VISIT_PK"
	upperCtx := WithOrderedProbeProfile(nil, upper)
	require.Equal(t, id, OrderedProbeIdentityFromContext(upperCtx), "column letter case must not change identity")
	require.Equal(t, []string{"user_pk"}, OrderedProbeProfileFromContext(upperCtx).OuterKey)
	require.Equal(t, []string{"visit_pk"}, OrderedProbeProfileFromContext(upperCtx).MiddleKey)

	p.Levels[0].Filters[0].Value = "changed"
	require.Equal(t, "1", orderedProbeProfile(d).Levels[0].Filters[0].Value)
	p = orderedProbeProfile(d).clone()
	p.Levels[1].Links[0].ParentColumn = "unrelated"
	require.Equal(t, "user_pk", orderedProbeProfile(d).Levels[1].Links[0].ParentColumn)

	for _, update := range []func(*OrderedProbeProfile){
		func(q *OrderedProbeProfile) { q.Required = 0 },
		func(q *OrderedProbeProfile) { q.Levels[0].Filters[0].Value = string([]byte{255}) },
		func(q *OrderedProbeProfile) { q.Prefix.MiddleMisses = 1 },
		func(q *OrderedProbeProfile) { q.Prefix.LeafProbes = 5 }, // leaves two non-empty suffix lookups without probe work
		func(q *OrderedProbeProfile) { q.Required = 2 },          // failed row goal requires exhaustion
		func(q *OrderedProbeProfile) { q.Full.LeafProbes = 1<<53 + 1 },
		func(q *OrderedProbeProfile) { q.Levels = q.Levels[:1] }, // fewer than 2 levels
		func(q *OrderedProbeProfile) { q.OuterKey = nil },
		func(q *OrderedProbeProfile) { q.OuterKey = []string{"user_pk", "user_pk"} }, // duplicate key column
	} {
		q := *orderedProbeProfile(d)
		update(&q)
		rejected := &db.DBContext{Context: WithOrderedProbeProfile(d.Context, q)}
		require.Nil(t, orderedProbeProfile(rejected))
		require.Empty(t, orderedProbeIdentity(rejected))
	}

	// A build counts all joined pairs including duplicates and orphan keys.
	buildProfile := orderedProbeProfile(d)
	buildProfile.Build = &MaterializeBuildCounts{EligibleRows: 8, MatchingRows: 4, JoinedRows: 6, DistinctKeys: 2}
	withBuild := &db.DBContext{Context: WithOrderedProbeProfile(nil, *buildProfile)}
	require.NotEmpty(t, orderedProbeIdentity(withBuild))
	require.NotEqual(t, id, orderedProbeIdentity(withBuild))
	buildProfile.Build.JoinedRows++
	orderedProbeProfile(withBuild).Build.JoinedRows++
	require.EqualValues(t, 6, orderedProbeProfile(withBuild).Build.JoinedRows)
	buildProfile.Build.MatchingRows = 5 // four first-match misses cannot all fit among three nonmatching rows when outer links cover OuterKey
	require.Empty(t, OrderedProbeIdentityFromContext(WithOrderedProbeProfile(nil, *buildProfile)))
	buildProfile.Build.MatchingRows = 4
	buildProfile.Build.EligibleRows = 4 // cannot supply five first-match probes on distinct bindings
	require.Empty(t, OrderedProbeIdentityFromContext(WithOrderedProbeProfile(nil, *buildProfile)))

	// Legal M:1 correlation: two customers with distinct id PKs share account_id=7
	// and match the same single middle row and leaf row.
	mToOne := OrderedProbeProfile{
		StatisticsIdentity: "snapshot",
		OuterKey:           []string{"id"},
		MiddleKey:          []string{"id"},
		Required:           2,
		Full:               ProbeWorkCounts{Bindings: 2, Hits: 2, MiddleMisses: 0, LeafProbes: 2},
		Prefix:             ProbeWorkCounts{Bindings: 2, Hits: 2, MiddleMisses: 0, LeafProbes: 2},
		Build:              &MaterializeBuildCounts{EligibleRows: 1, MatchingRows: 1, JoinedRows: 1, DistinctKeys: 1},
		Levels: []ProbeLevel{
			{Relation: relation.Key{Database: "sample", Table: "customers"}},
			{Relation: relation.Key{Database: "sample", Table: "orders"}, Links: []ProbeLink{{Column: "account_id", ParentColumn: "account_id"}}},
			{Relation: relation.Key{Database: "sample", Table: "order_items"}, Links: []ProbeLink{{Column: "order_id", ParentColumn: "id"}}},
		},
	}
	mToOneCtx := WithOrderedProbeProfile(nil, mToOne)
	require.NotNil(t, OrderedProbeProfileFromContext(mToOneCtx), "legal M:1 correlation must be accepted")
	require.NotEmpty(t, OrderedProbeIdentityFromContext(mToOneCtx))
	// Counterexample on M:1: positive Hits with zero DistinctKeys is still impossible.
	impossibleMToOne := mToOne.clone()
	impossibleMToOne.Build = &MaterializeBuildCounts{EligibleRows: 1, MatchingRows: 0, JoinedRows: 0, DistinctKeys: 0}
	require.Nil(t, OrderedProbeProfileFromContext(WithOrderedProbeProfile(nil, impossibleMToOne)))

	// 2-level and 4-level variable-length profiles with composite keys.
	twoLevel := OrderedProbeProfile{
		StatisticsIdentity: "snapshot",
		OuterKey:           []string{"tenant_id", "id"},
		Required:           1,
		Full:               ProbeWorkCounts{Bindings: 4, Hits: 2, LeafProbes: 4},
		Prefix:             ProbeWorkCounts{Bindings: 2, Hits: 1, LeafProbes: 2},
		Levels: []ProbeLevel{
			{Relation: relation.Key{Database: "sample", Table: "customers"}},
			{Relation: relation.Key{Database: "sample", Table: "orders"}, Links: []ProbeLink{{Column: "tenant_id", ParentColumn: "tenant_id"}, {Column: "customer_id", ParentColumn: "id"}}},
		},
	}
	require.NotNil(t, OrderedProbeProfileFromContext(WithOrderedProbeProfile(nil, twoLevel)))
	badTwoLevel := twoLevel.clone()
	badTwoLevel.Full.MiddleMisses = 1
	badTwoLevel.Full.LeafProbes = 3
	require.Nil(t, OrderedProbeProfileFromContext(WithOrderedProbeProfile(nil, badTwoLevel)), "2-level profile cannot have MiddleMisses")

	fourLevel := OrderedProbeProfile{
		StatisticsIdentity: "snapshot",
		OuterKey:           []string{"id"},
		Required:           1,
		Full:               ProbeWorkCounts{Bindings: 3, Hits: 1, LeafProbes: 3},
		Prefix:             ProbeWorkCounts{Bindings: 2, Hits: 1, LeafProbes: 2},
		Levels: []ProbeLevel{
			{Relation: relation.Key{Database: "sample", Table: "t0"}},
			{Relation: relation.Key{Database: "sample", Table: "t1"}, OrderKey: []string{"tenant_id", "id"}, Links: []ProbeLink{{Column: "p_id", ParentColumn: "id"}}},
			{Relation: relation.Key{Database: "sample", Table: "t2"}, OrderKey: []string{"id"}, Links: []ProbeLink{{Column: "p_id", ParentColumn: "id"}}},
			{Relation: relation.Key{Database: "sample", Table: "t3"}, Links: []ProbeLink{{Column: "p_id", ParentColumn: "id"}}},
		},
	}
	require.NotNil(t, OrderedProbeProfileFromContext(WithOrderedProbeProfile(nil, fourLevel)))

	// Exhausting the population with an unmet goal is valid.
	q := *orderedProbeProfile(d)
	q.Required++
	q.Prefix = q.Full
	exhausted := &db.DBContext{Context: WithOrderedProbeProfile(nil, q)}
	require.NotNil(t, orderedProbeProfile(exhausted))
	require.NotEqual(t, id, orderedProbeIdentity(exhausted))
}

func TestObservedProbeBufferPoolIOAndGeneralization(t *testing.T) {
	t.Run("cold table differentiates covering vs non-covering observed lookup I/O", func(t *testing.T) {
		tables, parse, _ := newNestedProbeFixture(t)
		orders := tables["orders"]
		// Configure a cold table (DataLength >> BufferPoolSize) with a warm secondary index.
		orders.Meta.DataLength = 1024 * 1024 * 1024 // 1 GiB
		orders.Stats.BufferPoolSize = 64 * 1024 * 1024
		idx, err := orders.BuildVirtualIndex("orders", []string{"customer_id", "status"}, false)
		require.NoError(t, err)
		idx.Statistics.LeafPages = 256 // 4 MiB < 64 MiB buffer pool

		costCtx := NewCostContext(nil)
		costCtx.wholeQueryCost = true
		coveringCost := observedLookupReadCost(costCtx, observedLookupPricing{info: orders, index: idx, covered: true}, 10, 40, 2)
		nonCoveringCost := observedLookupReadCost(costCtx, observedLookupPricing{info: orders, index: idx, covered: false}, 10, 40, 2)
		require.Less(t, coveringCost, nonCoveringCost, "covering index must avoid cold clustered-table disk I/O")
		// 40 non-covering cold clustered reads pay IOBlockReadCost (1.0) each, plus 2 warm index seeks (0.25 each).
		require.InDelta(t, 40*costCtx.Cost.IOBlockReadCost+2*costCtx.Cost.MemoryBlockReadCost, nonCoveringCost, 1e-6)
		// Covering reads stay in memory and scan consecutive leaf pages rather than 40 random table pages.
		require.Less(t, coveringCost, 12*costCtx.Cost.MemoryBlockReadCost)

		// Also verify warning text on buildNestedExistsDriver uses generic "outer lookups", not "customer lookups".
		infos := keyedTableInfos(tables)
		q, opts := parse(nestedProbeEvidenceSQL)
		profile := OrderedProbeProfile{
			StatisticsIdentity: OrderedProbeStatisticsIdentity(infos),
			OuterKey:           []string{"id"},
			MiddleKey:          []string{"id"},
			Required:           2,
			Full:               ProbeWorkCounts{Bindings: 5, Hits: 3, LeafProbes: 8},
			Prefix:             ProbeWorkCounts{Bindings: 2, Hits: 2, LeafProbes: 4},
			Build:              &MaterializeBuildCounts{EligibleRows: 10, MatchingRows: 4, JoinedRows: 7, DistinctKeys: 3},
			Levels: []ProbeLevel{
				{Relation: relation.Key{Database: indexmatrix.Database, Table: "customers"}, Filters: []ProbeFilter{{Column: "tenant_id", Kind: "integer", Value: "1001"}}},
				{Relation: relation.Key{Database: indexmatrix.Database, Table: "orders"}, Filters: []ProbeFilter{{Column: "status", Kind: "string", Value: "PAID"}}, Links: []ProbeLink{{Column: "customer_id", ParentColumn: "id"}}},
				{Relation: relation.Key{Database: indexmatrix.Database, Table: "order_items"}, Filters: []ProbeFilter{{Column: "sku_id", Kind: "integer", Value: "9001"}}, Links: []ProbeLink{{Column: "order_id", ParentColumn: "id"}}},
			},
		}
		ctx := &db.DBContext{Context: WithOrderedProbeProfile(context.Background(), profile)}
		b := NewInternalWhatIfBackend(ctx, infos)
		design := NewPhysicalDesign(infos)
		outerBase, _, err := b.optimizeSingleTable(context.Background(), q, design, opts)
		require.NoError(t, err)
		base, _ := detachPostFilterRootOperators(outerBase.Root)
		_, _, warnings := b.buildNestedExistsDriver(context.Background(), q, base, q.Subqueries[0], design, opts, b.observedNestedPopulation(q, opts))
		joinedWarnings := strings.Join(warnings, " ")
		require.Contains(t, joinedWarnings, "outer lookups")
		require.NotContains(t, joinedWarnings, "customer lookups")
	})

	t.Run("2-level EXISTS profile with uppercase column names matches and prices prefix", func(t *testing.T) {
		tables, parse, _ := newNestedProbeFixture(t)
		infos := keyedTableInfos(tables)
		const twoLevelSQL = `SELECT c.id FROM customers c WHERE c.tenant_id = 1001 AND EXISTS
			(SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 'PAID') ORDER BY c.id LIMIT 2`
		q, opts := parse(twoLevelSQL)
		profile := OrderedProbeProfile{
			StatisticsIdentity: OrderedProbeStatisticsIdentity(infos),
			OuterKey:           []string{"ID"},
			Required:           2,
			Full:               ProbeWorkCounts{Bindings: 100, Hits: 10, LeafProbes: 100},
			Prefix:             ProbeWorkCounts{Bindings: 15, Hits: 2, LeafProbes: 15},
			Levels: []ProbeLevel{
				{Relation: relation.Key{Database: indexmatrix.Database, Table: "customers"}, Filters: []ProbeFilter{{Column: "TENANT_ID", Kind: "integer", Value: "1001"}}},
				{Relation: relation.Key{Database: indexmatrix.Database, Table: "orders"}, Filters: []ProbeFilter{{Column: "STATUS", Kind: "string", Value: "PAID"}}, Links: []ProbeLink{{Column: "CUSTOMER_ID", ParentColumn: "ID"}}},
			},
		}
		ctx := WithOrderedProbeProfile(context.Background(), profile)
		d := db.NewDBContextForRequestWithVersion(ctx, nil, indexmatrix.Database, relation.MustCanonicalizer(1), nil, tables["customers"].Stats.MySQLVersion)
		b := NewInternalWhatIfBackend(d, infos)
		require.NotNil(t, b.observedNestedPopulation(q, opts))

		design := NewPhysicalDesign(infos)
		orderIdx, err := tables["orders"].BuildVirtualIndex("orders", []string{"customer_id", "status"}, false)
		require.NoError(t, err)
		design.Tables[logicalRelationKey(q.Subqueries[0].Query.Tables[0])].AddedIndexes = []*db.VirtualIndex{orderIdx}

		plan, err := b.Optimize(ctx, q, design, opts)
		require.NoError(t, err)
		require.True(t, plan.Valid)
		require.EqualValues(t, 2, plan.OutputRows)
		require.Equal(t, parameterizedExistenceStrategy, plan.Root.Children[0].Details["strategy"])
		require.EqualValues(t, 15, plan.Root.Details["processed_outer_bindings"])
		require.EqualValues(t, 2, plan.Root.Details["observed_prefix_hits"])
		require.EqualValues(t, 15, plan.Root.Details["observed_leaf_probes"])
		require.EqualValues(t, 30, plan.RowsExamined, "15 outer rows + 15 leaf probes (no middle table)")
	})

	t.Run("composite OuterKey matches consistent ordering and rejects mixed directions", func(t *testing.T) {
		tables, _, _ := newNestedProbeFixture(t)
		customers := tables["customers"]
		customers.GetColumn("tenant_id").PrimaryKey = true
		customers.GetColumn("id").PrimaryKey = true
		fullWidth := true
		pk := readOrderTestIndex(t, "PRIMARY", []string{"tenant_id", "id"}, []string{"A", "A"}, []*bool{&fullWidth, &fullWidth}, "BTREE")
		pk.Meta.Columns[0].IsPrimary, pk.Meta.Columns[1].IsPrimary = true, true
		pk.Meta.Columns[0].IsUnique, pk.Meta.Columns[1].IsUnique = true, true
		customers.Meta.Indexes.Set("PRIMARY", pk.Meta)
		for _, idx := range customers.Indexes {
			if idx.Stats != nil && idx.Stats.IsPrimary {
				idx.Meta = pk.Meta
			}
		}
		require.True(t, censusUniqueKey(customers, []string{"tenant_id", "id"}))
		require.False(t, censusUniqueKey(customers, []string{"tenant_id"}))

		profile := OrderedProbeProfile{
			StatisticsIdentity: "snap",
			OuterKey:           []string{"tenant_id", "id"},
			Required:           2,
			Full:               ProbeWorkCounts{Bindings: 100, Hits: 10, LeafProbes: 100},
			Prefix:             ProbeWorkCounts{Bindings: 12, Hits: 2, LeafProbes: 12},
			Levels: []ProbeLevel{
				{Relation: relation.Key{Database: indexmatrix.Database, Table: "customers"}},
				{Relation: relation.Key{Database: indexmatrix.Database, Table: "orders"}, Links: []ProbeLink{{Column: "customer_id", ParentColumn: "id"}}},
			},
		}
		parseQuery := func(orderClause string) *LogicalQuery {
			sql := "SELECT c.id FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id) ORDER BY " + orderClause + " LIMIT 2"
			stmt := testParseSQLToNode(t, sql)
			root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).
				WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
			require.NoError(t, err)
			q, err := BuildLogicalQuery(stmt, root)
			require.NoError(t, err)
			return q
		}
		forward, exactFwd, measuredFwd := observedOuterPrefix(parseQuery("c.tenant_id ASC, c.id ASC"), &profile, 2)
		require.True(t, exactFwd && measuredFwd)
		require.EqualValues(t, 12, forward.Bindings)

		reverse, exactRev, measuredRev := observedOuterPrefix(parseQuery("c.tenant_id DESC, c.id DESC"), &profile, 9)
		require.True(t, exactRev && !measuredRev)
		require.EqualValues(t, 89, reverse.Bindings) // 100 - 12 + 1 = 89 for hit 10 - 2 + 1 = 9

		mixed, exactMix, measuredMix := observedOuterPrefix(parseQuery("c.tenant_id ASC, c.id DESC"), &profile, 2)
		require.False(t, exactMix || measuredMix)
		require.NotEqual(t, int64(12), mixed.Bindings)
	})
}

func TestTwoLevelObservedMaterializationAndBuildValidation(t *testing.T) {
	t.Run("2-level Build validation accepts legal 1:N and M:1 counts and rejects impossible or 4-level builds", func(t *testing.T) {
		validTwo := OrderedProbeProfile{
			StatisticsIdentity: "snapshot",
			OuterKey:           []string{"id"},
			Required:           2,
			Full:               ProbeWorkCounts{Bindings: 100, Hits: 5, LeafProbes: 100},
			Prefix:             ProbeWorkCounts{Bindings: 40, Hits: 2, LeafProbes: 40},
			Build:              &MaterializeBuildCounts{EligibleRows: 12, MatchingRows: 12, JoinedRows: 12, DistinctKeys: 5},
			Levels: []ProbeLevel{
				{Relation: relation.Key{Database: "sample", Table: "customers"}},
				{Relation: relation.Key{Database: "sample", Table: "orders"}, Links: []ProbeLink{{Column: "customer_id", ParentColumn: "id"}}},
			},
		}
		require.NotNil(t, OrderedProbeProfileFromContext(WithOrderedProbeProfile(nil, validTwo)))

		// Legal M:1 2-level Build: two outer rows share account_id and match one inner row.
		mToOneTwo := OrderedProbeProfile{
			StatisticsIdentity: "snapshot",
			OuterKey:           []string{"id"},
			Required:           2,
			Full:               ProbeWorkCounts{Bindings: 4, Hits: 2, LeafProbes: 4},
			Prefix:             ProbeWorkCounts{Bindings: 4, Hits: 2, LeafProbes: 4},
			Build:              &MaterializeBuildCounts{EligibleRows: 1, MatchingRows: 1, JoinedRows: 1, DistinctKeys: 1},
			Levels: []ProbeLevel{
				{Relation: relation.Key{Database: "sample", Table: "customers"}},
				{Relation: relation.Key{Database: "sample", Table: "orders"}, Links: []ProbeLink{{Column: "account_id", ParentColumn: "account_id"}}},
			},
		}
		require.NotNil(t, OrderedProbeProfileFromContext(WithOrderedProbeProfile(nil, mToOneTwo)))

		// Counterexamples: impossible 2-level Build counts must be rejected.
		for name, mutate := range map[string]func(*OrderedProbeProfile){
			"matching differs from eligible": func(p *OrderedProbeProfile) { p.Build.MatchingRows = 10; p.Build.JoinedRows = 10 },
			"joined differs from eligible":   func(p *OrderedProbeProfile) { p.Build.JoinedRows = 15 },
			"distinct keys below PK hits":    func(p *OrderedProbeProfile) { p.Build.DistinctKeys = 4 },
			"positive hits with zero build": func(p *OrderedProbeProfile) {
				p.Build = &MaterializeBuildCounts{}
			},
		} {
			bad := validTwo.clone()
			mutate(&bad)
			require.Nil(t, OrderedProbeProfileFromContext(WithOrderedProbeProfile(nil, bad)), name)
		}

		// Counterexample: 4-level profile with Build is rejected because Build lacks intermediate probe counts.
		fourWithBuild := OrderedProbeProfile{
			StatisticsIdentity: "snapshot",
			OuterKey:           []string{"id"},
			Required:           1,
			Full:               ProbeWorkCounts{Bindings: 3, Hits: 1, LeafProbes: 3},
			Prefix:             ProbeWorkCounts{Bindings: 2, Hits: 1, LeafProbes: 2},
			Build:              &MaterializeBuildCounts{EligibleRows: 5, MatchingRows: 2, JoinedRows: 3, DistinctKeys: 1},
			Levels: []ProbeLevel{
				{Relation: relation.Key{Database: "sample", Table: "t0"}},
				{Relation: relation.Key{Database: "sample", Table: "t1"}, OrderKey: []string{"id"}, Links: []ProbeLink{{Column: "p_id", ParentColumn: "id"}}},
				{Relation: relation.Key{Database: "sample", Table: "t2"}, OrderKey: []string{"id"}, Links: []ProbeLink{{Column: "p_id", ParentColumn: "id"}}},
				{Relation: relation.Key{Database: "sample", Table: "t3"}, Links: []ProbeLink{{Column: "p_id", ParentColumn: "id"}}},
			},
		}
		require.Nil(t, OrderedProbeProfileFromContext(WithOrderedProbeProfile(nil, fourWithBuild)),
			"4-level profile must reject 2-table MaterializeBuildCounts rather than inventing intermediate probe work")
	})

	t.Run("2-level EXISTS adopts observed MATERIALIZE_LOOKUP and respects switch/PK guards", func(t *testing.T) {
		tables, parse, _ := newNestedProbeFixture(t)
		// Add a selective local index on orders(status) so independent materialization scan is cheap.
		statusIdx, err := tables["orders"].BuildVirtualIndex("orders", []string{"status"}, false)
		require.NoError(t, err)
		statusIdx.Statistics.LeafPages = 4
		infos := keyedTableInfos(tables)

		const twoLevelSQL = `SELECT c.id FROM customers c WHERE c.tenant_id = 1001 AND EXISTS
			(SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 'PAID') ORDER BY c.id LIMIT 2`
		q, opts := parse(twoLevelSQL)
		// Sparse late hits: outer-driven probes must check 8000 outer rows to find 2 hits,
		// whereas building a 5-row materialized temp table via orders(status) is much cheaper.
		profile := OrderedProbeProfile{
			StatisticsIdentity: OrderedProbeStatisticsIdentity(infos),
			OuterKey:           []string{"id"},
			Required:           2,
			Full:               ProbeWorkCounts{Bindings: 10000, Hits: 3, LeafProbes: 10000},
			Prefix:             ProbeWorkCounts{Bindings: 8000, Hits: 2, LeafProbes: 8000},
			Build:              &MaterializeBuildCounts{EligibleRows: 5, MatchingRows: 5, JoinedRows: 5, DistinctKeys: 3},
			Levels: []ProbeLevel{
				{Relation: relation.Key{Database: indexmatrix.Database, Table: "customers"}, Filters: []ProbeFilter{{Column: "tenant_id", Kind: "integer", Value: "1001"}}},
				{Relation: relation.Key{Database: indexmatrix.Database, Table: "orders"}, Filters: []ProbeFilter{{Column: "status", Kind: "string", Value: "PAID"}}, Links: []ProbeLink{{Column: "customer_id", ParentColumn: "id"}}},
			},
		}

		ctx := WithOrderedProbeProfile(context.Background(), profile)
		d := db.NewDBContextForRequestWithVersion(ctx, nil, indexmatrix.Database, relation.MustCanonicalizer(1), nil, tables["customers"].Stats.MySQLVersion)
		b := NewInternalWhatIfBackend(d, infos)

		design := NewPhysicalDesign(infos)
		design.Tables[logicalRelationKey(q.Subqueries[0].Query.Tables[0])].AddedIndexes = []*db.VirtualIndex{statusIdx}

		plan, err := b.Optimize(ctx, q, design, opts)
		require.NoError(t, err)
		require.True(t, plan.Valid)
		require.EqualValues(t, 2, plan.OutputRows)
		require.EqualValues(t, PlanLimit, plan.Root.Operator)
		require.EqualValues(t, PlanSemiJoin, plan.Root.Children[0].Operator)
		require.Equal(t, "MATERIALIZE_LOOKUP", plan.Root.Children[0].Details["strategy"])
		require.EqualValues(t, PlanSubqueryMaterialize, plan.Root.Children[0].Children[1].Operator)
		require.Equal(t, "MATERIALIZE_DISTINCT", plan.Root.Children[0].Children[1].Details["strategy"])
		require.EqualValues(t, 8000, plan.Root.Details["processed_outer_bindings"])
		require.EqualValues(t, 2, plan.Root.Details["observed_prefix_hits"])
		require.Contains(t, plan.Warnings, materializedCensusWarning)

		// Compare against the same query without Build: materialized plan must be cheaper.
		noBuild := profile.clone()
		noBuild.Build = nil
		noBuildCtx := WithOrderedProbeProfile(context.Background(), noBuild)
		noBuildBackend := NewInternalWhatIfBackend(
			db.NewDBContextForRequestWithVersion(noBuildCtx, nil, indexmatrix.Database, relation.MustCanonicalizer(1), nil, tables["customers"].Stats.MySQLVersion),
			infos,
		)
		noBuildPlan, err := noBuildBackend.Optimize(noBuildCtx, q, design, opts)
		require.NoError(t, err)
		require.Equal(t, noBuildPlan.OutputRows, plan.OutputRows)
		require.Less(t, plan.TotalCost, noBuildPlan.TotalCost)

		// Counterexample: materialization=off disables 2-level observed materialization.
		offTables, parseOff, _ := newNestedProbeFixture(t)
		for _, info := range offTables {
			info.Stats.OptimizerSwitches = db.ParseOptimizerSwitch("semijoin=on,materialization=off,firstmatch=on,loosescan=on,duplicateweedout=on")
		}
		offInfos := keyedTableInfos(offTables)
		offProfile := profile.clone()
		offProfile.StatisticsIdentity = OrderedProbeStatisticsIdentity(offInfos)
		offCtx := WithOrderedProbeProfile(context.Background(), offProfile)
		offBackend := NewInternalWhatIfBackend(
			db.NewDBContextForRequestWithVersion(offCtx, nil, indexmatrix.Database, relation.MustCanonicalizer(1), nil, offTables["customers"].Stats.MySQLVersion),
			offInfos,
		)
		qOff, optsOff := parseOff(twoLevelSQL)
		offDesign := NewPhysicalDesign(offInfos)
		offStatusIdx, err := offTables["orders"].BuildVirtualIndex("orders", []string{"status"}, false)
		require.NoError(t, err)
		offStatusIdx.Statistics.LeafPages = 4
		offDesign.Tables[logicalRelationKey(qOff.Subqueries[0].Query.Tables[0])].AddedIndexes = []*db.VirtualIndex{offStatusIdx}
		offPlan, err := offBackend.Optimize(offCtx, qOff, offDesign, optsOff)
		require.NoError(t, err)
		require.True(t, offPlan.Valid)
		require.NotEqual(t, "MATERIALIZE_LOOKUP", offPlan.Root.Children[0].Details["strategy"])
	})
}
