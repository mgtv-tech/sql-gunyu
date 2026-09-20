package db

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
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
			info, err := cache.loadTableInfo(context.Background(), key, tableInfoDetailSamples, loader)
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
		info, err := cache.loadTableInfo(context.Background(), key, tableInfoDetailSamples, loader)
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
		_, err := cache.loadTableInfo(followerCtx, key, tableInfoDetailSamples, loader)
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
		info, err := cache.loadTableInfo(leaderCtx, key, tableInfoDetailSamples, loader)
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
	_, err := cache.loadTableInfo(context.Background(), key, tableInfoDetailStats, func() (*TableInfo, error) {
		loads.Add(1)
		return nil, loadErr
	})
	require.ErrorIs(t, err, loadErr)
	require.Equal(t, int32(1), loads.Load())
	_, ok := cache.GetTableInfoByKey(key)
	require.False(t, ok)

	info, err := cache.loadTableInfo(context.Background(), key, tableInfoDetailStats, func() (*TableInfo, error) {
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
	got, err := cache.loadTableInfo(context.Background(), key, tableInfoDetailBase, func() (*TableInfo, error) {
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
	got, err = cache.loadTableInfo(context.Background(), key, tableInfoDetailStats, func() (*TableInfo, error) {
		loads.Add(1)
		return statsOnly, nil
	})
	require.NoError(t, err)
	require.NotNil(t, got.Stats)
	require.Equal(t, int32(2), loads.Load())

	full := buildTestTableInfoWithSamples(5)
	got, err = cache.loadTableInfo(context.Background(), key, tableInfoDetailSamples, func() (*TableInfo, error) {
		loads.Add(1)
		return full, nil
	})
	require.NoError(t, err)
	require.NotEmpty(t, got.Stats.PageSamples)
	require.Equal(t, int32(3), loads.Load())

	got, err = cache.loadTableInfo(context.Background(), key, tableInfoDetailBase, func() (*TableInfo, error) {
		loads.Add(1)
		t.Fatal("base must reuse richer cached entry")
		return nil, nil
	})
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, int32(3), loads.Load())

	got, err = cache.loadTableInfo(context.Background(), key, tableInfoDetailStats, func() (*TableInfo, error) {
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
		info, err := cache.loadTableInfo(context.Background(), key, tableInfoDetailSamples, func() (*TableInfo, error) {
			close(samplesStarted)
			<-samplesRelease
			return sampled, nil
		})
		samplesDone <- loadResult{info: info, err: err}
	}()
	go func() {
		info, err := cache.loadTableInfo(context.Background(), key, tableInfoDetailBase, func() (*TableInfo, error) {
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
		info, err := cache.loadTableInfo(context.Background(), key, tableInfoDetailStats, func() (*TableInfo, error) {
			close(statsStarted)
			<-statsRelease
			return statsOnly, nil
		})
		statsDone <- loadResult{info: info, err: err}
	}()
	go func() {
		info, err := cache.loadTableInfo(context.Background(), key, tableInfoDetailBase, func() (*TableInfo, error) {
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
