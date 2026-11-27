package cost

import (
	"encoding/json"
	"math"
	"testing"

	tidbParser "github.com/pingcap/tidb/pkg/parser"
	"github.com/stretchr/testify/assert"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// mockColumnProvider 测试用的列提供器
type mockColumnProvider struct {
	tables map[string][]string
}

func newMockColumnProvider() *mockColumnProvider {
	return &mockColumnProvider{
		tables: map[string][]string{
			"users":  {"id", "name", "age", "city", "email"},
			"orders": {"id", "user_id", "amount", "created_at"},
			"t1":     {"a", "b", "c"},
			"t2":     {"x", "y", "z"},
			"t3":     {"d", "e"},
		},
	}
}

func (p *mockColumnProvider) GetTableColumns(schema, tableName string) []string {
	return p.tables[tableName]
}

func (p *mockColumnProvider) GetPrimaryKeyColumns(schema, tableName string) []string {
	return nil
}

// parseExplainJSON 解析EXPLAIN JSON结果
func parseExplainJSON(t *testing.T, explainJson string) explain.ExplainResult {
	result := explain.ExplainJsonResult{}
	if err := json.Unmarshal([]byte(explainJson), &result); err != nil {
		t.Fatalf("Failed to parse EXPLAIN JSON: %v\nJSON: %s", err, explainJson)
	}
	result2 := explain.ConvertToQueryBlock(result.QueryBlock)
	return explain.ExplainResult{QueryBlock: result2}
}

// testParseSQLToNode 解析 SQL 语句
func testParseSQLToNode(t *testing.T, query string) parser.StmtNode {
	p := tidbParser.New()
	stmts, _, err := p.Parse(query, "", "")
	if err != nil {
		t.Fatalf("Failed to parse SQL: %v\nQuery: %s", err, query)
	}
	if len(stmts) == 0 {
		t.Fatalf("No statement parsed from query: %s", query)
	}
	return parser.ConvertTiDBStmtToCustom(stmts[0])
}

// createTestTableInfo 创建测试用的TableInfo
func createTestTableInfo(tableName string, rows int64) *db.TableInfo {
	return &db.TableInfo{
		Meta: &db.TableMeta{
			Name: tableName,
			Rows: rows,
		},
		Stats: &db.TableStats{
			Table:       tableName,
			TotalRows:   rows,
			TotalPages:  rows / 100,
			RowsPerPage: 100,
		},
	}
}

func TestEstimateBestAccessPathCostNilInputs(t *testing.T) {
	// 测试 nil table
	result := EstimateBestAccessPathCost(nil, []*db.VirtualIndex{}, nil, TableInfoMap{}, nil)
	assert.NotNil(t, result)
	assert.Equal(t, 0.0, result.TotalCost)

	// 测试空 indexes
	result = EstimateBestAccessPathCost(nil, []*db.VirtualIndex{}, nil, TableInfoMap{TableInfos: keyedTableInfos(map[string]*db.TableInfo{})}, nil)
	assert.NotNil(t, result)
	assert.Equal(t, 0.0, result.TotalCost)

	// 测试空 tableInfo
	result = EstimateBestAccessPathCost(nil, []*db.VirtualIndex{{Name: "idx_test"}}, nil, TableInfoMap{TableInfos: keyedTableInfos(map[string]*db.TableInfo{})}, nil)
	assert.NotNil(t, result)
	assert.Equal(t, 0.0, result.TotalCost)
}

func TestEstimateBestAccessPathCostSimpleQuery(t *testing.T) {
	query := "SELECT * FROM users WHERE age = 25"
	explainJson := `{
  "query_block": {
    "select_id": 1,
    "cost_info": {
      "query_cost": "100.00"
    },
    "table": {
      "table_name": "users",
      "access_type": "ALL",
      "rows_examined_per_scan": 1000,
      "rows_produced_per_join": 100,
      "filtered": "10.00",
      "cost_info": {
        "read_cost": "90.00",
        "eval_cost": "10.00",
        "prefix_cost": "100.00",
        "data_read_per_join": "42400"
      }
    }
  }
}`

	columnProvider := newMockColumnProvider()

	// 解析 SQL 和 EXPLAIN
	stmt := testParseSQLToNode(t, query)
	explainResult := parseExplainJSON(t, explainJson)
	table, err := explain.AnalyzeExplainToVirtualTable(stmt, explainResult, columnProvider)
	assert.NoError(t, err, "AnalyzeExplainToVirtualTable failed")

	// 创建测试表信息
	tableInfo := createTestTableInfo("users", 10000)

	// 创建虚拟索引 (age)
	virtualIndex := &db.VirtualIndex{
		TableL:   "users",
		Name:     "idx_age",
		ColumnsL: []string{"age"},
		ColumnsO: []string{"age"},
		IsUnique: false,
		Statistics: &db.IndexStats{
			Name:                "idx_age",
			Cardinality:         100,
			PrefixCardinalities: []int64{100},
		},
	}

	tableInfoMap := TableInfoMap{
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"users": tableInfo,
		}),
	}

	// 执行成本估算
	result := EstimateBestAccessPathCost(nil, []*db.VirtualIndex{virtualIndex}, table, tableInfoMap, nil)

	// 验证结果
	assert.NotNil(t, result)
	// 使用索引后，成本应该比全表扫描低
	assert.Greater(t, result.EstimatedRows, int64(0))
	t.Logf("EstimatedRows: %d, TotalCost: %.2f, AccessMethod: %s",
		result.EstimatedRows, result.TotalCost, result.AccessMethod)
}

// =============================================================================
// Complex Test Case 1: Multi-Column Range with AND Conditions
// =============================================================================
// This test validates the cost calculation for a complex query with:
// - Multiple range conditions on different columns
// - AND logic combining conditions
// - Different selectivity for each condition
//
// MySQL Implementation vs This Implementation:
// - MySQL uses index dive for accurate range estimation
// - This implementation uses selectivity multiplication for AND conditions
// - MySQL considers ICP (Index Condition Pushdown) for secondary conditions
// - This implementation doesn't consider ICP
func TestComplexCase1_MultiColumnRangeWithAnd(t *testing.T) {
	// Scenario: orders table with 1,000,000 rows
	// Query: SELECT * FROM orders WHERE customer_id > 5000 AND order_date BETWEEN '2024-01-01' AND '2024-06-30'
	// Expected behavior:
	// - customer_id > 5000 selectivity ~= 0.5 (half of customers)
	// - order_date BETWEEN selectivity ~= 0.5 (half year)
	// - Combined selectivity ~= 0.25
	query := "SELECT * FROM orders WHERE customer_id > 5000 AND order_date BETWEEN '2024-01-01' AND '2024-06-30'"

	explainJson := `{
  "query_block": {
    "select_id": 1,
    "cost_info": {
      "query_cost": "50000.00"
    },
    "table": {
      "table_name": "orders",
      "access_type": "ALL",
      "rows_examined_per_scan": 1000000,
      "rows_produced_per_join": 250000,
      "filtered": "25.00",
      "cost_info": {
        "read_cost": "45000.00",
        "eval_cost": "5000.00",
        "prefix_cost": "50000.00"
      }
    }
  }
}`
	columnProvider := newMockColumnProvider()

	stmt := testParseSQLToNode(t, query)
	explainResult := parseExplainJSON(t, explainJson)
	table, err := explain.AnalyzeExplainToVirtualTable(stmt, explainResult, columnProvider)
	assert.NoError(t, err, "AnalyzeExplainToVirtualTable failed")

	// Create table info with realistic statistics
	// 1M rows, ~150 bytes per row, ~100 rows per page
	tableInfo := &db.TableInfo{
		Meta: &db.TableMeta{
			Name:         "orders",
			Rows:         1000000,
			DataLength:   150 * 1024 * 1024, // 150MB data file
			AvgRowLength: 150,
		},
		Stats: &db.TableStats{
			Table:       "orders",
			TotalRows:   1000000,
			TotalPages:  10000,
			RowsPerPage: 100,
		},
	}

	// Create virtual indexes for each condition
	// Index on customer_id (for range scan)
	idxCustomer := db.NewVirtualIndex("orders", "idx_customer_id",
		[]string{"customer_id"}, &db.IndexStats{
			Name:                "idx_customer_id",
			Cardinality:         10000, // 10000 unique customers
			PrefixCardinalities: []int64{10000},
			TreeHeight:          3,
		})

	// Index on order_date (for range scan)
	idxOrderDate := db.NewVirtualIndex("orders", "idx_order_date",
		[]string{"order_date"}, &db.IndexStats{
			Name:                "idx_order_date",
			Cardinality:         365, // 365 unique dates
			PrefixCardinalities: []int64{365},
			TreeHeight:          3,
		})

	tableInfoMap := TableInfoMap{
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"orders": tableInfo,
		}),
	}

	// Test with single index (customer_id)
	t.Run("SingleIndex_CustomerId", func(t *testing.T) {
		result := EstimateBestAccessPathCost(nil, []*db.VirtualIndex{idxCustomer}, table, tableInfoMap, nil)
		assert.NotNil(t, result)
		t.Logf("Single index (customer_id): EstimatedRows=%d, TotalCost=%.2f, AccessMethod=%s",
			result.EstimatedRows, result.TotalCost, result.AccessMethod)

		// Should use index range scan
		assert.Contains(t, []AccessMethod{AccessMethodIndexRangeScan, AccessMethodTableScan}, result.AccessMethod)
	})

	// Test with single index (order_date)
	t.Run("SingleIndex_OrderDate", func(t *testing.T) {
		result := EstimateBestAccessPathCost(nil, []*db.VirtualIndex{idxOrderDate}, table, tableInfoMap, nil)
		assert.NotNil(t, result)
		t.Logf("Single index (order_date): EstimatedRows=%d, TotalCost=%.2f, AccessMethod=%s",
			result.EstimatedRows, result.TotalCost, result.AccessMethod)
	})

	// Test with both indexes (potential Index Merge Intersection)
	t.Run("BothIndexes_PotentialMerge", func(t *testing.T) {
		result := EstimateBestAccessPathCost(nil, []*db.VirtualIndex{idxCustomer, idxOrderDate}, table, tableInfoMap, nil)
		assert.NotNil(t, result)
		t.Logf("Both indexes: EstimatedRows=%d, TotalCost=%.2f, AccessMethod=%s, Details=%s",
			result.EstimatedRows, result.TotalCost, result.AccessMethod, result.Details)

		// The optimizer should choose the better option between:
		// 1. Using single best index
		// 2. Index Merge Intersection (if beneficial)
	})

	// Test full table scan cost for comparison
	t.Run("FullTableScan", func(t *testing.T) {
		ctx := NewCostContext(nil)
		scanCost := estimateTableScanCost80(ctx, tableInfo, 0.25, 250000)
		t.Logf("Full table scan: EstimatedRows=%d, TotalCost=%.2f",
			scanCost.EstimatedRows, scanCost.TotalCost)

		// Verify sweep read cost calculation
		// For 150MB table (larger than 100MB buffer), should have disk I/O cost
		dataLength := tableInfo.GetDataLength()
		inMemEst := estimateInMemoryBuffer(dataLength, defaultMemoryBufferSize80)
		t.Logf("Memory estimation: dataLength=%d bytes, inMemoryEstimate=%.4f",
			dataLength, inMemEst)

		// 150MB > 100MB buffer, so should not be fully cached
		assert.Less(t, inMemEst, 1.0, "Large table should not be fully cached")
	})
}

// TestBusyBlocksFormula validates the busy blocks calculation
func TestBusyBlocksFormula(t *testing.T) {
	// MySQL formula: busy_blocks = n_blocks * (1.0 - pow(1.0 - 1.0/n_blocks, nrows))
	// This is the "coupon collector" probability formula

	testCases := []struct {
		nBlocks       float64
		nRows         float64
		expectedRatio float64 // busy_blocks / n_blocks
		description   string
	}{
		{1000, 1, 0.001, "1 row from 1000 blocks: ~0.1% of blocks"},
		{1000, 100, 0.095, "100 rows from 1000 blocks: ~9.5% of blocks"},
		{1000, 1000, 0.632, "1000 rows from 1000 blocks: ~63.2% of blocks"},
		{1000, 10000, 0.99995, "10000 rows from 1000 blocks: ~100% of blocks"},
	}

	for _, tc := range testCases {
		busyBlocks := tc.nBlocks * (1.0 - math.Pow(1.0-1.0/tc.nBlocks, tc.nRows))
		actualRatio := busyBlocks / tc.nBlocks
		t.Logf("%s: busyBlocks=%.2f, ratio=%.4f (expected ~%.4f)",
			tc.description, busyBlocks, actualRatio, tc.expectedRatio)
		assert.InDelta(t, tc.expectedRatio, actualRatio, 0.02,
			"Busy blocks ratio should match expected value")
	}
}

// TestindexMatcheding tests that composite indexes are properly matched
// and their prefix cardinalities are used correctly for selectivity estimation.
//
// MySQL composite index usage rules:
// 1. Equality conditions must match consecutive prefix columns
// 2. A range condition can be used on the column after equality prefix
// 3. Columns after a range condition cannot use the index
func TestIndexMatcheding(t *testing.T) {
	// Create table info with composite index statistics
	tableInfo := &db.TableInfo{
		Meta: &db.TableMeta{
			Name:       "orders",
			Rows:       100000,
			DataLength: 100 * 1024 * 1024, // 100MB
		},
		Stats: &db.TableStats{
			Table:       "orders",
			TotalRows:   100000,
			TotalPages:  1000,
			RowsPerPage: 100,
		},
	}
	tableInfo.Stats.InitColumnsMap()

	// Create composite index (customer_id, status, order_date)
	// PrefixCardinalities:
	// - [0] = 1000: distinct(customer_id) = 1000
	// - [1] = 3000: distinct(customer_id, status) = 3000 (each customer has ~3 statuses)
	// - [2] = 100000: distinct(customer_id, status, order_date) = 100000 (full cardinality)
	compositeIndex := db.NewVirtualIndex("orders", "idx_customer_status_date",
		[]string{"customer_id", "status", "order_date"}, &db.IndexStats{
			Name:                "idx_customer_status_date",
			Cardinality:         100000,
			PrefixCardinalities: []int64{1000, 3000, 100000},
			TreeHeight:          3,
		})

	testCases := []struct {
		name                   string
		query                  string
		expectedMatchedPrefix  int
		expectedHasRange       bool
		expectedSelectivityMin float64
		expectedSelectivityMax float64
	}{
		{
			name:                   "Single column equality (customer_id = 1)",
			query:                  "SELECT * FROM orders WHERE customer_id = 1",
			expectedMatchedPrefix:  1,
			expectedHasRange:       false,
			expectedSelectivityMin: 0.0005, // ~1/1000 * 0.5
			expectedSelectivityMax: 0.002,  // ~1/1000 * 2
		},
		{
			name:                   "Two column equality (customer_id = 1 AND status = 'pending')",
			query:                  "SELECT * FROM orders WHERE customer_id = 1 AND status = 'pending'",
			expectedMatchedPrefix:  2,
			expectedHasRange:       false,
			expectedSelectivityMin: 0.00025, // ~1/3000 * 0.75
			expectedSelectivityMax: 0.0005,  // ~1/3000 * 1.5
		},
		{
			name:                   "Three column equality (full prefix)",
			query:                  "SELECT * FROM orders WHERE customer_id = 1 AND status = 'pending' AND order_date = '2024-01-01'",
			expectedMatchedPrefix:  3,
			expectedHasRange:       false,
			expectedSelectivityMin: 0.000005, // ~1/100000 * 0.5
			expectedSelectivityMax: 0.00002,  // ~1/100000 * 2
		},
		{
			name:                   "Two column equality + range on third (customer_id = 1 AND status = 'pending' AND order_date > '2024-01-01')",
			query:                  "SELECT * FROM orders WHERE customer_id = 1 AND status = 'pending' AND order_date > '2024-01-01'",
			expectedMatchedPrefix:  2,
			expectedHasRange:       true,
			expectedSelectivityMin: 0.00001, // ~1/3000 * range_sel
			expectedSelectivityMax: 0.001,   // ~1/3000 * range_sel (range could be large)
		},
		{
			name:                   "Non-consecutive columns (customer_id = 1 AND order_date = '2024-01-01') - only first column used",
			query:                  "SELECT * FROM orders WHERE customer_id = 1 AND order_date = '2024-01-01'",
			expectedMatchedPrefix:  1, // Only customer_id can be used (status is missing)
			expectedHasRange:       false,
			expectedSelectivityMin: 0.0005,
			expectedSelectivityMax: 0.002,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Parse the SQL
			stmt := testParseSQLToNode(t, tc.query)
			selectStmt, ok := stmt.(*parser.SelectStmt)
			if !ok {
				t.Fatalf("Expected SELECT statement")
			}

			// Convert WHERE clause to our parser format
			whereExpr := selectStmt.Where
			if whereExpr == nil {
				t.Fatalf("Failed to convert WHERE clause")
			}

			// Test composite index matching
			match := matchCompositeIndex(whereExpr, compositeIndex, tableInfo)
			if match == nil {
				t.Fatalf("Expected match result, got nil")
			}

			t.Logf("Query: %s", tc.query)
			t.Logf("Matched prefix: %d columns %v", match.MatchedPrefixLen, match.GetmatchedEqualityColumns())
			t.Logf("Has range on next column: %v (column: %s)", match.HashRange(), match.RangeColumn)

			assert.Equal(t, tc.expectedMatchedPrefix, match.MatchedPrefixLen,
				"Matched prefix length should match expected")
			assert.Equal(t, tc.expectedHasRange, match.HashRange(),
				"HasRangeOnNextCol should match expected")

			// Test selectivity calculation
			selectivity := calculateCompositeIndexSelectivity(match, whereExpr, tableInfo)
			t.Logf("Calculated selectivity: %.8f (expected range: %.8f - %.8f)",
				selectivity, tc.expectedSelectivityMin, tc.expectedSelectivityMax)

			assert.GreaterOrEqual(t, selectivity, tc.expectedSelectivityMin,
				"Selectivity should be >= minimum expected")
			assert.LessOrEqual(t, selectivity, tc.expectedSelectivityMax,
				"Selectivity should be <= maximum expected")
		})
	}
}

// TestCompositeIndexVsSingleColumnIndex tests that composite indexes are preferred
// over single column indexes when they provide better selectivity.
func TestCompositeIndexVsSingleColumnIndex(t *testing.T) {
	// Create table info
	tableInfo := &db.TableInfo{
		Meta: &db.TableMeta{
			Name:       "orders",
			Rows:       100000,
			DataLength: 100 * 1024 * 1024,
		},
		Stats: &db.TableStats{
			Table:       "orders",
			TotalRows:   100000,
			TotalPages:  1000,
			RowsPerPage: 100,
		},
	}
	tableInfo.Stats.InitColumnsMap()

	// Single column index on customer_id
	singleIndex := db.NewVirtualIndex("orders", "idx_customer",
		[]string{"customer_id"}, &db.IndexStats{
			Name:                "idx_customer",
			Cardinality:         1000,
			PrefixCardinalities: []int64{1000},
			TreeHeight:          2,
		})

	// Composite index (customer_id, status)
	compositeIndex := db.NewVirtualIndex("orders", "idx_customer_status",
		[]string{"customer_id", "status"}, &db.IndexStats{
			Name:                "idx_customer_status",
			Cardinality:         3000,
			PrefixCardinalities: []int64{1000, 3000},
			TreeHeight:          2,
		})

	// Query with two conditions
	query := "SELECT * FROM orders WHERE customer_id = 1 AND status = 'pending'"
	stmt := testParseSQLToNode(t, query)
	selectStmt := stmt.(*parser.SelectStmt)
	whereExpr := selectStmt.Where

	singleMatch := matchCompositeIndex(whereExpr, singleIndex, tableInfo)
	compositeMatch := matchCompositeIndex(whereExpr, compositeIndex, tableInfo)
	assert.NotNil(t, singleMatch)
	assert.NotNil(t, compositeMatch)
	singleSelectivity := calculateCompositeIndexSelectivity(singleMatch, whereExpr, tableInfo)
	compositeSelectivity := calculateCompositeIndexSelectivity(compositeMatch, whereExpr, tableInfo)
	assert.Less(t, compositeSelectivity, singleSelectivity,
		"composite prefix should be more selective for the two-column predicate")

	// For single column query, both should work but single-column index is simpler
	querySingle := "SELECT * FROM orders WHERE customer_id = 1"
	stmtSingle := testParseSQLToNode(t, querySingle)
	selectStmtSingle := stmtSingle.(*parser.SelectStmt)
	whereExprSingle := selectStmtSingle.Where

	singleOnlyMatch := matchCompositeIndex(whereExprSingle, singleIndex, tableInfo)
	compositeOnlyMatch := matchCompositeIndex(whereExprSingle, compositeIndex, tableInfo)
	assert.NotNil(t, singleOnlyMatch)
	assert.NotNil(t, compositeOnlyMatch)
	assert.InDelta(t,
		calculateCompositeIndexSelectivity(singleOnlyMatch, whereExprSingle, tableInfo),
		calculateCompositeIndexSelectivity(compositeOnlyMatch, whereExprSingle, tableInfo),
		1e-12,
		"both indexes use the same leading-column cardinality for a single predicate")
}

func TestBetweenSelectivityIsEvaluatedOnce(t *testing.T) {
	stmt := testParseSQLToNode(t, "SELECT * FROM users WHERE age BETWEEN 20 AND 30")
	selectStmt := stmt.(*parser.SelectStmt)
	dnf := explain.ConvertToDNF(selectStmt.Where)
	if assert.Len(t, dnf.Conjuncts, 1) == false {
		return
	}
	conjunct := dnf.Conjuncts[0]
	assert.Len(t, conjunct.GetRangeCondsByCol("users", "age"), 2,
		"BETWEEN should expose both index range bounds")

	tableInfo := createTestTableInfo("users", 100000)
	tableInfo.Stats.Columns = []*db.ColumnStats{{
		Name:          "age",
		DataType:      "int",
		DistinctCount: 100,
		MinValue:      int64(1),
		MaxValue:      int64(100),
	}}
	tableInfo.Stats.InitColumnsMap()

	rangeSelectivity := estimateRangeSelectivityForConjunct(conjunct, "age", tableInfo)
	noIndexSelectivity := calculateConjunctSelectivityNoIndex(conjunct, tableInfo)
	assert.InDelta(t, 0.121, rangeSelectivity, 0.002)
	assert.InDelta(t, rangeSelectivity, noIndexSelectivity, 0.0001)
}
