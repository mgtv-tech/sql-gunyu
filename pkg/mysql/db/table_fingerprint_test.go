package db

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/internal/analysisctx"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

func TestAppendTypedSampleValueDistinguishesAllScalarsAndRejectsUnsupported(t *testing.T) {
	cst := time.FixedZone("CST", 8*3600)
	scalars := []any{
		nil,
		[]byte(nil),
		[]byte{},
		[]byte("1"),
		"",
		"1",
		false,
		true,
		json.Number("1"),
		int(1),
		int8(1),
		int16(1),
		int32(1),
		int64(1),
		uint(1),
		uint8(1),
		uint16(1),
		uint32(1),
		uint64(1),
		float32(1),
		float64(1),
		time.Unix(1, 0).UTC(),
		time.Date(2026, 3, 14, 15, 9, 26, 123000000, cst),
		time.Date(2026, 3, 14, 15, 9, 26, 123000000, time.UTC),
	}

	seen := make(map[string]any, len(scalars))
	for _, value := range scalars {
		encoded, ok := AppendTypedSampleValue(nil, value)
		require.True(t, ok, "supported scalar %T(%v) must encode", value, value)
		if prev, dup := seen[string(encoded)]; dup {
			t.Fatalf("scalar values %T(%v) and %T(%v) share an encoding", prev, prev, value, value)
		}
		seen[string(encoded)] = value
	}

	// Verify boundary int/uint/float values encode cleanly.
	for _, boundary := range []any{
		int8(math.MinInt8), int16(math.MinInt16), int32(math.MinInt32), int64(math.MinInt64),
		uint8(math.MaxUint8), uint16(math.MaxUint16), uint32(math.MaxUint32), uint64(math.MaxUint64),
		float32(-0.125), float64(3.141592653589793), time.Time{},
	} {
		encoded, ok := AppendTypedSampleValue(nil, boundary)
		require.True(t, ok, "boundary value %T(%v) must encode", boundary, boundary)
		require.NotEmpty(t, encoded)
	}

	// Unsupported representations must fail cleanly with ok=false.
	for _, unsupported := range []any{
		struct{}{},
		map[string]any{"k": "v"},
		[]int{1, 2},
		time.Now(), // carries monotonic clock reading
	} {
		_, ok := AppendTypedSampleValue(nil, unsupported)
		require.False(t, ok, "unsupported value %T must return ok=false", unsupported)
	}
}

func TestPrecomputedSnapshotFingerprintMatchesComputeTableInfoFingerprint(t *testing.T) {
	cst := time.FixedZone("CST", 8*3600)
	ts := time.Date(2026, 4, 5, 6, 7, 8, 900000000, time.UTC)

	buildRichTableInfo := func() *TableInfo {
		cols := []*TableColumnMeta{
			{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: ColumnDataTypeInt, PrimaryKey: true},
			{Name: "city", NameL: "city", DataType: "varchar", ColumnType: "varchar(64)", DataTypeClass: ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_bin"},
			{Name: "payload", NameL: "payload", DataType: "varbinary", ColumnType: "varbinary(64)", DataTypeClass: ColumnDataTypeOther, IsNullable: true},
			{Name: "created_at", NameL: "created_at", DataType: "datetime", ColumnType: "datetime", DataTypeClass: ColumnDataTypeOther},
		}
		colMap := collections.NewMap[string, *TableColumnMeta]()
		for _, c := range cols {
			colMap.Set(c.NameL, c)
		}
		meta := &TableMeta{
			Schema:      "test",
			Name:        "users",
			Engine:      "InnoDB",
			Version:     10,
			Rows:        10000,
			DataLength:  1024 * 1024,
			IndexLength: 256 * 1024,
			UpdateTime:  ts,
			Columns:     cols,
			ColumnMap:   colMap,
			Partitions:  []*PartitionMeta{{Name: "p0", Method: "HASH", Expression: "id", OrdinalPosition: 1, Rows: 10000}},
		}
		stats := &TableStats{
			Database:              "test",
			Table:                 "users",
			MySQLVersion:          util.ParseVersion("8.0.46"),
			TotalRows:             10000,
			TotalPages:            64,
			RowsPerPage:           156,
			SamplingMethod:        "random",
			EqRangeIndexDiveLimit: 300,
			OptimizerSwitches:     DefaultOptimizerSwitches(),
			Columns: []*ColumnStats{
				{Name: "id", DistinctCount: 10000, MinValue: int64(1), MaxValue: int64(10000), AvgLength: 8},
				{Name: "city", DistinctCount: 50, NullCount: 2, AvgLength: 12.5},
			},
			Indexes: []*IndexStats{
				{Name: "PRIMARY", IsPrimary: true, IsUnique: true, Cardinality: 10000, PrefixCardinalities: []int64{10000}, IndexPages: 16, LeafPages: 15, TreeHeight: 2, KeyLength: 8, Selectivity: 1},
			},
			Histograms: map[string]*Histogram{
				"city": {
					ColumnName:         "city",
					HistogramType:      "singleton",
					DataType:           "varchar",
					CharsetName:        "utf8mb4",
					CollationName:      "utf8mb4_0900_bin",
					SamplingRate:       1,
					NullValuesFraction: 0.01,
					Buckets: []HistogramBucket{
						{BucketNumber: 1, LowerBound: "alpha", UpperBound: "alpha", Frequency: 0.5, DistinctCount: 1},
						{BucketNumber: 2, LowerBound: "beta", UpperBound: "beta", Frequency: 1.0, DistinctCount: 1},
					},
				},
			},
			PageSamples: []*PageSample{
				{
					PageNumber:  1,
					PageSource:  PageSampleSourceLogicalWindow,
					RecordCount: 2,
					ApproxBytes: 512,
					Rows: []map[string]any{
						{"id": int64(1), "city": "alpha", "payload": []byte{1, 2, 3}, "score": json.Number("12.5"), "created_at": ts},
						{"id": int64(2), "city": "beta", "payload": nil, "score": float64(99.25), "created_at": ts.In(cst)},
					},
				},
			},
		}
		stats.InitColumnsMap()
		info := NewTableInfo(meta)
		info.Stats = stats
		info.PageConfig = &PageConfig{
			PageSize: 16384, FillFactor: 0.9375, AvgRowLength: 100, DataLength: 1024 * 1024,
			TotalRows: 10000, UsableSpace: 15000, RowsPerPage: 150, EstimatedPages: 67,
		}
		return info
	}

	cache := NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)

	seed := buildRichTableInfo()
	seedFP, seedCacheable := ComputeTableInfoFingerprint(context.Background(), seed)
	require.True(t, seedCacheable)
	require.NotEmpty(t, seedFP)

	cache.SetTableInfo("test", "users", seed)
	key := cache.relationKey("test", "users")

	req := NewDBContextForRequestWithVersion(
		analysisctx.WithSharedSamples(context.Background()),
		nil, "test", cache.Canonicalizer(), cache, util.ParseVersion("8.0.46"),
	)
	borrowed, err := req.GetTableInfoForAnalysis("test", "users")
	require.NoError(t, err)

	preFP, preCacheable, ok := req.PrecomputedSnapshotFingerprint(key, borrowed)
	require.True(t, ok, "borrowed registered snapshot must expose precomputed fingerprint")
	require.True(t, preCacheable)
	require.Equal(t, seedFP, preFP, "precomputed fingerprint must match seed ComputeTableInfoFingerprint bit-for-bit")

	liveFP, liveCacheable := ComputeTableInfoFingerprint(context.Background(), borrowed)
	require.True(t, liveCacheable)
	require.Equal(t, liveFP, preFP, "precomputed fingerprint must match live ComputeTableInfoFingerprint on borrowed view")

	// Counterexample 1: writable copies must never expose precomputed cached fingerprints.
	ordinary := NewDBContextForRequestWithVersion(
		context.Background(), nil, "test", cache.Canonicalizer(), cache, util.ParseVersion("8.0.46"),
	)
	writable, err := ordinary.GetTableInfoWithSamples("test", "users")
	require.NoError(t, err)
	_, _, ok = ordinary.PrecomputedSnapshotFingerprint(key, writable)
	require.False(t, ok)
	_, _, ok = req.PrecomputedSnapshotFingerprint(key, writable)
	require.False(t, ok)

	// Counterexample 2: unsupported sample value with pre-set ApproxBytes caches
	// sample rows, but marks precomputed snapshotFP as cacheable=false.
	unsupportedSeed := buildRichTableInfo()
	unsupportedSeed.Stats.PageSamples[0].Rows[0]["opaque"] = struct{}{}
	cache.SetTableInfo("test", "opaque_users", unsupportedSeed)
	opaqueKey := cache.relationKey("test", "opaque_users")
	opaqueBorrowed, err := req.GetTableInfoForAnalysis("test", "opaque_users")
	require.NoError(t, err)
	preFP, preCacheable, ok = req.PrecomputedSnapshotFingerprint(opaqueKey, opaqueBorrowed)
	require.True(t, ok)
	require.False(t, preCacheable)
	require.Empty(t, preFP)
	liveFP, liveCacheable = ComputeTableInfoFingerprint(context.Background(), opaqueBorrowed)
	require.False(t, liveCacheable)
	require.Empty(t, liveFP)
}

func referenceSingleTableFingerprint(info *TableInfo) (string, bool) {
	if info == nil {
		return "nil", true
	}
	digest := sha256.New()
	var metaPart string
	if info.Meta != nil {
		metaPart = fmt.Sprintf("%d:%d:%d:%d:%d:%s:%d:%s",
			info.Meta.Version, info.Meta.Rows, info.Meta.DataLength, info.Meta.IndexLength,
			info.Meta.UpdateTime.UnixNano(), info.Meta.Engine, len(info.Meta.Partitions),
			columnBindingFingerprint(info.Meta))
	}
	var statsParts []string
	if info.Stats != nil {
		statsParts = append(statsParts, fmt.Sprintf("rows=%d:pages=%d:rpp=%d:samples=%d:method=%s",
			info.Stats.TotalRows, info.Stats.TotalPages, info.Stats.RowsPerPage,
			len(info.Stats.PageSamples), info.Stats.SamplingMethod))
		statsParts = append(statsParts, fmt.Sprintf("version=%v", info.Stats.MySQLVersion))
	}
	digest.Write([]byte(metaPart + ":" + strings.Join(statsParts, ",")))
	if info.Stats != nil {
		for _, sample := range info.Stats.PageSamples {
			if sample == nil {
				continue
			}
			pbuf := []byte(",p:")
			pbuf = strconv.AppendInt(pbuf, int64(sample.PageNumber), 10)
			pbuf = strconv.AppendInt(append(pbuf, ':'), int64(sample.PageSource), 10)
			pbuf = strconv.AppendInt(append(pbuf, ':'), int64(sample.RecordCount), 10)
			pbuf = strconv.AppendInt(append(pbuf, ':'), sample.ApproxBytes, 10)
			digest.Write(pbuf)
			for _, row := range sample.Rows {
				keys := make([]string, 0, len(row))
				for k := range row {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				rbuf := append([]byte(",r:"), binary.AppendUvarint(nil, uint64(len(keys)))...)
				for _, k := range keys {
					rbuf = appendSizedText(rbuf, k)
					var ok bool
					rbuf, ok = AppendTypedSampleValue(rbuf, row[k])
					if !ok {
						return "", false
					}
				}
				digest.Write(rbuf)
			}
		}
	}
	sum := digest.Sum(nil)
	return hex.EncodeToString(sum[:8]), true
}

func TestComputeTableInfoFingerprintHeterogeneousRowsCancellationAndAllocs(t *testing.T) {
	cst := time.FixedZone("CST", 8*3600)
	baseTime := time.Date(2026, 2, 3, 4, 5, 6, 789000000, time.UTC)

	rows := make([]map[string]any, 0, 620)
	rows = append(rows,
		map[string]any{"id": int64(1), "city": "alpha", "raw": []byte{1, 2, 3}, "created_at": baseTime},
		map[string]any{"created_at": baseTime.In(cst), "raw": []byte{}, "city": "beta", "id": int64(2)},
		map[string]any{"id": int64(3), "alt": "same_len_diff_key", "raw": []byte(nil), "created_at": baseTime},
		map[string]any{"id": int64(4)},
		map[string]any{},
		nil,
		map[string]any{"id": int32(5), "city": nil, "score": json.Number("99.50"), "age": uint16(30), "created_at": time.Time{}},
	)
	for i := 0; i < 610; i++ {
		rows = append(rows, map[string]any{
			"id":         int64(100 + i),
			"city":       fmt.Sprintf("city_%04d", i%32),
			"raw":        []byte{byte(i % 251), byte((i + 1) % 251)},
			"created_at": baseTime.Add(time.Duration(i) * time.Minute),
		})
	}

	info := &TableInfo{
		Meta: &TableMeta{Schema: "test", Name: "gc_users", Rows: 10000, Engine: "InnoDB"},
		Stats: &TableStats{
			Database:    "test",
			Table:       "gc_users",
			TotalRows:   10000,
			TotalPages:  100,
			RowsPerPage: 100,
			PageSamples: []*PageSample{
				{PageNumber: 1, RecordCount: len(rows), Rows: rows},
				nil,
				{PageNumber: 2, RecordCount: 2, Rows: []map[string]any{
					{"id": int64(9001), "extra": true},
					{"id": int64(9002), "extra": false},
				}},
			},
		},
	}

	want, wantOK := referenceSingleTableFingerprint(info)
	require.True(t, wantOK)
	got, gotOK := ComputeTableInfoFingerprint(context.Background(), info)
	require.True(t, gotOK)
	require.Equal(t, want, got)

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	got, gotOK = ComputeTableInfoFingerprint(canceledCtx, info)
	require.False(t, gotOK)
	require.Empty(t, got)

	// Guard against O(rows) allocations across homogeneous sampled rows.
	makeHomogeneous := func(rowCount int) *TableInfo {
		sampleRows := make([]map[string]any, rowCount)
		for i := 0; i < rowCount; i++ {
			sampleRows[i] = map[string]any{
				"id": int64(i), "value": "a,b=c", "missing": nil, "fraction": float32(1.25), "enabled": true,
			}
		}
		return &TableInfo{
			Stats: &TableStats{
				TotalRows:   int64(rowCount),
				TotalPages:  3,
				RowsPerPage: 32,
				PageSamples: []*PageSample{{PageNumber: 1, RecordCount: rowCount, ApproxBytes: 4096, Rows: sampleRows}},
			},
		}
	}
	small := makeHomogeneous(2)
	large := makeHomogeneous(512)
	smallAllocs := testing.AllocsPerRun(10, func() {
		_, _ = ComputeTableInfoFingerprint(context.Background(), small)
	})
	largeAllocs := testing.AllocsPerRun(10, func() {
		_, _ = ComputeTableInfoFingerprint(context.Background(), large)
	})
	require.LessOrEqual(t, largeAllocs, smallAllocs+16,
		"allocations must remain O(1) w.r.t. row count: 2 rows=%.0f, 512 rows=%.0f", smallAllocs, largeAllocs)
}
