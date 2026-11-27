package optimizer

import (
	"encoding/json"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

const (
	defaultLateralOuterMinimumRows int64 = 1000
	defaultInsertSelectRowsMaximum int64 = 1000
)

// QueryDMLRules returns DQL/DML warning rules in stable factory order.
func QueryDMLRules() []Rule {
	return queryDMLRules(analysis.DefaultDiagnosticPolicy().Thresholds, DefaultRulePolicy())
}

func queryDMLRules(thresholds analysis.DiagnosticThresholds, policy RulePolicy) []Rule {
	return []Rule{
		windowOrderRequiredRule{},
		windowFrameSurpriseRule{},
		windowPartitionTooLargeRule{minimumRows: thresholds.LargeSortRows},
		lateralHighFrequencyRule{minimumOuterRows: policy.LateralOuterMinimumRows},
		dataModifyingCTERule{},
		reusedMaterializedCTERule{},
		notMaterializedRecomputationRule{},
		volatileFunctionFilterRule{},
		ctidReferenceRule{},
		insertSelectRowsExceedsRule{maximumRows: policy.InsertSelectRowsMaximum},
		updateKeyColumnRule{},
	}
}

func queryDMLSubRules(kind string) []string { return []string{"PG." + kind + ".REVIEW"} }

func queryDMLIssue(ctx *AnalyzeContext, ruleName, category, clause string, severity analysis.Severity, source analysis.IssueSource, schema, table, column string, location parser.Location, data map[string]any) *analysis.Issue {
	kind := strings.TrimPrefix(ruleName, "PG.")
	messages := queryDMLMessages[kind]
	issue := describe(&analysis.Issue{
		Rule: ruleName, Source: source, Category: category, Type: kind, Severity: severity, Clause: clause,
		Schema: schema, Table: table, Column: column,
		Suggestions: []*analysis.Suggestion{localizedSuggestion(
			queryDMLSubRules(kind)[0], analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
			messages[1], data, messages[2], data,
		)},
	}, ctx.Catalog, ctx.Language, messages[0], data)
	if location.EndOffset > location.StartOffset {
		issue.Location = analysisLocation(location)
	}
	return issue
}

type windowOrderRequiredRule struct{}

func (windowOrderRequiredRule) Name() string              { return "PG.WINDOW_ORDER_REQUIRED" }
func (windowOrderRequiredRule) SubRules() []string        { return queryDMLSubRules("WINDOW_ORDER_REQUIRED") }
func (windowOrderRequiredRule) Requirements() Requirement { return RequiresAST }
func (windowOrderRequiredRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Statement == nil {
		return nil
	}
	var issues []*analysis.Issue
	for _, fact := range ctx.Statement.QueryDMLFacts {
		if fact.Kind != parser.QueryDMLWindow || fact.HasOrder {
			continue
		}
		if _, ok := parserOrderSensitiveWindow(fact.FunctionName); !ok {
			continue
		}
		issues = append(issues, queryDMLIssue(ctx, "PG.WINDOW_ORDER_REQUIRED", "DETERMINISM", fact.Clause, analysis.SeverityWarning, analysis.IssueSourceAST, "", "", "", fact.Location, map[string]any{"Function": fact.FunctionName}))
	}
	return issues
}

type windowFrameSurpriseRule struct{}

func (windowFrameSurpriseRule) Name() string              { return "PG.WINDOW_FRAME_SURPRISE" }
func (windowFrameSurpriseRule) SubRules() []string        { return queryDMLSubRules("WINDOW_FRAME_SURPRISE") }
func (windowFrameSurpriseRule) Requirements() Requirement { return RequiresAST }
func (windowFrameSurpriseRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Statement == nil {
		return nil
	}
	var issues []*analysis.Issue
	for _, fact := range ctx.Statement.QueryDMLFacts {
		if fact.Kind != parser.QueryDMLWindow || fact.ExplicitFrame {
			continue
		}
		if fact.FunctionName != "last_value" && fact.FunctionName != "nth_value" {
			continue
		}
		issues = append(issues, queryDMLIssue(ctx, "PG.WINDOW_FRAME_SURPRISE", "CORRECTNESS", fact.Clause, analysis.SeverityWarning, analysis.IssueSourceAST, "", "", "", fact.Location, map[string]any{"Function": fact.FunctionName}))
	}
	return issues
}

type windowPartitionTooLargeRule struct{ minimumRows int64 }

func (windowPartitionTooLargeRule) Name() string {
	return "PG.WINDOW_PARTITION_TOO_LARGE"
}
func (windowPartitionTooLargeRule) SubRules() []string {
	return queryDMLSubRules("WINDOW_PARTITION_TOO_LARGE")
}
func (windowPartitionTooLargeRule) Requirements() Requirement { return RequiresBoth }
func (rule windowPartitionTooLargeRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if rule.minimumRows <= 0 || ctx == nil || ctx.Statement == nil || ctx.Plan == nil || ctx.Plan.Root == nil {
		return nil
	}
	hasWindow := false
	var location parser.Location
	for _, fact := range ctx.Statement.QueryDMLFacts {
		if fact.Kind == parser.QueryDMLWindow {
			hasWindow = true
			location = fact.Location
			break
		}
	}
	if !hasWindow {
		return nil
	}
	var issues []*analysis.Issue
	walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
		if node.NodeType != "WindowAgg" || len(node.Children) == 0 || node.Children[0] == nil {
			return
		}
		rows := node.Children[0].PlanRows
		if rows < rule.minimumRows {
			return
		}
		issues = append(issues, queryDMLIssue(ctx, "PG.WINDOW_PARTITION_TOO_LARGE", "PERFORMANCE", "WINDOW", analysis.SeverityWarning, analysis.IssueSourceCombined, node.Schema, node.Relation, "", location, map[string]any{"Rows": rows}))
	})
	return issues
}

type lateralHighFrequencyRule struct{ minimumOuterRows int64 }

func (lateralHighFrequencyRule) Name() string { return "PG.LATERAL_HIGH_FREQUENCY" }
func (lateralHighFrequencyRule) SubRules() []string {
	return queryDMLSubRules("LATERAL_HIGH_FREQUENCY")
}
func (lateralHighFrequencyRule) Requirements() Requirement { return RequiresBoth }
func (rule lateralHighFrequencyRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if rule.minimumOuterRows <= 0 || ctx == nil || ctx.Statement == nil || ctx.Plan == nil || ctx.Plan.Root == nil {
		return nil
	}
	aliases := map[string]parser.Location{}
	var fallback parser.Location
	for _, fact := range ctx.Statement.QueryDMLFacts {
		if fact.Kind != parser.QueryDMLLateral {
			continue
		}
		fallback = fact.Location
		if fact.Alias.Value != "" {
			aliases[fact.Alias.Value] = fact.Location
		}
	}
	if len(aliases) == 0 && fallback.EndOffset <= fallback.StartOffset && !ctx.Statement.HasFeature(parser.FeatureLateral) {
		return nil
	}
	if len(aliases) == 0 && !ctx.Statement.HasFeature(parser.FeatureLateral) {
		return nil
	}
	var issues []*analysis.Issue
	walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
		if node.NodeType != "Nested Loop" {
			return
		}
		outer, inner := nestedLoopSides(node)
		if outer == nil || inner == nil || outer.PlanRows < rule.minimumOuterRows || !lateralInnerExpensive(inner) {
			return
		}
		location := fallback
		if loc, ok := aliases[inner.Alias]; ok {
			location = loc
		} else if len(aliases) > 0 {
			return
		}
		issues = append(issues, queryDMLIssue(ctx, "PG.LATERAL_HIGH_FREQUENCY", "PERFORMANCE", "FROM", analysis.SeverityWarning, analysis.IssueSourceCombined, inner.Schema, inner.Relation, "", location, map[string]any{"Rows": outer.PlanRows}))
	})
	return issues
}

type dataModifyingCTERule struct{}

func (dataModifyingCTERule) Name() string              { return "PG.DATA_MODIFYING_CTE" }
func (dataModifyingCTERule) SubRules() []string        { return queryDMLSubRules("DATA_MODIFYING_CTE") }
func (dataModifyingCTERule) Requirements() Requirement { return RequiresAST }
func (dataModifyingCTERule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Statement == nil {
		return nil
	}
	var issues []*analysis.Issue
	for _, definition := range ctx.Statement.CTEDefinitions {
		operation := dataModifyingCTEOperation(definition.Kind)
		if operation == "" {
			continue
		}
		issues = append(issues, queryDMLIssue(ctx, "PG.DATA_MODIFYING_CTE", "DML", "WITH", analysis.SeverityWarning, analysis.IssueSourceAST, "", "", "", definition.Location, map[string]any{
			"Name": definition.Name.Value, "Operation": operation,
		}))
	}
	return issues
}

type reusedMaterializedCTERule struct{}

func (reusedMaterializedCTERule) Name() string {
	return "PG.REUSED_MATERIALIZED_CTE"
}
func (reusedMaterializedCTERule) SubRules() []string {
	return queryDMLSubRules("REUSED_MATERIALIZED_CTE")
}
func (reusedMaterializedCTERule) Requirements() Requirement { return RequiresBoth }
func (reusedMaterializedCTERule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeRepeatedCTE(ctx, "MATERIALIZED", true, "PG.REUSED_MATERIALIZED_CTE")
}

type notMaterializedRecomputationRule struct{}

func (notMaterializedRecomputationRule) Name() string {
	return "PG.NOT_MATERIALIZED_RECOMPUTATION"
}
func (notMaterializedRecomputationRule) SubRules() []string {
	return queryDMLSubRules("NOT_MATERIALIZED_RECOMPUTATION")
}
func (notMaterializedRecomputationRule) Requirements() Requirement { return RequiresBoth }
func (notMaterializedRecomputationRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeRepeatedCTE(ctx, "NOT MATERIALIZED", false, "PG.NOT_MATERIALIZED_RECOMPUTATION")
}

type volatileFunctionFilterRule struct{}

func (volatileFunctionFilterRule) Name() string {
	return "PG.VOLATILE_FUNCTION_FILTER"
}
func (volatileFunctionFilterRule) SubRules() []string {
	return queryDMLSubRules("VOLATILE_FUNCTION_FILTER")
}
func (volatileFunctionFilterRule) Requirements() Requirement { return RequiresAST }
func (volatileFunctionFilterRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Statement == nil {
		return nil
	}
	var issues []*analysis.Issue
	for _, fact := range ctx.Statement.QueryDMLFacts {
		if fact.Kind != parser.QueryDMLVolatileFilter {
			continue
		}
		issues = append(issues, queryDMLIssue(ctx, "PG.VOLATILE_FUNCTION_FILTER", "CORRECTNESS", fact.Clause, analysis.SeverityWarning, analysis.IssueSourceAST, "", "", "", fact.Location, map[string]any{
			"Clause": fact.Clause, "Function": displayQueryDMLFunction(fact.FunctionSchema, fact.FunctionName),
		}))
	}
	return issues
}

type ctidReferenceRule struct{}

func (ctidReferenceRule) Name() string              { return "PG.CTID_REFERENCE" }
func (ctidReferenceRule) SubRules() []string        { return queryDMLSubRules("CTID_REFERENCE") }
func (ctidReferenceRule) Requirements() Requirement { return RequiresAST }
func (ctidReferenceRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Statement == nil {
		return nil
	}
	var issues []*analysis.Issue
	for _, fact := range ctx.Statement.QueryDMLFacts {
		if fact.Kind != parser.QueryDMLCTID {
			continue
		}
		schema, table := relationForQueryBlock(ctx.Statement, fact.QueryBlockID)
		issues = append(issues, queryDMLIssue(ctx, "PG.CTID_REFERENCE", "CORRECTNESS", fact.Clause, analysis.SeverityWarning, analysis.IssueSourceAST, schema, table, "ctid", fact.Location, nil))
	}
	return issues
}

type insertSelectRowsExceedsRule struct{ maximumRows int64 }

func (insertSelectRowsExceedsRule) Name() string {
	return "PG.INSERT_SELECT_ROWS_EXCEEDS"
}
func (insertSelectRowsExceedsRule) SubRules() []string {
	return queryDMLSubRules("INSERT_SELECT_ROWS_EXCEEDS")
}
func (insertSelectRowsExceedsRule) Requirements() Requirement { return RequiresBoth }
func (rule insertSelectRowsExceedsRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if rule.maximumRows <= 0 || ctx == nil || ctx.Statement == nil || ctx.Plan == nil || ctx.Plan.Root == nil {
		return nil
	}
	if ctx.Statement.Kind != parser.StatementInsert || !ctx.Statement.InsertSelectSource {
		return nil
	}
	target, binding := dmlAffectedRowsTarget(ctx, 0)
	if target == nil || binding == nil {
		return nil
	}
	modifyTable := dmlAffectedRowsModifyTable(ctx.Plan.Root, "Insert", target, binding)
	rows, ok := dmlModifyTableInputRows(modifyTable)
	if !ok || rows <= rule.maximumRows {
		return nil
	}
	return []*analysis.Issue{queryDMLIssue(ctx, "PG.INSERT_SELECT_ROWS_EXCEEDS", "PERFORMANCE", "INSERT", analysis.SeverityWarning, analysis.IssueSourceCombined, target.Schema, target.Name, "", binding.Reference.Location, map[string]any{
		"Rows": rows, "Maximum": rule.maximumRows,
	})}
}

type updateKeyColumnRule struct{}

func (updateKeyColumnRule) Name() string              { return "PG.UPDATE_KEY_COLUMN" }
func (updateKeyColumnRule) SubRules() []string        { return queryDMLSubRules("UPDATE_KEY_COLUMN") }
func (updateKeyColumnRule) Requirements() Requirement { return RequiresMetadata }
func (updateKeyColumnRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Statement == nil || ctx.Statement.Kind != parser.StatementUpdate {
		return nil
	}
	target := rootWriteTarget(ctx)
	if target == nil {
		return nil
	}
	var issues []*analysis.Issue
	seen := map[string]struct{}{}
	for _, assignment := range ctx.Statement.UpdateAssignments {
		if assignment.Default || assignment.Column.Value == "" {
			continue
		}
		if _, duplicate := seen[assignment.Column.Value]; duplicate {
			continue
		}
		indexName := updateKeyIndexName(target, assignment.Column.Value)
		if indexName == "" {
			continue
		}
		seen[assignment.Column.Value] = struct{}{}
		issues = append(issues, queryDMLIssue(ctx, "PG.UPDATE_KEY_COLUMN", "DML", assignment.Clause, analysis.SeverityWarning, analysis.IssueSourceCombined, target.Schema, target.Name, assignment.Column.Value, assignment.Location, map[string]any{
			"Column": assignment.Column.Value, "Index": indexName,
		}))
	}
	return issues
}

func parserOrderSensitiveWindow(name string) (string, bool) {
	switch name {
	case "row_number", "rank", "dense_rank", "percent_rank", "cume_dist", "ntile", "lag", "lead", "first_value", "last_value", "nth_value":
		return name, true
	}
	return "", false
}

func nestedLoopSides(node *explain.PlanNode) (outer, inner *explain.PlanNode) {
	if node == nil {
		return nil, nil
	}
	for _, child := range node.Children {
		if child == nil {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(child.ParentRelationship)) {
		case "outer":
			if outer != nil {
				return nil, nil
			}
			outer = child
		case "inner":
			if inner != nil {
				return nil, nil
			}
			inner = child
		}
	}
	return outer, inner
}

func lateralInnerExpensive(inner *explain.PlanNode) bool {
	if inner == nil {
		return false
	}
	node := inner
	if node.NodeType == "Materialize" || node.NodeType == "Memoize" {
		if len(node.Children) == 0 || node.Children[0] == nil {
			return false
		}
		node = node.Children[0]
	}
	switch node.NodeType {
	case "Index Scan", "Index Only Scan", "Bitmap Index Scan", "Bitmap Heap Scan":
		return node.PlanRows >= 1000
	case "Seq Scan", "Parallel Seq Scan", "Subquery Scan", "Function Scan", "CTE Scan":
		return true
	default:
		return node.PlanRows >= 1000
	}
}

func dataModifyingCTEOperation(kind parser.StatementKind) string {
	switch kind {
	case parser.StatementInsert:
		return "INSERT"
	case parser.StatementUpdate:
		return "UPDATE"
	case parser.StatementDelete:
		return "DELETE"
	case parser.StatementMerge:
		return "MERGE"
	default:
		return ""
	}
}

func analyzeRepeatedCTE(ctx *AnalyzeContext, materialization string, requireFilter bool, ruleName string) []*analysis.Issue {
	if ctx == nil || ctx.Statement == nil || ctx.Plan == nil || ctx.Plan.Root == nil {
		return nil
	}
	counts := make([]int, len(ctx.Statement.CTEDefinitions))
	for _, definitionIndex := range parser.ResolveCTEReferences(ctx.Statement) {
		if definitionIndex >= 0 {
			counts[definitionIndex]++
		}
	}
	var issues []*analysis.Issue
	for index, definition := range ctx.Statement.CTEDefinitions {
		if definition.Materialization != materialization || counts[index] < 2 {
			continue
		}
		scans := 0
		filtered := false
		walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
			if node.NodeType != "CTE Scan" || nativeAttrString(node, "CTE Name") != definition.Name.Value {
				return
			}
			scans++
			if planNodeHasFilter(node) {
				filtered = true
			}
		})
		if requireFilter && !filtered {
			continue
		}
		if !requireFilter && scans < 2 {
			continue
		}
		issues = append(issues, queryDMLIssue(ctx, ruleName, "PERFORMANCE", "WITH", analysis.SeverityWarning, analysis.IssueSourceCombined, "", "", "", definition.Location, map[string]any{"Name": definition.Name.Value}))
	}
	return issues
}

func planNodeHasFilter(node *explain.PlanNode) bool {
	if node == nil {
		return false
	}
	for _, condition := range node.Conditions {
		if condition.Kind == "Filter" && condition.Expression != "" {
			return true
		}
	}
	return nativeAttrString(node, "Filter") != ""
}

func nativeAttrString(node *explain.PlanNode, key string) string {
	if node == nil || node.NativeAttrs == nil {
		return ""
	}
	raw, ok := node.NativeAttrs[key]
	if !ok {
		return ""
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	return value
}

func displayQueryDMLFunction(schema, name string) string {
	if schema == "" || schema == "pg_catalog" {
		return name
	}
	return schema + "." + name
}

func updateKeyIndexName(relation *pgdb.Relation, column string) string {
	if relation == nil || column == "" {
		return ""
	}
	for _, index := range relation.Indexes {
		if !index.Live || !index.Valid || index.Expression != "" {
			continue
		}
		for _, key := range index.KeyColumns {
			if key == column {
				if index.Name != "" {
					return index.Name
				}
				return column
			}
		}
	}
	return ""
}
