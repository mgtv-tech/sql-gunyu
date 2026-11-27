//go:build mysql_integration

package cost

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
	_ "github.com/pingcap/tidb/pkg/parser/test_driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/mgtv-tech/sql-gunyu/internal/mysqltestenv"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
)

var (
	testDSN    = costIntegrationDSN()
	testSchema = costIntegrationSchema(testDSN)
)

func costIntegrationDSN() string {
	dsn, _ := mysqltestenv.IntegrationDSN()
	return dsn
}

func costIntegrationSchema(dsn string) string {
	config, err := gomysql.ParseDSN(dsn)
	if err != nil || config.DBName == "" {
		return ""
	}
	return config.DBName
}

// connectTestDB 连接测试数据库
func connectTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	if strings.TrimSpace(testDSN) == "" {
		t.Skipf("set %s to run cost integration tests", mysqltestenv.IntegrationDSNEnv)
	}
	_, err := mysqltestenv.ValidateMutationTarget(testDSN, mysqltestenv.AllowRemoteDDL())
	require.NoError(t, err, "unsafe MySQL cost test target")
	gormDB, err := gorm.Open(mysql.Open(testDSN), &gorm.Config{
		Logger: logger.Discard,
	})
	require.NoError(t, err, "连接数据库失败")
	return gormDB
}

// createSimpleTableInfo 创建简单的 TableInfo（不依赖 DBContext）
func createSimpleTableInfo(tableName string, rows int64) *db.TableInfo {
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

// collectRealTableInfo 从数据库收集真实的表统计信息（包括直方图）
// 这会使用 Random Dive 算法进行采样，生成与 MySQL 类似的统计信息
func collectRealTableInfo(t *testing.T, gormDB *gorm.DB, schema, tableName string) *db.TableInfo {
	ctx := context.Background()

	// 获取 MySQL 版本
	version := db.GetMySQLVersion(ctx, gormDB)

	// 使用 CollectTableInfoWithHistogramConfig 一次性收集所有统计信息
	tableInfo, err := db.CollectTableInfoWithHistogramConfig(
		ctx, gormDB, schema, tableName,
		*version,
		db.SamplingMethodRandom,
		db.DefaultHistogramConfig(),
	)
	if err != nil {
		t.Logf("收集统计信息失败: %v, 尝试收集简单列统计", err)
		return collectSimpleColumnStats(t, gormDB, schema, tableName)
	}

	return tableInfo
}

// collectSimpleColumnStats 收集简单的列统计信息（min, max, distinct）
// 这是一个备选方案，当完整统计收集失败时使用
func collectSimpleColumnStats(t *testing.T, gormDB *gorm.DB, schema, tableName string) *db.TableInfo {
	tableInfo := createSimpleTableInfo(tableName, 10000)

	// 收集 age 列的统计信息
	var ageStats struct {
		MinVal   int64 `gorm:"column:min_val"`
		MaxVal   int64 `gorm:"column:max_val"`
		Distinct int64 `gorm:"column:distinct_count"`
	}
	err := gormDB.Raw("SELECT MIN(age) as min_val, MAX(age) as max_val, COUNT(DISTINCT age) as distinct_count FROM " + tableName).Scan(&ageStats).Error
	if err == nil {
		t.Logf("age 列统计: min=%d, max=%d, distinct=%d", ageStats.MinVal, ageStats.MaxVal, ageStats.Distinct)
		// 添加列统计
		tableInfo.Stats.Columns = append(tableInfo.Stats.Columns, &db.ColumnStats{
			Name:          "age",
			DistinctCount: ageStats.Distinct,
			MinValue:      ageStats.MinVal,
			MaxValue:      ageStats.MaxVal,
		})
	}

	// 收集 city 列的统计信息
	var cityStats struct {
		Distinct int64 `gorm:"column:distinct_count"`
	}
	err = gormDB.Raw("SELECT COUNT(DISTINCT city) as distinct_count FROM " + tableName).Scan(&cityStats).Error
	if err == nil {
		t.Logf("city 列统计: distinct=%d", cityStats.Distinct)
		tableInfo.Stats.Columns = append(tableInfo.Stats.Columns, &db.ColumnStats{
			Name:          "city",
			DistinctCount: cityStats.Distinct,
		})
	}

	// 收集 status 列的统计信息
	var statusStats struct {
		MinVal   int64 `gorm:"column:min_val"`
		MaxVal   int64 `gorm:"column:max_val"`
		Distinct int64 `gorm:"column:distinct_count"`
	}
	err = gormDB.Raw("SELECT MIN(status) as min_val, MAX(status) as max_val, COUNT(DISTINCT status) as distinct_count FROM " + tableName).Scan(&statusStats).Error
	if err == nil {
		t.Logf("status 列统计: min=%d, max=%d, distinct=%d", statusStats.MinVal, statusStats.MaxVal, statusStats.Distinct)
		tableInfo.Stats.Columns = append(tableInfo.Stats.Columns, &db.ColumnStats{
			Name:          "status",
			DistinctCount: statusStats.Distinct,
			MinValue:      statusStats.MinVal,
			MaxValue:      statusStats.MaxVal,
		})
	}

	// 初始化 columnsMap (selectivity.go 需要)
	tableInfo.Stats = initColumnsMap(tableInfo.Stats)

	return tableInfo
}

// initColumnsMap 初始化 columnsMap 以便 selectivity.go 能正确查找列统计
func initColumnsMap(stats *db.TableStats) *db.TableStats {
	if stats == nil {
		return stats
	}
	// 使用新添加的 InitColumnsMap 方法来初始化内部 map
	stats.InitColumnsMap()
	return stats
}

// setupTestTable 创建测试表并插入数据
func setupTestTable(t *testing.T, gormDB *gorm.DB) {
	t.Helper()
	// 删除旧表
	require.NoError(t, gormDB.Exec("DROP TABLE IF EXISTS cost_test_users").Error, "清理旧测试表失败")

	// 创建测试表
	createSQL := `
		CREATE TABLE cost_test_users (
			id INT PRIMARY KEY AUTO_INCREMENT,
			age INT NOT NULL,
			city VARCHAR(50) NOT NULL,
			status TINYINT NOT NULL DEFAULT 1,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			INDEX idx_status (status)
		) ENGINE=InnoDB
	`
	err := gormDB.Exec(createSQL).Error
	require.NoError(t, err, "创建测试表失败")

	// 插入测试数据 (10000 行)
	// 使用独立分布：city 和 age 独立，以便测试复合索引
	// 每个 (city, age) 组合约有 10000 / (10 * 100) = 10 行
	cities := []string{"Beijing", "Shanghai", "Guangzhou", "Shenzhen", "Hangzhou",
		"Nanjing", "Chengdu", "Wuhan", "Xian", "Chongqing"}

	batchSize := 10000
	for batch := 0; batch < 10; batch++ {
		values := ""
		for i := 0; i < batchSize; i++ {
			id := batch*batchSize + i + 1
			// 使用独立的分布：age 基于 id/10，city 基于 id%10
			// 这样每个 (city, age) 组合大约有 10 行
			age := ((id-1)/10)%100 + 1 // age 1-100，每 10 行递增 1
			city := cities[(id-1)%10]  // city 循环分配
			status := id % 3
			if i > 0 {
				values += ","
			}
			values += fmt.Sprintf("(%d, %d, '%s', %d, NOW())", id, age, city, status)
		}
		insertSQL := fmt.Sprintf("INSERT INTO cost_test_users (id, age, city, status, created_at) VALUES %s", values)
		err := gormDB.Exec(insertSQL).Error
		require.NoError(t, err, "插入数据失败")
	}

	// 更新统计信息
	require.NoError(t, gormDB.Exec("ANALYZE TABLE cost_test_users").Error, "分析测试表失败")
}

// cleanupTestTable 清理测试表
func cleanupTestTable(t *testing.T, gormDB *gorm.DB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := gormDB.WithContext(ctx).Exec("DROP TABLE IF EXISTS cost_test_users").Error; err != nil {
		t.Errorf("清理测试表失败: %v", err)
	}
}

// getExplainCost 获取 EXPLAIN 的成本
func getExplainCost(t *testing.T, gormDB *gorm.DB, query string) (queryCost float64, rows int64, accessType string) {
	explainSQL := fmt.Sprintf("EXPLAIN FORMAT=JSON %s", query)
	var explainJSON string
	err := gormDB.Raw(explainSQL).Scan(&explainJSON).Error
	require.NoError(t, err, "执行 EXPLAIN 失败")

	// 解析 JSON - 支持普通查询和 GROUP BY 查询
	type TableInfo struct {
		AccessType          string `json:"access_type"`
		RowsExaminedPerScan int64  `json:"rows_examined_per_scan"`
	}
	var result struct {
		QueryBlock struct {
			CostInfo struct {
				QueryCost string `json:"query_cost"`
			} `json:"cost_info"`
			Table             *TableInfo `json:"table"`
			GroupingOperation *struct {
				Table *TableInfo `json:"table"`
			} `json:"grouping_operation"`
			OrderingOperation *struct {
				Table             *TableInfo `json:"table"`
				GroupingOperation *struct {
					Table *TableInfo `json:"table"`
				} `json:"grouping_operation"`
			} `json:"ordering_operation"`
		} `json:"query_block"`
	}
	err = json.Unmarshal([]byte(explainJSON), &result)
	require.NoError(t, err, "解析 EXPLAIN JSON 失败")

	fmt.Sscanf(result.QueryBlock.CostInfo.QueryCost, "%f", &queryCost)

	// 尝试从不同的嵌套位置获取 table 信息
	var tableInfo *TableInfo
	if result.QueryBlock.Table != nil {
		tableInfo = result.QueryBlock.Table
	} else if result.QueryBlock.GroupingOperation != nil && result.QueryBlock.GroupingOperation.Table != nil {
		tableInfo = result.QueryBlock.GroupingOperation.Table
	} else if result.QueryBlock.OrderingOperation != nil {
		if result.QueryBlock.OrderingOperation.Table != nil {
			tableInfo = result.QueryBlock.OrderingOperation.Table
		} else if result.QueryBlock.OrderingOperation.GroupingOperation != nil && result.QueryBlock.OrderingOperation.GroupingOperation.Table != nil {
			tableInfo = result.QueryBlock.OrderingOperation.GroupingOperation.Table
		}
	}

	if tableInfo != nil {
		rows = tableInfo.RowsExaminedPerScan
		accessType = tableInfo.AccessType
	}

	return queryCost, rows, accessType
}

// getExplainJSON 获取完整的 EXPLAIN JSON 并解析为 ExplainResult
func getExplainJSON(t *testing.T, gormDB *gorm.DB, query string) explain.ExplainResult {
	explainSQL := fmt.Sprintf("EXPLAIN FORMAT=JSON %s", query)
	var explainJSON string
	err := gormDB.Raw(explainSQL).Scan(&explainJSON).Error
	require.NoError(t, err, "执行 EXPLAIN 失败")

	result := explain.ExplainJsonResult{}
	err = json.Unmarshal([]byte(explainJSON), &result)
	require.NoError(t, err, "解析 EXPLAIN JSON 失败")

	return explain.ExplainResult{QueryBlock: explain.ConvertToQueryBlock(result.QueryBlock)}
}

// TestEstimateCost_WithRealStats 使用真实统计信息（包括直方图）测试成本估算
// 这个测试通过 Random Dive 采样收集统计信息，应该能更准确地估算范围查询
func TestEstimateCost_WithRealStats(t *testing.T) {
	gormDB := connectTestDB(t)
	sqlDB, err := gormDB.DB()
	require.NoError(t, err, "获取底层数据库连接失败")
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Errorf("关闭数据库连接失败: %v", err)
		}
	})

	t.Cleanup(func() { cleanupTestTable(t, gormDB) })
	setupTestTable(t, gormDB)

	// 收集真实统计信息（包括直方图）
	t.Log("正在收集真实统计信息（Random Dive 采样 + 直方图）...")
	tableInfo := collectRealTableInfo(t, gormDB, testSchema, "cost_test_users")

	// 打印统计信息摘要
	t.Logf("表统计: rows=%d, pages=%d", tableInfo.GetTableRows(), tableInfo.GetTotalPages())

	if tableInfo.Stats != nil {
		t.Logf("采样信息: sampled_pages=%d, method=%s",
			tableInfo.Stats.SampledPages, tableInfo.Stats.SamplingMethod)

		// 打印列统计
		for _, col := range tableInfo.Stats.Columns {
			t.Logf("列 %s: distinct=%d, min=%v, max=%v",
				col.Name, col.DistinctCount, col.MinValue, col.MaxValue)
		}

		// 打印直方图信息
		if tableInfo.Stats.Histograms != nil {
			for colName, hist := range tableInfo.Stats.Histograms {
				t.Logf("直方图 %s: type=%s, buckets=%d",
					colName, hist.HistogramType, len(hist.Buckets))
			}
		}
	}

	// 测试用例
	testCases := []struct {
		name         string
		query        string
		indexColumns []string
		indexName    string
		//cardinality  int64
	}{
		// ========== 单列索引基础用例 ==========
		{
			name:         "等值查询-age(使用真实统计)",
			query:        "SELECT * FROM cost_test_users WHERE age = 25",
			indexColumns: []string{"age"},
			indexName:    "idx_age_real",
		},
		{
			name:         "范围查询-大于(使用真实统计)",
			query:        "SELECT * FROM cost_test_users WHERE age > 80",
			indexColumns: []string{"age"},
			indexName:    "idx_age_real",
		},
		{
			name:         "范围查询-BETWEEN(使用真实统计)",
			query:        "SELECT * FROM cost_test_users WHERE age BETWEEN 20 AND 30",
			indexColumns: []string{"age"},
			indexName:    "idx_age_real",
		},

		// ========== 复合索引用例 ==========
		{
			name:         "复合索引-city+age等值查询",
			query:        "SELECT * FROM cost_test_users WHERE city = 'Beijing' AND age = 25",
			indexColumns: []string{"city", "age"},
			indexName:    "idx_city_age",
		},
		{
			name:         "复合索引-city等值+age范围",
			query:        "SELECT * FROM cost_test_users WHERE city = 'Shanghai' AND age > 50",
			indexColumns: []string{"city", "age"},
			indexName:    "idx_city_age",
		},
		{
			name:         "复合索引-city等值+age BETWEEN",
			query:        "SELECT * FROM cost_test_users WHERE city = 'Guangzhou' AND age BETWEEN 30 AND 60",
			indexColumns: []string{"city", "age"},
			indexName:    "idx_city_age",
		},
		{
			name:         "复合索引-status+age等值查询",
			query:        "SELECT * FROM cost_test_users WHERE status = 1 AND age = 50",
			indexColumns: []string{"status", "age"},
			indexName:    "idx_status_age",
		},
		{
			name:         "复合索引-status等值+age范围",
			query:        "SELECT * FROM cost_test_users WHERE status = 0 AND age < 30",
			indexColumns: []string{"status", "age"},
			indexName:    "idx_status_age",
		},
		{
			name:         "复合索引-三列(city+status+age)",
			query:        "SELECT * FROM cost_test_users WHERE city = 'Beijing' AND status = 1 AND age > 70",
			indexColumns: []string{"city", "status", "age"},
			indexName:    "idx_city_status_age",
		},

		// ========== 复杂 WHERE 条件 ==========
		{
			name:         "IN条件-city多值",
			query:        "SELECT * FROM cost_test_users WHERE city IN ('Beijing', 'Shanghai', 'Guangzhou')",
			indexColumns: []string{"city"},
			indexName:    "idx_city",
		},
		{
			name:         "IN条件-status多值+age范围",
			query:        "SELECT * FROM cost_test_users WHERE status IN (0, 1) AND age > 60",
			indexColumns: []string{"status", "age"},
			indexName:    "idx_status_age",
		},
		{
			name:         "多范围条件-age双边界",
			query:        "SELECT * FROM cost_test_users WHERE age >= 20 AND age <= 40",
			indexColumns: []string{"age"},
			indexName:    "idx_age_real",
		},
		{
			name:         "NOT等值条件",
			query:        "SELECT * FROM cost_test_users WHERE status != 2 AND age > 50",
			indexColumns: []string{"status", "age"},
			indexName:    "idx_status_age",
		},
		{
			name:         "复合条件-等值+IN+范围",
			query:        "SELECT * FROM cost_test_users WHERE city = 'Shenzhen' AND status IN (0, 1) AND age BETWEEN 25 AND 75",
			indexColumns: []string{"city", "status", "age"},
			indexName:    "idx_city_status_age",
		},

		// ========== OR 条件（可能触发 Index Merge）==========
		{
			name:         "OR条件-同列",
			query:        "SELECT * FROM cost_test_users WHERE age < 10 OR age > 90",
			indexColumns: []string{"age"},
			indexName:    "idx_age_real",
		},
		{
			name:         "OR条件-不同列",
			query:        "SELECT * FROM cost_test_users WHERE city = 'Beijing' OR status = 0",
			indexColumns: []string{"city"},
			indexName:    "idx_city",
		},

		// //========== 边界条件和特殊场景 ==========
		{
			name:         "高选择性-单行匹配",
			query:        "SELECT * FROM cost_test_users WHERE city = 'Beijing' AND age = 1 AND status = 0",
			indexColumns: []string{"city", "age", "status"},
			indexName:    "idx_city_age_status",
		},
		{
			name:         "低选择性-大范围扫描",
			query:        "SELECT * FROM cost_test_users WHERE age > 1",
			indexColumns: []string{"age"},
			indexName:    "idx_age_real",
		},
		{
			name:         "复合索引部分匹配-仅首列",
			query:        "SELECT * FROM cost_test_users WHERE city = 'Hangzhou'",
			indexColumns: []string{"city", "age"},
			indexName:    "idx_city_age",
		},
		{
			name:         "复合索引部分匹配-跳过中间列",
			query:        "SELECT * FROM cost_test_users WHERE city = 'Nanjing' AND age > 50",
			indexColumns: []string{"city", "status", "age"},
			indexName:    "idx_city_status_age",
		},

		// // ========== 复杂组合条件 ==========
		{
			name:         "多AND条件链",
			query:        "SELECT * FROM cost_test_users WHERE city = 'Chengdu' AND status = 1 AND age >= 30 AND age <= 70",
			indexColumns: []string{"city", "status", "age"},
			indexName:    "idx_city_status_age",
		},
		{
			name:         "嵌套条件-(A AND B) OR C 形式",
			query:        "SELECT * FROM cost_test_users WHERE (city = 'Wuhan' AND age > 80) OR status = 2",
			indexColumns: []string{"city", "age"},
			indexName:    "idx_city_age",
		},
		{
			name:         "多IN条件组合",
			query:        "SELECT * FROM cost_test_users WHERE city IN ('Beijing', 'Shanghai') AND status IN (0, 1)",
			indexColumns: []string{"city", "status"},
			indexName:    "idx_city_status",
		},

		// // ========== GROUP BY 语句 ==========
		{
			name:         "GROUP BY单列-city",
			query:        "SELECT city, COUNT(*) FROM cost_test_users GROUP BY city",
			indexColumns: []string{"city"},
			indexName:    "idx_city_gb",
		},
		{
			name:         "GROUP BY单列-age",
			query:        "SELECT age, COUNT(*) FROM cost_test_users GROUP BY age",
			indexColumns: []string{"age"},
			indexName:    "idx_age_gb",
		},
		{
			name:         "GROUP BY单列带WHERE",
			query:        "SELECT city, COUNT(*) FROM cost_test_users WHERE status = 1 GROUP BY city",
			indexColumns: []string{"status", "city"},
			indexName:    "idx_status_city_gb",
		},
		{
			name:         "GROUP BY多列",
			query:        "SELECT city, status, COUNT(*) FROM cost_test_users GROUP BY city, status",
			indexColumns: []string{"city", "status"},
			indexName:    "idx_city_status_gb",
		},
		{
			name:         "GROUP BY带聚合函数",
			query:        "SELECT city, AVG(age), MAX(age), MIN(age) FROM cost_test_users GROUP BY city",
			indexColumns: []string{"city", "age"},
			indexName:    "idx_city_age_gb",
		},
		{
			name:         "GROUP BY带HAVING",
			query:        "SELECT city, COUNT(*) as cnt FROM cost_test_users GROUP BY city HAVING cnt > 100",
			indexColumns: []string{"city"},
			indexName:    "idx_city_having",
		},

		// // MySQL比较index range和ALL，在scan阶段，index range比较好（没有计算Group by，所以选择了index range），
		// // 但实际上输出的explain输出的ALL cost更低。
		//. ///强制全表扫描：explain format=json SELECT city, COUNT(*) as cnt FROM cost_test_users ignore index(idx_age_city_having)  WHERE age > 50 GROUP BY city HAVING cnt > 10
		{
			name:         "GROUP BY带WHERE和HAVING",
			query:        "SELECT city, COUNT(*) as cnt FROM cost_test_users WHERE age > 50 GROUP BY city HAVING cnt > 10",
			indexColumns: []string{"age", "city"},
			indexName:    "idx_age_city_having",
		},

		// // ========== ORDER BY 语句 ==========
		{
			name:         "ORDER BY单列-age升序",
			query:        "SELECT * FROM cost_test_users ORDER BY age",
			indexColumns: []string{"age"},
			indexName:    "idx_age_ob",
		},
		{
			name:         "ORDER BY单列-age降序",
			query:        "SELECT * FROM cost_test_users ORDER BY age DESC",
			indexColumns: []string{"age"},
			indexName:    "idx_age_ob_desc",
		},
		{ // 估算的比MySQL更准确，其实理论上应该和MySQL保持一致的
			name:         "ORDER BY带WHERE",
			query:        "SELECT * FROM cost_test_users WHERE city = 'Beijing' ORDER BY age",
			indexColumns: []string{"city", "age"},
			indexName:    "idx_city_age_ob",
		},
		{ // 估算的比MySQL更准确，其实理论上应该和MySQL保持一致的
			name:         "ORDER BY带WHERE和LIMIT",
			query:        "SELECT * FROM cost_test_users WHERE status = 1 ORDER BY age LIMIT 100",
			indexColumns: []string{"status", "age"},
			indexName:    "idx_status_age_ob",
		},
		{
			name:         "ORDER BY多列",
			query:        "SELECT * FROM cost_test_users ORDER BY city, age",
			indexColumns: []string{"city", "age"},
			indexName:    "idx_city_age_ob2",
		},
		{
			name:         "ORDER BY多列混合排序",
			query:        "SELECT * FROM cost_test_users ORDER BY city ASC, age DESC",
			indexColumns: []string{"city", "age"},
			indexName:    "idx_city_age_mixed",
		},
		{
			name:         "ORDER BY带范围查询",
			query:        "SELECT * FROM cost_test_users WHERE age > 50 ORDER BY city",
			indexColumns: []string{"age", "city"},
			indexName:    "idx_age_city_ob",
		},

		// //========== GROUP BY + ORDER BY 组合 ==========
		{
			name:         "GROUP BY和ORDER BY同列",
			query:        "SELECT city, COUNT(*) as cnt FROM cost_test_users GROUP BY city ORDER BY city",
			indexColumns: []string{"city"},
			indexName:    "idx_city_gb_ob",
		},
		{
			name:         "GROUP BY和ORDER BY不同列-按聚合结果排序",
			query:        "SELECT city, COUNT(*) as cnt FROM cost_test_users GROUP BY city ORDER BY cnt DESC",
			indexColumns: []string{"city"},
			indexName:    "idx_city_gb_ob_cnt",
		},
		{
			name:         "GROUP BY带WHERE和ORDER BY",
			query:        "SELECT city, COUNT(*) as cnt FROM cost_test_users WHERE status = 1 GROUP BY city ORDER BY cnt DESC",
			indexColumns: []string{"status", "city"},
			indexName:    "idx_status_city_gb_ob",
		},
		{
			name:         "GROUP BY多列带ORDER BY",
			query:        "SELECT city, status, COUNT(*) as cnt FROM cost_test_users GROUP BY city, status ORDER BY city, status",
			indexColumns: []string{"city", "status"},
			indexName:    "idx_city_status_gb_ob",
		},
		{
			name:         "复杂聚合-GROUP BY带多聚合函数和ORDER BY",
			query:        "SELECT city, COUNT(*) as cnt, AVG(age) as avg_age FROM cost_test_users GROUP BY city ORDER BY avg_age DESC",
			indexColumns: []string{"city", "age"},
			indexName:    "idx_city_age_complex",
		},
		{
			name:         "GROUP BY带WHERE范围和ORDER BY",
			query:        "SELECT city, COUNT(*) as cnt FROM cost_test_users WHERE age BETWEEN 20 AND 60 GROUP BY city ORDER BY cnt DESC",
			indexColumns: []string{"age", "city"},
			indexName:    "idx_age_city_gb_ob",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tableInfo := collectRealTableInfo(t, gormDB, testSchema, "cost_test_users")

			// Step1: 无索引基准
			baselineCost, baselineRows, baselineAccess := getExplainCost(t, gormDB, tc.query)
			t.Logf("Step1 - 无索引基准: cost=%.2f, rows=%d, access=%s", baselineCost, baselineRows, baselineAccess)

			// Step2: 虚拟索引预测（使用真实统计信息）
			stmts := testParseSQLToNode(t, tc.query)
			explainJSON := getExplainJSON(t, gormDB, tc.query)
			table, err := explain.AnalyzeExplainToVirtualTable(stmts, explainJSON, tableInfo)
			require.NoError(t, err, "AnalyzeExplainToVirtualTable failed")

			virtualIndex, _ := db.CreateVirtualIndex("cost_test_users", tc.indexColumns, tableInfo.Stats, false)

			tableInfoMap := TableInfoMap{
				TableInfos: keyedTableInfos(map[string]*db.TableInfo{
					"cost_test_users": tableInfo, // 使用真实统计信息
				}),
			}

			dbCtx := db.NewDBContext(context.Background(), gormDB)
			logical, err := BuildLogicalQuery(stmts, table)
			require.NoError(t, err, "BuildLogicalQuery failed")
			design := NewPhysicalDesign(tableInfoMap.TableInfos)
			var tableDesign *TablePhysicalDesign
			for key, td := range design.Tables {
				if key.Table == "cost_test_users" {
					tableDesign = td
					break
				}
			}
			require.NotNil(t, tableDesign, "physical design missing target table")
			tableDesign.AddedIndexes = append(tableDesign.AddedIndexes, virtualIndex)
			predicted, err := NewInternalWhatIfBackend(dbCtx, tableInfoMap.TableInfos).Optimize(
				context.Background(), logical, design, DefaultGlobalOptimizeOptions())
			require.NoError(t, err, "whole-query optimization failed")
			require.NotNil(t, predicted)
			require.True(t, predicted.Valid, "whole-query optimization returned invalid plan: %v", predicted.Unsupported)
			t.Logf("Step2 - 虚拟索引预测: cost=%.2f, rows=%d, access=%s",
				predicted.TotalCost, predicted.RowsExamined, planAccessMethod(predicted.Root))
			t.Logf("Step2 - 计划: digest=%s indexes=%v root=%s",
				predicted.PlanDigest, predicted.UsedIndexes, predicted.Root)

			// Step3: 创建真实索引（支持复合索引）
			createIndexSQL := fmt.Sprintf("CREATE INDEX %s ON cost_test_users (%s)",
				tc.indexName, strings.Join(tc.indexColumns, ", "))
			err = gormDB.Exec(createIndexSQL).Error
			require.NoError(t, err, "创建索引失败")
			err = gormDB.Exec("ANALYZE TABLE cost_test_users").Error
			require.NoError(t, err, "分析表失败")
			t.Cleanup(func() {
				if err := gormDB.Exec(fmt.Sprintf("DROP INDEX %s ON cost_test_users", tc.indexName)).Error; err != nil {
					t.Errorf("清理测试索引 %s 失败: %v", tc.indexName, err)
				}
			})

			actualCost, actualRows, actualAccess := getExplainCost(t, gormDB, tc.query)
			t.Logf("Step3 - MySQL真实估算: cost=%.2f, rows=%d, access=%s", actualCost, actualRows, actualAccess)

			// Step4: 对比
			costRatio := predicted.TotalCost / actualCost
			rowsRatio := float64(predicted.RowsExamined) / float64(actualRows)

			t.Logf("Step4 - 对比结果: cost_ratio=%.2f, rows_ratio=%.2f", costRatio, rowsRatio)
			t.Logf("       预测准确度: cost %.0f%%, rows %.0f%%",
				(1-math.Abs(1-costRatio))*100, (1-math.Abs(1-rowsRatio))*100)

			// 验证
			assert.True(t, costRatio > 0.1 && costRatio < 10.0,
				"成本误差过大: predicted=%.2f, actual=%.2f", predicted.TotalCost, actualCost)
		})
	}
}
