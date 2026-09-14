package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var (
	filterColumnWithoutUsableIndexDescriptionMessage = &goi18n.Message{
		ID:    "PGFilterColumnWithoutUsableIndexDescription",
		Other: "A native sequential scan estimates {{.Rows}} rows from {{.TableRows}} catalog rows after an exact Filter on {{.Column}}, and no catalog index is proved to provide an efficient search path for that predicate. Review access methods, selectivity, operator classes, and write cost; this diagnostic emits no DDL and does not guarantee another plan or runtime improvement.",
	}
	partitionKeyNotFilteredEstimateDescriptionMessage = &goi18n.Message{
		ID:    "PGPartitionKeyNotFilteredEstimateDescription",
		Other: "The native estimate retains all {{.Total}} catalog leaf partitions of {{.Table}}, while the SQL has no direct WHERE predicate proved usable for pruning on partition key {{.Keys}}. Runtime or generic-plan pruning is not observed by this estimate; review casts and partition-key predicates without assuming an additional filter is semantically valid.",
	}
	partitionKeyNotFilteredRuntimeDescriptionMessage = &goi18n.Message{
		ID:    "PGPartitionKeyNotFilteredRuntimeDescription",
		Other: "The supplied runtime plan starts all {{.Total}} catalog leaf partitions of {{.Table}}, while the SQL has no direct WHERE predicate proved usable for pruning on partition key {{.Keys}}. Review casts and partition-key predicates; this observation does not prove an additional filter is semantically valid for every execution.",
	}
)
