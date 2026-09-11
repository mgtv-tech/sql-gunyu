package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var (
	ddlOnLargeRelationDescriptionMessage = &goi18n.Message{
		ID: "PGDDLOnLargeRelationDescription", Other: "DDL on {{.Table}} targets a relation estimated at {{.Rows}} rows.",
	}
	renameColumnDescriptionMessage = &goi18n.Message{
		ID: "PGRenameColumnDescription", Other: "Renaming column {{.Column}} on {{.Table}} can break application SQL and external dependencies.",
	}
	renameTableDescriptionMessage = &goi18n.Message{
		ID: "PGRenameTableDescription", Other: "Renaming {{.Table}} can break application SQL and external dependencies.",
	}
	tableWithoutPrimaryKeyDescriptionMessage = &goi18n.Message{
		ID: "PGTableWithoutPrimaryKeyDescription", Other: "Table {{.Table}} is created without a primary key.",
	}
	primaryKeyTooWideDescriptionMessage = &goi18n.Message{
		ID: "PGPrimaryKeyTooWideDescription", Other: "Primary key on {{.Table}} has {{.Columns}} columns.",
	}
	createIndexNotConcurrentlyDescriptionMessage = &goi18n.Message{
		ID: "PGCreateIndexNotConcurrentlyDescription", Other: "CREATE INDEX on large table {{.Table}} does not use CONCURRENTLY.",
	}
	uniqueConstraintBlockingBuildDescriptionMessage = &goi18n.Message{
		ID: "PGUniqueConstraintBlockingBuildDescription", Other: "Unique index build on large table {{.Table}} is blocking.",
	}
	indexKeyCountExceedsDDLDescriptionMessage = &goi18n.Message{
		ID: "PGIndexKeyCountExceedsDDLDescription", Other: "Index on {{.Table}} has {{.Keys}} key columns and {{.Includes}} INCLUDE columns.",
	}
	dropIndexNotConcurrentlyDescriptionMessage = &goi18n.Message{
		ID: "PGDropIndexNotConcurrentlyDescription", Other: "DROP INDEX on busy table {{.Table}} does not use CONCURRENTLY.",
	}
	reindexNotConcurrentlyDescriptionMessage = &goi18n.Message{
		ID: "PGReindexNotConcurrentlyDescription", Other: "REINDEX on {{.Table}} does not use CONCURRENTLY.",
	}
	refreshMatviewBlockingDescriptionMessage = &goi18n.Message{
		ID: "PGRefreshMatviewBlockingDescription", Other: "REFRESH MATERIALIZED VIEW {{.Table}} is not CONCURRENTLY.",
	}
	clusterBlockingDescriptionMessage = &goi18n.Message{
		ID: "PGClusterBlockingDescription", Other: "CLUSTER on {{.Table}} rewrites the table and takes a strong lock.",
	}
	domainConstraintBlockingDescriptionMessage = &goi18n.Message{
		ID: "PGDomainConstraintBlockingDescription", Other: "Adding a domain constraint may validate every column that uses the domain.",
	}
	addVolatileDefaultRewriteDescriptionMessage = &goi18n.Message{
		ID: "PGAddVolatileDefaultRewriteDescription", Other: "Adding column {{.Column}} to {{.Table}} with a VOLATILE default rewrites existing rows.",
	}
	addGeneratedStoredRewriteDescriptionMessage = &goi18n.Message{
		ID: "PGAddGeneratedStoredRewriteDescription", Other: "Adding stored generated column {{.Column}} to {{.Table}} may rewrite the table.",
	}
	setNotNullBlockingDescriptionMessage = &goi18n.Message{
		ID: "PGSetNotNullBlockingDescription", Other: "SET NOT NULL on {{.Table}}.{{.Column}} scans a large table.",
	}
	constraintMissingNotValidDescriptionMessage = &goi18n.Message{
		ID: "PGConstraintMissingNotValidDescription", Other: "Adding a CHECK or FOREIGN KEY on large table {{.Table}} does not use NOT VALID.",
	}
	detachPartitionNotConcurrentlyDescriptionMessage = &goi18n.Message{
		ID: "PGDetachPartitionNotConcurrentlyDescription", Other: "DETACH PARTITION on {{.Table}} does not use CONCURRENTLY.",
	}
	attachPartitionWithoutBoundCheckDescriptionMessage = &goi18n.Message{
		ID: "PGAttachPartitionWithoutBoundCheckDescription", Other: "ATTACH PARTITION on {{.Table}} should be preceded by a proven boundary CHECK.",
	}
	setTablespaceRewriteDescriptionMessage = &goi18n.Message{
		ID: "PGSetTablespaceRewriteDescription", Other: "SET TABLESPACE on {{.Table}} rewrites files and can lock the object.",
	}
	rlsOwnerBypassDescriptionMessage = &goi18n.Message{
		ID: "PGRLSOwnerBypassDescription", Other: "Row security on {{.Table}} is enabled without FORCE, so the owner can bypass RLS.",
	}
	foreignKeyActionRiskDescriptionMessage = &goi18n.Message{
		ID: "PGForeignKeyActionRiskDescription", Other: "Foreign key on {{.Table}} uses {{.Action}}, which can propagate writes and locks.",
	}
	foreignKeyWithoutChildIndexDescriptionMessage = &goi18n.Message{
		ID: "PGForeignKeyWithoutChildIndexDescription", Other: "Foreign key on {{.Table}} does not prove a matching index on the referencing columns.",
	}
	grantToPublicDescriptionMessage = &goi18n.Message{
		ID: "PGGrantToPublicDescription", Other: "GRANT {{.Privilege}} TO PUBLIC.",
	}
	publicExecuteSecurityDefinerDescriptionMessage = &goi18n.Message{
		ID: "PGPublicExecuteSecurityDefinerDescription", Other: "SECURITY DEFINER function {{.Function}} is created with default PUBLIC EXECUTE.",
	}
	timeWithTimeZoneDDLDescriptionMessage = &goi18n.Message{
		ID: "PGTimeWithTimeZoneDDLDescription", Other: "This DDL uses time with time zone (timetz).",
	}
	moneyTypeDDLDescriptionMessage = &goi18n.Message{
		ID: "PGMoneyTypeDDLDescription", Other: "This DDL uses the locale-sensitive money type.",
	}
	transactionNestingDescriptionMessage = &goi18n.Message{
		ID: "PGTransactionNestingDescription", Other: "The migration script starts another transaction while one is already open.",
	}
	migrationTimeoutMissingDescriptionMessage = &goi18n.Message{
		ID: "PGMigrationTimeoutMissingDescription", Other: "The migration batch does not set lock_timeout or statement_timeout.",
	}
	validateConstraintRequiredDescriptionMessage = &goi18n.Message{
		ID: "PGValidateConstraintRequiredDescription", Other: "Constraint {{.Constraint}} was added NOT VALID without a later VALIDATE CONSTRAINT.",
	}
)
