package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var partitionPruningIneffectiveDescriptionMessage = &goi18n.Message{
	ID: "PGPartitionPruningIneffectiveDescription", Other: "The native partition append retains or starts {{.Scanned}} of {{.Total}} catalog leaf partitions. Review partition-key predicates, casts, and generic-plan behavior; this evidence does not prove which additional predicate is semantically valid.",
}
