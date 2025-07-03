package locale

import "github.com/nicksnyder/go-i18n/v2/i18n"

var (
	SQLRuleTypeDMLConvention = &i18n.Message{ID: "SQLRuleTypeDMLConvention", Other: "DML规范"}
	SQLRuleTypeSQLConvention = &i18n.Message{ID: "SQLRuleTypeSQLConvention", Other: "SQL规范"}
)

var (
	ErrSQLParse = &i18n.Message{ID: "SQLParse", Other: "SQL解析失败"}
	ErrNoSchema = &i18n.Message{ID: "SQLNoSchema", Other: "没有指定schema"}
	ErrNoTable  = &i18n.Message{ID: "SQLNoTable", Other: "没有指定表"}
)

var (
	SQLRuleLengthDesc       = &i18n.Message{ID: "SQLRuleLengthDesc", Other: "SQL长度超过阈值"}
	SQLRuleLengthAnnotation = &i18n.Message{ID: "SQLRuleLengthAnnotation", Other: "SQL长度超过阈值"}
	SQLRuleLengthMessage    = &i18n.Message{ID: "SQLRuleLengthMessage", Other: "SQL长度是{{.Length}}个字符，超过阈值{{.MaxLength}}个字符，请拆分成多个SQL"}
	SQLRuleLengthParamDesc  = &i18n.Message{ID: "SQLRuleLengthParamDesc", Other: "最大允许的SQL长度"}
)

var (
	SQLRuleLimitDesc       = &i18n.Message{ID: "SQLRuleLimitDesc", Other: "SQL中limit检查"}
	SQLRuleLimitAnnotation = &i18n.Message{ID: "SQLRuleLimitAnnotation", Other: "SQL中limit检查"}

	SQLRuleLimitExceedMaxLimitDesc       = &i18n.Message{ID: "SQLRuleLimitExceedMaxLimitDesc", Other: "SQL中limit值超过阈值"}
	SQLRuleLimitExceedMaxLimitAnnotation = &i18n.Message{ID: "SQLRuleLimitExceedMaxLimitAnnotation", Other: "SQL中limit值超过阈值"}
	SQLRuleLimitExceedMaxLimitMessage    = &i18n.Message{ID: "SQLRuleLimitExceedMaxLimitMessage", Other: "limit值{{.LimitValue}}超过DBA建议的最大限制值{{.MaxLimitValue}}，如果查询的扫描行数很大，可能会导致优化器选择错误的索引甚至不走索引， LIMIT限制行数可以确保数据库处理可管理的大小块数据，提高查询执行速度，具体规则阈值可以根据业务需求调整。"}
	SQLRuleLimitExceedMaxLimitParamDesc  = &i18n.Message{ID: "SQLRuleLimitExceedMaxLimitParamDesc", Other: "最大允许的limit值"}

	SQLRuleLimitNoUseOffsetDesc       = &i18n.Message{ID: "SQLRuleLimitNoUseOffsetDesc", Other: "不建议使用offset来实现分页查询，offset分页可能导致性能和索引失效问题"}
	SQLRuleLimitNoUseOffsetAnnotation = &i18n.Message{ID: "SQLRuleLimitNoUseOffsetAnnotation", Other: "不建议使用offset来实现分页查询，offset分页可能导致性能和索引失效问题"}
	SQLRuleLimitNoUseOffsetMessage    = &i18n.Message{ID: "SQLRuleLimitNoUseOffsetMessage", Other: "不建议使用offset来实现分页查询，offset分页可能导致性能和索引失效问题，请使用其他唯一索引或游标来实现分页。"}

	SQLRuleLimitOffsetExceedMaxOffsetDesc       = &i18n.Message{ID: "SQLRuleLimitOffsetExceedMaxOffsetDesc", Other: "SQL中offset值超过阈值"}
	SQLRuleLimitOffsetExceedMaxOffsetAnnotation = &i18n.Message{ID: "SQLRuleLimitOffsetExceedMaxOffsetAnnotation", Other: "SQL中offset值超过阈值，offset过大时会导致查询性能下降。"}
	SQLRuleLimitOffsetExceedMaxOffsetMessage    = &i18n.Message{ID: "SQLRuleLimitOffsetExceedMaxOffsetMessage", Other: "offset值{{.OffsetValue}}超过DBA建议的最大限制值{{.MaxOffsetValue}}，offset过大时会导致查询性能下降。"}
	SQLRuleLimitOffsetExceedMaxOffsetParamDesc  = &i18n.Message{ID: "SQLRuleLimitOffsetExceedMaxOffsetParamDesc", Other: "最大允许的offset值"}
	SQLRuleLimitOffsetExceedMaxOffsetParamWarn  = &i18n.Message{ID: "SQLRuleLimitOffsetExceedMaxOffsetParamWarn", Other: "最大允许的offset值，超过该值时会触发告警"}
	SQLRuleLimitOffsetExceedMaxOffsetParamError = &i18n.Message{ID: "SQLRuleLimitOffsetExceedMaxOffsetParamError", Other: "最大允许的offset值，超过该值时会触发错误"}

	SQLRuleForbidFuncDesc       = &i18n.Message{ID: "SQLRuleForbidFuncDesc", Other: "禁止使用的函数"}
	SQLRuleForbidFuncAnnotation = &i18n.Message{ID: "SQLRuleForbidFuncAnnotation", Other: "禁止使用的函数，（函数名使用小写）"}
	SQLRuleForbidFuncMessage    = &i18n.Message{ID: "SQLRuleForbidFuncMessage", Other: "禁止使用函数{{.Function}}"}

	SQLRuleValueExprStringSpaceDesc       = &i18n.Message{ID: "SQLRuleValueExprStringSpaceDesc", Other: "常量字符串有空格前缀或后缀"}
	SQLRuleValueExprStringSpaceAnnotation = &i18n.Message{ID: "SQLRuleValueExprStringSpaceAnnotation", Other: "常量字符串有空格前缀或后缀"}
	SQLRuleValueExprStringSpaceMessage    = &i18n.Message{ID: "SQLRuleValueExprStringSpaceMessage", Other: "常量字符串{{.Value}}有空格前缀或后缀，建议去掉空格"}
)

var (
	SQLRuleDDLCreateTempTableDesc       = &i18n.Message{ID: "SQLRuleDDLCreateTempTableDesc", Other: "禁止创建临时表"}
	SQLRuleDDLCreateTempTableAnnotation = &i18n.Message{ID: "SQLRuleDDLCreateTempTableAnnotation", Other: "禁止创建临时表"}
	SQLRuleDDLCreateTempTableMessage    = &i18n.Message{ID: "SQLRuleDDLCreateTempTableMessage", Other: "禁止创建临时表"}
)

var (
	SQLRuleDMLNotAllowInsertAutoincrementDesc       = &i18n.Message{ID: "SQLRuleDMLNotAllowInsertAutoincrementDesc", Other: "禁止手动修改自增字段值"}
	SQLRuleDMLNotAllowInsertAutoincrementAnnotation = &i18n.Message{ID: "SQLRuleDMLNotAllowInsertAutoincrementAnnotation", Other: "手动赋值可能会造成数据空洞，主键冲突"}
	SQLRuleDMLNotAllowInsertAutoincrementMessage    = &i18n.Message{ID: "SQLRuleDMLNotAllowInsertAutoincrementMessage", Other: "禁止手动修改自增字段{{.Column}}的值"}
)

var (
	SQLRuleNoWhereDesc       = &i18n.Message{ID: "SQLRuleNoWhereDesc", Other: "没有使用where条件"}
	SQLRuleNoWhereAnnotation = &i18n.Message{ID: "SQLRuleNoWhereAnnotation", Other: "缺少where条件将导致全表扫描"}
	SQLRuleNoWhereMessage    = &i18n.Message{ID: "SQLRuleNoWhereMessage", Other: "缺少where条件将导致全表扫描，请添加where条件"}
)

var (
	SQLRuleWhereFuzzyMatchDesc       = &i18n.Message{ID: "SQLRuleWhereFuzzyMatchDesc", Other: "where条件中存在模糊匹配"}
	SQLRuleWhereFuzzyMatchAnnotation = &i18n.Message{ID: "SQLRuleWhereFuzzyMatchAnnotation", Other: "where条件中存在模糊匹配"}
	SQLRuleWhereFuzzyMatchMessage    = &i18n.Message{ID: "SQLRuleWhereFuzzyMatchMessage", Other: "where条件中存在模糊匹配"}

	SQLRuleWhereLikeNoWildcardDesc       = &i18n.Message{ID: "SQLRuleWhereLikeNoWildcardDesc", Other: "where条件中存在like，且没有使用通配符"}
	SQLRuleWhereLikeNoWildcardAnnotation = &i18n.Message{ID: "SQLRuleWhereLikeNoWildcardAnnotation", Other: "where条件中存在like，且没有使用通配符"}
	SQLRuleWhereLikeNoWildcardMessage    = &i18n.Message{ID: "SQLRuleWhereLikeNoWildcardMessage", Other: "where条件的like中没有使用通配符，建议将like改成等号"}
)

var (
	SQLRuleWhereIndexInvalidOpIndexDesc       = &i18n.Message{ID: "SQLRuleWhereIndexInvalidOpIndexDesc", Other: "索引字段使用函数操作"}
	SQLRuleWhereIndexInvalidOpIndexAnnotation = &i18n.Message{ID: "SQLRuleWhereIndexInvalidOpIndexAnnotation", Other: "索引字段使用函数操作"}
	SQLRuleWhereIndexInvalidOpIndexMessage    = &i18n.Message{ID: "SQLRuleWhereIndexInvalidOpIndexMessage", Other: "索引字段{{.Column}}使用函数操作，将导致索引失效"}
)

var (
	SQLRuleWhereIndexInvalidOpNotIndexDesc       = &i18n.Message{ID: "SQLRuleWhereIndexInvalidOpNotIndexDesc", Other: "反向查询无法使用索引"}
	SQLRuleWhereIndexInvalidOpNotIndexAnnotation = &i18n.Message{ID: "SQLRuleWhereIndexInvalidOpNotIndexAnnotation", Other: "反向查询无法使用索引"}
	SQLRuleWhereIndexInvalidOpNotIndexMessage    = &i18n.Message{ID: "SQLRuleWhereIndexInvalidOpNotIndexMessage", Other: "反向查询无法使用索引，使用LEFT JOIN代替NOT IN或NOT EXISTS"}
)

var (
	SQLRuleWhereOpColumnDesc       = &i18n.Message{ID: "SQLRuleWhereOpColumnDesc", Other: "最好不要对条件字段使用函数或导致索引失效的操作符"}
	SQLRuleWhereOpColumnAnnotation = &i18n.Message{ID: "SQLRuleWhereOpColumnAnnotation", Other: "最好不要对条件字段使用函数或导致索引失效的操作符"}
	SQLRuleWhereOpColumnMessage    = &i18n.Message{ID: "SQLRuleWhereOpColumnMessage", Other: "最好不要对条件字段{{.Column}}使用函数或导致索引失效的操作符操作"}
)

var (
	SQLRuleWhereOrDiffTableDesc       = &i18n.Message{ID: "SQLRuleWhereOrDiffTableDesc", Other: "多表关联，where条件中不同表的字段存在or"}
	SQLRuleWhereOrDiffTableAnnotation = &i18n.Message{ID: "SQLRuleWhereOrDiffTableAnnotation", Other: "多表关联，where条件中不同表的字段存在or"}
	SQLRuleWhereOrDiffTableMessage    = &i18n.Message{ID: "SQLRuleWhereOrDiffTableMessage", Other: "当 OR 条件中涉及不同表的字段时，数据库在处理这些条件时很难有效使用索引，可能会产生笛卡尔积，建议使用union改写"}
)

var (
	SQLRuleWhereCompareNullDesc       = &i18n.Message{ID: "SQLRuleWhereCompareNullDesc", Other: "禁止WHERE子句中使用NULL值比较"}
	SQLRuleWhereCompareNullAnnotation = &i18n.Message{ID: "SQLRuleWhereCompareNullAnnotation", Other: "禁止WHERE子句中使用NULL值比较"}
	SQLRuleWhereCompareNullMessage    = &i18n.Message{ID: "SQLRuleWhereCompareNullMessage", Other: "NULL在数据库中属于特殊值，无法与普通值进行比较"}
)

var (
	SQLRuleWhereCheckHasIndexColumnDesc       = &i18n.Message{ID: "SQLRuleWhereCheckHasIndexColumnDesc", Other: "where条件中必须使用主键列或者索引列"}
	SQLRuleWhereCheckHasIndexColumnAnnotation = &i18n.Message{ID: "SQLRuleWhereCheckHasIndexColumnAnnotation", Other: "where条件中必须使用主键列或者索引列"}
	SQLRuleWhereCheckHasIndexColumnMessage    = &i18n.Message{ID: "SQLRuleWhereCheckHasIndexColumnMessage", Other: "where条件中使用主键列或者索引列，查询才会有使用索引的可能"}
)

var (
	SQLRuleWhereCheckIndexColValTypeDesc       = &i18n.Message{ID: "SQLRuleWhereCheckIndexColValTypeDesc", Other: "where条件中列和值类型不匹配，可能导致索引失效"}
	SQLRuleWhereCheckIndexColValTypeAnnotation = &i18n.Message{ID: "SQLRuleWhereCheckIndexColValTypeAnnotation", Other: "where条件中列和值类型不匹配，可能导致索引失效"}
	SQLRuleWhereCheckIndexColValTypeMessage    = &i18n.Message{ID: "SQLRuleWhereCheckIndexColValTypeMessage", Other: "where条件中列类型不匹配，可能导致索引失效，请检查({{.ColumnName}}, {{.ColumnType}})和({{.ValueName}}, {{.ValueType}})的类型"}
)

var (
	SQLRuleWhereMeaninglessConditionDesc       = &i18n.Message{ID: "SQLRuleWhereMeaninglessConditionDesc", Other: "存在无意义条件"}
	SQLRuleWhereMeaninglessConditionAnnotation = &i18n.Message{ID: "SQLRuleWhereMeaninglessConditionAnnotation", Other: "存在无意义条件"}
	SQLRuleWhereMeaninglessConditionMessage    = &i18n.Message{ID: "SQLRuleWhereMeaninglessConditionMessage", Other: "无意义条件 : {{.Condition}}"}
)

var (
	SQLRuleWhereCombineIndexDesc       = &i18n.Message{ID: "SQLRuleWhereCombineIndexDesc", Other: "where条件中使用复合索引"}
	SQLRuleWhereCombineIndexAnnotation = &i18n.Message{ID: "SQLRuleWhereCombineIndexAnnotation", Other: "where条件中使用复合索引"}
	SQLRuleWhereCombineIndexMessage    = &i18n.Message{ID: "SQLRuleWhereCombineIndexMessage", Other: "where条件中使用复合索引{{.Index}}"}

	SQLRuleWhereCombineIndexLeftMostDesc       = &i18n.Message{ID: "SQLRuleWhereCombineIndexLeftMostDesc", Other: "where条件中使用的复合索引需要使用最左列"}
	SQLRuleWhereCombineIndexLeftMostAnnotation = &i18n.Message{ID: "SQLRuleWhereCombineIndexLeftMostAnnotation", Other: "where条件中使用的复合索引需要使用最左列"}
	SQLRuleWhereCombineIndexLeftMostMessage    = &i18n.Message{ID: "SQLRuleWhereCombineIndexLeftMostMessage", Other: "索引通常遵循最左前缀匹配原则，如果联合索引没有使用首字段，将导致索引失效"}

	SQLRuleWhereCombineIndexLeftMostNotEqDesc       = &i18n.Message{ID: "SQLRuleWhereCombineIndexLeftMostNotEqDesc", Other: "where条件中使用的复合索引最左列不是等值操作"}
	SQLRuleWhereCombineIndexLeftMostNotEqAnnotation = &i18n.Message{ID: "SQLRuleWhereCombineIndexLeftMostNotEqAnnotation", Other: "where条件中使用的复合索引最左列不是等值操作"}
	SQLRuleWhereCombineIndexLeftMostNotEqMessage    = &i18n.Message{ID: "SQLRuleWhereCombineIndexLeftMostNotEqMessage", Other: "where条件中使用的复合索引最左列不是等值操作，将导致索引失效"}
)

var (
	SQLRuleWhereNoSubQueryDesc       = &i18n.Message{ID: "SQLRuleWhereNoSubQueryDesc", Other: "不推荐在where条件中使用子查询"}
	SQLRuleWhereNoSubQueryAnnotation = &i18n.Message{ID: "SQLRuleWhereNoSubQueryAnnotation", Other: "不推荐在where条件中使用子查询"}
	SQLRuleWhereNoSubQueryMessage    = &i18n.Message{ID: "SQLRuleWhereNoSubQueryMessage", Other: "不推荐在where条件中使用子查询"}
)

var (
	SQLRuleWhereNoScalarSubqueryDesc       = &i18n.Message{ID: "SQLRuleWhereNoScalarSubqueryDesc", Other: "不建议在where条件中使用标量子查询"}
	SQLRuleWhereNoScalarSubqueryAnnotation = &i18n.Message{ID: "SQLRuleWhereNoScalarSubqueryAnnotation", Other: "不建议在where条件中使用标量子查询"}
	SQLRuleWhereNoScalarSubqueryMessage    = &i18n.Message{ID: "SQLRuleWhereNoScalarSubqueryMessage", Other: "不建议在where条件中使用标量子查询"}
)

var (
	SQLRuleMaxNestedSubqueryDesc       = &i18n.Message{ID: "SQLRuleMaxNestedSubqueryDesc", Other: "嵌套子查询层数超过阈值"}
	SQLRuleMaxNestedSubqueryAnnotation = &i18n.Message{ID: "SQLRuleMaxNestedSubqueryAnnotation", Other: "嵌套子查询层数超过阈值"}
	SQLRuleMaxNestedSubqueryMessage    = &i18n.Message{ID: "SQLRuleMaxNestedSubqueryMessage", Other: "嵌套子查询层数超过{{.Layer}}层"}
	SQLRuleMaxNestedSubqueryParamDesc  = &i18n.Message{ID: "SQLRuleMaxNestedSubqueryParamDesc", Other: "最大允许的嵌套子查询层数"}
)

var (
	SQLRuleMaxSubqueryDesc       = &i18n.Message{ID: "SQLRuleMaxSubqueryDesc", Other: "子查询数量超过阈值"}
	SQLRuleMaxSubqueryAnnotation = &i18n.Message{ID: "SQLRuleMaxSubqueryAnnotation", Other: "子查询数量超过阈值"}
	SQLRuleMaxSubqueryMessage    = &i18n.Message{ID: "SQLRuleMaxSubqueryMessage", Other: "子查询数量超过{{.SubqueryCount}}个"}
	SQLRuleMaxSubqueryParamDesc  = &i18n.Message{ID: "SQLRuleMaxSubqueryParamDesc", Other: "最大允许的子查询数量"}
)

var (
	SQLRuleSubqueryNotInNullDesc       = &i18n.Message{ID: "SQLRuleSubqueryNotInNullDesc", Other: "not in 子查询中可能有空值"}
	SQLRuleSubqueryNotInNullAnnotation = &i18n.Message{ID: "SQLRuleSubqueryNotInNullAnnotation", Other: "not in 子查询中可能有NULL，可能导致判断结果为空"}
	SQLRuleSubqueryNotInNullMessage    = &i18n.Message{ID: "SQLRuleSubqueryNotInNullMessage", Other: "not in 子查询中可能有NULL({{.Column}}可能包含NULL)，可能导致判断结果为空"}
)

var (
	SQLRuleJoinMaxTableDesc              = &i18n.Message{ID: "SQLRuleJoinMaxTableDesc", Other: "表连接数量超过限制"}
	SQLRuleJoinMaxTableAnnotation        = &i18n.Message{ID: "SQLRuleJoinMaxTableAnnotation", Other: "表连接数量超过限制"}
	SQLRuleJoinMaxTableMessage           = &i18n.Message{ID: "SQLRuleJoinMaxTableMessage", Other: "join表连接数量{{.JoinTableCount}}超过最大限制{{.MaxJoinTableCount}}"}
	SQLRuleJoinMaxTableParamDesc         = &i18n.Message{ID: "SQLRuleJoinMaxTableParamDesc", Other: "最大允许的join表数量"}
	SQLRuleJoinWhereColNoAliasDesc       = &i18n.Message{ID: "SQLRuleJoinWhereColNoAliasDesc", Other: "多表连接，select条件中的字段前要带表别名"}
	SQLRuleJoinWhereColNoAliasAnnotation = &i18n.Message{ID: "SQLRuleJoinWhereColNoAliasAnnotation", Other: "多表连接，select条件中的字段前要带表别名"}
	SQLRuleJoinWhereColNoAliasMessage    = &i18n.Message{ID: "SQLRuleJoinWhereColNoAliasMessage", Other: "多表连接时，字段前须带表别名，可以避免sql歧义"}

	SQLRuleJoinFieldNoAliasDesc       = &i18n.Message{ID: "SQLRuleJoinFieldNoAliasDesc", Other: "多表连接，select的字段前要带表别名"}
	SQLRuleJoinFieldNoAliasAnnotation = &i18n.Message{ID: "SQLRuleJoinFieldNoAliasAnnotation", Other: "多表连接，select的字段前要带表别名"}
	SQLRuleJoinFieldNoAliasMessage    = &i18n.Message{ID: "SQLRuleJoinFieldNoAliasMessage", Other: "表连接时，字段前带表别名，可以避免sql歧义"}

	SQLRuleJoinFieldHasWildcardDesc       = &i18n.Message{ID: "SQLRuleJoinFieldHasWildcardDesc", Other: "多表连接，select的字段不能使用通配符"}
	SQLRuleJoinFieldHasWildcardAnnotation = &i18n.Message{ID: "SQLRuleJoinFieldHasWildcardAnnotation", Other: "多表连接，select的字段不能使用通配符"}
	SQLRuleJoinFieldHasWildcardMessage    = &i18n.Message{ID: "SQLRuleJoinFieldHasWildcardMessage", Other: "多表连接时，字段不能使用通配符"}

	SQLRuleJoinNoJoinConditionDesc       = &i18n.Message{ID: "SQLRuleJoinNoJoinConditionDesc", Other: "多表连接，where条件中没有join条件"}
	SQLRuleJoinNoJoinConditionAnnotation = &i18n.Message{ID: "SQLRuleJoinNoJoinConditionAnnotation", Other: "多表连接，where条件中没有join条件"}
	SQLRuleJoinNoJoinConditionMessage    = &i18n.Message{ID: "SQLRuleJoinNoJoinConditionMessage", Other: "多表连接时，where条件中没有join条件"}

	SQLRuleJoinOnNotIndexDesc       = &i18n.Message{ID: "SQLRuleJoinOnNotIndexDesc", Other: "表连接，on条件中没有使用索引字段"}
	SQLRuleJoinOnNotIndexAnnotation = &i18n.Message{ID: "SQLRuleJoinOnNotIndexAnnotation", Other: "表连接，on条件中没有使用索引字段"}
	SQLRuleJoinOnNotIndexMessage    = &i18n.Message{ID: "SQLRuleJoinOnNotIndexMessage", Other: "表连接时，on条件中没有使用索引字段，表{{.Table}}的{{.Column}}字段不是索引"}

	SQLRuleJoinOnNotIndexOpColDesc       = &i18n.Message{ID: "SQLRuleJoinOnNotIndexOpColDesc", Other: "表连接，on条件中存在函数或其他操作"}
	SQLRuleJoinOnNotIndexOpColAnnotation = &i18n.Message{ID: "SQLRuleJoinOnNotIndexOpColAnnotation", Other: "表连接，on条件中存在函数或其他操作"}
	SQLRuleJoinOnNotIndexOpColMessage    = &i18n.Message{ID: "SQLRuleJoinOnNotIndexOpColMessage", Other: "表连接时，on条件中存在函数或其他操作"}

	SQLRuleJoinOnColTypeDesc       = &i18n.Message{ID: "SQLRuleJoinOnColTypeDesc", Other: "表连接，on条件中存在不同类型的字段"}
	SQLRuleJoinOnColTypeAnnotation = &i18n.Message{ID: "SQLRuleJoinOnColTypeAnnotation", Other: "表连接，on条件中存在不同类型的字段"}
	SQLRuleJoinOnColTypeMessage    = &i18n.Message{ID: "SQLRuleJoinOnColTypeMessage", Other: "表连接时，on条件中存在不同类型的字段"}

	SQLRuleJoinOnColCharsetDesc       = &i18n.Message{ID: "SQLRuleJoinOnColCharsetDesc", Other: "表连接，条件字段charset不同，可能导致索引失效"}
	SQLRuleJoinOnColCharsetAnnotation = &i18n.Message{ID: "SQLRuleJoinOnColCharsetAnnotation", Other: "表连接，条件字段charset不同，可能导致索引失效"}
	SQLRuleJoinOnColCharsetMessage    = &i18n.Message{ID: "SQLRuleJoinOnColCharsetMessage", Other: "表连接时，charset不同会产生隐式类型转换，轻则导致索引失效，重则导致关联条件结果不符合预期"}
)

var (
	SQLRuleGroupbyDesc       = &i18n.Message{ID: "SQLRuleGroupbyDesc", Other: "不建议使用group by"}
	SQLRuleGroupbyAnnotation = &i18n.Message{ID: "SQLRuleGroupbyAnnotation", Other: "group by影响查询性能"}
	SQLRuleGroupbyMessage    = &i18n.Message{ID: "SQLRuleGroupbyMessage", Other: "不建议使用group by"}

	SQLRuleGroupbyTooManyItemDesc       = &i18n.Message{ID: "SQLRuleGroupbyTooManyItemDesc", Other: "group by子句中列数量超过阈值"}
	SQLRuleGroupbyTooManyItemAnnotation = &i18n.Message{ID: "SQLRuleGroupbyTooManyItemAnnotation", Other: "group by子句中列数量超过阈值"}
	SQLRuleGroupbyTooManyItemMessage    = &i18n.Message{ID: "SQLRuleGroupbyTooManyItemMessage", Other: "group by子句中列数量超过{{.ColumnCount}}个"}
	SQLRuleGroupbyTooManyItemParamDesc  = &i18n.Message{ID: "SQLRuleGroupbyTooManyItemParamDesc", Other: "最大允许的group by子句中列数量"}

	SQLRuleGroupbyOpOnItemDesc       = &i18n.Message{ID: "SQLRuleGroupbyOpOnItemDesc", Other: "group by子句中存在函数或其他操作"}
	SQLRuleGroupbyOpOnItemAnnotation = &i18n.Message{ID: "SQLRuleGroupbyOpOnItemAnnotation", Other: "group by子句中存在函数或其他操作"}
	SQLRuleGroupbyOpOnItemMessage    = &i18n.Message{ID: "SQLRuleGroupbyOpOnItemMessage", Other: "group by子句中存在函数或其他操作，分组需要计算表达式或函数的值，这会增加额外的计算开销；使用表达式或函数后，数据库无法有效利用索引进行排序或分组，这会导致全表扫描或增加临时表的使用，进一步降低性能。"}

	SQLRuleGroupbyDiffTableDesc       = &i18n.Message{ID: "SQLRuleGroupbyDiffTableDesc", Other: "group by字段来自不同表"}
	SQLRuleGroupbyDiffTableAnnotation = &i18n.Message{ID: "SQLRuleGroupbyDiffTableAnnotation", Other: "group by字段来自不同表"}
	SQLRuleGroupbyDiffTableMessage    = &i18n.Message{ID: "SQLRuleGroupbyDiffTableMessage", Other: "group by字段来自不同表会无法有效利用索引导致使用临时文件"}
)

var (
	SQLRuleSelectWildcardDesc       = &i18n.Message{ID: "SQLRuleSelectWildcardDesc", Other: "不建议使用select *"}
	SQLRuleSelectWildcardAnnotation = &i18n.Message{ID: "SQLRuleSelectWildcardAnnotation", Other: "当表结构变更时，使用*通配符选择所有列将导致查询行为会发生更改，与业务期望不符，同时查询出无用字段会带来不必要的磁盘I/O，以及网络开销，大幅度降低查询效率。"}
	SQLRuleSelectWildcardMessage    = &i18n.Message{ID: "SQLRuleSelectWildcardMessage", Other: "不建议使用select *"}
)

var (
	SQLRuleDMLLockUpdateDesc       = &i18n.Message{ID: "SQLRuleDMLLockUpdateDesc", Other: "不建议使用悲观锁判定，即select for update"}
	SQLRuleDMLLockUpdateAnnotation = &i18n.Message{ID: "SQLRuleDMLLockUpdateAnnotation", Other: "手动加锁可能导致锁等待、死锁等性能问题"}
	SQLRuleDMLLockUpdateMessage    = &i18n.Message{ID: "SQLRuleDMLLockUpdateMessage", Other: "不建议使用悲观锁判定，即select for update，手动加锁可能导致锁等待、死锁等性能问题"}
)

var (
	SQLRuleWhereInDesc       = &i18n.Message{ID: "SQLRuleWhereInDesc", Other: "where语句中in检查"}
	SQLRuleWhereInAnnotation = &i18n.Message{ID: "SQLRuleWhereInAnnotation", Other: "where语句中in检查"}

	SQLRuleWhereInTooManyItemDesc       = &i18n.Message{ID: "SQLRuleWhereInTooManyItemDesc", Other: "where语句中in检查，in子句中列数量超过阈值"}
	SQLRuleWhereInTooManyItemAnnotation = &i18n.Message{ID: "SQLRuleWhereInTooManyItemAnnotation", Other: "where语句中in检查，in子句中列数量超过阈值"}
	SQLRuleWhereInTooManyItemMessage    = &i18n.Message{ID: "SQLRuleWhereInTooManyItemMessage", Other: "where语句中in检查，in子句中列数量超过{{.ColumnCount}}个，超过阈值{{.MaxColumnCount}}，可能导致全表扫描"}
	SQLRuleWhereInTooManyItemParamDesc  = &i18n.Message{ID: "SQLRuleWhereInTooManyItemParamDesc", Other: "最大允许的in子句中列数量"}

	SQLRuleWhereInSubqueryNoWhereDesc       = &i18n.Message{ID: "SQLRuleWhereInSubqueryNoWhereDesc", Other: "in子句中存在子查询，且子查询中没有where条件"}
	SQLRuleWhereInSubqueryNoWhereAnnotation = &i18n.Message{ID: "SQLRuleWhereInSubqueryNoWhereAnnotation", Other: "in子句中存在子查询，且子查询中没有where条件"}
	SQLRuleWhereInSubqueryNoWhereMessage    = &i18n.Message{ID: "SQLRuleWhereInSubqueryNoWhereMessage", Other: "in子句中存在子查询，且子查询中没有where条件"}
)

// order by
var (
	SQLRuleOrderbyDesc       = &i18n.Message{ID: "SQLRuleOrderbyDesc", Other: "不建议使用order by"}
	SQLRuleOrderbyAnnotation = &i18n.Message{ID: "SQLRuleOrderbyAnnotation", Other: "order by影响查询性能"}
	SQLRuleOrderbyMessage    = &i18n.Message{ID: "SQLRuleOrderbyMessage", Other: "不建议使用order by"}

	SQLRuleOrderbyTooManyItemDesc       = &i18n.Message{ID: "SQLRuleOrderbyTooManyItemDesc", Other: "order by子句中列数量超过阈值"}
	SQLRuleOrderbyTooManyItemAnnotation = &i18n.Message{ID: "SQLRuleOrderbyTooManyItemAnnotation", Other: "order by子句中列数量超过阈值"}
	SQLRuleOrderbyTooManyItemMessage    = &i18n.Message{ID: "SQLRuleOrderbyTooManyItemMessage", Other: "order by子句中列数量超过{{.ColumnCount}}个"}
	SQLRuleOrderbyTooManyItemParamDesc  = &i18n.Message{ID: "SQLRuleOrderbyTooManyItemParamDesc", Other: "最大允许的order by子句中列数量"}

	SQLRuleOrderbyOpOnItemDesc       = &i18n.Message{ID: "SQLRuleOrderbyOpOnItemDesc", Other: "order by子句中存在函数或其他操作"}
	SQLRuleOrderbyOpOnItemAnnotation = &i18n.Message{ID: "SQLRuleOrderbyOpOnItemAnnotation", Other: "order by子句中存在函数或其他操作"}
	SQLRuleOrderbyOpOnItemMessage    = &i18n.Message{ID: "SQLRuleOrderbyOpOnItemMessage", Other: "order by子句中存在函数或其他操作，排序需要计算表达式或函数的值，这会增加额外的计算开销；使用表达式或函数后，数据库无法有效利用索引进行排序，这会导致全表扫描或增加临时表的使用，进一步降低性能。"}

	SQLRuleOrderbyNotColumnDesc       = &i18n.Message{ID: "SQLRuleOrderbyNotColumnDesc", Other: "order by 中出现非基于列的排序"}
	SQLRuleOrderbyNotColumnAnnotation = &i18n.Message{ID: "SQLRuleOrderbyNotColumnAnnotation", Other: "order by 中出现非基于列的排序"}
	SQLRuleOrderbyNotColumnMessage    = &i18n.Message{ID: "SQLRuleOrderbyNotColumnMessage", Other: "order by 中出现非基于列的排序"}

	SQLRuleOrderbyCheckColumnLengthDesc       = &i18n.Message{ID: "SQLRuleOrderbyCheckColumnLengthDesc", Other: "不建议对长字段排序"}
	SQLRuleOrderbyCheckColumnLengthAnnotation = &i18n.Message{ID: "SQLRuleOrderbyCheckColumnLengthAnnotation", Other: "对长字段进行order by会产生较大的排序开销，增加磁盘IO，可能使用临时表导致内存增加，无法有效利用索引"}
	SQLRuleOrderbyCheckColumnLengthMessage    = &i18n.Message{ID: "SQLRuleOrderbyCheckColumnLengthMessage", Other: "对长字段进行order by会产生较大的排序开销，增加磁盘IO，可能使用临时表导致内存增加，无法有效利用索引"}
)
