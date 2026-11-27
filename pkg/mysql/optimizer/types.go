package optimizer

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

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
	RequiresBoth                     = RequiresAST | RequiresExplain
	// RequiresMetadata identifies checks that need schema or index evidence.
	RequiresMetadata AnalyzerRequires = 1 << 2
)

// AnalysisStatus describes whether all requested evidence was evaluated.
type AnalysisStatus string

const (
	AnalysisStatusComplete    AnalysisStatus = "COMPLETE"
	AnalysisStatusPartial     AnalysisStatus = "PARTIAL"
	AnalysisStatusUnsupported AnalysisStatus = "UNSUPPORTED"
)

// Diagnostic is a structured non-fatal analysis limitation.
type Diagnostic struct {
	Code     string `json:"code"`
	Message  string `json:"message"`
	Database string `json:"database,omitempty"`
	Table    string `json:"table,omitempty"`
}

// RelationRef identifies one physical relation without flattening its database.
type RelationRef struct {
	Database string `json:"database,omitempty"`
	Table    string `json:"table"`
}

// Issue retains MySQL rule evidence before report assembly.
type Issue struct {
	ID           string            `json:"id"`                       // 唯一标识，如 "IDX001"
	Rule         string            `json:"rule,omitempty"`           // 触发规则名
	Source       AnalysisSource    `json:"source"`                   // 来源: AST 或 EXPLAIN
	Category     IssueCategory     `json:"category"`                 // 问题分类
	Type         IssueType         `json:"type"`                     // 问题类型
	Severity     analysis.Severity `json:"severity"`                 // 严重程度
	Clause       string            `json:"clause,omitempty"`         // SQL 子句，如 WHERE/JOIN_ON/GROUP_BY/PLAN
	Database     string            `json:"database,omitempty"`       // 涉及的 database
	Table        string            `json:"table"`                    // 涉及的表名
	TableAlias   string            `json:"table_alias,omitempty"`    // 涉及的表别名
	Columns      []string          `json:"columns"`                  // 涉及的列名
	QueryBlockID int               `json:"query_block_id,omitempty"` // 子查询块 ID（select_id）
	PlanPath     string            `json:"plan_path,omitempty"`      // 执行计划路径
	ExplainLine  int               `json:"explain_line"`             // 对应 EXPLAIN 行号（-1 表示来自 AST）
	ExprSQL      string            `json:"expr_sql,omitempty"`       // 命中的 SQL 片段
	StartOffset  int               `json:"start_offset,omitempty"`
	EndOffset    int               `json:"end_offset,omitempty"`
	StartLine    int               `json:"start_line,omitempty"`
	StartColumn  int               `json:"start_column,omitempty"`
	EndLine      int               `json:"end_line,omitempty"`
	EndColumn    int               `json:"end_column,omitempty"`
	LocationKey  string            `json:"location_key,omitempty"` // 稳定定位键
	Message      string            `json:"message"`                // 问题描述
	Detail       string            `json:"detail"`                 // 详细说明
	MessageRef   *MessageRef       `json:"message_ref,omitempty"`  // 语言无关的问题描述引用
	DetailRef    *MessageRef       `json:"detail_ref,omitempty"`   // 语言无关的详细说明引用

	// EXPLAIN 上下文（仅 SourceExplain 时有值）
	AccessType   string  `json:"access_type,omitempty"`   // EXPLAIN type 字段
	CurrentKey   string  `json:"current_key,omitempty"`   // 当前使用的索引
	PossibleKeys string  `json:"possible_keys,omitempty"` // 可用索引
	Rows         int64   `json:"rows,omitempty"`          // 预估扫描行数
	Filtered     float64 `json:"filtered,omitempty"`      // 过滤比例
	Extra        string  `json:"extra,omitempty"`         // EXPLAIN Extra 字段

	// Suggestions are candidate remedies; physical compatibility is evaluated separately.
	Suggestions []*Suggestion `json:"suggestions,omitempty"`

	relationKey relation.Key
	sourceTable *explain.VirtualTable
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
	identity := strings.ToLower(strings.TrimSpace(i.Database))
	if !i.relationKey.Empty() {
		identity = i.relationKey.Encode()
	}
	return identity + "|" + string(i.Type) + "|" + loc
}

// LocationSignature 返回定位签名（不含 Type），用于区分同类问题的不同位置。
func (i *Issue) LocationSignature() string {
	if i == nil {
		return ""
	}
	cols := normalizedIssueColumns(i.Columns)
	database := strings.ToLower(strings.TrimSpace(i.Database))
	table := strings.ToLower(strings.TrimSpace(i.Table))
	if !i.relationKey.Empty() {
		database = i.relationKey.Database
		table = i.relationKey.Table
	}
	parts := []string{
		string(i.Source),
		strings.ToUpper(strings.TrimSpace(i.Clause)),
		database,
		table,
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
	SugRemoveIgnore   SuggestionType = "REMOVE_IGNORE_INDEX"
	SugChangeForce    SuggestionType = "CHANGE_FORCE_INDEX"
	SugRewriteSQL     SuggestionType = "REWRITE_SQL"
	SugChangeDataType SuggestionType = "CHANGE_DATA_TYPE"
)

// SugAction 单个优化操作
type SugAction struct {
	Type       SuggestionType `json:"type"`                  // 操作类型
	SQL        string         `json:"sql"`                   // 要执行的 SQL
	Message    string         `json:"message"`               // 操作说明
	MessageRef *MessageRef    `json:"message_ref,omitempty"` // 语言无关的操作说明引用
}

// MessageRef identifies one sql-gunyu-owned message template and its
// language-neutral template arguments. Default is persisted so artifacts can
// still render a useful fallback after catalog or version changes.
type MessageRef struct {
	ID      string                 `json:"id"`
	Args    map[string]interface{} `json:"args,omitempty"`
	Default string                 `json:"default,omitempty"`
}

// IndexKeyPart describes one ordered physical index key part.
type IndexKeyPart struct {
	Column       string `json:"column,omitempty"`
	Expression   string `json:"expression,omitempty"`
	PrefixLength int    `json:"prefix_length,omitempty"`
	Descending   bool   `json:"descending,omitempty"`
}

// IndexSpec is the language-neutral physical identity of a recommended index.
type IndexSpec struct {
	Schema          string         `json:"schema,omitempty"`
	Table           string         `json:"table"`
	Name            string         `json:"name,omitempty"`
	Unique          bool           `json:"unique"`
	Method          string         `json:"method,omitempty"`
	KeyParts        []IndexKeyPart `json:"key_parts"`
	CoveringColumns []string       `json:"covering_columns,omitempty"`
}

// IndexColumnEvidence contains language-neutral statistics used to explain an
// index recommendation.
type IndexColumnEvidence struct {
	Column      string  `json:"column"`
	Cardinality int64   `json:"cardinality"`
	Selectivity float64 `json:"selectivity"`
}

// IndexEvidence contains the facts used to render a recommendation basis.
type IndexEvidence struct {
	TableRows int64                 `json:"table_rows,omitempty"`
	Columns   []IndexColumnEvidence `json:"columns,omitempty"`
}

// HintChangeOperation identifies a supported structured query-hint mutation.
type HintChangeOperation string

const (
	HintChangeRemove HintChangeOperation = "REMOVE"
)

// SuggestionHintChange is structured, internal metadata for a query-hint
// rewrite. Whole-query what-if evaluation consumes this effect directly instead
// of parsing a localized message or generic REWRITE_SQL action.
type SuggestionHintChange struct {
	HintID     string
	Operation  HintChangeOperation
	Table      string
	HintType   string
	HintScope  string
	IndexNames []string
}

// WhatIfStatus describes whether whole-query what-if evaluation completed and
// how the selected candidate compared with the baseline.
type WhatIfStatus string

const (
	StatusEvaluatedImproved WhatIfStatus = "EVALUATED_IMPROVED"
	// StatusEvaluatedNoChange means candidate mutations were retained but the
	// resulting internal total cost is effectively equal to the baseline.
	StatusEvaluatedNoChange WhatIfStatus = "EVALUATED_NO_CHANGE"
	// StatusEvaluatedLowImprovement means a cheaper candidate was evaluated, but
	// its estimated benefit did not reach the configured recommendation threshold.
	StatusEvaluatedLowImprovement WhatIfStatus = "EVALUATED_LOW_IMPROVEMENT"
	// StatusEvaluatedBaselineBest means evaluation succeeded but no candidate
	// beat the baseline, so Candidate contains the retained baseline plan.
	StatusEvaluatedBaselineBest WhatIfStatus = "EVALUATED_BASELINE_BEST"
	// StatusNotEvaluableNoCandidate means no supported index or hint mutation was
	// available for whole-query evaluation.
	StatusNotEvaluableNoCandidate WhatIfStatus = "NOT_EVALUABLE_NO_CANDIDATE"
	// StatusNotEvaluableUnsupported means the statement shape cannot currently be
	// represented by the internal logical or physical planner.
	StatusNotEvaluableUnsupported WhatIfStatus = "NOT_EVALUABLE_UNSUPPORTED_SQL"
	// StatusNotEvaluableRelationAmbiguous means native plan relations could not
	// be bound uniquely to physical relations.
	StatusNotEvaluableRelationAmbiguous WhatIfStatus = "NOT_EVALUABLE_RELATION_AMBIGUOUS"
	// StatusNotEvaluableStats means required metadata, statistics, or a valid
	// modeled plan was unavailable.
	StatusNotEvaluableStats WhatIfStatus = "NOT_EVALUABLE_STATS"
	// Public report statuses are emitted by the report projection path.
	StatusComplete     WhatIfStatus = "COMPLETE"
	StatusPartial      WhatIfStatus = "PARTIAL"
	StatusNotEvaluable WhatIfStatus = "NOT_EVALUABLE"
)

// WhatIfScope identifies the portion of the SQL statement covered by a
// cost comparison.
type WhatIfScope string

const (
	// ScopeWholeQuery means Baseline and Candidate include the complete statement,
	// including joins, subqueries, sorting, grouping, and other modeled operators.
	ScopeWholeQuery WhatIfScope = "WHOLE_QUERY"
)

// PlanTrace is a compact model-plan summary included in optimization traces.
type PlanTrace struct {
	// PlanDigest identifies the traced internal physical plan.
	PlanDigest string `json:"plan_digest,omitempty"`
	// RootOperator names the root of the traced plan.
	RootOperator string `json:"root_operator,omitempty"`
	// TotalCost is the complete internal cost of the traced plan.
	TotalCost float64 `json:"total_cost,omitempty"`
	// OutputRows is the root cardinality estimate.
	OutputRows int64 `json:"output_rows,omitempty"`
	// RowsExamined is accumulated modeled row-processing work.
	RowsExamined int64 `json:"rows_examined,omitempty"`
}

// DesignTrace records one physical-design scenario considered by global search.
type DesignTrace struct {
	// DesignFingerprint identifies the hypothetical index and hint mutation set.
	DesignFingerprint string `json:"design_fingerprint,omitempty"`
	// SuggestionIDs lists suggestions represented by this design.
	SuggestionIDs []string `json:"suggestion_ids,omitempty"`
	// UsedIndexes lists hypothetical indexes actually used by the resulting plan.
	UsedIndexes []string `json:"used_indexes,omitempty"`
	// PlanDigest identifies the plan produced for this design.
	PlanDigest string `json:"plan_digest,omitempty"`
	// TotalCost is that plan's internal whole-query cost.
	TotalCost float64 `json:"total_cost,omitempty"`
	// Valid reports whether the design produced a usable plan estimate.
	Valid bool `json:"valid"`
	// Selected reports whether this design won the global search.
	Selected bool `json:"selected,omitempty"`
	// Reason explains invalidity, rejection, or other search disposition.
	Reason string `json:"reason,omitempty"`
}

// RejectedPlan explains why an evaluated physical design was not selected.
type RejectedPlan struct {
	// DesignFingerprint identifies the rejected physical-design scenario.
	DesignFingerprint string `json:"design_fingerprint,omitempty"`
	// SuggestionIDs lists suggestions included in the rejected scenario.
	SuggestionIDs []string `json:"suggestion_ids,omitempty"`
	// PlanDigest identifies the rejected internal plan.
	PlanDigest string `json:"plan_digest,omitempty"`
	// TotalCost is the rejected plan's internal whole-query cost.
	TotalCost float64 `json:"total_cost,omitempty"`
	// Reason explains why the plan did not win, such as higher cost or unused
	// candidate indexes.
	Reason string `json:"reason,omitempty"`
}

// StatsTrace identifies the strongest statistics source available for a table.
type StatsTrace struct {
	// Database and Table identify the physical relation.
	Database string `json:"database,omitempty"`
	Table    string `json:"table"`
	// Source identifies the strongest statistics evidence used for the table.
	Source string `json:"source"`
	// Confidence is the 0..1 quality score assigned to that evidence.
	Confidence float64 `json:"confidence,omitempty"`
	// Version fingerprints the table statistics snapshot used for optimization.
	Version string `json:"version,omitempty"`
}

// ValidationTrace records structural validation between the modeled baseline
// and the native EXPLAIN plan.
type ValidationTrace struct {
	// Attempted reports whether baseline structural validation was possible.
	Attempted bool `json:"attempted"`
	// Matched reports whether every supported structural check passed.
	Matched bool `json:"matched"`
	// Reasons lists unavailable inputs or failed structural checks.
	Reasons []string `json:"reasons,omitempty"`
}

// ConstraintChangeTrace describes a structured query-hint mutation selected by
// the global search.
type ConstraintChangeTrace struct {
	// HintID is the stable identity of the parsed SQL index hint.
	HintID string `json:"hint_id,omitempty"`
	// Operation is the selected structured mutation, currently REMOVE.
	Operation string `json:"operation,omitempty"`
	// Table identifies the relation whose hint is changed.
	Table string `json:"table,omitempty"`
	// HintType identifies USE INDEX, FORCE INDEX, or IGNORE INDEX.
	HintType string `json:"hint_type,omitempty"`
	// HintScope identifies JOIN, ORDER BY, or GROUP BY applicability.
	HintScope string `json:"hint_scope,omitempty"`
	// IndexNames lists indexes referenced by the original hint.
	IndexNames []string `json:"index_names,omitempty"`
}

// CacheTrace reports optimization-cache activity for one analysis request.
type CacheTrace struct {
	// Hits and Misses aggregate all optimization-cache lookups.
	Hits   int64 `json:"hits"`
	Misses int64 `json:"misses"`
	// Entries is the number of cache entries visible after this analysis.
	Entries int `json:"entries"`
	// PlanHits and PlanMisses count complete plan-cache lookups.
	PlanHits   int64 `json:"plan_hits,omitempty"`
	PlanMisses int64 `json:"plan_misses,omitempty"`
	// AccessPathHits and AccessPathMisses count leaf access-path lookups.
	AccessPathHits   int64 `json:"access_path_hits,omitempty"`
	AccessPathMisses int64 `json:"access_path_misses,omitempty"`
	// CardinalityHits and CardinalityMisses count row-estimate lookups.
	CardinalityHits   int64 `json:"cardinality_hits,omitempty"`
	CardinalityMisses int64 `json:"cardinality_misses,omitempty"`
	// Version identifies the cache-key schema and model revision.
	Version string `json:"version,omitempty"`
}

// OptimizationTrace exposes optional diagnostic detail about candidate search,
// plan validation, statistics, and cache behavior.
type OptimizationTrace struct {
	// CandidateDesigns records every physical-design scenario retained for trace
	// reporting, including validity and selection state.
	CandidateDesigns []DesignTrace `json:"candidate_designs,omitempty"`
	// BaselinePlan summarizes the current-design internal plan.
	BaselinePlan PlanTrace `json:"baseline_plan"`
	// SelectedPlan summarizes the winning candidate or retained baseline plan.
	SelectedPlan PlanTrace `json:"selected_plan"`
	// RejectedPlans explains why other valid or invalid scenarios did not win.
	RejectedPlans []RejectedPlan `json:"rejected_plans,omitempty"`
	// StatsSources records the statistics evidence used per physical table.
	StatsSources []StatsTrace `json:"stats_sources,omitempty"`
	// Validation mirrors BaselineAlignment with trace-local diagnostics.
	Validation ValidationTrace `json:"validation"`
	// Cache reports optimization-cache activity for this request.
	Cache CacheTrace `json:"cache"`
}

// Suggestion 优化建议
type Suggestion struct {
	ID         string         `json:"id"`
	IssueID    string         `json:"issue_id"`
	Database   string         `json:"database,omitempty"`
	Table      string         `json:"table"`
	Message    string         `json:"message"`
	Basis      string         `json:"basis"`
	Actions    []*SugAction   `json:"actions"` // Action是AND关系
	Reason     string         `json:"reason"`
	Risk       string         `json:"risk"`
	Priority   int            `json:"priority"`
	MessageRef *MessageRef    `json:"message_ref,omitempty"`
	BasisRef   *MessageRef    `json:"basis_ref,omitempty"`
	ReasonRefs []*MessageRef  `json:"reason_refs,omitempty"`
	RiskRef    *MessageRef    `json:"risk_ref,omitempty"`
	Index      *IndexSpec     `json:"index,omitempty"`
	Evidence   *IndexEvidence `json:"evidence,omitempty"`

	// 内部使用，不序列化
	IndexColumns []string               `json:"-"` // 建议索引的列（用于整查询 what-if 物理设计候选）
	HintChanges  []SuggestionHintChange `json:"-"`
	relationKey  relation.Key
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

// RuleResult separates diagnoses from independent design opportunities.
type RuleResult struct {
	Rule          string                     // Name of the producing rule.
	Issues        []*Issue                   // Diagnoses produced by this rule.
	Opportunities []*OptimizationOpportunity `json:"-"`

	// Internal coordination evidence is not serialized and does not change the
	// public issue contract.
	conditionFacts       []conditionFact
	accessAssessments    []accessAssessment
	joinOnFacts          []joinOnFact
	joinAssessments      []joinAccessAssessment
	orderingFacts        []orderingFact
	sortGroupAssessments []sortGroupAssessment
	subqueryFacts        []subqueryFact
}

// OptimizeResult contains discovery facts; BuildPublicReport materializes final
// evaluation-derived findings without mutating these facts. NativeExplain describes
// the database's current plan, while WhatIf compares hypothetical designs in a
// separate internal cost space; their absolute costs are intentionally not
// interchangeable.
type OptimizeResult struct {
	opportunities       []*OptimizationOpportunity
	improvementSeverity analysis.Severity

	RuleSetName string   `json:"rule_set_name,omitempty"`
	RulesUsed   []string `json:"rules_used,omitempty"`
	// Database is the request default database, not a claim that every relation uses it.
	Database string `json:"database,omitempty"`
	// Status reports whether every requested analysis capability completed.
	Status AnalysisStatus `json:"status"`
	// Warnings and Unsupported retain non-fatal structured degradation reasons.
	Warnings    []Diagnostic `json:"warnings,omitempty"`
	Unsupported []Diagnostic `json:"unsupported,omitempty"`
	// SQL is the original statement supplied by the caller.
	SQL string `json:"sql"`
	// Language identifies the language used by the materialized display strings.
	Language string `json:"language,omitempty"`
	// Issues contains stable semantic diagnostics and their candidate actions.
	Issues []*Issue `json:"issues"`
	// NativeExplain separates native MySQL plan facts from internal model costs.
	NativeExplain *NativeExplainBaseline `json:"native_explain,omitempty"`
	// WhatIf is the canonical whole-query comparison in one internal cost space.
	WhatIf *WhatIfEvaluation `json:"what_if,omitempty"`
	// TablesAnalyzed lists distinct physical relations visited during analysis.
	TablesAnalyzed []RelationRef `json:"tables_analyzed"`
	// TableStructures contains server-returned definitions for the physical
	// relations analyzed by this request.
	TableStructures []TableStructure `json:"table_structures,omitempty"`
}

// Sort orders issues and suggestions by stable semantic keys. Severity and
// priority remain the primary keys; ties must not inherit map iteration order.
func (r *OptimizeResult) Sort() {
	sort.SliceStable(r.Issues, func(i, j int) bool {
		left, right := r.Issues[i], r.Issues[j]
		if left == nil || right == nil {
			return left != nil
		}
		if left.Severity != right.Severity {
			return left.Severity > right.Severity
		}
		return issueSortKey(left) < issueSortKey(right)
	})
	for _, issue := range r.Issues {
		if issue == nil {
			continue
		}
		sort.SliceStable(issue.Suggestions, func(i, j int) bool {
			left, right := issue.Suggestions[i], issue.Suggestions[j]
			if left == nil || right == nil {
				return left != nil
			}
			if left.Priority != right.Priority {
				return left.Priority > right.Priority
			}
			return suggestionSortKey(left) < suggestionSortKey(right)
		})
	}
}

func issueSortKey(issue *Issue) string {
	if issue == nil {
		return ""
	}
	return strings.Join([]string{
		string(issue.Source),
		issue.Rule,
		string(issue.Category),
		string(issue.Type),
		issue.LocationSignature(),
	}, "|")
}

func suggestionSortKey(suggestion *Suggestion) string {
	if suggestion == nil {
		return ""
	}
	semantic := *suggestion
	semantic.ID = ""
	semantic.IssueID = ""
	if encoded, err := json.Marshal(&semantic); err == nil {
		return string(encoded)
	}
	// MessageRef arguments should be JSON-compatible, but keep sorting total if
	// a caller constructs a suggestion with an unsupported custom value.
	return strings.Join([]string{
		strings.ToLower(strings.TrimSpace(suggestion.Database)),
		strings.ToLower(strings.TrimSpace(suggestion.Table)),
		suggestion.ActionTypesKey(),
		suggestion.Message,
		suggestion.Basis,
		suggestion.Reason,
		suggestion.Risk,
	}, "|")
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
		opportunities:       mergeOpportunities(a.opportunities, b.opportunities),
		improvementSeverity: a.improvementSeverity,
		SQL:                 a.SQL,
		Language:            firstNonEmpty(a.Language, b.Language),
		Database:            firstNonEmpty(a.Database, b.Database),
		Status:              AnalysisStatusComplete,
		Warnings:            append(append([]Diagnostic(nil), a.Warnings...), b.Warnings...),
		Unsupported:         append(append([]Diagnostic(nil), a.Unsupported...), b.Unsupported...),
		TableStructures:     mergeTableStructures(a.TableStructures, b.TableStructures),
	}
	if a.Status == AnalysisStatusPartial || b.Status == AnalysisStatusPartial {
		result.Status = AnalysisStatusPartial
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

	if a.NativeExplain != nil {
		result.NativeExplain = a.NativeExplain
	} else {
		result.NativeExplain = b.NativeExplain
	}
	if a.WhatIf != nil {
		result.WhatIf = a.WhatIf
	} else {
		result.WhatIf = b.WhatIf
		result.improvementSeverity = b.improvementSeverity
	}

	// 合并 TablesAnalyzed
	tableSet := make(map[RelationRef]bool)
	for _, table := range a.TablesAnalyzed {
		tableSet[table] = true
	}
	for _, table := range b.TablesAnalyzed {
		tableSet[table] = true
	}
	for table := range tableSet {
		result.TablesAnalyzed = append(result.TablesAnalyzed, table)
	}
	sort.Slice(result.TablesAnalyzed, func(i, j int) bool {
		if result.TablesAnalyzed[i].Database != result.TablesAnalyzed[j].Database {
			return result.TablesAnalyzed[i].Database < result.TablesAnalyzed[j].Database
		}
		return result.TablesAnalyzed[i].Table < result.TablesAnalyzed[j].Table
	})

	result.Sort()
	return result
}

func mergeTableStructures(left, right []TableStructure) []TableStructure {
	byRelation := make(map[string]TableStructure, len(left)+len(right))
	for _, structure := range append(append([]TableStructure(nil), left...), right...) {
		key := strings.ToLower(structure.Database) + "|" + strings.ToLower(structure.Table)
		existing, ok := byRelation[key]
		if !ok || (existing.Status != "AVAILABLE" && structure.Status == "AVAILABLE") {
			byRelation[key] = structure
		}
	}
	result := make([]TableStructure, 0, len(byRelation))
	for _, structure := range byRelation {
		result = append(result, structure)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Database != result[j].Database {
			return result[i].Database < result[j].Database
		}
		return result[i].Table < result[j].Table
	})
	return result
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

// RulePolicy configures MySQL rule selection and rule-specific thresholds.
// Cross-database row evidence belongs to analysis.DiagnosticPolicy.
type RulePolicy struct {
	MaxIndexesPerTable        int
	DriverTableRowRatio       float64
	MaxJoinTables             int
	MaxGroupByColumnsNotice   int
	MaxGroupByColumnsWarning  int
	MaxOrderByColumnsNotice   int
	MaxOrderByColumnsWarning  int
	OrderByMaxColumnLength    int64
	MaxNestedSubqueryDepth    int
	MaxSubqueryCount          int
	MaxSQLLength              int
	MaxWhereInItems           int
	MaxLimitCount             int64
	LargeOffsetWarnThreshold  int64
	LargeOffsetErrorThreshold int64
	ForbiddenFunctions        []string
	ExplainThresholds         *ExplainThresholdConfig
	DisabledRules             map[string]bool
	PriorityOverrides         map[IssueType]int
}

// DefaultRulePolicy returns a fresh MySQL rule policy.
func DefaultRulePolicy() *RulePolicy {
	return &RulePolicy{
		MaxIndexesPerTable:        8,
		DriverTableRowRatio:       10,
		MaxJoinTables:             3,
		MaxGroupByColumnsNotice:   3,
		MaxGroupByColumnsWarning:  5,
		MaxOrderByColumnsNotice:   3,
		MaxOrderByColumnsWarning:  5,
		OrderByMaxColumnLength:    255,
		MaxNestedSubqueryDepth:    3,
		MaxSubqueryCount:          10,
		MaxSQLLength:              2048,
		MaxWhereInItems:           20,
		MaxLimitCount:             10000,
		LargeOffsetWarnThreshold:  50000,
		LargeOffsetErrorThreshold: 500000,
		ExplainThresholds:         DefaultExplainThresholdConfig(),
		DisabledRules: map[string]bool{
			"join.driver_table": true,
		},
		PriorityOverrides: make(map[IssueType]int),
	}
}

// Clone returns a defensive deep copy of the rule policy.
func (policy RulePolicy) Clone() RulePolicy {
	clone := policy
	clone.ForbiddenFunctions = append([]string(nil), policy.ForbiddenFunctions...)
	if policy.ExplainThresholds != nil {
		explain := *policy.ExplainThresholds
		clone.ExplainThresholds = &explain
	}
	clone.DisabledRules = make(map[string]bool, len(policy.DisabledRules))
	for name, disabled := range policy.DisabledRules {
		clone.DisabledRules[name] = disabled
	}
	clone.PriorityOverrides = make(map[IssueType]int, len(policy.PriorityOverrides))
	for issueType, priority := range policy.PriorityOverrides {
		clone.PriorityOverrides[issueType] = priority
	}
	return clone
}

// Validate checks explicitly configured values. Zero means unspecified.
func (policy RulePolicy) Validate() error {
	if policy.MaxIndexesPerTable < 0 || policy.MaxJoinTables < 0 || policy.MaxGroupByColumnsNotice < 0 ||
		policy.MaxGroupByColumnsWarning < 0 || policy.MaxOrderByColumnsNotice < 0 ||
		policy.MaxOrderByColumnsWarning < 0 || policy.OrderByMaxColumnLength < 0 ||
		policy.MaxNestedSubqueryDepth < 0 || policy.MaxSubqueryCount < 0 || policy.MaxSQLLength < 0 ||
		policy.MaxWhereInItems < 0 || policy.MaxLimitCount < 0 || policy.LargeOffsetWarnThreshold < 0 ||
		policy.LargeOffsetErrorThreshold < 0 || policy.DriverTableRowRatio < 0 {
		return fmt.Errorf("MySQL rule thresholds must not be negative")
	}
	if policy.MaxGroupByColumnsWarning > 0 && policy.MaxGroupByColumnsNotice > policy.MaxGroupByColumnsWarning {
		return fmt.Errorf("GROUP BY notice threshold must not exceed warning threshold")
	}
	if policy.MaxOrderByColumnsWarning > 0 && policy.MaxOrderByColumnsNotice > policy.MaxOrderByColumnsWarning {
		return fmt.Errorf("ORDER BY notice threshold must not exceed warning threshold")
	}
	if policy.LargeOffsetErrorThreshold > 0 && policy.LargeOffsetWarnThreshold > policy.LargeOffsetErrorThreshold {
		return fmt.Errorf("OFFSET warning threshold must not exceed error threshold")
	}
	if config := policy.ExplainThresholds; config != nil {
		if config.RowsMax < 0 || config.FilterMaxRows < 0 || config.FilterMinRatio < 0 || config.FilterMinRatio > 100 {
			return fmt.Errorf("invalid MySQL EXPLAIN thresholds")
		}
	}
	for name := range policy.DisabledRules {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("disabled rule name must not be empty")
		}
	}
	for issueType, priority := range policy.PriorityOverrides {
		if strings.TrimSpace(string(issueType)) == "" || priority < 1 || priority > 10 {
			return fmt.Errorf("priority override %q must be within [1,10]", issueType)
		}
	}
	return nil
}

// Resolve validates, fills defaults, and returns a frozen-ready copy.
func (policy RulePolicy) Resolve() (RulePolicy, error) {
	if err := policy.Validate(); err != nil {
		return RulePolicy{}, err
	}
	resolved := policy.Clone()
	defaults := DefaultRulePolicy()
	if resolved.MaxIndexesPerTable == 0 {
		resolved.MaxIndexesPerTable = defaults.MaxIndexesPerTable
	}
	if resolved.DriverTableRowRatio == 0 {
		resolved.DriverTableRowRatio = defaults.DriverTableRowRatio
	}
	if resolved.MaxJoinTables == 0 {
		resolved.MaxJoinTables = defaults.MaxJoinTables
	}
	if resolved.MaxGroupByColumnsNotice == 0 {
		resolved.MaxGroupByColumnsNotice = defaults.MaxGroupByColumnsNotice
	}
	if resolved.MaxGroupByColumnsWarning == 0 {
		resolved.MaxGroupByColumnsWarning = defaults.MaxGroupByColumnsWarning
	}
	if resolved.MaxOrderByColumnsNotice == 0 {
		resolved.MaxOrderByColumnsNotice = defaults.MaxOrderByColumnsNotice
	}
	if resolved.MaxOrderByColumnsWarning == 0 {
		resolved.MaxOrderByColumnsWarning = defaults.MaxOrderByColumnsWarning
	}
	if resolved.OrderByMaxColumnLength == 0 {
		resolved.OrderByMaxColumnLength = defaults.OrderByMaxColumnLength
	}
	if resolved.MaxNestedSubqueryDepth == 0 {
		resolved.MaxNestedSubqueryDepth = defaults.MaxNestedSubqueryDepth
	}
	if resolved.MaxSubqueryCount == 0 {
		resolved.MaxSubqueryCount = defaults.MaxSubqueryCount
	}
	if resolved.MaxSQLLength == 0 {
		resolved.MaxSQLLength = defaults.MaxSQLLength
	}
	if resolved.MaxWhereInItems == 0 {
		resolved.MaxWhereInItems = defaults.MaxWhereInItems
	}
	if resolved.MaxLimitCount == 0 {
		resolved.MaxLimitCount = defaults.MaxLimitCount
	}
	if resolved.LargeOffsetWarnThreshold == 0 {
		resolved.LargeOffsetWarnThreshold = defaults.LargeOffsetWarnThreshold
	}
	if resolved.LargeOffsetErrorThreshold == 0 {
		resolved.LargeOffsetErrorThreshold = defaults.LargeOffsetErrorThreshold
	}
	if resolved.ExplainThresholds == nil {
		resolved.ExplainThresholds = DefaultExplainThresholdConfig()
	}
	for name, disabled := range defaults.DisabledRules {
		if _, configured := resolved.DisabledRules[name]; !configured {
			resolved.DisabledRules[name] = disabled
		}
	}
	return resolved, nil
}

// OptimizationConfig configures candidate generation, cost comparison,
// search-space limits, and optimization tracing.
type OptimizationConfig struct {
	MaxIndexColumns             int     // 建议索引最大列数，默认 5
	MinImprovementPercent       float64 // 最小提升百分比，默认 5.26
	MinColumnSelectivity        float64 // Deprecated: parsed for compatibility; no longer gates candidate admission.
	MaxNewIndexesPerTable       int     // 每表最多推荐新索引数，默认 3
	MaxGlobalCandidates         int     // 全局成本穷举的候选索引上限，默认 8
	MaxGlobalDesigns            int     // 全局成本穷举的 Physical Design 上限，默认 4096
	EnableOptimizationTrace     bool    // 输出候选设计、拒绝方案、统计来源、基线校验和缓存 trace
	MaxOptimizationTraceEntries int     // trace 中最多保留的候选设计数，默认 128
}

// AgentConfig is the optimizer policy shape consumed by the MySQL adapter.
type AgentConfig struct {
	DiagnosticPolicy   analysis.DiagnosticPolicy
	RulePolicy         RulePolicy
	OptimizationConfig OptimizationConfig
}

// DefaultAgentConfig returns a fresh optimizer policy snapshot.
func DefaultAgentConfig() *AgentConfig {
	return &AgentConfig{
		DiagnosticPolicy:   analysis.DefaultDiagnosticPolicy(),
		RulePolicy:         DefaultRulePolicy().Clone(),
		OptimizationConfig: *DefaultOptimizationConfig(),
	}
}

// DefaultOptimizationConfig 返回默认配置
func DefaultOptimizationConfig() *OptimizationConfig {
	return &OptimizationConfig{
		MaxIndexColumns:             5,
		MinImprovementPercent:       5.26,
		MinColumnSelectivity:        0.05,
		MaxNewIndexesPerTable:       3,
		MaxGlobalCandidates:         8,
		MaxGlobalDesigns:            4096,
		MaxOptimizationTraceEntries: 128,
	}
}

// Clone returns an independent optimization configuration.
func (config OptimizationConfig) Clone() OptimizationConfig { return config }

// Validate checks explicitly configured optimization values. Zero means unspecified.
func (config OptimizationConfig) Validate() error {
	if config.MaxIndexColumns < 0 || config.MinImprovementPercent < 0 || config.MinColumnSelectivity < 0 ||
		config.MinColumnSelectivity > 1 || config.MaxNewIndexesPerTable < 0 || config.MaxGlobalCandidates < 0 ||
		config.MaxGlobalDesigns < 0 || config.MaxOptimizationTraceEntries < 0 {
		return fmt.Errorf("invalid MySQL optimization configuration")
	}
	return nil
}

// Resolve validates and fills zero values from the optimization defaults.
func (config OptimizationConfig) Resolve() (OptimizationConfig, error) {
	if err := config.Validate(); err != nil {
		return OptimizationConfig{}, err
	}
	resolved := config
	defaults := DefaultOptimizationConfig()
	if resolved.MaxIndexColumns == 0 {
		resolved.MaxIndexColumns = defaults.MaxIndexColumns
	}
	if resolved.MinImprovementPercent == 0 {
		resolved.MinImprovementPercent = defaults.MinImprovementPercent
	}
	// Preserve historical decoding/default resolution for the deprecated field.
	// No resolved value of this field gates candidate admission.
	if resolved.MinColumnSelectivity == 0 && optimizationConfigUnspecified(config) {
		resolved.MinColumnSelectivity = defaults.MinColumnSelectivity
	}
	if resolved.MaxNewIndexesPerTable == 0 {
		resolved.MaxNewIndexesPerTable = defaults.MaxNewIndexesPerTable
	}
	if resolved.MaxGlobalCandidates == 0 {
		resolved.MaxGlobalCandidates = defaults.MaxGlobalCandidates
	}
	if resolved.MaxGlobalDesigns == 0 {
		resolved.MaxGlobalDesigns = defaults.MaxGlobalDesigns
	}
	if resolved.MaxOptimizationTraceEntries == 0 {
		resolved.MaxOptimizationTraceEntries = defaults.MaxOptimizationTraceEntries
	}
	return resolved, nil
}

func optimizationConfigUnspecified(config OptimizationConfig) bool {
	return config.MaxIndexColumns == 0 && config.MinImprovementPercent == 0 &&
		config.MaxNewIndexesPerTable == 0 && config.MaxGlobalCandidates == 0 &&
		config.MaxGlobalDesigns == 0 && config.MaxOptimizationTraceEntries == 0
}
