package cost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func fingerprintSampleTable(rowCount int) (map[relation.Key]*db.TableInfo, *db.PageSample) {
	sample := &db.PageSample{PageNumber: 2, RecordCount: rowCount, ApproxBytes: 4096}
	for i := 0; i < rowCount; i++ {
		sample.Rows = append(sample.Rows, map[string]any{
			"value": "a,b=c", "n": int64(i), "missing": nil, "fraction": float32(1.25), "enabled": true,
		})
	}
	return map[relation.Key]*db.TableInfo{
		{Database: "app", Table: "events"}: {
			Stats: &db.TableStats{TotalRows: int64(rowCount), TotalPages: 3, RowsPerPage: 32,
				SamplingMethod: "page", PageSamples: []*db.PageSample{nil, sample}},
		},
		{Database: "app", Table: "missing"}: nil,
	}, sample
}

func TestPlanningStatsFingerprintPreservesSampleEvidence(t *testing.T) {
	infos, sample := fingerprintSampleTable(2)
	eventsKey := relation.Key{Database: "app", Table: "events"}
	stats := infos[eventsKey].Stats
	stats.Histograms = map[string]*db.Histogram{"k": {HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{{LowerBound: 7, UpperBound: 7, Frequency: 1, DistinctCount: 1}}}}
	sample.Rows[0] = map[string]any{
		"time": time.Unix(0, 0).UTC(), "payload": []byte{0, 127, 255}, "int": -2, "uint": uint64(10),
		"float": float64(1e20), "int8": int8(3),
	}
	sample.Rows = append(sample.Rows, nil)

	eventsFP, cacheable := db.ComputeTableInfoFingerprint(context.Background(), infos[eventsKey])
	if !cacheable || eventsFP == "" {
		t.Fatalf("ComputeTableInfoFingerprint failed: fp=%q cacheable=%v", eventsFP, cacheable)
	}
	merkleInput := fmt.Sprintf("3:app6:events:%s|3:app7:missing:nil", eventsFP)
	sum := sha256.Sum256([]byte(merkleInput))
	want := hex.EncodeToString(sum[:8])

	for _, includeWorkMetadata := range []bool{false, true} {
		t.Run(fmt.Sprint(includeWorkMetadata), func(t *testing.T) {
			for i := 0; i < 10; i++ {
				if got := planningStatsFingerprint(infos, includeWorkMetadata); got != want {
					t.Fatalf("fingerprint = %s, want Merkle encoding %s", got, want)
				}
				if got := TableStatsVersion(infos); got != want {
					t.Fatalf("TableStatsVersion = %s, want %s", got, want)
				}
			}
			sample.Rows[1]["n"] = int64(9)
			if got := planningStatsFingerprint(infos, includeWorkMetadata); got == want {
				t.Fatal("changing the last populated sampled row must invalidate the fingerprint")
			}
			sample.Rows[1]["n"] = int64(1)
			sample.PageSource = db.PageSampleSourceLogicalWindow
			if got := planningStatsFingerprint(infos, includeWorkMetadata); got == want {
				t.Fatal("changing PageSample.PageSource must invalidate the fingerprint")
			}
			sample.PageSource = db.PageSampleSourceUnknown
			stats.Histograms["k"].NullValuesFraction = 0.5
			if got := planningStatsFingerprint(infos, includeWorkMetadata); got == want {
				t.Fatal("changing Histogram.NullValuesFraction must invalidate the fingerprint")
			}
			stats.Histograms["k"].NullValuesFraction = 0
		})
	}
}

func TestPlanningCacheDistinguishesSampleCells(t *testing.T) {
	// Every scalar type has its own encoding even when its payload is empty
	// or it prints the same value. This includes the SQL driver's binary NULL.
	encoded := make(map[string]any)
	for _, value := range []any{nil, []byte(nil), []byte{}, "", false, true, json.Number("1"),
		int(1), int8(1), int16(1), int32(1), int64(1), uint(1), uint8(1), uint16(1), uint32(1), uint64(1),
		float32(1), float64(1), "1", []byte("1"), time.Unix(1, 0).UTC()} {
		payload, valid := db.AppendTypedSampleValue(nil, value)
		if !valid {
			t.Fatalf("cannot encode supported scalar %T", value)
		}
		if previous, duplicate := encoded[string(payload)]; duplicate {
			t.Fatalf("sample values %T(%v) and %T(%v) share an encoding", previous, previous, value, value)
		}
		encoded[string(payload)] = value
	}
	query := buildDerivedTestLogicalQuery(t, "SELECT id FROM users")
	query.Statement.SetText("SELECT id FROM users")
	key := relation.Key{Database: "app", Table: "events"}
	table := &LogicalTable{RealName: key.Table, Relation: key}
	for _, tc := range []struct {
		name string
		a, b map[string]any
	}{
		{"field embedded in string", map[string]any{"a": "1,b=2"}, map[string]any{"a": "1", "b": 2}},
		{"separator in column name", map[string]any{"a=b": "c"}, map[string]any{"a": "b=c"}},
		{"SQL NULL and text", map[string]any{"b": nil}, map[string]any{"b": "<nil>"}},
		{"binary and text", map[string]any{"b": []byte{65}}, map[string]any{"b": "[65]"}},
		{"number and text", map[string]any{"b": int64(1)}, map[string]any{"b": "1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			infos, sample := fingerprintSampleTable(1)
			backend := NewInternalWhatIfBackend(nil, infos)
			design := NewPhysicalDesign(infos)
			sample.Rows[0] = tc.a
			beforeVersion := TableStatsVersion(infos)
			wholeKey := backend.optimizationCacheKey(query, design, RecommendationOptimizeOptions())
			leafKey := backend.joinAccessPathCacheKey(table, design, nil)
			sample.Rows[0] = tc.b
			if beforeVersion == "" || beforeVersion == TableStatsVersion(infos) {
				t.Error("unified TableStatsVersion must distinguish ambiguous sampled rows")
			}
			if wholeKey == "" || wholeKey == backend.optimizationCacheKey(query, design, RecommendationOptimizeOptions()) {
				t.Error("whole-query memo cannot distinguish the sampled rows")
			}
			if leafKey == "" || leafKey == backend.joinAccessPathCacheKey(table, design, nil) {
				t.Error("JOIN leaf memo cannot distinguish the sampled rows")
			}
		})
	}
	infos, sample := fingerprintSampleTable(1)
	backend := NewInternalWhatIfBackend(nil, infos)
	design := NewPhysicalDesign(infos)
	t.Run("string sample collation", func(t *testing.T) {
		binding := &db.TableColumnMeta{Name: "value", NameL: "value", DataType: "varchar", ColumnType: "varchar(64)",
			DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_bin"}
		infos[key].Meta = &db.TableMeta{Columns: []*db.TableColumnMeta{binding}}
		beforeVersion := TableStatsVersion(infos)
		work := backend.optimizationCacheKey(query, design, RecommendationOptimizeOptions())
		leaf := backend.joinAccessPathCacheKey(table, design, nil)
		binding.CollationName = "utf8mb4_0900_bin"
		if beforeVersion == "" || beforeVersion == TableStatsVersion(infos) {
			t.Fatal("unified TableStatsVersion must distinguish PAD SPACE from NO PAD collations")
		}
		if work == "" || work == backend.optimizationCacheKey(query, design, RecommendationOptimizeOptions()) ||
			leaf == "" || leaf == backend.joinAccessPathCacheKey(table, design, nil) {
			t.Fatal("plan caches must distinguish PAD SPACE from NO PAD for the same string samples")
		}
	})
	sample.Rows[0]["unsupported"] = struct{}{}
	if TableStatsVersion(infos) != "" || backend.optimizationCacheKey(query, design, RecommendationOptimizeOptions()) != "" || backend.joinAccessPathCacheKey(table, design, nil) != "" {
		t.Fatal("unsupported sample values must bypass plan and leaf caches")
	}
}

func TestPlanningStatsFingerprintSampleAllocations(t *testing.T) {
	small, _ := fingerprintSampleTable(2)
	large, _ := fingerprintSampleTable(512)
	// Both snapshots have the same shape and maximum row width. Allow fixed
	// scratch growth, while guarding against allocating for each sampled row.
	for _, private := range []bool{false, true} {
		smallAllocs := testing.AllocsPerRun(10, func() { cacheStatsFingerprint(small, private) })
		largeAllocs := testing.AllocsPerRun(10, func() { cacheStatsFingerprint(large, private) })
		if largeAllocs > smallAllocs+16 {
			t.Fatalf("private=%t: allocations grew with sample count: 2 rows = %.0f, 512 rows = %.0f", private, smallAllocs, largeAllocs)
		}
	}
}

func TestPlanningStatsFingerprintSeparatesSingletonEvidence(t *testing.T) {
	infos, _ := fingerprintSampleTable(1)
	stats := infos[relation.Key{Database: "app", Table: "events"}].Stats
	complete := func() *db.Histogram {
		return &db.Histogram{
			HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
			Buckets: []db.HistogramBucket{{LowerBound: int64(7), UpperBound: int64(7), Frequency: 1, DistinctCount: 1}},
		}
	}
	stats.Histograms = map[string]*db.Histogram{"k": complete()}
	beforeVersion := TableStatsVersion(infos)
	table := &LogicalTable{RealName: "events", Relation: relation.Key{Database: "app", Table: "events"}}
	backend := NewInternalWhatIfBackend(nil, infos)
	design := NewPhysicalDesign(infos)
	query := buildDerivedTestLogicalQuery(t, "SELECT id FROM users")
	query.Statement.SetText("SELECT id FROM users")
	work := backend.optimizationCacheKey(query, design, RecommendationOptimizeOptions())
	leafKey := backend.joinAccessPathCacheKey(table, design, nil)
	for _, tc := range []struct {
		name   string
		change func(*db.Histogram)
	}{
		{"partial sample", func(h *db.Histogram) { h.SamplingRate = 0.9999999 }},
		{"missing mass", func(h *db.Histogram) { h.Buckets[0].Frequency = 0.999999999 }},
		{"text histogram", func(h *db.Histogram) { h.DataType = "string" }},
		{"differently typed endpoint", func(h *db.Histogram) { h.Buckets[0].LowerBound = float64(7) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := complete()
			tc.change(h)
			stats.Histograms["k"] = h
			if got := TableStatsVersion(infos); got == beforeVersion {
				t.Fatalf("unified TableStatsVersion must distinguish %s: got %s", tc.name, got)
			}
			if got := backend.optimizationCacheKey(query, design, RecommendationOptimizeOptions()); got == work {
				t.Fatalf("whole-query cache reused the complete numeric histogram identity %s", got)
			}
			if got := backend.joinAccessPathCacheKey(table, design, nil); got == leafKey {
				t.Fatalf("JOIN leaf memo reused the complete numeric histogram identity %s", got)
			}
		})
	}
}

func TestPlanningCacheDistinguishesBufferPoolSwitchesAndCollations(t *testing.T) {
	key := relation.Key{Database: "app", Table: "events"}
	query := buildDerivedTestLogicalQuery(t, "SELECT id FROM users")
	query.Statement.SetText("SELECT id FROM users")
	table := &LogicalTable{RealName: key.Table, Relation: key}

	newBase := func() (map[relation.Key]*db.TableInfo, *InternalWhatIfBackend, *PhysicalDesign) {
		infos, _ := fingerprintSampleTable(1)
		info := infos[key]
		info.Stats.BufferPoolSize = 128 << 20
		info.Stats.OptimizerSwitches = db.DefaultOptimizerSwitches()
		info.Stats.Histograms = map[string]*db.Histogram{
			"code": {
				HistogramType: "equi-height",
				DataType:      "string",
				CharsetName:   "utf8mb4",
				CollationName: "utf8mb4_0900_ai_ci",
				SamplingRate:  0.5,
				Buckets: []db.HistogramBucket{{
					BucketNumber: 1, LowerBound: "a", UpperBound: "m", Frequency: 0.5, DistinctCount: 10,
				}},
			},
		}
		info.Meta = &db.TableMeta{
			Columns: []*db.TableColumnMeta{
				{Name: "code", NameL: "code", DataType: "char", ColumnType: "char(8)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
				{Name: "note", NameL: "note", DataType: "text", ColumnType: "text", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
			},
		}
		return infos, NewInternalWhatIfBackend(nil, infos), NewPhysicalDesign(infos)
	}

	for _, tc := range []struct {
		name   string
		mutate func(*db.TableInfo)
	}{
		{"BufferPoolSize", func(info *db.TableInfo) { info.Stats.BufferPoolSize = 512 << 20 }},
		{"IndexConditionPushdown", func(info *db.TableInfo) { info.Stats.OptimizerSwitches.IndexConditionPushdown = false }},
		{"IndexMergeIntersection", func(info *db.TableInfo) { info.Stats.OptimizerSwitches.IndexMergeIntersection = false }},
		{"ConditionFanoutFilter", func(info *db.TableInfo) { info.Stats.OptimizerSwitches.ConditionFanoutFilter = false }},
		{"equi-height histogram collation", func(info *db.TableInfo) { info.Stats.Histograms["code"].CollationName = "utf8mb4_0900_bin" }},
		{"CHAR column collation", func(info *db.TableInfo) { info.Meta.Columns[0].CollationName = "utf8mb4_bin" }},
		{"TEXT column collation", func(info *db.TableInfo) { info.Meta.Columns[1].CollationName = "utf8mb4_bin" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			infos, backend, design := newBase()
			beforeWhole := backend.optimizationCacheKey(query, design, RecommendationOptimizeOptions())
			beforeLeaf := backend.joinAccessPathCacheKey(table, design, nil)
			beforeClassic := backend.optimizationCacheKey(query, design, DefaultGlobalOptimizeOptions())

			tc.mutate(infos[key])

			if afterWhole := backend.optimizationCacheKey(query, design, RecommendationOptimizeOptions()); afterWhole == beforeWhole {
				t.Fatalf("%s change must invalidate whole-query optimizationCacheKey", tc.name)
			}
			if afterLeaf := backend.joinAccessPathCacheKey(table, design, nil); afterLeaf == beforeLeaf {
				t.Fatalf("%s change must invalidate joinAccessPathCacheKey", tc.name)
			}
			if tc.name == "BufferPoolSize" || tc.name == "IndexConditionPushdown" || tc.name == "IndexMergeIntersection" || tc.name == "ConditionFanoutFilter" {
				if afterClassic := backend.optimizationCacheKey(query, design, DefaultGlobalOptimizeOptions()); afterClassic == beforeClassic {
					t.Fatalf("%s change must also invalidate classic optimizationCacheKey", tc.name)
				}
			}
		})
	}
}

func BenchmarkPlanningStatsFingerprintSamples(b *testing.B) {
	infos, _ := fingerprintSampleTable(512)
	for _, tc := range []struct {
		name       string
		wholeQuery bool
	}{{"legacy", false}, {"private", true}} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				cacheStatsFingerprint(infos, tc.wholeQuery)
			}
		})
	}
}

// Cache fingerprints must distinguish PageConfig, classic histogram collations,
// and accessNodeFingerprint Distinct / HasWildcardProjection / OrderFields direction.
func TestCacheFingerprintDistinguishesGeometryAndNodeFlags(t *testing.T) {
	key := relation.Key{Database: "app", Table: "orders"}
	mkInfo := func(pageSize int64, collation string) *db.TableInfo {
		ti := db.NewTableInfo(&db.TableMeta{
			Schema: "app", Name: "orders", Engine: "InnoDB", Rows: 10000,
			Columns: []*db.TableColumnMeta{{Name: "code", NameL: "code", DataType: "varchar", CharacterSetName: "utf8mb4", CollationName: collation}},
		})
		ti.PageConfig = &db.PageConfig{PageSize: pageSize, FillFactor: 0.9375, RowsPerPage: 100, EstimatedPages: 100}
		ti.Stats = &db.TableStats{
			TotalRows: 10000, TotalPages: 100, RowsPerPage: 100,
			Histograms: map[string]*db.Histogram{
				"code": {HistogramType: "singleton", DataType: "varchar", CharsetName: "utf8mb4", CollationName: collation, SamplingRate: 1,
					Buckets: []db.HistogramBucket{{LowerBound: "a", UpperBound: "a", Frequency: 1, DistinctCount: 1}}},
			},
		}
		return ti
	}
	fp8k := cacheStatsFingerprint(map[relation.Key]*db.TableInfo{key: mkInfo(8192, "utf8mb4_bin")}, false)
	fp16k := cacheStatsFingerprint(map[relation.Key]*db.TableInfo{key: mkInfo(16384, "utf8mb4_bin")}, false)
	fpCollation := cacheStatsFingerprint(map[relation.Key]*db.TableInfo{key: mkInfo(8192, "utf8mb4_0900_ai_ci")}, false)
	if fp8k == fp16k {
		t.Fatalf("classic cache fingerprint must distinguish PageConfig")
	}
	if fp8k == fpCollation {
		t.Fatalf("classic cache fingerprint must distinguish histogram/column collation")
	}

	mkNode := func(distinct, wildcard bool, desc bool) *explain.VirtualTable {
		vt := explain.NewVirtualTable(parser.NewCIStr("orders"), explain.VTablePhysical, nil)
		vt.Distinct = distinct
		vt.HasWildcardProjection = wildcard
		ft := explain.VFieldOrder
		if desc {
			ft = explain.VFieldOrderDesc
		}
		vt.OrderFields.Add(&explain.VirtualField{
			Column:    &parser.ColumnName{Name: parser.NewCIStr("created_at")},
			FieldType: ft,
		})
		return vt
	}
	baseFP, ok := accessNodeFingerprint(mkNode(false, false, false))
	if !ok {
		t.Fatalf("expected base accessNodeFingerprint to succeed")
	}
	distinctFP, ok := accessNodeFingerprint(mkNode(true, false, false))
	if !ok {
		t.Fatalf("expected distinct accessNodeFingerprint to succeed")
	}
	wildcardFP, ok := accessNodeFingerprint(mkNode(false, true, false))
	if !ok {
		t.Fatalf("expected wildcard accessNodeFingerprint to succeed")
	}
	descFP, ok := accessNodeFingerprint(mkNode(false, false, true))
	if !ok {
		t.Fatalf("expected desc accessNodeFingerprint to succeed")
	}
	if baseFP == distinctFP {
		t.Fatalf("accessNodeFingerprint must distinguish Distinct")
	}
	if baseFP == wildcardFP {
		t.Fatalf("accessNodeFingerprint must distinguish HasWildcardProjection")
	}
	if baseFP == descFP {
		t.Fatalf("accessNodeFingerprint must distinguish ORDER BY direction")
	}
}
