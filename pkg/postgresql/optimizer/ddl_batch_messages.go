package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var (
	concurrentIndexInTransactionDescriptionMessage = &goi18n.Message{
		ID:    "PGConcurrentIndexInTransactionDescription",
		Other: "{{.Operation}} CONCURRENTLY cannot run inside an explicit transaction block. PostgreSQL rejects this combination. The analyzer does not execute the statement.",
	}
	transactionLeftOpenDescriptionMessage = &goi18n.Message{
		ID:    "PGTransactionLeftOpenDescription",
		Other: "This migration batch starts an explicit transaction and never COMMITs or ROLLBACKs. SAVEPOINT is not a transaction end. Function bodies are not treated as top-level transaction control.",
	}
	enumValueUsedBeforeCommitDescriptionMessage = &goi18n.Message{
		ID:    "PGEnumValueUsedBeforeCommitDescription",
		Other: "Enum type {{.Type}} adds value {{.Value}} and a later statement in the same transaction uses that label. PostgreSQL cannot use a newly added enum value before COMMIT. The analyzer does not execute the statements.",
	}
	rlsEnabledWithoutPolicyDescriptionMessage = &goi18n.Message{
		ID:    "PGRLSEnabledWithoutPolicyDescription",
		Other: "Row level security is enabled on {{.Table}} without an applicable policy in this batch{{.Catalog}}. PostgreSQL will default-deny. The analyzer does not create a policy.",
	}
	rlsCatalogNoPolicyMessage = &goi18n.Message{
		ID:    "PGRLSCatalogNoPolicy",
		Other: "; the connected catalog also shows no pg_policy rows",
	}
	rlsCatalogUnknownMessage = &goi18n.Message{
		ID:    "PGRLSCatalogUnknown",
		Other: "; catalog policy evidence is unavailable",
	}
	replicaIdentityMissingDescriptionMessage = &goi18n.Message{
		ID:    "PGReplicaIdentityMissingDescription",
		Other: "Table {{.Table}} is in logical publication {{.Publication}} that replicates UPDATE or DELETE, but replica identity {{.Identity}} cannot locate rows. The analyzer does not alter replica identity.",
	}
)
