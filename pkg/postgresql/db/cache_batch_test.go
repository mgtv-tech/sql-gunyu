package db

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMetadataCacheLoadManyUsesOneBatchForMisses(t *testing.T) {
	c := NewMetadataCache()
	t.Cleanup(c.Close)
	identity := PlanningIdentity{DatabaseOID: 5, EffectiveRoleOID: 10, SnapshotDigest: "snapshot"}
	c.Put(MetadataCacheKey{Identity: identity, Level: MetadataStats, RelationOID: 42}, catalogCacheRelation(42, "cached"))
	loads := 0
	loader := func(_ context.Context, oids []uint32) ([]*Relation, error) {
		loads++
		if !reflect.DeepEqual(oids, []uint32{43, 44}) {
			t.Fatalf("batch misses=%v", oids)
		}
		return []*Relation{catalogCacheRelation(44, "44"), catalogCacheRelation(43, "43")}, nil
	}
	got, err := c.LoadMany(context.Background(), identity, MetadataStats, []uint32{44, 42, 43, 44}, loader)
	if err != nil || loads != 1 || len(got) != 3 {
		t.Fatalf("batch=%v loads=%d err=%v", got, loads, err)
	}
	for i, oid := range []uint32{44, 42, 43} {
		if got[i].OID != oid {
			t.Fatal("batch result order/duplicate changed")
		}
		got[i].Statistics[0].NDistinct = 1
	}
	got, err = c.LoadMany(context.Background(), identity, MetadataStats, []uint32{42, 43, 44}, loader)
	if err != nil || loads != 1 || got[1].Statistics[0].NDistinct != 1000 {
		t.Fatal("hits loaded again or returned shared storage")
	}
}

func TestMetadataCacheLoadManyCoalescesReorderedSets(t *testing.T) {
	c := NewMetadataCache()
	t.Cleanup(c.Close)
	identity := PlanningIdentity{SnapshotDigest: "one"}
	started, release := make(chan struct{}), make(chan struct{})
	var loads atomic.Int32
	loader := func(_ context.Context, oids []uint32) ([]*Relation, error) {
		if loads.Add(1) == 1 {
			close(started)
		}
		<-release
		return []*Relation{catalogCacheRelation(42, "42"), catalogCacheRelation(43, "43")}, nil
	}
	var workers sync.WaitGroup
	for i := 0; i < 8; i++ {
		workers.Add(1)
		go func(i int) {
			defer workers.Done()
			oids := []uint32{42, 43}
			if i%2 == 0 {
				oids = []uint32{43, 42, 43}
			}
			got, err := c.LoadMany(context.Background(), identity, MetadataStats, oids, loader)
			if err != nil || len(got) != 2 || got[0].OID != oids[0] {
				t.Errorf("batch result/error=%v/%v", got, err)
			}
		}(i)
	}
	<-started
	close(release)
	workers.Wait()
	if loads.Load() != 1 {
		t.Fatalf("same miss set loaded %d times", loads.Load())
	}
}

func TestMetadataCacheLoadManyRejectsIncompleteOrForeignEvidence(t *testing.T) {
	for _, tc := range []struct {
		name      string
		relations []*Relation
		err       error
	}{
		{"missing", []*Relation{{OID: 42}}, nil}, {"foreign", []*Relation{{OID: 42}, {OID: 44}}, nil}, {"duplicate", []*Relation{{OID: 42}, {OID: 42}}, nil}, {"nil", []*Relation{nil}, nil}, {"partial_error", []*Relation{{OID: 42}}, errors.New("modeled catalog fault")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := NewMetadataCache()
			t.Cleanup(c.Close)
			got, err := c.LoadMany(context.Background(), PlanningIdentity{}, MetadataStats, []uint32{42, 43}, func(context.Context, []uint32) ([]*Relation, error) { return tc.relations, tc.err })
			if err == nil || got != nil {
				t.Fatal("incomplete batch accepted")
			}
			if tc.err != nil && !errors.Is(err, tc.err) {
				t.Fatal("loader error cause lost")
			}
			if c.base.Stats().Entries != 0 {
				t.Fatal("partially validated batch was published")
			}
		})
	}
}

func TestMetadataCacheLoadManyInvalidationStartsFreshGeneration(t *testing.T) {
	c := NewMetadataCache()
	t.Cleanup(c.Close)
	identity := PlanningIdentity{}
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := c.LoadMany(context.Background(), identity, MetadataStats, []uint32{42, 43}, func(context.Context, []uint32) ([]*Relation, error) {
			close(started)
			<-release
			return []*Relation{catalogCacheRelation(42, "old"), catalogCacheRelation(43, "old")}, nil
		})
		done <- err
	}()
	<-started
	c.Clear()
	freshDone := make(chan error, 1)
	go func() {
		_, err := c.LoadMany(context.Background(), identity, MetadataStats, []uint32{42, 43}, func(context.Context, []uint32) ([]*Relation, error) {
			return []*Relation{catalogCacheRelation(42, "fresh"), catalogCacheRelation(43, "fresh")}, nil
		})
		freshDone <- err
	}()
	select {
	case err := <-freshDone:
		if err != nil {
			close(release)
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("new batch joined invalidated flight")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, oid := range []uint32{42, 43} {
		got, ok := c.Get(MetadataCacheKey{Identity: identity, Level: MetadataStats, RelationOID: oid})
		if !ok || got.Statistics[0].MostCommonValues[0] != "fresh" {
			t.Fatal("old batch replaced fresh generation")
		}
	}
}

func TestMetadataCacheLoadManyFollowerCancellationAndIdentity(t *testing.T) {
	c := NewMetadataCache()
	t.Cleanup(c.Close)
	identity := PlanningIdentity{DatabaseOID: 5, EffectiveRoleOID: 10}
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := c.LoadMany(context.Background(), identity, MetadataStats, []uint32{42}, func(context.Context, []uint32) ([]*Relation, error) {
			close(started)
			<-release
			return []*Relation{catalogCacheRelation(42, "owner")}, nil
		})
		done <- err
	}()
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waiter := &cacheWaitingContext{Context: ctx, entered: make(chan struct{})}
	followerDone := make(chan error, 1)
	go func() {
		_, err := c.LoadMany(waiter, identity, MetadataStats, []uint32{42}, func(context.Context, []uint32) ([]*Relation, error) {
			t.Error("follower ran duplicate batch")
			return nil, nil
		})
		followerDone <- err
	}()
	<-waiter.entered
	cancel()
	if err := <-followerDone; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	select {
	case <-done:
		t.Fatal("follower canceled active batch leader")
	default:
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	other := identity
	other.EffectiveRoleOID++
	loads := 0
	got, err := c.LoadMany(context.Background(), other, MetadataStats, []uint32{42}, func(context.Context, []uint32) ([]*Relation, error) {
		loads++
		return []*Relation{catalogCacheRelation(42, "other role")}, nil
	})
	if err != nil || loads != 1 || got[0].Statistics[0].MostCommonValues[0] != "other role" {
		t.Fatal("batch cache crossed role identity")
	}
	old, ok := c.Get(MetadataCacheKey{Identity: identity, Level: MetadataStats, RelationOID: 42})
	if !ok || old.Statistics[0].MostCommonValues[0] != "owner" {
		t.Fatal("other role replaced original evidence")
	}
}

func TestMetadataCacheLoadManyRechecksMissesAfterLeaderCancellation(t *testing.T) {
	c := NewMetadataCache()
	t.Cleanup(c.Close)
	identity := PlanningIdentity{}
	oids := []uint32{42, 43}
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	defer cancelLeader()
	started := make(chan struct{})
	leaderDone := make(chan error, 1)
	go func() {
		_, err := c.LoadMany(leaderCtx, identity, MetadataStats, oids, func(ctx context.Context, _ []uint32) ([]*Relation, error) {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		})
		leaderDone <- err
	}()
	<-started

	waitCtx, cancelWait := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelWait()
	waiter := &cacheWaitingContext{Context: waitCtx, entered: make(chan struct{})}
	followerDone := make(chan error, 1)
	go func() {
		got, err := c.LoadMany(waiter, identity, MetadataStats, oids, func(_ context.Context, missing []uint32) ([]*Relation, error) {
			if !reflect.DeepEqual(missing, []uint32{43}) {
				t.Errorf("retry misses = %v, want [43]", missing)
			}
			return []*Relation{catalogCacheRelation(43, "loaded")}, nil
		})
		if err == nil && (len(got) != 2 || got[0].OID != 42 || got[1].OID != 43) {
			t.Errorf("retry result = %v, want cached OID 42 followed by loaded OID 43", got)
		}
		followerDone <- err
	}()
	select {
	case <-waiter.entered:
	case <-waitCtx.Done():
		t.Fatal("follower did not join the active batch")
	}
	c.Put(MetadataCacheKey{Identity: identity, Level: MetadataStats, RelationOID: 42}, catalogCacheRelation(42, "cached"))
	cancelLeader()
	if err := <-leaderDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader error = %v, want context cancellation", err)
	}
	if err := <-followerDone; err != nil {
		t.Fatal(err)
	}
}

func TestMetadataCachePartialCollectionKeepsHitStructureAndRetries(t *testing.T) {
	c := NewMetadataCache()
	t.Cleanup(c.Close)
	identity := PlanningIdentity{DatabaseOID: 5}
	c.Put(MetadataCacheKey{Identity: identity, Level: MetadataStats, RelationOID: 42}, catalogCacheRelation(42, "cached"))
	denied := &StatisticsPermissionError{OID: 43, Schema: "public", Relation: "fresh"}
	loads := 0
	loader := func(_ context.Context, missing []uint32) ([]*Relation, error) {
		loads++
		if !reflect.DeepEqual(missing, []uint32{43}) {
			t.Fatalf("misses=%v", missing)
		}
		if loads == 1 {
			return nil, &CollectionError{cause: denied, base: []*Relation{catalogCacheRelation(43, "fresh")}}
		}
		return []*Relation{catalogCacheRelation(43, "fresh")}, nil
	}
	got, err := c.LoadMany(context.Background(), identity, MetadataStats, []uint32{43, 42}, loader)
	var partial *CollectionError
	if got != nil || !errors.As(err, &partial) || !errors.Is(err, denied) {
		t.Fatalf("got=%v err=%v", got, err)
	}
	base := partial.BaseRelations()
	if len(base) != 2 || base[0].OID != 43 || base[1].OID != 42 {
		t.Fatalf("lost completed structure: %+v", base)
	}
	for _, r := range base {
		if len(r.Statistics) != 0 {
			t.Fatal("partial error carries statistics")
		}
	}
	base[0].Statistics = []ColumnStatistics{{Column: "mutated"}}
	if len(partial.BaseRelations()[0].Statistics) != 0 {
		t.Fatal("shared partial snapshot")
	}
	got, err = c.LoadMany(context.Background(), identity, MetadataStats, []uint32{43, 42}, loader)
	if err != nil || loads != 2 || len(got) != 2 || got[1].Statistics[0].NDistinct != 1000 {
		t.Fatalf("retry got=%v loads=%d err=%v", got, loads, err)
	}
}
