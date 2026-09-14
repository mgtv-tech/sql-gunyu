package explain

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestRuntimeFieldPresenceAndValidation(t *testing.T) {
	tests := []struct {
		name, raw      string
		present, valid bool
		value          float64
	}{
		{"missing", "", false, false, 0},
		{"zero", "0", true, true, 0},
		{"fractional per loop", "0.25", true, true, .25},
		{"null", "null", true, false, 0},
		{"string", `"1000"`, true, false, 0},
		{"boolean", "true", true, false, 0},
		{"negative", "-1", true, false, 0},
		{"overflow", "1e400", true, false, 0},
		{"malformed", "[", true, false, 0},
		{"object", "{}", true, false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := &PlanNode{NativeAttrs: map[string]json.RawMessage{}}
			if tt.present {
				node.NativeAttrs["Actual Rows"] = json.RawMessage(tt.raw)
			}
			got := node.Runtime().ActualRows
			if got.Present != tt.present || got.Valid != tt.valid || got.Value != tt.value {
				t.Fatalf("field=%+v", got)
			}
		})
	}
	if got := (*PlanNode)(nil).Runtime(); !reflect.DeepEqual(got, RuntimeStats{}) {
		t.Fatalf("nil=%+v", got)
	}
}

func TestRuntimeReviewedPostgreSQL16And17Fields(t *testing.T) {
	// Reviewed synthetic PG16/17 JSON: row removals and timing are per loop;
	// block, batch, and space measurements must not be multiplied by loops.
	raw := []byte(`[{"Plan":{"Node Type":"Index Scan","Plan Rows":20,"Actual Rows":2.5,"Actual Loops":10,"Actual Total Time":0.125,"Rows Removed by Filter":7.5,"Rows Removed by Index Recheck":1,"Lossy Heap Blocks":3,"Exact Heap Blocks":4,"Sort Method":"external merge","Sort Space Type":"Disk","Sort Space Used":256,"Hash Batches":8,"Original Hash Batches":1,"HashAgg Batches":4,"Disk Usage":128,"Temp Read Blocks":32,"Temp Written Blocks":64,"Inner Unique":true}}]`)
	for _, version := range []string{"16.6", "17.2"} {
		plan, err := Decode(raw, version)
		if err != nil {
			t.Fatal(err)
		}
		before, _ := json.Marshal(plan)
		got := plan.Root.Runtime()
		if got.ActualRows.Value != 2.5 || got.ActualLoops.Value != 10 || got.ActualTotalTime.Value != .125 || got.PlanRows.Value != 20 || got.RowsRemovedByFilter.Value != 7.5 || got.RowsRemovedByIndexRecheck.Value != 1 {
			t.Fatalf("rows/time=%+v", got)
		}
		if got.LossyHeapBlocks.Value != 3 || got.ExactHeapBlocks.Value != 4 || got.SortSpaceUsed.Value != 256 || got.HashBatches.Value != 8 || got.HashAggBatches.Value != 4 || got.DiskUsage.Value != 128 || got.TempReadBlocks.Value != 32 || got.TempWrittenBlocks.Value != 64 {
			t.Fatalf("counters=%+v", got)
		}
		if got.SortMethod.Value != "external merge" || got.SortSpaceType.Value != "Disk" || !got.InnerUnique.Value {
			t.Fatalf("typed fields=%+v", got)
		}
		if !got.Executed() {
			t.Fatal("expected executed")
		}
		after, _ := json.Marshal(plan)
		if string(before) != string(after) {
			t.Fatal("extraction mutated plan")
		}
	}
}

func TestRuntimeIntegerAndStringValidation(t *testing.T) {
	for _, raw := range []string{"null", `"1"`, "-1", "1.5", "1e400", "18446744073709551616", "true", "{}"} {
		node := &PlanNode{NativeAttrs: map[string]json.RawMessage{"Actual Loops": json.RawMessage(raw), "Sort Method": json.RawMessage(raw)}}
		stats := node.Runtime()
		if stats.ActualLoops.Valid || stats.Executed() {
			t.Fatalf("accepted loops %s: %+v", raw, stats)
		}
		if raw != `"1"` && stats.SortMethod.Valid {
			t.Fatalf("accepted method %s", raw)
		}
	}
	for _, raw := range []string{"0", "1"} {
		node := &PlanNode{NativeAttrs: map[string]json.RawMessage{"Actual Loops": json.RawMessage(raw)}}
		stats := node.Runtime()
		if !stats.ActualLoops.Valid || stats.Executed() != (raw == "1") {
			t.Fatalf("loops %s: %+v", raw, stats)
		}
	}
}
