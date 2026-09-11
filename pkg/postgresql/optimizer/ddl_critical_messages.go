package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var (
	truncateStatementDescriptionMessage = &goi18n.Message{
		ID:    "PGTruncateStatementDescription",
		Other: "TRUNCATE of {{.Table}} removes rows as one operation and acquires ACCESS EXCLUSIVE locks. PostgreSQL can roll it back inside a transaction, but it cannot narrow deletion to selected rows. Partition and inheritance scope follows explicit ONLY and PostgreSQL semantics and must be reviewed.{{.Cascade}}{{.Catalog}}",
	}
	dropColumnDescriptionMessage = &goi18n.Message{
		ID:    "PGDropColumnDescription",
		Other: "DROP COLUMN removes {{.Column}} from {{.Table}} and can break stored or external dependencies.{{.Cascade}}{{.Catalog}} The analyzer does not execute the DDL or add CASCADE.",
	}
	dropTableDescriptionMessage = &goi18n.Message{
		ID:    "PGDropTableDescription",
		Other: "DROP TABLE targets {{.Table}} for destructive removal{{.IfExists}}.{{.Cascade}}{{.Catalog}} IF EXISTS does not make the intent non-destructive, and the analyzer does not execute the DDL or add CASCADE.",
	}
	dropDatabaseDescriptionMessage = &goi18n.Message{
		ID:    "PGDropDatabaseDescription",
		Other: "DROP DATABASE targets {{.Database}} for destructive removal{{.IfExists}}. This AST-only rule does not connect to enumerate the database or execute the statement.",
	}
	alterColumnTypeDescriptionMessage = &goi18n.Message{
		ID:    "PGAlterColumnTypeDescription",
		Other: "ALTER COLUMN TYPE changes {{.Table}}.{{.Column}} from {{.OldType}} to {{.NewType}}{{.Typmod}}{{.Using}}. {{.Coercion}} Precision, ordering, constraints, indexes, and stored values must be reviewed; no rewrite or safe action is inferred.",
	}
	dropConstraintDescriptionMessage = &goi18n.Message{
		ID:    "PGDropConstraintDescription",
		Other: "DROP {{.ConstraintKind}} on {{.Table}} requests removal of an integrity guarantee.{{.Backing}}{{.Cascade}}{{.Catalog}} The analyzer does not execute the DDL or add CASCADE.",
	}
	criticalDDLReviewSummaryMessage = &goi18n.Message{
		ID: "PGCriticalDDLReviewSummary", Other: "Review the destructive DDL and its dependency, locking, rollback, and compatibility impact before execution.",
	}
	criticalDDLReviewReasonMessage = &goi18n.Message{
		ID: "PGCriticalDDLReviewReason", Other: "The analyzer reports intent and available catalog evidence but never executes or rewrites this DDL.",
	}
	ddlCatalogUnavailableMessage = &goi18n.Message{
		ID: "PGDDLCatalogUnavailable", Other: " Catalog evidence is unavailable.",
	}
	ddlColumnUnavailableMessage = &goi18n.Message{
		ID: "PGDDLColumnUnavailable", Other: " The relation was resolved, but the target column was not present in the catalog snapshot; column-specific evidence is unavailable.",
	}
	ddlConstraintUnavailableMessage = &goi18n.Message{
		ID: "PGDDLConstraintUnavailable", Other: " The relation was resolved, but the named constraint was not present in the catalog snapshot; its category and dependencies are unknown.",
	}
	ddlNotNullConfirmedMessage = &goi18n.Message{
		ID: "PGDDLNotNullConfirmed", Other: " The connected PG16/17 catalog confirms that the column currently has the NOT NULL attribute.",
	}
	ddlNotNullNotConfirmedMessage = &goi18n.Message{
		ID: "PGDDLNotNullNotConfirmed", Other: " The connected PG16/17 catalog does not show the NOT NULL attribute on this column; no column dependency is treated as a dependency of the nullability guarantee.",
	}
	ddlOldTypeColumnUnavailableMessage = &goi18n.Message{
		ID: "PGDDLOldTypeColumnUnavailable", Other: "unknown (relation resolved, target column absent from catalog snapshot)",
	}
	ddlTruncateCatalogMessage = &goi18n.Message{
		ID: "PGDDLTruncateCatalog", Other: " Catalog estimates {{.Rows}} rows; this estimate is not an affected-row measurement.",
	}
	ddlIfExistsMessage = &goi18n.Message{
		ID: "PGDDLIfExists", Other: " even though IF EXISTS is present",
	}
	ddlCascadeMessage = &goi18n.Message{
		ID: "PGDDLCascade", Other: " The input explicitly uses CASCADE, so visible dependent objects may also be affected.",
	}
	ddlNoDependenciesMessage = &goi18n.Message{
		ID: "PGDDLNoDependencies", Other: " The connected catalog found no direct dependent objects; this is not proof that external application dependencies are absent.",
	}
	ddlDependenciesMessage = &goi18n.Message{
		ID: "PGDDLDependencies", Other: " The connected catalog found {{.Count}} direct dependent object(s){{.Objects}}{{.Omitted}}. Transitive and external dependencies may still exist.",
	}
	ddlDependencyObjectsMessage = &goi18n.Message{
		ID: "PGDDLDependencyObjects", Other: ": {{.Objects}}",
	}
	ddlDependenciesOmittedMessage = &goi18n.Message{
		ID: "PGDDLDependenciesOmitted", Other: "; additional direct dependencies omitted",
	}
	ddlOldTypeUnknownMessage = &goi18n.Message{
		ID: "PGDDLOldTypeUnknown", Other: "unknown (catalog unavailable)",
	}
	ddlOldTypmodMessage = &goi18n.Message{
		ID: "PGDDLOldTypmod", Other: "{{.Type}} (catalog typmod {{.Typmod}})",
	}
	ddlCoercionUnknownMessage = &goi18n.Message{
		ID: "PGDDLCoercionUnknown", Other: "Binary coercion and rewrite requirements are unknown without complete catalog evidence.",
	}
	ddlCoercionSameTypeMessage = &goi18n.Message{
		ID: "PGDDLCoercionSameType", Other: "The connected catalog resolves both names to the same base type; a typmod change can still validate or rewrite stored values.",
	}
	ddlCoercionBinaryMessage = &goi18n.Message{
		ID: "PGDDLCoercionBinary", Other: "The connected catalog contains a binary-coercible cast, but index rebuilds and table rewrite behavior remain command- and version-dependent.",
	}
	ddlCoercionNotProvenMessage = &goi18n.Message{
		ID: "PGDDLCoercionNotProven", Other: "The connected catalog does not prove a binary-coercible cast; a rewrite or value conversion may be required.",
	}
	ddlTargetTypeUnknownMessage = &goi18n.Message{
		ID: "PGDDLTargetTypeUnknown", Other: "The target type could not be resolved under the connected session, so coercion and rewrite requirements are unknown.",
	}
	ddlTypmodMessage = &goi18n.Message{
		ID: "PGDDLTypmod", Other: " with requested typmod {{.Typmod}}",
	}
	ddlUsingMessage = &goi18n.Message{
		ID: "PGDDLUsing", Other: " using an explicit USING expression",
	}
	ddlConstraintUnknownMessage = &goi18n.Message{
		ID: "PGDDLConstraintUnknown", Other: "constraint of unknown catalog type",
	}
	ddlConstraintCatalogKindMessage = &goi18n.Message{
		ID: "PGDDLConstraintCatalogKind", Other: "constraint of catalog type {{.Kind}}",
	}
	ddlConstraintNamedMessage = &goi18n.Message{
		ID: "PGDDLConstraintNamed", Other: "{{.Kind}} {{.Name}}",
	}
	ddlConstraintPrimaryMessage      = &goi18n.Message{ID: "PGDDLConstraintPrimary", Other: "PRIMARY KEY constraint"}
	ddlConstraintUniqueMessage       = &goi18n.Message{ID: "PGDDLConstraintUnique", Other: "UNIQUE constraint"}
	ddlConstraintForeignMessage      = &goi18n.Message{ID: "PGDDLConstraintForeign", Other: "FOREIGN KEY constraint"}
	ddlConstraintCheckMessage        = &goi18n.Message{ID: "PGDDLConstraintCheck", Other: "CHECK constraint"}
	ddlConstraintExclusionMessage    = &goi18n.Message{ID: "PGDDLConstraintExclusion", Other: "EXCLUSION constraint"}
	ddlConstraintNotNullMessage      = &goi18n.Message{ID: "PGDDLConstraintNotNull", Other: "NOT NULL constraint on {{.Column}}"}
	ddlConstraintBackingIndexMessage = &goi18n.Message{
		ID: "PGDDLConstraintBackingIndex", Other: " The connected catalog identifies backing index {{.Index}}; it is owned by the constraint and is not a separate index-removal request.",
	}
	ddlUnsupportedNodeMessage = &goi18n.Message{
		ID: "PGDDLUnsupportedNode", Other: "The DDL contains ALTER TABLE subcommand {{.Node}} outside the critical-rule evidence model.",
	}
	ddlMetadataFailureMessage = &goi18n.Message{
		ID: "PGDDLMetadataFailure", Other: "Destructive intent was reported from PostgreSQL AST evidence, but connected catalog enrichment failed; no catalog claim was retained.",
	}
)
