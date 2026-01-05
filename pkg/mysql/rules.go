package mysql

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
)

const (
	///
	/// SQL
	///
	SQLRuleLengthID               = "sql_length"
	SQLRuleLengthParamMaxLength   = "sql_length_max_length"
	SQLRuleForbidFuncID           = "sql_forbid_function"
	SQLRuleValueExprID            = "sql_value_expr"
	SQLRuleValueExprStringSpaceID = "sql_value_expr_string_space"
	SQLRuleSelectWildcardID       = "sql_select_wildcard"

	///
	/// DDL
	///
	SQLRuleDDLCreateTempTableID = "ddl_create_temp_table"

	///
	/// DML
	///
	SQLRuleDMLColNoInsertAutoIncrementID = "dml_col_no_insert_auto_increment"
	SQLRuleDMLLockUpdateID               = "sql_dml_lock_update"

	///
	/// Where
	///
	SQLRuleWhereInID                      = "sql_where_in"
	SQLRuleWhereInTooManyItemID           = "sql_where_in_too_many_item"
	SQLRuleWhereInTooManyItemParamMaxItem = "sql_where_in_too_many_item_max_item"
	SQLRuleWhereInSubqueryNoWhereID       = "sql_where_in_subquery_no_where"
	SQLRuleNoWhereID                      = "sql_no_where"
	SQLRuleWhereIndexInvalidID            = "sql_where_index_invalid"
	SQLRuleWhereIndexInvalidOpID          = "sql_where_index_invalid_op"
	SQLRuleWhereIndexInvalidOpNotID       = "sql_where_index_invalid_op_not"
	SQLRuleWhereOpColumnID                = "sql_where_op_column"
	SQLRuleWhereNoSubQueryID              = "sql_where_no_sub_query"
	SQLRuleWhereNoScalarSubqueryID        = "sql_where_no_scalar_subquery"
	SQLRuleWhereLikeID                    = "sql_where_like"
	SQLRuleWhereLikeNoWildcardID          = "sql_where_like_no_wildcard"
	SQLRuleWhereLikeFuzzyMatchID          = "sql_where_like_fuzzy_match"
	SQLRuleWhereOrDiffTableID             = "sql_where_or_diff_table"
	SQLRuleWhereCompareNullID             = "sql_where_compare_null"
	SQLRuleWhereCheckHasIndexColumnID     = "sql_where_check_has_index_column"
	SQLRuleWhereCheckIndexColValTypeID    = "sql_where_check_index_col_val_type"
	SQLRuleWhereMeaninglessConditionID    = "sql_where_meaningless_condition"

	SQLRuleWhereCombineIndexID              = "sql_where_combine_index"
	SQLRuleWhereCombineIndexLeftMostID      = "sql_where_combine_index_left_most"
	SQLRuleWhereCombineIndexLeftMostNotEqID = "sql_where_combine_index_left_most_not_eq"

	SQLRuleMaxNestedSubqueryID               = "sql_max_nested_subquery"
	SQLRuleMaxNestedSubqueryParamMaxSubQuery = "sql_max_nested_subquery_max_sub_query"
	SQLRuleMaxSubqueryID                     = "sql_max_subquery"
	SQLRuleMaxSubqueryParamMaxSubQuery       = "sql_max_subquery_max_sub_query"
	SQLRuleSubqueryNotInNullID               = "sql_subquery_not_in_null"

	SQLRuleJoinMaxTableID         = "sql_join_max_table"
	sqlRuleJoinMaxTableCountParam = "sql_join_max_table_count"
	SQLRuleJoinTableAliasID       = "sql_join_table_alias"
	SQLRuleJoinWhereColNoAliasID  = "sql_join_where_col_no_alias"
	SQLRuleJoinFieldNoAliasID     = "sql_join_field_no_alias"
	SQLRuleJoinFieldHasWildcardID = "sql_join_field_has_wildcard"
	SQLRuleJoinNoJoinConditionID  = "sql_join_no_join_condition"
	SQLRuleJoinCheckOnID          = "sql_join_check_on"
	SQLRuleJoinOnNotIndexID       = "sql_join_on_not_index"
	SQLRuleJoinOnNotIndexOpColID  = "sql_join_on_not_index_op_col"
	SQLRuleJoinOnColTypeID        = "sql_join_on_col_type"
	SQLRuleJoinOnColCharsetID     = "sql_join_on_col_charset"

	// Group by
	SQLRuleGroupbyCheckID                   = "sql_group_by_check"
	SQLRuleGroupbyDiffTableID               = "sql_group_by_diff_table"
	SQLRuleGroupbyNoUseID                   = "sql_group_by_no_use"
	SQLRuleGroupbyTooManyItemID             = "sql_group_by_too_many_item"
	SQLRuleGroupbyTooManyItemParamMaxColumn = "sql_group_by_too_many_item_max_column"
	SQLRuleGroupbyOpOnItemID                = "sql_group_by_op_on_item"

	/// Limit
	SQLCheckLimitID                                  = "sql_limit"
	SQLLimitExceedMaxLimitID                         = "sql_limit_exceed_max_limit"
	SQLLimitExceedMaxLimitParamMaxLimit              = "sql_limit_exceed_max_limit_max_limit"
	SQLLimitOffsetID                                 = "sql_limit_offset"
	SQLLimitNoUseOffsetID                            = "sql_limit_no_use_offset"
	SQLLimitOffsetExceedMaxOffsetID                  = "sql_limit_offset_exceed_max_offset"
	SQLLimitOffsetExceedMaxOffsetParamMaxOffsetWarn  = "sql_limit_offset_exceed_max_offset_max"
	SQLLimitOffsetExceedMaxOffsetParamMaxOffsetError = "sql_limit_offset_exceed_max_offset_error"

	///
	/// DCL
	///

	SQLRuleOrderbyCheckID                         = "sql_order_by_check"
	SQLRuleOrderbyOpOnItemID                      = "sql_order_by_op_on_item"
	SQLRuleOrderbyTooManyItemID                   = "sql_order_by_too_many_item"
	SQLRuleOrderbyTooManyItemParamMaxColumn       = "sql_order_by_too_many_item_max_column"
	SQLRuleOrderbyNotColumnID                     = "sql_order_by_no_column"
	SQLRuleOrderbyCheckColumnLengthID             = "sql_order_by_check_column_length"
	SQLRuleOrderbyCheckColumnLengthParamMaxColumn = "sql_order_by_check_column_length_max_column"
)

var ruleLists = []*AuditRuleItem{

	///
	/// SQL
	///
	{
		ID:         SQLRuleLengthID,
		SQLType:    SQLRuleTypeSQL,
		Desc:       locale.SQLRuleLengthDesc,
		Annotation: locale.SQLRuleLengthAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleLengthMessage,
		Level:      AuditRuleLevelNotice,
		Handler:    sqlLengthHandler,
		Params: map[string]*AuditRuleParam{
			SQLRuleLengthParamMaxLength: {
				Desc:  locale.SQLRuleLengthParamDesc,
				Value: 1000,
			},
		},
	},

	{
		ID:         SQLRuleWhereInID,
		SQLType:    SQLRuleTypeWhere,
		Desc:       locale.SQLRuleWhereInDesc,
		Annotation: locale.SQLRuleWhereInAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Level:      AuditRuleLevelNotice,
		Handler:    sqlWhereInHandler,
	},
	{
		ID:         SQLRuleWhereInTooManyItemID,
		SQLType:    SQLRuleTypeWhere,
		Desc:       locale.SQLRuleWhereInTooManyItemDesc,
		Annotation: locale.SQLRuleWhereInTooManyItemAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleWhereInTooManyItemMessage,
		Level:      AuditRuleLevelWarn,
		Handler:    nil,
		Params: map[string]*AuditRuleParam{
			SQLRuleWhereInTooManyItemParamMaxItem: {
				Desc:  locale.SQLRuleWhereInTooManyItemParamDesc,
				Value: 20,
			},
		},
	},
	{
		ID:         SQLRuleWhereInSubqueryNoWhereID,
		SQLType:    SQLRuleTypeWhere,
		Desc:       locale.SQLRuleWhereInSubqueryNoWhereDesc,
		Annotation: locale.SQLRuleWhereInSubqueryNoWhereAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleWhereInSubqueryNoWhereMessage,
		Level:      AuditRuleLevelWarn,
		Handler:    nil,
	},

	{
		ID:         SQLCheckLimitID,
		SQLType:    SQLRuleTypeSQL,
		Desc:       locale.SQLRuleLimitDesc,
		Annotation: locale.SQLRuleLimitAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Level:      AuditRuleLevelNotice,
		Handler:    sqlLimitHandler,
	},
	{
		ID:         SQLLimitExceedMaxLimitID,
		SQLType:    SQLRuleTypeSQL,
		Desc:       locale.SQLRuleLimitExceedMaxLimitDesc,
		Annotation: locale.SQLRuleLimitExceedMaxLimitAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleLimitExceedMaxLimitMessage,
		Level:      AuditRuleLevelWarn,
		Handler:    nil,
		Params: map[string]*AuditRuleParam{
			SQLLimitExceedMaxLimitParamMaxLimit: {
				Desc:  locale.SQLRuleLimitExceedMaxLimitParamDesc,
				Value: 10000,
			},
		},
	},
	{
		ID:       SQLLimitOffsetID,
		SQLType:  SQLRuleTypeSQL,
		Category: locale.SQLRuleTypeSQLConvention,
		Level:    AuditRuleLevelNotice,
		Handler:  sqlLimitOffsetHandler,
	},
	{
		ID:         SQLLimitNoUseOffsetID,
		SQLType:    SQLRuleTypeSQL,
		Desc:       locale.SQLRuleLimitNoUseOffsetDesc,
		Annotation: locale.SQLRuleLimitNoUseOffsetAnnotation,
		Message:    locale.SQLRuleLimitNoUseOffsetMessage,
		Category:   locale.SQLRuleTypeSQLConvention,
		Level:      AuditRuleLevelNotice,
		Handler:    nil,
	},
	{
		ID:         SQLLimitOffsetExceedMaxOffsetID,
		SQLType:    SQLRuleTypeSQL,
		Desc:       locale.SQLRuleLimitOffsetExceedMaxOffsetDesc,
		Annotation: locale.SQLRuleLimitOffsetExceedMaxOffsetAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleLimitOffsetExceedMaxOffsetMessage,
		Level:      AuditRuleLevelWarn,
		Params: map[string]*AuditRuleParam{
			SQLLimitOffsetExceedMaxOffsetParamMaxOffsetWarn: {
				Desc:  locale.SQLRuleLimitOffsetExceedMaxOffsetParamWarn,
				Value: 50000,
			},
			SQLLimitOffsetExceedMaxOffsetParamMaxOffsetError: {
				Desc:  locale.SQLRuleLimitOffsetExceedMaxOffsetParamError,
				Value: 500000,
			},
		},
		Handler: nil,
	},
	{
		ID:         SQLRuleForbidFuncID,
		SQLType:    SQLRuleTypeSQL,
		Desc:       locale.SQLRuleForbidFuncDesc,
		Annotation: locale.SQLRuleForbidFuncAnnotation,
		Message:    locale.SQLRuleForbidFuncMessage,
		Category:   locale.SQLRuleTypeSQLConvention,
		Level:      AuditRuleLevelError,
		Handler:    sqlForbidFuncHandler,
		Params: map[string]*AuditRuleParam{
			"sysdate": {
				// Desc: locale.SQLRuleForbidSysDateFuncParamDesc,
			},
		},
	},
	{
		ID:       SQLRuleValueExprID,
		SQLType:  SQLRuleTypeSQL,
		Category: locale.SQLRuleTypeSQLConvention,
		Handler:  sqlValueExprHandler,
	},
	{
		ID:         SQLRuleValueExprStringSpaceID,
		SQLType:    SQLRuleTypeSQL,
		Desc:       locale.SQLRuleValueExprStringSpaceDesc,
		Annotation: locale.SQLRuleValueExprStringSpaceAnnotation,
		Message:    locale.SQLRuleValueExprStringSpaceMessage,
		Category:   locale.SQLRuleTypeSQLConvention,
		Level:      AuditRuleLevelNotice,
		Handler:    nil,
	},

	///
	/// SQLRuleDDL
	///
	{
		ID:         SQLRuleDDLCreateTempTableID,
		SQLType:    SQLRuleTypeDDL,
		Desc:       locale.SQLRuleDDLCreateTempTableDesc,
		Annotation: locale.SQLRuleDDLCreateTempTableAnnotation,
		Message:    locale.SQLRuleDDLCreateTempTableMessage,
		Category:   locale.SQLRuleTypeSQLConvention,
		Level:      AuditRuleLevelNotice,
		Handler:    ddlCreateTempTableHandler,
	},

	///
	/// DCL
	///
	{
		ID:         SQLRuleSelectWildcardID,
		SQLType:    SQLRuleTypeSelect,
		Desc:       locale.SQLRuleSelectWildcardDesc,
		Annotation: locale.SQLRuleSelectWildcardAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Level:      AuditRuleLevelNotice,
		Handler:    dclSelectWildcardHandler,
	},

	// order by
	{
		ID:         SQLRuleOrderbyCheckID,
		SQLType:    SQLRuleTypeOrderby,
		Desc:       locale.SQLRuleOrderbyDesc,
		Annotation: locale.SQLRuleOrderbyAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleOrderbyMessage,
		Level:      AuditRuleLevelNotice,
		Handler:    sqlOrderbyHandler,
	},
	{
		ID:         SQLRuleOrderbyOpOnItemID,
		SQLType:    SQLRuleTypeOrderby,
		Desc:       locale.SQLRuleOrderbyOpOnItemDesc,
		Annotation: locale.SQLRuleOrderbyOpOnItemAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleOrderbyOpOnItemMessage,
		Level:      AuditRuleLevelWarn,
		Handler:    nil,
	},

	{
		ID:         SQLRuleOrderbyTooManyItemID,
		SQLType:    SQLRuleTypeOrderby,
		Desc:       locale.SQLRuleOrderbyTooManyItemDesc,
		Annotation: locale.SQLRuleOrderbyTooManyItemAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleOrderbyTooManyItemMessage,
		Level:      AuditRuleLevelWarn,
		Handler:    nil,
		Params: map[string]*AuditRuleParam{
			SQLRuleOrderbyTooManyItemParamMaxColumn: {
				Value: 2,
			},
		},
	},
	{
		ID:         SQLRuleOrderbyNotColumnID,
		SQLType:    SQLRuleTypeOrderby,
		Desc:       locale.SQLRuleOrderbyNotColumnDesc,
		Annotation: locale.SQLRuleOrderbyNotColumnAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleOrderbyNotColumnMessage,
		Level:      AuditRuleLevelWarn,
		Handler:    nil,
	},
	{
		ID:         SQLRuleOrderbyCheckColumnLengthID,
		SQLType:    SQLRuleTypeOrderby,
		Desc:       locale.SQLRuleOrderbyCheckColumnLengthDesc,
		Annotation: locale.SQLRuleOrderbyCheckColumnLengthAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleOrderbyCheckColumnLengthMessage,
		Level:      AuditRuleLevelWarn,
		Handler:    nil,
		RequiredDB: true,
		Params: map[string]*AuditRuleParam{
			SQLRuleOrderbyCheckColumnLengthParamMaxColumn: {
				Value: int64(2000),
			},
		},
	},

	///
	/// Dml
	///
	{
		ID:         SQLRuleDMLLockUpdateID,
		SQLType:    SQLRuleTypeDML,
		Desc:       locale.SQLRuleDMLLockUpdateDesc,
		Annotation: locale.SQLRuleDMLLockUpdateAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleDMLLockUpdateMessage,
		Level:      AuditRuleLevelWarn,
		Handler:    sqlDmlLockUpdateHandler,
	},
	{
		ID:         SQLRuleDMLColNoInsertAutoIncrementID,
		SQLType:    SQLRuleTypeDML,
		Desc:       locale.SQLRuleDMLNotAllowInsertAutoincrementDesc,
		Annotation: locale.SQLRuleDMLNotAllowInsertAutoincrementAnnotation,
		Message:    locale.SQLRuleDMLNotAllowInsertAutoincrementMessage,
		Category:   locale.SQLRuleTypeDMLConvention,
		Level:      AuditRuleLevelError,
		Handler:    dmlNotAllowInsertAutoincrementHandler,
		RequiredDB: true,
	},
	///
	///
	/// Where
	///
	{
		ID:         SQLRuleNoWhereID,
		SQLType:    SQLRuleTypeWhere,
		Desc:       locale.SQLRuleNoWhereDesc,
		Annotation: locale.SQLRuleNoWhereAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleNoWhereMessage,
		Level:      AuditRuleLevelWarn,
		Handler:    sqlNoWhereHandler,
	},
	{
		ID:       SQLRuleWhereLikeID,
		SQLType:  SQLRuleTypeWhere,
		Category: locale.SQLRuleTypeSQLConvention,
		Level:    AuditRuleLevelNotice,
		Handler:  sqlWhereLikeHandler,
	},
	{
		ID:         SQLRuleWhereLikeFuzzyMatchID,
		SQLType:    SQLRuleTypeWhere,
		Desc:       locale.SQLRuleWhereFuzzyMatchDesc,
		Annotation: locale.SQLRuleWhereFuzzyMatchAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleWhereFuzzyMatchMessage,
		Level:      AuditRuleLevelError,
		Handler:    nil,
	},
	{
		ID:         SQLRuleWhereLikeNoWildcardID,
		SQLType:    SQLRuleTypeWhere,
		Desc:       locale.SQLRuleWhereLikeNoWildcardDesc,
		Annotation: locale.SQLRuleWhereLikeNoWildcardAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleWhereLikeNoWildcardMessage,
		Level:      AuditRuleLevelWarn,
		Handler:    nil,
	},

	{
		ID:         SQLRuleWhereIndexInvalidID,
		SQLType:    SQLRuleTypeWhere,
		Desc:       locale.SQLRuleWhereIndexInvalidOpIndexDesc,
		Annotation: locale.SQLRuleWhereIndexInvalidOpIndexAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Level:      AuditRuleLevelWarn,
		Handler:    sqlWhereIndexInvalidHandler,
		RequiredDB: true,
	},
	{
		ID:         SQLRuleWhereIndexInvalidOpID,
		SQLType:    SQLRuleTypeWhere,
		Category:   locale.SQLRuleTypeSQLConvention,
		Desc:       locale.SQLRuleWhereIndexInvalidOpIndexDesc,
		Annotation: locale.SQLRuleWhereIndexInvalidOpIndexAnnotation,
		Message:    locale.SQLRuleWhereIndexInvalidOpIndexMessage,
		Level:      AuditRuleLevelWarn,
		Handler:    nil,
	},
	{
		ID:         SQLRuleWhereIndexInvalidOpNotID,
		SQLType:    SQLRuleTypeWhere,
		Desc:       locale.SQLRuleWhereIndexInvalidOpNotIndexDesc,
		Annotation: locale.SQLRuleWhereIndexInvalidOpNotIndexAnnotation,
		Message:    locale.SQLRuleWhereIndexInvalidOpNotIndexMessage,
		Category:   locale.SQLRuleTypeSQLConvention,
		Level:      AuditRuleLevelWarn,
		Handler:    nil,
	},
	{
		ID:         SQLRuleWhereOpColumnID,
		SQLType:    SQLRuleTypeWhere,
		Desc:       locale.SQLRuleWhereOpColumnDesc,
		Annotation: locale.SQLRuleWhereOpColumnAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleWhereOpColumnMessage,
		Level:      AuditRuleLevelNotice,
		Handler:    sqlWhereOpColumnHandler,
		RequiredDB: true,
	},
	{
		ID:         SQLRuleWhereOrDiffTableID,
		SQLType:    SQLRuleTypeWhere,
		Desc:       locale.SQLRuleWhereOrDiffTableDesc,
		Annotation: locale.SQLRuleWhereOrDiffTableAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleWhereOrDiffTableMessage,
		Level:      AuditRuleLevelError,
		Handler:    sqlWhereOrDiffTableHandler,
	},
	{
		ID:         SQLRuleWhereCompareNullID,
		SQLType:    SQLRuleTypeWhere,
		Desc:       locale.SQLRuleWhereCompareNullDesc,
		Annotation: locale.SQLRuleWhereCompareNullAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleWhereCompareNullMessage,
		Level:      AuditRuleLevelError,
		Handler:    sqlWhereCompareNullHandler,
	},
	{
		ID:         SQLRuleWhereCheckHasIndexColumnID,
		SQLType:    SQLRuleTypeWhere,
		Desc:       locale.SQLRuleWhereCheckHasIndexColumnDesc,
		Annotation: locale.SQLRuleWhereCheckHasIndexColumnAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleWhereCheckHasIndexColumnMessage,
		Level:      AuditRuleLevelError,
		Handler:    sqlWhereCheckIndexHandler,
		RequiredDB: true,
	},
	{
		ID:         SQLRuleWhereCheckIndexColValTypeID,
		SQLType:    SQLRuleTypeWhere,
		Desc:       locale.SQLRuleWhereCheckIndexColValTypeDesc,
		Annotation: locale.SQLRuleWhereCheckIndexColValTypeAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleWhereCheckIndexColValTypeMessage,
		Level:      AuditRuleLevelError,
		Handler:    nil,
	},
	{
		ID:         SQLRuleWhereMeaninglessConditionID,
		SQLType:    SQLRuleTypeWhere,
		Desc:       locale.SQLRuleWhereMeaninglessConditionDesc,
		Annotation: locale.SQLRuleWhereMeaninglessConditionAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleWhereMeaninglessConditionMessage,
		Level:      AuditRuleLevelError,
		Handler:    sqlWhereMeaninglessHandler,
	},
	{
		ID:         SQLRuleWhereCombineIndexID,
		SQLType:    SQLRuleTypeWhere,
		Category:   locale.SQLRuleTypeSQLConvention,
		Level:      AuditRuleLevelError,
		Handler:    sqlWhereCombineIndexHandler,
		RequiredDB: true,
	},
	{
		ID:         SQLRuleWhereCombineIndexLeftMostID,
		SQLType:    SQLRuleTypeWhere,
		Desc:       locale.SQLRuleWhereCombineIndexLeftMostDesc,
		Annotation: locale.SQLRuleWhereCombineIndexLeftMostAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleWhereCombineIndexLeftMostMessage,
		Level:      AuditRuleLevelError,
		Handler:    nil,
	},
	{
		ID:         SQLRuleWhereCombineIndexLeftMostNotEqID,
		SQLType:    SQLRuleTypeWhere,
		Desc:       locale.SQLRuleWhereCombineIndexLeftMostNotEqDesc,
		Annotation: locale.SQLRuleWhereCombineIndexLeftMostNotEqAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleWhereCombineIndexLeftMostNotEqMessage,
		Level:      AuditRuleLevelError,
		Handler:    nil,
	},

	///
	/// Subquery
	///
	{
		ID:         SQLRuleWhereNoSubQueryID,
		SQLType:    SQLRuleTypeSubquery,
		Desc:       locale.SQLRuleWhereNoSubQueryDesc,
		Annotation: locale.SQLRuleWhereNoSubQueryAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleWhereNoSubQueryMessage,
		Level:      AuditRuleLevelWarn,
		Handler:    sqlWhereNoSubQueryHandler,
	},
	{
		ID:         SQLRuleWhereNoScalarSubqueryID,
		SQLType:    SQLRuleTypeSubquery,
		Desc:       locale.SQLRuleWhereNoScalarSubqueryDesc,
		Annotation: locale.SQLRuleWhereNoScalarSubqueryAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleWhereNoScalarSubqueryMessage,
		Level:      AuditRuleLevelWarn,
		Handler:    sqlWhereNoScalarSubqueryHandler,
	},

	///
	///
	{
		ID:         SQLRuleMaxNestedSubqueryID,
		SQLType:    SQLRuleTypeSubquery,
		Desc:       locale.SQLRuleMaxNestedSubqueryDesc,
		Annotation: locale.SQLRuleMaxNestedSubqueryAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleMaxNestedSubqueryMessage,
		Level:      AuditRuleLevelWarn,
		Handler:    sqlMaxNestedSubqueryHandler,
		Params: map[string]*AuditRuleParam{
			SQLRuleMaxNestedSubqueryParamMaxSubQuery: {
				Desc:  locale.SQLRuleMaxNestedSubqueryParamDesc,
				Value: 3,
			},
		},
	},
	{
		ID:         SQLRuleMaxSubqueryID,
		SQLType:    SQLRuleTypeSubquery,
		Desc:       locale.SQLRuleMaxSubqueryDesc,
		Annotation: locale.SQLRuleMaxSubqueryAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleMaxSubqueryMessage,
		Level:      AuditRuleLevelWarn,
		Handler:    sqlMaxSubqueryHandler,
		Params: map[string]*AuditRuleParam{
			SQLRuleMaxSubqueryParamMaxSubQuery: {
				Desc:  locale.SQLRuleMaxSubqueryParamDesc,
				Value: 6,
			},
		},
	},
	{
		ID:         SQLRuleSubqueryNotInNullID,
		SQLType:    SQLRuleTypeSubquery,
		Desc:       locale.SQLRuleSubqueryNotInNullDesc,
		Annotation: locale.SQLRuleSubqueryNotInNullAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleSubqueryNotInNullMessage,
		Level:      AuditRuleLevelWarn,
		Handler:    sqlSubqueryNotInNullHandler,
		RequiredDB: true,
	},

	///
	/// Join
	///
	{
		ID:         SQLRuleJoinMaxTableID,
		SQLType:    SQLRuleTypeJoin,
		Desc:       locale.SQLRuleJoinMaxTableDesc,
		Annotation: locale.SQLRuleJoinMaxTableAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleJoinMaxTableMessage,
		Level:      AuditRuleLevelWarn,
		Handler:    sqlJoinMaxTableHandler,
		Params: map[string]*AuditRuleParam{
			sqlRuleJoinMaxTableCountParam: {
				Desc:  locale.SQLRuleJoinMaxTableParamDesc,
				Value: 4,
			},
		},
	},
	{
		ID:       SQLRuleJoinTableAliasID,
		SQLType:  SQLRuleTypeJoin,
		Category: locale.SQLRuleTypeSQLConvention,
		Level:    AuditRuleLevelError,
		Handler:  sqlJoinTableAliasHandler,
	},
	{
		ID:         SQLRuleJoinWhereColNoAliasID,
		SQLType:    SQLRuleTypeJoin,
		Desc:       locale.SQLRuleJoinWhereColNoAliasDesc,
		Annotation: locale.SQLRuleJoinWhereColNoAliasAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleJoinWhereColNoAliasMessage,
		Level:      AuditRuleLevelError,
		Handler:    nil,
	},
	{
		ID:         SQLRuleJoinFieldNoAliasID,
		SQLType:    SQLRuleTypeJoin,
		Desc:       locale.SQLRuleJoinFieldNoAliasDesc,
		Annotation: locale.SQLRuleJoinFieldNoAliasAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleJoinFieldNoAliasMessage,
		Level:      AuditRuleLevelError,
		Handler:    nil,
	},
	{
		ID:         SQLRuleJoinFieldHasWildcardID,
		SQLType:    SQLRuleTypeJoin,
		Desc:       locale.SQLRuleJoinFieldHasWildcardDesc,
		Annotation: locale.SQLRuleJoinFieldHasWildcardAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleJoinFieldHasWildcardMessage,
		Level:      AuditRuleLevelError,
		Handler:    nil,
	},
	{
		ID:         SQLRuleJoinNoJoinConditionID,
		SQLType:    SQLRuleTypeJoin,
		Desc:       locale.SQLRuleJoinNoJoinConditionDesc,
		Annotation: locale.SQLRuleJoinNoJoinConditionAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleJoinNoJoinConditionMessage,
		Level:      AuditRuleLevelError,
		Handler:    nil,
	},
	{
		ID:         SQLRuleJoinCheckOnID,
		SQLType:    SQLRuleTypeJoin,
		Category:   locale.SQLRuleTypeSQLConvention,
		Level:      AuditRuleLevelError,
		Handler:    sqlJoinOnNotIndexHandler,
		RequiredDB: true,
	},
	{
		ID:         SQLRuleJoinOnNotIndexID,
		SQLType:    SQLRuleTypeJoin,
		Desc:       locale.SQLRuleJoinOnNotIndexDesc,
		Annotation: locale.SQLRuleJoinOnNotIndexAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleJoinOnNotIndexMessage,
		Level:      AuditRuleLevelError,
		Handler:    nil,
	},
	{
		ID:         SQLRuleJoinOnNotIndexOpColID,
		SQLType:    SQLRuleTypeJoin,
		Desc:       locale.SQLRuleJoinOnNotIndexOpColDesc,
		Annotation: locale.SQLRuleJoinOnNotIndexOpColAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleJoinOnNotIndexOpColMessage,
		Level:      AuditRuleLevelError,
		Handler:    nil,
	},
	{
		ID:         SQLRuleJoinOnColTypeID,
		SQLType:    SQLRuleTypeJoin,
		Desc:       locale.SQLRuleJoinOnColTypeDesc,
		Annotation: locale.SQLRuleJoinOnColTypeAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleJoinOnColTypeMessage,
		Level:      AuditRuleLevelError,
		Handler:    nil,
	},
	{
		ID:         SQLRuleJoinOnColCharsetID,
		SQLType:    SQLRuleTypeJoin,
		Desc:       locale.SQLRuleJoinOnColCharsetDesc,
		Annotation: locale.SQLRuleJoinOnColCharsetAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleJoinOnColCharsetMessage,
		Level:      AuditRuleLevelError,
		Handler:    nil,
	},

	// group by
	{
		ID:       SQLRuleGroupbyCheckID,
		SQLType:  SQLRuleTypeGroupby,
		Category: locale.SQLRuleTypeSQLConvention,
		Level:    AuditRuleLevelError,
		Handler:  sqlGroupByCheckHandler,
	},
	{
		ID:         SQLRuleGroupbyDiffTableID,
		SQLType:    SQLRuleTypeGroupby,
		Desc:       locale.SQLRuleGroupbyDiffTableDesc,
		Annotation: locale.SQLRuleGroupbyDiffTableAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleGroupbyDiffTableMessage,
		Level:      AuditRuleLevelError,
		Handler:    nil,
	},
	{
		ID:         SQLRuleGroupbyNoUseID,
		SQLType:    SQLRuleTypeGroupby,
		Desc:       locale.SQLRuleGroupbyDesc,
		Annotation: locale.SQLRuleGroupbyAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleGroupbyMessage,
		Level:      AuditRuleLevelNotice,
		Handler:    nil,
	},
	{
		ID:         SQLRuleGroupbyTooManyItemID,
		SQLType:    SQLRuleTypeGroupby,
		Desc:       locale.SQLRuleGroupbyTooManyItemDesc,
		Annotation: locale.SQLRuleGroupbyTooManyItemAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleGroupbyTooManyItemMessage,
		Level:      AuditRuleLevelWarn,
		Handler:    nil,
		Params: map[string]*AuditRuleParam{
			SQLRuleGroupbyTooManyItemParamMaxColumn: {
				Value: 2,
			},
		},
	},
	{
		ID:         SQLRuleGroupbyOpOnItemID,
		SQLType:    SQLRuleTypeGroupby,
		Desc:       locale.SQLRuleGroupbyOpOnItemDesc,
		Annotation: locale.SQLRuleGroupbyOpOnItemAnnotation,
		Category:   locale.SQLRuleTypeSQLConvention,
		Message:    locale.SQLRuleGroupbyOpOnItemMessage,
		Level:      AuditRuleLevelWarn,
		Handler:    nil,
	},
}

var ruleMap = map[string]*AuditRuleItem{}

func init() {
	for _, rule := range ruleLists {
		ruleMap[rule.ID] = rule
	}
}

func getAuditRuleByID(id string) *AuditRuleItem {
	return ruleMap[id]
}

func CloneAuditRuleByID(id string) *AuditRuleItem {
	rule := getAuditRuleByID(id)
	if rule == nil {
		return nil
	}
	return rule.Clone()
}

func GetRules() map[string]*AuditRuleItem {
	return ruleMap
}
