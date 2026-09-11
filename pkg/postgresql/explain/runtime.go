package explain

import (
	"bytes"
	"encoding/json"
	"math"
)

// NativeValue distinguishes an absent attribute from an explicit zero or an
// invalid value. Consumers must check Valid before using Value. Present is true
// for malformed values (including JSON null); invalid values retain zero Value.
// Extraction never coerces numeric strings or changes the decoded plan.
type NativeValue[T any] struct {
	Value   T
	Present bool
	Valid   bool
}

// RuntimeStats is a typed view of node-level PostgreSQL 16/17 EXPLAIN evidence.
// ActualRows, row-removal counts, and ActualTotalTime (milliseconds) are averages
// per execution loop. PostgreSQL may round row averages. Block counts are
// accumulated counters; batch counts and space usage (kB) are node-reported
// measurements, not per-loop averages. None should be multiplied by loops.
// Temp block counts include children and alone cannot establish that this node
// spilled. Worker-only and
// Incremental Sort group statistics are not projected into node-level fields.
// PlanRows, Strategy, and InnerUnique retain planning context for runtime checks.
type RuntimeStats struct {
	ActualRows                NativeValue[float64]
	ActualLoops               NativeValue[uint64]
	ActualTotalTime           NativeValue[float64]
	RowsRemovedByFilter       NativeValue[float64]
	RowsRemovedByIndexRecheck NativeValue[float64]
	LossyHeapBlocks           NativeValue[uint64]
	ExactHeapBlocks           NativeValue[uint64]
	SortMethod                NativeValue[string]
	SortSpaceType             NativeValue[string]
	SortSpaceUsed             NativeValue[uint64]
	HashBatches               NativeValue[uint64]
	HashAggBatches            NativeValue[uint64]
	DiskUsage                 NativeValue[uint64]
	TempReadBlocks            NativeValue[uint64]
	TempWrittenBlocks         NativeValue[uint64]
	PlanRows                  NativeValue[float64]
	Strategy                  NativeValue[string]
	InnerUnique               NativeValue[bool]
	RowsRemovedByJoinFilter   NativeValue[float64]
	HeapFetches               NativeValue[uint64]
	WorkersPlanned            NativeValue[uint64]
	WorkersLaunched           NativeValue[uint64]
	SharedHitBlocks           NativeValue[uint64]
	SharedReadBlocks          NativeValue[uint64]
	LocalHitBlocks            NativeValue[uint64]
	LocalReadBlocks           NativeValue[uint64]
}

// Executed reports whether valid, positive Actual Loops prove node execution.
// A missing or malformed Actual Rows value does not negate other runtime facts.
func (stats RuntimeStats) Executed() bool {
	return stats.ActualLoops.Valid && stats.ActualLoops.Value > 0
}

// Runtime extracts independent, presence-aware fields from NativeAttrs without
// requiring ANALYZE, performing I/O, or mutating the caller's decoded plan.
// A malformed optional attribute invalidates only that attribute.
func (node *PlanNode) Runtime() RuntimeStats {
	if node == nil {
		return RuntimeStats{}
	}
	attrs := node.NativeAttrs
	return RuntimeStats{
		ActualRows:                nativeValue[float64](attrs, "Actual Rows"),
		ActualLoops:               nativeValue[uint64](attrs, "Actual Loops"),
		ActualTotalTime:           nativeValue[float64](attrs, "Actual Total Time"),
		RowsRemovedByFilter:       nativeValue[float64](attrs, "Rows Removed by Filter"),
		RowsRemovedByIndexRecheck: nativeValue[float64](attrs, "Rows Removed by Index Recheck"),
		LossyHeapBlocks:           nativeValue[uint64](attrs, "Lossy Heap Blocks"),
		ExactHeapBlocks:           nativeValue[uint64](attrs, "Exact Heap Blocks"),
		SortMethod:                nativeValue[string](attrs, "Sort Method"),
		SortSpaceType:             nativeValue[string](attrs, "Sort Space Type"),
		SortSpaceUsed:             nativeValue[uint64](attrs, "Sort Space Used"),
		HashBatches:               nativeValue[uint64](attrs, "Hash Batches"),
		HashAggBatches:            nativeValue[uint64](attrs, "HashAgg Batches"),
		DiskUsage:                 nativeValue[uint64](attrs, "Disk Usage"),
		TempReadBlocks:            nativeValue[uint64](attrs, "Temp Read Blocks"),
		TempWrittenBlocks:         nativeValue[uint64](attrs, "Temp Written Blocks"),
		PlanRows:                  nativeValue[float64](attrs, "Plan Rows"),
		Strategy:                  nativeValue[string](attrs, "Strategy"),
		InnerUnique:               nativeValue[bool](attrs, "Inner Unique"),
		RowsRemovedByJoinFilter:   nativeValue[float64](attrs, "Rows Removed by Join Filter"),
		HeapFetches:               nativeValue[uint64](attrs, "Heap Fetches"),
		WorkersPlanned:            nativeValue[uint64](attrs, "Workers Planned"),
		WorkersLaunched:           nativeValue[uint64](attrs, "Workers Launched"),
		SharedHitBlocks:           nativeValue[uint64](attrs, "Shared Hit Blocks"),
		SharedReadBlocks:          nativeValue[uint64](attrs, "Shared Read Blocks"),
		LocalHitBlocks:            nativeValue[uint64](attrs, "Local Hit Blocks"),
		LocalReadBlocks:           nativeValue[uint64](attrs, "Local Read Blocks"),
	}
}

func nativeValue[T float64 | uint64 | string | bool](attrs map[string]json.RawMessage, key string) NativeValue[T] {
	raw, present := attrs[key]
	result := NativeValue[T]{Present: present}
	if !present {
		return result
	}
	var value T
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &value) != nil {
		return result
	}
	if number, ok := any(value).(float64); ok && (number < 0 || math.IsNaN(number) || math.IsInf(number, 0)) {
		return result
	}
	result.Value, result.Valid = value, true
	return result
}
