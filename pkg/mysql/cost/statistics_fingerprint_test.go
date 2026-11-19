package cost

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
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
	stats := infos[relation.Key{Database: "app", Table: "events"}].Stats
	stats.Histograms = map[string]*db.Histogram{"k": {HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{{LowerBound: 7, UpperBound: 7, Frequency: 1, DistinctCount: 1}}}}
	sample.Rows[0] = map[string]any{
		"time": time.Unix(0, 0).UTC(), "payload": []byte{0, 127, 255}, "int": -2, "uint": uint64(10),
		"float": float64(1e20), "int8": int8(3),
	}
	sample.Rows = append(sample.Rows, nil)
	for _, includeWorkMetadata := range []bool{false, true} {
		t.Run(fmt.Sprint(includeWorkMetadata), func(t *testing.T) {
			parts := []string{"3:app6:events::rows=2:pages=3:rpp=32:samples=2:method=page"}
			if includeWorkMetadata {
				parts = append(parts, fmt.Sprintf("version=%v", infos[relation.Key{Database: "app", Table: "events"}].Stats.MySQLVersion))
			}
			parts = append(parts,
				"h:k:singleton:1:1.000000", "b:0:7:7:1.00000000:1",
				"p:2:2:4096",
				"r:float=1e+20,int=-2,int8=3,payload=[0 127 255],time=1970-01-01 00:00:00 +0000 UTC,uint=10",
				"r:enabled=true,fraction=1.25,missing=<nil>,n=1,value=a,b=c",
				"r:|3:app7:missing:nil",
			)
			sum := sha256.Sum256([]byte(strings.Join(parts, ",")))
			want := hex.EncodeToString(sum[:8])
			for i := 0; i < 10; i++ {
				if got := planningStatsFingerprint(infos, includeWorkMetadata); got != want {
					t.Fatalf("fingerprint = %s, want legacy encoding %s", got, want)
				}
			}
			sample.Rows[1]["n"] = int64(9)
			if got := planningStatsFingerprint(infos, includeWorkMetadata); got == want {
				t.Fatal("changing the last populated sampled row must invalidate the fingerprint")
			}
			sample.Rows[1]["n"] = int64(1)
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
		payload, valid := appendCacheSampleValue(nil, value)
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
			legacy := planningStatsFingerprint(infos, true)
			wholeKey := backend.optimizationCacheKey(query, design, RecommendationOptimizeOptions())
			leafKey := backend.joinAccessPathCacheKey(table, design, nil)
			sample.Rows[0] = tc.b
			if planningStatsFingerprint(infos, true) != legacy {
				t.Fatal("legacy sample encoding changed")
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
	sample.Rows[0]["unsupported"] = struct{}{}
	if backend.optimizationCacheKey(query, design, RecommendationOptimizeOptions()) != "" || backend.joinAccessPathCacheKey(table, design, nil) != "" {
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
	legacy := TableStatsVersion(infos)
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
			if got := TableStatsVersion(infos); got != legacy {
				t.Fatalf("public statistics identity changed: %s != %s", got, legacy)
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
