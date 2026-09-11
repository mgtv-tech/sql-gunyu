package optimizer

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
)

const (
	defaultDDLLargeRelationRows  = 100000
	defaultPrimaryKeyWideColumns = 5
	defaultCreateIndexLargeRows  = 10000
)

func analyzeWarningDDL(statement *parser.DDLStatement, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	if statement == nil {
		return nil
	}
	var issues []*analysis.Issue
	issues = append(issues, analyzeDDLOnLargeRelation(statement, catalog, language, messages)...)
	issues = append(issues, analyzeRenameWarnings(statement, catalog, language, messages)...)
	issues = append(issues, analyzeCreateTableWarnings(statement, catalog, language, messages)...)
	issues = append(issues, analyzeMigrationWarnings(statement, catalog, language, messages)...)
	issues = append(issues, analyzeGrantAndSecurityWarnings(statement, language, messages)...)
	issues = append(issues, analyzeTypeWarningsDDL(statement, language, messages)...)
	return issues
}

func analyzeDDLOnLargeRelation(statement *parser.DDLStatement, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	if statement.Kind != parser.DDLAlterTable && statement.Kind != parser.DDLCreateIndex && statement.Kind != parser.DDLCluster {
		return nil
	}
	var issues []*analysis.Issue
	for ordinal, reference := range statement.Relations {
		relation := catalog.Relation(ordinal)
		if relation == nil || relation.Tuples < defaultDDLLargeRelationRows {
			continue
		}
		issues = append(issues, ddlIssue("PG.DDL_ON_LARGE_RELATION", analysis.IssueSourceCombined, string(statement.Kind), relation.Schema, relation.Name, "", reference.Location,
			localize(messages, language, ddlOnLargeRelationDescriptionMessage, map[string]any{"Table": ddlRelationDisplay(reference, relation), "Rows": relation.Tuples})))
	}
	return issues
}

func analyzeRenameWarnings(statement *parser.DDLStatement, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	if statement.Kind != parser.DDLRename {
		return nil
	}
	schema, table := "", firstRelationTable(statement)
	if len(statement.Relations) > 0 {
		schema = statement.Relations[0].Schema.Value
	}
	source := analysis.IssueSourceAST
	if catalog.Relation(0) != nil {
		source = analysis.IssueSourceCombined
	}
	if len(statement.Commands) > 0 && statement.Commands[0].ConstraintKind == "RENAME COLUMN" {
		return []*analysis.Issue{ddlIssue("PG.RENAME_COLUMN", source, "RENAME", schema, table, statement.Commands[0].Column.Value, statement.Location,
			localize(messages, language, renameColumnDescriptionMessage, map[string]any{"Table": table, "Column": statement.Commands[0].Column.Value}))}
	}
	return []*analysis.Issue{ddlIssue("PG.RENAME_TABLE", source, "RENAME", schema, table, "", statement.Location,
		localize(messages, language, renameTableDescriptionMessage, map[string]any{"Table": table}))}
}

func analyzeCreateTableWarnings(statement *parser.DDLStatement, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	if statement.Kind != parser.DDLCreateTable && statement.Kind != parser.DDLAlterTable {
		return nil
	}
	schema, table := "", firstRelationTable(statement)
	if len(statement.Relations) > 0 {
		schema = statement.Relations[0].Schema.Value
	}
	var issues []*analysis.Issue
	if statement.Kind == parser.DDLCreateTable && !statement.HasPrimaryKey && !statement.Primary {
		issues = append(issues, ddlIssue("PG.TABLE_WITHOUT_PRIMARY_KEY", analysis.IssueSourceAST, "CREATE TABLE", schema, table, "", statement.Location,
			localize(messages, language, tableWithoutPrimaryKeyDescriptionMessage, map[string]any{"Table": table})))
	}
	keyCount := statement.PrimaryKeyColumns
	if keyCount == 0 && statement.Primary {
		keyCount = len(statement.IndexColumns)
	}
	if statement.Primary && keyCount >= defaultPrimaryKeyWideColumns {
		issues = append(issues, ddlIssue("PG.PRIMARY_KEY_TOO_WIDE", analysis.IssueSourceAST, "PRIMARY KEY", schema, table, "", statement.Location,
			localize(messages, language, primaryKeyTooWideDescriptionMessage, map[string]any{"Table": table, "Columns": keyCount})))
	}
	return issues
}

func analyzeMigrationWarnings(statement *parser.DDLStatement, catalog *pgdb.DDLCatalog, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	schema, table := "", firstRelationTable(statement)
	if len(statement.Relations) > 0 {
		schema = statement.Relations[0].Schema.Value
	}
	large := false
	if relation := catalog.Relation(0); relation != nil && relation.Tuples >= defaultCreateIndexLargeRows {
		large = true
	}
	var issues []*analysis.Issue
	switch statement.Kind {
	case parser.DDLCreateIndex:
		if large && !statement.Concurrent {
			issues = append(issues, ddlIssue("PG.CREATE_INDEX_NOT_CONCURRENTLY", analysis.IssueSourceCombined, "CREATE INDEX", schema, table, "", statement.Location,
				localize(messages, language, createIndexNotConcurrentlyDescriptionMessage, map[string]any{"Table": table})))
		}
		if statement.Unique && large && !statement.Concurrent {
			issues = append(issues, ddlIssue("PG.UNIQUE_CONSTRAINT_BLOCKING_BUILD", analysis.IssueSourceCombined, "CREATE INDEX", schema, table, "", statement.Location,
				localize(messages, language, uniqueConstraintBlockingBuildDescriptionMessage, map[string]any{"Table": table})))
		}
		if len(statement.IndexColumns)+len(statement.IndexIncludeColumns) > defaultIndexKeyMaximum {
			issues = append(issues, ddlIssue("PG.INDEX_KEY_COUNT_EXCEEDS", analysis.IssueSourceAST, "CREATE INDEX", schema, table, "", statement.Location,
				localize(messages, language, indexKeyCountExceedsDDLDescriptionMessage, map[string]any{"Table": table, "Keys": len(statement.IndexColumns), "Includes": len(statement.IndexIncludeColumns)})))
		}
	case parser.DDLDropIndex:
		if large && !statement.Concurrent {
			issues = append(issues, ddlIssue("PG.DROP_INDEX_NOT_CONCURRENTLY", analysis.IssueSourceCombined, "DROP INDEX", schema, table, "", statement.Location,
				localize(messages, language, dropIndexNotConcurrentlyDescriptionMessage, map[string]any{"Table": table})))
		}
	case parser.DDLReindex:
		if large && !statement.Concurrent {
			issues = append(issues, ddlIssue("PG.REINDEX_NOT_CONCURRENTLY", analysis.IssueSourceCombined, "REINDEX", schema, table, "", statement.Location,
				localize(messages, language, reindexNotConcurrentlyDescriptionMessage, map[string]any{"Table": table})))
		}
	case parser.DDLRefreshMatView:
		if !statement.Concurrent {
			issues = append(issues, ddlIssue("PG.REFRESH_MATVIEW_BLOCKING", analysis.IssueSourceAST, "REFRESH MATERIALIZED VIEW", schema, table, "", statement.Location,
				localize(messages, language, refreshMatviewBlockingDescriptionMessage, map[string]any{"Table": table})))
		}
	case parser.DDLCluster:
		issues = append(issues, ddlIssue("PG.CLUSTER_BLOCKING", analysis.IssueSourceAST, "CLUSTER", schema, table, "", statement.Location,
			localize(messages, language, clusterBlockingDescriptionMessage, map[string]any{"Table": table})))
	case parser.DDLCreateDomain, parser.DDLAlterDomain:
		if statement.DomainConstraint {
			issues = append(issues, ddlIssue("PG.DOMAIN_CONSTRAINT_BLOCKING", analysis.IssueSourceAST, "DOMAIN", schema, table, "", statement.Location,
				localize(messages, language, domainConstraintBlockingDescriptionMessage, nil)))
		}
	}
	for _, command := range statement.Commands {
		switch command.Kind {
		case parser.DDLAddColumn:
			if command.VolatileDefault {
				issues = append(issues, ddlIssue("PG.ADD_VOLATILE_DEFAULT_REWRITE", analysis.IssueSourceAST, "ALTER TABLE", schema, table, command.Column.Value, command.Location,
					localize(messages, language, addVolatileDefaultRewriteDescriptionMessage, map[string]any{"Table": table, "Column": command.Column.Value})))
			}
			if command.GeneratedStored {
				issues = append(issues, ddlIssue("PG.ADD_GENERATED_STORED_REWRITE", analysis.IssueSourceAST, "ALTER TABLE", schema, table, command.Column.Value, command.Location,
					localize(messages, language, addGeneratedStoredRewriteDescriptionMessage, map[string]any{"Table": table, "Column": command.Column.Value})))
			}
		case parser.DDLSetNotNull:
			if large {
				issues = append(issues, ddlIssue("PG.SET_NOT_NULL_BLOCKING", analysis.IssueSourceCombined, "ALTER TABLE", schema, table, command.Column.Value, command.Location,
					localize(messages, language, setNotNullBlockingDescriptionMessage, map[string]any{"Table": table, "Column": command.Column.Value})))
			}
		case parser.DDLAddCheck, parser.DDLAddForeignKey:
			if !command.SkipValidation && large {
				issues = append(issues, ddlIssue("PG.CONSTRAINT_MISSING_NOT_VALID", analysis.IssueSourceCombined, "ALTER TABLE", schema, table, command.Constraint.Value, command.Location,
					localize(messages, language, constraintMissingNotValidDescriptionMessage, map[string]any{"Table": table})))
			}
			if command.Kind == parser.DDLAddForeignKey {
				issues = append(issues, analyzeForeignKeyWarnings(statement, command, language, messages)...)
			}
		case parser.DDLDetachPartition:
			if !command.Concurrent {
				issues = append(issues, ddlIssue("PG.DETACH_PARTITION_NOT_CONCURRENTLY", analysis.IssueSourceAST, "ALTER TABLE", schema, table, "", command.Location,
					localize(messages, language, detachPartitionNotConcurrentlyDescriptionMessage, map[string]any{"Table": table})))
			}
		case parser.DDLAttachPartition:
			issues = append(issues, ddlIssue("PG.ATTACH_PARTITION_WITHOUT_BOUND_CHECK", analysis.IssueSourceAST, "ALTER TABLE", schema, table, "", command.Location,
				localize(messages, language, attachPartitionWithoutBoundCheckDescriptionMessage, map[string]any{"Table": table})))
		case parser.DDLSetTableSpace:
			issues = append(issues, ddlIssue("PG.SET_TABLESPACE_REWRITE", analysis.IssueSourceAST, "ALTER TABLE", schema, table, "", command.Location,
				localize(messages, language, setTablespaceRewriteDescriptionMessage, map[string]any{"Table": table})))
		case parser.DDLEnableRowSecurity:
			if !hasForceRowSecurity(statement) {
				issues = append(issues, ddlIssue("PG.RLS_OWNER_BYPASS", analysis.IssueSourceAST, "ALTER TABLE", schema, table, "", command.Location,
					localize(messages, language, rlsOwnerBypassDescriptionMessage, map[string]any{"Table": table})))
			}
		}
	}
	return issues
}

func analyzeForeignKeyWarnings(statement *parser.DDLStatement, command parser.DDLCommand, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	schema, table := "", firstRelationTable(statement)
	if len(statement.Relations) > 0 {
		schema = statement.Relations[0].Schema.Value
	}
	var issues []*analysis.Issue
	if command.FKDeleteAction == "CASCADE" || command.FKDeleteAction == "SET NULL" || command.FKDeleteAction == "SET DEFAULT" ||
		command.FKUpdateAction == "CASCADE" || command.FKUpdateAction == "SET NULL" || command.FKUpdateAction == "SET DEFAULT" {
		issues = append(issues, ddlIssue("PG.FOREIGN_KEY_ACTION_RISK", analysis.IssueSourceAST, "FOREIGN KEY", schema, table, "", command.Location,
			localize(messages, language, foreignKeyActionRiskDescriptionMessage, map[string]any{"Table": table, "Action": command.FKDeleteAction})))
	}
	issues = append(issues, ddlIssue("PG.FOREIGN_KEY_WITHOUT_CHILD_INDEX", analysis.IssueSourceAST, "FOREIGN KEY", schema, table, "", command.Location,
		localize(messages, language, foreignKeyWithoutChildIndexDescriptionMessage, map[string]any{"Table": table})))
	return issues
}

func analyzeGrantAndSecurityWarnings(statement *parser.DDLStatement, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	var issues []*analysis.Issue
	if statement.Kind == parser.DDLGrant && statement.GrantPublic {
		issues = append(issues, ddlIssue("PG.GRANT_TO_PUBLIC", analysis.IssueSourceAST, "GRANT", "", "", "", statement.Location,
			localize(messages, language, grantToPublicDescriptionMessage, map[string]any{"Privilege": statement.GrantPrivilege})))
	}
	if statement.Kind == parser.DDLCreateFunction && statement.SecurityDefiner {
		issues = append(issues, ddlIssue("PG.PUBLIC_EXECUTE_SECURITY_DEFINER", analysis.IssueSourceAST, "CREATE FUNCTION", "", "", statement.FunctionName.Value, statement.Location,
			localize(messages, language, publicExecuteSecurityDefinerDescriptionMessage, map[string]any{"Function": displayIdentifier(statement.FunctionName)})))
	}
	return issues
}

func analyzeTypeWarningsDDL(statement *parser.DDLStatement, language string, messages *sqli18n.Catalog) []*analysis.Issue {
	var issues []*analysis.Issue
	for _, literal := range statement.StringLiterals {
		switch literal {
		case "timetz":
			issues = append(issues, ddlIssue("PG.TIME_WITH_TIME_ZONE", analysis.IssueSourceAST, string(statement.Kind), "", firstRelationTable(statement), "", statement.Location,
				localize(messages, language, timeWithTimeZoneDDLDescriptionMessage, nil)))
		case "money":
			issues = append(issues, ddlIssue("PG.MONEY_TYPE", analysis.IssueSourceAST, string(statement.Kind), "", firstRelationTable(statement), "", statement.Location,
				localize(messages, language, moneyTypeDDLDescriptionMessage, nil)))
		}
	}
	return issues
}

func hasForceRowSecurity(statement *parser.DDLStatement) bool {
	for _, command := range statement.Commands {
		if command.Kind == parser.DDLForceRowSecurity {
			return true
		}
	}
	return false
}
