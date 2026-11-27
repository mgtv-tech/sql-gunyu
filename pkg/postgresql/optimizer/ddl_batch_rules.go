package optimizer

import (
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// AnalyzeCriticalDDLBatch reviews an ordered migration script. It never
// executes SQL. Analyze and AnalyzeDDL remain one-statement.
func AnalyzeCriticalDDLBatch(batch *parser.DDLBatch, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	return AnalyzeCriticalDDLBatchWithPolicies(batch, catalog, language, messages, DefaultRulePolicy(), analysis.DefaultDiagnosticPolicy())
}

// AnalyzeCriticalDDLBatchWithPolicies reviews an ordered migration script
// using immutable rule and diagnostic policy snapshots. It never executes SQL.
func AnalyzeCriticalDDLBatchWithPolicies(batch *parser.DDLBatch, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog, rulePolicy RulePolicy, diagnosticPolicy analysis.DiagnosticPolicy) []*analysis.Issue {
	if batch == nil {
		return nil
	}
	rules := resolvedRulePolicy(rulePolicy)
	policy := resolvedDiagnosticPolicy(diagnosticPolicy)
	var issues []*analysis.Issue
	depth := 0
	var openBegin *parser.DDLStatement
	type enumAdd struct {
		typeName string
		value    string
	}
	pendingEnums := make([]enumAdd, 0)
	enabledRLS := map[string]*parser.DDLStatement{}
	policyTables := map[string]bool{}
	timeoutSet := false
	pendingNotValid := map[string]*parser.DDLStatement{}
	for _, statement := range batch.Statements {
		if statement == nil {
			continue
		}
		for _, issue := range AnalyzeCriticalDDLWithPolicies(statement, catalog, language, messages, rules, policy) {
			if issue != nil && issue.Rule != "PG.RLS_ENABLED_WITHOUT_POLICY" {
				issues = append(issues, issue)
			}
		}
		switch statement.Kind {
		case parser.DDLBegin:
			if depth > 0 {
				issues = append(issues, ddlIssue("PG.TRANSACTION_NESTING", analysis.IssueSourceAST, "BEGIN",
					"", "", "", statement.Location,
					messages, language, transactionNestingDescriptionMessage, nil))
			}
			if depth == 0 {
				openBegin = statement
			}
			depth++
		case parser.DDLCommit, parser.DDLRollback:
			if depth > 0 {
				depth--
			}
			if depth == 0 {
				openBegin = nil
				pendingEnums = pendingEnums[:0]
			}
		}
		if concurrentIndexInTransaction(statement) && depth > 0 {
			issues = append(issues, ddlIssue("PG.CONCURRENT_INDEX_IN_TRANSACTION", analysis.IssueSourceAST, concurrentClause(statement),
				"", firstRelationTable(statement), "", statement.Location,
				messages, language, concurrentIndexInTransactionDescriptionMessage, map[string]any{"Operation": concurrentOperation(statement)}))
		}
		if statement.Kind == parser.DDLAlterEnum && statement.EnumValue != "" && depth > 0 {
			pendingEnums = append(pendingEnums, enumAdd{typeName: statement.EnumType.Value, value: statement.EnumValue})
		} else if depth > 0 {
			for _, added := range pendingEnums {
				if enumUsedInStatement(statement, added.typeName, added.value) {
					issues = append(issues, ddlIssue("PG.ENUM_VALUE_USED_BEFORE_COMMIT", analysis.IssueSourceAST, "ALTER TYPE",
						"", added.typeName, "", statement.Location,
						messages, language, enumValueUsedBeforeCommitDescriptionMessage, map[string]any{
							"Type": displayIdentifier(parser.Identifier{Value: added.typeName, Original: added.typeName}), "Value": added.value,
						}))
				}
			}
		}
		if hasEnableRowSecurity(statement) {
			enabledRLS[relationKey(statement)] = statement
		}
		if statement.Kind == parser.DDLCreatePolicy {
			policyTables[relationKey(statement)] = true
		}
		if statement.LockTimeoutSet || statement.StatementTimeoutSet {
			timeoutSet = true
		}
		for _, command := range statement.Commands {
			if (command.Kind == parser.DDLAddCheck || command.Kind == parser.DDLAddForeignKey) && command.SkipValidation && command.Constraint.Value != "" {
				pendingNotValid[command.Constraint.Value] = statement
			}
			if command.Kind == parser.DDLValidateConstraint {
				delete(pendingNotValid, command.Constraint.Value)
			}
		}
	}
	if !timeoutSet {
		issues = append(issues, ddlIssue("PG.MIGRATION_TIMEOUT_MISSING", analysis.IssueSourceAST, "SET",
			"", "", "", batch.Statements[0].Location,
			messages, language, migrationTimeoutMissingDescriptionMessage, nil))
	}
	for name, statement := range pendingNotValid {
		issues = append(issues, ddlIssue("PG.VALIDATE_CONSTRAINT_REQUIRED", analysis.IssueSourceAST, "ALTER TABLE",
			"", firstRelationTable(statement), name, statement.Location,
			messages, language, validateConstraintRequiredDescriptionMessage, map[string]any{"Constraint": name}))
	}
	if depth > 0 && openBegin != nil {
		issues = append(issues, ddlIssue("PG.TRANSACTION_LEFT_OPEN", analysis.IssueSourceAST, "BEGIN",
			"", "", "", openBegin.Location,
			messages, language, transactionLeftOpenDescriptionMessage, nil))
	}
	for key, statement := range enabledRLS {
		if policyTables[key] {
			continue
		}
		issues = append(issues, analyzeRLSEnabledWithoutPolicy(statement, catalog, language, messages)...)
	}
	for _, issue := range issues {
		if issue == nil || len(issue.Suggestions) > 0 {
			continue
		}
		issue.Suggestions = []*analysis.Suggestion{localizedSuggestion(
			issue.Rule+".REVIEW", analysis.SuggestionConfiguration, messages, language,
			criticalDDLReviewSummaryMessage, nil, criticalDDLReviewReasonMessage, nil,
		)}
	}
	return finalizeIssues(issues, rules, policy.Severity)
}

func concurrentIndexInTransaction(statement *parser.DDLStatement) bool {
	if statement == nil || !statement.Concurrent {
		return false
	}
	switch statement.Kind {
	case parser.DDLCreateIndex, parser.DDLDropIndex, parser.DDLReindex:
		return true
	}
	return false
}

func concurrentClause(statement *parser.DDLStatement) string {
	switch statement.Kind {
	case parser.DDLDropIndex:
		return "DROP INDEX"
	case parser.DDLReindex:
		return "REINDEX"
	default:
		return "CREATE INDEX"
	}
}

func concurrentOperation(statement *parser.DDLStatement) string {
	switch statement.Kind {
	case parser.DDLDropIndex:
		return "DROP INDEX"
	case parser.DDLReindex:
		return "REINDEX"
	default:
		return "CREATE INDEX"
	}
}

func hasEnableRowSecurity(statement *parser.DDLStatement) bool {
	if statement == nil {
		return false
	}
	for _, command := range statement.Commands {
		if command.Kind == parser.DDLEnableRowSecurity {
			return true
		}
	}
	return false
}

func analyzeRLSEnabledWithoutPolicy(statement *parser.DDLStatement, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	relation := catalog.Relation(0)
	reference := parser.RelationRef{}
	if len(statement.Relations) > 0 {
		reference = statement.Relations[0]
		if catalog != nil {
			for ordinal := range statement.Relations {
				if hit := catalog.Relation(ordinal); hit != nil {
					relation = hit
					reference = statement.Relations[ordinal]
					break
				}
			}
		}
	}
	if relation != nil && relation.RowSecurityPolicies > 0 {
		return nil
	}
	table, schema := ddlRelationName(reference, relation)
	source := analysis.IssueSourceAST
	catalogDetail := localize(messages, language, rlsCatalogUnknownMessage, nil)
	if relation != nil {
		source = analysis.IssueSourceCombined
		catalogDetail = localize(messages, language, rlsCatalogNoPolicyMessage, nil)
	}
	return []*analysis.Issue{ddlIssue("PG.RLS_ENABLED_WITHOUT_POLICY", source, "ALTER TABLE", schema, table, "", statement.Location,
		messages, language, rlsEnabledWithoutPolicyDescriptionMessage, map[string]any{
			"Table": ddlRelationDisplay(reference, relation), "Catalog": catalogDetail,
		})}
}

func relationKey(statement *parser.DDLStatement) string {
	if statement == nil || len(statement.Relations) == 0 {
		return ""
	}
	rel := statement.Relations[0]
	return strings.ToLower(rel.Schema.Value) + "." + strings.ToLower(rel.Name.Value)
}

func firstRelationTable(statement *parser.DDLStatement) string {
	if statement == nil || len(statement.Relations) == 0 {
		return ""
	}
	return statement.Relations[0].Name.Value
}

func enumUsedInStatement(statement *parser.DDLStatement, typeName, value string) bool {
	if statement == nil || typeName == "" || value == "" || statement.Kind == parser.DDLAlterEnum {
		return false
	}
	sql := strings.ToLower(statement.SQL)
	literal := "'" + strings.ToLower(value) + "'"
	typeFold := strings.ToLower(typeName)
	if !strings.Contains(sql, literal) || !strings.Contains(sql, typeFold) {
		return false
	}
	for _, got := range statement.StringLiterals {
		if got == value {
			return true
		}
	}
	return strings.Contains(sql, literal+"::"+typeFold) || strings.Contains(sql, "cast("+literal+" as "+typeFold)
}
