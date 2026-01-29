package index

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
	"github.com/nicksnyder/go-i18n/v2/i18n"
)

// ============================================================================
// Constants and Configuration
// ============================================================================

const (
	// MinNewIndexSelectivity is the minimum selectivity threshold for new indexes
	MinNewIndexSelectivity = 0.05
	// MinNewIndexTableCount is the minimum table row count to consider indexing
	MinNewIndexTableCount = 10000
	// MaxCombineIndexCount is the maximum number of columns in a composite index
	MaxCombineIndexCount = 5
)

// ============================================================================
// Localized Messages
// ============================================================================

var (
	IndexSuggestionColumnStatsIndex = &i18n.Message{
		ID:    "IndexSuggestionColumnInfo",
		Other: "Column cardinality {{.Cardinality}}, selectivity {{.Selectivity}} (from MySQL statistics table)",
	}
	IndexSuggestionColumnStatsSample = &i18n.Message{
		ID:    "IndexSuggestionColumnStatsSample",
		Other: "Column cardinality {{.Cardinality}}, selectivity {{.Selectivity}} (from sampling {{.SampleRows}} rows)",
	}
	IndexSuggestionWarningColumnSelectivity = &i18n.Message{
		ID:    "IndexSuggestionWarningColumnSelectivity",
		Other: "Column ({{.Column}}) selectivity ({{.Selectivity}}) is too low, not suitable for indexing",
	}
	IndexSuggestionWarningColumnType = &i18n.Message{
		ID:    "IndexSuggestionWarningColumnType",
		Other: "Column ({{.Column}}) type is not suitable for indexing",
	}
	IndexSuggestionNewSingle = &i18n.Message{
		ID:    "IndexSuggestionNewSingle",
		Other: "Create single-column index on column ({{.Column}}), selectivity ({{.Selectivity}}){{.Warning}}",
	}
	IndexSuggestionNewCombine = &i18n.Message{
		ID:    "IndexSuggestionNewCombine",
		Other: "Create composite index on columns ({{.Column}}), column selectivities are ({{.ColumnSelectivity}}), estimated index selectivity is ({{.Selectivity}}){{.Warning}}",
	}
	IndexSuggestionNewIndexProblem = &i18n.Message{
		ID:    "IndexSuggestionNewIndexProblem",
		Other: "Columns ({{.Columns}}) lack indexes",
	}
	IndexSuggestionNewIndexWarningLowSelectivity = &i18n.Message{
		ID:    "IndexSuggestionNewIndexWarningLowSelectivity",
		Other: " [Index selectivity is low, may not be suitable for indexing]",
	}
	IndexSuggestionNewIndexWarningLowTableCount = &i18n.Message{
		ID:    "IndexSuggestionNewIndexWarningLowTableCount",
		Other: " [Table row count is low, may not be suitable for indexing]",
	}
	IndexSuggestionTableInfoIndexInfo = &i18n.Message{
		ID:    "IndexSuggestionTableInfoIndexInfo",
		Other: "Index {{.Index}}: covers columns ({{.Columns}}), selectivity ({{.Selectivity}})",
	}
	IndexSuggestionNotOptIndexExplainRows = &i18n.Message{
		ID:    "IndexSuggestionNotOptIndexExplainRows",
		Other: "Based on EXPLAIN results, scanned rows ({{.Rows}}) is low. No index optimization needed.",
	}
	IndexSuggestionFullTableScan = &i18n.Message{
		ID:    "IndexSuggestionFullTableScan",
		Other: "Table {{.Table}} is performing full table scan (type=ALL)",
	}
	IndexSuggestionFullIndexScan = &i18n.Message{
		ID:    "IndexSuggestionFullIndexScan",
		Other: "Table {{.Table}} is performing full index scan on index {{.Index}}",
	}
	IndexSuggestionMessageJoin = &i18n.Message{
		ID:    "IndexSuggestionMessageJoin",
		Other: ", ",
	}
)

// ============================================================================
// Types
// ============================================================================

// IndexSuggestions contains all index suggestions for a SQL statement
type IndexSuggestions struct {
	Suggestions []*IndexSuggestion `json:"suggestions"`
}

// IndexSuggestion contains index suggestions for a single table
type IndexSuggestion struct {
	Schema    string                          `json:"schema"`
	Table     string                          `json:"table"`
	RawTable  string                          `json:"raw_table"`
	Diagnosis []string                        `json:"diagnosis"`
	Optimize  []*IndexSuggestionOptimizeIndex `json:"optimize"`
	TableInfo IndexSuggestionTableInfo        `json:"table_info"`
	Warnings  []string                        `json:"warnings"`
}

// IndexSuggestionTableInfo contains table metadata
type IndexSuggestionTableInfo struct {
	Rows    int64    `json:"rows"`
	Columns []string `json:"columns"`
	Indexes []string `json:"indexes"`
}

// IndexSuggestionOptimizeIndex contains a single optimization suggestion
type IndexSuggestionOptimizeIndex struct {
	Problem string   `json:"problem"`
	Text    []string `json:"text"` // The elements are in an OR relationship
	SQL     []string `json:"sql"`  // The elements are in an OR relationship
}

// IndexColInfo holds information about a column in an index
type IndexColInfo struct {
	Col            string
	OpType         ColOpType
	Selectivity    float32
	Cardinality    int64
	StatsFromIndex bool
	SampleRows     int64
	Ignore         int // 0: not ignored, 1: ignored due to type, 2: ignored due to low selectivity
	IsPrimaryKey   bool
	Pushed         bool
}

// ColOpType defines the operation type for a column in WHERE clause
type ColOpType int

const (
	ColOpTypeEqual ColOpType = 1 << iota
	ColOpTypeRange
	ColOpTypeGroup
	ColOpTypeOrder
	ColOpTypeOrderDesc
	ColOpTypeJoin

	ColOpTypePointMask      = ColOpTypeEqual | ColOpTypeJoin
	ColOpTypeScanMask       = ColOpTypeEqual | ColOpTypeJoin | ColOpTypeRange
	ColOpTypeOrderMask      = ColOpTypeOrder | ColOpTypeOrderDesc
	ColOpTypeGroupOrderMask = ColOpTypeGroup | ColOpTypeOrder | ColOpTypeOrderDesc
)

func (t ColOpType) IsScan() bool       { return ColOpTypeScanMask&t != 0 }
func (t ColOpType) IsPointScan() bool  { return ColOpTypePointMask&t != 0 }
func (t ColOpType) IsEQ() bool         { return ColOpTypeEqual&t != 0 }
func (t ColOpType) IsRange() bool      { return ColOpTypeRange&t != 0 }
func (t ColOpType) IsOrder() bool      { return ColOpTypeOrderMask&t != 0 }
func (t ColOpType) IsGroupOrder() bool { return ColOpTypeGroupOrderMask&t != 0 }
func (t ColOpType) IsOrderDesc() bool  { return ColOpTypeOrderDesc&t != 0 }

// PossibleIndex represents a possible index suggestion
type PossibleIndex struct {
	Cols         []*IndexColInfo
	Selectivity  float32
	HasIndexCol  bool
	ContainsPK   bool
	ID           string
	MissIndex    bool
	CoveredIndex string
}

// ============================================================================
// Constructor Functions
// ============================================================================

func newIndexSuggestionOptimizeIndex() *IndexSuggestionOptimizeIndex {
	return &IndexSuggestionOptimizeIndex{
		Text: []string{},
		SQL:  []string{},
	}
}

func newIndexSuggestion(table string) *IndexSuggestion {
	return &IndexSuggestion{
		Table:     table,
		Diagnosis: []string{},
		Optimize:  []*IndexSuggestionOptimizeIndex{},
		TableInfo: IndexSuggestionTableInfo{
			Columns: []string{},
			Indexes: []string{},
		},
		Warnings: []string{},
	}
}

func newIndexSuggestions() *IndexSuggestions {
	return &IndexSuggestions{
		Suggestions: []*IndexSuggestion{},
	}
}

// ============================================================================
// Main Functions
// ============================================================================

// SuggestTableIndex analyzes a SQL abstract table and generates index suggestions
// based on the EXPLAIN result and table structure
func SuggestTableIndex(ctx *db.DBContext, table *explain.SQLAbstractTable, suggestions *IndexSuggestions) {
	if table == nil || suggestions == nil {
		return
	}

	// Collect all tables with their access information
	tables := collectAllTables(table)

	for _, tbl := range tables {
		suggestion := suggestSingleTableIndex(ctx, tbl)
		if suggestion != nil && (len(suggestion.Optimize) > 0 ||
			len(suggestion.TableInfo.Columns) > 0 ||
			len(suggestion.TableInfo.Indexes) > 0 ||
			len(suggestion.Diagnosis) > 0) {
			suggestions.Suggestions = append(suggestions.Suggestions, suggestion)
		}
	}
}

// suggestSingleTableIndex generates index suggestions for a single table
func suggestSingleTableIndex(ctx *db.DBContext, table *explain.SQLAbstractTable) *IndexSuggestion {
	tableName := table.GetTableName()
	if tableName == nil {
		return nil
	}

	schema := tableName.Schema.O
	if schema == "" {
		schema = ctx.Schema
	}

	suggestion := newIndexSuggestion(tableName.Name.O)
	suggestion.Schema = schema
	suggestion.RawTable = tableName.Name.O

	// Get table info from database
	tableInfo, err := ctx.GetTableInfo(schema, tableName.Name.O)
	if err != nil || tableInfo == nil {
		return suggestion
	}

	// Check EXPLAIN access type
	access := table.GetTableAccess()
	if access != nil {
		if access.AccessIsAll() {
			if access.NoPossibleIndex() {
				// Full table scan without any possible index - need to suggest new indexes
				suggestion.Diagnosis = append(suggestion.Diagnosis,
					locale.Localize(ctx.GetLanguage(), IndexSuggestionFullTableScan,
						map[string]interface{}{"Table": tableName.Name.O}))
			}
		} else if access.AccessIsIndex() {
			// Full index scan - may need optimization
			suggestion.Diagnosis = append(suggestion.Diagnosis,
				locale.Localize(ctx.GetLanguage(), IndexSuggestionFullIndexScan,
					map[string]interface{}{
						"Table": tableName.Name.O,
						"Index": access.RawKey,
					}))
		}
	}

	// Collect WHERE expression columns
	possibleIndexes := collectPossibleIndexes(ctx, table, tableInfo)

	if len(possibleIndexes) > 0 {
		// Check for missing indexes
		missIndexes := filterMissIndexes(possibleIndexes, tableInfo)
		if len(missIndexes) > 0 {
			suggestMissingIndexes(ctx, tableInfo, missIndexes, suggestion)
		}
	}

	// Add table info
	fillTableInfo(ctx, tableInfo, possibleIndexes, suggestion)

	return suggestion
}

// ============================================================================
// Helper Functions
// ============================================================================

// collectAllTables collects all tables from the abstract table tree
func collectAllTables(table *explain.SQLAbstractTable) []*explain.SQLAbstractTable {
	tables := []*explain.SQLAbstractTable{}
	queue := []*explain.SQLAbstractTable{table}

	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]

		// Only add tables that have a real table name
		if current.GetTableName() != nil {
			tables = append(tables, current)
		}

		// Add sub-tables to queue
		queue = append(queue, current.GetSubTables()...)
		queue = append(queue, current.GetWhereSubs()...)
		queue = append(queue, current.GetFieldsSubs()...)
	}

	return tables
}

// collectPossibleIndexes analyzes WHERE clause and collects possible index columns
func collectPossibleIndexes(_ *db.DBContext, table *explain.SQLAbstractTable, tableInfo *db.TableInfo) []*PossibleIndex {
	possibleIndexes := []*PossibleIndex{}

	// Get WHERE expression columns from DNF form
	whereCols := table.GetWhereColsDNF()
	if len(whereCols) == 0 {
		return possibleIndexes
	}

	// Build possible indexes from DNF
	for _, cnf := range whereCols {
		if len(cnf) == 0 {
			continue
		}

		possibleIdx := &PossibleIndex{
			Cols: []*IndexColInfo{},
		}

		eqCols := []*IndexColInfo{}
		rangeCols := []*IndexColInfo{}
		orderCols := []*IndexColInfo{}

		for _, col := range cnf {
			colInfo := &IndexColInfo{
				Col:    col.Col,
				OpType: convertOpType(col.OpType),
				Pushed: col.Pushed,
			}

			// Get column statistics from table stats
			if tableInfo.Stats != nil {
				if stat := tableInfo.Stats.GetColumnStats(col.Col); stat != nil {
					colInfo.Cardinality = stat.DistinctCount
					// Estimate selectivity based on cardinality
					if tableInfo.Stats.TotalRows > 0 && stat.DistinctCount > 0 {
						colInfo.Selectivity = float32(stat.DistinctCount) / float32(tableInfo.Stats.TotalRows)
					}
				}
			}

			// Check if column type is suitable for indexing
			colDBInfo := getColumnByName(tableInfo, col.Col)
			if colDBInfo != nil && !isColumnTypeIndexable(colDBInfo) {
				colInfo.Ignore = 1
			}

			// Check if column already has index
			if _, exists := tableInfo.ColIndexes[col.Col]; exists {
				possibleIdx.HasIndexCol = true
			}

			// Categorize column by operation type
			switch {
			case colInfo.OpType.IsEQ() || colInfo.OpType == ColOpTypeJoin:
				eqCols = append(eqCols, colInfo)
			case colInfo.OpType.IsRange():
				rangeCols = append(rangeCols, colInfo)
			case colInfo.OpType.IsGroupOrder():
				orderCols = append(orderCols, colInfo)
			}
		}

		// Sort columns by selectivity (higher selectivity first)
		sortBySelectivity(eqCols)
		sortBySelectivity(rangeCols)

		// Build index: EQ columns first, then RANGE, then ORDER
		possibleIdx.Cols = append(possibleIdx.Cols, eqCols...)
		possibleIdx.Cols = append(possibleIdx.Cols, rangeCols...)
		possibleIdx.Cols = append(possibleIdx.Cols, orderCols...)

		if len(possibleIdx.Cols) > 0 {
			possibleIdx.MissIndex = !possibleIdx.HasIndexCol
			possibleIndexes = append(possibleIndexes, possibleIdx)
		}
	}

	return possibleIndexes
}

// getColumnByName finds a column by name in the table info
func getColumnByName(tableInfo *db.TableInfo, colName string) *db.ColumnInfo {
	for _, col := range tableInfo.Columns {
		if col.Meta != nil && col.Meta.Name == colName {
			return col
		}
	}
	return nil
}

// filterMissIndexes filters indexes that are missing from the table
func filterMissIndexes(indexes []*PossibleIndex, _ *db.TableInfo) []*PossibleIndex {
	missIndexes := []*PossibleIndex{}
	for _, idx := range indexes {
		if idx.MissIndex {
			missIndexes = append(missIndexes, idx)
		}
	}
	return missIndexes
}

// suggestMissingIndexes generates index suggestions for missing indexes
func suggestMissingIndexes(ctx *db.DBContext, tableInfo *db.TableInfo, missIndexes []*PossibleIndex, suggestion *IndexSuggestion) {
	// Collect ignored columns for warning
	ignoreSelCols := []string{}
	ignoreSelSelectivity := []string{}
	ignoreTpCols := []string{}

	for _, idx := range missIndexes {
		for _, col := range idx.Cols {
			if col.Ignore == 1 {
				ignoreTpCols = append(ignoreTpCols, col.Col)
			} else if col.Ignore == 2 {
				ignoreSelCols = append(ignoreSelCols, col.Col)
				ignoreSelSelectivity = append(ignoreSelSelectivity, selectivityPrintText(col.Selectivity))
			}
		}
	}

	// Add warnings for ignored columns
	if len(ignoreSelCols) > 0 {
		suggestion.Diagnosis = append(suggestion.Diagnosis,
			locale.Localize(ctx.GetLanguage(), IndexSuggestionWarningColumnSelectivity,
				map[string]interface{}{
					"Column":      strings.Join(removeDuplicates(ignoreSelCols), ","),
					"Selectivity": strings.Join(removeDuplicates(ignoreSelSelectivity), ","),
				}))
	}
	if len(ignoreTpCols) > 0 {
		suggestion.Diagnosis = append(suggestion.Diagnosis,
			locale.Localize(ctx.GetLanguage(), IndexSuggestionWarningColumnType,
				map[string]interface{}{
					"Column": strings.Join(removeDuplicates(ignoreTpCols), ","),
				}))
	}

	// Use greedy algorithm to suggest indexes
	candidateCols := getCandidateCols(missIndexes)
	if len(candidateCols) == 0 {
		return
	}

	if len(missIndexes) == 1 {
		// Single CNF case - suggest a single index
		suggestNewIndex(ctx, tableInfo, missIndexes[0], suggestion)
	} else {
		// Multiple CNFs - use greedy algorithm to find common columns
		colMatrix := buildColMatrix(missIndexes, candidateCols)
		suggestIndexesFromMatrix(ctx, tableInfo, colMatrix, candidateCols, suggestion)
	}
}

// suggestNewIndex suggests a new index based on possible index columns
func suggestNewIndex(ctx *db.DBContext, tableInfo *db.TableInfo, possibleIdx *PossibleIndex, suggestion *IndexSuggestion) {
	// Filter out ignored columns
	validCols := []*IndexColInfo{}
	for _, col := range possibleIdx.Cols {
		if col.Ignore == 0 {
			validCols = append(validCols, col)
		}
	}

	if len(validCols) == 0 {
		return
	}

	// Truncate to max columns
	if len(validCols) > MaxCombineIndexCount {
		validCols = validCols[:MaxCombineIndexCount]
	}

	optimize := newIndexSuggestionOptimizeIndex()
	colNames := []string{}
	for _, col := range validCols {
		colNames = append(colNames, col.Col)
	}

	optimize.Problem = locale.Localize(ctx.GetLanguage(), IndexSuggestionNewIndexProblem,
		map[string]interface{}{
			"Columns": strings.Join(colNames, ","),
		})

	// Calculate estimated selectivity for composite index
	var estimatedSelectivity float32 = 1.0
	for _, col := range validCols {
		if col.Selectivity > 0 {
			estimatedSelectivity *= col.Selectivity
		}
	}

	tableMeta := tableInfo.Meta
	tableRows := tableMeta.Rows
	warning := newIndexWarning(ctx, estimatedSelectivity, tableRows)

	if len(validCols) == 1 {
		// Single column index
		col := validCols[0]
		optimize.Text = append(optimize.Text,
			locale.Localize(ctx.GetLanguage(), IndexSuggestionNewSingle,
				map[string]interface{}{
					"Column":      col.Col,
					"Selectivity": selectivityPrintText(col.Selectivity),
					"Warning":     warning,
				}))
		optimize.SQL = append(optimize.SQL, createIndexSQL(tableInfo.Meta.Name, validCols, true))
	}

	if len(validCols) > 1 {
		// Composite index
		colSels := []string{}
		for _, col := range validCols {
			colSels = append(colSels, selectivityPrintText(col.Selectivity))
		}

		optimize.Text = append(optimize.Text,
			locale.Localize(ctx.GetLanguage(), IndexSuggestionNewCombine,
				map[string]interface{}{
					"Column":            strings.Join(colNames, ","),
					"ColumnSelectivity": strings.Join(colSels, ","),
					"Selectivity":       selectivityPrintText(estimatedSelectivity),
					"Warning":           warning,
				}))
		optimize.SQL = append(optimize.SQL, createIndexSQL(tableInfo.Meta.Name, validCols, false))
	}

	if len(optimize.Text) > 0 {
		suggestion.Optimize = append(suggestion.Optimize, optimize)
	}
}

// fillTableInfo fills table info in the suggestion
func fillTableInfo(ctx *db.DBContext, tableInfo *db.TableInfo, possibleIndexes []*PossibleIndex, suggestion *IndexSuggestion) {
	suggestion.TableInfo.Rows = tableInfo.Meta.Rows

	// Add index info
	for _, idx := range tableInfo.Indexes {
		colNames := []string{}
		for _, col := range idx.Meta.Columns {
			colNames = append(colNames, col.ColumnName)
		}

		var selectivity float32 = 0
		if idx.Stats != nil && tableInfo.Stats != nil && tableInfo.Stats.TotalRows > 0 {
			// Estimate selectivity based on cardinality
			selectivity = float32(idx.Stats.Cardinality) / float32(tableInfo.Stats.TotalRows)
		}

		idxText := locale.Localize(ctx.GetLanguage(), IndexSuggestionTableInfoIndexInfo,
			map[string]interface{}{
				"Index":       idx.Meta.Name,
				"Columns":     strings.Join(colNames, ","),
				"Selectivity": selectivityPrintText(selectivity),
			})
		suggestion.TableInfo.Indexes = append(suggestion.TableInfo.Indexes, idxText)
	}

	// Add column info from possible indexes
	addedCols := collections.NewSet[string]()
	for _, idx := range possibleIndexes {
		for _, col := range idx.Cols {
			if addedCols.Exists(col.Col) {
				continue
			}
			addedCols.Add(col.Col)

			var colInfo string
			if col.StatsFromIndex {
				colInfo = locale.Localize(ctx.GetLanguage(), IndexSuggestionColumnStatsIndex,
					map[string]interface{}{
						"Cardinality": col.Cardinality,
						"Selectivity": selectivityPrintText(col.Selectivity),
					})
			} else {
				colInfo = locale.Localize(ctx.GetLanguage(), IndexSuggestionColumnStatsSample,
					map[string]interface{}{
						"Cardinality": col.Cardinality,
						"Selectivity": selectivityPrintText(col.Selectivity),
						"SampleRows":  col.SampleRows,
					})
			}
			text := col.Col + " : " + colInfo
			suggestion.TableInfo.Columns = append(suggestion.TableInfo.Columns, text)
		}
	}
}

// ============================================================================
// Utility Functions
// ============================================================================

func selectivityPrintText(selectivity float32) string {
	return strconv.FormatFloat(float64(selectivity*100), 'f', 5, 64) + "%"
}

func newIndexWarning(ctx *db.DBContext, selectivity float32, tableCount int64) string {
	warnings := []string{}
	if selectivity < MinNewIndexSelectivity {
		warnings = append(warnings, locale.Localize(ctx.GetLanguage(), IndexSuggestionNewIndexWarningLowSelectivity, nil))
	}
	if tableCount < MinNewIndexTableCount {
		warnings = append(warnings, locale.Localize(ctx.GetLanguage(), IndexSuggestionNewIndexWarningLowTableCount, nil))
	}

	if len(warnings) > 0 {
		joinChar := locale.Localize(ctx.GetLanguage(), IndexSuggestionMessageJoin, nil)
		return strings.Join(warnings, joinChar)
	}
	return ""
}

func createIndexSQL(tableName string, cols []*IndexColInfo, singleIndex bool) string {
	idxNameCols := []string{}
	idxColCols := []string{}
	for _, col := range cols {
		idxNameCols = append(idxNameCols, col.Col)
		if col.OpType.IsOrderDesc() {
			idxColCols = append(idxColCols, col.Col+" DESC")
		} else {
			idxColCols = append(idxColCols, col.Col)
		}
		if singleIndex {
			break
		}
	}

	return fmt.Sprintf("CREATE INDEX idx_%s_%s ON %s (%s)",
		tableName, strings.Join(idxNameCols, "_"),
		tableName, strings.Join(idxColCols, ","))
}

func isColumnTypeIndexable(col *db.ColumnInfo) bool {
	if col.Meta == nil {
		return true
	}
	// JSON, BLOB types are not suitable for regular indexing
	dataType := strings.ToLower(col.Meta.DataType)
	switch dataType {
	case "json":
		return false
	case "tinyblob", "mediumblob", "longblob", "blob":
		return false
	case "text", "tinytext", "mediumtext", "longtext":
		return false
	}
	return true
}

func sortBySelectivity(cols []*IndexColInfo) {
	sort.Slice(cols, func(i, j int) bool {
		if cols[i].Pushed == cols[j].Pushed {
			return cols[i].Selectivity > cols[j].Selectivity
		}
		// Non-pushed columns first (conservative strategy)
		return !cols[i].Pushed
	})
}

func removeDuplicates(strs []string) []string {
	seen := collections.NewSet[string]()
	result := []string{}
	for _, s := range strs {
		if !seen.Exists(s) {
			seen.Add(s)
			result = append(result, s)
		}
	}
	return result
}

func getCandidateCols(indexes []*PossibleIndex) []*IndexColInfo {
	colMap := collections.NewMap[string, *IndexColInfo]()
	for _, idx := range indexes {
		for _, col := range idx.Cols {
			if col.Ignore == 0 {
				colMap.Set(col.Col, col)
			}
		}
	}
	return colMap.Values()
}

func buildColMatrix(indexes []*PossibleIndex, candidateCols []*IndexColInfo) [][]int {
	colIdxMap := map[string]int{}
	for i, col := range candidateCols {
		colIdxMap[col.Col] = i
	}

	matrix := make([][]int, len(indexes))
	for i, idx := range indexes {
		matrix[i] = make([]int, len(candidateCols))
		for _, col := range idx.Cols {
			if col.Ignore == 0 {
				if j, ok := colIdxMap[col.Col]; ok {
					matrix[i][j] = 1
				}
			}
		}
	}
	return matrix
}

func suggestIndexesFromMatrix(ctx *db.DBContext, tableInfo *db.TableInfo, matrix [][]int, candidateCols []*IndexColInfo, suggestion *IndexSuggestion) {
	if len(matrix) == 0 || len(candidateCols) == 0 {
		return
	}

	// Greedy algorithm: find columns that cover most CNFs
	for len(matrix) > 0 {
		// Find best covering columns
		bestCols := greedySelectColumns(matrix, candidateCols)
		if len(bestCols) == 0 {
			break
		}

		// Create index suggestion
		possibleIdx := &PossibleIndex{
			Cols: bestCols,
		}
		suggestNewIndex(ctx, tableInfo, possibleIdx, suggestion)

		// Remove covered rows from matrix
		matrix = removeFromMatrix(matrix, bestCols, candidateCols)
	}
}

func greedySelectColumns(matrix [][]int, candidateCols []*IndexColInfo) []*IndexColInfo {
	if len(matrix) == 0 {
		return nil
	}

	result := []*IndexColInfo{}
	covered := make([]bool, len(matrix))
	remainingRows := len(matrix)

	for remainingRows > 0 && len(result) < MaxCombineIndexCount {
		bestCol := -1
		bestCoverage := 0

		// Find column that covers most uncovered rows
		for j := 0; j < len(candidateCols); j++ {
			coverage := 0
			for i := 0; i < len(matrix); i++ {
				if !covered[i] && matrix[i][j] == 1 {
					coverage++
				}
			}
			if coverage > bestCoverage {
				bestCoverage = coverage
				bestCol = j
			}
		}

		if bestCol == -1 || bestCoverage == 0 {
			break
		}

		result = append(result, candidateCols[bestCol])

		// Mark rows as covered
		for i := 0; i < len(matrix); i++ {
			if !covered[i] && matrix[i][bestCol] == 1 {
				covered[i] = true
				remainingRows--
			}
		}
	}

	return result
}

func removeFromMatrix(matrix [][]int, selectedCols []*IndexColInfo, candidateCols []*IndexColInfo) [][]int {
	colIdxMap := map[string]int{}
	for i, col := range candidateCols {
		colIdxMap[col.Col] = i
	}

	newMatrix := [][]int{}
	for i := range matrix {
		covered := false
		for _, col := range selectedCols {
			if j, ok := colIdxMap[col.Col]; ok {
				if matrix[i][j] == 1 {
					covered = true
					break
				}
			}
		}
		if !covered {
			newMatrix = append(newMatrix, matrix[i])
		}
	}
	return newMatrix
}

func convertOpType(tp int) ColOpType {
	// Convert from explain package's operation type to our ColOpType
	// This mapping depends on how the explain package defines these types
	switch tp {
	case 1: // Equal
		return ColOpTypeEqual
	case 2: // Join
		return ColOpTypeJoin
	case 4: // Range
		return ColOpTypeRange
	case 8: // Group
		return ColOpTypeGroup
	case 16: // Order
		return ColOpTypeOrder
	case 32: // OrderDesc
		return ColOpTypeOrderDesc
	default:
		return 0
	}
}
