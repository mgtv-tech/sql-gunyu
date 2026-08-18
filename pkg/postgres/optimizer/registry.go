package optimizer

import (
	corerule "git.imgo.tv/ft/sql-gunyu/pkg/internal/core/rule"
	sqlfacts "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/facts"
	sqlmeta "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/meta"
	sqlplan "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/plan"
	sqlrules "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/rules"
)

const (
	rulePhaseStatic   = "static"
	rulePhasePlan     = "plan"
	rulePhaseMetadata = "metadata"
)

func defaultRegistry() *corerule.Registry {
	registry := corerule.NewRegistry()
	for _, rule := range sqlrules.DefaultRules() {
		registry.Register(sqlFactsRule{rule: rule})
	}
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptorWithAliases(ruleSeqScanLargeTable, rulePhasePlan, 90,
			[]string{"table_index", "table_index.full_scan", "TABLE_INDEX_FULL_SCAN", "join", "join.full_scan", "JOIN_FULL_SCAN"},
			corerule.CapabilityPlan, corerule.CapabilityMetadata),
		analyze: (*dynamicContext).checkSeqScanLargeTable,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptorWithAliases(ruleSortLargeRows, rulePhasePlan, 80,
			[]string{"sort_group", "sort_group.filesort"},
			corerule.CapabilityPlan, corerule.CapabilityFacts, corerule.CapabilityMetadata),
		analyze: (*dynamicContext).checkSortLargeRows,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptorWithAliases(ruleExternalSortSpill, rulePhasePlan, 88,
			[]string{"sort_group", "sort_group.filesort"},
			corerule.CapabilityPlan),
		analyze: (*dynamicContext).checkExternalSortSpill,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptorWithAliases(ruleHashSpill, rulePhasePlan, 87,
			[]string{"sort_group", "sort_group.temp_table"},
			corerule.CapabilityPlan),
		analyze: (*dynamicContext).checkHashSpill,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptorWithAliases(ruleHashAggregateLarge, rulePhasePlan, 78,
			[]string{"sort_group", "sort_group.temp_table"},
			corerule.CapabilityPlan),
		analyze: (*dynamicContext).checkHashAggregateLarge,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptorWithAliases(ruleMaterializeLargeRows, rulePhasePlan, 76,
			[]string{"sort_group", "sort_group.temp_table"},
			corerule.CapabilityPlan),
		analyze: (*dynamicContext).checkMaterializeLargeRows,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptorWithAliases(ruleWindowSortLarge, rulePhasePlan, 75,
			[]string{"sort_group", "sort_group.filesort"},
			corerule.CapabilityPlan, corerule.CapabilityFacts, corerule.CapabilityMetadata),
		analyze: (*dynamicContext).checkWindowSortLarge,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptorWithAliases(rulePartitionPruningMissed, rulePhasePlan, 74,
			[]string{"table_index", "table_index.full_scan"},
			corerule.CapabilityPlan, corerule.CapabilityFacts, corerule.CapabilityMetadata),
		analyze: (*dynamicContext).checkPartitionPruningMissed,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptorWithAliases(ruleNestedLoopInnerLargeScan, rulePhasePlan, 86,
			[]string{"join", "join.full_scan", "JOIN_FULL_SCAN"},
			corerule.CapabilityPlan, corerule.CapabilityFacts, corerule.CapabilityMetadata),
		analyze: (*dynamicContext).checkNestedLoopInnerLargeScan,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptorWithAliases(ruleHashJoinBuildSideLarge, rulePhasePlan, 84,
			[]string{"join", "join.buffer", "JOIN_BUFFER"},
			corerule.CapabilityPlan, corerule.CapabilityFacts, corerule.CapabilityMetadata),
		analyze: (*dynamicContext).checkHashJoinBuildSideLarge,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptorWithAliases(ruleJoinRowEstimationSkew, rulePhasePlan, 83,
			[]string{"join", "stale_statistics"},
			corerule.CapabilityPlan),
		analyze: (*dynamicContext).checkJoinRowEstimationSkew,
	})
	registry.Register(pgDynamicRule{
		desc: corerule.Descriptor{
			ID:        ruleCTERecursiveNoLimit,
			Aliases:   []string{"cte", "CTE_RECURSIVE_NO_LIMIT"},
			Engine:    "postgresql",
			Category:  "reliability",
			Phase:     rulePhaseStatic,
			Requires:  []corerule.Capability{corerule.CapabilityFacts},
			DefaultOn: true,
			Priority:  86,
		},
		analyze: (*dynamicContext).checkCTERecursiveNoLimit,
	})
	registry.Register(pgDynamicRule{
		desc: corerule.Descriptor{
			ID:        ruleCTEMaterializedSingleRef,
			Aliases:   []string{"cte_materialized_single_ref", "cte", "pg.cte_materialized_single_ref"},
			Engine:    "postgresql",
			Category:  "performance",
			Phase:     rulePhaseStatic,
			Requires:  []corerule.Capability{corerule.CapabilityFacts},
			DefaultOn: true,
			Priority:  74,
		},
		analyze: (*dynamicContext).checkCTEMaterializedSingleRef,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptorWithAliases(ruleCorrelatedSubplanLoops, rulePhasePlan, 86,
			[]string{"subquery", "subquery.dependent", "DEPENDENT_SUBQUERY"},
			corerule.CapabilityPlan),
		analyze: (*dynamicContext).checkCorrelatedSubplanLoops,
	})
	registry.Register(pgDynamicRule{
		desc: corerule.Descriptor{
			ID:        ruleSubqueryNotInNull,
			Aliases:   []string{"subquery", "subquery.not_in_null", "SUBQUERY_NOT_IN_NULL", "NOT_IN_NULL"},
			Engine:    "postgresql",
			Category:  "reliability",
			Phase:     rulePhaseMetadata,
			Requires:  []corerule.Capability{corerule.CapabilityFacts},
			DefaultOn: true,
			Priority:  85,
		},
		analyze: (*dynamicContext).checkSubqueryNotInNull,
	})
	registry.Register(pgDynamicRule{
		desc: corerule.Descriptor{
			ID:        ruleJoinMissingIndex,
			Aliases:   []string{"join_missing_index", "join", "join_static", "join_static.on_not_index", "join.no_index"},
			Engine:    "postgresql",
			Category:  "performance",
			Phase:     rulePhaseMetadata,
			Requires:  []corerule.Capability{corerule.CapabilityFacts, corerule.CapabilityMetadata},
			DefaultOn: true,
			Priority:  85,
		},
		analyze: (*dynamicContext).checkJoinMissingIndex,
	})
	registry.Register(pgDynamicRule{
		desc: corerule.Descriptor{
			ID:        ruleJoinColumnTypeMismatch,
			Aliases:   []string{"join_column_type_mismatch", "join_static", "join_static.on_col_type", "JOIN_ON_COL_TYPE_MISMATCH"},
			Engine:    "postgresql",
			Category:  "performance",
			Phase:     rulePhaseMetadata,
			Requires:  []corerule.Capability{corerule.CapabilityFacts, corerule.CapabilityMetadata},
			DefaultOn: true,
			Priority:  84,
		},
		analyze: (*dynamicContext).checkJoinColumnTypeMismatch,
	})
	registry.Register(pgDynamicRule{
		desc: corerule.Descriptor{
			ID:        ruleOrderByColumnLength,
			Aliases:   []string{"groupby_orderby", "groupby_orderby.orderby_column_length", "ORDERBY_COLUMN_LENGTH"},
			Engine:    "postgresql",
			Category:  "performance",
			Phase:     rulePhaseMetadata,
			Requires:  []corerule.Capability{corerule.CapabilityFacts, corerule.CapabilityMetadata},
			DefaultOn: true,
			Priority:  84,
		},
		analyze: (*dynamicContext).checkOrderByColumnLength,
	})
	registry.Register(pgDynamicRule{
		desc: corerule.Descriptor{
			ID:        ruleWhereIndexInvalidOp,
			Aliases:   []string{"where_index_invalid_op", "where_audit", "where_audit.index_invalid_op", "WHERE_INDEX_INVALID_OP"},
			Engine:    "postgresql",
			Category:  "performance",
			Phase:     rulePhaseMetadata,
			Requires:  []corerule.Capability{corerule.CapabilityFacts, corerule.CapabilityMetadata},
			DefaultOn: true,
			Priority:  84,
		},
		analyze: (*dynamicContext).checkWhereIndexInvalidOp,
	})
	registry.Register(pgDynamicRule{
		desc: corerule.Descriptor{
			ID:        ruleWhereCheckHasIndex,
			Aliases:   []string{"where_check_has_index", "where_audit", "where_audit.check_has_index", "WHERE_CHECK_HAS_INDEX"},
			Engine:    "postgresql",
			Category:  "performance",
			Phase:     rulePhaseMetadata,
			Requires:  []corerule.Capability{corerule.CapabilityFacts, corerule.CapabilityMetadata},
			DefaultOn: true,
			Priority:  83,
		},
		analyze: (*dynamicContext).checkWhereHasIndex,
	})
	registry.Register(pgDynamicRule{
		desc: corerule.Descriptor{
			ID:        ruleWhereCheckIndexValType,
			Aliases:   []string{"where_check_index_val_type", "where_audit", "where_audit.check_index_val_type", "WHERE_CHECK_INDEX_VAL_TYPE"},
			Engine:    "postgresql",
			Category:  "performance",
			Phase:     rulePhaseMetadata,
			Requires:  []corerule.Capability{corerule.CapabilityFacts, corerule.CapabilityMetadata},
			DefaultOn: true,
			Priority:  82,
		},
		analyze: (*dynamicContext).checkWhereIndexValueType,
	})
	registry.Register(pgDynamicRule{
		desc: corerule.Descriptor{
			ID:        ruleWhereCombineIndexLeftmost,
			Aliases:   []string{"where_combine_index_leftmost", "where_audit", "where_audit.combine_index_leftmost", "WHERE_COMBINE_INDEX_LEFTMOST"},
			Engine:    "postgresql",
			Category:  "performance",
			Phase:     rulePhaseMetadata,
			Requires:  []corerule.Capability{corerule.CapabilityFacts, corerule.CapabilityMetadata},
			DefaultOn: true,
			Priority:  81,
		},
		analyze: (*dynamicContext).checkWhereCombineIndexLeftmost,
	})
	registry.Register(pgDynamicRule{
		desc: corerule.Descriptor{
			ID:        ruleInsertAutoIncrement,
			Aliases:   []string{"dml.insert_autoincrement", "INSERT_AUTOINCREMENT"},
			Engine:    "postgresql",
			Category:  "dml",
			Phase:     rulePhaseMetadata,
			Requires:  []corerule.Capability{corerule.CapabilityFacts, corerule.CapabilityMetadata},
			DefaultOn: true,
			Priority:  84,
		},
		analyze: (*dynamicContext).checkInsertAutoIncrement,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptor(ruleFilterAfterIndexScan, rulePhasePlan, 70,
			corerule.CapabilityPlan, corerule.CapabilityFacts, corerule.CapabilityMetadata),
		analyze: (*dynamicContext).checkFilterAfterIndexScan,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptorWithAliases(ruleIndexPoorSelectivity, rulePhasePlan, 69,
			[]string{"table_index", "table_index.poor_selectivity", "TABLE_INDEX_POOR_SELECTIVITY"},
			corerule.CapabilityPlan, corerule.CapabilityMetadata),
		analyze: (*dynamicContext).checkIndexPoorSelectivity,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptorWithAliases(ruleIndexImplicitConversion, rulePhaseMetadata, 69,
			[]string{"table_index", "table_index.implicit_conversion", "TABLE_INDEX_IMPLICIT_CONVERSION"},
			corerule.CapabilityFacts, corerule.CapabilityMetadata),
		analyze: (*dynamicContext).checkIndexImplicitConversion,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptorWithAliases(ruleExpressionIndexCandidate, rulePhaseMetadata, 68,
			[]string{"where_audit", "where_audit.op_on_column", "WHERE_OP_ON_COLUMN"},
			corerule.CapabilityFacts, corerule.CapabilityMetadata),
		analyze: (*dynamicContext).checkExpressionIndexCandidate,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptorWithAliases(rulePartialIndexCandidate, rulePhaseMetadata, 67,
			[]string{"table_index", "where_audit.check_has_index"},
			corerule.CapabilityFacts, corerule.CapabilityMetadata),
		analyze: (*dynamicContext).checkPartialIndexCandidate,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptorWithAliases(ruleTrgmLikeCandidate, rulePhaseMetadata, 67,
			[]string{"where_audit", "where_audit.like_fuzzy_match", "WHERE_LIKE_FUZZY_MATCH"},
			corerule.CapabilityFacts, corerule.CapabilityMetadata),
		analyze: (*dynamicContext).checkTrgmLikeCandidate,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptorWithAliases(ruleJSONBGINCandidate, rulePhaseMetadata, 67,
			[]string{"table_index"},
			corerule.CapabilityFacts, corerule.CapabilityMetadata),
		analyze: (*dynamicContext).checkJSONBGINCandidate,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptorWithAliases(ruleCollationMismatch, rulePhaseMetadata, 66,
			[]string{"join_static", "join_static.on_col_type"},
			corerule.CapabilityMetadata),
		analyze: (*dynamicContext).checkCollationMismatch,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptorWithAliases(ruleStaleStatistics, rulePhaseMetadata, 66,
			[]string{"table_index", "stale_statistics"},
			corerule.CapabilityMetadata),
		analyze: (*dynamicContext).checkStaleStatistics,
	})
	registry.Register(pgDynamicRule{
		desc: corerule.Descriptor{
			ID:        ruleCTEScanLargeRows,
			Aliases:   []string{"cte_scan_large_rows", "cte", "pg.cte_scan_large_rows"},
			Engine:    "postgresql",
			Category:  "performance",
			Phase:     rulePhasePlan,
			Requires:  []corerule.Capability{corerule.CapabilityPlan},
			DefaultOn: true,
			Priority:  68,
		},
		analyze: (*dynamicContext).checkCTEScanLargeRows,
	})
	registry.Register(pgDynamicRule{
		desc: dynamicRuleDescriptor(ruleBitmapHeapScanHeavy, rulePhasePlan, 60,
			corerule.CapabilityPlan, corerule.CapabilityFacts, corerule.CapabilityMetadata),
		analyze: (*dynamicContext).checkBitmapHeapScanHeavy,
	})
	return registry
}

type sqlFactsRule struct {
	rule sqlrules.Rule
}

func (r sqlFactsRule) Name() string {
	if r.rule == nil {
		return ""
	}
	return r.rule.Name()
}

func (r sqlFactsRule) Descriptor() corerule.Descriptor {
	name := r.Name()
	return corerule.Descriptor{
		ID:        name,
		Aliases:   sqlFactAliases(name),
		Engine:    "sql",
		Category:  "sql",
		Phase:     rulePhaseStatic,
		Requires:  []corerule.Capability{corerule.CapabilityFacts},
		DefaultOn: true,
		Priority:  100,
	}
}

func sqlFactAliases(name string) []string {
	aliases := make([]string, 0, 3)
	switch name {
	case "select_star", "limit_no_order_by", "sql_length", "where_in_too_many", "where_in_no_where", "limit_exceed", "limit_no_use_offset", "limit_offset_exceed", "forbid_func", "value_string_space":
		aliases = append(aliases, "sql_style."+name)
	case "where_no_where":
		aliases = append(aliases, "where_audit", "where_audit.no_where")
	case "where_like_fuzzy_match":
		aliases = append(aliases, "where_audit", "where_audit.like_fuzzy_match")
	case "where_like_no_wildcard":
		aliases = append(aliases, "where_audit", "where_audit.like_no_wildcard")
	case "where_compare_null":
		aliases = append(aliases, "where_audit", "where_audit.compare_null")
	case "where_or_diff_table":
		aliases = append(aliases, "where_audit", "where_audit.or_diff_table")
	case "where_op_on_column":
		aliases = append(aliases, "where_audit", "where_audit.op_on_column")
	case "where_index_invalid_not":
		aliases = append(aliases, "where_audit", "where_audit.index_invalid_not")
	case "insert_require_columns", "lock_update", "update_delete_no_where":
		aliases = append(aliases, "dml."+name)
	case "join_max_table":
		aliases = append(aliases, "join_static", "join_static.max_table")
	case "join_no_condition":
		aliases = append(aliases, "join_static", "join_static.no_condition")
	case "join_where_col_no_alias":
		aliases = append(aliases, "join_static", "join_static.where_col_no_alias")
	case "join_field_no_alias":
		aliases = append(aliases, "join_static", "join_static.field_no_alias")
	case "join_field_wildcard":
		aliases = append(aliases, "join_static", "join_static.field_wildcard")
	case "join_on_op_col":
		aliases = append(aliases, "join_static", "join_static.on_op_col")
	case "groupby_too_many_item", "groupby_op_on_item", "groupby_diff_table", "groupby_const_or_ordinal", "groupby_no_order_by",
		"orderby_too_many_item", "orderby_op_on_item", "orderby_const_item", "orderby_not_column":
		aliases = append(aliases, "groupby_orderby", "groupby_orderby."+name)
	case "subquery_to_join":
		aliases = append(aliases, "subquery", "subquery.to_join")
	case "subquery_no_scalar_subquery":
		aliases = append(aliases, "subquery", "subquery.no_scalar_subquery")
	case "subquery_max_nested":
		aliases = append(aliases, "subquery", "subquery.max_nested")
	case "subquery_max_count":
		aliases = append(aliases, "subquery", "subquery.max_count")
	}
	if alias := mysqlIssueAlias(name); alias != "" {
		aliases = append(aliases, alias)
	}
	return aliases
}

func (r sqlFactsRule) Analyze(ctx corerule.Context) *RuleResult {
	if r.rule == nil {
		return &RuleResult{Rule: r.Name()}
	}
	facts, _ := ctx.Meta["facts"].(*sqlfacts.StatementFacts)
	config, _ := ctx.Meta["sql_rules_config"].(*sqlrules.Config)
	return r.rule.Analyze(&sqlrules.AnalyzeContext{
		Context:  ctx.Context,
		Engine:   ctx.Engine,
		Input:    ctx.Input,
		Language: ctx.Language,
		Catalog:  ctx.Catalog,
		Facts:    facts,
		Config:   config,
	})
}

type pgDynamicRule struct {
	desc    corerule.Descriptor
	analyze func(*dynamicContext) []*Issue
}

func (r pgDynamicRule) Name() string {
	return r.desc.ID
}

func (r pgDynamicRule) Descriptor() corerule.Descriptor {
	return r.desc
}

func (r pgDynamicRule) Analyze(ctx corerule.Context) *RuleResult {
	dctx := dynamicContextFromRuleContext(ctx)
	result := &RuleResult{Rule: r.desc.ID}
	if r.analyze == nil {
		return result
	}
	result.Issues = append(result.Issues, r.analyze(dctx)...)
	return result
}

func dynamicRuleDescriptor(id, phase string, priority int, requires ...corerule.Capability) corerule.Descriptor {
	return dynamicRuleDescriptorWithAliases(id, phase, priority, nil, requires...)
}

func dynamicRuleDescriptorWithAliases(id, phase string, priority int, aliases []string, requires ...corerule.Capability) corerule.Descriptor {
	alias := id
	if len(id) > 3 && id[:3] == "pg." {
		alias = id[3:]
	}
	return corerule.Descriptor{
		ID:        id,
		Aliases:   append([]string{alias}, aliases...),
		Engine:    "postgresql",
		Category:  "performance",
		Phase:     phase,
		Requires:  requires,
		DefaultOn: true,
		Priority:  priority,
	}
}

func dynamicContextFromRuleContext(ctx corerule.Context) *dynamicContext {
	facts, _ := ctx.Meta["facts"].(*sqlfacts.StatementFacts)
	plan, _ := ctx.Meta["plan"].(*sqlplan.PlanNode)
	tables, _ := ctx.Meta["tables"].(map[string]*sqlmeta.TableInfo)
	config, _ := ctx.Meta["postgres_config"].(*OptimizeConfig)
	if config == nil {
		config = DefaultOptimizeConfig()
	}
	return &dynamicContext{
		input:    ctx.Input,
		language: ctx.Language,
		catalog:  ctx.Catalog,
		facts:    facts,
		plan:     plan,
		config:   normalizePGConfig(config),
		tables:   newTableCatalog(facts, tables),
	}
}

func normalizePGConfig(config *OptimizeConfig) *OptimizeConfig {
	if config == nil {
		config = DefaultOptimizeConfig()
	}
	normalized := *config
	if normalized.LargeTableRows <= 0 {
		normalized.LargeTableRows = 10000
	}
	if normalized.LargeSortRows <= 0 {
		normalized.LargeSortRows = 10000
	}
	if normalized.IndexScanFilterRows <= 0 {
		normalized.IndexScanFilterRows = 1000
	}
	if normalized.BitmapHeapScanRows <= 0 {
		normalized.BitmapHeapScanRows = 10000
	}
	if normalized.PartitionScanThreshold <= 0 {
		normalized.PartitionScanThreshold = 8
	}
	if normalized.OrderByMaxColumnLength <= 0 {
		normalized.OrderByMaxColumnLength = 255
	}
	if normalized.IndexPoorSelectivityRatio <= 0 {
		normalized.IndexPoorSelectivityRatio = 0.2
	}
	if normalized.IndexPoorSelectivityRows <= 0 {
		normalized.IndexPoorSelectivityRows = 10000
	}
	return &normalized
}

func mysqlIssueAlias(name string) string {
	switch name {
	case "select_star":
		return "SELECT_STAR"
	case "limit_no_order_by":
		return "LIMIT_NO_ORDER_BY"
	case "sql_length":
		return "SQL_TOO_LONG"
	case "where_in_too_many":
		return "WHERE_IN_TOO_MANY"
	case "where_in_no_where":
		return "WHERE_IN_NO_WHERE"
	case "where_no_where":
		return "WHERE_NO_WHERE"
	case "where_like_fuzzy_match":
		return "WHERE_LIKE_FUZZY_MATCH"
	case "where_like_no_wildcard":
		return "WHERE_LIKE_NO_WILDCARD"
	case "where_compare_null":
		return "WHERE_COMPARE_NULL"
	case "where_or_diff_table":
		return "WHERE_OR_DIFF_TABLE"
	case "where_op_on_column":
		return "WHERE_OP_ON_COLUMN"
	case "where_index_invalid_not":
		return "WHERE_INDEX_INVALID_NOT"
	case "limit_exceed":
		return "LIMIT_EXCEED"
	case "limit_no_use_offset":
		return "LIMIT_NO_USE_OFFSET"
	case "limit_offset_exceed":
		return "LIMIT_OFFSET_EXCEED"
	case "forbid_func":
		return "FORBIDDEN_FUNC"
	case "value_string_space":
		return "VALUE_STRING_SPACE"
	case "insert_require_columns":
		return "INSERT_REQUIRE_COLUMNS"
	case "lock_update":
		return "LOCK_UPDATE"
	case "update_delete_no_where":
		return "UPDATE_DELETE_NO_WHERE"
	case "join_max_table":
		return "JOIN_MAX_TABLE"
	case "join_no_condition":
		return "JOIN_NO_CONDITION"
	case "join_where_col_no_alias":
		return "JOIN_WHERE_COL_NO_ALIAS"
	case "join_field_no_alias":
		return "JOIN_FIELD_NO_ALIAS"
	case "join_field_wildcard":
		return "JOIN_FIELD_WILDCARD"
	case "join_on_op_col":
		return "JOIN_ON_OP_COL"
	case "groupby_too_many_item":
		return "GROUPBY_TOO_MANY_ITEMS"
	case "groupby_op_on_item":
		return "GROUPBY_OP_ON_ITEM"
	case "groupby_diff_table":
		return "GROUPBY_DIFF_TABLE"
	case "groupby_const_or_ordinal":
		return "GROUPBY_CONST_OR_ORDINAL"
	case "groupby_no_order_by":
		return "GROUPBY_NO_ORDER_BY"
	case "orderby_too_many_item":
		return "ORDERBY_TOO_MANY_ITEMS"
	case "orderby_op_on_item":
		return "ORDERBY_OP_ON_ITEM"
	case "orderby_const_item":
		return "ORDERBY_CONST_ITEM"
	case "orderby_not_column":
		return "ORDERBY_NOT_COLUMN"
	case "subquery_to_join":
		return "SUBQUERY_TO_JOIN"
	case "subquery_no_scalar_subquery":
		return "NO_SCALAR_SUBQUERY"
	case "subquery_max_nested":
		return "MAX_NESTED_SUBQUERY"
	case "subquery_max_count":
		return "MAX_SUBQUERY_COUNT"
	default:
		return ""
	}
}
