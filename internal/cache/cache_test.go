package cache

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestCacheLRUAndExpiry(t *testing.T) {
	now := time.Unix(1000, 0)
	c := New[int](Config[int]{MaxEntries: 2, TTL: time.Minute})
	c.Set("a", 1, now)
	c.Set("b", 2, now)
	if value, ok := c.Get("a", now); !ok || value != 1 {
		t.Fatalf("get a = %d, %v", value, ok)
	}
	c.Set("c", 3, now)
	if _, ok := c.Get("b", now); ok {
		t.Fatal("read did not promote a ahead of b")
	}
	c.Set("a", 4, now.Add(30*time.Second))
	if value, ok := c.Get("a", now.Add(time.Minute)); !ok || value != 4 {
		t.Fatalf("update did not replace value and renew TTL: %d, %v", value, ok)
	}
	// Preserve the existing strict After boundary and fixed expiry on reads.
	if _, ok := c.Get("c", now.Add(time.Minute)); !ok {
		t.Fatal("entry expired at its exact expiry boundary")
	}
	if _, ok := c.Get("c", now.Add(time.Minute+time.Nanosecond)); ok {
		t.Fatal("read extended entry TTL")
	}
	stats := c.Stats()
	if stats.Entries != 1 || stats.Hits != 3 || stats.Misses != 2 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}

func TestCacheCapacityAndWeight(t *testing.T) {
	now := time.Unix(1000, 0)
	for _, capacity := range []int{-1, 0} {
		c := New[int](Config[int]{MaxEntries: capacity, TTL: time.Hour})
		c.Set("a", 1, now)
		if _, ok := c.Get("a", now); ok || c.Stats().Entries != 0 {
			t.Fatalf("capacity %d did not disable caching", capacity)
		}
	}
	c := New[int](Config[int]{MaxEntries: 4, MaxBytes: 5, TTL: time.Hour, Weight: func(v int) int64 { return int64(v) }})
	c.Set("a", 2, now)
	c.Set("b", 3, now)
	c.Set("a", 4, now)
	if _, ok := c.Get("b", now); ok {
		t.Fatal("weight update did not evict least recently used entry")
	}
	if stats := c.Stats(); stats.Entries != 1 || stats.UsedBytes != 4 {
		t.Fatalf("incorrect replacement accounting: %+v", stats)
	}
	if retained := c.Set("huge", 6, now); retained {
		t.Fatal("oversized entry should not be retained")
	}
	if stats := c.Stats(); stats.Entries != 1 || stats.UsedBytes != 4 {
		t.Fatalf("oversized entry evicted healthy cache entries: %+v", stats)
	}
	if value, ok := c.Get("a", now); !ok || value != 4 {
		t.Fatalf("healthy entry lost after oversized set: %d, %v", value, ok)
	}
	if _, ok := c.Get("huge", now); ok {
		t.Fatal("oversized entry should not be present")
	}
	// Updating an existing key with an oversized value removes its stale entry
	// without evicting unrelated healthy keys.
	c.Clear()
	c.Set("keep", 2, now)
	c.Set("grow", 2, now)
	if retained := c.Set("grow", 6, now); retained {
		t.Fatal("oversized update should not be retained")
	}
	if _, ok := c.Get("grow", now); ok {
		t.Fatal("stale value remained after oversized update")
	}
	if value, ok := c.Get("keep", now); !ok || value != 2 {
		t.Fatalf("unrelated healthy entry lost after oversized update: %d, %v", value, ok)
	}
	c.Clear()
	c.Set("a", 2, now)
	c.Delete("a")
	c.Delete("missing")
	if stats := c.Stats(); stats.Entries != 0 || stats.UsedBytes != 0 {
		t.Fatalf("delete did not release weight: %+v", stats)
	}
	c.Set("a", 2, now)
	c.Clear()
	if stats := c.Stats(); stats.Entries != 0 || stats.UsedBytes != 0 {
		t.Fatalf("clear did not release weight: %+v", stats)
	}
}

func TestCachePruningPolicy(t *testing.T) {
	now := time.Unix(1000, 0)
	for _, prune := range []bool{false, true} {
		c := New[int](Config[int]{MaxEntries: 4, TTL: time.Second, PruneOnSet: prune})
		c.Set("old", 1, now)
		c.Set("new", 2, now.Add(2*time.Second))
		want := 2
		if prune {
			want = 1
		}
		if got := c.Stats().Entries; got != want {
			t.Fatalf("PruneOnSet=%v: entries=%d, want %d", prune, got, want)
		}
		c.PruneExpired(now.Add(2 * time.Second))
		if got := c.Stats().Entries; got != 1 {
			t.Fatalf("explicit prune: entries=%d, want 1", got)
		}
	}
	for _, ttl := range []time.Duration{0, -time.Second} {
		c := New[int](Config[int]{MaxEntries: 1, TTL: ttl})
		c.Set("a", 1, now)
		if _, ok := c.Get("a", now.Add(time.Nanosecond)); ok {
			t.Fatalf("TTL %s was replaced with a default", ttl)
		}
	}
}

func TestCacheSnapshotRestore(t *testing.T) {
	now := time.Unix(1000, 0)
	c := New[int](Config[int]{MaxEntries: 3, TTL: time.Minute})
	c.Set("expired", 0, now.Add(-2*time.Minute))
	c.Set("a", 1, now)
	c.Set("b", 2, now)
	c.Get("a", now)
	snapshot := c.Snapshot(now)
	if len(snapshot.Entries) != 2 || snapshot.Entries[0].Key != "a" || snapshot.Entries[1].Key != "b" {
		t.Fatalf("snapshot lost live MRU order: %+v", snapshot)
	}
	if c.Stats().Entries != 3 {
		t.Fatal("snapshot unexpectedly pruned storage")
	}
	if !snapshot.Entries[0].ExpiresAt.Equal(now.Add(time.Minute)) {
		t.Fatal("snapshot changed expiry")
	}
	restored := New[int](Config[int]{MaxEntries: 2, TTL: time.Hour})
	restored.Restore(snapshot.Entries, now.Add(30*time.Second))
	restored.Set("c", 3, now)
	if _, ok := restored.Get("b", now); ok {
		t.Fatal("restore lost recency order")
	}
	if _, ok := restored.Get("a", now.Add(time.Minute+time.Nanosecond)); ok {
		t.Fatal("restore extended absolute expiry")
	}
	// Snapshot entry metadata is independent from the cache's linked list.
	snapshot.Entries[0].Key = "changed"
	if _, ok := c.Get("a", now); !ok {
		t.Fatal("snapshot mutation changed storage")
	}
}

func TestCacheRevisionTracksContentChanges(t *testing.T) {
	now := time.Unix(1000, 0)
	c := New[int](Config[int]{MaxEntries: 2, TTL: time.Second})
	c.Set("a", 1, now)
	revision := c.Stats().Revision
	c.Get("a", now)
	c.Get("missing", now)
	c.Snapshot(now)
	c.Delete("missing")
	if c.Stats().Revision != revision {
		t.Fatal("read-only operations marked content changed")
	}
	c.Get("a", now.Add(2*time.Second))
	if c.Stats().Revision <= revision {
		t.Fatal("expired read did not mark content changed")
	}
	c.Set("b", 2, now)
	revision = c.Stats().Revision
	before := c.Stats()
	clearedRevision := c.Clear()
	after := c.Stats()
	if clearedRevision != after.Revision || after.Revision <= revision || after.Hits != before.Hits || after.Misses != before.Misses {
		t.Fatalf("clear must track content and retain counters: before=%+v, after=%+v", before, after)
	}
	c.Set("later", 3, now)
	if c.Stats().Revision <= clearedRevision {
		t.Fatal("write after clear must remain a newer revision")
	}
}

func TestCacheSnapshotRevisionDoesNotIncludeLaterWrites(t *testing.T) {
	now := time.Unix(1000, 0)
	c := New[int](Config[int]{MaxEntries: 2, TTL: time.Minute})
	c.Set("a", 1, now)
	snapshot := c.Snapshot(now)
	c.Set("a", 2, now)
	if snapshot.Entries[0].Value != 1 || c.Stats().Revision <= snapshot.Revision {
		t.Fatal("a writer after the snapshot must remain unpersisted")
	}
}

func TestCacheRestoreFiltersEntriesAndAppliesCapacity(t *testing.T) {
	now := time.Unix(1000, 0)
	entries := []Entry[int]{
		{Key: "expired", Value: 0, ExpiresAt: now.Add(-time.Second)},
		{Key: "", Value: 0, ExpiresAt: now.Add(time.Hour)},
		{Key: "a", Value: 1, ExpiresAt: now.Add(time.Minute)},
		{Key: "b", Value: 2, ExpiresAt: now.Add(time.Minute)},
		{Key: "a", Value: 3, ExpiresAt: now.Add(time.Hour)},
		{Key: "oldest", Value: 4, ExpiresAt: now.Add(time.Minute)},
	}
	c := New[int](Config[int]{MaxEntries: 2, TTL: time.Hour})
	c.Set("replaced", 5, now)
	c.Restore(entries, now)
	snapshot := c.Snapshot(now)
	if len(snapshot.Entries) != 2 || snapshot.Entries[0] != entries[2] || snapshot.Entries[1] != entries[3] {
		t.Fatalf("restore must retain newest valid entries and first duplicate: %+v", snapshot)
	}
	if stats := c.Stats(); stats.Hits != 0 || stats.Misses != 0 || stats.Entries != 2 {
		t.Fatalf("restore changed counters or exceeded capacity: %+v", stats)
	}
}

func TestCacheConcurrentOperations(t *testing.T) {
	now := time.Unix(1000, 0)
	c := New[int](Config[int]{MaxEntries: 16, MaxBytes: 16, TTL: time.Minute, Weight: func(int) int64 { return 1 }})
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				key := fmt.Sprintf("%d/%d", worker, i%4)
				c.Set(key, i, now)
				c.Get(key, now)
				c.Snapshot(now)
				c.Delete(key)
				c.PruneExpired(now)
				if i%20 == 0 {
					c.Clear()
				}
			}
		}(worker)
	}
	wg.Wait()
	if stats := c.Stats(); stats.Entries > 16 || stats.UsedBytes != int64(stats.Entries) {
		t.Fatalf("concurrent accounting exceeded capacity: %+v", stats)
	}
}

func TestCacheSetPreserveExpiryDoesNotExtendOrResurrect(t *testing.T) {
	t0 := time.Unix(1000, 0)
	c := New[int](Config[int]{MaxEntries: 4, TTL: 10 * time.Second})
	if !c.Set("k", 1, t0) {
		t.Fatal("Set should report stored=true")
	}

	// Updating at t0+6s must keep expiry at t0+10s, not extend to t0+16s.
	exp, stored := c.SetPreserveExpiry("k", 2, t0.Add(6*time.Second))
	if !stored || !exp.Equal(t0.Add(10*time.Second)) {
		t.Fatalf("expected preserved expiry %v and stored=true, got (%v, %t)", t0.Add(10*time.Second), exp, stored)
	}
	got, ok := c.Get("k", t0.Add(9*time.Second))
	if !ok || got != 2 {
		t.Fatalf("expected updated value 2 before original expiry, got (%d, %t)", got, ok)
	}

	// Calling SetPreserveExpiry after expiry must remove the expired entry and
	// must NOT resurrect it with a fresh TTL.
	exp, stored = c.SetPreserveExpiry("k", 3, t0.Add(12*time.Second))
	if stored || !exp.IsZero() {
		t.Fatalf("SetPreserveExpiry must not resurrect an expired entry: got (%v, %t)", exp, stored)
	}
	if _, ok := c.Get("k", t0.Add(12*time.Second)); ok {
		t.Fatal("expired entry was resurrected by SetPreserveExpiry")
	}
	if c.Stats().Entries != 0 {
		t.Fatalf("expected expired entry to be removed, got entries=%d", c.Stats().Entries)
	}

	// Calling SetPreserveExpiry on a missing or deleted key must not insert it.
	if _, stored := c.SetPreserveExpiry("missing", 4, t0); stored {
		t.Fatal("SetPreserveExpiry must not insert a missing key")
	}
	if _, ok := c.Get("missing", t0); ok {
		t.Fatal("missing key was inserted by SetPreserveExpiry")
	}
}

func TestCacheSetWithExpiryAndPeekEntry(t *testing.T) {
	t0 := time.Unix(1000, 0)
	c := New[int](Config[int]{
		MaxEntries: 4,
		MaxBytes:   5,
		TTL:        time.Minute,
		Weight:     func(v int) int64 { return int64(v) },
	})

	// Explicit expiry in the past is rejected.
	if c.SetWithExpiry("past", 1, t0, t0.Add(-time.Second)) {
		t.Fatal("SetWithExpiry must reject already-expired timestamp")
	}
	if c.SetWithExpiry("zero", 1, t0, time.Time{}) {
		t.Fatal("SetWithExpiry must reject zero expiry")
	}
	// Oversized entry is evicted and reports stored=false.
	if c.SetWithExpiry("huge", 6, t0, t0.Add(5*time.Second)) {
		t.Fatal("SetWithExpiry must report false when oversized entry is evicted")
	}
	// Normal explicit expiry succeeds and PeekEntry observes it without mutating stats.
	exp := t0.Add(5 * time.Second)
	if !c.SetWithExpiry("k", 2, t0, exp) {
		t.Fatal("SetWithExpiry should store valid entry")
	}
	before := c.Stats()
	entry, ok := c.PeekEntry("k", t0.Add(4*time.Second))
	if !ok || entry.Value != 2 || !entry.ExpiresAt.Equal(exp) {
		t.Fatalf("PeekEntry unexpected result: (%+v, %t)", entry, ok)
	}
	if after := c.Stats(); after != before {
		t.Fatalf("PeekEntry mutated stats: before=%+v after=%+v", before, after)
	}
	if _, ok := c.PeekEntry("k", t0.Add(6*time.Second)); ok {
		t.Fatal("PeekEntry must not return expired entry")
	}
}

func TestCacheWeightRunsOutsideLockAndPanicDoesNotDeadlock(t *testing.T) {
	now := time.Unix(1000, 0)
	weightEntered := make(chan struct{})
	releaseWeight := make(chan struct{})
	var blockOn int = 999
	var panicOn int = -999

	c := New[int](Config[int]{
		MaxEntries: 4,
		MaxBytes:   100,
		TTL:        time.Minute,
		Weight: func(v int) int64 {
			if v == blockOn {
				close(weightEntered)
				<-releaseWeight
				return 10
			}
			if v == panicOn {
				panic("weight boom")
			}
			return int64(v)
		},
	})
	if !c.Set("small", 5, now) {
		t.Fatal("failed to seed small key")
	}

	writeDone := make(chan bool, 1)
	go func() {
		writeDone <- c.SetWithExpiry("large", blockOn, now, now.Add(time.Minute))
	}()

	<-weightEntered
	// Reads of unrelated keys must not be blocked while Weight executes.
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		if got, ok := c.Get("small", now); !ok || got != 5 {
			t.Errorf("concurrent Get during Weight = (%d, %t), want (5, true)", got, ok)
		}
		if stats := c.Stats(); stats.Entries != 1 {
			t.Errorf("concurrent Stats during Weight = %+v", stats)
		}
	}()
	select {
	case <-readDone:
	case <-time.After(2 * time.Second):
		close(releaseWeight)
		t.Fatal("concurrent Get/Stats blocked while Weight executed")
	}
	close(releaseWeight)
	if !<-writeDone {
		t.Fatal("SetWithExpiry should succeed after Weight returns")
	}

	// A panicking Weight must not deadlock the cache or mutate existing entries.
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("expected panic from Weight")
			}
		}()
		c.Set("small", panicOn, now)
	}()
	if got, ok := c.Get("small", now); !ok || got != 5 {
		t.Fatalf("after Weight panic, small = (%d, %t), want (5, true)", got, ok)
	}
}

func TestCacheSetWithExpiryAndWeight(t *testing.T) {
	t0 := time.Unix(1000, 0)
	weightCalls := 0
	c := New[int](Config[int]{
		MaxEntries: 4,
		MaxBytes:   10,
		TTL:        time.Minute,
		Weight: func(v int) int64 {
			weightCalls++
			return int64(v)
		},
	})
	if !c.SetWithExpiryAndWeight("a", 1, 6, t0, t0.Add(time.Minute)) {
		t.Fatal("expected entry a to be stored")
	}
	if weightCalls != 0 {
		t.Fatalf("SetWithExpiryAndWeight must not invoke Weight callback, got %d calls", weightCalls)
	}
	if !c.SetWithExpiryAndWeight("b", 2, 6, t0, t0.Add(time.Minute)) {
		t.Fatal("expected entry b to be stored")
	}
	if _, ok := c.Get("a", t0); ok {
		t.Fatal("expected entry a to be evicted by MaxBytes budget")
	}
	if c.SetWithExpiryAndWeight("huge", 3, 11, t0, t0.Add(time.Minute)) {
		t.Fatal("oversized precomputed weight must be rejected")
	}
	if got, ok := c.Get("b", t0); !ok || got != 2 {
		t.Fatalf("healthy entry b should remain after oversized rejection: (%d, %t)", got, ok)
	}
	// Negative precomputed weight is clamped to 0.
	if !c.SetWithExpiryAndWeight("neg", 4, -5, t0, t0.Add(time.Minute)) {
		t.Fatal("expected entry neg to be stored with clamped weight 0")
	}
	if stats := c.Stats(); stats.UsedBytes != 6 {
		t.Fatalf("UsedBytes = %d, want 6", stats.UsedBytes)
	}
}
