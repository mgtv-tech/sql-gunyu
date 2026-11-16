package db

// CollectionError retains completed structure when a later catalog operation
// fails. It never represents a complete metadata snapshot and is not cacheable.
type CollectionError struct {
	cause error
	base  []*Relation
}

// Error excludes raw server details from the public error text.
func (e *CollectionError) Error() string { return "PostgreSQL catalog collection did not complete" }

// Unwrap preserves the server or context error for typed classification.
func (e *CollectionError) Unwrap() error { return e.cause }

// BaseRelations returns independent copies of completed relation, column and
// index facts. Statistics, partitions and publications are intentionally absent.
func (e *CollectionError) BaseRelations() []*Relation {
	result := make([]*Relation, 0, len(e.base))
	for _, relation := range e.base {
		result = append(result, baseRelation(relation))
	}
	return result
}

func baseRelation(relation *Relation) *Relation {
	copy := cloneRelation(relation)
	copy.Statistics = nil
	copy.ExtendedStatistics = nil
	copy.StatisticsMaintenance = StatisticsMaintenance{}
	copy.Partitions = nil
	copy.PartitionInventory = nil
	copy.Publications = nil
	copy.ReplicaIdentity = ""
	return copy
}
