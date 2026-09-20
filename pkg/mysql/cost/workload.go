package cost

import (
	"context"
	"fmt"
	"math"
)

// WorkloadStatement keeps workload semantics separate from the single-SQL
// whole-query what-if API. Frequency may be an observed executions-per-window value or
// a normalized weight, as long as all entries use the same unit.
type WorkloadStatement struct {
	Query     *LogicalQuery
	Frequency float64
}

type WorkloadOptions struct {
	MaxAddedIndexStorageBytes int64
	StoragePenaltyPerMiB      float64
}

type WorkloadEstimate struct {
	Valid             bool
	StatementCost     float64
	StoragePenalty    float64
	TotalCost         float64
	AddedStorageBytes int64
	Plans             []*QueryPlanEstimate
	Warnings          []string
	Unsupported       []string
}

func EvaluateWorkload(ctx context.Context, backend WhatIfBackend, statements []WorkloadStatement,
	design *PhysicalDesign, options WorkloadOptions) (*WorkloadEstimate, error) {
	if backend == nil || design == nil {
		return nil, fmt.Errorf("workload backend and physical design are required")
	}
	result := &WorkloadEstimate{Valid: true, Plans: make([]*QueryPlanEstimate, 0, len(statements))}
	for index, statement := range statements {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if statement.Query == nil || statement.Frequency < 0 || math.IsNaN(statement.Frequency) {
			result.Valid = false
			result.Unsupported = append(result.Unsupported, fmt.Sprintf("workload statement %d has invalid query or frequency", index))
			continue
		}
		plan, err := backend.Optimize(ctx, statement.Query, design, DefaultGlobalOptimizeOptions())
		if err != nil {
			return nil, err
		}
		if plan == nil || !plan.Valid {
			result.Valid = false
			if plan != nil {
				result.Unsupported = append(result.Unsupported, plan.Unsupported...)
				result.Warnings = append(result.Warnings, plan.Warnings...)
			}
			continue
		}
		result.Plans = append(result.Plans, plan)
		result.StatementCost += statement.Frequency * plan.TotalCost
	}
	result.AddedStorageBytes = estimateAddedIndexStorage(design)
	if options.MaxAddedIndexStorageBytes > 0 && result.AddedStorageBytes > options.MaxAddedIndexStorageBytes {
		result.Valid = false
		result.Unsupported = append(result.Unsupported, fmt.Sprintf(
			"added index storage %d exceeds budget %d", result.AddedStorageBytes, options.MaxAddedIndexStorageBytes))
	}
	if options.StoragePenaltyPerMiB > 0 {
		result.StoragePenalty = float64(result.AddedStorageBytes) / (1024 * 1024) * options.StoragePenaltyPerMiB
	}
	result.TotalCost = result.StatementCost + result.StoragePenalty
	result.Warnings = uniqueCostStrings(result.Warnings)
	result.Unsupported = uniqueCostStrings(result.Unsupported)
	return result, nil
}

func estimateAddedIndexStorage(design *PhysicalDesign) int64 {
	if design == nil {
		return 0
	}
	var bytes int64
	seen := make(map[string]bool)
	for relationKey, table := range design.Tables {
		if table == nil {
			continue
		}
		for _, index := range table.AddedIndexes {
			key := indexFingerprint(relationKey, index)
			if index == nil || seen[key] {
				continue
			}
			seen[key] = true
			pages := int64(1)
			if index.Statistics != nil && index.Statistics.IndexPages > 0 {
				pages = index.Statistics.IndexPages
			}
			bytes += pages * 16 * 1024
		}
	}
	return bytes
}
