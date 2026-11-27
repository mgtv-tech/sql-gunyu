package cost

import (
	"context"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/stretchr/testify/require"
)

type structGenColSpec struct {
	name     string
	dataType string
	colType  string
	class    db.ColumnDataTypeClass
	pk       bool
	ndv      int64
}

func makeStructGenTable(t *testing.T, name string, rows int64, specs []structGenColSpec) *db.TableInfo {
	t.Helper()
	meta := &db.TableMeta{
		Schema:       "test_gen",
		Name:         name,
		Engine:       "InnoDB",
		RowFormat:    "Dynamic",
		Rows:         rows,
		AvgRowLength: 128,
		ColumnMap:    collections.NewMap[string, *db.TableColumnMeta](),
		Indexes:      collections.NewMap[string, *db.TableIndexMeta](),
	}
	stats := &db.TableStats{
		Database:          "test_gen",
		Table:             name,
		TotalRows:         rows,
		TotalPages:        max(int64(1), rows/100),
		RowsPerPage:       100,
		BufferPoolSize:    128 * 1024 * 1024,
		MySQLVersion:      util.ParseVersion("8.0.36"),
		OptimizerSwitches: db.ParseOptimizerSwitch(enabledExistsStrategies),
		MaxHeapTableSize:  16 * 1024 * 1024,
		Histograms:        make(map[string]*db.Histogram),
	}
	info := &db.TableInfo{
		Meta:               meta,
		Stats:              stats,
		PageConfig:         &db.PageConfig{PageSize: db.DefaultPageSize, RowsPerPage: 100, TotalRows: rows, EstimatedPages: max(int64(1), rows/100)},
		ColIndexes:         make(map[string][]*db.TableIndexInfo),
		FirstColIndexes:    make(map[string][]*db.TableIndexInfo),
		CompositeIndexCols: make(map[string][]*db.TableIndexInfo),
	}

	pkCols := make([]string, 0, 2)
	for _, spec := range specs {
		colMeta := &db.TableColumnMeta{
			Name:          spec.name,
			NameL:         spec.name,
			DataType:      spec.dataType,
			ColumnType:    spec.colType,
			DataTypeClass: spec.class,
			PrimaryKey:    spec.pk,
		}
		if spec.class == db.ColumnDataTypeString {
			colMeta.CharacterMaximumLength = 32
			colMeta.CharacterOctetLength = 128
			colMeta.CharacterSetName = "utf8mb4"
			colMeta.CollationName = "utf8mb4_0900_ai_ci"
		}
		ndv := spec.ndv
		if ndv <= 0 {
			ndv = rows
		}
		stat := &db.ColumnStats{
			Name:          spec.name,
			DataType:      spec.dataType,
			DistinctCount: ndv,
		}
		info.Meta.Columns = append(info.Meta.Columns, colMeta)
		info.Meta.ColumnMap.Set(spec.name, colMeta)
		info.Columns = append(info.Columns, &db.TableColumnInfo{Meta: colMeta, Stats: stat})
		info.Stats.Columns = append(info.Stats.Columns, stat)
		if spec.pk {
			pkCols = append(pkCols, spec.name)
		}
	}
	if len(pkCols) > 0 {
		addStructGenIndex(t, info, "PRIMARY", pkCols, true, true, nil)
	}
	info.Stats.InitColumnsMap()
	return info
}

func addStructGenIndex(t *testing.T, info *db.TableInfo, name string, cols []string, isPrimary, isUnique bool, fullWidths []bool) {
	t.Helper()
	tTrue := true
	tFalse := false
	parts := make([]*bool, len(cols))
	dirs := make([]string, len(cols))
	for i := range cols {
		dirs[i] = "A"
		if fullWidths != nil && i < len(fullWidths) && !fullWidths[i] {
			parts[i] = &tFalse
		} else {
			parts[i] = &tTrue
		}
	}
	idxInfo := readOrderTestIndex(t, name, cols, dirs, parts, "BTREE")
	for _, c := range idxInfo.Meta.Columns {
		c.IsPrimary = isPrimary
		c.IsUnique = isUnique
	}
	prefixCards := make([]int64, len(cols))
	indexCols := make([]*db.IndexColumn, len(cols))
	card := int64(1)
	for i, colName := range cols {
		indexCols[i] = &db.IndexColumn{
			Name:     colName,
			NameL:    colName,
			Position: i + 1,
		}
		colNDV := int64(10)
		for _, cs := range info.Stats.Columns {
			if cs.Name == colName && cs.DistinctCount > 0 {
				colNDV = cs.DistinctCount
				break
			}
		}
		card *= colNDV
		if card > info.Stats.TotalRows {
			card = info.Stats.TotalRows
		}
		prefixCards[i] = card
	}
	if isPrimary || isUnique {
		prefixCards[len(prefixCards)-1] = info.Stats.TotalRows
	}
	idxInfo.Stats = &db.IndexStats{
		Name:                name,
		Columns:             indexCols,
		IsPrimary:           isPrimary,
		IsUnique:            isUnique,
		Cardinality:         prefixCards[len(prefixCards)-1],
		PrefixCardinalities: prefixCards,
		LeafPages:           max(int64(1), info.Stats.TotalPages/2),
		IndexPages:          max(int64(1), info.Stats.TotalPages/2) + 2,
		TreeHeight:          3,
		KeyLength:           int64(len(cols) * 8),
	}
	idxInfo = idxInfo.WithCatalogPartSnapshot(idxInfo.CatalogPartSnapshot())
	info.Meta.Indexes.Set(name, idxInfo.Meta)
	info.Indexes = append(info.Indexes, idxInfo)
	info.Stats.Indexes = append(info.Stats.Indexes, idxInfo.Stats)
	if len(cols) > 0 {
		info.FirstColIndexes[cols[0]] = append(info.FirstColIndexes[cols[0]], idxInfo)
	}
	for _, colName := range cols {
		info.ColIndexes[colName] = append(info.ColIndexes[colName], idxInfo)
		if len(cols) > 1 {
			info.CompositeIndexCols[colName] = append(info.CompositeIndexCols[colName], idxInfo)
		}
	}
}

func parseStructGenQuery(t *testing.T, tables map[string]*db.TableInfo, sql string) *LogicalQuery {
	t.Helper()
	stmt := testParseSQLToNode(t, sql)
	stmt.SetText(sql)
	root, err := explain.NewVirtualTableBuilder().
		WithDefaultDatabase("test_gen").
		WithColumnProvider(postWhereTestColumns{tables: tables}).
		BuildVirtualTable(stmt)
	require.NoError(t, err)
	query, err := BuildLogicalQuery(stmt, root)
	require.NoError(t, err)
	return query
}

func keyedStructGenInfos(tables map[string]*db.TableInfo) map[relation.Key]*db.TableInfo {
	out := make(map[relation.Key]*db.TableInfo, len(tables))
	for name, info := range tables {
		out[relation.Key{Database: "test_gen", Table: name}] = info
	}
	return out
}

func TestFlattenedSemiJoinThreeLevelNestedExistsAndCompositeKeys(t *testing.T) {
	// Independent 4-table hierarchy (3-level nested EXISTS) with composite
	// (INT, INT) primary/correlation keys and VARCHAR local filters — outside
	// the SQ09 3-table single-BIGINT-PK skeleton.
	accounts := makeStructGenTable(t, "accounts", 80000, []structGenColSpec{
		{name: "region_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 8},
		{name: "account_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 80000},
		{name: "tier", dataType: "varchar", colType: "varchar(16)", class: db.ColumnDataTypeString, ndv: 4},
		{name: "account_code", dataType: "varchar", colType: "varchar(32)", class: db.ColumnDataTypeString, ndv: 80000},
	})
	invoices := makeStructGenTable(t, "invoices", 200000, []structGenColSpec{
		{name: "invoice_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 200000},
		{name: "region_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, ndv: 8},
		{name: "account_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, ndv: 60000},
		{name: "currency", dataType: "char", colType: "char(3)", class: db.ColumnDataTypeString, ndv: 5},
		{name: "account_code", dataType: "varchar", colType: "varchar(32)", class: db.ColumnDataTypeString, ndv: 60000},
	})
	shipments := makeStructGenTable(t, "shipments", 300000, []structGenColSpec{
		{name: "shipment_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 300000},
		{name: "invoice_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, ndv: 180000},
		{name: "carrier", dataType: "varchar", colType: "varchar(16)", class: db.ColumnDataTypeString, ndv: 10},
	})
	parcelEvents := makeStructGenTable(t, "parcel_events", 500000, []structGenColSpec{
		{name: "event_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 500000},
		{name: "shipment_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, ndv: 250000},
		{name: "event_code", dataType: "varchar", colType: "varchar(16)", class: db.ColumnDataTypeString, ndv: 10000},
		{name: "priority", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, ndv: 20},
	})
	parcelEvents.Stats.Histograms["event_code"] = &db.Histogram{
		HistogramType: "singleton", DataType: "string", SamplingRate: 1,
		CharsetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci",
		Buckets: []db.HistogramBucket{
			{LowerBound: "LOST", UpperBound: "LOST", DistinctCount: 1, Frequency: 25.0 / 500000.0},
			{LowerBound: "OK", UpperBound: "OK", DistinctCount: 1, Frequency: 1.0},
		},
	}

	tables := map[string]*db.TableInfo{
		"accounts":      accounts,
		"invoices":      invoices,
		"shipments":     shipments,
		"parcel_events": parcelEvents,
	}
	infos := keyedStructGenInfos(tables)

	t.Run("qualifying 3-level nested EXISTS with composite INT outer PK", func(t *testing.T) {
		sql := `SELECT a.account_code
FROM accounts a
WHERE a.tier = 'ENTERPRISE'
  AND EXISTS (
    SELECT 1 FROM invoices inv
    WHERE inv.region_id = a.region_id AND inv.account_id = a.account_id AND inv.currency = 'USD'
      AND EXISTS (
        SELECT 1 FROM shipments sh
        WHERE sh.invoice_id = inv.invoice_id AND sh.carrier = 'DHL'
          AND EXISTS (
            SELECT 1 FROM parcel_events pe
            WHERE pe.shipment_id = sh.shipment_id AND pe.event_code = 'LOST'
          )
      )
  )`
		q := parseStructGenQuery(t, tables, sql)
		b := NewInternalWhatIfBackend(nil, infos)
		baseDesign := NewPhysicalDesign(infos)
		opts := RecommendationOptimizeOptions()

		basePlan, err := b.Optimize(context.Background(), q, baseDesign, opts)
		require.NoError(t, err)
		require.True(t, basePlan.Valid)

		candDesign := NewPhysicalDesign(infos)
		leafIdx, err := parcelEvents.BuildVirtualIndex("parcel_events", []string{"event_code", "shipment_id"}, false)
		require.NoError(t, err)
		candDesign.Tables[relation.Key{Database: "test_gen", Table: "parcel_events"}].AddedIndexes = []*db.VirtualIndex{leafIdx}

		outerBase := &PlanNode{Operator: PlanTableScan, OutputRows: 20000, CostRows: 20000}
		weedout, _ := b.mergedExistsCandidates(context.Background(), q, outerBase, candDesign, opts)
		require.NotNil(t, weedout, "3-level nested EXISTS with composite INT PK must produce a flattened DuplicateWeedout plan")
		require.EqualValues(t, PlanDuplicateWeedout, weedout.Operator)
		require.Equal(t, "pe", weedout.Details["driving_table"])
		require.Equal(t, []string{"a.region_id", "a.account_id"}, weedout.Details["row_identity"])

		candPlan, err := b.Optimize(context.Background(), q, candDesign, opts)
		require.NoError(t, err)
		require.True(t, candPlan.Valid)
		require.Less(t, candPlan.TotalCost, basePlan.TotalCost, "leaf covering index must lower 3-level flattened EXISTS cost")
	})

	t.Run("counterexample OR disjunction at leaf rejects flattened candidate cleanly", func(t *testing.T) {
		sql := `SELECT a.account_code
FROM accounts a
WHERE EXISTS (
    SELECT 1 FROM invoices inv
    WHERE inv.region_id = a.region_id AND inv.account_id = a.account_id
      AND EXISTS (
        SELECT 1 FROM shipments sh
        WHERE sh.invoice_id = inv.invoice_id
          AND EXISTS (
            SELECT 1 FROM parcel_events pe
            WHERE pe.shipment_id = sh.shipment_id AND (pe.event_code = 'LOST' OR pe.priority = 1)
          )
      )
  )`
		q := parseStructGenQuery(t, tables, sql)
		b := NewInternalWhatIfBackend(nil, infos)
		design := NewPhysicalDesign(infos)
		outerBase := &PlanNode{Operator: PlanTableScan, OutputRows: 20000, CostRows: 20000}

		weedout, loose := b.mergedExistsCandidates(context.Background(), q, outerBase, design, RecommendationOptimizeOptions())
		require.Nil(t, weedout, "leaf OR disjunction must not be flattened as a simple conjunctive chain")
		require.Nil(t, loose)

		fallback, err := b.Optimize(context.Background(), q, design, RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.True(t, fallback.Valid)
	})

	t.Run("counterexample non-integer VARCHAR correlation rejects reverse PK flatten and falls back", func(t *testing.T) {
		sql := `SELECT a.account_code
FROM accounts a
WHERE EXISTS (
    SELECT 1 FROM invoices inv
    WHERE inv.account_code = a.account_code AND inv.currency = 'USD'
  )`
		q := parseStructGenQuery(t, tables, sql)
		b := NewInternalWhatIfBackend(nil, infos)
		design := NewPhysicalDesign(infos)
		outerBase := &PlanNode{Operator: PlanTableScan, OutputRows: 20000, CostRows: 20000}

		weedout, _ := b.mergedExistsCandidates(context.Background(), q, outerBase, design, RecommendationOptimizeOptions())
		require.Nil(t, weedout, "VARCHAR non-PK correlation must not build a reverse clustered-PK DuplicateWeedout")

		fallback, err := b.Optimize(context.Background(), q, design, RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.True(t, fallback.Valid)
	})
}

func TestNestedExistsDriverCompositeKeyDatetimeOrderAndCounterexamples(t *testing.T) {
	// Independent schema with composite (SMALLINT, INT) keys, VARCHAR filters,
	// and DATETIME ORDER BY DESC LIMIT/OFFSET.
	merchants := makeStructGenTable(t, "merchants", 100000, []structGenColSpec{
		{name: "org_id", dataType: "smallint", colType: "smallint", class: db.ColumnDataTypeInt, pk: true, ndv: 10},
		{name: "merchant_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 100000},
		{name: "activated_at", dataType: "datetime", colType: "datetime", class: db.ColumnDataTypeOther, ndv: 100000},
	})
	contracts := makeStructGenTable(t, "contracts", 200000, []structGenColSpec{
		{name: "contract_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 200000},
		{name: "org_id", dataType: "smallint", colType: "smallint", class: db.ColumnDataTypeInt, ndv: 10},
		{name: "merchant_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, ndv: 80000},
		{name: "state", dataType: "varchar", colType: "varchar(16)", class: db.ColumnDataTypeString, ndv: 4000},
	})
	contracts.Stats.Histograms["state"] = &db.Histogram{
		HistogramType: "singleton", DataType: "string", SamplingRate: 1,
		CharsetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci",
		Buckets: []db.HistogramBucket{
			{LowerBound: "ACTIVE", UpperBound: "ACTIVE", DistinctCount: 1, Frequency: 40.0 / 200000.0},
			{LowerBound: "CLOSED", UpperBound: "CLOSED", DistinctCount: 1, Frequency: 1.0},
		},
	}
	contracts.Stats.Histograms["org_id"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(3), UpperBound: int64(3), DistinctCount: 1, Frequency: 0.1},
			{LowerBound: int64(4), UpperBound: int64(4), DistinctCount: 1, Frequency: 1.0},
		},
	}
	clauses := makeStructGenTable(t, "contract_clauses", 400000, []structGenColSpec{
		{name: "clause_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 400000},
		{name: "contract_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, ndv: 180000},
		{name: "clause_tag", dataType: "varchar", colType: "varchar(16)", class: db.ColumnDataTypeString, ndv: 2},
	})
	clauses.Stats.Histograms["clause_tag"] = &db.Histogram{
		HistogramType: "singleton", DataType: "string", SamplingRate: 1,
		CharsetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci",
		Buckets: []db.HistogramBucket{
			{LowerBound: "OTHER", UpperBound: "OTHER", DistinctCount: 1, Frequency: 0.95},
			{LowerBound: "SLA", UpperBound: "SLA", DistinctCount: 1, Frequency: 1.0},
		},
	}
	addStructGenIndex(t, contracts, "idx_state_org_merch", []string{"state", "org_id", "merchant_id"}, false, false, nil)
	addStructGenIndex(t, clauses, "idx_contract_tag", []string{"contract_id", "clause_tag"}, false, false, nil)

	tables := map[string]*db.TableInfo{
		"merchants":        merchants,
		"contracts":        contracts,
		"contract_clauses": clauses,
	}
	infos := keyedStructGenInfos(tables)

	t.Run("qualifying composite SMALLINT/INT correlation with DATETIME ORDER BY LIMIT", func(t *testing.T) {
		sql := `SELECT m.merchant_id, m.activated_at
FROM merchants m
WHERE m.org_id = 3
  AND EXISTS (
    SELECT 1 FROM contracts c
    WHERE c.org_id = m.org_id AND c.merchant_id = m.merchant_id AND c.state = 'ACTIVE'
      AND EXISTS (
        SELECT 1 FROM contract_clauses cc
        WHERE cc.contract_id = c.contract_id AND cc.clause_tag = 'SLA'
      )
  )
ORDER BY m.activated_at DESC
LIMIT 12 OFFSET 2`
		q := parseStructGenQuery(t, tables, sql)
		b := NewInternalWhatIfBackend(nil, infos)
		design := NewPhysicalDesign(infos)
		opts := RecommendationOptimizeOptions()

		outer, _, err := b.optimizeSingleTable(context.Background(), q, design, opts)
		require.NoError(t, err)
		outerBase, _ := detachPostFilterRootOperators(outer.Root)

		driver, _, warnings := b.buildNestedExistsDriver(context.Background(), q, outerBase, q.Subqueries[0], design, opts, nil)
		require.NotNil(t, driver, "composite SMALLINT/INT correlation must be eligible for nested EXISTS middle driver")
		require.EqualValues(t, PlanDuplicateWeedout, driver.Operator)
		require.Equal(t, "c", driver.Details["driving_table"])
		require.Equal(t, []string{"m.org_id", "m.merchant_id"}, driver.Details["row_identity"])
		require.NotEmpty(t, warnings)
		for _, w := range warnings {
			require.NotContains(t, w, "customer lookups", "generic driver warning must not leak domain table names")
		}

		plan, err := b.Optimize(context.Background(), q, design, opts)
		require.NoError(t, err)
		require.True(t, plan.Valid)
		require.EqualValues(t, PlanLimit, plan.Root.Operator)
		require.EqualValues(t, PlanSort, plan.Root.Children[0].Operator, "reverse driver loses DATETIME order and must restore PlanSort")
	})

	t.Run("counterexample STRAIGHT_JOIN in middle block rejects nested driver", func(t *testing.T) {
		sql := `SELECT m.merchant_id
FROM merchants m
WHERE m.org_id = 3
  AND EXISTS (
    SELECT STRAIGHT_JOIN 1 FROM contracts c
    WHERE c.org_id = m.org_id AND c.merchant_id = m.merchant_id AND c.state = 'ACTIVE'
      AND EXISTS (
        SELECT 1 FROM contract_clauses cc
        WHERE cc.contract_id = c.contract_id AND cc.clause_tag = 'SLA'
      )
  )`
		q := parseStructGenQuery(t, tables, sql)
		b := NewInternalWhatIfBackend(nil, infos)
		design := NewPhysicalDesign(infos)
		opts := RecommendationOptimizeOptions()
		outerBase := &PlanNode{Operator: PlanTableScan, OutputRows: 10000, CostRows: 10000}

		driver, _, _ := b.buildNestedExistsDriver(context.Background(), q, outerBase, q.Subqueries[0], design, opts, nil)
		require.Nil(t, driver, "STRAIGHT_JOIN inside middle block must disable nested driver reorder")
	})

	t.Run("counterexample partitioned middle table rejects nested driver", func(t *testing.T) {
		partContracts := makeStructGenTable(t, "contracts", 200000, []structGenColSpec{
			{name: "contract_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 200000},
			{name: "org_id", dataType: "smallint", colType: "smallint", class: db.ColumnDataTypeInt, ndv: 10},
			{name: "merchant_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, ndv: 80000},
			{name: "state", dataType: "varchar", colType: "varchar(16)", class: db.ColumnDataTypeString, ndv: 4000},
		})
		partContracts.Meta.Partitions = []*db.PartitionMeta{{Name: "p0", Rows: 100000}, {Name: "p1", Rows: 100000}}
		addStructGenIndex(t, partContracts, "idx_state_org_merch", []string{"state", "org_id", "merchant_id"}, false, false, nil)
		partTables := map[string]*db.TableInfo{
			"merchants":        merchants,
			"contracts":        partContracts,
			"contract_clauses": clauses,
		}
		partInfos := keyedStructGenInfos(partTables)
		sql := `SELECT m.merchant_id
FROM merchants m
WHERE m.org_id = 3
  AND EXISTS (
    SELECT 1 FROM contracts c
    WHERE c.org_id = m.org_id AND c.merchant_id = m.merchant_id AND c.state = 'ACTIVE'
      AND EXISTS (
        SELECT 1 FROM contract_clauses cc
        WHERE cc.contract_id = c.contract_id AND cc.clause_tag = 'SLA'
      )
  )`
		q := parseStructGenQuery(t, partTables, sql)
		b := NewInternalWhatIfBackend(nil, partInfos)
		design := NewPhysicalDesign(partInfos)
		outerBase := &PlanNode{Operator: PlanTableScan, OutputRows: 10000, CostRows: 10000}

		driver, _, _ := b.buildNestedExistsDriver(context.Background(), q, outerBase, q.Subqueries[0], design, RecommendationOptimizeOptions(), nil)
		require.Nil(t, driver, "partitioned middle table must not use unpartitioned nested EXISTS driver")
	})
}

func TestParameterizedExistsThreeLevelCompositeAndTypeCounterexample(t *testing.T) {
	orgs := makeStructGenTable(t, "orgs", 50000, []structGenColSpec{
		{name: "org_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 50000},
		{name: "slug", dataType: "varchar", colType: "varchar(32)", class: db.ColumnDataTypeString, ndv: 50000},
	})
	addStructGenIndex(t, orgs, "uk_org_slug", []string{"slug"}, false, true, nil)

	projects := makeStructGenTable(t, "projects", 200000, []structGenColSpec{
		{name: "org_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 50000},
		{name: "project_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 200000},
		{name: "env", dataType: "varchar", colType: "varchar(16)", class: db.ColumnDataTypeString, ndv: 4},
	})
	projects.Stats.Histograms["org_id"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(101), UpperBound: int64(101), DistinctCount: 1, Frequency: 4.0 / 200000.0},
			{LowerBound: int64(102), UpperBound: int64(102), DistinctCount: 1, Frequency: 1.0},
		},
	}
	projects.Stats.Histograms["env"] = &db.Histogram{
		HistogramType: "singleton", DataType: "string", SamplingRate: 1,
		CharsetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci",
		Buckets: []db.HistogramBucket{
			{LowerBound: "dev", UpperBound: "dev", DistinctCount: 1, Frequency: 0.75},
			{LowerBound: "prod", UpperBound: "prod", DistinctCount: 1, Frequency: 1.0},
		},
	}
	builds := makeStructGenTable(t, "builds", 400000, []structGenColSpec{
		{name: "build_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 400000},
		{name: "org_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, ndv: 50000},
		{name: "project_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, ndv: 200000},
		{name: "status", dataType: "varchar", colType: "varchar(16)", class: db.ColumnDataTypeString, ndv: 5},
	})
	builds.Stats.Histograms["org_id"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(101), UpperBound: int64(101), DistinctCount: 1, Frequency: 8.0 / 400000.0},
			{LowerBound: int64(102), UpperBound: int64(102), DistinctCount: 1, Frequency: 1.0},
		},
	}
	builds.Stats.Histograms["status"] = &db.Histogram{
		HistogramType: "singleton", DataType: "string", SamplingRate: 1,
		CharsetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci",
		Buckets: []db.HistogramBucket{
			{LowerBound: "GREEN", UpperBound: "GREEN", DistinctCount: 1, Frequency: 0.2},
			{LowerBound: "RED", UpperBound: "RED", DistinctCount: 1, Frequency: 1.0},
		},
	}
	artifacts := makeStructGenTable(t, "artifacts", 800000, []structGenColSpec{
		{name: "artifact_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 800000},
		{name: "build_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, ndv: 400000},
		{name: "kind", dataType: "varchar", colType: "varchar(16)", class: db.ColumnDataTypeString, ndv: 6},
	})
	artifacts.Stats.Histograms["kind"] = &db.Histogram{
		HistogramType: "singleton", DataType: "string", SamplingRate: 1,
		CharsetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci",
		Buckets: []db.HistogramBucket{
			{LowerBound: "binary", UpperBound: "binary", DistinctCount: 1, Frequency: 0.1},
			{LowerBound: "log", UpperBound: "log", DistinctCount: 1, Frequency: 1.0},
		},
	}
	orgs.Stats.Histograms["org_id"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(101), UpperBound: int64(101), DistinctCount: 1, Frequency: 1.0 / 50000.0},
			{LowerBound: int64(102), UpperBound: int64(102), DistinctCount: 1, Frequency: 1.0},
		},
	}

	tables := map[string]*db.TableInfo{
		"orgs":      orgs,
		"projects":  projects,
		"builds":    builds,
		"artifacts": artifacts,
	}
	infos := keyedStructGenInfos(tables)

	// Qualifying variant: 3-level nested EXISTS (4 tables) with composite
	// correlation (org_id, project_id) bound via outer constant org_id = 101,
	// without ORDER BY or LIMIT.
	sql := `SELECT o.org_id
FROM orgs o
WHERE o.org_id = 101
  AND EXISTS (
    SELECT 1 FROM projects p
    WHERE p.org_id = o.org_id AND p.env = 'prod'
      AND EXISTS (
        SELECT 1 FROM builds b
        WHERE b.org_id = p.org_id AND b.project_id = p.project_id AND b.status = 'GREEN'
          AND EXISTS (
            SELECT 1 FROM artifacts a
            WHERE a.build_id = b.build_id AND a.kind = 'binary'
          )
      )
  )`
	q := parseStructGenQuery(t, tables, sql)
	b := NewInternalWhatIfBackend(nil, infos)
	opts := RecommendationOptimizeOptions()

	baseDesign := NewPhysicalDesign(infos)
	basePlan, err := b.Optimize(context.Background(), q, baseDesign, opts)
	require.NoError(t, err)
	require.True(t, basePlan.Valid)

	candDesign := NewPhysicalDesign(infos)
	pIdx, err := projects.BuildVirtualIndex("projects", []string{"org_id", "env", "project_id"}, false)
	require.NoError(t, err)
	bIdx, err := builds.BuildVirtualIndex("builds", []string{"org_id", "project_id", "status", "build_id"}, false)
	require.NoError(t, err)
	aIdx, err := artifacts.BuildVirtualIndex("artifacts", []string{"build_id", "kind"}, false)
	require.NoError(t, err)
	candDesign.Tables[relation.Key{Database: "test_gen", Table: "projects"}].AddedIndexes = []*db.VirtualIndex{pIdx}
	candDesign.Tables[relation.Key{Database: "test_gen", Table: "builds"}].AddedIndexes = []*db.VirtualIndex{bIdx}
	candDesign.Tables[relation.Key{Database: "test_gen", Table: "artifacts"}].AddedIndexes = []*db.VirtualIndex{aIdx}

	probe := b.buildExistenceProbe(q.Subqueries[0], q.Tables[0], candDesign, opts, maxExistenceProbeDepth)
	require.NotNil(t, probe, "3-level nested EXISTS with composite (org_id, project_id) keys must build a complete existence probe")
	require.NotNil(t, probe.child)
	require.NotNil(t, probe.child.child)

	candPlan, err := b.Optimize(context.Background(), q, candDesign, opts)
	require.NoError(t, err)
	require.True(t, candPlan.Valid)
	require.Equal(t, basePlan.OutputRows, candPlan.OutputRows, "physical index additions must preserve logical output rows")
	require.Less(t, candPlan.TotalCost, basePlan.TotalCost, "3-level composite indexes must lower total cost")

	// Counterexample: mismatched signedness/type (INT vs BIGINT) on correlation
	// key must be rejected by buildExistenceProbe to preserve SQL type semantics.
	mismatchProjects := makeStructGenTable(t, "projects", 200000, []structGenColSpec{
		{name: "org_id", dataType: "bigint", colType: "bigint", class: db.ColumnDataTypeInt, pk: true, ndv: 50000},
		{name: "project_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 200000},
		{name: "env", dataType: "varchar", colType: "varchar(16)", class: db.ColumnDataTypeString, ndv: 4},
	})
	mismatchTables := map[string]*db.TableInfo{
		"orgs":      orgs,
		"projects":  mismatchProjects,
		"builds":    builds,
		"artifacts": artifacts,
	}
	mismatchInfos := keyedStructGenInfos(mismatchTables)
	mq := parseStructGenQuery(t, mismatchTables, sql)
	mb := NewInternalWhatIfBackend(nil, mismatchInfos)
	require.Nil(t, mb.buildExistenceProbe(mq.Subqueries[0], mq.Tables[0], NewPhysicalDesign(mismatchInfos), opts, maxExistenceProbeDepth),
		"mismatched correlation column types (int vs bigint) must reject parameterized existence probe")
}

func TestNonNumericCompositeGroupByAndPrefixIndexCounterexample(t *testing.T) {
	ledger := makeStructGenTable(t, "billing_ledger", 200000, []structGenColSpec{
		{name: "id", dataType: "bigint", colType: "bigint", class: db.ColumnDataTypeInt, pk: true, ndv: 200000},
		{name: "status", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, ndv: 2},
		{name: "region_code", dataType: "varchar", colType: "varchar(16)", class: db.ColumnDataTypeString, ndv: 5},
		{name: "bill_day", dataType: "date", colType: "date", class: db.ColumnDataTypeOther, ndv: 10},
		{name: "amount", dataType: "decimal", colType: "decimal(12,2)", class: db.ColumnDataTypeFloat, ndv: 50000},
	})
	// Nearby counterexample: an existing prefix index (status, region_code(4), bill_day)
	// cannot guarantee full-width grouping/ordering on region_code.
	addStructGenIndex(t, ledger, "idx_prefix_status_region_day", []string{"status", "region_code", "bill_day"}, false, false, []bool{true, false, true})

	tables := map[string]*db.TableInfo{"billing_ledger": ledger}
	infos := keyedStructGenInfos(tables)

	sql := `SELECT region_code, bill_day, SUM(amount) AS total_amount
FROM billing_ledger
WHERE status = 1
GROUP BY region_code, bill_day
ORDER BY region_code, bill_day
LIMIT 10`
	q := parseStructGenQuery(t, tables, sql)
	b := NewInternalWhatIfBackend(nil, infos)
	opts := RecommendationOptimizeOptions()

	baseDesign := NewPhysicalDesign(infos)
	basePlan, err := b.Optimize(context.Background(), q, baseDesign, opts)
	require.NoError(t, err)
	require.True(t, basePlan.Valid)
	require.True(t, structGenPlanHasOperator(basePlan.Root, PlanSort),
		"prefix index on VARCHAR GROUP BY/ORDER BY column must not eliminate PlanSort")

	// Qualifying variant: full-width composite index (status, region_code, bill_day)
	// satisfies both the composite non-numeric GROUP BY and ORDER BY, reducing cost.
	candDesign := NewPhysicalDesign(infos)
	fullIdx, err := ledger.BuildVirtualIndex("billing_ledger", []string{"status", "region_code", "bill_day"}, false)
	require.NoError(t, err)
	candDesign.Tables[relation.Key{Database: "test_gen", Table: "billing_ledger"}].AddedIndexes = []*db.VirtualIndex{fullIdx}

	candPlan, err := b.Optimize(context.Background(), q, candDesign, opts)
	require.NoError(t, err)
	require.True(t, candPlan.Valid)
	require.False(t, structGenPlanHasOperator(candPlan.Root, PlanSort),
		"full-width composite index on (status, region_code, bill_day) must eliminate PlanSort for non-numeric composite GROUP BY")
	require.Equal(t, basePlan.OutputRows, candPlan.OutputRows)
	require.Less(t, candPlan.TotalCost, basePlan.TotalCost)
}

func structGenPlanHasOperator(node *PlanNode, op PlanOperator) bool {
	if node == nil {
		return false
	}
	if node.Operator == op {
		return true
	}
	for _, child := range node.Children {
		if structGenPlanHasOperator(child, op) {
			return true
		}
	}
	return false
}

func TestGeneralizedIntermediateExistsDriversMultiLevelAndBoundaries(t *testing.T) {
	// Independent 4-table linear EXISTS hierarchy:
	// accounts (composite INT PK) -> invoices -> shipments -> parcel_events.
	buildTables := func(t *testing.T) map[string]*db.TableInfo {
		t.Helper()
		accounts := makeStructGenTable(t, "accounts", 80000, []structGenColSpec{
			{name: "region_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 8},
			{name: "account_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 80000},
			{name: "tier", dataType: "varchar", colType: "varchar(16)", class: db.ColumnDataTypeString, ndv: 4},
			{name: "account_code", dataType: "varchar", colType: "varchar(32)", class: db.ColumnDataTypeString, ndv: 80000},
		})
		invoices := makeStructGenTable(t, "invoices", 200000, []structGenColSpec{
			{name: "invoice_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 200000},
			{name: "region_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, ndv: 8},
			{name: "account_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, ndv: 60000},
			{name: "currency", dataType: "char", colType: "char(3)", class: db.ColumnDataTypeString, ndv: 2},
		})
		invoices.Stats.Histograms["currency"] = &db.Histogram{
			HistogramType: "singleton", DataType: "string", SamplingRate: 1,
			CharsetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci",
			Buckets: []db.HistogramBucket{
				{LowerBound: "CHF", UpperBound: "CHF", DistinctCount: 1, Frequency: 15.0 / 200000.0},
				{LowerBound: "USD", UpperBound: "USD", DistinctCount: 1, Frequency: 1.0},
			},
		}
		shipments := makeStructGenTable(t, "shipments", 300000, []structGenColSpec{
			{name: "shipment_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 300000},
			{name: "invoice_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, ndv: 180000},
			{name: "carrier", dataType: "varchar", colType: "varchar(16)", class: db.ColumnDataTypeString, ndv: 2},
		})
		shipments.Stats.Histograms["carrier"] = &db.Histogram{
			HistogramType: "singleton", DataType: "string", SamplingRate: 1,
			CharsetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci",
			Buckets: []db.HistogramBucket{
				{LowerBound: "SPECIAL", UpperBound: "SPECIAL", DistinctCount: 1, Frequency: 20.0 / 300000.0},
				{LowerBound: "STD", UpperBound: "STD", DistinctCount: 1, Frequency: 1.0},
			},
		}
		parcelEvents := makeStructGenTable(t, "parcel_events", 500000, []structGenColSpec{
			{name: "event_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 500000},
			{name: "shipment_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, ndv: 250000},
			{name: "event_code", dataType: "varchar", colType: "varchar(16)", class: db.ColumnDataTypeString, ndv: 2},
		})
		parcelEvents.Stats.Histograms["event_code"] = &db.Histogram{
			HistogramType: "singleton", DataType: "string", SamplingRate: 1,
			CharsetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci",
			Buckets: []db.HistogramBucket{
				{LowerBound: "LOST", UpperBound: "LOST", DistinctCount: 1, Frequency: 0.2},
				{LowerBound: "OK", UpperBound: "OK", DistinctCount: 1, Frequency: 1.0},
			},
		}
		addStructGenIndex(t, parcelEvents, "idx_pe_ship_code", []string{"shipment_id", "event_code"}, false, false, nil)
		return map[string]*db.TableInfo{
			"accounts":      accounts,
			"invoices":      invoices,
			"shipments":     shipments,
			"parcel_events": parcelEvents,
		}
	}

	t.Run("4-table chain drives from depth-2 intermediate relation when selective", func(t *testing.T) {
		tables := buildTables(t)
		infos := keyedStructGenInfos(tables)
		sql := `SELECT a.account_code
FROM accounts a
WHERE a.tier = 'ENTERPRISE'
  AND EXISTS (
    SELECT 1 FROM invoices inv
    WHERE inv.region_id = a.region_id AND inv.account_id = a.account_id AND inv.currency = 'USD'
      AND EXISTS (
        SELECT 1 FROM shipments sh
        WHERE sh.invoice_id = inv.invoice_id AND sh.carrier = 'SPECIAL'
          AND EXISTS (
            SELECT 1 FROM parcel_events pe
            WHERE pe.shipment_id = sh.shipment_id AND pe.event_code = 'OK'
          )
      )
  )
ORDER BY a.account_code DESC
LIMIT 10`
		q := parseStructGenQuery(t, tables, sql)
		b := NewInternalWhatIfBackend(nil, infos)
		opts := RecommendationOptimizeOptions()

		// Baseline has no index on shipments(carrier) or shipments(invoice_id).
		baseDesign := NewPhysicalDesign(infos)
		basePlan, err := b.Optimize(context.Background(), q, baseDesign, opts)
		require.NoError(t, err)
		require.True(t, basePlan.Valid)

		// Candidate adds shipments(carrier): enables d=2 intermediate driver
		// (sh -> PK eq_ref inv -> PK eq_ref a -> FirstMatch pe).
		candDesign := NewPhysicalDesign(infos)
		shCarrierIdx, err := tables["shipments"].BuildVirtualIndex("shipments", []string{"carrier"}, false)
		require.NoError(t, err)
		candDesign.Tables[relation.Key{Database: "test_gen", Table: "shipments"}].AddedIndexes = []*db.VirtualIndex{shCarrierIdx}

		outerEst, _, err := b.optimizeSingleTable(context.Background(), q, candDesign, opts)
		require.NoError(t, err)
		outerBase, _ := detachPostFilterRootOperators(outerEst.Root)

		driver, _, warnings := b.buildNestedExistsDriver(context.Background(), q, outerBase, q.Subqueries[0], candDesign, opts, nil)
		require.NotNil(t, driver, "4-table chain must enumerate depth-2 intermediate driver")
		require.EqualValues(t, PlanDuplicateWeedout, driver.Operator)
		require.Equal(t, "sh", driver.Details["driving_table"])
		require.Equal(t, []string{"a.region_id", "a.account_id"}, driver.Details["row_identity"])
		require.NotEmpty(t, warnings)
		// Verify operator tree: DuplicateWeedout -> FirstMatch(NLJ(NLJ(sh, inv), a), pe).
		fm := driver.Children[0]
		require.EqualValues(t, PlanFirstMatch, fm.Operator)
		upOuter := fm.Children[0]
		require.EqualValues(t, PlanNestedLoopJoin, upOuter.Operator)
		require.Equal(t, "a", upOuter.Children[1].Details["alias"])
		require.Equal(t, string(AccessMethodIndexEqRef), upOuter.Children[1].Details["access_method"])
		upInv := upOuter.Children[0]
		require.EqualValues(t, PlanNestedLoopJoin, upInv.Operator)
		require.Equal(t, "inv", upInv.Children[1].Details["alias"])
		require.Equal(t, string(AccessMethodIndexEqRef), upInv.Children[1].Details["access_method"])
		require.Equal(t, "sh", upInv.Children[0].Details["alias"])

		// Whole-query optimization picks the d=2 driver and restores PlanSort for ORDER BY.
		candPlan, err := b.Optimize(context.Background(), q, candDesign, opts)
		require.NoError(t, err)
		require.True(t, candPlan.Valid)
		require.Equal(t, basePlan.OutputRows, candPlan.OutputRows)
		require.Less(t, candPlan.TotalCost, basePlan.TotalCost)
		require.EqualValues(t, PlanLimit, candPlan.Root.Operator)
		require.EqualValues(t, PlanSort, candPlan.Root.Children[0].Operator)
		require.EqualValues(t, PlanDuplicateWeedout, candPlan.Root.Children[0].Children[0].Operator)
		require.Equal(t, "sh", candPlan.Root.Children[0].Children[0].Details["driving_table"])

		// Classic path must remain strictly disabled under WholeQueryCost.
		classicNil, _, _ := b.buildClassicFlattenedNestedExistsPlan(context.Background(), q, outerBase, q.Subqueries[0], candDesign, opts)
		require.Nil(t, classicNil)
	})

	t.Run("4-table chain compares d=1 vs d=2 drivers and enforces MaxExistenceProbeDepth", func(t *testing.T) {
		tables := buildTables(t)
		addStructGenIndex(t, tables["invoices"], "idx_inv_curr", []string{"currency"}, false, false, nil)
		addStructGenIndex(t, tables["shipments"], "idx_sh_inv_carrier", []string{"invoice_id", "carrier"}, false, false, nil)
		addStructGenIndex(t, tables["shipments"], "idx_sh_carrier", []string{"carrier"}, false, false, nil)
		infos := keyedStructGenInfos(tables)

		// invoices.currency = 'CHF' selects ~15 rows; shipments.carrier = 'STD' selects ~255k rows.
		// So d=1 (inv with 2-level downward FirstMatch sh->pe) beats d=2 (sh).
		sql := `SELECT a.account_code
FROM accounts a
WHERE a.tier = 'ENTERPRISE'
  AND EXISTS (
    SELECT 1 FROM invoices inv
    WHERE inv.region_id = a.region_id AND inv.account_id = a.account_id AND inv.currency = 'CHF'
      AND EXISTS (
        SELECT 1 FROM shipments sh
        WHERE sh.invoice_id = inv.invoice_id AND sh.carrier = 'STD'
          AND EXISTS (
            SELECT 1 FROM parcel_events pe
            WHERE pe.shipment_id = sh.shipment_id AND pe.event_code = 'OK'
          )
      )
  )`
		q := parseStructGenQuery(t, tables, sql)
		b := NewInternalWhatIfBackend(nil, infos)
		design := NewPhysicalDesign(infos)
		opts := RecommendationOptimizeOptions()
		outerBase := &PlanNode{Operator: PlanTableScan, OutputRows: 20000, CostRows: 20000}

		driver, _, _ := b.buildNestedExistsDriver(context.Background(), q, outerBase, q.Subqueries[0], design, opts, nil)
		require.NotNil(t, driver)
		require.Equal(t, "inv", driver.Details["driving_table"], "selective d=1 driver with 2-level downward probe must beat unselective d=2 driver")
		require.EqualValues(t, PlanFirstMatch, driver.Children[0].Operator)
		require.EqualValues(t, PlanFirstMatch, driver.Children[0].Children[1].Operator, "downward probe for d=1 must be a nested PlanFirstMatch over sh->pe")

		// Restricting MaxExistenceProbeDepth=1 skips d=1 (downDepth=2) and admits d=2 (downDepth=1).
		tightOpts := opts
		tightOpts.MaxExistenceProbeDepth = 1
		boundedDriver, _, _ := b.buildNestedExistsDriver(context.Background(), q, outerBase, q.Subqueries[0], design, tightOpts, nil)
		require.NotNil(t, boundedDriver)
		require.Equal(t, "sh", boundedDriver.Details["driving_table"], "depth budget 1 must skip d=1 (downDepth=2) and fall back to eligible d=2 (downDepth=1)")
	})

	t.Run("sibling required WHERE EXISTS still allows intermediate driver enumeration", func(t *testing.T) {
		tables := buildTables(t)
		addStructGenIndex(t, tables["shipments"], "idx_sh_carrier", []string{"carrier"}, false, false, nil)
		audit := makeStructGenTable(t, "account_audits", 50000, []structGenColSpec{
			{name: "audit_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, pk: true, ndv: 50000},
			{name: "region_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, ndv: 8},
			{name: "account_id", dataType: "int", colType: "int", class: db.ColumnDataTypeInt, ndv: 40000},
		})
		tables["account_audits"] = audit
		infos := keyedStructGenInfos(tables)

		sql := `SELECT a.account_code
FROM accounts a
WHERE a.tier = 'ENTERPRISE'
  AND EXISTS (
    SELECT 1 FROM invoices inv
    WHERE inv.region_id = a.region_id AND inv.account_id = a.account_id AND inv.currency = 'USD'
      AND EXISTS (
        SELECT 1 FROM shipments sh
        WHERE sh.invoice_id = inv.invoice_id AND sh.carrier = 'SPECIAL'
          AND EXISTS (
            SELECT 1 FROM parcel_events pe
            WHERE pe.shipment_id = sh.shipment_id AND pe.event_code = 'OK'
          )
      )
  )
  AND EXISTS (
    SELECT 1 FROM account_audits au
    WHERE au.region_id = a.region_id AND au.account_id = a.account_id
  )`
		q := parseStructGenQuery(t, tables, sql)
		b := NewInternalWhatIfBackend(nil, infos)
		design := NewPhysicalDesign(infos)
		opts := RecommendationOptimizeOptions()
		outerBase := &PlanNode{Operator: PlanTableScan, OutputRows: 20000, CostRows: 20000}

		driver, _, _ := b.buildNestedExistsDriver(context.Background(), q, outerBase, q.Subqueries[0], design, opts, nil)
		require.NotNil(t, driver, "sibling required WHERE EXISTS must not block intermediate driver enumeration")
		require.Equal(t, "sh", driver.Details["driving_table"])

		plan, err := b.Optimize(context.Background(), q, design, opts)
		require.NoError(t, err)
		require.True(t, plan.Valid)
	})

	t.Run("counterexamples reject ineligible intermediate drivers cleanly", func(t *testing.T) {
		baseSQL := `SELECT a.account_code
FROM accounts a
WHERE a.tier = 'ENTERPRISE'
  AND EXISTS (
    SELECT 1 FROM invoices inv
    WHERE inv.region_id = a.region_id AND inv.account_id = a.account_id AND inv.currency = 'USD'
      AND EXISTS (
        SELECT 1 FROM shipments sh
        WHERE sh.invoice_id = inv.invoice_id AND sh.carrier = 'SPECIAL'
          AND EXISTS (
            SELECT 1 FROM parcel_events pe
            WHERE pe.shipment_id = sh.shipment_id AND pe.event_code = 'OK'
          )
      )
  )`
		t.Run("nullable upward key rejects d=2 driver", func(t *testing.T) {
			tables := buildTables(t)
			addStructGenIndex(t, tables["shipments"], "idx_sh_carrier", []string{"carrier"}, false, false, nil)
			tables["shipments"].GetColumn("invoice_id").IsNullable = true
			infos := keyedStructGenInfos(tables)
			q := parseStructGenQuery(t, tables, baseSQL)
			b := NewInternalWhatIfBackend(nil, infos)
			outerBase := &PlanNode{Operator: PlanTableScan, OutputRows: 20000, CostRows: 20000}
			driver, _, _ := b.buildNestedExistsDriver(context.Background(), q, outerBase, q.Subqueries[0], NewPhysicalDesign(infos), RecommendationOptimizeOptions(), nil)
			require.Nil(t, driver, "nullable sh.invoice_id must prevent d=2 driver while d=1 lacks sh(invoice_id) index")
		})

		t.Run("disabled firstmatch or duplicateweedout rejects intermediate driver", func(t *testing.T) {
			for _, sw := range []string{
				"semijoin=on,firstmatch=off,duplicateweedout=on,loosescan=on,materialization=on",
				"semijoin=on,firstmatch=on,duplicateweedout=off,loosescan=on,materialization=on",
			} {
				tables := buildTables(t)
				addStructGenIndex(t, tables["shipments"], "idx_sh_carrier", []string{"carrier"}, false, false, nil)
				for _, info := range tables {
					info.Stats.OptimizerSwitches = db.ParseOptimizerSwitch(sw)
				}
				infos := keyedStructGenInfos(tables)
				q := parseStructGenQuery(t, tables, baseSQL)
				b := NewInternalWhatIfBackend(nil, infos)
				outerBase := &PlanNode{Operator: PlanTableScan, OutputRows: 20000, CostRows: 20000}
				driver, _, _ := b.buildNestedExistsDriver(context.Background(), q, outerBase, q.Subqueries[0], NewPhysicalDesign(infos), RecommendationOptimizeOptions(), nil)
				require.Nil(t, driver, "switch %s must disable intermediate driver", sw)
			}
		})

		t.Run("grandparent correlation rejects flattening", func(t *testing.T) {
			tables := buildTables(t)
			addStructGenIndex(t, tables["shipments"], "idx_sh_carrier", []string{"carrier"}, false, false, nil)
			infos := keyedStructGenInfos(tables)
			badSQL := strings.Replace(baseSQL, "sh.invoice_id = inv.invoice_id", "sh.invoice_id = a.account_id", 1)
			q := parseStructGenQuery(t, tables, badSQL)
			b := NewInternalWhatIfBackend(nil, infos)
			outerBase := &PlanNode{Operator: PlanTableScan, OutputRows: 20000, CostRows: 20000}
			driver, _, _ := b.buildNestedExistsDriver(context.Background(), q, outerBase, q.Subqueries[0], NewPhysicalDesign(infos), RecommendationOptimizeOptions(), nil)
			require.Nil(t, driver)
		})

		t.Run("STRAIGHT_JOIN at level 2 rejects flattening", func(t *testing.T) {
			tables := buildTables(t)
			addStructGenIndex(t, tables["shipments"], "idx_sh_carrier", []string{"carrier"}, false, false, nil)
			infos := keyedStructGenInfos(tables)
			badSQL := strings.Replace(baseSQL, "SELECT 1 FROM shipments sh", "SELECT STRAIGHT_JOIN 1 FROM shipments sh", 1)
			q := parseStructGenQuery(t, tables, badSQL)
			b := NewInternalWhatIfBackend(nil, infos)
			outerBase := &PlanNode{Operator: PlanTableScan, OutputRows: 20000, CostRows: 20000}
			driver, _, _ := b.buildNestedExistsDriver(context.Background(), q, outerBase, q.Subqueries[0], NewPhysicalDesign(infos), RecommendationOptimizeOptions(), nil)
			require.Nil(t, driver)
		})
	})
}
