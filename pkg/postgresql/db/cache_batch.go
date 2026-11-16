package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
)

// LoadMany reads cache hits and calls loader once for the sorted, distinct
// missing OIDs. Results retain the input's first-occurrence order and never
// share mutable storage. Identical miss sets coalesce within a cache generation;
// invalidation prevents both joining and publishing an obsolete batch.
func (c *MetadataCache) LoadMany(ctx context.Context, identity PlanningIdentity, level MetadataLevel, oids []uint32, loader func(context.Context, []uint32) ([]*Relation, error)) ([]*Relation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if loader == nil {
		return nil, errors.New("PostgreSQL metadata batch loader is nil")
	}
	order := make([]uint32, 0, len(oids))
	seen := map[uint32]bool{}
	for _, oid := range oids {
		if oid == 0 {
			return nil, errors.New("PostgreSQL metadata batch contains zero relation OID")
		}
		if !seen[oid] {
			seen[oid] = true
			order = append(order, oid)
		}
	}
	if len(order) == 0 {
		return []*Relation{}, nil
	}
	if c == nil {
		missing := append([]uint32(nil), order...)
		sort.Slice(missing, func(i, j int) bool { return missing[i] < missing[j] })
		loaded, err := loader(ctx, missing)
		if err != nil {
			return nil, err
		}
		values, err := validateMetadataBatch(missing, loaded)
		if err != nil {
			return nil, err
		}
		return orderedMetadataBatch(order, values), nil
	}
	for {
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			return nil, ErrMetadataCacheClosed
		}
		values := make(map[uint32]*Relation, len(order))
		missing := make([]uint32, 0, len(order))
		for _, oid := range order {
			if value, ok := c.loadHitLocked(MetadataCacheKey{Identity: identity, Level: level, RelationOID: oid}); ok {
				values[oid] = value
			} else {
				missing = append(missing, oid)
			}
		}
		if len(missing) == 0 {
			c.mu.Unlock()
			return orderedMetadataBatch(order, values), nil
		}
		sort.Slice(missing, func(i, j int) bool { return missing[i] < missing[j] })
		generation := c.generation
		encoded, _ := json.Marshal(struct {
			Identity   PlanningIdentity
			Level      MetadataLevel
			OIDs       []uint32
			Generation uint64
		}{identity, level, missing, generation})
		flight := string(encoded)
		call, leader := c.batchLoads.JoinOrStartLocked(flight)
		c.mu.Unlock()

		var batch map[uint32]*Relation
		var err error
		if leader {
			// Run on the caller's goroutine to retain ownership of its connection.
			var loaded []*Relation
			loaded, err = loader(ctx, append([]uint32(nil), missing...))
			if err == nil {
				batch, err = validateMetadataBatch(missing, loaded)
			}
			c.mu.Lock()
			if err == nil && generation == c.generation && !c.closed {
				for _, oid := range missing {
					key := MetadataCacheKey{Identity: identity, Level: level, RelationOID: oid}
					c.putLocked(key, batch[oid])
				}
			}
			c.batchLoads.FinishLocked(flight, call, batch, err)
			c.mu.Unlock()
		} else {
			var retry bool
			batch, err, retry = call.Wait(ctx)
			if retry {
				continue
			}
		}
		if err != nil {
			var partial *CollectionError
			if errors.As(err, &partial) {
				completed, validationErr := validateMetadataBatch(missing, partial.BaseRelations())
				if validationErr != nil {
					return nil, errors.Join(err, validationErr)
				}
				for oid, value := range completed {
					values[oid] = value
				}
				// Each caller gets its own union of hits and completed misses;
				// partial catalog evidence is never published into the cache.
				return nil, &CollectionError{cause: err, base: orderedMetadataBatch(order, values)}
			}
			return nil, err
		}
		for oid, value := range batch {
			values[oid] = value
		}
		return orderedMetadataBatch(order, values), nil
	}
}

func validateMetadataBatch(oids []uint32, relations []*Relation) (map[uint32]*Relation, error) {
	wanted := make(map[uint32]bool, len(oids))
	for _, oid := range oids {
		wanted[oid] = true
	}
	values := make(map[uint32]*Relation, len(relations))
	for _, relation := range relations {
		if relation == nil {
			return nil, errors.New("PostgreSQL metadata batch returned a nil relation")
		}
		if !wanted[relation.OID] {
			return nil, fmt.Errorf("PostgreSQL metadata batch returned unexpected relation OID %d", relation.OID)
		}
		if values[relation.OID] != nil {
			return nil, fmt.Errorf("PostgreSQL metadata batch repeated relation OID %d", relation.OID)
		}
		values[relation.OID] = cloneRelation(relation)
	}
	for _, oid := range oids {
		if values[oid] == nil {
			return nil, fmt.Errorf("PostgreSQL metadata batch did not return relation OID %d", oid)
		}
	}
	return values, nil
}

func orderedMetadataBatch(order []uint32, values map[uint32]*Relation) []*Relation {
	result := make([]*Relation, 0, len(order))
	for _, oid := range order {
		result = append(result, cloneRelation(values[oid]))
	}
	return result
}
