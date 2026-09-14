package parser

import (
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
)

// PartitionKeyDefinition is the direct-column subset of PostgreSQL's
// pg_get_partkeydef output. Strategy is RANGE, LIST, or HASH.
type PartitionKeyDefinition struct {
	Strategy string
	Columns  []string
}

// ParsePartitionKeyDefinition extracts a partition strategy and direct column
// names from PostgreSQL's pg_get_partkeydef output. Expression keys, explicit
// collations/operator classes, malformed definitions, and appended statements
// are unsupported.
func ParsePartitionKeyDefinition(definition string) (PartitionKeyDefinition, bool) {
	if strings.TrimSpace(definition) == "" {
		return PartitionKeyDefinition{}, false
	}
	const prefix = "CREATE TABLE __sql_gunyu_partition_key__ () PARTITION BY "
	tree, err := pgquery.Parse(prefix + definition)
	if err != nil || len(tree.GetStmts()) != 1 || tree.GetStmts()[0].GetStmt() == nil {
		return PartitionKeyDefinition{}, false
	}
	create := tree.GetStmts()[0].GetStmt().GetCreateStmt()
	if create == nil || create.GetRelation().GetRelname() != "__sql_gunyu_partition_key__" || create.GetPartspec() == nil {
		return PartitionKeyDefinition{}, false
	}
	strategy := ""
	switch create.GetPartspec().GetStrategy() {
	case pgquery.PartitionStrategy_PARTITION_STRATEGY_RANGE:
		strategy = "RANGE"
	case pgquery.PartitionStrategy_PARTITION_STRATEGY_LIST:
		strategy = "LIST"
	case pgquery.PartitionStrategy_PARTITION_STRATEGY_HASH:
		strategy = "HASH"
	default:
		return PartitionKeyDefinition{}, false
	}
	params := create.GetPartspec().GetPartParams()
	if len(params) == 0 {
		return PartitionKeyDefinition{}, false
	}
	columns := make([]string, 0, len(params))
	seen := make(map[string]struct{}, len(params))
	for _, param := range params {
		element := param.GetPartitionElem()
		if element == nil || element.GetName() == "" || element.GetExpr() != nil || len(element.GetCollation()) != 0 || len(element.GetOpclass()) != 0 {
			return PartitionKeyDefinition{}, false
		}
		if _, duplicate := seen[element.GetName()]; duplicate {
			return PartitionKeyDefinition{}, false
		}
		seen[element.GetName()] = struct{}{}
		columns = append(columns, element.GetName())
	}
	return PartitionKeyDefinition{Strategy: strategy, Columns: columns}, true
}

// ParsePartitionKeyColumns extracts only direct partition-key column names.
func ParsePartitionKeyColumns(definition string) ([]string, bool) {
	key, ok := ParsePartitionKeyDefinition(definition)
	return key.Columns, ok
}
