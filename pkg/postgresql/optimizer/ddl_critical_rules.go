package optimizer

import (
	"fmt"
	"strings"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// AnalyzeCriticalDDL runs the six destructive DDL rules. Catalog may be nil;
// AST-proven intent is still reported while catalog-dependent detail is marked
// unknown. The function never renders an action.
func AnalyzeCriticalDDL(statement *parser.DDLStatement, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	return AnalyzeCriticalDDLWithPolicies(statement, catalog, language, messages, DefaultRulePolicy(), analysis.DefaultDiagnosticPolicy())
}

// AnalyzeCriticalDDLWithPolicies reviews one DDL statement using immutable rule
// and diagnostic policy snapshots.
func AnalyzeCriticalDDLWithPolicies(statement *parser.DDLStatement, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog, rulePolicy RulePolicy, diagnosticPolicy analysis.DiagnosticPolicy) []*analysis.Issue {
	if statement == nil {
		return nil
	}
	rules := resolvedRulePolicy(rulePolicy)
	policy := resolvedDiagnosticPolicy(diagnosticPolicy)
	thresholds := policy.Thresholds
	var issues []*analysis.Issue
	switch statement.Kind {
	case parser.DDLTruncate:
		issues = append(issues, analyzeTruncateDDL(statement, catalog, language, messages)...)
		issues = append(issues, analyzeTruncateCascade(statement, catalog, language, messages)...)
	case parser.DDLDropTable:
		issues = append(issues, analyzeDropTableDDL(statement, catalog, language, messages)...)
		issues = append(issues, analyzeDropCascadeDDL(statement, catalog, language, messages)...)
	case parser.DDLDropDatabase:
		issues = append(issues, analyzeDropDatabaseDDL(statement, language, messages)...)
	case parser.DDLAlterTable:
		issues = append(issues, analyzeAlterTableDDL(statement, catalog, language, messages)...)
		issues = append(issues, analyzeLoggedUnloggedCommands(statement, catalog, language, messages)...)
		if hasEnableRowSecurity(statement) {
			issues = append(issues, analyzeRLSEnabledWithoutPolicy(statement, catalog, language, messages)...)
		}
	default:
		issues = append(issues, analyzeGovernanceDDL(statement, catalog, language, messages)...)
	}
	issues = append(issues, analyzeWarningDDL(statement, catalog, language, messages, thresholds)...)
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		issue.Suggestions = []*analysis.Suggestion{localizedSuggestion(
			issue.Rule+".REVIEW", analysis.SuggestionConfiguration, messages, language,
			criticalDDLReviewSummaryMessage, nil, criticalDDLReviewReasonMessage, nil,
		)}
	}
	return finalizeIssues(issues, rules, policy.Severity)
}

func analyzeTruncateDDL(statement *parser.DDLStatement, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0, len(statement.Relations))
	for ordinal, reference := range statement.Relations {
		relation := catalog.Relation(ordinal)
		table, schema := ddlRelationName(reference, relation)
		catalogDetail := localize(messages, language, ddlCatalogUnavailableMessage, nil)
		source := analysis.IssueSourceAST
		if relation != nil {
			source = analysis.IssueSourceCombined
			catalogDetail = localize(messages, language, ddlTruncateCatalogMessage, map[string]any{"Rows": fmt.Sprintf("%.0f", relation.Tuples)})
		}
		issues = append(issues, ddlIssue("PG.TRUNCATE_STATEMENT", source, "TRUNCATE", schema, table, "", reference.Location,
			messages, language, truncateStatementDescriptionMessage, map[string]any{
				"Table": ddlRelationDisplay(reference, relation), "Cascade": ddlCascade(statement.Cascade, messages, language), "Catalog": catalogDetail,
			}))
	}
	return issues
}

func analyzeDropTableDDL(statement *parser.DDLStatement, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0, len(statement.Relations))
	for ordinal, reference := range statement.Relations {
		relation := catalog.Relation(ordinal)
		table, schema := ddlRelationName(reference, relation)
		detail := dependencyDetail(messages, language, nil, -1)
		source := analysis.IssueSourceAST
		if relation != nil {
			source = analysis.IssueSourceCombined
			detail = dependencyDetail(messages, language, relation.Dependencies, relation.DependentObjects)
		}
		issues = append(issues, ddlIssue("PG.DROP_TABLE", source, "DROP TABLE", schema, table, "", reference.Location,
			messages, language, dropTableDescriptionMessage, map[string]any{
				"Table": ddlRelationDisplay(reference, relation), "IfExists": ddlIfExists(statement.MissingOK, messages, language),
				"Cascade": ddlCascade(statement.Cascade, messages, language), "Catalog": detail,
			}))
	}
	return issues
}

func analyzeDropDatabaseDDL(statement *parser.DDLStatement, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0, len(statement.Objects))
	for index, object := range statement.Objects {
		location := statement.Location
		if index < len(statement.ObjectLocations) {
			location = statement.ObjectLocations[index]
		}
		issues = append(issues, ddlIssue("PG.DROP_DATABASE", analysis.IssueSourceAST, "DROP DATABASE", "", object.Value, "", location,
			messages, language, dropDatabaseDescriptionMessage, map[string]any{
				"Database": displayIdentifier(object), "IfExists": ddlIfExists(statement.MissingOK, messages, language),
			}))
	}
	return issues
}

func analyzeAlterTableDDL(statement *parser.DDLStatement, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	if len(statement.Relations) != 1 {
		return nil
	}
	reference := statement.Relations[0]
	relation := catalog.Relation(0)
	table, schema := ddlRelationName(reference, relation)
	var issues []*analysis.Issue
	for _, command := range statement.Commands {
		switch command.Kind {
		case parser.DDLDropColumn:
			source := analysis.IssueSourceAST
			detail := dependencyDetail(messages, language, nil, -1)
			if relation != nil {
				source = analysis.IssueSourceCombined
				detail = localize(messages, language, ddlColumnUnavailableMessage, nil)
			}
			if column := ddlCatalogColumn(relation, command.Column.Value); column != nil {
				detail = dependencyDetail(messages, language, column.Dependencies, column.DependentObjects)
			}
			issues = append(issues, ddlIssue("PG.DROP_COLUMN", source, "ALTER TABLE", schema, table, command.Column.Value, command.Location,
				messages, language, dropColumnDescriptionMessage, map[string]any{
					"Table": ddlRelationDisplay(reference, relation), "Column": displayIdentifier(command.Column),
					"Cascade": ddlCascade(command.Cascade, messages, language), "Catalog": detail,
				}))
		case parser.DDLAlterColumnType:
			issues = append(issues, analyzeAlterColumnType(command, reference, relation, catalog, language, messages))
		case parser.DDLDropConstraint:
			issues = append(issues, analyzeDropConstraint(command, reference, relation, language, messages))
		}
	}
	return issues
}

func analyzeAlterColumnType(command parser.DDLCommand, reference parser.RelationRef, relation *pgdb.DDLRelation, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog) *analysis.Issue {
	table, schema := ddlRelationName(reference, relation)
	oldType := localize(messages, language, ddlOldTypeUnknownMessage, nil)
	coercion := localize(messages, language, ddlCoercionUnknownMessage, nil)
	source := analysis.IssueSourceAST
	if relation != nil {
		source = analysis.IssueSourceCombined
		oldType = localize(messages, language, ddlOldTypeColumnUnavailableMessage, nil)
	}
	if column := ddlCatalogColumn(relation, command.Column.Value); column != nil {
		oldType = column.TypeName
		if column.TypeModifier >= 0 {
			oldType = localize(messages, language, ddlOldTypmodMessage, map[string]any{"Type": oldType, "Typmod": column.TypeModifier})
		}
		if target, ok := catalog.TargetTypes[command.NewType]; ok {
			switch {
			case target.OID == column.TypeOID:
				coercion = localize(messages, language, ddlCoercionSameTypeMessage, nil)
			case catalog.BinaryCasts[[2]uint32{column.TypeOID, target.OID}]:
				coercion = localize(messages, language, ddlCoercionBinaryMessage, nil)
			default:
				coercion = localize(messages, language, ddlCoercionNotProvenMessage, nil)
			}
		} else {
			coercion = localize(messages, language, ddlTargetTypeUnknownMessage, nil)
		}
	}
	typmod := ""
	if command.HasTypeModifier {
		typmod = localize(messages, language, ddlTypmodMessage, map[string]any{"Typmod": command.NewTypeModifier})
	}
	using := ""
	if command.HasUsing {
		using = localize(messages, language, ddlUsingMessage, nil)
	}
	return ddlIssue("PG.ALTER_COLUMN_TYPE", source, "ALTER TABLE", schema, table, command.Column.Value, command.Location,
		messages, language, alterColumnTypeDescriptionMessage, map[string]any{
			"Table": ddlRelationDisplay(reference, relation), "Column": displayIdentifier(command.Column), "OldType": oldType,
			"NewType": command.NewType, "Typmod": typmod, "Using": using, "Coercion": coercion,
		})
}

func analyzeDropConstraint(command parser.DDLCommand, reference parser.RelationRef, relation *pgdb.DDLRelation, language string, messages *sqli18n.Catalog) *analysis.Issue {
	table, schema := ddlRelationName(reference, relation)
	kind := localize(messages, language, ddlConstraintUnknownMessage, nil)
	detail, column, backing := dependencyDetail(messages, language, nil, -1), "", ""
	source := analysis.IssueSourceAST
	if relation != nil {
		source = analysis.IssueSourceCombined
		detail = localize(messages, language, ddlConstraintUnavailableMessage, nil)
	}
	if command.ConstraintKind == "NOT NULL" {
		kind = localize(messages, language, ddlConstraintNotNullMessage, map[string]any{"Column": displayIdentifier(command.Column)})
		column = command.Column.Value
		if catalogColumn := ddlCatalogColumn(relation, command.Column.Value); catalogColumn != nil {
			if catalogColumn.NotNull {
				detail = localize(messages, language, ddlNotNullConfirmedMessage, nil)
			} else {
				detail = localize(messages, language, ddlNotNullNotConfirmedMessage, nil)
			}
		} else if relation != nil {
			detail = localize(messages, language, ddlColumnUnavailableMessage, nil)
		}
	} else if constraint := ddlCatalogConstraint(relation, command.Constraint.Value); constraint != nil {
		kind = localize(messages, language, ddlConstraintNamedMessage, map[string]any{
			"Kind": ddlConstraintKind(messages, language, constraint.Kind), "Name": displayIdentifier(command.Constraint),
		})
		detail = dependencyDetail(messages, language, constraint.Dependencies, constraint.DependentObjects)
		if constraint.BackingIndex != "" && (constraint.Kind == "p" || constraint.Kind == "u" || constraint.Kind == "x") {
			backing = localize(messages, language, ddlConstraintBackingIndexMessage, map[string]any{"Index": quotePGIdentifier(constraint.BackingIndex)})
		}
	} else if command.Constraint.Value != "" {
		kind = localize(messages, language, ddlConstraintNamedMessage, map[string]any{"Kind": kind, "Name": displayIdentifier(command.Constraint)})
	}
	return ddlIssue("PG.DROP_CONSTRAINT", source, "ALTER TABLE", schema, table, column, command.Location,
		messages, language, dropConstraintDescriptionMessage, map[string]any{
			"ConstraintKind": kind, "Table": ddlRelationDisplay(reference, relation), "Backing": backing,
			"Cascade": ddlCascade(command.Cascade, messages, language), "Catalog": detail,
		})
}

// CriticalDDLUnsupportedDescription localizes the explicit degradation for an
// ALTER TABLE subcommand outside the critical-rule model.
func CriticalDDLUnsupportedDescription(messages *sqli18n.Catalog, language, node string) string {
	return localize(messages, language, ddlUnsupportedNodeMessage, map[string]any{"Node": node})
}

// CriticalDDLMetadataFailureDescription localizes the non-fatal connected
// catalog degradation used by AnalysisAgent.AnalyzeDDL.
func CriticalDDLMetadataFailureDescription(messages *sqli18n.Catalog, language string) string {
	return localize(messages, language, ddlMetadataFailureMessage, nil)
}

func ddlCatalogColumn(relation *pgdb.DDLRelation, name string) *pgdb.DDLColumn {
	if relation == nil {
		return nil
	}
	for index := range relation.Columns {
		if relation.Columns[index].Name == name {
			return &relation.Columns[index]
		}
	}
	return nil
}

func ddlCatalogConstraint(relation *pgdb.DDLRelation, name string) *pgdb.DDLConstraint {
	if relation == nil {
		return nil
	}
	for index := range relation.Constraints {
		if relation.Constraints[index].Name == name {
			return &relation.Constraints[index]
		}
	}
	return nil
}

func ddlConstraintKind(messages *sqli18n.Catalog, language, kind string) string {
	switch kind {
	case "p":
		return localize(messages, language, ddlConstraintPrimaryMessage, nil)
	case "u":
		return localize(messages, language, ddlConstraintUniqueMessage, nil)
	case "f":
		return localize(messages, language, ddlConstraintForeignMessage, nil)
	case "c":
		return localize(messages, language, ddlConstraintCheckMessage, nil)
	case "x":
		return localize(messages, language, ddlConstraintExclusionMessage, nil)
	default:
		return localize(messages, language, ddlConstraintCatalogKindMessage, map[string]any{"Kind": kind})
	}
}

func dependencyDetail(messages *sqli18n.Catalog, language string, dependencies []string, count int64) string {
	if count < 0 {
		return localize(messages, language, ddlCatalogUnavailableMessage, nil)
	}
	if count == 0 {
		return localize(messages, language, ddlNoDependenciesMessage, nil)
	}
	objects := ""
	if len(dependencies) > 0 {
		objects = localize(messages, language, ddlDependencyObjectsMessage, map[string]any{"Objects": strings.Join(dependencies, "; ")})
	}
	omitted := ""
	if int64(len(dependencies)) < count {
		omitted = localize(messages, language, ddlDependenciesOmittedMessage, nil)
	}
	return localize(messages, language, ddlDependenciesMessage, map[string]any{"Count": count, "Objects": objects, "Omitted": omitted})
}

func ddlCascade(enabled bool, messages *sqli18n.Catalog, language string) string {
	if !enabled {
		return ""
	}
	return localize(messages, language, ddlCascadeMessage, nil)
}

func ddlIfExists(enabled bool, messages *sqli18n.Catalog, language string) string {
	if !enabled {
		return ""
	}
	return localize(messages, language, ddlIfExistsMessage, nil)
}

func ddlRelationName(reference parser.RelationRef, relation *pgdb.DDLRelation) (table, schema string) {
	if relation != nil {
		return relation.Name, relation.Schema
	}
	return reference.Name.Value, reference.Schema.Value
}

func ddlRelationDisplay(reference parser.RelationRef, relation *pgdb.DDLRelation) string {
	table := displayIdentifier(reference.Name)
	if table == "" && relation != nil {
		table = quotePGIdentifier(relation.Name)
	}
	schema := displayIdentifier(reference.Schema)
	if schema == "" && relation != nil {
		schema = quotePGIdentifier(relation.Schema)
	}
	if schema == "" {
		return table
	}
	return schema + "." + table
}

func displayIdentifier(identifier parser.Identifier) string {
	if identifier.Original != "" {
		return identifier.Original
	}
	return identifier.Value
}

func ddlIssue(rule string, source analysis.IssueSource, clause, schema, table, column string, location parser.Location,
	messages *sqli18n.Catalog, language string, description *goi18n.Message, data map[string]any) *analysis.Issue {
	return describe(&analysis.Issue{
		Rule: rule, Source: source, Category: "SAFETY", Type: strings.TrimPrefix(rule, "PG."),
		Severity: defaultDDLSeverity(rule), Clause: clause, Schema: schema, Table: table, Column: column,
		Location: analysisLocation(location),
	}, messages, language, description, data)
}

func defaultDDLSeverity(rule string) analysis.Severity {
	switch rule {
	case "PG.RENAME_COLUMN",
		"PG.RENAME_TABLE",
		"PG.TABLE_WITHOUT_PRIMARY_KEY",
		"PG.PRIMARY_KEY_TOO_WIDE",
		"PG.INDEX_KEY_COUNT_EXCEEDS",
		"PG.REFRESH_MATVIEW_BLOCKING",
		"PG.DOMAIN_CONSTRAINT_BLOCKING",
		"PG.ADD_VOLATILE_DEFAULT_REWRITE",
		"PG.ADD_GENERATED_STORED_REWRITE",
		"PG.CONSTRAINT_MISSING_NOT_VALID",
		"PG.DETACH_PARTITION_NOT_CONCURRENTLY",
		"PG.ATTACH_PARTITION_WITHOUT_BOUND_CHECK",
		"PG.RLS_OWNER_BYPASS",
		"PG.FOREIGN_KEY_ACTION_RISK",
		"PG.FOREIGN_KEY_WITHOUT_CHILD_INDEX",
		"PG.GRANT_TO_PUBLIC",
		"PG.PUBLIC_EXECUTE_SECURITY_DEFINER",
		"PG.TIME_WITH_TIME_ZONE",
		"PG.MONEY_TYPE",
		"PG.TRANSACTION_NESTING",
		"PG.MIGRATION_TIMEOUT_MISSING",
		"PG.VALIDATE_CONSTRAINT_REQUIRED":
		return analysis.SeverityWarning
	default:
		return analysis.SeverityCritical
	}
}
