package optimizer

import (
	"sort"
	"strings"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
)

// messageByID indexes every PostgreSQL optimizer message template by its
// stable ID so a persisted analysis.MessageRef can be re-rendered without
// re-running parsing, metadata collection, or EXPLAIN. The registry is built
// once from the message variables declared in this package; it is read-only
// after initialization.
var messageByID = buildMessageIndex()

var selectStarTitleMessage = &goi18n.Message{ID: "PGSelectStarTitle", Other: "SELECT * requests every column."}
var hypoPGUnavailableMessage = &goi18n.Message{
	ID:    "report.notice." + string(analysis.DiagnosticHypoPGUnavailable),
	Other: "HypoPG was unavailable or failed. Index candidates could not be evaluated.",
}
var hypoPGSearchIncompleteMessage = &goi18n.Message{
	ID:    "report.notice." + string(analysis.DiagnosticSearchIncomplete),
	Other: "The HypoPG search budget was reached. Some index designs or combinations were not evaluated.",
}
var hypoPGSkippedDesignMessage = &goi18n.Message{
	ID:    "report.hypopg.search_incomplete",
	Other: "The HypoPG search budget was reached before this index design was evaluated.",
}

func buildMessageIndex() map[string]*goi18n.Message {
	index := make(map[string]*goi18n.Message, 512)
	register := func(message *goi18n.Message) {
		if message == nil || message.ID == "" {
			return
		}
		index[message.ID] = message
	}
	registerMessageGroups := func(groups map[string][3]*goi18n.Message) {
		for _, group := range groups {
			for _, message := range group {
				register(message)
			}
		}
	}
	// Standalone templates declared as package variables.
	standalone := []*goi18n.Message{
		hypoPGUnavailableMessage,
		hypoPGSearchIncompleteMessage, hypoPGSkippedDesignMessage,
		predicateObservedScanMessage,
		// catalog_messages_identity.go
		identityColumnExplicitValueDescriptionMessage, identityColumnExplicitValueSummaryMessage, identityColumnExplicitValueReasonMessage,
		// catalog_messages_predicate_type.go
		predicateTypeMismatchDescriptionMessage,
		// catalog_messages_where_index.go
		predicateExistingBTreeMessage, whereColumnWithoutIndexMessage, compositeIndexLeadingColumnMessage, compositeIndexLeadingPatternMessage,
		// catalog_rule_messages.go
		orderByWideValueDescriptionMessage, joinColumnTypeMismatchDescriptionMessage, selectWithoutFilterDescriptionMessage,
		joinColumnWithoutIndexDescriptionMessage, joinIndexCoverageMessage, jsonbGINCandidateDescriptionMessage, collationMismatchDescriptionMessage,
		selectWithoutWhereSyntaxMessage, selectWithoutWhereCatalogMessage,
		crossSchemaJoinMessage,
		// ddl_batch_messages.go
		concurrentIndexInTransactionDescriptionMessage, transactionLeftOpenDescriptionMessage, enumValueUsedBeforeCommitDescriptionMessage,
		rlsEnabledWithoutPolicyDescriptionMessage, rlsCatalogNoPolicyMessage, rlsCatalogUnknownMessage,
		replicaIdentityMissingDescriptionMessage,
		// ddl_critical_messages.go
		truncateStatementDescriptionMessage, dropColumnDescriptionMessage, dropTableDescriptionMessage,
		dropDatabaseDescriptionMessage, alterColumnTypeDescriptionMessage, dropConstraintDescriptionMessage,
		criticalDDLReviewSummaryMessage, criticalDDLReviewReasonMessage, ddlCatalogUnavailableMessage,
		ddlColumnUnavailableMessage, ddlConstraintUnavailableMessage, ddlNotNullConfirmedMessage,
		ddlNotNullNotConfirmedMessage, ddlOldTypeColumnUnavailableMessage, ddlTruncateCatalogMessage,
		ddlIfExistsMessage, ddlCascadeMessage, ddlNoDependenciesMessage,
		ddlDependenciesMessage, ddlDependencyObjectsMessage, ddlDependenciesOmittedMessage,
		ddlOldTypeUnknownMessage, ddlOldTypmodMessage, ddlCoercionUnknownMessage,
		ddlCoercionSameTypeMessage, ddlCoercionBinaryMessage, ddlCoercionNotProvenMessage,
		ddlTargetTypeUnknownMessage, ddlTypmodMessage, ddlUsingMessage,
		ddlConstraintUnknownMessage, ddlConstraintCatalogKindMessage, ddlConstraintNamedMessage,
		ddlConstraintPrimaryMessage, ddlConstraintUniqueMessage, ddlConstraintForeignMessage,
		ddlConstraintCheckMessage, ddlConstraintExclusionMessage, ddlConstraintNotNullMessage,
		ddlConstraintBackingIndexMessage, ddlUnsupportedNodeMessage, ddlMetadataFailureMessage,
		// ddl_governance_messages.go
		copyServerFileDescriptionMessage, copyProgramDescriptionMessage, vacuumFullLockDescriptionMessage,
		setLoggedUnloggedRewriteDescriptionMessage, truncateCascadeDescriptionMessage, dropCascadeDescriptionMessage,
		partitionedIndexConcurrentlyDescriptionMessage, refreshMatViewConcurrentlyInvalidDescriptionMessage, refreshMatViewUniqueUnknownMessage,
		refreshMatViewUniqueMissingMessage, expressionIndexVolatilityDescriptionMessage, indexTupleTooWideDescriptionMessage,
		partitionKeyMissingFromUniqueDescriptionMessage, createExtensionTrustBoundaryDescriptionMessage, extensionSchemaMessage,
		securityDefinerUnsafeSearchPathDescriptionMessage, unloggedDurabilityDescriptionMessage, loggedLabelMessage,
		unloggedLabelMessage, vacuumTargetUnknownMessage,
		// ddl_warning_messages.go
		ddlOnLargeRelationDescriptionMessage, renameColumnDescriptionMessage, renameTableDescriptionMessage,
		tableWithoutPrimaryKeyDescriptionMessage, primaryKeyTooWideDescriptionMessage, createIndexNotConcurrentlyDescriptionMessage,
		uniqueConstraintBlockingBuildDescriptionMessage, indexKeyCountExceedsDDLDescriptionMessage, dropIndexNotConcurrentlyDescriptionMessage,
		reindexNotConcurrentlyDescriptionMessage, refreshMatviewBlockingDescriptionMessage, clusterBlockingDescriptionMessage,
		domainConstraintBlockingDescriptionMessage, addVolatileDefaultRewriteDescriptionMessage, addGeneratedStoredRewriteDescriptionMessage,
		setNotNullBlockingDescriptionMessage, constraintMissingNotValidDescriptionMessage, detachPartitionNotConcurrentlyDescriptionMessage,
		attachPartitionWithoutBoundCheckDescriptionMessage, setTablespaceRewriteDescriptionMessage, rlsOwnerBypassDescriptionMessage,
		foreignKeyActionRiskDescriptionMessage, foreignKeyWithoutChildIndexDescriptionMessage, grantToPublicDescriptionMessage,
		publicExecuteSecurityDefinerDescriptionMessage, timeWithTimeZoneDDLDescriptionMessage, moneyTypeDDLDescriptionMessage,
		transactionNestingDescriptionMessage, migrationTimeoutMissingDescriptionMessage, validateConstraintRequiredDescriptionMessage,
		// dml_governance_messages.go
		dmlAffectedRowsExceedsDescriptionMessage, dmlAffectedRowsExceedsSummaryMessage, dmlAffectedRowsExceedsReasonMessage,
		// messages.go
		selectStarTitleMessage, selectStarDescriptionMessage, selectStarSummaryMessage, selectStarReasonMessage,
		dmlWithoutWhereDescriptionMessage, dmlWithoutWhereSummaryMessage, dmlWithoutWhereReasonMessage,
		nullComparisonDescriptionMessage, nullComparisonSummaryMessage, nullComparisonReasonMessage,
		limitWithoutOrderDescriptionMessage, limitWithoutOrderSummaryMessage, limitWithoutOrderReasonMessage,
		limitExceedsDescriptionMessage, limitExceedsSummaryMessage, limitExceedsReasonMessage,
		largeOffsetDescriptionMessage, largeOffsetSummaryMessage, largeOffsetReasonMessage,
		rowLockingDescriptionMessage, rowLockingSummaryMessage, rowLockingReasonMessage,
		insertWithoutColumnsDescriptionMessage, insertWithoutColumnsSummaryMessage, insertWithoutColumnsReasonMessage,
		inListTooLargeDescriptionMessage, inListTooLargeSummaryMessage, inListTooLargeReasonMessage,
		inSubqueryWithoutWhereDescriptionMessage, inSubqueryWithoutWhereSummaryMessage, inSubqueryWithoutWhereReasonMessage,
		leadingWildcardLikeDescriptionMessage, leadingWildcardLikeSummaryMessage, leadingWildcardLikeReasonMessage,
		likeWithoutWildcardDescriptionMessage, likeWithoutWildcardSummaryMessage, likeWithoutWildcardReasonMessage,
		constantPredicateDescriptionMessage, constantPredicateSummaryMessage, constantPredicateReasonMessage,
		stringLiteralPaddingDescriptionMessage, stringLiteralPaddingSummaryMessage, stringLiteralPaddingReasonMessage,
		sqlTooLongDescriptionMessage, sqlTooLongSummaryMessage, sqlTooLongReasonMessage,
		groupByTooManyDescriptionMessage, groupByTooManySummaryMessage, groupByTooManyReasonMessage,
		orderByTooManyDescriptionMessage, orderByTooManySummaryMessage, orderByTooManyReasonMessage,
		groupByExpressionDescriptionMessage, groupByExpressionSummaryMessage, groupByExpressionReasonMessage,
		orderByExpressionDescriptionMessage, orderByExpressionSummaryMessage, orderByExpressionReasonMessage,
		orderByRandomDescriptionMessage, orderByRandomSummaryMessage, orderByRandomReasonMessage,
		groupByConstantDescriptionMessage, groupByConstantSummaryMessage, groupByConstantReasonMessage,
		subqueryCountDescriptionMessage, subqueryCountSummaryMessage, subqueryCountReasonMessage,
		subqueryDepthDescriptionMessage, subqueryDepthSummaryMessage, subqueryDepthReasonMessage,
		scalarSubqueryDescriptionMessage, scalarSubquerySummaryMessage, scalarSubqueryReasonMessage, scalarSubquerySourceGuidanceMessage,
		notInSubqueryDescriptionMessage, notInSubquerySummaryMessage, notInSubqueryReasonMessage,
		tooManyRelationsDescriptionMessage, tooManyRelationsSummaryMessage, tooManyRelationsReasonMessage,
		repeatedRelationDescriptionMessage, repeatedRelationSummaryMessage, repeatedRelationReasonMessage,
		multiRelationDMLDescriptionMessage, multiRelationDMLSummaryMessage, multiRelationDMLReasonMessage,
		notInListNullDescriptionMessage, notInListNullSummaryMessage, notInListNullReasonMessage,
		insertValueCountDescriptionMessage, insertValueCountSummaryMessage, insertValueCountReasonMessage,
		insertTooManyRowsDescriptionMessage, insertTooManyRowsSummaryMessage, insertTooManyRowsReasonMessage,
		onConflictUpdateDescriptionMessage, onConflictUpdateSummaryMessage, onConflictUpdateReasonMessage,
		mergeStatementDescriptionMessage, mergeStatementSummaryMessage, mergeStatementReasonMessage,
		setOperationDedupDescriptionMessage, setOperationDedupSummaryMessage, setOperationDedupReasonMessage,
		predicateExpressionDescriptionMessage, predicateExpressionSummaryMessage, predicateExpressionReasonMessage,
		orDifferentRelationsDescriptionMessage, orDifferentRelationsSummaryMessage, orDifferentRelationsReasonMessage,
		duplicateRelationAliasDescriptionMessage, duplicateRelationAliasSummaryMessage, duplicateRelationAliasReasonMessage,
		redundantRelationAliasDescriptionMessage, redundantRelationAliasSummaryMessage, redundantRelationAliasReasonMessage,
		offsetPaginationDescriptionMessage, offsetPaginationSummaryMessage, offsetPaginationReasonMessage,
		crossJoinDescriptionMessage, crossJoinSummaryMessage, crossJoinReasonMessage,
		unqualifiedJoinColumnDescriptionMessage, unqualifiedJoinColumnSummaryMessage, unqualifiedJoinColumnReasonMessage,
		groupByDifferentRelationsDescriptionMessage, groupByDifferentRelationsSummaryMessage, groupByDifferentRelationsReasonMessage,
		orderByConstantDescriptionMessage, orderByConstantSummaryMessage, orderByConstantReasonMessage,
		mixedOrderDirectionsDescriptionMessage, mixedOrderDirectionsSummaryMessage, mixedOrderDirectionsReasonMessage,
		subqueryLimitDescriptionMessage, subqueryLimitSummaryMessage, subqueryLimitReasonMessage,
		dmlSubqueryDescriptionMessage, dmlSubquerySummaryMessage, dmlSubqueryReasonMessage,
		insertSelectDescriptionMessage, insertSelectSummaryMessage, insertSelectReasonMessage,
		selectDistinctDescriptionMessage, selectDistinctSummaryMessage, selectDistinctReasonMessage,
		distinctOnWithoutOrderDescriptionMessage, distinctOnWithoutOrderSummaryMessage, distinctOnWithoutOrderReasonMessage,
		distinctOnOrderMismatchDescriptionMessage, distinctOnOrderMismatchSummaryMessage, distinctOnOrderMismatchReasonMessage,
		invalidIndexDescriptionMessage, invalidIndexSummaryMessage, invalidIndexReasonMessage,
		sameColumnComparisonDescriptionMessage, sameColumnComparisonSummaryMessage, sameColumnComparisonReasonMessage,
		sequentialScanDescriptionMessage, explicitSortDescriptionMessage, highNestedLoopDescriptionMessage,
		largeAggregationDescriptionMessage, largeMaterializationDescriptionMessage, highCostSubplanDescriptionMessage,
		largeCTEScanDescriptionMessage,
		// plan_messages_assessment.go
		largeWindowSortDescriptionMessage, hashJoinBuildSideLargeDescriptionMessage,
		// plan_messages_partition.go
		partitionPruningIneffectiveDescriptionMessage,
		// plan_messages_selectivity.go
		poorIndexScanSelectivityDescriptionMessage,
		// messages.go index candidate templates
		btreeIndexSummaryMessage, btreeIndexReasonMessage, btreeIndexActionMessage,
		unsafeIndexSummaryMessage, unsafeIndexReasonMessage, indexRecommendationDescriptionMessage,
		// query_access_messages.go
		filterColumnWithoutUsableIndexDescriptionMessage, partitionKeyNotFilteredEstimateDescriptionMessage, partitionKeyNotFilteredRuntimeDescriptionMessage,
		// query_grouping_messages.go
		redundantGroupByEqualityDescriptionMessage, redundantGroupByEqualitySummaryMessage, redundantGroupByEqualityReasonMessage,
		havingRowFilterCandidateDescriptionMessage, havingRowFilterCandidateSummaryMessage, havingRowFilterCandidateReasonMessage,
		// query_join_messages.go
		outerJoinFilterRejectsNullsDescriptionMessage, outerJoinFilterRejectsNullsSummaryMessage, outerJoinFilterRejectsNullsReasonMessage,
		naturalJoinSchemaCouplingDescriptionMessage, naturalJoinSchemaCouplingSummaryMessage, naturalJoinSchemaCouplingReasonMessage,
		unusedOuterJoinUnprovenDescriptionMessage, unusedOuterJoinProvenDescriptionMessage, unusedOuterJoinSummaryMessage,
		unusedOuterJoinReasonMessage, limitOrderNotUniqueDescriptionMessage, limitOrderNotUniqueSummaryMessage,
		limitOrderNotUniqueReasonMessage, redundantDistinctDescriptionMessage, redundantDistinctSummaryMessage,
		redundantDistinctReasonMessage,
		// runtime_rule_messages.go
		inefficientIndexFilterRuntimeMessage, lossyBitmapRecheckRuntimeMessage, sortDiskSpillRuntimeMessage,
		hashBatchSpillRuntimeMessage, cardinalityMisestimateRuntimeMessage, nestedLoopRepeatedScanRuntimeMessage,
		subplanHighLoopsRuntimeMessage,
		// special_index_messages.go
		specialExpressionMessage, specialPartialMessage, specialTrgmMessage,
		specialIndexValidationMessage, specialIndexMissingProofMessage, hashAggregateEstimateMessage,
		// static_messages_cte_materialized.go
		cteMaterializedSingleRefDescriptionMessage, cteMaterializedSingleRefSummaryMessage, cteMaterializedSingleRefReasonMessage,
		// static_messages_forbidden.go
		forbiddenFunctionDescriptionMessage, forbiddenFunctionSummaryMessage, forbiddenFunctionReasonMessage,
	}
	for _, message := range standalone {
		register(message)
	}
	for _, group := range assessmentMessages {
		for _, message := range group {
			register(message)
		}
	}
	registerMessageGroups(queryDMLMessages)
	registerMessageGroups(queryExpressionMessages)
	registerMessageGroups(extraRuntimeMessages)
	registerMessageGroups(catalogWarningMessages)
	registerMessageGroups(identifierWarningMessages)
	return index
}

// NewMessageRef persists the stable template identity, English fallback text,
// and a defensive copy of the language-neutral template arguments. Copying the
// arguments keeps a concurrent renderer from observing a caller mutation.
func NewMessageRef(message *goi18n.Message, args map[string]any) *analysis.MessageRef {
	if message == nil {
		return nil
	}
	ref := &analysis.MessageRef{ID: message.ID, Default: message.Other}
	if len(args) > 0 {
		ref.Args = copyMessageArgs(args)
	}
	return ref
}

func copyMessageArgs(args map[string]any) map[string]any {
	if len(args) == 0 {
		return nil
	}
	// Template data is flat in this package. A shallow copy therefore isolates
	// the ref from caller mutation while preserving concrete numeric types that a
	// JSON round trip would degrade to float64.
	copied := make(map[string]any, len(args))
	for key, value := range args {
		copied[key] = value
	}
	return copied
}

// localized returns the materialized text together with the persisted template
// reference for the same message and arguments.
func localized(catalog *sqli18n.Catalog, language string, message *goi18n.Message, data map[string]any) (string, *analysis.MessageRef) {
	return localize(catalog, language, message, data), NewMessageRef(message, data)
}

// describe fills Description and DescriptionRef from one template.
func describe(issue *analysis.Issue, catalog *sqli18n.Catalog, language string, message *goi18n.Message, data map[string]any) *analysis.Issue {
	if issue == nil {
		return nil
	}
	text, ref := localized(catalog, language, message, data)
	issue.Description, issue.DescriptionRef = analysis.Message{Text: text}, ref
	if issue.DescriptionRef != nil {
		issue.Description.Ref = *issue.DescriptionRef
	}
	return issue
}

func describeTitled(issue *analysis.Issue, catalog *sqli18n.Catalog, language string, title, detail *goi18n.Message, data map[string]any) *analysis.Issue {
	issue = describe(issue, catalog, language, detail, data)
	if issue != nil {
		text, ref := localized(catalog, language, title, data)
		issue.Title = analysis.Message{Text: text, Ref: *ref}
	}
	return issue
}

// localizedSuggestion builds a suggestion that keeps both materialized text and
// the template references for its summary and reason.
func localizedSuggestion(id string, suggestionType analysis.SuggestionType, catalog *sqli18n.Catalog, language string,
	summary *goi18n.Message, summaryData map[string]any, reason *goi18n.Message, reasonData map[string]any) *analysis.Suggestion {
	suggestion := &analysis.Suggestion{ID: id, Type: suggestionType}
	if summary != nil {
		suggestion.Summary, suggestion.SummaryRef = localized(catalog, language, summary, summaryData)
	}
	if reason != nil {
		suggestion.Reason, suggestion.ReasonRef = localized(catalog, language, reason, reasonData)
	}
	return suggestion
}

// localizedAction builds an action whose explanation carries a template ref.
func localizedAction(actionType analysis.ActionType, sql string, catalog *sqli18n.Catalog, language string,
	explanation *goi18n.Message, data map[string]any) *analysis.Action {
	action := &analysis.Action{Type: actionType, SQL: sql}
	if explanation != nil {
		action.Explanation, action.ExplanationRef = localized(catalog, language, explanation, data)
	}
	return action
}

// RenderMessage re-renders one persisted message reference with the given
// catalog and language. An unknown template ID or an empty render falls back to
// the persisted default text so a stored artifact never loses its message.

// DescribeIndexRecommendationIssue fills the description and description
// reference of the aggregate PG.INDEX_RECOMMENDATION issue that carries index
// candidates produced outside a rule context.
func DescribeIndexRecommendationIssue(issue *analysis.Issue, catalog *sqli18n.Catalog, language string) *analysis.Issue {
	return describe(issue, catalog, language, indexRecommendationDescriptionMessage, nil)
}

func RenderMessage(catalog *sqli18n.Catalog, lang string, ref *analysis.MessageRef) string {
	if ref == nil {
		return ""
	}
	id := strings.TrimSpace(ref.ID)
	message := messageByID[id]
	if message == nil {
		// HypoPG scenario templates belong to the report projector. Resolve
		// persisted references against the same catalog used at projection.
		if !strings.HasPrefix(id, "report.hypopg.") && id != "report.notice.HYPOPG_SCENARIO_FAILED" {
			return ref.Default
		}
		message = &goi18n.Message{ID: id, Other: ref.Default}
	}
	data := ref.Args
	if len(data) == 0 {
		data = nil
	}
	rendered := localize(catalog, lang, message, data)
	if strings.TrimSpace(rendered) == "" {
		return ref.Default
	}
	return rendered
}

// RenderResult re-renders every message-backed field of an analysis result in
// the requested language and records that language on the copy. The caller's
// result, issues, suggestions, and actions are treated as concurrently readable
// shared data and are never mutated in place. Fields without a reference keep
// their existing text.
func RenderResult(result *analysis.AnalyzeResult, catalog *sqli18n.Catalog, lang string) *analysis.AnalyzeResult {
	if result == nil {
		return nil
	}
	rendered := result.Clone()
	rendered.RenderMessages(lang, func(ref analysis.MessageRef, language string) string {
		return RenderMessage(catalog, language, &ref)
	})
	rendered.Language = lang
	for _, issue := range rendered.Issues {
		if issue == nil {
			continue
		}
		if issue.DescriptionRef != nil {
			issue.Description.Text = RenderMessage(catalog, lang, issue.DescriptionRef)
		}
		for _, suggestion := range issue.Suggestions {
			if suggestion == nil {
				continue
			}
			if suggestion.SummaryRef != nil {
				suggestion.Summary = RenderMessage(catalog, lang, suggestion.SummaryRef)
			}
			if suggestion.ReasonRef != nil {
				suggestion.Reason = RenderMessage(catalog, lang, suggestion.ReasonRef)
			}
			if action := suggestion.Action; action != nil && action.ExplanationRef != nil {
				action.Explanation = RenderMessage(catalog, lang, action.ExplanationRef)
			}
		}
	}
	return rendered
}

// sortedMessageIDs lists the registered template IDs. It exists for tests and
// diagnostics that need to confirm registry coverage.
func sortedMessageIDs() []string {
	ids := make([]string, 0, len(messageByID))
	for id := range messageByID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
