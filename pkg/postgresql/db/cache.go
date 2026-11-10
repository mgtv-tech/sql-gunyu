package db

import "sync"

// MetadataCacheKey prevents hits across PostgreSQL planning contexts.
type MetadataCacheKey struct {
	Identity    PlanningIdentity
	Level       MetadataLevel
	RelationOID uint32
}

// MetadataCache stores immutable relation snapshots and returns deep copies.
type MetadataCache struct {
	mu     sync.RWMutex
	values map[MetadataCacheKey]*Relation
}

// NewMetadataCache constructs an empty PostgreSQL-only metadata cache.
func NewMetadataCache() *MetadataCache {
	return &MetadataCache{values: make(map[MetadataCacheKey]*Relation)}
}

// Put stores a deep copy of a fully constructed relation.
func (cache *MetadataCache) Put(key MetadataCacheKey, relation *Relation) {
	if cache == nil || relation == nil {
		return
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.values[key] = cloneRelation(relation)
}

// Get returns a deep copy so what-if analysis cannot mutate shared state.
func (cache *MetadataCache) Get(key MetadataCacheKey) (*Relation, bool) {
	if cache == nil {
		return nil, false
	}
	cache.mu.RLock()
	relation, ok := cache.values[key]
	cache.mu.RUnlock()
	if !ok {
		return nil, false
	}
	return cloneRelation(relation), true
}

// Invalidate removes every context/level entry for a relation OID and any
// ancestor snapshot whose partition inventory contains that relation.
func (cache *MetadataCache) Invalidate(relationOID uint32) {
	if cache == nil {
		return
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	for key, relation := range cache.values {
		if key.RelationOID == relationOID {
			delete(cache.values, key)
			continue
		}
		for _, partition := range relation.PartitionInventory {
			if partition.RelationOID == relationOID {
				delete(cache.values, key)
				break
			}
		}
	}
}

// Clear drops every cached relation snapshot.
func (cache *MetadataCache) Clear() {
	if cache == nil {
		return
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.values = make(map[MetadataCacheKey]*Relation)
}

// InvalidateName removes entries for a name and ancestor snapshots whose
// partition inventory contains that name.
func (cache *MetadataCache) InvalidateName(schema, table string) {
	if cache == nil {
		return
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	for key, relation := range cache.values {
		if relation.Schema == schema && relation.Name == table {
			delete(cache.values, key)
			continue
		}
		for _, partition := range relation.PartitionInventory {
			if partition.Schema == schema && partition.Name == table {
				delete(cache.values, key)
				break
			}
		}
	}
}

func cloneRelation(relation *Relation) *Relation {
	if relation == nil {
		return nil
	}
	clone := *relation
	clone.Columns = append([]Column(nil), relation.Columns...)
	clone.Indexes = append([]Index(nil), relation.Indexes...)
	for i := range clone.Indexes {
		clone.Indexes[i].KeyColumns = append([]string(nil), relation.Indexes[i].KeyColumns...)
		clone.Indexes[i].IncludeColumns = append([]string(nil), relation.Indexes[i].IncludeColumns...)
		clone.Indexes[i].Directions = append([]string(nil), relation.Indexes[i].Directions...)
		clone.Indexes[i].NullOrdering = append([]string(nil), relation.Indexes[i].NullOrdering...)
		clone.Indexes[i].OperatorClasses = append([]string(nil), relation.Indexes[i].OperatorClasses...)
		clone.Indexes[i].Collations = append([]string(nil), relation.Indexes[i].Collations...)
		clone.Indexes[i].OperatorClassBuiltinDefault = append([]bool(nil), relation.Indexes[i].OperatorClassBuiltinDefault...)
		clone.Indexes[i].CollationOIDs = append([]uint32(nil), relation.Indexes[i].CollationOIDs...)
	}
	clone.Statistics = append([]ColumnStatistics(nil), relation.Statistics...)
	for i := range clone.Statistics {
		clone.Statistics[i].MostCommonValues = append([]string(nil), relation.Statistics[i].MostCommonValues...)
		clone.Statistics[i].MostCommonFreqs = append([]float64(nil), relation.Statistics[i].MostCommonFreqs...)
		clone.Statistics[i].HistogramBounds = append([]string(nil), relation.Statistics[i].HistogramBounds...)
	}
	clone.ExtendedStatistics = append([]ExtendedStatistics(nil), relation.ExtendedStatistics...)
	for i := range clone.ExtendedStatistics {
		clone.ExtendedStatistics[i].Columns = append([]string(nil), relation.ExtendedStatistics[i].Columns...)
		clone.ExtendedStatistics[i].Kinds = append([]string(nil), relation.ExtendedStatistics[i].Kinds...)
		clone.ExtendedStatistics[i].MostCommonFrequencies = append([]float64(nil), relation.ExtendedStatistics[i].MostCommonFrequencies...)
		clone.ExtendedStatistics[i].MostCommonBaseFrequencies = append([]float64(nil), relation.ExtendedStatistics[i].MostCommonBaseFrequencies...)
	}
	clone.Partitions = append([]Partition(nil), relation.Partitions...)
	clone.PartitionInventory = append([]Partition(nil), relation.PartitionInventory...)
	return &clone
}
