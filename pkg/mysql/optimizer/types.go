package optimizer

import (
	"sort"
	"strconv"
	"strings"
)

// Severity 问题严重程度
type Severity int

const (
	SeverityInfo     Severity = 0 // 信息提示
	SeverityNotice   Severity = 1 // 注意
	SeverityWarning  Severity = 2 // 警告
	SeverityError    Severity = 3 // 严重
	SeverityCritical Severity = 4 // 致命
)

func (s Severity) String() string {
	switch s {
	case SeverityInfo:
		return "INFO"
	case SeverityNotice:
		return "NOTICE"
	case SeverityWarning:
		return "WARNING"
	case SeverityError:
		return "ERROR"
	case SeverityCritical:
		return "CRITICAL"
	default:
		return "UNKNOWN"
	}
}

// IssueCategory 问题分类
type IssueCategory string

const (
	IssueCategoryIndex    IssueCategory = "INDEX"    // 索引问题
	IssueCategoryJoin     IssueCategory = "JOIN"     // JOIN 问题
	IssueCategorySortGrp  IssueCategory = "SORT_GRP" // 排序/分组问题
	IssueCategorySubquery IssueCategory = "SUBQUERY" // 子查询问题
	IssueCategorySQLStyle IssueCategory = "SQL"      // SQL 写法问题
	IssueCategoryDML      IssueCategory = "DML"      // DML 审计问题
)

// IssueType 问题具体类型
type IssueType string

const (
	// 索引相关
	IssueFullTableScan IssueType = "FULL_TABLE_SCAN"
	IssueOptIndexScan  IssueType = "OPT_INDEX_SCAN"
	IssueIndexNotUsed  IssueType = "INDEX_NOT_USED"
	// 存在未覆盖条件，但当前无法给出可执行索引创建建议
	IssueMissingIndexBlocked IssueType = "MISSING_INDEX_BLOCKED"
	// 不适合建立索引列类型
	IssueNotSuitableForIndex IssueType = "NOT_SUITABLE_FOR_INDEX"

	IssuePoorSelectivity     IssueType = "POOR_SELECTIVITY"
	IssueExplainRowsTooMany  IssueType = "EXPLAIN_ROWS_TOO_MANY"
	IssueCoveringIndexMissed IssueType = "COVERING_INDEX_MISSED"
	IssueBadForceIndex       IssueType = "BAD_FORCE_INDEX"
	IssueBadIgnoreIndex      IssueType = "BAD_IGNORE_INDEX"
	IssueFuncOnIndexCol      IssueType = "FUNC_ON_INDEX_COL"
	IssueImplicitConversion  IssueType = "IMPLICIT_CONVERSION"
	IssueLeftPrefixViolation IssueType = "LEFT_PREFIX_VIOLATION"
	IssueLikeLeadingWildcard IssueType = "LIKE_LEADING_WILDCARD"

	// JOIN 相关（EXPLAIN 动态分析）
	IssueJoinFullScan    IssueType = "JOIN_FULL_SCAN"
	IssueBadDriverTable  IssueType = "BAD_DRIVER_TABLE"
	IssueJoinBufferUsed  IssueType = "JOIN_BUFFER_USED"
	IssueJoinNoIndex     IssueType = "JOIN_NO_INDEX"
	IssueJoinCTEFullScan IssueType = "JOIN_CTE_FULL_SCAN"

	// JOIN 相关（AST 静态分析）
	IssueJoinMaxTable             IssueType = "JOIN_MAX_TABLE"
	IssueJoinNoCondition          IssueType = "JOIN_NO_CONDITION"
	IssueJoinWhereColNoAlias      IssueType = "JOIN_WHERE_COL_NO_ALIAS"
	IssueJoinFieldNoAlias         IssueType = "JOIN_FIELD_NO_ALIAS"
	IssueJoinFieldWildcard        IssueType = "JOIN_FIELD_WILDCARD"
	IssueJoinOnOpCol              IssueType = "JOIN_ON_OP_COL"
	IssueJoinOnNotIndexAST        IssueType = "JOIN_ON_NOT_INDEX_AST"
	IssueJoinOnColTypeMismatch    IssueType = "JOIN_ON_COL_TYPE_MISMATCH"
	IssueJoinOnColCharsetMismatch IssueType = "JOIN_ON_COL_CHARSET_MISMATCH"
	IssueJoinCrossSchema          IssueType = "JOIN_CROSS_SCHEMA"

	// 排序/分组相关
	IssueFilesort         IssueType = "FILESORT"
	IssueTempTable        IssueType = "TEMP_TABLE"
	IssueSortGroupNoIndex IssueType = "SORT_GROUP_NO_INDEX"

	// GROUP BY / ORDER BY 写法相关
	IssueGroupByTooManyItems     IssueType = "GROUPBY_TOO_MANY_ITEMS"
	IssueGroupByOpOnItem         IssueType = "GROUPBY_OP_ON_ITEM"
	IssueGroupByDiffTable        IssueType = "GROUPBY_DIFF_TABLE"
	IssueGroupByConstOrOrdinal   IssueType = "GROUPBY_CONST_OR_ORDINAL"
	IssueGroupByNoOrderBy        IssueType = "GROUPBY_NO_ORDER_BY"
	IssueGroupByNondeterministic IssueType = "GROUPBY_NONDETERMINISTIC"
	IssueOrderByTooManyItems     IssueType = "ORDERBY_TOO_MANY_ITEMS"
	IssueOrderByOpOnItem         IssueType = "ORDERBY_OP_ON_ITEM"
	IssueOrderByConstItem        IssueType = "ORDERBY_CONST_ITEM"
	IssueOrderByNotColumn        IssueType = "ORDERBY_NOT_COLUMN"
	IssueOrderByMixedAscDesc     IssueType = "ORDERBY_MIXED_ASC_DESC"
	IssueOrderByColumnLength     IssueType = "ORDERBY_COLUMN_LENGTH"

	// 子查询相关
	IssueDependentSubquery    IssueType = "DEPENDENT_SUBQUERY"
	IssueExpensiveMaterialize IssueType = "EXPENSIVE_MATERIALIZE"
	IssueSubqueryToJoin       IssueType = "SUBQUERY_TO_JOIN"

	// 子查询审计相关
	IssueWhereHasSubquery     IssueType = "WHERE_HAS_SUBQUERY"
	IssueWhereScalarSubquery  IssueType = "WHERE_SCALAR_SUBQUERY"
	IssueSelectScalarSubquery IssueType = "SELECT_SCALAR_SUBQUERY"
	IssueMaxNestedSubquery    IssueType = "MAX_NESTED_SUBQUERY"
	IssueMaxSubqueryCount     IssueType = "MAX_SUBQUERY_COUNT"
	IssueNotInNullableColumn  IssueType = "NOT_IN_NULLABLE_COLUMN"

	// SQL 写法
	IssueSelectStar     IssueType = "SELECT_STAR"
	IssueLimitNoOrderBy IssueType = "LIMIT_NO_ORDER_BY"

	// SQL 审计
	IssueSQLTooLong        IssueType = "SQL_TOO_LONG"
	IssueWhereInTooMany    IssueType = "WHERE_IN_TOO_MANY"
	IssueWhereInNoWhere    IssueType = "WHERE_IN_NO_WHERE"
	IssueLimitExceed       IssueType = "LIMIT_EXCEED"
	IssueLimitNoUseOffset  IssueType = "LIMIT_NO_USE_OFFSET"
	IssueLimitOffsetExceed IssueType = "LIMIT_OFFSET_EXCEED"
	IssueForbiddenFunc     IssueType = "FORBIDDEN_FUNC"
	IssueValueStringSpace  IssueType = "VALUE_STRING_SPACE"

	// WHERE 审计
	IssueWhereNoWhere           IssueType = "WHERE_NO_WHERE"
	IssueWhereLikeFuzzyMatch    IssueType = "WHERE_LIKE_FUZZY_MATCH"
	IssueWhereLikeNoWildcard    IssueType = "WHERE_LIKE_NO_WILDCARD"
	IssueWhereCompareNull       IssueType = "WHERE_COMPARE_NULL"
	IssueWhereOrDiffTable       IssueType = "WHERE_OR_DIFF_TABLE"
	IssueWhereOpOnColumn        IssueType = "WHERE_OP_ON_COLUMN"
	IssueWhereIndexInvalidNot   IssueType = "WHERE_INDEX_INVALID_NOT"
	IssueWhereIndexInvalidOp    IssueType = "WHERE_INDEX_INVALID_OP"
	IssueWhereCheckHasIndex     IssueType = "WHERE_CHECK_HAS_INDEX"
	IssueWhereCheckIndexValType IssueType = "WHERE_CHECK_INDEX_VAL_TYPE"
	IssueWhereCombineIndexLeft  IssueType = "WHERE_COMBINE_INDEX_LEFTMOST"

	// CTE 相关
	IssueCTESingleRefMaterialize IssueType = "CTE_SINGLE_REF_MATERIALIZE" // CTE 仅引用一次却被物化
	IssueCTERecursiveNoLimit     IssueType = "CTE_RECURSIVE_NO_LIMIT"     // 递归 CTE 无终止限制

	// DML 审计
	IssueInsertAutoIncrement IssueType = "INSERT_AUTOINCREMENT"
	IssueInsertRequireCols   IssueType = "INSERT_REQUIRE_COLUMNS"
	IssueLockUpdate          IssueType = "LOCK_UPDATE"
	IssueUpdateDeleteNoWhere IssueType = "UPDATE_DELETE_NO_WHERE"
)

// AnalysisSource 问题来源
type AnalysisSource string

const (
	SourceAST     AnalysisSource = "AST"     // 静态分析
	SourceExplain AnalysisSource = "EXPLAIN" // 动态分析
)

// AnalyzerRequires 分析器依赖声明
type AnalyzerRequires int

const (
	RequiresAST     AnalyzerRequires = 1 << iota // 仅需 AST
	RequiresExplain                              // 仅需 EXPLAIN
	RequiresBoth    = RequiresAST | RequiresExplain
)

// Issue 诊断出的性能问题
type Issue struct {
	ID           string         `json:"id"`                       // 唯一标识，如 "IDX001"
	Rule         string         `json:"rule,omitempty"`           // 触发规则名
	Source       AnalysisSource `json:"source"`                   // 来源: AST 或 EXPLAIN
	Category     IssueCategory  `json:"category"`                 // 问题分类
	Type         IssueType      `json:"type"`                     // 问题类型
	Severity     Severity       `json:"severity"`                 // 严重程度
	Clause       string         `json:"clause,omitempty"`         // SQL 子句，如 WHERE/JOIN_ON/GROUP_BY/PLAN
	Table        string         `json:"table"`                    // 涉及的表名
	TableAlias   string         `json:"table_alias,omitempty"`    // 涉及的表别名
	Columns      []string       `json:"columns"`                  // 涉及的列名
	QueryBlockID int            `json:"query_block_id,omitempty"` // 子查询块 ID（select_id）
	PlanPath     string         `json:"plan_path,omitempty"`      // 执行计划路径
	ExplainLine  int            `json:"explain_line"`             // 对应 EXPLAIN 行号（-1 表示来自 AST）
	ExprSQL      string         `json:"expr_sql,omitempty"`       // 命中的 SQL 片段
	StartOffset  int            `json:"start_offset,omitempty"`
	EndOffset    int            `json:"end_offset,omitempty"`
	StartLine    int            `json:"start_line,omitempty"`
	StartColumn  int            `json:"start_column,omitempty"`
	EndLine      int            `json:"end_line,omitempty"`
	EndColumn    int            `json:"end_column,omitempty"`
	LocationKey  string         `json:"location_key,omitempty"` // 稳定定位键
	Message      string         `json:"message"`                // 问题描述
	Detail       string         `json:"detail"`                 // 详细说明

	// EXPLAIN 上下文（仅 SourceExplain 时有值）
	AccessType   string  `json:"access_type,omitempty"`   // EXPLAIN type 字段
	CurrentKey   string  `json:"current_key,omitempty"`   // 当前使用的索引
	PossibleKeys string  `json:"possible_keys,omitempty"` // 可用索引
	Rows         int64   `json:"rows,omitempty"`          // 预估扫描行数
	Filtered     float64 `json:"filtered,omitempty"`      // 过滤比例
	Extra        string  `json:"extra,omitempty"`         // EXPLAIN Extra 字段

	// 关联建议（一个问题可有多条建议，OR关系）
	Suggestions []*Suggestion `json:"suggestions,omitempty"`
}

// MergeKey 返回 Issue 合并键，避免仅按 table+type 造成不同位置问题被吞并。
func (i *Issue) MergeKey() string {
	if i == nil {
		return ""
	}
	loc := strings.TrimSpace(i.LocationKey)
	if loc == "" {
		loc = i.LocationSignature()
	}
	return string(i.Type) + "|" + loc
}

// LocationSignature 返回定位签名（不含 Type），用于区分同类问题的不同位置。
func (i *Issue) LocationSignature() string {
	if i == nil {
		return ""
	}
	cols := normalizedIssueColumns(i.Columns)
	parts := []string{
		string(i.Source),
		strings.ToUpper(strings.TrimSpace(i.Clause)),
		strings.ToLower(strings.TrimSpace(i.Table)),
		strings.ToLower(strings.TrimSpace(i.TableAlias)),
		strconv.Itoa(i.QueryBlockID),
		strconv.Itoa(i.ExplainLine),
		strings.TrimSpace(i.PlanPath),
		strings.Join(cols, ","),
		normalizeIssueExpr(i.ExprSQL),
		strconv.Itoa(i.StartOffset),
		strconv.Itoa(i.EndOffset),
		strconv.Itoa(i.StartLine),
		strconv.Itoa(i.StartColumn),
		strconv.Itoa(i.EndLine),
		strconv.Itoa(i.EndColumn),
	}
	return strings.Join(parts, "|")
}

func normalizedIssueColumns(cols []string) []string {
	if len(cols) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(cols))
	out := make([]string, 0, len(cols))
	for _, c := range cols {
		c = strings.ToLower(strings.TrimSpace(c))
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

func normalizeIssueExpr(expr string) string {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return ""
	}
	return strings.Join(strings.Fields(expr), " ")
}

// SuggestionType 建议类型
type SuggestionType string

const (
	SugCreateIndex    SuggestionType = "CREATE_INDEX"
	SugModifyIndex    SuggestionType = "MODIFY_INDEX"
	SugDropIndex      SuggestionType = "DROP_INDEX"
	SugCoveringIndex  SuggestionType = "COVERING_INDEX"
	SugRemoveForce    SuggestionType = "REMOVE_FORCE_INDEX"
	SugChangeForce    SuggestionType = "CHANGE_FORCE_INDEX"
	SugRewriteSQL     SuggestionType = "REWRITE_SQL"
	SugChangeDataType SuggestionType = "CHANGE_DATA_TYPE"
)

// SugAction 单个优化操作
type SugAction struct {
	Type    SuggestionType `json:"type"`    // 操作类型
	SQL     string         `json:"sql"`     // 要执行的 SQL
	Message string         `json:"message"` // 操作说明
}

// CostSnapshot 单次代价快照
type CostSnapshot struct {
	TotalCost    float64 `json:"total_cost"`
	IOCost       float64 `json:"io_cost"`
	CPUCost      float64 `json:"cpu_cost"`
	Rows         int64   `json:"rows"`
	Filtered     float64 `json:"filtered"`
	AccessMethod string  `json:"access_method"`
	IndexUsed    string  `json:"index_used"`
	NeedsSorting bool    `json:"needs_sorting"`
	SortCost     float64 `json:"sort_cost"`
}

// CostComparison 代价对比（优化前后）
type CostComparison struct {
	Before      CostSnapshot `json:"before"`
	After       CostSnapshot `json:"after"`
	Improvement float64      `json:"improvement"`  // 性能提升百分比 (old/new - 1)*100，无上限
	RowsReduced float64      `json:"rows_reduced"` // 扫描行数降低百分比 (0-100)
}

// Suggestion 优化建议
type Suggestion struct {
	ID       string          `json:"id"`
	IssueID  string          `json:"issue_id"`
	Table    string          `json:"table"`
	Message  string          `json:"message"`
	Basis    string          `json:"basis"`
	Actions  []*SugAction    `json:"actions"` // Action是AND关系
	Reason   string          `json:"reason"`
	Risk     string          `json:"risk"`
	Cost     *CostComparison `json:"cost"`
	Priority int             `json:"priority"`

	// 内部使用，不序列化
	IndexColumns []string `json:"-"` // 建议索引的列（用于 cost verify）
}

// HasIndexAction 检查是否包含索引相关操作
func (s *Suggestion) HasIndexAction() bool {
	for _, a := range s.Actions {
		if isIndexActionType(a.Type) {
			return true
		}
	}
	return false
}

// ActionTypesKey 返回操作类型的组合键
func (s *Suggestion) ActionTypesKey() string {
	if len(s.Actions) == 0 {
		return ""
	}
	types := make([]string, len(s.Actions))
	for i, a := range s.Actions {
		types[i] = string(a.Type)
	}
	return strings.Join(types, "+")
}

// isIndexActionType 判断是否是索引相关操作类型
func isIndexActionType(t SuggestionType) bool {
	return t == SugCreateIndex || t == SugModifyIndex || t == SugCoveringIndex
}

// RuleResult 单个 Rule 的分析结果
type RuleResult struct {
	Rule   string   // 来源 Rule 名称
	Issues []*Issue // 诊断出的问题
}

// OptimizeResult SQL 优化分析报告
type OptimizeResult struct {
	SQL            string          `json:"sql"`
	Issues         []*Issue        `json:"issues"`
	CurrentCost    *CostSnapshot   `json:"current_cost"`
	GlobalCost     *CostComparison `json:"global_cost,omitempty"` // 基于所有建议新索引的全局代价对比
	TablesAnalyzed []string        `json:"tables_analyzed"`
}

// Sort 按严重程度降序排序 Issues，并按优先级降序排序每个 Issue 下的 Suggestions
func (r *OptimizeResult) Sort() {
	sort.Slice(r.Issues, func(i, j int) bool {
		return r.Issues[i].Severity > r.Issues[j].Severity
	})
	for _, issue := range r.Issues {
		sort.Slice(issue.Suggestions, func(i, j int) bool {
			return issue.Suggestions[i].Priority > issue.Suggestions[j].Priority
		})
	}
}

// Merge 合并两个 OptimizeResult
// 去重规则：相同 MergeKey（位置签名 + Type）保留 Severity 更高的，并合并其 Suggestions
func Merge(a, b *OptimizeResult) *OptimizeResult {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}

	result := &OptimizeResult{
		SQL: a.SQL,
	}

	// 合并并去重 Issues（基于位置敏感 MergeKey）
	issueMap := make(map[string]*Issue)
	for _, issue := range a.Issues {
		if issue != nil && issue.LocationKey == "" {
			issue.LocationKey = issue.LocationSignature()
		}
		key := issue.MergeKey()
		issueMap[key] = issue
	}
	for _, issue := range b.Issues {
		if issue != nil && issue.LocationKey == "" {
			issue.LocationKey = issue.LocationSignature()
		}
		key := issue.MergeKey()
		if existing, ok := issueMap[key]; ok {
			if issue.Severity > existing.Severity {
				issue.Suggestions = mergeSuggestions(issue.Suggestions, existing.Suggestions)
				issueMap[key] = issue
			} else {
				existing.Suggestions = mergeSuggestions(existing.Suggestions, issue.Suggestions)
			}
		} else {
			issueMap[key] = issue
		}
	}
	for _, issue := range issueMap {
		result.Issues = append(result.Issues, issue)
	}

	// 使用有 cost 数据的那个
	if a.CurrentCost != nil {
		result.CurrentCost = a.CurrentCost
	} else {
		result.CurrentCost = b.CurrentCost
	}

	// GlobalCost: 优先使用 a 的，b 作为补充
	if a.GlobalCost != nil {
		result.GlobalCost = a.GlobalCost
	} else {
		result.GlobalCost = b.GlobalCost
	}

	// 合并 TablesAnalyzed
	tableSet := make(map[string]bool)
	for _, t := range a.TablesAnalyzed {
		tableSet[t] = true
	}
	for _, t := range b.TablesAnalyzed {
		tableSet[t] = true
	}
	for t := range tableSet {
		result.TablesAnalyzed = append(result.TablesAnalyzed, t)
	}

	result.Sort()
	return result
}

// RuleConfig 规则的用户自定义配置（Severity/Priority 覆盖）
type RuleConfig struct {
	// SeverityOverrides 按 IssueType 覆盖默认严重程度
	// 例: {"SELECT_STAR": SeverityWarning, "FULL_TABLE_SCAN": SeverityNotice}
	SeverityOverrides map[IssueType]Severity

	// PriorityOverrides 按 IssueType 覆盖关联 Suggestion 的优先级 (1-10)
	// 未设置时，Priority 从 (覆盖后的) Severity 自动计算
	PriorityOverrides map[IssueType]int
}

// BaseRule 所有 Rule 的公共基础，提供 Severity/Priority 覆盖能力
type BaseRule struct {
	ruleConfig *RuleConfig
}

// GetSeverity 返回 IssueType 的 Severity，优先用户配置，否则用默认值
func (b *BaseRule) GetSeverity(issueType IssueType, defaultSev Severity) Severity {
	if b.ruleConfig != nil {
		if sv, ok := b.ruleConfig.SeverityOverrides[issueType]; ok {
			return sv
		}
	}
	return defaultSev
}

// GetPriority 返回 Suggestion 的 Priority，优先用户配置，否则用默认值
func (b *BaseRule) GetPriority(issueType IssueType, defaultPri int) int {
	if b.ruleConfig != nil {
		if p, ok := b.ruleConfig.PriorityOverrides[issueType]; ok {
			return p
		}
	}
	return defaultPri
}

// ExplainThresholdConfig EXPLAIN 规则阈值配置
type ExplainThresholdConfig struct {
	RowsMax        int64   // rows 告警阈值，默认 100000
	FilterMaxRows  int64   // filtered 告警中的 rows 阈值，默认 100000
	FilterMinRatio float64 // filtered 告警阈值，默认 20
}

// DefaultExplainThresholdConfig 返回 EXPLAIN 阈值默认配置
func DefaultExplainThresholdConfig() *ExplainThresholdConfig {
	return &ExplainThresholdConfig{
		RowsMax:        100000,
		FilterMaxRows:  100000,
		FilterMinRatio: 20,
	}
}

// OptimizeConfig 优化器配置
type OptimizeConfig struct {
	FullScanRowThreshold  int64   // 全表扫描告警阈值，默认 1000
	PoorSelectivityRatio  float64 // 选择性差阈值（rows/totalRows），默认 0.3
	MaxIndexColumns       int     // 建议索引最大列数，默认 5
	MaxIndexesPerTable    int     // 每表最大索引数警告阈值，默认 8
	MinImprovementPercent float64 // 最小提升百分比，默认 5.26
	MinRowsReducedPercent float64 // 本质改善判断：扫描行数降低百分比阈值，默认 30
	DriverTableRowRatio   float64 // 驱动表行数比告警倍数，默认 10.0
	MinColumnSelectivity  float64 // 列选择性最低阈值，默认 0.05 (5%)
	MinTableRows          int64   // 建议索引的最少行数，默认 10000
	MaxNewIndexesPerTable int     // 每表最多推荐新索引数，默认 3

	MaxJoinTables            int   // JOIN 最大表数量阈值，默认 3
	MaxGroupByColumnsNotice  int   // GROUP BY 最大列数阈值，默认 3
	MaxGroupByColumnsWarning int   // GROUP BY 最大列数警告阈值，默认 5
	MaxOrderByColumnsNotice  int   // ORDER BY 最大列数阈值，默认 3
	MaxOrderByColumnsWarning int   // ORDER BY 最大列数警告阈值，默认 5
	OrderByMaxColumnLength   int64 // ORDER BY 列字符长度告警阈值，默认 255

	// 子查询审计相关配置
	MaxNestedSubqueryDepth int // 最大嵌套子查询层数，默认 3
	MaxSubqueryCount       int // 最大子查询数量，默认 10

	// WHERE 审计相关配置
	NoWhereRowThreshold int64 // 无 WHERE 时大表判定阈值，默认 100000

	// SQL 审计相关配置
	MaxSQLLength              int      // SQL 最大长度阈值，默认 2048
	MaxWhereInItems           int      // WHERE IN 最大列表项数，默认 20
	MaxLimitCount             int64    // LIMIT count 最大值，默认 10000
	LargeOffsetWarnThreshold  int64    // OFFSET 警告阈值，默认 50000
	LargeOffsetErrorThreshold int64    // OFFSET 错误阈值，默认 500000
	ForbiddenFunctions        []string // 禁止使用的函数列表

	// ExplainThresholds EXPLAIN 阈值配置
	ExplainThresholds *ExplainThresholdConfig

	// DisabledRules 按名称禁用规则或子规则
	// key 格式: "rule_name" 或 "rule_name.sub_rule_name"
	// 禁用父规则时，其所有子规则也被禁用
	DisabledRules map[string]bool

	// RuleConfig Severity/Priority 覆盖配置
	RuleConfig *RuleConfig
}

// DefaultOptimizeConfig 返回默认配置
func DefaultOptimizeConfig() *OptimizeConfig {
	return &OptimizeConfig{
		FullScanRowThreshold:     1000,
		PoorSelectivityRatio:     0.3,
		MaxIndexColumns:          5,
		MaxIndexesPerTable:       8,
		MinImprovementPercent:    5.26,
		MinRowsReducedPercent:    30,
		DriverTableRowRatio:      10.0,
		MinColumnSelectivity:     0.05,
		MinTableRows:             10000,
		MaxNewIndexesPerTable:    3,
		MaxJoinTables:            3,
		MaxGroupByColumnsNotice:  3,
		MaxGroupByColumnsWarning: 5,
		MaxOrderByColumnsNotice:  3,
		MaxOrderByColumnsWarning: 5,
		OrderByMaxColumnLength:   255,

		MaxNestedSubqueryDepth: 3,
		MaxSubqueryCount:       10,

		NoWhereRowThreshold:       100000,
		MaxSQLLength:              2048,
		MaxWhereInItems:           20,
		MaxLimitCount:             10000,
		LargeOffsetWarnThreshold:  50000,
		LargeOffsetErrorThreshold: 500000,
		ExplainThresholds:         DefaultExplainThresholdConfig(),
	}
}
