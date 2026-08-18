package optimizer

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/nicksnyder/go-i18n/v2/i18n"

	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	coreaction "git.imgo.tv/ft/sql-gunyu/pkg/internal/core/action"
	coreresource "git.imgo.tv/ft/sql-gunyu/pkg/internal/core/resource"
	sqlfacts "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/facts"
	sqlmeta "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/meta"
	sqlplan "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/plan"
)

const (
	ruleSeqScanLargeTable         = "pg.seq_scan_large_table"
	ruleSortLargeRows             = "pg.sort_large_rows"
	ruleExternalSortSpill         = "pg.external_sort_spill"
	ruleHashSpill                 = "pg.hash_spill"
	ruleHashAggregateLarge        = "pg.hash_aggregate_large"
	ruleMaterializeLargeRows      = "pg.materialize_large_rows"
	ruleWindowSortLarge           = "pg.window_sort_large"
	rulePartitionPruningMissed    = "pg.partition_pruning_missed"
	ruleNestedLoopInnerLargeScan  = "pg.nested_loop_inner_large_scan"
	ruleHashJoinBuildSideLarge    = "pg.hash_join_build_side_large"
	ruleJoinRowEstimationSkew     = "pg.join_row_estimation_skew"
	ruleJoinMissingIndex          = "pg.join_missing_index"
	ruleJoinColumnTypeMismatch    = "pg.join_column_type_mismatch"
	ruleFilterAfterIndexScan      = "pg.filter_after_index_scan"
	ruleBitmapHeapScanHeavy       = "pg.bitmap_heap_scan_heavy"
	ruleInsertAutoIncrement       = "insert_autoincrement"
	ruleOrderByColumnLength       = "orderby_column_length"
	ruleWhereIndexInvalidOp       = "pg.where_index_invalid_op"
	ruleWhereCheckHasIndex        = "pg.where_check_has_index"
	ruleWhereCheckIndexValType    = "pg.where_check_index_val_type"
	ruleWhereCombineIndexLeftmost = "pg.where_combine_index_leftmost"
	ruleIndexPoorSelectivity      = "pg.index_poor_selectivity"
	ruleIndexImplicitConversion   = "pg.index_implicit_conversion"
	ruleExpressionIndexCandidate  = "pg.expression_index_candidate"
	rulePartialIndexCandidate     = "pg.partial_index_candidate"
	ruleTrgmLikeCandidate         = "pg.trgm_like_candidate"
	ruleJSONBGINCandidate         = "pg.jsonb_gin_candidate"
	ruleCollationMismatch         = "pg.collation_mismatch"
	ruleStaleStatistics           = "pg.stale_statistics"
	ruleCTERecursiveNoLimit       = "cte.recursive_no_limit"
	ruleCTEScanLargeRows          = "pg.cte_scan_large_rows"
	ruleCTEMaterializedSingleRef  = "pg.cte_materialized_single_ref"
	ruleCorrelatedSubplanLoops    = "pg.correlated_subplan_loops"
	ruleSubqueryNotInNull         = "subquery_not_in_null"
)

type dynamicContext struct {
	input    string
	language string
	catalog  *sqli18n.Catalog
	facts    *sqlfacts.StatementFacts
	plan     *sqlplan.PlanNode
	config   *OptimizeConfig
	tables   *tableCatalog
}

func (o *Optimizer) pgConfig() *OptimizeConfig {
	config := DefaultOptimizeConfig()
	if o != nil && o.config != nil {
		config = o.config
	}
	if config.LargeTableRows <= 0 {
		config.LargeTableRows = 10000
	}
	if config.LargeSortRows <= 0 {
		config.LargeSortRows = 10000
	}
	if config.IndexScanFilterRows <= 0 {
		config.IndexScanFilterRows = 1000
	}
	if config.BitmapHeapScanRows <= 0 {
		config.BitmapHeapScanRows = 10000
	}
	return config
}

func (ctx *dynamicContext) ruleEnabled(name string) bool {
	if ctx == nil || ctx.config == nil || len(ctx.config.DisabledRules) == 0 {
		return true
	}
	if ctx.config.DisabledRules[name] {
		return false
	}
	if strings.HasPrefix(name, "pg.") && ctx.config.DisabledRules[strings.TrimPrefix(name, "pg.")] {
		return false
	}
	return true
}

func (ctx *dynamicContext) severity(rule string, fallback Severity) Severity {
	if ctx == nil || ctx.config == nil || ctx.config.RuleConfig == nil {
		return fallback
	}
	overrides := ctx.config.RuleConfig.SeverityOverrides
	if len(overrides) == 0 {
		return fallback
	}
	for _, key := range dynamicRuleKeys(rule) {
		if severity, ok := overrides[key]; ok {
			return severity
		}
	}
	return fallback
}

func dynamicRuleKeys(rule string) []string {
	keys := []string{rule}
	if strings.HasPrefix(rule, "pg.") {
		keys = append(keys, strings.TrimPrefix(rule, "pg."))
	}
	switch rule {
	case ruleSeqScanLargeTable:
		keys = append(keys, "table_index.full_scan", "TABLE_INDEX_FULL_SCAN", "join.full_scan", "JOIN_FULL_SCAN")
	case ruleSortLargeRows, ruleExternalSortSpill:
		keys = append(keys, "sort_group", "sort_group.filesort", "GROUP_ORDER_FILESORT")
	case ruleHashSpill, ruleHashAggregateLarge, ruleMaterializeLargeRows:
		keys = append(keys, "sort_group", "sort_group.temp_table", "GROUP_ORDER_TEMP_TABLE")
	case ruleWindowSortLarge:
		keys = append(keys, "window_sort_large", "sort_group", "sort_group.filesort")
	case rulePartitionPruningMissed:
		keys = append(keys, "partition_pruning_missed", "table_index.full_scan", "TABLE_INDEX_FULL_SCAN")
	case ruleNestedLoopInnerLargeScan:
		keys = append(keys, "nested_loop_inner_large_scan", "join", "join.full_scan", "JOIN_FULL_SCAN")
	case ruleHashJoinBuildSideLarge:
		keys = append(keys, "hash_join_build_side_large", "join", "join.buffer", "JOIN_BUFFER")
	case ruleJoinRowEstimationSkew:
		keys = append(keys, "join_row_estimation_skew", "join", "stale_statistics")
	case ruleJoinMissingIndex:
		keys = append(keys, "join_missing_index", "join_static.on_not_index", "join.no_index", "JOIN_NO_INDEX")
	case ruleInsertAutoIncrement:
		keys = append(keys, "dml.insert_autoincrement", "INSERT_AUTOINCREMENT")
	case ruleOrderByColumnLength:
		keys = append(keys, "groupby_orderby.orderby_column_length", "ORDERBY_COLUMN_LENGTH")
	case ruleJoinColumnTypeMismatch:
		keys = append(keys, "join_column_type_mismatch", "join_static.on_col_type", "JOIN_ON_COL_TYPE_MISMATCH")
	case ruleWhereIndexInvalidOp:
		keys = append(keys, "where_index_invalid_op", "where_audit.index_invalid_op", "WHERE_INDEX_INVALID_OP")
	case ruleWhereCheckHasIndex:
		keys = append(keys, "where_check_has_index", "where_audit.check_has_index", "WHERE_CHECK_HAS_INDEX")
	case ruleWhereCheckIndexValType:
		keys = append(keys, "where_check_index_val_type", "where_audit.check_index_val_type", "WHERE_CHECK_INDEX_VAL_TYPE")
	case ruleWhereCombineIndexLeftmost:
		keys = append(keys, "where_combine_index_leftmost", "where_audit.combine_index_leftmost", "WHERE_COMBINE_INDEX_LEFTMOST")
	case ruleIndexPoorSelectivity:
		keys = append(keys, "index_poor_selectivity", "table_index.poor_selectivity", "TABLE_INDEX_POOR_SELECTIVITY")
	case ruleIndexImplicitConversion:
		keys = append(keys, "index_implicit_conversion", "table_index.implicit_conversion", "TABLE_INDEX_IMPLICIT_CONVERSION")
	case ruleExpressionIndexCandidate:
		keys = append(keys, "expression_index_candidate", "where_audit.op_on_column", "WHERE_OP_ON_COLUMN")
	case rulePartialIndexCandidate:
		keys = append(keys, "partial_index_candidate", "table_index", "where_audit.check_has_index")
	case ruleTrgmLikeCandidate:
		keys = append(keys, "trgm_like_candidate", "where_audit.like_fuzzy_match", "WHERE_LIKE_FUZZY_MATCH")
	case ruleJSONBGINCandidate:
		keys = append(keys, "jsonb_gin_candidate", "table_index")
	case ruleCollationMismatch:
		keys = append(keys, "collation_mismatch", "join_static.on_col_type", "JOIN_ON_COL_TYPE_MISMATCH")
	case ruleStaleStatistics:
		keys = append(keys, "stale_statistics", "table_index", "join_row_estimation_skew")
	case ruleCTERecursiveNoLimit:
		keys = append(keys, "cte", "CTE_RECURSIVE_NO_LIMIT")
	case ruleCTEScanLargeRows:
		keys = append(keys, "cte_scan_large_rows", "cte", "pg.cte_scan_large_rows")
	case ruleCTEMaterializedSingleRef:
		keys = append(keys, "cte_materialized_single_ref", "cte", "pg.cte_materialized_single_ref")
	case ruleCorrelatedSubplanLoops:
		keys = append(keys, "correlated_subplan_loops", "subquery", "subquery.dependent", "DEPENDENT_SUBQUERY")
	case ruleSubqueryNotInNull:
		keys = append(keys, "subquery", "subquery.not_in_null", "SUBQUERY_NOT_IN_NULL", "NOT_IN_NULL")
	}
	return keys
}

func (ctx *dynamicContext) localize(msg *i18n.Message, args map[string]any) string {
	if ctx == nil {
		return msg.Other
	}
	return sqli18n.LocalizeWithCatalog(ctx.catalog, ctx.language, msg, args)
}

func (ctx *dynamicContext) checkSeqScanLargeTable() []*Issue {
	if ctx == nil || ctx.plan == nil {
		return nil
	}
	var issues []*Issue
	joinContext := ctx.hasJoinContext()
	for i, node := range ctx.plan.FindNodesByType("Seq Scan") {
		table := ctx.tables.byPlanRelation(node.Relation, node.Alias)
		tableRows := tableRows(table)
		if node.PlanRows < ctx.config.LargeTableRows && tableRows < ctx.config.LargeTableRows {
			continue
		}
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d", ruleSeqScanLargeTable, i+1),
			Rule:     ruleSeqScanLargeTable,
			Source:   IssueSourcePlan,
			Category: IssueCategoryPerformance,
			Type:     ruleSeqScanLargeTable,
			Severity: ctx.severity(ruleSeqScanLargeTable, SeverityWarning),
			Resource: tableResource(table, node.Relation),
			Message:  ctx.localize(pgSeqScanLargeTableMessage, nil),
			Detail:   ctx.localize(pgSeqScanLargeTableDetail, nil),
			Evidence: map[string]any{
				"node_type":    node.NodeType,
				"relation":     node.Relation,
				"alias":        node.Alias,
				"plan_rows":    node.PlanRows,
				"table_rows":   tableRows,
				"filter":       node.Filter,
				"join_context": joinContext,
			},
		}
		if node.Filter != "" || ctx.facts != nil && ctx.facts.HasWhere {
			issue.Suggestions = append(issue.Suggestions, ctx.indexSuggestionsForColumns(ruleSeqScanLargeTable, table, ctx.whereColumnsForTable(table, node.Relation, node.Alias), 8)...)
		}
		issues = append(issues, issue)
	}
	return issues
}

func (ctx *dynamicContext) hasJoinContext() bool {
	if ctx == nil {
		return false
	}
	if ctx.facts != nil && len(ctx.facts.Joins) > 0 {
		return true
	}
	if ctx.plan == nil {
		return false
	}
	found := false
	ctx.plan.Walk(func(node *sqlplan.PlanNode) {
		if found || node == nil {
			return
		}
		nodeType := strings.ToLower(strings.TrimSpace(node.NodeType))
		switch nodeType {
		case "nested loop", "hash join", "merge join":
			found = true
		default:
			found = strings.Contains(nodeType, " join")
		}
	})
	return found
}

func (ctx *dynamicContext) checkSortLargeRows() []*Issue {
	if ctx == nil || ctx.plan == nil {
		return nil
	}
	var issues []*Issue
	for i, node := range ctx.plan.FindNodesByType("Sort") {
		if node.PlanRows < ctx.config.LargeSortRows {
			continue
		}
		table := ctx.primaryTable()
		columns := ctx.orderColumnsForTable(table)
		if len(columns) == 0 {
			columns = columnsFromPlanKeys(node.SortKeys)
		}
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d", ruleSortLargeRows, i+1),
			Rule:     ruleSortLargeRows,
			Source:   IssueSourcePlan,
			Category: IssueCategoryPerformance,
			Type:     ruleSortLargeRows,
			Severity: ctx.severity(ruleSortLargeRows, SeverityWarning),
			Resource: tableResource(table, ""),
			Message:  ctx.localize(pgSortLargeRowsMessage, nil),
			Detail:   ctx.localize(pgSortLargeRowsDetail, nil),
			Evidence: map[string]any{
				"node_type": node.NodeType,
				"plan_rows": node.PlanRows,
				"sort_keys": node.SortKeys,
			},
		}
		if len(columns) > 0 {
			indexColumns := append([]string(nil), ctx.leadingWhereColumnsForTable(table)...)
			indexColumns = append(indexColumns, columns...)
			issue.Suggestions = append(issue.Suggestions, ctx.indexSuggestionsForColumns(ruleSortLargeRows, table, uniqueNonEmpty(indexColumns), 7)...)
		}
		issues = append(issues, issue)
	}
	return issues
}

func (ctx *dynamicContext) checkExternalSortSpill() []*Issue {
	if ctx == nil || ctx.plan == nil {
		return nil
	}
	var issues []*Issue
	for i, node := range ctx.plan.FindNodesByType("Sort") {
		sortMethod := rawString(node.Raw, "Sort Method")
		sortSpaceType := rawString(node.Raw, "Sort Space Type")
		sortSpaceUsed := rawInt64(node.Raw, "Sort Space Used")
		tempRead, tempWritten := planTempBlocks(node)
		spilled := strings.Contains(strings.ToLower(sortMethod), "external") ||
			strings.EqualFold(sortSpaceType, "Disk") ||
			sortSpaceUsed > 0 && strings.EqualFold(sortSpaceType, "Disk") ||
			tempRead > 0 || tempWritten > 0
		if !spilled {
			continue
		}
		table := ctx.primaryTable()
		columns := ctx.orderColumnsForTable(table)
		if len(columns) == 0 {
			columns = ctx.groupColumnsForTable(table)
		}
		if len(columns) == 0 {
			columns = columnsFromPlanKeys(node.SortKeys)
		}
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d", ruleExternalSortSpill, i+1),
			Rule:     ruleExternalSortSpill,
			Source:   IssueSourcePlan,
			Category: IssueCategoryPerformance,
			Type:     ruleExternalSortSpill,
			Severity: ctx.severity(ruleExternalSortSpill, SeverityWarning),
			Resource: tableResource(table, ""),
			Message:  ctx.localize(pgExternalSortSpillMessage, nil),
			Detail:   ctx.localize(pgExternalSortSpillDetail, nil),
			Evidence: map[string]any{
				"node_type":         node.NodeType,
				"plan_rows":         node.PlanRows,
				"plan_width":        node.PlanWidth,
				"sort_keys":         node.SortKeys,
				"sort_method":       sortMethod,
				"sort_space_type":   sortSpaceType,
				"sort_space_used":   sortSpaceUsed,
				"temp_read_blocks":  tempRead,
				"temp_write_blocks": tempWritten,
			},
		}
		if len(columns) > 0 {
			indexColumns := append([]string(nil), ctx.leadingWhereColumnsForTable(table)...)
			indexColumns = append(indexColumns, columns...)
			issue.Suggestions = append(issue.Suggestions, ctx.indexSuggestionsForColumns(ruleExternalSortSpill, table, uniqueNonEmpty(indexColumns), 8)...)
		}
		issues = append(issues, issue)
	}
	return issues
}

func (ctx *dynamicContext) checkHashSpill() []*Issue {
	if ctx == nil || ctx.plan == nil {
		return nil
	}
	var issues []*Issue
	var idx int
	ctx.plan.Walk(func(node *sqlplan.PlanNode) {
		if node == nil || !isHashPlanNode(node) {
			return
		}
		batches := rawInt64(node.Raw, "Batches")
		tempRead, tempWritten := planTempBlocks(node)
		if batches <= 1 && tempRead == 0 && tempWritten == 0 {
			return
		}
		idx++
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d", ruleHashSpill, idx),
			Rule:     ruleHashSpill,
			Source:   IssueSourcePlan,
			Category: IssueCategoryPerformance,
			Type:     ruleHashSpill,
			Severity: ctx.severity(ruleHashSpill, SeverityWarning),
			Resource: tableResource(ctx.primaryTable(), ""),
			Message:  ctx.localize(pgHashSpillMessage, nil),
			Detail:   ctx.localize(pgHashSpillDetail, nil),
			Evidence: map[string]any{
				"node_type":         node.NodeType,
				"plan_rows":         node.PlanRows,
				"plan_width":        node.PlanWidth,
				"batches":           batches,
				"temp_read_blocks":  tempRead,
				"temp_write_blocks": tempWritten,
			},
		}
		if hashCond := rawString(node.Raw, "Hash Cond"); hashCond != "" {
			issue.Evidence["hash_cond"] = hashCond
		}
		issues = append(issues, issue)
	})
	return issues
}

func (ctx *dynamicContext) checkHashAggregateLarge() []*Issue {
	if ctx == nil || ctx.plan == nil {
		return nil
	}
	var issues []*Issue
	var idx int
	ctx.plan.Walk(func(node *sqlplan.PlanNode) {
		if node == nil || !isHashAggregateNode(node) {
			return
		}
		tempRead, tempWritten := planTempBlocks(node)
		spilled := rawInt64(node.Raw, "Batches") > 1 || tempRead > 0 || tempWritten > 0
		largeRows := node.PlanRows >= ctx.config.LargeSortRows
		largeWidth := node.PlanRows > 0 && node.PlanWidth > 0 && node.PlanRows*node.PlanWidth >= ctx.config.LargeSortRows*128
		if !spilled && !largeRows && !largeWidth {
			return
		}
		idx++
		severity := SeverityNotice
		if spilled {
			severity = SeverityWarning
		}
		table := ctx.primaryTable()
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d", ruleHashAggregateLarge, idx),
			Rule:     ruleHashAggregateLarge,
			Source:   IssueSourcePlan,
			Category: IssueCategoryPerformance,
			Type:     ruleHashAggregateLarge,
			Severity: ctx.severity(ruleHashAggregateLarge, severity),
			Resource: tableResource(table, ""),
			Message:  ctx.localize(pgHashAggregateLargeMessage, nil),
			Detail:   ctx.localize(pgHashAggregateLargeDetail, nil),
			Evidence: map[string]any{
				"node_type":         node.NodeType,
				"plan_rows":         node.PlanRows,
				"plan_width":        node.PlanWidth,
				"group_keys":        node.GroupKeys,
				"batches":           rawInt64(node.Raw, "Batches"),
				"temp_read_blocks":  tempRead,
				"temp_write_blocks": tempWritten,
			},
		}
		if columns := ctx.groupColumnsForTable(table); len(columns) > 0 {
			indexColumns := append([]string(nil), ctx.leadingWhereColumnsForTable(table)...)
			indexColumns = append(indexColumns, columns...)
			issue.Suggestions = append(issue.Suggestions, ctx.indexSuggestionsForColumns(ruleHashAggregateLarge, table, uniqueNonEmpty(indexColumns), 6)...)
		}
		issues = append(issues, issue)
	})
	return issues
}

func (ctx *dynamicContext) checkMaterializeLargeRows() []*Issue {
	if ctx == nil || ctx.plan == nil {
		return nil
	}
	var issues []*Issue
	for i, node := range ctx.plan.FindNodesByType("Materialize") {
		loops := planActualLoops(node)
		tempRead, tempWritten := planTempBlocks(node)
		repeated := loops > 1
		spilled := tempRead > 0 || tempWritten > 0
		if node.PlanRows < ctx.config.LargeTableRows && node.TotalCost < float64(ctx.config.LargeTableRows) && !repeated && !spilled {
			continue
		}
		severity := SeverityNotice
		if spilled || repeated {
			severity = SeverityWarning
		}
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d", ruleMaterializeLargeRows, i+1),
			Rule:     ruleMaterializeLargeRows,
			Source:   IssueSourcePlan,
			Category: IssueCategoryPerformance,
			Type:     ruleMaterializeLargeRows,
			Severity: ctx.severity(ruleMaterializeLargeRows, severity),
			Resource: tableResource(ctx.primaryTable(), ""),
			Message:  ctx.localize(pgMaterializeLargeRowsMessage, nil),
			Detail:   ctx.localize(pgMaterializeLargeRowsDetail, nil),
			Evidence: map[string]any{
				"node_type":         node.NodeType,
				"plan_rows":         node.PlanRows,
				"plan_width":        node.PlanWidth,
				"total_cost":        node.TotalCost,
				"actual_loops":      loops,
				"temp_read_blocks":  tempRead,
				"temp_write_blocks": tempWritten,
			},
		}
		issues = append(issues, issue)
	}
	return issues
}

func (ctx *dynamicContext) checkWindowSortLarge() []*Issue {
	if ctx == nil || ctx.plan == nil {
		return nil
	}
	var issues []*Issue
	var idx int
	ctx.plan.Walk(func(node *sqlplan.PlanNode) {
		if node == nil || !strings.EqualFold(strings.TrimSpace(node.NodeType), "WindowAgg") {
			return
		}
		sortNode := firstChildByType(node, "Sort")
		inputRows := node.PlanRows
		sortKeys := append([]string(nil), node.SortKeys...)
		tempRead, tempWritten := int64(0), int64(0)
		sortSpilled := false
		if sortNode != nil {
			if sortNode.PlanRows > inputRows {
				inputRows = sortNode.PlanRows
			}
			sortKeys = append(sortKeys, sortNode.SortKeys...)
			tempRead, tempWritten = planTempBlocks(sortNode)
			sortMethod := strings.ToLower(rawString(sortNode.Raw, "Sort Method"))
			sortSpilled = strings.Contains(sortMethod, "external") || tempRead > 0 || tempWritten > 0
		}
		if inputRows < ctx.config.LargeSortRows && !sortSpilled {
			return
		}
		idx++
		table := ctx.primaryTable()
		columns := columnsFromPlanKeys(sortKeys)
		if len(columns) == 0 {
			columns = ctx.orderColumnsForTable(table)
		}
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d", ruleWindowSortLarge, idx),
			Rule:     ruleWindowSortLarge,
			Source:   IssueSourcePlan,
			Category: IssueCategoryPerformance,
			Type:     ruleWindowSortLarge,
			Severity: ctx.severity(ruleWindowSortLarge, SeverityWarning),
			Resource: tableResource(table, ""),
			Message:  ctx.localize(pgWindowSortLargeMessage, nil),
			Detail:   ctx.localize(pgWindowSortLargeDetail, nil),
			Evidence: map[string]any{
				"node_type":         node.NodeType,
				"plan_rows":         node.PlanRows,
				"input_rows":        inputRows,
				"sort_keys":         uniqueNonEmpty(sortKeys),
				"temp_read_blocks":  tempRead,
				"temp_write_blocks": tempWritten,
			},
		}
		if sortNode != nil {
			issue.Evidence["sort_node_rows"] = sortNode.PlanRows
			issue.Evidence["sort_method"] = rawString(sortNode.Raw, "Sort Method")
		}
		if len(columns) > 0 {
			indexColumns := append([]string(nil), ctx.leadingWhereColumnsForTable(table)...)
			indexColumns = append(indexColumns, columns...)
			issue.Suggestions = append(issue.Suggestions, ctx.indexSuggestionsForColumns(ruleWindowSortLarge, table, uniqueNonEmpty(indexColumns), 7)...)
		}
		issues = append(issues, issue)
	})
	return issues
}

func (ctx *dynamicContext) checkPartitionPruningMissed() []*Issue {
	if ctx == nil || ctx.plan == nil {
		return nil
	}
	var issues []*Issue
	var idx int
	ctx.plan.Walk(func(node *sqlplan.PlanNode) {
		if node == nil || !isAppendPlanNode(node) {
			return
		}
		scannedPartitions := countPartitionScanChildren(node)
		threshold := ctx.config.PartitionScanThreshold
		if threshold <= 0 {
			threshold = 8
		}
		subplansRemoved := rawInt64(node.Raw, "Subplans Removed")
		if scannedPartitions < threshold && subplansRemoved > 0 {
			return
		}
		if scannedPartitions < threshold && node.PlanRows < ctx.config.LargeTableRows {
			return
		}
		table := ctx.primaryPartitionedTable()
		if table == nil && !ctx.hasPartitionedPlanChildren(node) {
			return
		}
		idx++
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d", rulePartitionPruningMissed, idx),
			Rule:     rulePartitionPruningMissed,
			Source:   IssueSourcePlan,
			Category: IssueCategoryPerformance,
			Type:     rulePartitionPruningMissed,
			Severity: ctx.severity(rulePartitionPruningMissed, SeverityWarning),
			Resource: tableResource(table, ""),
			Message:  ctx.localize(pgPartitionPruningMissedMessage, nil),
			Detail:   ctx.localize(pgPartitionPruningMissedDetail, nil),
			Evidence: map[string]any{
				"node_type":          node.NodeType,
				"plan_rows":          node.PlanRows,
				"child_plans":        len(node.Children),
				"scanned_partitions": scannedPartitions,
				"subplans_removed":   subplansRemoved,
				"has_where":          ctx.facts != nil && ctx.facts.HasWhere,
			},
		}
		if table != nil {
			issue.Evidence["table"] = table.GetTableName()
			issue.Evidence["table_kind"] = table.Meta.Kind
		}
		for _, child := range node.Children {
			if child != nil && child.Relation != "" {
				issue.Evidence["sample_partition"] = child.Relation
				break
			}
		}
		issues = append(issues, issue)
	})
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) checkNestedLoopInnerLargeScan() []*Issue {
	if ctx == nil || ctx.plan == nil {
		return nil
	}
	var issues []*Issue
	var idx int
	ctx.plan.Walk(func(node *sqlplan.PlanNode) {
		if node == nil || !strings.EqualFold(strings.TrimSpace(node.NodeType), "Nested Loop") || len(node.Children) < 2 {
			return
		}
		inner := node.Children[len(node.Children)-1]
		if inner == nil {
			return
		}
		scan := innerLargeScanCandidate(inner)
		if scan == nil {
			return
		}
		loops := planActualLoops(scan)
		innerRows := estimatedOrActualRows(scan)
		table := ctx.tables.byPlanRelation(scan.Relation, scan.Alias)
		tableRows := tableRows(table)
		largeScan := isLargeNestedLoopInnerScan(scan, tableRows, ctx.config.LargeTableRows)
		highLoops := loops >= nestedLoopHighLoopsThreshold(ctx.config.LargeTableRows)
		repeatedRows := loops > 1 && innerRows > 0 && loops*innerRows >= ctx.config.LargeTableRows
		if !largeScan && !highLoops && !repeatedRows {
			return
		}
		idx++
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d", ruleNestedLoopInnerLargeScan, idx),
			Rule:     ruleNestedLoopInnerLargeScan,
			Source:   IssueSourcePlan,
			Category: IssueCategoryPerformance,
			Type:     ruleNestedLoopInnerLargeScan,
			Severity: ctx.severity(ruleNestedLoopInnerLargeScan, SeverityWarning),
			Resource: tableResource(table, scan.Relation),
			Message:  ctx.localize(pgNestedLoopInnerLargeScanMessage, nil),
			Detail:   ctx.localize(pgNestedLoopInnerLargeScanDetail, nil),
			Evidence: map[string]any{
				"node_type":        node.NodeType,
				"inner_node_type":  scan.NodeType,
				"relation":         scan.Relation,
				"alias":            scan.Alias,
				"plan_rows":        scan.PlanRows,
				"actual_rows":      planActualRows(scan),
				"actual_loops":     loops,
				"table_rows":       tableRows,
				"index_name":       scan.IndexName,
				"index_cond":       scan.IndexCond,
				"filter":           scan.Filter,
				"nested_loop_rows": node.PlanRows,
				"join_cond":        node.JoinCond,
			},
		}
		joinColumns := ctx.joinColumnsForTable(table, scan.Relation, scan.Alias)
		if len(joinColumns) == 0 {
			joinColumns = columnsFromPlanKeys([]string{scan.IndexCond, scan.Filter, node.JoinCond})
		}
		issue.Suggestions = append(issue.Suggestions, ctx.indexSuggestionsForColumns(ruleNestedLoopInnerLargeScan, table, joinColumns, 8)...)
		issues = append(issues, issue)
	})
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) checkHashJoinBuildSideLarge() []*Issue {
	if ctx == nil || ctx.plan == nil {
		return nil
	}
	var issues []*Issue
	var idx int
	ctx.plan.Walk(func(node *sqlplan.PlanNode) {
		if node == nil || !strings.EqualFold(strings.TrimSpace(node.NodeType), "Hash Join") {
			return
		}
		hashNode := firstDirectChildByType(node, "Hash")
		if hashNode == nil {
			return
		}
		buildNode := hashNode
		if len(hashNode.Children) > 0 && hashNode.Children[0] != nil {
			buildNode = hashNode.Children[0]
		}
		buildRows := estimatedOrActualRows(buildNode)
		buildWidth := buildNode.PlanWidth
		if buildWidth <= 0 {
			buildWidth = hashNode.PlanWidth
		}
		buildBytes := buildRows * buildWidth
		tempRead, tempWritten := planTempBlocks(hashNode)
		if tempRead == 0 && tempWritten == 0 {
			tempRead, tempWritten = planTempBlocks(node)
		}
		spilled := rawInt64(hashNode.Raw, "Batches") > 1 || tempRead > 0 || tempWritten > 0
		largeRows := buildRows >= ctx.config.LargeTableRows
		largeWidth := buildBytes >= ctx.config.LargeTableRows*128
		if !spilled && !largeRows && !largeWidth {
			return
		}
		idx++
		table := ctx.tables.byPlanRelation(buildNode.Relation, buildNode.Alias)
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d", ruleHashJoinBuildSideLarge, idx),
			Rule:     ruleHashJoinBuildSideLarge,
			Source:   IssueSourcePlan,
			Category: IssueCategoryPerformance,
			Type:     ruleHashJoinBuildSideLarge,
			Severity: ctx.severity(ruleHashJoinBuildSideLarge, SeverityWarning),
			Resource: tableResource(table, buildNode.Relation),
			Message:  ctx.localize(pgHashJoinBuildSideLargeMessage, nil),
			Detail:   ctx.localize(pgHashJoinBuildSideLargeDetail, nil),
			Evidence: map[string]any{
				"node_type":         node.NodeType,
				"hash_cond":         firstNonEmpty(node.JoinCond, rawString(node.Raw, "Hash Cond")),
				"build_node_type":   buildNode.NodeType,
				"build_relation":    buildNode.Relation,
				"build_alias":       buildNode.Alias,
				"build_plan_rows":   buildNode.PlanRows,
				"build_actual_rows": planActualRows(buildNode),
				"build_plan_width":  buildWidth,
				"build_bytes":       buildBytes,
				"hash_batches":      rawInt64(hashNode.Raw, "Batches"),
				"temp_read_blocks":  tempRead,
				"temp_write_blocks": tempWritten,
				"build_total_cost":  buildNode.TotalCost,
				"build_filter":      buildNode.Filter,
				"build_index_cond":  buildNode.IndexCond,
			},
		}
		filterColumns := ctx.whereColumnsForTable(table, buildNode.Relation, buildNode.Alias)
		issue.Suggestions = append(issue.Suggestions, ctx.indexSuggestionsForColumns(ruleHashJoinBuildSideLarge, table, filterColumns, 7)...)
		issues = append(issues, issue)
	})
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) checkJoinRowEstimationSkew() []*Issue {
	if ctx == nil || ctx.plan == nil {
		return nil
	}
	var issues []*Issue
	var idx int
	ctx.plan.Walk(func(node *sqlplan.PlanNode) {
		if node == nil || !isJoinPlanNode(node) || node.PlanRows <= 0 || !hasRawKey(node.Raw, "Actual Rows") {
			return
		}
		actualRows := planActualRows(node)
		if actualRows <= 0 {
			return
		}
		ratio := float64(actualRows) / float64(node.PlanRows)
		if ratio < 1 {
			ratio = 1 / ratio
		}
		if ratio < 10 {
			return
		}
		idx++
		loops := planActualLoops(node)
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d", ruleJoinRowEstimationSkew, idx),
			Rule:     ruleJoinRowEstimationSkew,
			Source:   IssueSourcePlan,
			Category: IssueCategoryPerformance,
			Type:     ruleJoinRowEstimationSkew,
			Severity: ctx.severity(ruleJoinRowEstimationSkew, SeverityWarning),
			Resource: tableResource(ctx.primaryTable(), ""),
			Message:  ctx.localize(pgJoinRowEstimationSkewMessage, nil),
			Detail:   ctx.localize(pgJoinRowEstimationSkewDetail, nil),
			Evidence: map[string]any{
				"node_type":          node.NodeType,
				"join_cond":          node.JoinCond,
				"plan_rows":          node.PlanRows,
				"actual_rows":        actualRows,
				"actual_loops":       loops,
				"estimation_ratio":   ratio,
				"actual_total_rows":  actualRows * maxInt64(loops, 1),
				"planned_total_rows": node.PlanRows * maxInt64(loops, 1),
			},
		}
		issues = append(issues, issue)
	})
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) checkJoinMissingIndex() []*Issue {
	if ctx == nil || ctx.facts == nil {
		return nil
	}
	var issues []*Issue
	for _, join := range ctx.facts.Joins {
		for _, pair := range join.Columns {
			issues = append(issues, ctx.joinMissingIndexIssue(pair.Left)...)
			issues = append(issues, ctx.joinMissingIndexIssue(pair.Right)...)
		}
		for _, col := range join.UsingCols {
			left := ctx.tables.byFactName(join.LeftTable)
			right := ctx.tables.byFactName(join.RightTable)
			if left != nil {
				issues = append(issues, ctx.joinMissingIndexIssue(sqlfacts.ColumnRef{Table: left.GetTableName(), Name: col.Name})...)
			}
			if right != nil {
				issues = append(issues, ctx.joinMissingIndexIssue(sqlfacts.ColumnRef{Table: right.GetTableName(), Name: col.Name})...)
			}
		}
	}
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) joinMissingIndexIssue(col sqlfacts.ColumnRef) []*Issue {
	if col.Name == "" {
		return nil
	}
	table := ctx.tables.byColumnRef(col)
	if table == nil || table.HasBtreeIndexOnColumn(col.Name) {
		return nil
	}
	issue := &Issue{
		ID:       fmt.Sprintf("%s.%s.%s", ruleJoinMissingIndex, cleanIdent(table.GetTableName()), cleanIdent(col.Name)),
		Rule:     ruleJoinMissingIndex,
		Source:   IssueSourceMetadata,
		Category: IssueCategoryPerformance,
		Type:     ruleJoinMissingIndex,
		Severity: ctx.severity(ruleJoinMissingIndex, SeverityWarning),
		Resource: tableResource(table, ""),
		Message:  ctx.localize(pgJoinMissingIndexMessage, nil),
		Detail:   ctx.localize(pgJoinMissingIndexDetail, nil),
		Evidence: map[string]any{
			"table":  table.GetTableName(),
			"column": col.Name,
		},
		Suggestions: ctx.indexSuggestionsForColumns(ruleJoinMissingIndex, table, []string{col.Name}, 9),
	}
	return []*Issue{issue}
}

func (ctx *dynamicContext) checkJoinColumnTypeMismatch() []*Issue {
	if ctx == nil || ctx.facts == nil || ctx.tables == nil {
		return nil
	}
	var issues []*Issue
	for joinIndex, join := range ctx.facts.Joins {
		for pairIndex, pair := range join.Columns {
			issues = append(issues, ctx.joinColumnTypeMismatchIssue(joinIndex, pairIndex, pair)...)
		}
		for usingIndex, col := range join.UsingCols {
			left := ctx.tables.byFactName(join.LeftTable)
			right := ctx.tables.byFactName(join.RightTable)
			if left == nil || right == nil {
				continue
			}
			pair := sqlfacts.JoinColumnPair{
				Left:  sqlfacts.ColumnRef{Table: left.GetTableName(), Name: col.Name},
				Right: sqlfacts.ColumnRef{Table: right.GetTableName(), Name: col.Name},
			}
			issues = append(issues, ctx.joinColumnTypeMismatchIssue(joinIndex, usingIndex, pair)...)
		}
	}
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) joinColumnTypeMismatchIssue(joinIndex, pairIndex int, pair sqlfacts.JoinColumnPair) []*Issue {
	leftTable := ctx.tables.byColumnRef(pair.Left)
	rightTable := ctx.tables.byColumnRef(pair.Right)
	if leftTable == nil || rightTable == nil || pair.Left.Name == "" || pair.Right.Name == "" {
		return nil
	}
	leftCol := leftTable.GetColumn(pair.Left.Name)
	rightCol := rightTable.GetColumn(pair.Right.Name)
	if leftCol == nil || rightCol == nil {
		return nil
	}
	leftType := canonicalPostgresType(leftCol.DataType)
	rightType := canonicalPostgresType(rightCol.DataType)
	if leftType == "" || rightType == "" || leftType == rightType {
		return nil
	}
	leftName := leftTable.GetTableName() + "." + leftCol.Name
	rightName := rightTable.GetTableName() + "." + rightCol.Name
	return []*Issue{{
		ID:       fmt.Sprintf("%s.%d.%d.%s.%s", ruleJoinColumnTypeMismatch, joinIndex+1, pairIndex+1, cleanIdent(leftName), cleanIdent(rightName)),
		Rule:     ruleJoinColumnTypeMismatch,
		Source:   IssueSourceMetadata,
		Category: IssueCategoryPerformance,
		Type:     ruleJoinColumnTypeMismatch,
		Severity: ctx.severity(ruleJoinColumnTypeMismatch, SeverityWarning),
		Resource: tableResource(leftTable, ""),
		Message: ctx.localize(pgJoinColumnTypeMismatchMessage, map[string]any{
			"LeftColumn":  leftName,
			"RightColumn": rightName,
		}),
		Detail: ctx.localize(pgJoinColumnTypeMismatchDetail, nil),
		Evidence: map[string]any{
			"left_table":   leftTable.GetTableName(),
			"left_column":  leftCol.Name,
			"left_type":    leftCol.DataType,
			"right_table":  rightTable.GetTableName(),
			"right_column": rightCol.Name,
			"right_type":   rightCol.DataType,
		},
	}}
}

func (ctx *dynamicContext) checkFilterAfterIndexScan() []*Issue {
	if ctx == nil || ctx.plan == nil {
		return nil
	}
	var issues []*Issue
	nodes := append(ctx.plan.FindNodesByType("Index Scan"), ctx.plan.FindNodesByType("Index Only Scan")...)
	for i, node := range nodes {
		rowsRemoved := rawInt64(node.Raw, "Rows Removed by Filter")
		if node.Filter == "" || (node.PlanRows < ctx.config.IndexScanFilterRows && rowsRemoved < ctx.config.IndexScanFilterRows) {
			continue
		}
		table := ctx.tables.byPlanRelation(node.Relation, node.Alias)
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d", ruleFilterAfterIndexScan, i+1),
			Rule:     ruleFilterAfterIndexScan,
			Source:   IssueSourcePlan,
			Category: IssueCategoryPerformance,
			Type:     ruleFilterAfterIndexScan,
			Severity: ctx.severity(ruleFilterAfterIndexScan, SeverityNotice),
			Resource: tableResource(table, node.Relation),
			Message:  ctx.localize(pgFilterAfterIndexScanMessage, nil),
			Detail:   ctx.localize(pgFilterAfterIndexScanDetail, nil),
			Evidence: map[string]any{
				"node_type":  node.NodeType,
				"relation":   node.Relation,
				"index_name": node.IndexName,
				"plan_rows":  node.PlanRows,
				"index_cond": node.IndexCond,
				"filter":     node.Filter,
			},
		}
		if rowsRemoved > 0 {
			issue.Evidence["rows_removed_by_filter"] = rowsRemoved
		}
		filterColumns := ctx.whereColumnsForTable(table, node.Relation, node.Alias)
		issue.Suggestions = append(issue.Suggestions, ctx.indexSuggestionsForColumns(ruleFilterAfterIndexScan, table, filterColumns, 5)...)
		issues = append(issues, issue)
	}
	return issues
}

func (ctx *dynamicContext) checkBitmapHeapScanHeavy() []*Issue {
	if ctx == nil || ctx.plan == nil {
		return nil
	}
	var issues []*Issue
	for i, node := range ctx.plan.FindNodesByType("Bitmap Heap Scan") {
		if node.PlanRows < ctx.config.BitmapHeapScanRows {
			continue
		}
		table := ctx.tables.byPlanRelation(node.Relation, node.Alias)
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d", ruleBitmapHeapScanHeavy, i+1),
			Rule:     ruleBitmapHeapScanHeavy,
			Source:   IssueSourcePlan,
			Category: IssueCategoryPerformance,
			Type:     ruleBitmapHeapScanHeavy,
			Severity: ctx.severity(ruleBitmapHeapScanHeavy, SeverityNotice),
			Resource: tableResource(table, node.Relation),
			Message:  ctx.localize(pgBitmapHeapScanHeavyMessage, nil),
			Detail:   ctx.localize(pgBitmapHeapScanHeavyDetail, nil),
			Evidence: map[string]any{
				"node_type":  node.NodeType,
				"relation":   node.Relation,
				"plan_rows":  node.PlanRows,
				"index_cond": node.IndexCond,
				"filter":     node.Filter,
			},
		}
		issue.Suggestions = append(issue.Suggestions, ctx.indexSuggestionsForColumns(ruleBitmapHeapScanHeavy, table, ctx.whereColumnsForTable(table, node.Relation, node.Alias), 5)...)
		issues = append(issues, issue)
	}
	return issues
}

func (ctx *dynamicContext) checkIndexPoorSelectivity() []*Issue {
	if ctx == nil || ctx.plan == nil {
		return nil
	}
	var issues []*Issue
	nodes := append(ctx.plan.FindNodesByType("Index Scan"), ctx.plan.FindNodesByType("Index Only Scan")...)
	nodes = append(nodes, ctx.plan.FindNodesByType("Bitmap Heap Scan")...)
	for i, node := range nodes {
		table := ctx.tables.byPlanRelation(node.Relation, node.Alias)
		tableRows := tableRows(table)
		rowsRemoved := rawInt64(node.Raw, "Rows Removed by Filter")
		statsEvidence, statsPoor := ctx.indexSelectivityStats(table, node)
		planPoor := ctx.isPoorSelectivityScan(node, tableRows, rowsRemoved)
		if !planPoor && !statsPoor {
			continue
		}
		ratio := float64(0)
		if tableRows > 0 {
			ratio = float64(node.PlanRows) / float64(tableRows)
		}
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d", ruleIndexPoorSelectivity, i+1),
			Rule:     ruleIndexPoorSelectivity,
			Source:   IssueSourcePlan,
			Category: IssueCategoryPerformance,
			Type:     ruleIndexPoorSelectivity,
			Severity: ctx.severity(ruleIndexPoorSelectivity, SeverityNotice),
			Resource: tableResource(table, node.Relation),
			Message:  ctx.localize(pgIndexPoorSelectivityMessage, nil),
			Detail:   ctx.localize(pgIndexPoorSelectivityDetail, nil),
			Evidence: map[string]any{
				"node_type":     node.NodeType,
				"relation":      node.Relation,
				"alias":         node.Alias,
				"index_name":    node.IndexName,
				"plan_rows":     node.PlanRows,
				"table_rows":    tableRows,
				"row_ratio":     ratio,
				"index_cond":    node.IndexCond,
				"filter":        node.Filter,
				"threshold":     ctx.config.IndexPoorSelectivityRatio,
				"row_threshold": ctx.config.IndexPoorSelectivityRows,
			},
		}
		if rowsRemoved > 0 {
			issue.Evidence["rows_removed_by_filter"] = rowsRemoved
		}
		for key, value := range statsEvidence {
			issue.Evidence[key] = value
		}
		issue.Suggestions = append(issue.Suggestions, ctx.indexSuggestionsForColumns(ruleIndexPoorSelectivity, table, ctx.whereColumnsForTable(table, node.Relation, node.Alias), 5)...)
		issues = append(issues, issue)
	}
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) isPoorSelectivityScan(node *sqlplan.PlanNode, tableRows, rowsRemoved int64) bool {
	if ctx == nil || node == nil {
		return false
	}
	if rowsRemoved >= ctx.config.IndexScanFilterRows && rowsRemoved > node.PlanRows {
		return true
	}
	if tableRows <= 0 || node.PlanRows < ctx.config.IndexPoorSelectivityRows {
		return false
	}
	return float64(node.PlanRows)/float64(tableRows) >= ctx.config.IndexPoorSelectivityRatio
}

func (ctx *dynamicContext) indexSelectivityStats(table *sqlmeta.TableInfo, node *sqlplan.PlanNode) (map[string]any, bool) {
	if ctx == nil || ctx.facts == nil || table == nil || node == nil {
		return nil, false
	}
	tableRows := tableRows(table)
	if tableRows <= 0 {
		return nil, false
	}
	for _, comparison := range ctx.facts.Comparisons {
		if comparison.Column.Name == "" || comparison.Operator != "=" {
			continue
		}
		if !ctx.columnBelongsToTable(comparison.Column, table, node.Relation, node.Alias) {
			continue
		}
		if !table.HasBtreeIndexOnColumn(comparison.Column.Name) {
			continue
		}
		if node.IndexCond != "" && !expressionMentionsColumn(node.IndexCond, comparison.Column.Name) {
			continue
		}
		stats := table.GetColumnStats(comparison.Column.Name)
		if stats == nil {
			continue
		}
		distinctRows := stats.EstimatedDistinctRows(tableRows)
		selectivity := stats.EqualitySelectivity(tableRows)
		if selectivity <= 0 {
			continue
		}
		estimatedRows := int64(math.Round(selectivity * float64(tableRows)))
		evidence := map[string]any{
			"stats_column":          comparison.Column.Name,
			"stats_n_distinct":      stats.NDistinct,
			"estimated_distinct":    distinctRows,
			"estimated_selectivity": selectivity,
			"estimated_rows":        estimatedRows,
		}
		poor := selectivity >= ctx.config.IndexPoorSelectivityRatio && estimatedRows >= ctx.config.IndexPoorSelectivityRows
		return evidence, poor
	}
	return nil, false
}

func (ctx *dynamicContext) checkIndexImplicitConversion() []*Issue {
	if ctx == nil || ctx.tables == nil {
		return nil
	}
	issues := ctx.indexImplicitConversionFactIssues()
	if ctx.plan == nil {
		return dedupeIssues(issues)
	}
	scanNodes := append(ctx.plan.FindNodesByType("Seq Scan"), ctx.plan.FindNodesByType("Index Scan")...)
	scanNodes = append(scanNodes, ctx.plan.FindNodesByType("Index Only Scan")...)
	scanNodes = append(scanNodes, ctx.plan.FindNodesByType("Bitmap Heap Scan")...)
	for i, node := range scanNodes {
		if node.Filter == "" {
			continue
		}
		table := ctx.tables.byPlanRelation(node.Relation, node.Alias)
		if table == nil {
			continue
		}
		for _, col := range castedIndexedColumnsInFilter(table, node.Filter, node.IndexCond) {
			issues = append(issues, &Issue{
				ID:       fmt.Sprintf("%s.%d.%s.%s", ruleIndexImplicitConversion, i+1, cleanIdent(table.GetTableName()), cleanIdent(col.Name)),
				Rule:     ruleIndexImplicitConversion,
				Source:   IssueSourcePlan,
				Category: IssueCategoryPerformance,
				Type:     ruleIndexImplicitConversion,
				Severity: ctx.severity(ruleIndexImplicitConversion, SeverityWarning),
				Resource: tableResource(table, node.Relation),
				Message: ctx.localize(pgIndexImplicitConversionMessage, map[string]any{
					"Column": col.Name,
				}),
				Detail: ctx.localize(pgIndexImplicitConversionDetail, nil),
				Evidence: map[string]any{
					"node_type":   node.NodeType,
					"relation":    node.Relation,
					"index_name":  node.IndexName,
					"column":      col.Name,
					"column_type": col.DataType,
					"index_cond":  node.IndexCond,
					"filter":      node.Filter,
				},
			})
		}
	}
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) indexImplicitConversionFactIssues() []*Issue {
	if ctx == nil || ctx.facts == nil || ctx.tables == nil {
		return nil
	}
	var issues []*Issue
	for i, comparison := range ctx.facts.Comparisons {
		if comparison.Column.Name == "" || comparison.Parameter || comparison.ExplicitCast || comparison.ValueKind == sqlfacts.ValueNull || comparison.ValueKind == sqlfacts.ValueOther {
			continue
		}
		table := ctx.tables.byColumnRef(comparison.Column)
		if table == nil || !table.HasBtreeIndexOnColumn(comparison.Column.Name) {
			continue
		}
		col := table.GetColumn(comparison.Column.Name)
		if col == nil || postgresComparisonTypeCompatible(col.DataType, comparison.ValueKind, comparison.ValueType) {
			continue
		}
		issues = append(issues, &Issue{
			ID:       fmt.Sprintf("%s.facts.%d.%s.%s", ruleIndexImplicitConversion, i+1, cleanIdent(table.GetTableName()), cleanIdent(col.Name)),
			Rule:     ruleIndexImplicitConversion,
			Source:   IssueSourceMetadata,
			Category: IssueCategoryPerformance,
			Type:     ruleIndexImplicitConversion,
			Severity: ctx.severity(ruleIndexImplicitConversion, SeverityWarning),
			Resource: tableResource(table, ""),
			Message: ctx.localize(pgIndexImplicitConversionMessage, map[string]any{
				"Column": col.Name,
			}),
			Detail: ctx.localize(pgIndexImplicitConversionDetail, nil),
			Evidence: map[string]any{
				"table":       table.GetTableName(),
				"column":      col.Name,
				"column_type": col.DataType,
				"operator":    comparison.Operator,
				"value_kind":  string(comparison.ValueKind),
				"value_type":  comparison.ValueType,
			},
		})
	}
	return issues
}

func (ctx *dynamicContext) checkExpressionIndexCandidate() []*Issue {
	if ctx == nil || ctx.facts == nil || ctx.tables == nil {
		return nil
	}
	var issues []*Issue
	for i, op := range ctx.facts.ColumnOps {
		if op.Column.Name == "" || op.Kind == sqlfacts.ExprUnknown {
			continue
		}
		table := ctx.tables.byColumnRef(op.Column)
		if table == nil || expressionIndexMatches(table, op) {
			continue
		}
		expr := postgresExpressionIndexExpr(op)
		if expr == "" {
			continue
		}
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d.%s.%s", ruleExpressionIndexCandidate, i+1, cleanIdent(table.GetTableName()), cleanIdent(op.Column.Name)),
			Rule:     ruleExpressionIndexCandidate,
			Source:   IssueSourceMetadata,
			Category: IssueCategoryPerformance,
			Type:     ruleExpressionIndexCandidate,
			Severity: ctx.severity(ruleExpressionIndexCandidate, SeverityNotice),
			Resource: tableResource(table, ""),
			Message: ctx.localize(pgExpressionIndexCandidateMessage, map[string]any{
				"Column": op.Column.Name,
			}),
			Detail: ctx.localize(pgExpressionIndexCandidateDetail, nil),
			Evidence: map[string]any{
				"table":      table.GetTableName(),
				"column":     op.Column.Name,
				"kind":       string(op.Kind),
				"operation":  op.Operation,
				"expression": expr,
			},
		}
		issue.Suggestions = append(issue.Suggestions, ctx.expressionIndexSuggestion(table, op, expr))
		issues = append(issues, issue)
	}
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) checkPartialIndexCandidate() []*Issue {
	if ctx == nil || ctx.facts == nil || ctx.tables == nil {
		return nil
	}
	var issues []*Issue
	for i, comparison := range ctx.facts.Comparisons {
		if comparison.Column.Name == "" || comparison.Operator != "=" || comparison.Parameter || comparison.ValueKind == sqlfacts.ValueNull || comparison.ValueKind == sqlfacts.ValueOther {
			continue
		}
		table := ctx.tables.byColumnRef(comparison.Column)
		if !partialIndexCandidateTable(table) || hasPartialIndexPredicateOnColumn(table, comparison.Column.Name) {
			continue
		}
		stats := table.GetColumnStats(comparison.Column.Name)
		selectivity := float64(0)
		if stats != nil {
			selectivity = stats.EqualitySelectivity(tableRows(table))
			if selectivity <= 0 || selectivity > 0.2 {
				continue
			}
		}
		predicate := fmt.Sprintf("%s = <constant>", comparison.Column.Name)
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d.%s.%s", rulePartialIndexCandidate, i+1, cleanIdent(table.GetTableName()), cleanIdent(comparison.Column.Name)),
			Rule:     rulePartialIndexCandidate,
			Source:   IssueSourceMetadata,
			Category: IssueCategoryPerformance,
			Type:     rulePartialIndexCandidate,
			Severity: ctx.severity(rulePartialIndexCandidate, SeverityNotice),
			Resource: tableResource(table, ""),
			Message: ctx.localize(pgPartialIndexCandidateMessage, map[string]any{
				"Column": comparison.Column.Name,
			}),
			Detail: ctx.localize(pgPartialIndexCandidateDetail, nil),
			Evidence: map[string]any{
				"table":       table.GetTableName(),
				"column":      comparison.Column.Name,
				"operator":    comparison.Operator,
				"value_kind":  string(comparison.ValueKind),
				"predicate":   predicate,
				"table_rows":  tableRows(table),
				"selectivity": selectivity,
			},
		}
		issue.Suggestions = append(issue.Suggestions, ctx.partialIndexSuggestion(table, comparison.Column.Name, predicate))
		issues = append(issues, issue)
	}
	for i, nullCmp := range ctx.facts.NullComparisons {
		if nullCmp.Column.Name == "" || !strings.EqualFold(nullCmp.Operator, "IS") {
			continue
		}
		table := ctx.tables.byColumnRef(nullCmp.Column)
		if !partialIndexCandidateTable(table) || hasPartialIndexPredicateOnColumn(table, nullCmp.Column.Name) {
			continue
		}
		stats := table.GetColumnStats(nullCmp.Column.Name)
		if stats != nil && (stats.NullFraction <= 0 || stats.NullFraction > 0.2) {
			continue
		}
		predicate := fmt.Sprintf("%s IS NULL", nullCmp.Column.Name)
		issue := &Issue{
			ID:       fmt.Sprintf("%s.null.%d.%s.%s", rulePartialIndexCandidate, i+1, cleanIdent(table.GetTableName()), cleanIdent(nullCmp.Column.Name)),
			Rule:     rulePartialIndexCandidate,
			Source:   IssueSourceMetadata,
			Category: IssueCategoryPerformance,
			Type:     rulePartialIndexCandidate,
			Severity: ctx.severity(rulePartialIndexCandidate, SeverityNotice),
			Resource: tableResource(table, ""),
			Message: ctx.localize(pgPartialIndexCandidateMessage, map[string]any{
				"Column": nullCmp.Column.Name,
			}),
			Detail: ctx.localize(pgPartialIndexCandidateDetail, nil),
			Evidence: map[string]any{
				"table":         table.GetTableName(),
				"column":        nullCmp.Column.Name,
				"operator":      nullCmp.Operator,
				"predicate":     predicate,
				"table_rows":    tableRows(table),
				"null_fraction": nullFraction(stats),
			},
		}
		issue.Suggestions = append(issue.Suggestions, ctx.partialIndexSuggestion(table, nullCmp.Column.Name, predicate))
		issues = append(issues, issue)
	}
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) checkTrgmLikeCandidate() []*Issue {
	if ctx == nil || ctx.facts == nil || ctx.tables == nil {
		return nil
	}
	var issues []*Issue
	for i, predicate := range ctx.facts.LikePredicates {
		if predicate.Column.Name == "" || !predicate.LeadingWildcard || predicate.Negated {
			continue
		}
		table := ctx.tables.byColumnRef(predicate.Column)
		if table == nil || hasTrigramIndexOnColumn(table, predicate.Column.Name) {
			continue
		}
		col := table.GetColumn(predicate.Column.Name)
		if col == nil || postgresTypeCategory(canonicalPostgresType(col.DataType)) != "string" {
			continue
		}
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d.%s.%s", ruleTrgmLikeCandidate, i+1, cleanIdent(table.GetTableName()), cleanIdent(predicate.Column.Name)),
			Rule:     ruleTrgmLikeCandidate,
			Source:   IssueSourceMetadata,
			Category: IssueCategoryPerformance,
			Type:     ruleTrgmLikeCandidate,
			Severity: ctx.severity(ruleTrgmLikeCandidate, SeverityNotice),
			Resource: tableResource(table, ""),
			Message: ctx.localize(pgTrgmLikeCandidateMessage, map[string]any{
				"Column": predicate.Column.Name,
			}),
			Detail: ctx.localize(pgTrgmLikeCandidateDetail, nil),
			Evidence: map[string]any{
				"table":            table.GetTableName(),
				"column":           predicate.Column.Name,
				"pattern":          predicate.Pattern,
				"case_insensitive": predicate.CaseInsensitive,
				"leading_wildcard": predicate.LeadingWildcard,
			},
		}
		issue.Suggestions = append(issue.Suggestions, ctx.trigramIndexSuggestion(table, predicate.Column.Name))
		issues = append(issues, issue)
	}
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) checkJSONBGINCandidate() []*Issue {
	if ctx == nil || ctx.facts == nil || ctx.tables == nil {
		return nil
	}
	var issues []*Issue
	for i, op := range ctx.facts.ColumnOps {
		if op.Column.Name == "" || !isJSONBOperator(op.Operation) {
			continue
		}
		table := ctx.tables.byColumnRef(op.Column)
		if table == nil || hasJSONBGINIndexOnColumn(table, op.Column.Name) {
			continue
		}
		col := table.GetColumn(op.Column.Name)
		if col == nil || canonicalPostgresType(col.DataType) != "jsonb" {
			continue
		}
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d.%s.%s", ruleJSONBGINCandidate, i+1, cleanIdent(table.GetTableName()), cleanIdent(op.Column.Name)),
			Rule:     ruleJSONBGINCandidate,
			Source:   IssueSourceMetadata,
			Category: IssueCategoryPerformance,
			Type:     ruleJSONBGINCandidate,
			Severity: ctx.severity(ruleJSONBGINCandidate, SeverityNotice),
			Resource: tableResource(table, ""),
			Message: ctx.localize(pgJSONBGINCandidateMessage, map[string]any{
				"Column": op.Column.Name,
			}),
			Detail: ctx.localize(pgJSONBGINCandidateDetail, nil),
			Evidence: map[string]any{
				"table":     table.GetTableName(),
				"column":    op.Column.Name,
				"operation": op.Operation,
			},
		}
		issue.Suggestions = append(issue.Suggestions, ctx.jsonbGINIndexSuggestion(table, op.Column.Name, op.Operation))
		issues = append(issues, issue)
	}
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) checkCollationMismatch() []*Issue {
	if ctx == nil || ctx.tables == nil {
		return nil
	}
	var issues []*Issue
	if ctx.facts != nil {
		for joinIndex, join := range ctx.facts.Joins {
			for pairIndex, pair := range join.Columns {
				leftTable := ctx.tables.byColumnRef(pair.Left)
				rightTable := ctx.tables.byColumnRef(pair.Right)
				leftCol := nullableColumnMeta(leftTable, pair.Left.Name)
				rightCol := nullableColumnMeta(rightTable, pair.Right.Name)
				if leftCol == nil || rightCol == nil || !collationsConflict(leftCol.Collation, rightCol.Collation) {
					continue
				}
				issues = append(issues, &Issue{
					ID:       fmt.Sprintf("%s.join.%d.%d.%s.%s", ruleCollationMismatch, joinIndex+1, pairIndex+1, cleanIdent(leftCol.Name), cleanIdent(rightCol.Name)),
					Rule:     ruleCollationMismatch,
					Source:   IssueSourceMetadata,
					Category: IssueCategoryPerformance,
					Type:     ruleCollationMismatch,
					Severity: ctx.severity(ruleCollationMismatch, SeverityNotice),
					Resource: tableResource(leftTable, ""),
					Message: ctx.localize(pgCollationMismatchMessage, map[string]any{
						"Column": leftCol.Name,
					}),
					Detail: ctx.localize(pgCollationMismatchDetail, nil),
					Evidence: map[string]any{
						"left_table":      leftTable.GetTableName(),
						"left_column":     leftCol.Name,
						"left_collation":  leftCol.Collation,
						"right_table":     rightTable.GetTableName(),
						"right_column":    rightCol.Name,
						"right_collation": rightCol.Collation,
					},
				})
			}
		}
		for i, op := range ctx.facts.ColumnOps {
			if op.Column.Name == "" || !strings.EqualFold(op.Operation, "collate") {
				continue
			}
			table := ctx.tables.byColumnRef(op.Column)
			col := nullableColumnMeta(table, op.Column.Name)
			if table == nil || col == nil {
				continue
			}
			issues = append(issues, &Issue{
				ID:       fmt.Sprintf("%s.explicit.%d.%s.%s", ruleCollationMismatch, i+1, cleanIdent(table.GetTableName()), cleanIdent(col.Name)),
				Rule:     ruleCollationMismatch,
				Source:   IssueSourceMetadata,
				Category: IssueCategoryPerformance,
				Type:     ruleCollationMismatch,
				Severity: ctx.severity(ruleCollationMismatch, SeverityNotice),
				Resource: tableResource(table, ""),
				Message: ctx.localize(pgCollationMismatchMessage, map[string]any{
					"Column": col.Name,
				}),
				Detail: ctx.localize(pgCollationMismatchDetail, nil),
				Evidence: map[string]any{
					"table":     table.GetTableName(),
					"column":    col.Name,
					"collation": col.Collation,
					"operation": op.Operation,
				},
			})
		}
	}
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) checkStaleStatistics() []*Issue {
	if ctx == nil || ctx.tables == nil {
		return nil
	}
	var issues []*Issue
	for _, table := range ctx.tables.ordered {
		if table == nil || table.Meta == nil {
			continue
		}
		stats := table.Stats
		tableRows := tableRows(table)
		missingStats := stats == nil || len(stats.ColumnStats) == 0 && len(table.Meta.Columns) > 0
		modified := int64(0)
		if stats != nil {
			modified = stats.ModifiedSinceAnalyze
		}
		modifiedThreshold := maxInt64(1000, tableRows/5)
		lastAnalyze := mostRecentAnalyze(stats)
		oldAnalyze := !lastAnalyze.IsZero() && time.Since(lastAnalyze) > 30*24*time.Hour
		neverAnalyzed := lastAnalyze.IsZero() && tableRows >= ctx.config.LargeTableRows
		if !missingStats && modified < modifiedThreshold && !oldAnalyze && !neverAnalyzed {
			continue
		}
		severity := SeverityNotice
		if missingStats || neverAnalyzed || modified >= maxInt64(ctx.config.LargeTableRows, modifiedThreshold*2) {
			severity = SeverityWarning
		}
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%s", ruleStaleStatistics, cleanIdent(table.GetTableName())),
			Rule:     ruleStaleStatistics,
			Source:   IssueSourceMetadata,
			Category: IssueCategoryPerformance,
			Type:     ruleStaleStatistics,
			Severity: ctx.severity(ruleStaleStatistics, severity),
			Resource: tableResource(table, ""),
			Message: ctx.localize(pgStaleStatisticsMessage, map[string]any{
				"Table": table.GetTableName(),
			}),
			Detail: ctx.localize(pgStaleStatisticsDetail, nil),
			Evidence: map[string]any{
				"table":                      table.GetTableName(),
				"table_rows":                 tableRows,
				"modified_since_analyze":     modified,
				"modified_threshold":         modifiedThreshold,
				"missing_column_stats":       missingStats,
				"analyze_older_than_30_days": oldAnalyze,
				"never_analyzed":             neverAnalyzed,
			},
			Suggestions: []*Suggestion{ctx.analyzeTableSuggestion(table)},
		}
		if !lastAnalyze.IsZero() {
			issue.Evidence["last_analyze"] = lastAnalyze.Format(time.RFC3339)
		}
		issues = append(issues, issue)
	}
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) checkInsertAutoIncrement() []*Issue {
	if ctx == nil || ctx.facts == nil || ctx.tables == nil {
		return nil
	}
	var issues []*Issue
	for i, mutation := range ctx.facts.Mutations {
		if mutation.DefaultValues || mutation.ImplicitAllColumns {
			continue
		}
		table := ctx.tables.byTableRef(mutation.Table)
		if table == nil {
			table = ctx.tables.byFactName(mutation.Table.EffectiveName())
		}
		if table == nil {
			continue
		}
		for _, colRef := range mutation.Columns {
			if colRef.Name == "" {
				continue
			}
			col := table.GetColumn(colRef.Name)
			if !isPostgresGeneratedIDColumn(col) {
				continue
			}
			issues = append(issues, &Issue{
				ID:       fmt.Sprintf("%s.%d.%s", ruleInsertAutoIncrement, i+1, cleanIdent(col.Name)),
				Rule:     ruleInsertAutoIncrement,
				Source:   IssueSourceMetadata,
				Category: IssueCategorySafety,
				Type:     ruleInsertAutoIncrement,
				Severity: ctx.severity(ruleInsertAutoIncrement, SeverityWarning),
				Resource: tableResource(table, ""),
				Message: ctx.localize(pgInsertAutoIncrementMessage, map[string]any{
					"Column": col.Name,
				}),
				Detail: ctx.localize(pgInsertAutoIncrementDetail, map[string]any{
					"Column": col.Name,
				}),
				Evidence: map[string]any{
					"statement_kind": string(mutation.Kind),
					"table":          table.GetTableName(),
					"column":         col.Name,
					"identity":       col.Identity,
					"default":        col.Default,
				},
			})
		}
	}
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) checkOrderByColumnLength() []*Issue {
	if ctx == nil || ctx.facts == nil || ctx.tables == nil {
		return nil
	}
	var issues []*Issue
	maxWidth := ctx.config.OrderByMaxColumnLength
	if maxWidth <= 0 {
		maxWidth = 255
	}
	for i, col := range ctx.facts.OrderBy {
		if col.Name == "" {
			continue
		}
		table := ctx.tables.byColumnRef(col)
		if table == nil {
			continue
		}
		meta := table.GetColumn(col.Name)
		if meta == nil {
			continue
		}
		stats := table.GetColumnStats(col.Name)
		width, reason := orderByColumnWidth(meta, stats)
		if width <= maxWidth && reason == "" {
			continue
		}
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d.%s", ruleOrderByColumnLength, i+1, cleanIdent(col.Name)),
			Rule:     ruleOrderByColumnLength,
			Source:   IssueSourceMetadata,
			Category: IssueCategoryPerformance,
			Type:     ruleOrderByColumnLength,
			Severity: ctx.severity(ruleOrderByColumnLength, SeverityNotice),
			Resource: tableResource(table, ""),
			Message: ctx.localize(pgOrderByColumnLengthMessage, map[string]any{
				"Column": col.Name,
			}),
			Detail: ctx.localize(pgOrderByColumnLengthDetail, map[string]any{
				"Threshold": maxWidth,
			}),
			Evidence: map[string]any{
				"table":     table.GetTableName(),
				"column":    col.Name,
				"data_type": meta.DataType,
				"threshold": maxWidth,
			},
		}
		if width > 0 {
			issue.Evidence["estimated_width"] = width
		}
		if reason != "" {
			issue.Evidence["reason"] = reason
		}
		issues = append(issues, issue)
	}
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) checkWhereIndexInvalidOp() []*Issue {
	if ctx == nil || ctx.facts == nil || ctx.tables == nil {
		return nil
	}
	var issues []*Issue
	for i, op := range ctx.facts.ColumnOps {
		if op.Column.Name == "" {
			continue
		}
		table := ctx.tables.byColumnRef(op.Column)
		if table == nil || !table.HasBtreeIndexOnColumn(op.Column.Name) {
			continue
		}
		issues = append(issues, &Issue{
			ID:       fmt.Sprintf("%s.%d.%s.%s", ruleWhereIndexInvalidOp, i+1, cleanIdent(table.GetTableName()), cleanIdent(op.Column.Name)),
			Rule:     ruleWhereIndexInvalidOp,
			Source:   IssueSourceMetadata,
			Category: IssueCategoryPerformance,
			Type:     ruleWhereIndexInvalidOp,
			Severity: ctx.severity(ruleWhereIndexInvalidOp, SeverityWarning),
			Resource: tableResource(table, ""),
			Message: ctx.localize(pgWhereIndexInvalidOpMessage, map[string]any{
				"Column": op.Column.Name,
			}),
			Detail: ctx.localize(pgWhereIndexInvalidOpDetail, nil),
			Evidence: map[string]any{
				"table":     table.GetTableName(),
				"column":    op.Column.Name,
				"kind":      string(op.Kind),
				"operation": op.Operation,
			},
		})
	}
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) checkWhereHasIndex() []*Issue {
	if ctx == nil || ctx.facts == nil || ctx.tables == nil {
		return nil
	}
	var issues []*Issue
	seen := map[string]bool{}
	for i, col := range ctx.facts.WhereCols {
		if col.Name == "" {
			continue
		}
		table := ctx.tables.byColumnRef(col)
		if table == nil {
			continue
		}
		key := strings.ToLower(table.GetTableName() + "." + col.Name)
		if seen[key] {
			continue
		}
		seen[key] = true
		if hasBtreeIndexStartingWith(table, col.Name) {
			continue
		}
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d.%s.%s", ruleWhereCheckHasIndex, i+1, cleanIdent(table.GetTableName()), cleanIdent(col.Name)),
			Rule:     ruleWhereCheckHasIndex,
			Source:   IssueSourceMetadata,
			Category: IssueCategoryPerformance,
			Type:     ruleWhereCheckHasIndex,
			Severity: ctx.severity(ruleWhereCheckHasIndex, SeverityNotice),
			Resource: tableResource(table, ""),
			Message: ctx.localize(pgWhereCheckHasIndexMessage, map[string]any{
				"Column": col.Name,
			}),
			Detail: ctx.localize(pgWhereCheckHasIndexDetail, nil),
			Evidence: map[string]any{
				"table":  table.GetTableName(),
				"column": col.Name,
			},
		}
		issue.Suggestions = append(issue.Suggestions, ctx.indexSuggestionsForColumns(ruleWhereCheckHasIndex, table, []string{col.Name}, 8)...)
		issues = append(issues, issue)
	}
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) checkWhereIndexValueType() []*Issue {
	if ctx == nil || ctx.facts == nil || ctx.tables == nil {
		return nil
	}
	var issues []*Issue
	for i, comparison := range ctx.facts.Comparisons {
		if comparison.Column.Name == "" || comparison.Parameter || comparison.ExplicitCast || comparison.ValueKind == sqlfacts.ValueNull || comparison.ValueKind == sqlfacts.ValueOther {
			continue
		}
		table := ctx.tables.byColumnRef(comparison.Column)
		if table == nil {
			continue
		}
		col := table.GetColumn(comparison.Column.Name)
		if col == nil || postgresComparisonTypeCompatible(col.DataType, comparison.ValueKind, comparison.ValueType) {
			continue
		}
		issues = append(issues, &Issue{
			ID:       fmt.Sprintf("%s.%d.%s.%s", ruleWhereCheckIndexValType, i+1, cleanIdent(table.GetTableName()), cleanIdent(col.Name)),
			Rule:     ruleWhereCheckIndexValType,
			Source:   IssueSourceMetadata,
			Category: IssueCategoryPerformance,
			Type:     ruleWhereCheckIndexValType,
			Severity: ctx.severity(ruleWhereCheckIndexValType, SeverityNotice),
			Resource: tableResource(table, ""),
			Message: ctx.localize(pgWhereCheckIndexValTypeMessage, map[string]any{
				"Column": col.Name,
			}),
			Detail: ctx.localize(pgWhereCheckIndexValTypeDetail, nil),
			Evidence: map[string]any{
				"table":       table.GetTableName(),
				"column":      col.Name,
				"column_type": col.DataType,
				"operator":    comparison.Operator,
				"value_kind":  string(comparison.ValueKind),
				"value_type":  comparison.ValueType,
			},
		})
	}
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) checkWhereCombineIndexLeftmost() []*Issue {
	if ctx == nil || ctx.facts == nil || ctx.tables == nil {
		return nil
	}
	whereByTable := make(map[*sqlmeta.TableInfo]map[string]string)
	for _, col := range ctx.facts.WhereCols {
		if col.Name == "" {
			continue
		}
		table := ctx.tables.byColumnRef(col)
		if table == nil {
			continue
		}
		if whereByTable[table] == nil {
			whereByTable[table] = map[string]string{}
		}
		whereByTable[table][strings.ToLower(col.Name)] = col.Name
	}
	var issues []*Issue
	for table, whereCols := range whereByTable {
		if table == nil || table.Meta == nil {
			continue
		}
		for _, idx := range table.Meta.Indexes {
			if idx == nil || !isBtreeIndex(idx) || len(idx.Columns) < 2 {
				continue
			}
			leading := strings.ToLower(idx.Columns[0].Name)
			if whereCols[leading] != "" {
				continue
			}
			for pos := 1; pos < len(idx.Columns); pos++ {
				colName := idx.Columns[pos].Name
				if whereCols[strings.ToLower(colName)] == "" {
					continue
				}
				issues = append(issues, &Issue{
					ID:       fmt.Sprintf("%s.%s.%s.%s", ruleWhereCombineIndexLeftmost, cleanIdent(table.GetTableName()), cleanIdent(idx.Name), cleanIdent(colName)),
					Rule:     ruleWhereCombineIndexLeftmost,
					Source:   IssueSourceMetadata,
					Category: IssueCategoryPerformance,
					Type:     ruleWhereCombineIndexLeftmost,
					Severity: ctx.severity(ruleWhereCombineIndexLeftmost, SeverityNotice),
					Resource: tableResource(table, ""),
					Message: ctx.localize(pgWhereCombineIndexLeftmostMessage, map[string]any{
						"Column": colName,
						"Index":  idx.Name,
					}),
					Detail: ctx.localize(pgWhereCombineIndexLeftmostDetail, nil),
					Evidence: map[string]any{
						"table":           table.GetTableName(),
						"index":           idx.Name,
						"column":          colName,
						"column_position": pos + 1,
						"leading_column":  idx.Columns[0].Name,
					},
				})
			}
		}
	}
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) checkCTERecursiveNoLimit() []*Issue {
	if ctx == nil || ctx.facts == nil {
		return nil
	}
	var issues []*Issue
	for i, cte := range ctx.facts.CTEs {
		if !cte.Recursive || cte.HasLimit || cte.HasRecursiveTerminator {
			continue
		}
		issues = append(issues, &Issue{
			ID:       fmt.Sprintf("%s.%d.%s", ruleCTERecursiveNoLimit, i+1, cleanIdent(cte.Name)),
			Rule:     ruleCTERecursiveNoLimit,
			Source:   IssueSourceStatic,
			Category: IssueCategoryReliability,
			Type:     ruleCTERecursiveNoLimit,
			Severity: ctx.severity(ruleCTERecursiveNoLimit, SeverityWarning),
			Resource: cteResource(cte.Name),
			Message: ctx.localize(pgCTERecursiveNoLimitMessage, map[string]any{
				"CTEName": cte.Name,
			}),
			Detail: ctx.localize(pgCTERecursiveNoLimitDetail, nil),
			Evidence: map[string]any{
				"cte":                      cte.Name,
				"recursive":                cte.Recursive,
				"has_limit":                cte.HasLimit,
				"has_recursive_terminator": cte.HasRecursiveTerminator,
			},
		})
	}
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) checkCTEScanLargeRows() []*Issue {
	if ctx == nil || ctx.plan == nil {
		return nil
	}
	var issues []*Issue
	for i, node := range ctx.plan.FindNodesByType("CTE Scan") {
		loops := planActualLoops(node)
		repeated := loops > 1
		if node.PlanRows < ctx.config.LargeTableRows && !repeated && node.TotalCost < float64(ctx.config.LargeTableRows) {
			continue
		}
		cteName := planCTEName(node)
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d.%s", ruleCTEScanLargeRows, i+1, cleanIdent(cteName)),
			Rule:     ruleCTEScanLargeRows,
			Source:   IssueSourcePlan,
			Category: IssueCategoryPerformance,
			Type:     ruleCTEScanLargeRows,
			Severity: ctx.severity(ruleCTEScanLargeRows, SeverityWarning),
			Resource: cteResource(cteName),
			Message: ctx.localize(pgCTEScanLargeRowsMessage, map[string]any{
				"CTEName": cteName,
			}),
			Detail: ctx.localize(pgCTEScanLargeRowsDetail, nil),
			Evidence: map[string]any{
				"node_type":  node.NodeType,
				"cte":        cteName,
				"plan_rows":  node.PlanRows,
				"total_cost": node.TotalCost,
			},
		}
		if loops > 0 {
			issue.Evidence["actual_loops"] = loops
		}
		issues = append(issues, issue)
	}
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) checkCTEMaterializedSingleRef() []*Issue {
	if ctx == nil || ctx.facts == nil {
		return nil
	}
	var issues []*Issue
	for i, cte := range ctx.facts.CTEs {
		if cte.Recursive || cte.ReferenceCount > 1 {
			continue
		}
		planNode := ctx.cteScanNode(cte.Name)
		planCostly := planNode != nil && (planNode.PlanRows >= ctx.config.LargeTableRows || planNode.TotalCost >= float64(ctx.config.LargeTableRows) || planActualLoops(planNode) > 1)
		if !cte.Materialized && !planCostly {
			continue
		}
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d.%s", ruleCTEMaterializedSingleRef, i+1, cleanIdent(cte.Name)),
			Rule:     ruleCTEMaterializedSingleRef,
			Source:   IssueSourceStatic,
			Category: IssueCategoryPerformance,
			Type:     ruleCTEMaterializedSingleRef,
			Severity: ctx.severity(ruleCTEMaterializedSingleRef, SeverityNotice),
			Resource: cteResource(cte.Name),
			Message: ctx.localize(pgCTEMaterializedSingleRefMessage, map[string]any{
				"CTEName": cte.Name,
			}),
			Detail: ctx.localize(pgCTEMaterializedSingleRefDetail, nil),
			Evidence: map[string]any{
				"cte":             cte.Name,
				"materialized":    cte.Materialized,
				"reference_count": cte.ReferenceCount,
			},
		}
		if planNode != nil {
			issue.Source = IssueSourcePlan
			issue.Evidence["node_type"] = planNode.NodeType
			issue.Evidence["plan_rows"] = planNode.PlanRows
			issue.Evidence["total_cost"] = planNode.TotalCost
			if loops := planActualLoops(planNode); loops > 0 {
				issue.Evidence["actual_loops"] = loops
			}
		}
		issues = append(issues, issue)
	}
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) checkCorrelatedSubplanLoops() []*Issue {
	if ctx == nil || ctx.plan == nil {
		return nil
	}
	var issues []*Issue
	var idx int
	ctx.walkPlanWithOuterLoops(ctx.plan, 0, func(node *sqlplan.PlanNode, outerLoops int64) {
		if node == nil || !isSubplanNode(node) {
			return
		}
		loops := planActualLoops(node)
		repeated := loops > 1 || outerLoops > 1
		if !repeated && !strings.EqualFold(rawString(node.Raw, "Parent Relationship"), "SubPlan") {
			return
		}
		idx++
		severity := SeverityNotice
		if repeated {
			severity = SeverityWarning
		}
		subplanName := rawString(node.Raw, "Subplan Name")
		issue := &Issue{
			ID:       fmt.Sprintf("%s.%d", ruleCorrelatedSubplanLoops, idx),
			Rule:     ruleCorrelatedSubplanLoops,
			Source:   IssueSourcePlan,
			Category: IssueCategoryPerformance,
			Type:     ruleCorrelatedSubplanLoops,
			Severity: ctx.severity(ruleCorrelatedSubplanLoops, severity),
			Resource: tableResource(ctx.tables.byPlanRelation(node.Relation, node.Alias), node.Relation),
			Message:  ctx.localize(pgCorrelatedSubplanLoopsMessage, nil),
			Detail:   ctx.localize(pgCorrelatedSubplanLoopsDetail, nil),
			Evidence: map[string]any{
				"node_type":           node.NodeType,
				"relation":            node.Relation,
				"alias":               node.Alias,
				"parent_relationship": rawString(node.Raw, "Parent Relationship"),
				"subplan_name":        subplanName,
				"plan_rows":           node.PlanRows,
				"actual_loops":        loops,
				"outer_loops":         outerLoops,
			},
		}
		if ctx.facts != nil {
			issue.Evidence["scalar_subquery_count"] = scalarSubqueryCount(ctx.facts.Subqueries)
		}
		issues = append(issues, issue)
	})
	return dedupeIssues(issues)
}

func (ctx *dynamicContext) walkPlanWithOuterLoops(node *sqlplan.PlanNode, outerLoops int64, fn func(*sqlplan.PlanNode, int64)) {
	if node == nil || fn == nil {
		return
	}
	fn(node, outerLoops)
	nextLoops := outerLoops
	if loops := planActualLoops(node); loops > nextLoops {
		nextLoops = loops
	}
	for _, child := range node.Children {
		ctx.walkPlanWithOuterLoops(child, nextLoops, fn)
	}
}

func isSubplanNode(node *sqlplan.PlanNode) bool {
	if node == nil {
		return false
	}
	parentRelationship := rawString(node.Raw, "Parent Relationship")
	subplanName := rawString(node.Raw, "Subplan Name")
	return strings.EqualFold(parentRelationship, "SubPlan") ||
		strings.EqualFold(parentRelationship, "InitPlan") ||
		strings.Contains(strings.ToLower(subplanName), "subplan") ||
		strings.Contains(strings.ToLower(subplanName), "initplan")
}

func scalarSubqueryCount(subqueries []sqlfacts.SubqueryFact) int {
	count := 0
	for _, subquery := range subqueries {
		if subquery.Kind == sqlfacts.SubqueryScalar {
			count++
		}
	}
	return count
}

func (ctx *dynamicContext) checkSubqueryNotInNull() []*Issue {
	if ctx == nil || ctx.facts == nil {
		return nil
	}
	var issues []*Issue
	for i, subquery := range ctx.facts.Subqueries {
		if !subquery.Negated || subquery.Kind != sqlfacts.SubqueryIn {
			continue
		}
		column := subquery.OutputColumn
		table := ctx.tables.byColumnRef(column)
		if colMeta := nullableColumnMeta(table, column.Name); colMeta != nil && !colMeta.Nullable {
			continue
		}
		columnName := columnNameOrEmpty(column)
		if columnName == "" {
			columnName = "subquery output"
		}
		source := IssueSourceMetadata
		if table == nil {
			source = IssueSourceStatic
		}
		issues = append(issues, &Issue{
			ID:       fmt.Sprintf("%s.%d", ruleSubqueryNotInNull, i+1),
			Rule:     ruleSubqueryNotInNull,
			Source:   source,
			Category: IssueCategoryReliability,
			Type:     ruleSubqueryNotInNull,
			Severity: ctx.severity(ruleSubqueryNotInNull, SeverityWarning),
			Resource: tableResource(table, ""),
			Message: ctx.localize(pgSubqueryNotInNullMessage, map[string]any{
				"Column": columnName,
			}),
			Detail: ctx.localize(pgSubqueryNotInNullDetail, nil),
			Evidence: map[string]any{
				"subquery_kind":      string(subquery.Kind),
				"location":           string(subquery.Location),
				"test_column":        columnNameOrEmpty(subquery.TestColumn),
				"output_column":      columnName,
				"subquery_has_where": subquery.SubqueryHasWhere,
			},
		})
	}
	return dedupeIssues(issues)
}

func nullableColumnMeta(table *sqlmeta.TableInfo, column string) *sqlmeta.ColumnMeta {
	if table == nil || column == "" {
		return nil
	}
	return table.GetColumn(column)
}

func columnNameOrEmpty(column sqlfacts.ColumnRef) string {
	parts := make([]string, 0, 3)
	if column.Schema != "" {
		parts = append(parts, column.Schema)
	}
	if column.Table != "" {
		parts = append(parts, column.Table)
	}
	if column.Name != "" {
		parts = append(parts, column.Name)
	}
	return strings.Join(parts, ".")
}

func (ctx *dynamicContext) cteScanNode(name string) *sqlplan.PlanNode {
	if ctx == nil || ctx.plan == nil || name == "" {
		return nil
	}
	for _, node := range ctx.plan.FindNodesByType("CTE Scan") {
		if strings.EqualFold(planCTEName(node), name) {
			return node
		}
	}
	return nil
}

func (ctx *dynamicContext) primaryTable() *sqlmeta.TableInfo {
	if ctx == nil || ctx.facts == nil || len(ctx.facts.Tables) == 0 {
		return ctx.tables.first()
	}
	for _, ref := range ctx.facts.Tables {
		if table := ctx.tables.byTableRef(ref); table != nil {
			return table
		}
	}
	return ctx.tables.first()
}

func (ctx *dynamicContext) primaryPartitionedTable() *sqlmeta.TableInfo {
	if ctx == nil || ctx.tables == nil {
		return nil
	}
	if ctx.facts != nil {
		for _, ref := range ctx.facts.Tables {
			table := ctx.tables.byTableRef(ref)
			if isPartitionedTable(table) {
				return table
			}
		}
	}
	for _, table := range ctx.tables.ordered {
		if isPartitionedTable(table) {
			return table
		}
	}
	return nil
}

func isPartitionedTable(table *sqlmeta.TableInfo) bool {
	return table != nil && table.Meta != nil && strings.EqualFold(table.Meta.Kind, "p")
}

func firstChildByType(node *sqlplan.PlanNode, nodeType string) *sqlplan.PlanNode {
	if node == nil {
		return nil
	}
	for _, child := range node.Children {
		if child == nil {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(child.NodeType), nodeType) {
			return child
		}
		if found := firstChildByType(child, nodeType); found != nil {
			return found
		}
	}
	return nil
}

func firstDirectChildByType(node *sqlplan.PlanNode, nodeType string) *sqlplan.PlanNode {
	if node == nil {
		return nil
	}
	for _, child := range node.Children {
		if child != nil && strings.EqualFold(strings.TrimSpace(child.NodeType), nodeType) {
			return child
		}
	}
	return nil
}

func innerLargeScanCandidate(node *sqlplan.PlanNode) *sqlplan.PlanNode {
	if node == nil {
		return nil
	}
	if isNestedLoopInnerScanType(node) {
		return node
	}
	for _, child := range node.Children {
		if scan := innerLargeScanCandidate(child); scan != nil {
			return scan
		}
	}
	return nil
}

func isNestedLoopInnerScanType(node *sqlplan.PlanNode) bool {
	if node == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(node.NodeType)) {
	case "seq scan", "bitmap heap scan", "index scan", "index only scan":
		return true
	default:
		return false
	}
}

func isLargeNestedLoopInnerScan(node *sqlplan.PlanNode, tableRows, largeRows int64) bool {
	if node == nil {
		return false
	}
	nodeType := strings.ToLower(strings.TrimSpace(node.NodeType))
	if nodeType == "seq scan" || nodeType == "bitmap heap scan" {
		return node.PlanRows >= largeRows || tableRows >= largeRows
	}
	return node.PlanRows >= largeRows
}

func nestedLoopHighLoopsThreshold(largeRows int64) int64 {
	threshold := largeRows / 10
	if threshold < 100 {
		return 100
	}
	return threshold
}

func isJoinPlanNode(node *sqlplan.PlanNode) bool {
	if node == nil {
		return false
	}
	nodeType := strings.ToLower(strings.TrimSpace(node.NodeType))
	switch nodeType {
	case "nested loop", "hash join", "merge join":
		return true
	default:
		return strings.Contains(nodeType, " join")
	}
}

func isAppendPlanNode(node *sqlplan.PlanNode) bool {
	if node == nil {
		return false
	}
	nodeType := strings.ToLower(strings.TrimSpace(node.NodeType))
	return nodeType == "append" || nodeType == "merge append"
}

func countPartitionScanChildren(node *sqlplan.PlanNode) int {
	if node == nil {
		return 0
	}
	count := 0
	for _, child := range node.Children {
		if child == nil {
			continue
		}
		if isAppendPlanNode(child) {
			count += countPartitionScanChildren(child)
			continue
		}
		if child.Relation != "" || strings.Contains(strings.ToLower(child.NodeType), "scan") {
			count++
		}
	}
	return count
}

func (ctx *dynamicContext) hasPartitionedPlanChildren(node *sqlplan.PlanNode) bool {
	if ctx == nil || node == nil {
		return false
	}
	for _, child := range node.Children {
		if child == nil {
			continue
		}
		if table := ctx.tables.byPlanRelation(child.Relation, child.Alias); table != nil && table != ctx.primaryTable() {
			return true
		}
	}
	return false
}

func (ctx *dynamicContext) whereColumnsForTable(table *sqlmeta.TableInfo, relation, alias string) []string {
	if ctx == nil || ctx.facts == nil {
		return nil
	}
	var columns []string
	for _, col := range ctx.facts.WhereCols {
		if col.Name == "" {
			continue
		}
		if table != nil && !ctx.columnBelongsToTable(col, table, relation, alias) {
			continue
		}
		if table != nil && table.HasBtreeIndexOnColumn(col.Name) {
			continue
		}
		columns = append(columns, col.Name)
	}
	return uniqueNonEmpty(columns)
}

func (ctx *dynamicContext) leadingWhereColumnsForTable(table *sqlmeta.TableInfo) []string {
	if ctx == nil || ctx.facts == nil || table == nil {
		return nil
	}
	var columns []string
	for _, col := range ctx.facts.WhereCols {
		if col.Name != "" && ctx.columnBelongsToTable(col, table, "", "") {
			columns = append(columns, col.Name)
		}
	}
	return uniqueNonEmpty(columns)
}

func (ctx *dynamicContext) orderColumnsForTable(table *sqlmeta.TableInfo) []string {
	if ctx == nil || ctx.facts == nil {
		return nil
	}
	var columns []string
	for _, col := range ctx.facts.OrderBy {
		if col.Name == "" {
			continue
		}
		if table != nil && !ctx.columnBelongsToTable(col, table, "", "") {
			continue
		}
		columns = append(columns, col.Name)
	}
	return uniqueNonEmpty(columns)
}

func (ctx *dynamicContext) groupColumnsForTable(table *sqlmeta.TableInfo) []string {
	if ctx == nil || ctx.facts == nil {
		return nil
	}
	var columns []string
	for _, col := range ctx.facts.GroupBy {
		if col.Name == "" {
			continue
		}
		if table != nil && !ctx.columnBelongsToTable(col, table, "", "") {
			continue
		}
		columns = append(columns, col.Name)
	}
	return uniqueNonEmpty(columns)
}

func (ctx *dynamicContext) joinColumnsForTable(table *sqlmeta.TableInfo, relation, alias string) []string {
	if ctx == nil || ctx.facts == nil {
		return nil
	}
	var columns []string
	for _, join := range ctx.facts.Joins {
		for _, pair := range join.Columns {
			if pair.Left.Name != "" && (table == nil || ctx.joinColumnBelongsToPlanTable(pair.Left, table, relation, alias)) {
				columns = append(columns, pair.Left.Name)
			}
			if pair.Right.Name != "" && (table == nil || ctx.joinColumnBelongsToPlanTable(pair.Right, table, relation, alias)) {
				columns = append(columns, pair.Right.Name)
			}
		}
		for _, col := range join.UsingCols {
			if col.Name != "" && (table == nil || ctx.joinColumnBelongsToPlanTable(col, table, relation, alias)) {
				columns = append(columns, col.Name)
			}
		}
	}
	return uniqueNonEmpty(columns)
}

func (ctx *dynamicContext) joinColumnBelongsToPlanTable(col sqlfacts.ColumnRef, table *sqlmeta.TableInfo, relation, alias string) bool {
	if table == nil {
		return true
	}
	if col.Table != "" {
		return ctx.tables.byFactName(col.Table) == table
	}
	return ctx.columnBelongsToTable(col, table, relation, alias)
}

func (ctx *dynamicContext) columnBelongsToTable(col sqlfacts.ColumnRef, table *sqlmeta.TableInfo, relation, alias string) bool {
	if table == nil {
		return true
	}
	if col.Table == "" {
		return table.GetColumn(col.Name) != nil
	}
	candidates := []string{col.Table, relation, alias, table.GetTableName(), table.GetSchemaName() + "." + table.GetTableName()}
	for _, candidate := range candidates {
		if candidate != "" && ctx.tables.byFactName(candidate) == table {
			return true
		}
	}
	return false
}

func (ctx *dynamicContext) indexSuggestionsForColumns(rule string, table *sqlmeta.TableInfo, columns []string, priority int) []*Suggestion {
	sug := ctx.indexSuggestion(rule, table, columns, priority)
	if sug == nil {
		return nil
	}
	return []*Suggestion{sug}
}

func (ctx *dynamicContext) indexSuggestion(rule string, table *sqlmeta.TableInfo, columns []string, priority int) *Suggestion {
	columns = uniqueNonEmpty(columns)
	if table == nil || len(columns) == 0 {
		return nil
	}
	indexName := fmt.Sprintf("idx_%s_%s", cleanIdent(table.GetTableName()), strings.Join(cleanIdents(columns), "_"))
	command := fmt.Sprintf("CREATE INDEX %s ON %s (%s)", indexName, tableNameSQL(table), strings.Join(columns, ", "))
	return &Suggestion{
		ID:       fmt.Sprintf("%s.suggestion.%s", rule, indexName),
		IssueID:  rule,
		Message:  ctx.localize(pgCreateIndexSuggestionMessage, nil),
		Basis:    ctx.localize(pgCreateIndexSuggestionBasis, nil),
		Reason:   ctx.localize(pgCreateIndexSuggestionReason, nil),
		Risk:     ctx.localize(pgCreateIndexSuggestionRisk, nil),
		Priority: priority,
		Actions: []*coreaction.SugAction{{
			Kind:    coreaction.ActionSQLCommand,
			Command: command,
			Target:  tableNameSQL(table),
		}},
		Meta: map[string]any{
			"index_type": "btree",
			"columns":    columns,
		},
	}
}

func (ctx *dynamicContext) expressionIndexSuggestion(table *sqlmeta.TableInfo, op sqlfacts.ColumnOpFact, expr string) *Suggestion {
	if table == nil || expr == "" {
		return nil
	}
	indexName := fmt.Sprintf("idx_%s_%s_expr", cleanIdent(table.GetTableName()), cleanIdent(op.Column.Name))
	command := fmt.Sprintf("CREATE INDEX %s ON %s ((%s))", indexName, tableNameSQL(table), expr)
	return &Suggestion{
		ID:       fmt.Sprintf("%s.suggestion.%s", ruleExpressionIndexCandidate, indexName),
		IssueID:  ruleExpressionIndexCandidate,
		Message:  ctx.localize(pgExpressionIndexSuggestionMessage, nil),
		Basis:    ctx.localize(pgExpressionIndexSuggestionBasis, nil),
		Reason:   ctx.localize(pgExpressionIndexSuggestionReason, nil),
		Risk:     ctx.localize(pgCreateIndexSuggestionRisk, nil),
		Priority: 7,
		Actions: []*coreaction.SugAction{{
			Kind:    coreaction.ActionSQLCommand,
			Command: command,
			Target:  tableNameSQL(table),
		}},
		Meta: map[string]any{
			"index_type": "btree",
			"expression": expr,
		},
	}
}

func (ctx *dynamicContext) partialIndexSuggestion(table *sqlmeta.TableInfo, column, predicate string) *Suggestion {
	if table == nil || column == "" || predicate == "" {
		return nil
	}
	indexName := fmt.Sprintf("idx_%s_%s_partial", cleanIdent(table.GetTableName()), cleanIdent(column))
	command := fmt.Sprintf("CREATE INDEX %s ON %s (%s) WHERE %s", indexName, tableNameSQL(table), column, predicate)
	return &Suggestion{
		ID:       fmt.Sprintf("%s.suggestion.%s", rulePartialIndexCandidate, indexName),
		IssueID:  rulePartialIndexCandidate,
		Message:  ctx.localize(pgPartialIndexSuggestionMessage, nil),
		Basis:    ctx.localize(pgPartialIndexSuggestionBasis, nil),
		Reason:   ctx.localize(pgPartialIndexSuggestionReason, nil),
		Risk:     ctx.localize(pgPartialIndexSuggestionRisk, nil),
		Priority: 5,
		Actions: []*coreaction.SugAction{{
			Kind:    coreaction.ActionSQLCommand,
			Command: command,
			Target:  tableNameSQL(table),
		}},
		Meta: map[string]any{
			"index_type": "btree",
			"predicate":  predicate,
			"columns":    []string{column},
		},
	}
}

func (ctx *dynamicContext) trigramIndexSuggestion(table *sqlmeta.TableInfo, column string) *Suggestion {
	if table == nil || column == "" {
		return nil
	}
	indexName := fmt.Sprintf("idx_%s_%s_trgm", cleanIdent(table.GetTableName()), cleanIdent(column))
	command := fmt.Sprintf("CREATE EXTENSION IF NOT EXISTS pg_trgm; CREATE INDEX %s ON %s USING gin (%s gin_trgm_ops)", indexName, tableNameSQL(table), column)
	return &Suggestion{
		ID:       fmt.Sprintf("%s.suggestion.%s", ruleTrgmLikeCandidate, indexName),
		IssueID:  ruleTrgmLikeCandidate,
		Message:  ctx.localize(pgTrgmIndexSuggestionMessage, nil),
		Basis:    ctx.localize(pgTrgmIndexSuggestionBasis, nil),
		Reason:   ctx.localize(pgTrgmIndexSuggestionReason, nil),
		Risk:     ctx.localize(pgTrgmIndexSuggestionRisk, nil),
		Priority: 7,
		Actions: []*coreaction.SugAction{{
			Kind:    coreaction.ActionSQLCommand,
			Command: command,
			Target:  tableNameSQL(table),
		}},
		Meta: map[string]any{
			"index_type": "gin",
			"opclass":    "gin_trgm_ops",
			"extension":  "pg_trgm",
			"columns":    []string{column},
		},
	}
}

func (ctx *dynamicContext) jsonbGINIndexSuggestion(table *sqlmeta.TableInfo, column, operation string) *Suggestion {
	if table == nil || column == "" {
		return nil
	}
	opclass := "jsonb_ops"
	if operation == "@>" || operation == "@?" || operation == "@@" {
		opclass = "jsonb_path_ops"
	}
	indexName := fmt.Sprintf("idx_%s_%s_gin", cleanIdent(table.GetTableName()), cleanIdent(column))
	command := fmt.Sprintf("CREATE INDEX %s ON %s USING gin (%s %s)", indexName, tableNameSQL(table), column, opclass)
	return &Suggestion{
		ID:       fmt.Sprintf("%s.suggestion.%s", ruleJSONBGINCandidate, indexName),
		IssueID:  ruleJSONBGINCandidate,
		Message:  ctx.localize(pgJSONBGINIndexSuggestionMessage, nil),
		Basis:    ctx.localize(pgJSONBGINIndexSuggestionBasis, nil),
		Reason:   ctx.localize(pgJSONBGINIndexSuggestionReason, nil),
		Risk:     ctx.localize(pgCreateIndexSuggestionRisk, nil),
		Priority: 7,
		Actions: []*coreaction.SugAction{{
			Kind:    coreaction.ActionSQLCommand,
			Command: command,
			Target:  tableNameSQL(table),
		}},
		Meta: map[string]any{
			"index_type": "gin",
			"opclass":    opclass,
			"columns":    []string{column},
		},
	}
}

func (ctx *dynamicContext) analyzeTableSuggestion(table *sqlmeta.TableInfo) *Suggestion {
	if table == nil {
		return nil
	}
	command := fmt.Sprintf("ANALYZE %s", tableNameSQL(table))
	return &Suggestion{
		ID:       fmt.Sprintf("%s.suggestion.%s", ruleStaleStatistics, cleanIdent(table.GetTableName())),
		IssueID:  ruleStaleStatistics,
		Message:  ctx.localize(pgAnalyzeTableSuggestionMessage, nil),
		Basis:    ctx.localize(pgAnalyzeTableSuggestionBasis, nil),
		Reason:   ctx.localize(pgAnalyzeTableSuggestionReason, nil),
		Risk:     ctx.localize(pgAnalyzeTableSuggestionRisk, nil),
		Priority: 6,
		Actions: []*coreaction.SugAction{{
			Kind:    coreaction.ActionSQLCommand,
			Command: command,
			Target:  tableNameSQL(table),
		}},
	}
}

type tableCatalog struct {
	ordered []*sqlmeta.TableInfo
	byKey   map[string]*sqlmeta.TableInfo
}

func newTableCatalog(facts *sqlfacts.StatementFacts, tables map[string]*sqlmeta.TableInfo) *tableCatalog {
	c := &tableCatalog{byKey: make(map[string]*sqlmeta.TableInfo)}
	seen := make(map[*sqlmeta.TableInfo]bool)
	for key, table := range tables {
		if table == nil {
			continue
		}
		c.add(key, table)
		if !seen[table] {
			c.ordered = append(c.ordered, table)
			seen[table] = true
		}
	}
	if facts != nil {
		for _, ref := range facts.Tables {
			table := c.byTableRef(ref)
			if table == nil {
				table = c.byFactName(ref.Name)
			}
			if table == nil {
				continue
			}
			c.add(ref.Name, table)
			c.add(ref.EffectiveName(), table)
			if ref.Schema != "" {
				c.add(ref.Schema+"."+ref.Name, table)
			}
		}
	}
	return c
}

func (c *tableCatalog) add(key string, table *sqlmeta.TableInfo) {
	if c == nil || table == nil {
		return
	}
	for _, k := range tableKeys(key, table) {
		c.byKey[strings.ToLower(k)] = table
	}
}

func (c *tableCatalog) byTableRef(ref sqlfacts.TableRef) *sqlmeta.TableInfo {
	if c == nil {
		return nil
	}
	for _, key := range []string{ref.Schema + "." + ref.Name, ref.Name, ref.EffectiveName()} {
		if table := c.byFactName(key); table != nil {
			return table
		}
	}
	return nil
}

func (c *tableCatalog) byColumnRef(col sqlfacts.ColumnRef) *sqlmeta.TableInfo {
	if c == nil {
		return nil
	}
	for _, key := range []string{col.Schema + "." + col.Table, col.Table} {
		if table := c.byFactName(key); table != nil {
			return table
		}
	}
	if col.Name != "" {
		var found *sqlmeta.TableInfo
		for _, table := range c.ordered {
			if table.GetColumn(col.Name) != nil {
				if found != nil {
					return nil
				}
				found = table
			}
		}
		return found
	}
	return nil
}

func (c *tableCatalog) byPlanRelation(relation, alias string) *sqlmeta.TableInfo {
	if c == nil {
		return nil
	}
	for _, key := range []string{relation, alias} {
		if table := c.byFactName(key); table != nil {
			return table
		}
	}
	return nil
}

func (c *tableCatalog) byFactName(name string) *sqlmeta.TableInfo {
	if c == nil || name == "" {
		return nil
	}
	return c.byKey[strings.ToLower(name)]
}

func (c *tableCatalog) first() *sqlmeta.TableInfo {
	if c == nil || len(c.ordered) == 0 {
		return nil
	}
	return c.ordered[0]
}

func tableKeys(key string, table *sqlmeta.TableInfo) []string {
	var keys []string
	if key != "" {
		keys = append(keys, key)
	}
	if table != nil {
		if table.GetTableName() != "" {
			keys = append(keys, table.GetTableName())
		}
		if table.GetSchemaName() != "" && table.GetTableName() != "" {
			keys = append(keys, table.GetSchemaName()+"."+table.GetTableName())
		}
	}
	return keys
}

func tableResource(table *sqlmeta.TableInfo, relation string) *coreresource.ResourceRef {
	names := []string{}
	if table != nil {
		if table.GetSchemaName() != "" {
			names = append(names, table.GetSchemaName())
		}
		if table.GetTableName() != "" {
			names = append(names, table.GetTableName())
		}
	} else if relation != "" {
		names = append(names, relation)
	}
	return &coreresource.ResourceRef{Engine: "postgresql", Kind: coreresource.ResourceTable, Names: names}
}

func cteResource(name string) *coreresource.ResourceRef {
	names := []string{}
	if name != "" {
		names = append(names, name)
	}
	return &coreresource.ResourceRef{Engine: "postgresql", Kind: coreresource.ResourceTable, Names: names}
}

func planCTEName(node *sqlplan.PlanNode) string {
	if node == nil {
		return ""
	}
	if rawName := rawString(node.Raw, "CTE Name"); rawName != "" {
		return rawName
	}
	if node.Relation != "" {
		return node.Relation
	}
	return node.Alias
}

func planActualLoops(node *sqlplan.PlanNode) int64 {
	if node == nil {
		return 0
	}
	return rawInt64(node.Raw, "Actual Loops")
}

func planActualRows(node *sqlplan.PlanNode) int64 {
	if node == nil {
		return 0
	}
	return rawInt64(node.Raw, "Actual Rows")
}

func estimatedOrActualRows(node *sqlplan.PlanNode) int64 {
	if node == nil {
		return 0
	}
	return maxInt64(node.PlanRows, planActualRows(node))
}

func planTempBlocks(node *sqlplan.PlanNode) (int64, int64) {
	if node == nil {
		return 0, 0
	}
	read := rawInt64(node.Raw, "Temp Read Blocks")
	written := rawInt64(node.Raw, "Temp Written Blocks")
	if read == 0 {
		read = rawInt64(node.Raw, "Shared Temp Read Blocks")
	}
	if written == 0 {
		written = rawInt64(node.Raw, "Shared Temp Written Blocks")
	}
	return read, written
}

func isHashPlanNode(node *sqlplan.PlanNode) bool {
	if node == nil {
		return false
	}
	nodeType := strings.ToLower(strings.TrimSpace(node.NodeType))
	return nodeType == "hash" || strings.Contains(nodeType, "hash")
}

func isHashAggregateNode(node *sqlplan.PlanNode) bool {
	if node == nil {
		return false
	}
	nodeType := strings.ToLower(strings.TrimSpace(node.NodeType))
	if nodeType == "hashaggregate" || nodeType == "hash aggregate" {
		return true
	}
	if nodeType == "aggregate" && strings.EqualFold(rawString(node.Raw, "Strategy"), "Hashed") {
		return true
	}
	return strings.Contains(nodeType, "hashaggregate") || strings.Contains(nodeType, "hash aggregate")
}

func rawString(raw any, key string) string {
	values, ok := raw.(map[string]any)
	if !ok {
		return ""
	}
	value, _ := values[key].(string)
	return value
}

func rawInt64(raw any, key string) int64 {
	values, ok := raw.(map[string]any)
	if !ok {
		return 0
	}
	switch value := values[key].(type) {
	case int:
		return int64(value)
	case int64:
		return value
	case float64:
		return int64(value)
	case json.Number:
		n, _ := value.Int64()
		return n
	default:
		return 0
	}
}

func hasRawKey(raw any, key string) bool {
	values, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	_, ok = values[key]
	return ok
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func tableRows(table *sqlmeta.TableInfo) int64 {
	if table == nil {
		return 0
	}
	return table.GetTableRows()
}

func isPostgresGeneratedIDColumn(col *sqlmeta.ColumnMeta) bool {
	if col == nil {
		return false
	}
	if col.Identity {
		return true
	}
	return strings.Contains(strings.ToLower(col.Default), "nextval(")
}

var varcharLengthPattern = regexp.MustCompile(`(?i)^(?:character varying|varchar|character|char)\((\d+)\)$`)

func orderByColumnWidth(col *sqlmeta.ColumnMeta, stats *sqlmeta.ColumnStats) (int64, string) {
	if stats != nil && stats.AvgWidth > 0 {
		return stats.AvgWidth, ""
	}
	if col == nil {
		return 0, ""
	}
	dataType := strings.ToLower(strings.TrimSpace(col.DataType))
	if dataType == "text" || dataType == "json" || dataType == "jsonb" || dataType == "bytea" {
		return 0, "variable_width_type"
	}
	if match := varcharLengthPattern.FindStringSubmatch(dataType); len(match) == 2 {
		var width int64
		fmt.Sscanf(match[1], "%d", &width)
		return width, ""
	}
	return 0, ""
}

func canonicalPostgresType(dataType string) string {
	dataType = strings.ToLower(strings.TrimSpace(dataType))
	dataType = strings.TrimPrefix(dataType, "pg_catalog.")
	if idx := strings.Index(dataType, "("); idx >= 0 {
		dataType = strings.TrimSpace(dataType[:idx])
	}
	switch dataType {
	case "int2":
		return "smallint"
	case "int4":
		return "integer"
	case "int8":
		return "bigint"
	case "float4":
		return "real"
	case "float8":
		return "double precision"
	case "bool":
		return "boolean"
	case "varchar":
		return "character varying"
	case "bpchar", "char":
		return "character"
	case "timestamptz":
		return "timestamp with time zone"
	case "timestamp":
		return "timestamp without time zone"
	case "timetz":
		return "time with time zone"
	case "time":
		return "time without time zone"
	default:
		return dataType
	}
}

func hasBtreeIndexStartingWith(table *sqlmeta.TableInfo, column string) bool {
	if table == nil || column == "" {
		return false
	}
	for _, idx := range table.GetIndexesByFirstCol(column) {
		if idx != nil && isBtreeIndex(idx.Meta) {
			return true
		}
	}
	return false
}

func isBtreeIndex(idx *sqlmeta.IndexMeta) bool {
	return idx != nil && strings.EqualFold(idx.IndexType, "btree")
}

func castedIndexedColumnsInFilter(table *sqlmeta.TableInfo, filter, indexCond string) []*sqlmeta.ColumnMeta {
	if table == nil || table.Meta == nil || filter == "" {
		return nil
	}
	var columns []*sqlmeta.ColumnMeta
	for _, col := range table.Meta.Columns {
		if col == nil || col.Name == "" || !table.HasBtreeIndexOnColumn(col.Name) {
			continue
		}
		if !columnCastedInExpression(filter, col.Name) || columnCastedInExpression(indexCond, col.Name) {
			continue
		}
		columns = append(columns, col)
	}
	return columns
}

func columnCastedInExpression(expr, column string) bool {
	if expr == "" || column == "" {
		return false
	}
	quotedColumn := regexp.QuoteMeta(column)
	patterns := []string{
		`(?i)\(\s*(?:(?:"?[a-z_][a-z0-9_]*"?\.)?)"?` + quotedColumn + `"?\s*\)::\s*"?[a-z_][a-z0-9_ ]*"?`,
		`(?i)cast\s*\(\s*(?:(?:"?[a-z_][a-z0-9_]*"?\.)?)"?` + quotedColumn + `"?\s+as\s+[^)]+\)`,
	}
	for _, pattern := range patterns {
		if regexp.MustCompile(pattern).FindString(expr) != "" {
			return true
		}
	}
	return false
}

func expressionMentionsColumn(expr, column string) bool {
	if expr == "" || column == "" {
		return false
	}
	quotedColumn := regexp.QuoteMeta(column)
	pattern := `(?i)(^|[^a-z0-9_])"?` + quotedColumn + `"?([^a-z0-9_]|$)`
	return regexp.MustCompile(pattern).FindString(expr) != ""
}

func postgresComparisonTypeCompatible(columnType string, valueKind sqlfacts.ValueKind, valueType string) bool {
	columnCategory := postgresTypeCategory(canonicalPostgresType(columnType))
	if valueType != "" && valueKind != sqlfacts.ValueString {
		valueCategory := postgresTypeCategory(canonicalPostgresType(valueType))
		if valueCategory != "" {
			return columnCategory == valueCategory
		}
	}
	switch valueKind {
	case sqlfacts.ValueString:
		return columnCategory == "string"
	case sqlfacts.ValueInteger, sqlfacts.ValueFloat:
		return columnCategory == "numeric"
	case sqlfacts.ValueBoolean:
		return columnCategory == "boolean"
	default:
		return true
	}
}

func postgresTypeCategory(dataType string) string {
	switch dataType {
	case "text", "character varying", "character", "name", "citext":
		return "string"
	case "smallint", "integer", "bigint", "real", "double precision", "numeric", "decimal":
		return "numeric"
	case "boolean":
		return "boolean"
	case "date", "timestamp without time zone", "timestamp with time zone", "time without time zone", "time with time zone", "interval":
		return "datetime"
	default:
		return dataType
	}
}

func postgresExpressionIndexExpr(op sqlfacts.ColumnOpFact) string {
	column := op.Column.Name
	if column == "" {
		return ""
	}
	operation := strings.TrimSpace(op.Operation)
	switch op.Kind {
	case sqlfacts.ExprFunction:
		if fn := operationFunctionName(operation); fn != "" {
			return fmt.Sprintf("%s(%s)", fn, column)
		}
	case sqlfacts.ExprCast:
		if strings.EqualFold(operation, "collate") {
			return ""
		}
		return fmt.Sprintf("(%s)::text", column)
	case sqlfacts.ExprOperator:
		if isJSONBOperator(operation) {
			return ""
		}
		return fmt.Sprintf("(%s %s)", column, operation)
	}
	return ""
}

func operationFunctionName(operation string) string {
	operation = strings.TrimSpace(operation)
	if operation == "" {
		return ""
	}
	if idx := strings.Index(operation, "("); idx > 0 {
		return cleanFunctionName(operation[:idx])
	}
	return cleanFunctionName(operation)
}

func cleanFunctionName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.Trim(name, `"`)
	for _, r := range name {
		if !(r == '_' || r == '.' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return ""
		}
	}
	return name
}

func expressionIndexMatches(table *sqlmeta.TableInfo, op sqlfacts.ColumnOpFact) bool {
	if table == nil || table.Meta == nil || op.Column.Name == "" {
		return false
	}
	fn := strings.ToLower(operationFunctionName(op.Operation))
	for _, idx := range table.Meta.Indexes {
		if idx == nil || idx.Expression == "" {
			continue
		}
		expr := strings.ToLower(idx.Expression)
		if fn != "" && strings.Contains(expr, fn+"(") && expressionMentionsColumn(expr, op.Column.Name) {
			return true
		}
		if fn == "" && expressionMentionsColumn(expr, op.Column.Name) && strings.Contains(expr, strings.ToLower(strings.TrimSpace(op.Operation))) {
			return true
		}
	}
	return false
}

func partialIndexCandidateTable(table *sqlmeta.TableInfo) bool {
	return table != nil && table.Meta != nil && tableRows(table) >= 10000
}

func hasPartialIndexPredicateOnColumn(table *sqlmeta.TableInfo, column string) bool {
	if table == nil || table.Meta == nil || column == "" {
		return false
	}
	for _, idx := range table.Meta.Indexes {
		if idx == nil || idx.Predicate == "" {
			continue
		}
		if expressionMentionsColumn(idx.Predicate, column) {
			return true
		}
	}
	return false
}

func nullFraction(stats *sqlmeta.ColumnStats) float64 {
	if stats == nil {
		return 0
	}
	return stats.NullFraction
}

func hasTrigramIndexOnColumn(table *sqlmeta.TableInfo, column string) bool {
	if table == nil || table.Meta == nil || column == "" {
		return false
	}
	for _, idx := range table.Meta.Indexes {
		if idx == nil || !(strings.EqualFold(idx.IndexType, "gin") || strings.EqualFold(idx.IndexType, "gist")) {
			continue
		}
		for _, col := range idx.Columns {
			if !strings.EqualFold(col.Name, column) {
				continue
			}
			opclass := strings.ToLower(col.OpClass)
			if opclass == "gin_trgm_ops" || opclass == "gist_trgm_ops" || strings.Contains(opclass, "trgm") {
				return true
			}
		}
	}
	return false
}

func isJSONBOperator(operation string) bool {
	switch strings.TrimSpace(operation) {
	case "@>", "<@", "?", "?|", "?&", "@?", "@@":
		return true
	default:
		return false
	}
}

func hasJSONBGINIndexOnColumn(table *sqlmeta.TableInfo, column string) bool {
	if table == nil || table.Meta == nil || column == "" {
		return false
	}
	for _, idx := range table.Meta.Indexes {
		if idx == nil || !strings.EqualFold(idx.IndexType, "gin") {
			continue
		}
		for _, col := range idx.Columns {
			if strings.EqualFold(col.Name, column) {
				opclass := strings.ToLower(col.OpClass)
				return opclass == "" || strings.Contains(opclass, "jsonb")
			}
		}
	}
	return false
}

func collationsConflict(left, right string) bool {
	left = strings.TrimSpace(left)
	right = strings.TrimSpace(right)
	if left == "" || right == "" {
		return false
	}
	return !strings.EqualFold(left, right)
}

func mostRecentAnalyze(stats *sqlmeta.TableStats) time.Time {
	if stats == nil {
		return time.Time{}
	}
	if stats.LastAutoAnalyze.After(stats.LastAnalyze) {
		return stats.LastAutoAnalyze
	}
	return stats.LastAnalyze
}

func tableNameSQL(table *sqlmeta.TableInfo) string {
	if table == nil {
		return ""
	}
	if table.GetSchemaName() != "" {
		return table.GetSchemaName() + "." + table.GetTableName()
	}
	return table.GetTableName()
}

var nonIdentChar = regexp.MustCompile(`[^a-zA-Z0-9_]+`)

func cleanIdent(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	value = nonIdentChar.ReplaceAllString(value, "_")
	value = strings.Trim(value, "_")
	if value == "" {
		return "col"
	}
	return value
}

func cleanIdents(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, cleanIdent(value))
	}
	return out
}

func uniqueNonEmpty(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		key := strings.ToLower(value)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, value)
	}
	return out
}

func columnsFromPlanKeys(keys []string) []string {
	var columns []string
	for _, key := range keys {
		key = strings.TrimSpace(key)
		key = strings.TrimSuffix(key, " DESC")
		key = strings.TrimSuffix(key, " ASC")
		if idx := strings.LastIndex(key, "."); idx >= 0 {
			key = key[idx+1:]
		}
		columns = append(columns, key)
	}
	return uniqueNonEmpty(columns)
}

func dedupeIssues(issues []*Issue) []*Issue {
	byID := make(map[string]*Issue, len(issues))
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		byID[issue.ID] = issue
	}
	out := make([]*Issue, 0, len(byID))
	for _, issue := range byID {
		out = append(out, issue)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out
}
