package db

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	cachecore "github.com/mgtv-tech/sql-gunyu/internal/cache"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

// MetadataCacheKey prevents hits across PostgreSQL planning contexts.
type MetadataCacheKey struct {
	Identity    PlanningIdentity
	Level       MetadataLevel
	RelationOID uint32
}

// MetadataCacheConfig defines catalog retention.
// Explicit nonpositive capacities disable storage; TTLs are never defaulted.
type MetadataCacheConfig struct {
	BaseTTL        time.Duration
	MaxBaseEntries int
	SweepInterval  time.Duration
}

// DefaultMetadataCacheConfig returns an independent bounded retention policy.
func DefaultMetadataCacheConfig() *MetadataCacheConfig {
	return &MetadataCacheConfig{BaseTTL: 30 * time.Minute, MaxBaseEntries: 128, SweepInterval: 30 * time.Second}
}

type metadataCacheEntry struct {
	key      MetadataCacheKey
	relation *Relation
}
type metadataLoadKey struct {
	key        MetadataCacheKey
	generation uint64
}

// ErrMetadataCacheClosed prevents reuse after the cache's lifecycle has ended.
var ErrMetadataCacheClosed = errors.New("PostgreSQL metadata cache is closed")

// MetadataCache stores immutable catalog snapshots with bounded LRU
// retention and coalesces identical loader requests without sharing caller data.
type MetadataCache struct {
	mu         sync.Mutex
	base       *cachecore.Cache[metadataCacheEntry]
	loads      util.FlightGroup[metadataLoadKey, *Relation]
	batchLoads util.FlightGroup[string, map[uint32]*Relation]
	generation uint64
	closed     bool
	now        func() time.Time
	stop       chan struct{}
	stopped    chan struct{}
}

// NewMetadataCache constructs bounded storage without a background goroutine.
// Use NewMetadataCacheWithConfig to opt into periodic expired-entry cleanup.
func NewMetadataCache() *MetadataCache {
	config := DefaultMetadataCacheConfig()
	config.SweepInterval = 0
	return NewMetadataCacheWithConfig(config)
}

// NewMetadataCacheWithConfig freezes the supplied policy; nil uses defaults.
// Close stops its optional sweeper and prevents delayed loader publication.
func NewMetadataCacheWithConfig(config *MetadataCacheConfig) *MetadataCache {
	if config == nil {
		config = DefaultMetadataCacheConfig()
	}
	c := &MetadataCache{now: time.Now, stop: make(chan struct{}), stopped: make(chan struct{})}
	c.base = cachecore.New(cachecore.Config[metadataCacheEntry]{MaxEntries: config.MaxBaseEntries, TTL: config.BaseTTL, PruneOnSet: true})
	if config.SweepInterval > 0 {
		go c.sweep(config.SweepInterval)
	} else {
		close(c.stopped)
	}
	return c
}

func metadataCacheEncodedKey(key MetadataCacheKey) string {
	raw, _ := json.Marshal(key)
	return string(raw)
}

// Put stores a replacement catalog snapshot.
func (c *MetadataCache) Put(key MetadataCacheKey, relation *Relation) {
	if c == nil || relation == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.putLocked(key, relation)
}

func (c *MetadataCache) putLocked(key MetadataCacheKey, relation *Relation) {
	if c.closed || c.base == nil {
		return
	}
	now := c.now()
	encoded := metadataCacheEncodedKey(key)
	c.base.Set(encoded, metadataCacheEntry{key, cloneRelation(relation)}, now)
}

// Get returns an isolated catalog snapshot.
func (c *MetadataCache) Get(key MetadataCacheKey) (*Relation, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.getLocked(key)
}

func (c *MetadataCache) getLocked(key MetadataCacheKey) (*Relation, bool) {
	if c.closed || c.base == nil {
		return nil, false
	}
	encoded := metadataCacheEncodedKey(key)
	now := c.now()
	entry, ok := c.base.Get(encoded, now)
	if !ok {
		return nil, false
	}
	return cloneRelation(entry.relation), true
}

// Load coalesces same-key loads. Followers cancel independently; the leader
// runs synchronously so its connection remains owned until its loader exits.
// Errors and results invalidated during loading are never cached.
func (c *MetadataCache) Load(ctx context.Context, key MetadataCacheKey, loader func(context.Context) (*Relation, error)) (*Relation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if loader == nil {
		return nil, errors.New("PostgreSQL metadata loader is nil")
	}
	if c == nil {
		result, err := loader(ctx)
		return cloneRelation(result), err
	}
	for {
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			return nil, ErrMetadataCacheClosed
		}
		if got, ok := c.loadHitLocked(key); ok {
			c.mu.Unlock()
			return got, nil
		}
		flight := metadataLoadKey{key: key, generation: c.generation}
		call, leader := c.loads.JoinOrStartLocked(flight)
		c.mu.Unlock()
		if !leader {
			result, err, retry := call.Wait(ctx)
			if retry {
				continue
			}
			return cloneRelation(result), err
		}

		result, err := loader(ctx)
		shared := cloneRelation(result)
		c.mu.Lock()
		if err == nil && result != nil && flight.generation == c.generation && !c.closed {
			c.putLocked(key, result)
		}
		c.loads.FinishLocked(flight, call, shared, err)
		c.mu.Unlock()
		return cloneRelation(shared), err
	}
}

func (c *MetadataCache) loadHitLocked(key MetadataCacheKey) (*Relation, bool) {
	if key.Level == MetadataBase {
		richer := key
		richer.Level = MetadataStats
		if result, ok := c.getLocked(richer); ok {
			return result, true
		}
	}
	return c.getLocked(key)
}

func (c *MetadataCache) invalidate(match func(MetadataCacheKey, string, string, []Partition) bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	if c.base == nil {
		return
	}
	now := c.now()
	for _, entry := range c.base.Snapshot(now).Entries {
		r := entry.Value.relation
		if match(entry.Value.key, r.Schema, r.Name, r.PartitionInventory) {
			c.base.Delete(entry.Key)

		}
	}

}

// Invalidate removes relation entries and ancestors containing that partition.
func (c *MetadataCache) Invalidate(oid uint32) {
	c.invalidate(func(key MetadataCacheKey, _, _ string, partitions []Partition) bool {
		if key.RelationOID == oid {
			return true
		}
		for _, p := range partitions {
			if p.RelationOID == oid {
				return true
			}
		}
		return false
	})
}

// InvalidateName removes all contexts/levels for a name and its ancestors.
func (c *MetadataCache) InvalidateName(schema, table string) {
	c.invalidate(func(_ MetadataCacheKey, s, n string, partitions []Partition) bool {
		if s == schema && n == table {
			return true
		}
		for _, p := range partitions {
			if p.Schema == schema && p.Name == table {
				return true
			}
		}
		return false
	})
}

// Clear removes entries and prevents in-flight loads from repopulating them.
func (c *MetadataCache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	c.base.Clear()

}

// Close releases retained data and stops the optional sweeper. It is idempotent.
// Active caller-owned loaders may finish but cannot publish after Close.
func (c *MetadataCache) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		c.generation++
		c.base.Clear()

		if c.stop != nil {
			close(c.stop)
		}
	}
	stopped := c.stopped
	c.mu.Unlock()
	if stopped != nil {
		<-stopped
	}
}

func (c *MetadataCache) sweep(interval time.Duration) {
	defer close(c.stopped)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-c.stop:
			return
		case <-ticker.C:
			c.mu.Lock()
			now := c.now()
			c.base.PruneExpired(now)

			c.mu.Unlock()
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
	clone.Publications = append([]Publication(nil), relation.Publications...)
	return &clone
}
