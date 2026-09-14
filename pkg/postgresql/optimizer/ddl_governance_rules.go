package optimizer

import (
	"fmt"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
)

func analyzeGovernanceDDL(statement *parser.DDLStatement, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	switch statement.Kind {
	case parser.DDLCopy:
		return analyzeCopyDDL(statement, language, messages)
	case parser.DDLVacuum:
		return analyzeVacuumFullDDL(statement, catalog, language, messages)
	case parser.DDLCreateIndex:
		return analyzeCreateIndexDDL(statement, catalog, language, messages)
	case parser.DDLRefreshMatView:
		return analyzeRefreshMatViewDDL(statement, catalog, language, messages)
	case parser.DDLCreateTable:
		return analyzeUnloggedTableDDL(statement, catalog, language, messages)
	case parser.DDLCreateFunction:
		return analyzeSecurityDefinerDDL(statement, language, messages)
	case parser.DDLCreateExtension:
		return analyzeCreateExtensionDDL(statement, language, messages)
	case parser.DDLDrop:
		return analyzeDropCascadeDDL(statement, catalog, language, messages)
	default:
		return nil
	}
}

func analyzeCopyDDL(statement *parser.DDLStatement, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	if statement.CopyStdIO {
		return nil
	}
	schema, table := ddlFirstRelationNames(statement, nil)
	if statement.CopyProgram {
		return []*analysis.Issue{ddlIssue("PG.COPY_PROGRAM", analysis.IssueSourceAST, "COPY", schema, table, "", statement.Location,
			localize(messages, language, copyProgramDescriptionMessage, nil))}
	}
	return []*analysis.Issue{ddlIssue("PG.COPY_SERVER_FILE", analysis.IssueSourceAST, "COPY", schema, table, "", statement.Location,
		localize(messages, language, copyServerFileDescriptionMessage, nil))}
}

func analyzeVacuumFullDDL(statement *parser.DDLStatement, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	if !statement.VacuumFull {
		return nil
	}
	if len(statement.Relations) == 0 {
		return []*analysis.Issue{ddlIssue("PG.VACUUM_FULL_LOCK", analysis.IssueSourceAST, "VACUUM", "", "", "", statement.Location,
			localize(messages, language, vacuumFullLockDescriptionMessage, map[string]any{
				"Table": localize(messages, language, vacuumTargetUnknownMessage, nil), "Catalog": "",
			}))}
	}
	issues := make([]*analysis.Issue, 0, len(statement.Relations))
	for ordinal, reference := range statement.Relations {
		relation := catalog.Relation(ordinal)
		table, schema := ddlRelationName(reference, relation)
		source := analysis.IssueSourceAST
		catalogDetail := ""
		if relation != nil {
			source = analysis.IssueSourceCombined
			catalogDetail = localize(messages, language, ddlTruncateCatalogMessage, map[string]any{"Rows": formatRows(relation.Tuples)})
		}
		issues = append(issues, ddlIssue("PG.VACUUM_FULL_LOCK", source, "VACUUM", schema, table, "", reference.Location,
			localize(messages, language, vacuumFullLockDescriptionMessage, map[string]any{
				"Table": ddlRelationDisplay(reference, relation), "Catalog": catalogDetail,
			})))
	}
	return issues
}

func analyzeCreateIndexDDL(statement *parser.DDLStatement, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	var issues []*analysis.Issue
	relation := catalog.Relation(0)
	reference := parser.RelationRef{}
	if len(statement.Relations) > 0 {
		reference = statement.Relations[0]
	}
	table, schema := ddlRelationName(reference, relation)
	if len(statement.VolatileFunctionNames) > 0 {
		issues = append(issues, ddlIssue("PG.EXPRESSION_INDEX_VOLATILITY", analysis.IssueSourceAST, "CREATE INDEX", schema, table, "", statement.Location,
			localize(messages, language, expressionIndexVolatilityDescriptionMessage, map[string]any{
				"Table": ddlRelationDisplay(reference, relation), "Functions": strings.Join(statement.VolatileFunctionNames, ", "),
			})))
	}
	if relation != nil && relation.Kind == "p" && statement.Concurrent {
		issues = append(issues, ddlIssue("PG.PARTITIONED_INDEX_CONCURRENTLY", analysis.IssueSourceCombined, "CREATE INDEX", schema, table, "", statement.Location,
			localize(messages, language, partitionedIndexConcurrentlyDescriptionMessage, map[string]any{
				"Table": ddlRelationDisplay(reference, relation),
			})))
	}
	if indexTupleTooWide(statement, relation) {
		issues = append(issues, ddlIssue("PG.INDEX_TUPLE_TOO_WIDE", analysis.IssueSourceCombined, "CREATE INDEX", schema, table, "", statement.Location,
			localize(messages, language, indexTupleTooWideDescriptionMessage, map[string]any{
				"Table": ddlRelationDisplay(reference, relation),
			})))
	}
	if uniqueMissingPartitionKey(statement, relation) {
		issues = append(issues, ddlIssue("PG.PARTITION_KEY_MISSING_FROM_UNIQUE", analysis.IssueSourceCombined, "CREATE INDEX", schema, table, "", statement.Location,
			localize(messages, language, partitionKeyMissingFromUniqueDescriptionMessage, map[string]any{
				"Table": ddlRelationDisplay(reference, relation),
			})))
	}
	return issues
}

func analyzeRefreshMatViewDDL(statement *parser.DDLStatement, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	if !statement.Concurrent {
		return nil
	}
	relation := catalog.Relation(0)
	reference := parser.RelationRef{}
	if len(statement.Relations) > 0 {
		reference = statement.Relations[0]
	}
	table, schema := ddlRelationName(reference, relation)
	source := analysis.IssueSourceAST
	detail := localize(messages, language, refreshMatViewUniqueUnknownMessage, nil)
	if relation != nil {
		if matviewHasQualifyingUnique(relation) {
			return nil
		}
		source = analysis.IssueSourceCombined
		detail = localize(messages, language, refreshMatViewUniqueMissingMessage, nil)
	}
	return []*analysis.Issue{ddlIssue("PG.REFRESH_MATVIEW_CONCURRENTLY_INVALID", source, "REFRESH MATERIALIZED VIEW", schema, table, "", statement.Location,
		localize(messages, language, refreshMatViewConcurrentlyInvalidDescriptionMessage, map[string]any{
			"Table": ddlRelationDisplay(reference, relation), "Catalog": detail,
		}))}
}

func analyzeUnloggedTableDDL(statement *parser.DDLStatement, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	if !statement.Unlogged {
		return nil
	}
	issues := make([]*analysis.Issue, 0, len(statement.Relations))
	for ordinal, reference := range statement.Relations {
		relation := catalog.Relation(ordinal)
		table, schema := ddlRelationName(reference, relation)
		source := analysis.IssueSourceAST
		catalogDetail := ""
		if relation != nil {
			source = analysis.IssueSourceCombined
		}
		issues = append(issues, ddlIssue("PG.UNLOGGED_DURABILITY", source, "CREATE TABLE", schema, table, "", reference.Location,
			localize(messages, language, unloggedDurabilityDescriptionMessage, map[string]any{
				"Table": ddlRelationDisplay(reference, relation), "Catalog": catalogDetail,
			})))
	}
	return issues
}

func analyzeSecurityDefinerDDL(statement *parser.DDLStatement, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	if !statement.SecurityDefiner || statement.SearchPathSet {
		return nil
	}
	return []*analysis.Issue{ddlIssue("PG.SECURITY_DEFINER_UNSAFE_SEARCH_PATH", analysis.IssueSourceAST, "CREATE FUNCTION", "", "", statement.FunctionName.Value, statement.Location,
		localize(messages, language, securityDefinerUnsafeSearchPathDescriptionMessage, map[string]any{
			"Function": displayIdentifier(statement.FunctionName),
		}))}
}

func analyzeCreateExtensionDDL(statement *parser.DDLStatement, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	extension := ""
	if len(statement.Objects) > 0 {
		extension = displayIdentifier(statement.Objects[0])
	}
	schema := ""
	if statement.ExtensionSchema.Value != "" {
		schema = localize(messages, language, extensionSchemaMessage, map[string]any{"Schema": displayIdentifier(statement.ExtensionSchema)})
	}
	return []*analysis.Issue{ddlIssue("PG.CREATE_EXTENSION_TRUST_BOUNDARY", analysis.IssueSourceAST, "CREATE EXTENSION", statement.ExtensionSchema.Value, "", extension, statement.Location,
		localize(messages, language, createExtensionTrustBoundaryDescriptionMessage, map[string]any{
			"Extension": extension, "Schema": schema,
		}))}
}

func analyzeDropCascadeDDL(statement *parser.DDLStatement, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	if !statement.Cascade {
		return nil
	}
	if len(statement.Relations) == 0 {
		return []*analysis.Issue{ddlIssue("PG.DROP_CASCADE", analysis.IssueSourceAST, "DROP", "", "", "", statement.Location,
			localize(messages, language, dropCascadeDescriptionMessage, map[string]any{
				"Table":   displayIdentifier(parser.Identifier{Value: "object", Original: "object"}),
				"Catalog": localize(messages, language, ddlCatalogUnavailableMessage, nil),
			}))}
	}
	issues := make([]*analysis.Issue, 0, len(statement.Relations))
	for ordinal, reference := range statement.Relations {
		relation := catalog.Relation(ordinal)
		table, schema := ddlRelationName(reference, relation)
		source := analysis.IssueSourceAST
		detail := dependencyDetail(messages, language, nil, -1)
		if relation != nil {
			source = analysis.IssueSourceCombined
			detail = dependencyDetail(messages, language, relation.Dependencies, relation.DependentObjects)
		}
		issues = append(issues, ddlIssue("PG.DROP_CASCADE", source, "DROP", schema, table, "", reference.Location,
			localize(messages, language, dropCascadeDescriptionMessage, map[string]any{
				"Table": ddlRelationDisplay(reference, relation), "Catalog": detail,
			})))
	}
	return issues
}

func analyzeLoggedUnloggedCommands(statement *parser.DDLStatement, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	if len(statement.Relations) != 1 {
		return nil
	}
	reference := statement.Relations[0]
	relation := catalog.Relation(0)
	table, schema := ddlRelationName(reference, relation)
	var issues []*analysis.Issue
	for _, command := range statement.Commands {
		switch command.Kind {
		case parser.DDLSetLogged, parser.DDLSetUnlogged:
			source := analysis.IssueSourceAST
			catalogDetail := ""
			if relation != nil {
				source = analysis.IssueSourceCombined
			}
			label := localize(messages, language, loggedLabelMessage, nil)
			if command.Kind == parser.DDLSetUnlogged {
				label = localize(messages, language, unloggedLabelMessage, nil)
			}
			issues = append(issues, ddlIssue("PG.SET_LOGGED_UNLOGGED_REWRITE", source, "ALTER TABLE", schema, table, "", command.Location,
				localize(messages, language, setLoggedUnloggedRewriteDescriptionMessage, map[string]any{
					"Logged": label, "Table": ddlRelationDisplay(reference, relation), "Catalog": catalogDetail,
				})))
			if command.Kind == parser.DDLSetUnlogged {
				issues = append(issues, ddlIssue("PG.UNLOGGED_DURABILITY", source, "ALTER TABLE", schema, table, "", command.Location,
					localize(messages, language, unloggedDurabilityDescriptionMessage, map[string]any{
						"Table": ddlRelationDisplay(reference, relation), "Catalog": catalogDetail,
					})))
			}
		case parser.DDLAddUniqueConstraint:
			if uniqueMissingPartitionKey(statement, relation) {
				issues = append(issues, ddlIssue("PG.PARTITION_KEY_MISSING_FROM_UNIQUE", analysis.IssueSourceCombined, "ALTER TABLE", schema, table, "", command.Location,
					localize(messages, language, partitionKeyMissingFromUniqueDescriptionMessage, map[string]any{
						"Table": ddlRelationDisplay(reference, relation),
					})))
			}
		}
	}
	return issues
}

func analyzeTruncateCascade(statement *parser.DDLStatement, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	if !statement.Cascade {
		return nil
	}
	issues := make([]*analysis.Issue, 0, len(statement.Relations))
	for ordinal, reference := range statement.Relations {
		relation := catalog.Relation(ordinal)
		table, schema := ddlRelationName(reference, relation)
		source := analysis.IssueSourceAST
		detail := dependencyDetail(messages, language, nil, -1)
		if relation != nil {
			source = analysis.IssueSourceCombined
			detail = dependencyDetail(messages, language, relation.Dependencies, relation.DependentObjects)
		}
		issues = append(issues, ddlIssue("PG.TRUNCATE_CASCADE", source, "TRUNCATE", schema, table, "", reference.Location,
			localize(messages, language, truncateCascadeDescriptionMessage, map[string]any{
				"Table": ddlRelationDisplay(reference, relation), "Catalog": detail,
			})))
	}
	return issues
}

func ddlFirstRelationNames(statement *parser.DDLStatement, relation *pgdb.DDLRelation) (schema, table string) {
	if len(statement.Relations) == 0 {
		return "", ""
	}
	table, schema = ddlRelationName(statement.Relations[0], relation)
	return schema, table
}

func formatRows(value float64) string {
	return fmt.Sprintf("%.0f", value)
}

func matviewHasQualifyingUnique(relation *pgdb.DDLRelation) bool {
	if relation == nil {
		return false
	}
	for _, constraint := range relation.Constraints {
		if (constraint.Kind == "p" || constraint.Kind == "u") && len(constraint.Columns) > 0 {
			return true
		}
	}
	return false
}

func uniqueMissingPartitionKey(statement *parser.DDLStatement, relation *pgdb.DDLRelation) bool {
	if statement == nil || !statement.Unique && !statement.Primary {
		return false
	}
	keys, ok := partitionKeyColumns(relation)
	if !ok {
		return false
	}
	present := make(map[string]bool, len(statement.IndexColumns))
	for _, column := range statement.IndexColumns {
		present[column.Value] = true
	}
	for _, key := range keys {
		if !present[key] {
			return true
		}
	}
	return false
}

func partitionKeyColumns(relation *pgdb.DDLRelation) ([]string, bool) {
	if relation == nil || relation.Kind != "p" || relation.PartitionKeyHasExpression {
		return nil, false
	}
	if len(relation.PartitionKeyColumns) > 0 {
		return relation.PartitionKeyColumns, true
	}
	for _, part := range relation.Partitions {
		keys, ok := parsePartitionKeyDefinition(part.KeyDefinition)
		if !ok {
			return nil, false
		}
		return keys, true
	}
	return nil, false
}

func parsePartitionKeyDefinition(definition string) ([]string, bool) {
	start := strings.Index(definition, "(")
	end := strings.LastIndex(definition, ")")
	if start < 0 || end <= start {
		return nil, false
	}
	inner := strings.TrimSpace(definition[start+1 : end])
	if inner == "" || strings.Contains(inner, "(") {
		return nil, false
	}
	parts := strings.Split(inner, ",")
	keys := make([]string, 0, len(parts))
	for _, part := range parts {
		name := strings.Trim(strings.TrimSpace(part), `"`)
		if name == "" || strings.ContainsAny(name, "()+*/") {
			return nil, false
		}
		keys = append(keys, name)
	}
	return keys, len(keys) > 0
}

func indexTupleTooWide(statement *parser.DDLStatement, relation *pgdb.DDLRelation) bool {
	if statement == nil || relation == nil {
		return false
	}
	method := statement.IndexAccessMethod
	if method != "" && method != "btree" {
		return false
	}
	columns := append([]parser.Identifier(nil), statement.IndexColumns...)
	columns = append(columns, statement.IndexIncludeColumns...)
	if len(columns) == 0 {
		return false
	}
	byName := make(map[string]pgdb.DDLColumn, len(relation.Columns))
	for _, column := range relation.Columns {
		byName[column.Name] = column
	}
	const limit = 2704
	sum := 0
	known := false
	for _, identifier := range columns {
		column, ok := byName[identifier.Value]
		if !ok {
			continue
		}
		width, unbounded := catalogTypeMaxWidth(column)
		if unbounded {
			return true
		}
		if width > 0 {
			known = true
			sum += width
			if width > limit || sum > limit {
				return true
			}
		}
	}
	return known && sum > limit
}

func catalogTypeMaxWidth(column pgdb.DDLColumn) (int, bool) {
	name := strings.ToLower(column.TypeName)
	name = strings.TrimPrefix(name, "pg_catalog.")
	switch column.TypeOID {
	case 25, 17, 114, 3802, 142:
		return 0, true
	case 1043, 1042:
		if column.TypeModifier > 4 && column.TypeModifier-4 > 2704 {
			return int(column.TypeModifier - 4), false
		}
		if column.TypeModifier > 4 {
			return int(column.TypeModifier - 4), false
		}
		return 0, true
	}
	switch {
	case name == "text" || name == "bytea" || name == "json" || name == "jsonb" || name == "xml":
		return 0, true
	case strings.HasPrefix(name, "character varying") || name == "varchar" || strings.HasPrefix(name, "character") || name == "bpchar" || name == "char":
		if column.TypeModifier > 4 {
			width := int(column.TypeModifier - 4)
			return width, width > 2704
		}
		return 0, true
	case name == "int4" || name == "integer" || name == "int":
		return 4, false
	case name == "int8" || name == "bigint":
		return 8, false
	case name == "int2" || name == "smallint":
		return 2, false
	case name == "uuid":
		return 16, false
	}
	return 0, false
}
