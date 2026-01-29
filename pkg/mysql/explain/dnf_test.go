package explain

// import (
// 	"testing"

// 	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
// 	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
// 	"github.com/stretchr/testify/assert"
// 	"github.com/stretchr/testify/require"
// )

// // TestConvertToDNF_SimpleConditions 测试简单条件的 DNF 转换
// func TestConvertToDNF_SimpleConditions(t *testing.T) {
// 	testCases := []struct {
// 		name              string
// 		query             string
// 		expectedConjuncts int
// 		isSimpleAnd       bool
// 		// 每个 conjunct 应包含的等值条件列名
// 		expectedEqColumns [][]string
// 	}{
// 		{
// 			name:              "单条件",
// 			query:             "SELECT * FROM t WHERE a = 1",
// 			expectedConjuncts: 1,
// 			isSimpleAnd:       true,
// 			expectedEqColumns: [][]string{{"a"}},
// 		},
// 		{
// 			name:              "两个 AND 条件",
// 			query:             "SELECT * FROM t WHERE a = 1 AND b = 2",
// 			expectedConjuncts: 1,
// 			isSimpleAnd:       true,
// 			expectedEqColumns: [][]string{{"a", "b"}},
// 		},
// 		{
// 			name:              "三个 AND 条件",
// 			query:             "SELECT * FROM t WHERE a = 1 AND b = 2 AND c = 3",
// 			expectedConjuncts: 1,
// 			isSimpleAnd:       true,
// 			expectedEqColumns: [][]string{{"a", "b", "c"}},
// 		},
// 		{
// 			name:              "两个 OR 条件",
// 			query:             "SELECT * FROM t WHERE a = 1 OR b = 2",
// 			expectedConjuncts: 2,
// 			isSimpleAnd:       false,
// 			expectedEqColumns: [][]string{{"a"}, {"b"}},
// 		},
// 		{
// 			name:              "三个 OR 条件",
// 			query:             "SELECT * FROM t WHERE a = 1 OR b = 2 OR c = 3",
// 			expectedConjuncts: 3,
// 			isSimpleAnd:       false,
// 			expectedEqColumns: [][]string{{"a"}, {"b"}, {"c"}},
// 		},
// 	}

// 	for _, tc := range testCases {
// 		t.Run(tc.name, func(t *testing.T) {
// 			whereExpr := parseWhereExpr(t, tc.query)
// 			require.NotNil(t, whereExpr)

// 			dnf := ConvertToDNF(whereExpr)
// 			require.NotNil(t, dnf)

// 			assert.Equal(t, tc.expectedConjuncts, len(dnf.Conjuncts),
// 				"Expected %d conjuncts, got %d", tc.expectedConjuncts, len(dnf.Conjuncts))
// 			assert.Equal(t, tc.isSimpleAnd, dnf.IsSimpleAnd,
// 				"Expected isSimpleAnd=%v, got %v", tc.isSimpleAnd, dnf.IsSimpleAnd)
// 			assert.False(t, dnf.Overflow, "Should not overflow")

// 			// 验证每个 conjunct 的等值条件列名
// 			for i, conj := range dnf.Conjuncts {
// 				if i < len(tc.expectedEqColumns) {
// 					expectedCols := tc.expectedEqColumns[i]
// 					actualCols := conj.getEqualityColumns()

// 					t.Logf("Conjunct %d: expected columns %v, got %v", i, expectedCols, actualCols)

// 					// 检查列数量
// 					assert.Equal(t, len(expectedCols), len(conj.EqualityMap),
// 						"Conjunct %d: expected %d equality columns", i, len(expectedCols))

// 					// 检查每个期望的列是否存在
// 					for _, col := range expectedCols {
// 						_, exists := conj.EqualityMap[col]
// 						assert.True(t, exists, "Conjunct %d: expected column %s in EqualityMap", i, col)
// 					}
// 				}
// 			}
// 		})
// 	}
// }

// // TestConvertToDNF_DistributiveLaw 测试分配律转换
// func TestConvertToDNF_DistributiveLaw(t *testing.T) {
// 	testCases := []struct {
// 		name              string
// 		query             string
// 		expectedConjuncts int
// 		description       string
// 		// 每个 conjunct 应包含的等值条件列名集合
// 		expectedEqColumns [][]string
// 	}{
// 		{
// 			name:              "A AND (B OR C) => (A AND B) OR (A AND C)",
// 			query:             "SELECT * FROM t WHERE a = 1 AND (b = 2 OR c = 3)",
// 			expectedConjuncts: 2,
// 			description:       "分配律展开：a=1 AND (b=2 OR c=3) => (a=1 AND b=2) OR (a=1 AND c=3)",
// 			expectedEqColumns: [][]string{{"a", "b"}, {"a", "c"}},
// 		},
// 		{
// 			name:              "(A OR B) AND C => (A AND C) OR (B AND C)",
// 			query:             "SELECT * FROM t WHERE (a = 1 OR b = 2) AND c = 3",
// 			expectedConjuncts: 2,
// 			description:       "分配律展开：(a=1 OR b=2) AND c=3 => (a=1 AND c=3) OR (b=2 AND c=3)",
// 			expectedEqColumns: [][]string{{"a", "c"}, {"b", "c"}},
// 		},
// 		{
// 			name:              "(A OR B) AND (C OR D) => 4 conjuncts",
// 			query:             "SELECT * FROM t WHERE (a = 1 OR b = 2) AND (c = 3 OR d = 4)",
// 			expectedConjuncts: 4,
// 			description:       "笛卡尔积：2 * 2 = 4 conjuncts",
// 			expectedEqColumns: [][]string{{"a", "c"}, {"a", "d"}, {"b", "c"}, {"b", "d"}},
// 		},
// 		{
// 			name:              "(A OR B OR C) AND (D OR E) => 6 conjuncts",
// 			query:             "SELECT * FROM t WHERE (a = 1 OR b = 2 OR c = 3) AND (d = 4 OR e = 5)",
// 			expectedConjuncts: 6,
// 			description:       "笛卡尔积：3 * 2 = 6 conjuncts",
// 			expectedEqColumns: [][]string{
// 				{"a", "d"}, {"a", "e"},
// 				{"b", "d"}, {"b", "e"},
// 				{"c", "d"}, {"c", "e"},
// 			},
// 		},
// 	}

// 	for _, tc := range testCases {
// 		t.Run(tc.name, func(t *testing.T) {
// 			whereExpr := parseWhereExpr(t, tc.query)
// 			require.NotNil(t, whereExpr)

// 			dnf := ConvertToDNF(whereExpr)
// 			require.NotNil(t, dnf)

// 			t.Logf("Description: %s", tc.description)
// 			t.Logf("Conjuncts count: %d", len(dnf.Conjuncts))

// 			assert.Equal(t, tc.expectedConjuncts, len(dnf.Conjuncts),
// 				"Expected %d conjuncts, got %d", tc.expectedConjuncts, len(dnf.Conjuncts))
// 			assert.False(t, dnf.IsSimpleAnd, "Should not be simple AND")

// 			// 验证每个 conjunct 的内容
// 			// 注意：conjunct 的顺序可能不固定，所以我们检查是否存在匹配的组合
// 			for i, conj := range dnf.Conjuncts {
// 				actualCols := conj.getEqualityColumns()
// 				t.Logf("Conjunct %d: columns %v, values: %v", i, actualCols, getEqValues(conj))

// 				// 检查该 conjunct 是否与某个期望的列组合匹配
// 				matched := false
// 				for _, expectedCols := range tc.expectedEqColumns {
// 					if len(expectedCols) == len(conj.EqualityMap) {
// 						allFound := true
// 						for _, col := range expectedCols {
// 							if _, exists := conj.EqualityMap[col]; !exists {
// 								allFound = false
// 								break
// 							}
// 						}
// 						if allFound {
// 							matched = true
// 							break
// 						}
// 					}
// 				}
// 				assert.True(t, matched,
// 					"Conjunct %d with columns %v does not match any expected combination", i, actualCols)
// 			}
// 		})
// 	}
// }

// // getEqValues 获取 conjunct 中所有等值条件的列名和值
// func getEqValues(conj *Conjunct) map[string]interface{} {
// 	result := make(map[string]interface{})
// 	for col, cond := range conj.EqualityMap {
// 		result[col] = cond.Value
// 	}
// 	return result
// }

// // TestConvertToDNF_ConditionClassification 测试条件分类
// func TestConvertToDNF_ConditionClassification(t *testing.T) {
// 	testCases := []struct {
// 		name          string
// 		query         string
// 		expectedEq    int      // 等值条件数
// 		expectedRange int      // 范围条件数
// 		expectedIn    int      // IN 条件数
// 		expectedLike  int      // LIKE 条件数
// 		expectedOther int      // 其他条件数
// 		eqColumns     []string // 期望的等值条件列名
// 		rangeColumns  []string // 期望的范围条件列名
// 		inColumns     []string // 期望的 IN 条件列名
// 		likeColumns   []string // 期望的 LIKE 条件列名
// 	}{
// 		{
// 			name:          "等值条件",
// 			query:         "SELECT * FROM t WHERE a = 1 AND b = 2",
// 			expectedEq:    2,
// 			expectedRange: 0,
// 			eqColumns:     []string{"a", "b"},
// 		},
// 		{
// 			name:          "范围条件",
// 			query:         "SELECT * FROM t WHERE a > 1 AND b < 10",
// 			expectedEq:    0,
// 			expectedRange: 2,
// 			rangeColumns:  []string{"a", "b"},
// 		},
// 		{
// 			name:          "混合条件",
// 			query:         "SELECT * FROM t WHERE a = 1 AND b > 10 AND c < 100",
// 			expectedEq:    1,
// 			expectedRange: 2,
// 			eqColumns:     []string{"a"},
// 			rangeColumns:  []string{"b", "c"},
// 		},
// 		{
// 			name:       "IN 条件",
// 			query:      "SELECT * FROM t WHERE a IN (1, 2, 3)",
// 			expectedIn: 1,
// 			inColumns:  []string{"a"},
// 		},
// 		{
// 			name:         "LIKE 前缀条件",
// 			query:        "SELECT * FROM t WHERE name LIKE 'abc%'",
// 			expectedLike: 1,
// 			likeColumns:  []string{"name"},
// 		},
// 		{
// 			name:          "BETWEEN 条件",
// 			query:         "SELECT * FROM t WHERE a BETWEEN 1 AND 10",
// 			expectedRange: 1,
// 			rangeColumns:  []string{"a"},
// 		},
// 		{
// 			name:          "复合条件：等值 + 范围 + IN",
// 			query:         "SELECT * FROM t WHERE a = 1 AND b > 10 AND c IN (1,2,3)",
// 			expectedEq:    1,
// 			expectedRange: 1,
// 			expectedIn:    1,
// 			eqColumns:     []string{"a"},
// 			rangeColumns:  []string{"b"},
// 			inColumns:     []string{"c"},
// 		},
// 	}

// 	for _, tc := range testCases {
// 		t.Run(tc.name, func(t *testing.T) {
// 			whereExpr := parseWhereExpr(t, tc.query)
// 			require.NotNil(t, whereExpr)

// 			dnf := ConvertToDNF(whereExpr)
// 			require.NotNil(t, dnf)
// 			require.Equal(t, 1, len(dnf.Conjuncts), "Expected 1 conjunct for simple AND")

// 			conj := dnf.Conjuncts[0]

// 			// 验证等值条件
// 			if tc.expectedEq > 0 {
// 				assert.Equal(t, tc.expectedEq, len(conj.EqualityMap),
// 					"Expected %d equality conditions", tc.expectedEq)
// 				for _, col := range tc.eqColumns {
// 					_, exists := conj.EqualityMap[col]
// 					assert.True(t, exists, "Expected equality condition on column %s", col)
// 				}
// 				t.Logf("Equality conditions: %v", getEqValues(conj))
// 			}

// 			// 验证范围条件
// 			if tc.expectedRange > 0 {
// 				assert.Equal(t, tc.expectedRange, len(conj.RangeConditions),
// 					"Expected %d range conditions", tc.expectedRange)
// 				for _, col := range tc.rangeColumns {
// 					_, exists := conj.RangeConditions[col]
// 					assert.True(t, exists, "Expected range condition on column %s", col)
// 				}
// 				t.Logf("Range conditions on columns: %v", getRangeColumns(conj))
// 			}

// 			// 验证 IN 条件
// 			if tc.expectedIn > 0 {
// 				assert.Equal(t, tc.expectedIn, len(conj.InConditions),
// 					"Expected %d IN conditions", tc.expectedIn)
// 				for _, col := range tc.inColumns {
// 					_, exists := conj.InConditions[col]
// 					assert.True(t, exists, "Expected IN condition on column %s", col)
// 				}
// 				t.Logf("IN conditions on columns: %v", getInColumns(conj))
// 			}

// 			// 验证 LIKE 条件
// 			if tc.expectedLike > 0 {
// 				assert.Equal(t, tc.expectedLike, len(conj.LikeConditions),
// 					"Expected %d LIKE conditions", tc.expectedLike)
// 				for _, col := range tc.likeColumns {
// 					_, exists := conj.LikeConditions[col]
// 					assert.True(t, exists, "Expected LIKE condition on column %s", col)
// 				}
// 				t.Logf("LIKE conditions on columns: %v", getLikeColumns(conj))
// 			}
// 		})
// 	}
// }

// // getRangeColumns 获取范围条件的列名
// func getRangeColumns(conj *Conjunct) []string {
// 	result := make([]string, 0, len(conj.RangeConditions))
// 	for col := range conj.RangeConditions {
// 		result = append(result, col)
// 	}
// 	return result
// }

// // getInColumns 获取 IN 条件的列名
// func getInColumns(conj *Conjunct) []string {
// 	result := make([]string, 0, len(conj.InConditions))
// 	for col := range conj.InConditions {
// 		result = append(result, col)
// 	}
// 	return result
// }

// // getLikeColumns 获取 LIKE 条件的列名
// func getLikeColumns(conj *Conjunct) []string {
// 	result := make([]string, 0, len(conj.LikeConditions))
// 	for col := range conj.LikeConditions {
// 		result = append(result, col)
// 	}
// 	return result
// }

// // TestConvertToDNF_ValueVerification 测试 DNF 转换后值的正确性
// func TestConvertToDNF_ValueVerification(t *testing.T) {
// 	testCases := []struct {
// 		name           string
// 		query          string
// 		expectedValues map[string]interface{} // 期望的列->值映射
// 	}{
// 		{
// 			name:           "整数值",
// 			query:          "SELECT * FROM t WHERE a = 42",
// 			expectedValues: map[string]interface{}{"a": int64(42)},
// 		},
// 		{
// 			name:           "字符串值",
// 			query:          "SELECT * FROM t WHERE name = 'test'",
// 			expectedValues: map[string]interface{}{"name": "test"},
// 		},
// 		{
// 			name:           "多个值",
// 			query:          "SELECT * FROM t WHERE a = 1 AND b = 2 AND c = 3",
// 			expectedValues: map[string]interface{}{"a": int64(1), "b": int64(2), "c": int64(3)},
// 		},
// 	}

// 	for _, tc := range testCases {
// 		t.Run(tc.name, func(t *testing.T) {
// 			whereExpr := parseWhereExpr(t, tc.query)
// 			require.NotNil(t, whereExpr)

// 			dnf := ConvertToDNF(whereExpr)
// 			require.NotNil(t, dnf)
// 			require.Equal(t, 1, len(dnf.Conjuncts))

// 			conj := dnf.Conjuncts[0]

// 			// 验证每个期望的值
// 			for col, expectedVal := range tc.expectedValues {
// 				cond, exists := conj.EqualityMap[col]
// 				assert.True(t, exists, "Expected column %s in EqualityMap", col)
// 				if exists {
// 					assert.Equal(t, expectedVal, cond.Value,
// 						"Column %s: expected value %v, got %v", col, expectedVal, cond.Value)
// 				}
// 			}
// 		})
// 	}
// }

// // TestConvertToDNF_EdgeCases 测试边界情况
// func TestConvertToDNF_EdgeCases(t *testing.T) {
// 	t.Run("空表达式", func(t *testing.T) {
// 		dnf := ConvertToDNF(nil)
// 		require.NotNil(t, dnf)
// 		assert.Equal(t, 1, len(dnf.Conjuncts))
// 		assert.True(t, dnf.IsSimpleAnd)
// 	})

// 	t.Run("深度嵌套括号", func(t *testing.T) {
// 		query := "SELECT * FROM t WHERE ((((a = 1))))"
// 		whereExpr := parseWhereExpr(t, query)
// 		require.NotNil(t, whereExpr)

// 		dnf := ConvertToDNF(whereExpr)
// 		require.NotNil(t, dnf)
// 		assert.Equal(t, 1, len(dnf.Conjuncts))
// 		assert.True(t, dnf.IsSimpleAnd)

// 		// 验证列名和值
// 		conj := dnf.Conjuncts[0]
// 		cond, exists := conj.EqualityMap["a"]
// 		assert.True(t, exists)
// 		assert.Equal(t, int64(1), cond.Value)
// 	})

// 	t.Run("反向等值条件 1=a", func(t *testing.T) {
// 		query := "SELECT * FROM t WHERE 1 = a"
// 		whereExpr := parseWhereExpr(t, query)
// 		require.NotNil(t, whereExpr)

// 		dnf := ConvertToDNF(whereExpr)
// 		require.NotNil(t, dnf)
// 		assert.Equal(t, 1, len(dnf.Conjuncts))

// 		conj := dnf.Conjuncts[0]
// 		cond, exists := conj.EqualityMap["a"]
// 		assert.True(t, exists, "Should recognize reversed equality")
// 		if exists {
// 			assert.Equal(t, int64(1), cond.Value)
// 		}
// 	})

// 	t.Run("NOT IN 条件归类到 Other", func(t *testing.T) {
// 		query := "SELECT * FROM t WHERE a NOT IN (1, 2, 3)"
// 		whereExpr := parseWhereExpr(t, query)
// 		require.NotNil(t, whereExpr)

// 		dnf := ConvertToDNF(whereExpr)
// 		require.NotNil(t, dnf)
// 		assert.Equal(t, 1, len(dnf.Conjuncts))

// 		conj := dnf.Conjuncts[0]
// 		assert.Equal(t, 0, len(conj.InConditions), "NOT IN should not be in InConditions")
// 		assert.Greater(t, len(conj.OtherConditions), 0, "NOT IN should be in OtherConditions")
// 	})

// 	t.Run("LIKE 无前缀通配符归类到 Other", func(t *testing.T) {
// 		query := "SELECT * FROM t WHERE name LIKE '%test%'"
// 		whereExpr := parseWhereExpr(t, query)
// 		require.NotNil(t, whereExpr)

// 		dnf := ConvertToDNF(whereExpr)
// 		require.NotNil(t, dnf)
// 		assert.Equal(t, 1, len(dnf.Conjuncts))

// 		conj := dnf.Conjuncts[0]
// 		assert.Equal(t, 0, len(conj.LikeConditions), "Non-prefix LIKE should not be in LikeConditions")
// 		assert.Greater(t, len(conj.OtherConditions), 0, "Non-prefix LIKE should be in OtherConditions")
// 	})
// }

// // parseWhereExpr 解析 SQL 并返回 WHERE 表达式
// func parseWhereExpr(t *testing.T, query string) parser.ExprNode {
// 	stmt := testParseSQLToNode(t, query)
// 	if stmt == nil {
// 		return nil
// 	}

// 	selectStmt, ok := stmt.(*parser.SelectStmt)
// 	if !ok {
// 		t.Fatalf("Expected SELECT statement")
// 		return nil
// 	}

// 	// 使用 parser.ConvertTiDBExprToCustom 转换表达式
// 	return selectStmt.Where
// }

// // createTestTableInfoDNF 创建测试用的 TableInfo (避免与 cost_test.go 中的同名函数冲突)
// func createTestTableInfoDNF(tableName string, rows int64) *db.TableInfo {
// 	return &db.TableInfo{
// 		Meta: &db.TableMeta{
// 			Name: tableName,
// 			Rows: rows,
// 		},
// 		Stats: &db.TableStats{
// 			Table:       tableName,
// 			TotalRows:   rows,
// 			TotalPages:  rows / 100,
// 			RowsPerPage: 100,
// 		},
// 	}
// }
