package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var (
	copyServerFileDescriptionMessage = &goi18n.Message{
		ID:    "PGCopyServerFileDescription",
		Other: "COPY reads or writes a server filesystem path instead of STDIN/STDOUT. The analyzer does not open the path or execute COPY.",
	}
	copyProgramDescriptionMessage = &goi18n.Message{
		ID:    "PGCopyProgramDescription",
		Other: "COPY PROGRAM asks PostgreSQL to run a command on the database server. The analyzer reports only this security boundary and does not echo or execute the command.",
	}
	vacuumFullLockDescriptionMessage = &goi18n.Message{
		ID:    "PGVacuumFullLockDescription",
		Other: "VACUUM FULL rewrites {{.Table}} and takes ACCESS EXCLUSIVE locks. The analyzer does not replace it with ordinary VACUUM or estimate runtime.{{.Catalog}}",
	}
	setLoggedUnloggedRewriteDescriptionMessage = &goi18n.Message{
		ID:    "PGSetLoggedUnloggedRewriteDescription",
		Other: "ALTER TABLE {{.Logged}} rewrites {{.Table}} and changes WAL/crash-recovery semantics. Replica and publication limits must be reviewed; the analyzer does not rewrite or execute the statement.{{.Catalog}}",
	}
	truncateCascadeDescriptionMessage = &goi18n.Message{
		ID:    "PGTruncateCascadeDescription",
		Other: "TRUNCATE CASCADE on {{.Table}} expands deletion to visible dependent tables. External dependencies still require review. The analyzer does not generate CASCADE.{{.Catalog}}",
	}
	dropCascadeDescriptionMessage = &goi18n.Message{
		ID:    "PGDropCascadeDescription",
		Other: "DROP CASCADE targeting {{.Table}} deletes dependent objects, not only the named object.{{.Catalog}} The analyzer does not generate CASCADE.",
	}
	partitionedIndexConcurrentlyDescriptionMessage = &goi18n.Message{
		ID:    "PGPartitionedIndexConcurrentlyDescription",
		Other: "CREATE INDEX CONCURRENTLY on partitioned parent {{.Table}} is not a supported combination on the audited PostgreSQL versions. Build indexes per partition and attach them instead; the analyzer does not execute that procedure.",
	}
	refreshMatViewConcurrentlyInvalidDescriptionMessage = &goi18n.Message{
		ID:    "PGRefreshMatViewConcurrentlyInvalidDescription",
		Other: "REFRESH MATERIALIZED VIEW CONCURRENTLY on {{.Table}} requires a qualifying unique index. {{.Catalog}} The analyzer does not add that index or run REFRESH.",
	}
	refreshMatViewUniqueUnknownMessage = &goi18n.Message{
		ID:    "PGRefreshMatViewUniqueUnknown",
		Other: "Catalog evidence is unavailable, so the required unique index must be verified before using CONCURRENTLY.",
	}
	refreshMatViewUniqueMissingMessage = &goi18n.Message{
		ID:    "PGRefreshMatViewUniqueMissing",
		Other: "The connected catalog does not show a UNIQUE or PRIMARY KEY constraint that would satisfy CONCURRENTLY.",
	}
	expressionIndexVolatilityDescriptionMessage = &goi18n.Message{
		ID:    "PGExpressionIndexVolatilityDescription",
		Other: "Index expression or predicate on {{.Table}} uses non-IMMUTABLE function {{.Functions}}. PostgreSQL rejects index definitions that are not IMMUTABLE. The analyzer does not execute CREATE INDEX.",
	}
	indexTupleTooWideDescriptionMessage = &goi18n.Message{
		ID:    "PGIndexTupleTooWideDescription",
		Other: "CREATE INDEX on {{.Table}} has key or INCLUDE columns whose catalog types can exceed the B-tree index tuple limit. INCLUDE columns count toward tuple size. The analyzer does not emit DDL.",
	}
	partitionKeyMissingFromUniqueDescriptionMessage = &goi18n.Message{
		ID:    "PGPartitionKeyMissingFromUniqueDescription",
		Other: "Unique or primary key on partitioned table {{.Table}} does not include every partition key column. PostgreSQL rejects unique constraints that omit the partition key. The analyzer does not rewrite the constraint.",
	}
	createExtensionTrustBoundaryDescriptionMessage = &goi18n.Message{
		ID:    "PGCreateExtensionTrustBoundaryDescription",
		Other: "CREATE EXTENSION {{.Extension}}{{.Schema}} crosses a trust boundary: extension scripts run with database privileges and search_path exposure must be reviewed. The analyzer does not execute extension scripts.",
	}
	extensionSchemaMessage = &goi18n.Message{
		ID:    "PGExtensionSchema",
		Other: " in schema {{.Schema}}",
	}
	securityDefinerUnsafeSearchPathDescriptionMessage = &goi18n.Message{
		ID:    "PGSecurityDefinerUnsafeSearchPathDescription",
		Other: "SECURITY DEFINER function {{.Function}} does not set search_path. A safe path must exclude untrusted writable schemas and place pg_temp last. The analyzer does not rewrite the function.",
	}
	unloggedDurabilityDescriptionMessage = &goi18n.Message{
		ID:    "PGUnloggedDurabilityDescription",
		Other: "UNLOGGED relation {{.Table}} is truncated after a crash and is not replicated to standbys. Test or cache tables may be acceptable by policy. The analyzer does not change persistence.{{.Catalog}}",
	}
	loggedLabelMessage = &goi18n.Message{
		ID: "PGLoggedLabel", Other: "SET LOGGED",
	}
	unloggedLabelMessage = &goi18n.Message{
		ID: "PGUnloggedLabel", Other: "SET UNLOGGED",
	}
	vacuumTargetUnknownMessage = &goi18n.Message{
		ID: "PGVacuumTargetUnknown", Other: "the selected relations or the entire database",
	}
)
