package db

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func newSingleflightCache(t *testing.T) *TableInfoLayeredCache {
	t.Helper()
	cache := NewTableInfoLayeredCache(&TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 100,
	})
	require.NotNil(t, cache)
	t.Cleanup(cache.Close)
	return cache
}

func loadTableInfoForTest(
	cache *TableInfoLayeredCache,
	ctx context.Context,
	key relation.Key,
	detail tableInfoDetail,
	loader func() (*TableInfo, error),
) (*TableInfo, error) {
	info, _, err := cache.loadTableInfo(ctx, key, tableLoadOptions{
		detail: detail,
		loader: func(uint64) (*TableInfo, error) { return loader() },
	})
	return info, err
}

func waitOrTimeout(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestLoadTableInfoCoalescesSameKeyAndDetail(t *testing.T) {
	cache := newSingleflightCache(t)
	key := relation.MustCanonicalizer(1).Key("test", "users")

	var loads atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	loader := func() (*TableInfo, error) {
		loads.Add(1)
		close(started)
		<-release
		return buildTestTableInfoWithSamples(3), nil
	}

	const waiters = 8
	type result struct {
		info *TableInfo
		err  error
	}
	results := make(chan result, waiters)
	var startWG sync.WaitGroup
	startWG.Add(waiters)
	goAhead := make(chan struct{})
	for i := 0; i < waiters; i++ {
		go func() {
			startWG.Done()
			<-goAhead
			info, err := loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailSamples, loader)
			results <- result{info: info, err: err}
		}()
	}
	startWG.Wait()
	close(goAhead)
	waitOrTimeout(t, started, "loader start")
	close(release)

	seen := make([]*TableInfo, 0, waiters)
	for i := 0; i < waiters; i++ {
		select {
		case got := <-results:
			require.NoError(t, got.err)
			require.NotNil(t, got.info)
			require.NotNil(t, got.info.Stats)
			require.Equal(t, int64(1000), got.info.Stats.TotalRows)
			seen = append(seen, got.info)
		case <-time.After(2 * time.Second):
			t.Fatal("timed out collecting coalesced results")
		}
	}
	require.Equal(t, int32(1), loads.Load())
	for i := range seen {
		for j := i + 1; j < len(seen); j++ {
			require.NotSame(t, seen[i], seen[j])
			require.NotSame(t, seen[i].Stats, seen[j].Stats)
		}
		seen[i].Stats.TotalRows = 1
		seen[i].Stats.PageSamples = nil
	}
	cached, ok := cache.GetTableInfoByKey(key)
	require.True(t, ok)
	require.Equal(t, int64(1000), cached.Stats.TotalRows)
	require.NotEmpty(t, cached.Stats.PageSamples)
}

func TestLoadTableInfoCanceledFollowerDoesNotFailLeader(t *testing.T) {
	cache := newSingleflightCache(t)
	key := relation.MustCanonicalizer(1).Key("test", "users")

	started := make(chan struct{})
	release := make(chan struct{})
	var loads atomic.Int32
	loader := func() (*TableInfo, error) {
		loads.Add(1)
		close(started)
		<-release
		return buildTestTableInfoWithSamples(4), nil
	}

	type loadResult struct {
		info *TableInfo
		err  error
	}
	leaderDone := make(chan loadResult, 1)
	go func() {
		info, err := loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailSamples, loader)
		leaderDone <- loadResult{info: info, err: err}
	}()
	waitOrTimeout(t, started, "leader loader start")

	followerCtx, cancelFollower := context.WithCancel(context.Background())
	defer cancelFollower()
	var followerReady sync.WaitGroup
	followerReady.Add(1)
	followerGo := make(chan struct{})
	followerDone := make(chan error, 1)
	go func() {
		followerReady.Done()
		<-followerGo
		_, err := loadTableInfoForTest(cache, followerCtx, key, tableInfoDetailSamples, loader)
		followerDone <- err
	}()
	followerReady.Wait()
	close(followerGo)
	cancelFollower()

	select {
	case err := <-followerDone:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("canceled follower did not return immediately")
	}
	select {
	case got := <-leaderDone:
		t.Fatalf("leader returned before loader finished: info=%v err=%v", got.info, got.err)
	default:
	}
	require.Equal(t, int32(1), loads.Load())

	close(release)
	select {
	case got := <-leaderDone:
		require.NoError(t, got.err)
		require.NotNil(t, got.info)
		require.NotNil(t, got.info.Stats)
		require.NotEmpty(t, got.info.Stats.PageSamples)
	case <-time.After(2 * time.Second):
		t.Fatal("leader deadlocked after follower cancel")
	}
	require.Equal(t, int32(1), loads.Load())
}

func TestLoadTableInfoLeaderCancelDoesNotReturnBeforeLoaderExits(t *testing.T) {
	cache := newSingleflightCache(t)
	key := relation.MustCanonicalizer(1).Key("test", "users")

	started := make(chan struct{})
	release := make(chan struct{})
	var loaderExited atomic.Bool
	loader := func() (*TableInfo, error) {
		close(started)
		<-release
		loaderExited.Store(true)
		return buildTestTableInfoWithSamples(4), nil
	}

	type loadResult struct {
		info         *TableInfo
		err          error
		loaderExited bool
	}
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	defer cancelLeader()
	done := make(chan loadResult, 1)
	go func() {
		info, err := loadTableInfoForTest(cache, leaderCtx, key, tableInfoDetailSamples, loader)
		done <- loadResult{info: info, err: err, loaderExited: loaderExited.Load()}
	}()
	waitOrTimeout(t, started, "leader loader start")
	cancelLeader()

	select {
	case got := <-done:
		t.Fatalf("leader callback returned before loader exited (pinned connection would be released early): err=%v loaderExited=%v", got.err, got.loaderExited)
	case <-time.After(100 * time.Millisecond):
	}
	require.False(t, loaderExited.Load())

	close(release)
	select {
	case got := <-done:
		require.True(t, got.loaderExited, "leader must observe loader exit before returning")
		require.NoError(t, got.err)
		require.NotNil(t, got.info)
		require.NotNil(t, got.info.Stats)
		require.NotEmpty(t, got.info.Stats.PageSamples)
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not return after loader exited")
	}
}

func TestLoadTableInfoFailureIsNotCached(t *testing.T) {
	cache := newSingleflightCache(t)
	key := relation.MustCanonicalizer(1).Key("test", "users")
	loadErr := errors.New("catalog unavailable")

	var loads atomic.Int32
	_, err := loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailStats, func() (*TableInfo, error) {
		loads.Add(1)
		return nil, loadErr
	})
	require.ErrorIs(t, err, loadErr)
	require.Equal(t, int32(1), loads.Load())
	_, ok := cache.GetTableInfoByKey(key)
	require.False(t, ok)

	info, err := loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailStats, func() (*TableInfo, error) {
		loads.Add(1)
		ti := buildTestTableInfoWithSamples(2)
		ti.Stats.PageSamples = nil
		return ti, nil
	})
	require.NoError(t, err)
	require.NotNil(t, info)
	require.Equal(t, int32(2), loads.Load())
	cached, ok := cache.GetTableInfoByKey(key)
	require.True(t, ok)
	require.NotNil(t, cached.Stats)
}

func TestLoadTableInfoDoesNotReuseInsufficientDetail(t *testing.T) {
	cache := newSingleflightCache(t)
	key := relation.MustCanonicalizer(1).Key("test", "users")

	baseOnly := buildTestTableInfoWithSamples(1)
	baseOnly.Stats = nil
	baseOnly.Columns = []*TableColumnInfo{{Meta: &TableColumnMeta{Name: "id", NameL: "id"}}}
	require.True(t, tableInfoSatisfiesDetail(baseOnly, tableInfoDetailBase))
	require.False(t, tableInfoSatisfiesDetail(baseOnly, tableInfoDetailStats))
	require.False(t, tableInfoSatisfiesDetail(baseOnly, tableInfoDetailSamples))

	var loads atomic.Int32
	got, err := loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailBase, func() (*TableInfo, error) {
		loads.Add(1)
		return baseOnly, nil
	})
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, int32(1), loads.Load())

	statsOnly := buildTestTableInfoWithSamples(1)
	statsOnly.Stats.PageSamples = nil
	require.True(t, tableInfoSatisfiesDetail(statsOnly, tableInfoDetailStats))
	require.False(t, tableInfoSatisfiesDetail(statsOnly, tableInfoDetailSamples))
	got, err = loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailStats, func() (*TableInfo, error) {
		loads.Add(1)
		return statsOnly, nil
	})
	require.NoError(t, err)
	require.NotNil(t, got.Stats)
	require.Equal(t, int32(2), loads.Load())

	full := buildTestTableInfoWithSamples(5)
	got, err = loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailSamples, func() (*TableInfo, error) {
		loads.Add(1)
		return full, nil
	})
	require.NoError(t, err)
	require.NotEmpty(t, got.Stats.PageSamples)
	require.Equal(t, int32(3), loads.Load())

	got, err = loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailBase, func() (*TableInfo, error) {
		loads.Add(1)
		t.Fatal("base must reuse richer cached entry")
		return nil, nil
	})
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, int32(3), loads.Load())

	got, err = loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailStats, func() (*TableInfo, error) {
		loads.Add(1)
		t.Fatal("stats must reuse sampled cached entry")
		return nil, nil
	})
	require.NoError(t, err)
	require.NotNil(t, got.Stats)
	require.Equal(t, int32(3), loads.Load())
}

func TestLoadTableInfoDoesNotDowngradeSamplesWhenBaseFinishesLater(t *testing.T) {
	cache := newSingleflightCache(t)
	key := relation.MustCanonicalizer(1).Key("test", "users")

	samplesStarted, samplesRelease := make(chan struct{}), make(chan struct{})
	baseStarted, baseRelease := make(chan struct{}), make(chan struct{})
	sampled := buildTestTableInfoWithSamples(6)
	baseOnly := buildTestTableInfoWithSamples(1)
	baseOnly.Stats = nil
	baseOnly.Columns = []*TableColumnInfo{{Meta: &TableColumnMeta{Name: "id", NameL: "id"}}}
	require.True(t, tableInfoSatisfiesDetail(sampled, tableInfoDetailSamples))
	require.True(t, tableInfoSatisfiesDetail(baseOnly, tableInfoDetailBase))
	require.False(t, tableInfoSatisfiesDetail(baseOnly, tableInfoDetailSamples))

	type loadResult struct {
		info *TableInfo
		err  error
	}
	samplesDone := make(chan loadResult, 1)
	baseDone := make(chan loadResult, 1)
	go func() {
		info, err := loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailSamples, func() (*TableInfo, error) {
			close(samplesStarted)
			<-samplesRelease
			return sampled, nil
		})
		samplesDone <- loadResult{info: info, err: err}
	}()
	go func() {
		info, err := loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailBase, func() (*TableInfo, error) {
			close(baseStarted)
			<-baseRelease
			return baseOnly, nil
		})
		baseDone <- loadResult{info: info, err: err}
	}()
	waitOrTimeout(t, samplesStarted, "samples loader")
	waitOrTimeout(t, baseStarted, "base loader")
	close(samplesRelease)
	select {
	case got := <-samplesDone:
		require.NoError(t, got.err)
		require.NotEmpty(t, got.info.Stats.PageSamples)
	case <-time.After(2 * time.Second):
		t.Fatal("samples load timed out")
	}
	close(baseRelease)
	select {
	case got := <-baseDone:
		require.NoError(t, got.err)
		require.NotNil(t, got.info)
	case <-time.After(2 * time.Second):
		t.Fatal("base load timed out")
	}
	cached, ok := cache.GetTableInfoByKey(key)
	require.True(t, ok)
	require.NotNil(t, cached.Stats)
	require.NotEmpty(t, cached.Stats.PageSamples, "later base completion must not drop samples")
	require.Equal(t, int64(1000), cached.Stats.TotalRows)
}

func TestLoadTableInfoDoesNotDowngradeStatsWhenBaseFinishesLater(t *testing.T) {
	cache := newSingleflightCache(t)
	key := relation.MustCanonicalizer(1).Key("test", "orders")

	statsStarted, statsRelease := make(chan struct{}), make(chan struct{})
	baseStarted, baseRelease := make(chan struct{}), make(chan struct{})
	statsOnly := buildTestTableInfoWithSamples(3)
	statsOnly.Stats.PageSamples = nil
	baseOnly := buildTestTableInfoWithSamples(1)
	baseOnly.Stats = nil
	baseOnly.Columns = []*TableColumnInfo{{Meta: &TableColumnMeta{Name: "id", NameL: "id"}}}
	require.True(t, tableInfoSatisfiesDetail(statsOnly, tableInfoDetailStats))
	require.False(t, tableInfoSatisfiesDetail(statsOnly, tableInfoDetailSamples))
	require.True(t, tableInfoSatisfiesDetail(baseOnly, tableInfoDetailBase))
	require.False(t, tableInfoSatisfiesDetail(baseOnly, tableInfoDetailStats))

	type loadResult struct {
		info *TableInfo
		err  error
	}
	statsDone := make(chan loadResult, 1)
	baseDone := make(chan loadResult, 1)
	go func() {
		info, err := loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailStats, func() (*TableInfo, error) {
			close(statsStarted)
			<-statsRelease
			return statsOnly, nil
		})
		statsDone <- loadResult{info: info, err: err}
	}()
	go func() {
		info, err := loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailBase, func() (*TableInfo, error) {
			close(baseStarted)
			<-baseRelease
			return baseOnly, nil
		})
		baseDone <- loadResult{info: info, err: err}
	}()
	waitOrTimeout(t, statsStarted, "stats loader")
	waitOrTimeout(t, baseStarted, "base loader")
	close(statsRelease)
	select {
	case got := <-statsDone:
		require.NoError(t, got.err)
		require.NotNil(t, got.info.Stats)
		require.Equal(t, int64(1000), got.info.Stats.TotalRows)
	case <-time.After(2 * time.Second):
		t.Fatal("stats load timed out")
	}
	close(baseRelease)
	select {
	case got := <-baseDone:
		require.NoError(t, got.err)
	case <-time.After(2 * time.Second):
		t.Fatal("base load timed out")
	}
	cached, ok := cache.GetTableInfoByKey(key)
	require.True(t, ok)
	require.NotNil(t, cached.Stats, "later base completion must not drop stats")
	require.Equal(t, int64(1000), cached.Stats.TotalRows)
	require.Empty(t, cached.Stats.PageSamples)
}

func TestLoadTableInfoLeaderPanicUnblocksFollowerAndSubsequentLoads(t *testing.T) {
	t.Run("concurrent_follower_recovers_and_cleans_load_calls", func(t *testing.T) {
		cache := newSingleflightCache(t)
		key := relation.MustCanonicalizer(1).Key("test", "panic_follower")
		flightKey := key.Encode() + ":2" // tableInfoDetailSamples

		started := make(chan struct{})
		release := make(chan struct{})
		var followerLoads atomic.Int32

		leaderPanic := make(chan any, 1)
		go func() {
			defer func() {
				leaderPanic <- recover()
			}()
			_, _ = loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailSamples, func() (*TableInfo, error) {
				close(started)
				<-release
				panic("loader exploded")
			})
		}()
		waitOrTimeout(t, started, "leader loader start")

		type loadResult struct {
			info *TableInfo
			err  error
		}
		followerDone := make(chan loadResult, 1)
		go func() {
			info, err := loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailSamples, func() (*TableInfo, error) {
				followerLoads.Add(1)
				return buildTestTableInfoWithSamples(3), nil
			})
			followerDone <- loadResult{info: info, err: err}
		}()

		// Ensure follower has entered and is waiting on leader's flight.
		select {
		case got := <-followerDone:
			t.Fatalf("follower returned before leader exited: info=%v err=%v", got.info, got.err)
		case <-time.After(30 * time.Millisecond):
		}

		close(release)

		select {
		case p := <-leaderPanic:
			require.Equal(t, "loader exploded", p, "leader panic must propagate to caller")
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for leader panic")
		}

		select {
		case got := <-followerDone:
			require.NoError(t, got.err)
			require.NotNil(t, got.info)
			require.NotNil(t, got.info.Stats)
			require.NotEmpty(t, got.info.Stats.PageSamples)
		case <-time.After(2 * time.Second):
			t.Fatal("follower deadlocked waiting on panicked leader's call.done")
		}
		require.Equal(t, int32(1), followerLoads.Load())

		cache.loadMu.Lock()
		_, leaked := cache.loadCalls[flightKey]
		cache.loadMu.Unlock()
		require.False(t, leaked, "loadCalls entry must be cleaned up after leader panic")
	})

	t.Run("subsequent_caller_not_blocked_after_leader_panic", func(t *testing.T) {
		cache := newSingleflightCache(t)
		key := relation.MustCanonicalizer(1).Key("test", "panic_subsequent")

		var panicked any
		func() {
			defer func() { panicked = recover() }()
			_, _ = loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailStats, func() (*TableInfo, error) {
				panic("boom")
			})
		}()
		require.Equal(t, "boom", panicked)

		type loadResult struct {
			info *TableInfo
			err  error
		}
		nextDone := make(chan loadResult, 1)
		go func() {
			ti := buildTestTableInfoWithSamples(1)
			ti.Stats.PageSamples = nil
			info, err := loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailStats, func() (*TableInfo, error) {
				return ti, nil
			})
			nextDone <- loadResult{info: info, err: err}
		}()

		select {
		case got := <-nextDone:
			require.NoError(t, got.err)
			require.NotNil(t, got.info)
			require.NotNil(t, got.info.Stats)
		case <-time.After(2 * time.Second):
			t.Fatal("subsequent load deadlocked on stale loadCalls entry after leader panic")
		}
	})

	t.Run("canceled_follower_returns_ctx_err_not_nil_pair", func(t *testing.T) {
		cache := newSingleflightCache(t)
		key := relation.MustCanonicalizer(1).Key("test", "panic_canceled_follower")

		started := make(chan struct{})
		release := make(chan struct{})
		leaderPanic := make(chan any, 1)
		go func() {
			defer func() { leaderPanic <- recover() }()
			_, _ = loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailStats, func() (*TableInfo, error) {
				close(started)
				<-release
				panic("leader panic")
			})
		}()
		waitOrTimeout(t, started, "leader start")

		followerCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		followerDone := make(chan error, 1)
		go func() {
			info, err := loadTableInfoForTest(cache, followerCtx, key, tableInfoDetailStats, func() (*TableInfo, error) {
				t.Error("canceled follower must not invoke loader after leader panic")
				return nil, nil
			})
			if err == nil && info == nil {
				followerDone <- errors.New("unexpected (nil, nil) result")
				return
			}
			followerDone <- err
		}()
		time.Sleep(20 * time.Millisecond)

		cancel()
		close(release)

		select {
		case p := <-leaderPanic:
			require.Equal(t, "leader panic", p)
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for leader panic")
		}
		select {
		case err := <-followerDone:
			require.ErrorIs(t, err, context.Canceled)
		case <-time.After(2 * time.Second):
			t.Fatal("canceled follower deadlocked")
		}
	})

	t.Run("invalidated_panicking_leader_does_not_clobber_newer_flight", func(t *testing.T) {
		cache := newSingleflightCache(t)
		key := relation.MustCanonicalizer(1).Key("test", "panic_invalidate_variant")

		leader1Started := make(chan struct{})
		leader1Release := make(chan struct{})
		leader1Panic := make(chan any, 1)
		go func() {
			defer func() { leader1Panic <- recover() }()
			_, _ = loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailSamples, func() (*TableInfo, error) {
				close(leader1Started)
				<-leader1Release
				panic("stale leader panic")
			})
		}()
		waitOrTimeout(t, leader1Started, "leader1 start")

		// Invalidate removes leader1 from loadCalls and advances generation.
		cache.InvalidateRelation(key)

		leader2Started := make(chan struct{})
		leader2Release := make(chan struct{})
		var leader2Loads atomic.Int32
		type loadResult struct {
			info *TableInfo
			err  error
		}
		leader2Done := make(chan loadResult, 1)
		go func() {
			info, err := loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailSamples, func() (*TableInfo, error) {
				leader2Loads.Add(1)
				close(leader2Started)
				<-leader2Release
				return buildTestTableInfoWithSamples(5), nil
			})
			leader2Done <- loadResult{info: info, err: err}
		}()
		waitOrTimeout(t, leader2Started, "leader2 start")

		// Release panicking leader1 while leader2 is still active.
		close(leader1Release)
		select {
		case p := <-leader1Panic:
			require.Equal(t, "stale leader panic", p)
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for leader1 panic")
		}

		// A follower arriving now must still coalesce onto leader2 (leader1 must not delete leader2's entry).
		followerDone := make(chan loadResult, 1)
		go func() {
			info, err := loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailSamples, func() (*TableInfo, error) {
				leader2Loads.Add(1)
				return buildTestTableInfoWithSamples(1), nil
			})
			followerDone <- loadResult{info: info, err: err}
		}()
		time.Sleep(20 * time.Millisecond)

		close(leader2Release)
		select {
		case got := <-leader2Done:
			require.NoError(t, got.err)
			require.NotNil(t, got.info)
		case <-time.After(2 * time.Second):
			t.Fatal("leader2 timed out")
		}
		select {
		case got := <-followerDone:
			require.NoError(t, got.err)
			require.NotNil(t, got.info)
			require.Len(t, got.info.Stats.PageSamples, 1)
			require.Equal(t, 5, got.info.Stats.PageSamples[0].RecordCount)
		case <-time.After(2 * time.Second):
			t.Fatal("follower timed out")
		}
		require.Equal(t, int32(1), leader2Loads.Load(), "leader1 panic must not evict leader2's flight entry")
	})
}

func TestTableInfoLayeredCache_SetTableInfoAdvancesGenerationAndEvictsInFlight(t *testing.T) {
	t.Run("stale_inflight_loader_does_not_overwrite_explicit_set", func(t *testing.T) {
		cache := newSingleflightCache(t)
		key := relation.MustCanonicalizer(1).Key("test", "set_gen_users")

		initialGen := cache.tableGeneration(key.Encode())
		leaderStarted := make(chan struct{})
		leaderRelease := make(chan struct{})
		leaderDone := make(chan struct{})

		go func() {
			defer close(leaderDone)
			_, err := loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailSamples, func() (*TableInfo, error) {
				close(leaderStarted)
				<-leaderRelease
				stale := buildTestTableInfoWithSamples(11)
				stale.Meta.Rows = 11000
				stale.Stats.TotalRows = 11000
				return stale, nil
			})
			require.NoError(t, err)
		}()
		waitOrTimeout(t, leaderStarted, "leader start")

		fresh := buildTestTableInfoWithSamples(77)
		fresh.Meta.Rows = 77000
		fresh.Stats.TotalRows = 77000
		cache.SetTableInfoByKey(key, fresh)

		require.Greater(t, cache.tableGeneration(key.Encode()), initialGen,
			"SetTableInfoByKey must advance table generation")

		// While the stale leader is still in flight, a new caller must not coalesce
		// onto it and must immediately observe the explicitly set entry.
		var followerLoads atomic.Int32
		type loadResult struct {
			info *TableInfo
			err  error
		}
		followerDone := make(chan loadResult, 1)
		go func() {
			info, err := loadTableInfoForTest(cache, context.Background(), key, tableInfoDetailSamples, func() (*TableInfo, error) {
				followerLoads.Add(1)
				return buildTestTableInfoWithSamples(99), nil
			})
			followerDone <- loadResult{info: info, err: err}
		}()

		select {
		case got := <-followerDone:
			require.NoError(t, got.err)
			require.NotNil(t, got.info)
			require.Equal(t, int64(77000), got.info.Stats.TotalRows)
			require.Len(t, got.info.Stats.PageSamples, 1)
			require.Equal(t, 77, got.info.Stats.PageSamples[0].RecordCount)
		case <-time.After(2 * time.Second):
			t.Fatal("follower blocked on stale in-flight load after SetTableInfoByKey")
		}
		require.Equal(t, int32(0), followerLoads.Load(), "follower should read explicitly set value from cache without invoking loader")

		// Release the stale leader and verify it cannot overwrite the explicit value.
		close(leaderRelease)
		waitOrTimeout(t, leaderDone, "stale leader completion")

		cached, ok := cache.GetTableInfoByKey(key)
		require.True(t, ok)
		require.NotNil(t, cached)
		require.Equal(t, int64(77000), cached.Meta.Rows)
		require.Equal(t, int64(77000), cached.Stats.TotalRows)
		require.Len(t, cached.Stats.PageSamples, 1)
		require.Equal(t, 77, cached.Stats.PageSamples[0].RecordCount)
	})

	t.Run("nil_set_and_other_table_set_do_not_disturb_target_generation_or_flight", func(t *testing.T) {
		cache := newSingleflightCache(t)
		canon := relation.MustCanonicalizer(1)
		keyA := canon.Key("test", "set_iso_a")
		keyB := canon.Key("test", "set_iso_b")

		genA := cache.tableGeneration(keyA.Encode())
		leaderStarted := make(chan struct{})
		leaderRelease := make(chan struct{})
		leaderDone := make(chan struct{})

		go func() {
			defer close(leaderDone)
			_, err := loadTableInfoForTest(cache, context.Background(), keyA, tableInfoDetailSamples, func() (*TableInfo, error) {
				close(leaderStarted)
				<-leaderRelease
				loaded := buildTestTableInfoWithSamples(33)
				loaded.Meta.Rows = 33000
				loaded.Stats.TotalRows = 33000
				return loaded, nil
			})
			require.NoError(t, err)
		}()
		waitOrTimeout(t, leaderStarted, "leaderA start")

		// Nil write is a no-op; writing an unrelated table must not invalidate keyA.
		cache.SetTableInfoByKey(keyA, nil)
		cache.SetTableInfoByKey(keyB, buildTestTableInfoWithSamples(5))
		require.Equal(t, genA, cache.tableGeneration(keyA.Encode()))

		close(leaderRelease)
		waitOrTimeout(t, leaderDone, "leaderA completion")

		cachedA, ok := cache.GetTableInfoByKey(keyA)
		require.True(t, ok)
		require.Equal(t, int64(33000), cachedA.Stats.TotalRows)
		require.Len(t, cachedA.Stats.PageSamples, 1)
		require.Equal(t, 33, cachedA.Stats.PageSamples[0].RecordCount)
	})
}
