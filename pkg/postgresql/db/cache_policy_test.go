package db

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func policyCache(t *testing.T, config MetadataCacheConfig) (*MetadataCache, *time.Time) {
	t.Helper()
	c := NewMetadataCacheWithConfig(&config)
	t.Cleanup(c.Close)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	return c, &now
}

func catalogCacheRelation(oid uint32, value string) *Relation {
	return &Relation{OID: oid, Schema: "fixture", Name: fmt.Sprintf("table_%d", oid), Tuples: 1000,
		Statistics: []ColumnStatistics{{Column: "id", NDistinct: 1000, MostCommonValues: []string{value}}},
	}
}

func TestMetadataCachePolicyDefaultsAndExplicitDisable(t *testing.T) {
	defaults := DefaultMetadataCacheConfig()
	if defaults.BaseTTL != 30*time.Minute || defaults.MaxBaseEntries != 128 || defaults.SweepInterval != 30*time.Second {
		t.Fatalf("defaults=%+v", defaults)
	}
	for _, capacity := range []int{0, -1} {
		c, _ := policyCache(t, MetadataCacheConfig{BaseTTL: time.Hour, MaxBaseEntries: capacity})
		key := MetadataCacheKey{RelationOID: 42, Level: MetadataStats}
		c.Put(key, catalogCacheRelation(42, "1"))
		if _, ok := c.Get(key); ok {
			t.Fatal("explicit capacity was defaulted")
		}
	}
	for _, ttl := range []time.Duration{0, -time.Second} {
		c, now := policyCache(t, MetadataCacheConfig{BaseTTL: ttl, MaxBaseEntries: 1})
		key := MetadataCacheKey{RelationOID: 42, Level: MetadataStats}
		c.Put(key, catalogCacheRelation(42, "1"))
		if _, ok := c.Get(key); ok != (ttl == 0) {
			t.Fatal("wrong exact TTL boundary")
		}
		*now = now.Add(time.Nanosecond)
		if _, ok := c.Get(key); ok {
			t.Fatal("explicit nonpositive TTL was defaulted")
		}
	}
}

func TestMetadataCachePolicyEviction(t *testing.T) {
	c, now := policyCache(t, MetadataCacheConfig{BaseTTL: time.Hour, MaxBaseEntries: 2})
	start := *now
	key := MetadataCacheKey{RelationOID: 42, Level: MetadataStats}
	source := catalogCacheRelation(42, "1")
	c.Put(key, source)
	source.Statistics[0].MostCommonValues[0] = "caller mutation"
	got, ok := c.Get(key)
	if !ok || got.Statistics[0].MostCommonValues[0] != "1" {
		t.Fatal("catalog statistics missing or shared with producer")
	}
	got.Statistics[0].MostCommonValues[0] = "reader mutation"
	again, ok := c.Get(key)
	if !ok || again.Statistics[0].MostCommonValues[0] != "1" {
		t.Fatal("cache hit exposed mutable catalog statistics")
	}
	second := key
	second.RelationOID = 43
	c.Put(second, catalogCacheRelation(43, "2"))
	c.Get(key)
	third := key
	third.RelationOID = 44
	c.Put(third, catalogCacheRelation(44, "3"))
	if _, ok := c.Get(second); ok {
		t.Fatal("LRU did not evict least recent entry")
	}
	if _, ok := c.Get(key); !ok {
		t.Fatal("LRU discarded promoted entry")
	}
	*now = start.Add(time.Hour)
	if _, ok := c.Get(key); !ok {
		t.Fatal("positive TTL expired at its exact boundary")
	}
	*now = now.Add(time.Nanosecond)
	if _, ok := c.Get(key); ok {
		t.Fatal("reads extended fixed TTL")
	}
}

func TestMetadataCacheLoadCoalescesAndDoesNotCacheFailures(t *testing.T) {
	c := NewMetadataCache()
	t.Cleanup(c.Close)
	key := MetadataCacheKey{RelationOID: 42, Level: MetadataStats}
	started, release := make(chan struct{}), make(chan struct{})
	var loads atomic.Int32
	loader := func(context.Context) (*Relation, error) {
		if loads.Add(1) == 1 {
			close(started)
		}
		<-release
		return catalogCacheRelation(42, "1"), nil
	}
	var workers sync.WaitGroup
	results := make(chan *Relation, 8)
	for i := 0; i < 8; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			r, err := c.Load(context.Background(), key, loader)
			if err != nil {
				t.Error(err)
				return
			}
			results <- r
		}()
	}
	<-started
	close(release)
	workers.Wait()
	close(results)
	if loads.Load() != 1 {
		t.Fatalf("loads=%d", loads.Load())
	}
	for r := range results {
		r.Statistics[0].NDistinct = 1
	}
	got, ok := c.Get(key)
	if !ok || got.Statistics[0].NDistinct != 1000 {
		t.Fatal("followers shared mutable snapshots")
	}
	c.Clear()
	sentinel := errors.New("modeled catalog fault")
	if _, err := c.Load(context.Background(), key, func(context.Context) (*Relation, error) { return nil, sentinel }); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	if _, ok := c.Get(key); ok {
		t.Fatal("failure cached")
	}
	if _, err := c.Load(context.Background(), key, func(context.Context) (*Relation, error) { return catalogCacheRelation(42, "2"), nil }); err != nil {
		t.Fatal(err)
	}
}

func TestMetadataCacheLoadCancellationAndInvalidation(t *testing.T) {
	for _, invalidate := range []string{"clear", "oid", "name", "close"} {
		t.Run(invalidate, func(t *testing.T) {
			c := NewMetadataCache()
			t.Cleanup(c.Close)
			key := MetadataCacheKey{RelationOID: 42, Level: MetadataStats}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			started, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			go func() {
				_, err := c.Load(ctx, key, func(context.Context) (*Relation, error) {
					close(started)
					<-release
					return catalogCacheRelation(42, "1"), nil
				})
				done <- err
			}()
			<-started
			follower, cancelFollower := context.WithCancel(context.Background())
			cancelFollower()
			if _, err := c.Load(follower, key, func(context.Context) (*Relation, error) { t.Error("canceled follower loaded"); return nil, nil }); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			cancel()
			select {
			case <-done:
				t.Fatal("leader released caller resources while loader active")
			case <-time.After(100 * time.Millisecond):
			}
			switch invalidate {
			case "clear":
				c.Clear()
			case "oid":
				c.Invalidate(42)
			case "name":
				c.InvalidateName("fixture", "table_42")
			case "close":
				c.Close()
			}
			close(release)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if _, ok := c.Get(key); ok {
				t.Fatal("in-flight loader republished invalidated evidence")
			}
		})
	}
}

func TestMetadataCachePolicyBackgroundSweep(t *testing.T) {
	k1 := MetadataCacheKey{RelationOID: 42, Level: MetadataStats}
	first := catalogCacheRelation(42, "original")
	swept := NewMetadataCacheWithConfig(&MetadataCacheConfig{BaseTTL: 0, MaxBaseEntries: 1, SweepInterval: time.Millisecond})
	t.Cleanup(swept.Close)
	swept.Put(k1, first)
	deadline := time.After(2 * time.Second)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for swept.base.Stats().Entries != 0 {
		select {
		case <-deadline:
			t.Fatal("background sweeper retained expired entries")
		case <-ticker.C:
		}
	}
	swept.Close()
	swept.Close()
	if _, err := swept.Load(context.Background(), k1, func(context.Context) (*Relation, error) { t.Fatal("closed cache ran loader"); return first, nil }); !errors.Is(err, ErrMetadataCacheClosed) {
		t.Fatal(err)
	}
}

type cacheWaitingContext struct {
	context.Context
	entered chan struct{}
	once    sync.Once
}

func (c *cacheWaitingContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.entered) })
	return c.Context.Done()
}

func TestMetadataCacheLoadWaitingFollowerCancellation(t *testing.T) {
	c := NewMetadataCache()
	t.Cleanup(c.Close)
	key := MetadataCacheKey{RelationOID: 42, Level: MetadataStats}
	started, release, leaderDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := c.Load(context.Background(), key, func(context.Context) (*Relation, error) {
			close(started)
			<-release
			return catalogCacheRelation(42, "1"), nil
		})
		leaderDone <- err
	}()
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waiter := &cacheWaitingContext{Context: ctx, entered: make(chan struct{})}
	followerDone := make(chan error, 1)
	go func() {
		_, err := c.Load(waiter, key, func(context.Context) (*Relation, error) { t.Error("follower duplicated active load"); return nil, nil })
		followerDone <- err
	}()
	<-waiter.entered
	cancel()
	if err := <-followerDone; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	select {
	case <-leaderDone:
		t.Fatal("follower canceled leader")
	default:
	}
	close(release)
	if err := <-leaderDone; err != nil {
		t.Fatal(err)
	}
}

func TestMetadataCacheLoadRetriesCanceledLeader(t *testing.T) {
	c := NewMetadataCache()
	t.Cleanup(c.Close)
	key := MetadataCacheKey{RelationOID: 42, Level: MetadataStats}
	started, release, leaderDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := c.Load(context.Background(), key, func(context.Context) (*Relation, error) { close(started); <-release; return nil, context.Canceled })
		leaderDone <- err
	}()
	<-started
	waiter := &cacheWaitingContext{Context: context.Background(), entered: make(chan struct{})}
	followerDone := make(chan error, 1)
	go func() {
		r, err := c.Load(waiter, key, func(context.Context) (*Relation, error) { return catalogCacheRelation(42, "fresh"), nil })
		if err == nil && (r == nil || r.Statistics[0].MostCommonValues[0] != "fresh") {
			err = errors.New("retry lost catalog result")
		}
		followerDone <- err
	}()
	<-waiter.entered
	close(release)
	if err := <-leaderDone; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := <-followerDone; err != nil {
		t.Fatal(err)
	}

}

func BenchmarkMetadataCacheSnapshots(b *testing.B) {
	c := NewMetadataCache()
	defer c.Close()
	key := MetadataCacheKey{RelationOID: 42, Level: MetadataStats}
	r := catalogCacheRelation(42, "synthetic")
	for i := 0; i < 32; i++ {
		r.Columns = append(r.Columns, Column{Name: fmt.Sprintf("column_%d", i)})
	}
	c.Put(key, r)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got, ok := c.Get(key)
		if !ok || len(got.Columns) != 32 {
			b.Fatal("cache miss")
		}
	}
}

func TestMetadataCacheLoadInvalidationStartsFreshGeneration(t *testing.T) {
	c := NewMetadataCache()
	t.Cleanup(c.Close)
	key := MetadataCacheKey{RelationOID: 42, Level: MetadataStats}
	started, release, oldDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := c.Load(context.Background(), key, func(context.Context) (*Relation, error) {
			close(started)
			<-release
			r := catalogCacheRelation(42, "old")
			r.Tuples = 1
			return r, nil
		})
		oldDone <- err
	}()
	<-started
	c.Invalidate(42)
	freshDone := make(chan *Relation, 1)
	go func() {
		r, err := c.Load(context.Background(), key, func(context.Context) (*Relation, error) {
			r := catalogCacheRelation(42, "fresh")
			r.Tuples = 2
			return r, nil
		})
		if err != nil {
			t.Error(err)
		}
		freshDone <- r
	}()
	select {
	case fresh := <-freshDone:
		if fresh == nil || fresh.Tuples != 2 {
			close(release)
			t.Fatal("post-invalidation caller joined obsolete load")
		}
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("post-invalidation caller waited for obsolete load")
	}
	close(release)
	if err := <-oldDone; err != nil {
		t.Fatal(err)
	}
	got, ok := c.Get(key)
	if !ok || got.Tuples != 2 {
		t.Fatal("old generation replaced fresh cache entry")
	}
}
