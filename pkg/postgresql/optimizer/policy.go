package optimizer

import (
	"fmt"
	"math"
	"strings"
)

// RulePolicy configures PostgreSQL rule selection, rule-specific thresholds,
// forbidden functions, and final suggestion priorities. Cross-database row
// evidence thresholds belong to analysis.DiagnosticPolicy.
type RulePolicy struct {
	DisabledRules      map[string]bool
	ForbiddenFunctions []string
	PriorityOverrides  map[string]int

	OrderByWideMinimumWidth           int32
	PartitionPruningMinimumPartitions int
	PartitionPruningMinimumFraction   float64
	PoorIndexScanMinimumFraction      float64
	HashJoinBuildMinimumBytes         int64
	DMLAffectedRowsMaximum            int64
	InListMaximumItems                int
	SQLMaximumBytes                   int
	GroupByNoticeThreshold            int
	GroupByWarningThreshold           int
	OrderByNoticeThreshold            int
	OrderByWarningThreshold           int
	SubqueryMaximumCount              int
	SubqueryMaximumDepth              int
	MaximumRelations                  int
	InsertMaximumRows                 int
	OffsetPaginationMaximum           int64
	LimitMaximumCount                 int64
	LargeOffsetWarningThreshold       int64
	LargeOffsetCriticalThreshold      int64
	HighCostSubplanMinimumCost        float64
	FilterColumnMaximumFraction       float64
	LateralOuterMinimumRows           int64
	InsertSelectRowsMaximum           int64
	IndexCountMaximum                 int
	IndexKeyMaximum                   int
	IndexIncludeMaximum               int
	PartitionCountMaximum             int
	IdentityInt2Rows                  float64
	IdentityInt4Rows                  float64
	DefaultPartitionMinimumShare      float64
	IdentifierMaximumBytes            int
}

// DefaultRulePolicy returns a fresh PostgreSQL rule policy.
func DefaultRulePolicy() RulePolicy {
	return RulePolicy{
		DisabledRules:                     make(map[string]bool),
		PriorityOverrides:                 make(map[string]int),
		OrderByWideMinimumWidth:           256,
		PartitionPruningMinimumPartitions: 8,
		PartitionPruningMinimumFraction:   0.8,
		PoorIndexScanMinimumFraction:      0.3,
		HashJoinBuildMinimumBytes:         64 << 20,
		DMLAffectedRowsMaximum:            1000,
		InListMaximumItems:                100,
		SQLMaximumBytes:                   2048,
		GroupByNoticeThreshold:            3,
		GroupByWarningThreshold:           5,
		OrderByNoticeThreshold:            3,
		OrderByWarningThreshold:           5,
		SubqueryMaximumCount:              10,
		SubqueryMaximumDepth:              3,
		MaximumRelations:                  3,
		InsertMaximumRows:                 1000,
		OffsetPaginationMaximum:           50000,
		LimitMaximumCount:                 10000,
		LargeOffsetWarningThreshold:       50000,
		LargeOffsetCriticalThreshold:      500000,
		HighCostSubplanMinimumCost:        1000,
		FilterColumnMaximumFraction:       0.1,
		LateralOuterMinimumRows:           1000,
		InsertSelectRowsMaximum:           1000,
		IndexCountMaximum:                 16,
		IndexKeyMaximum:                   8,
		IndexIncludeMaximum:               16,
		PartitionCountMaximum:             64,
		IdentityInt2Rows:                  20000,
		IdentityInt4Rows:                  1500000000,
		DefaultPartitionMinimumShare:      0.5,
		IdentifierMaximumBytes:            63,
	}
}

// Clone returns a defensive deep copy.
func (policy RulePolicy) Clone() RulePolicy {
	clone := policy
	clone.DisabledRules = make(map[string]bool, len(policy.DisabledRules))
	for name, disabled := range policy.DisabledRules {
		clone.DisabledRules[name] = disabled
	}
	clone.ForbiddenFunctions = append([]string(nil), policy.ForbiddenFunctions...)
	clone.PriorityOverrides = make(map[string]int, len(policy.PriorityOverrides))
	for name, priority := range policy.PriorityOverrides {
		clone.PriorityOverrides[name] = priority
	}
	return clone
}

// Validate checks explicitly configured values. Zero means unspecified.
func (policy RulePolicy) Validate() error {
	if policy.OrderByWideMinimumWidth < 0 || policy.PartitionPruningMinimumPartitions < 0 ||
		policy.HashJoinBuildMinimumBytes < 0 || policy.DMLAffectedRowsMaximum < 0 ||
		policy.InListMaximumItems < 0 || policy.SQLMaximumBytes < 0 ||
		policy.GroupByNoticeThreshold < 0 || policy.GroupByWarningThreshold < 0 ||
		policy.OrderByNoticeThreshold < 0 || policy.OrderByWarningThreshold < 0 ||
		policy.SubqueryMaximumCount < 0 || policy.SubqueryMaximumDepth < 0 ||
		policy.MaximumRelations < 0 || policy.InsertMaximumRows < 0 ||
		policy.OffsetPaginationMaximum < 0 || policy.LimitMaximumCount < 0 ||
		policy.LargeOffsetWarningThreshold < 0 || policy.LargeOffsetCriticalThreshold < 0 ||
		policy.HighCostSubplanMinimumCost < 0 || policy.LateralOuterMinimumRows < 0 ||
		policy.InsertSelectRowsMaximum < 0 || policy.IndexCountMaximum < 0 ||
		policy.IndexKeyMaximum < 0 || policy.IndexIncludeMaximum < 0 ||
		policy.PartitionCountMaximum < 0 || policy.IdentityInt2Rows < 0 ||
		policy.IdentityInt4Rows < 0 || policy.IdentifierMaximumBytes < 0 {
		return fmt.Errorf("PostgreSQL rule thresholds must not be negative")
	}
	for name, value := range map[string]float64{
		"partition pruning minimum fraction": policy.PartitionPruningMinimumFraction,
		"poor index scan minimum fraction":   policy.PoorIndexScanMinimumFraction,
		"filter column maximum fraction":     policy.FilterColumnMaximumFraction,
		"default partition minimum share":    policy.DefaultPartitionMinimumShare,
	} {
		if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value > 1 {
			return fmt.Errorf("%s must be within [0,1]", name)
		}
	}
	if policy.GroupByWarningThreshold > 0 && policy.GroupByNoticeThreshold > policy.GroupByWarningThreshold {
		return fmt.Errorf("GROUP BY notice threshold must not exceed warning threshold")
	}
	if policy.OrderByWarningThreshold > 0 && policy.OrderByNoticeThreshold > policy.OrderByWarningThreshold {
		return fmt.Errorf("ORDER BY notice threshold must not exceed warning threshold")
	}
	if policy.LargeOffsetCriticalThreshold > 0 && policy.LargeOffsetWarningThreshold > policy.LargeOffsetCriticalThreshold {
		return fmt.Errorf("OFFSET warning threshold must not exceed critical threshold")
	}
	for name := range policy.DisabledRules {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("disabled rule name must not be empty")
		}
	}
	for name, priority := range policy.PriorityOverrides {
		if strings.TrimSpace(name) == "" || priority < 1 || priority > 10 {
			return fmt.Errorf("priority override %q must be within [1,10]", name)
		}
	}
	return nil
}

// Resolve validates and fills zero values from the defaults.
func (policy RulePolicy) Resolve() (RulePolicy, error) {
	if err := policy.Validate(); err != nil {
		return RulePolicy{}, err
	}
	resolved := policy.Clone()
	defaults := DefaultRulePolicy()
	if resolved.OrderByWideMinimumWidth == 0 {
		resolved.OrderByWideMinimumWidth = defaults.OrderByWideMinimumWidth
	}
	if resolved.PartitionPruningMinimumPartitions == 0 {
		resolved.PartitionPruningMinimumPartitions = defaults.PartitionPruningMinimumPartitions
	}
	if resolved.PartitionPruningMinimumFraction == 0 {
		resolved.PartitionPruningMinimumFraction = defaults.PartitionPruningMinimumFraction
	}
	if resolved.PoorIndexScanMinimumFraction == 0 {
		resolved.PoorIndexScanMinimumFraction = defaults.PoorIndexScanMinimumFraction
	}
	if resolved.HashJoinBuildMinimumBytes == 0 {
		resolved.HashJoinBuildMinimumBytes = defaults.HashJoinBuildMinimumBytes
	}
	if resolved.DMLAffectedRowsMaximum == 0 {
		resolved.DMLAffectedRowsMaximum = defaults.DMLAffectedRowsMaximum
	}
	if resolved.InListMaximumItems == 0 {
		resolved.InListMaximumItems = defaults.InListMaximumItems
	}
	if resolved.SQLMaximumBytes == 0 {
		resolved.SQLMaximumBytes = defaults.SQLMaximumBytes
	}
	if resolved.GroupByNoticeThreshold == 0 {
		resolved.GroupByNoticeThreshold = defaults.GroupByNoticeThreshold
	}
	if resolved.GroupByWarningThreshold == 0 {
		resolved.GroupByWarningThreshold = defaults.GroupByWarningThreshold
	}
	if resolved.OrderByNoticeThreshold == 0 {
		resolved.OrderByNoticeThreshold = defaults.OrderByNoticeThreshold
	}
	if resolved.OrderByWarningThreshold == 0 {
		resolved.OrderByWarningThreshold = defaults.OrderByWarningThreshold
	}
	if resolved.SubqueryMaximumCount == 0 {
		resolved.SubqueryMaximumCount = defaults.SubqueryMaximumCount
	}
	if resolved.SubqueryMaximumDepth == 0 {
		resolved.SubqueryMaximumDepth = defaults.SubqueryMaximumDepth
	}
	if resolved.MaximumRelations == 0 {
		resolved.MaximumRelations = defaults.MaximumRelations
	}
	if resolved.InsertMaximumRows == 0 {
		resolved.InsertMaximumRows = defaults.InsertMaximumRows
	}
	if resolved.OffsetPaginationMaximum == 0 {
		resolved.OffsetPaginationMaximum = defaults.OffsetPaginationMaximum
	}
	if resolved.LimitMaximumCount == 0 {
		resolved.LimitMaximumCount = defaults.LimitMaximumCount
	}
	if resolved.LargeOffsetWarningThreshold == 0 {
		resolved.LargeOffsetWarningThreshold = defaults.LargeOffsetWarningThreshold
	}
	if resolved.LargeOffsetCriticalThreshold == 0 {
		resolved.LargeOffsetCriticalThreshold = defaults.LargeOffsetCriticalThreshold
	}
	if resolved.HighCostSubplanMinimumCost == 0 {
		resolved.HighCostSubplanMinimumCost = defaults.HighCostSubplanMinimumCost
	}
	if resolved.FilterColumnMaximumFraction == 0 {
		resolved.FilterColumnMaximumFraction = defaults.FilterColumnMaximumFraction
	}
	if resolved.LateralOuterMinimumRows == 0 {
		resolved.LateralOuterMinimumRows = defaults.LateralOuterMinimumRows
	}
	if resolved.InsertSelectRowsMaximum == 0 {
		resolved.InsertSelectRowsMaximum = defaults.InsertSelectRowsMaximum
	}
	if resolved.IndexCountMaximum == 0 {
		resolved.IndexCountMaximum = defaults.IndexCountMaximum
	}
	if resolved.IndexKeyMaximum == 0 {
		resolved.IndexKeyMaximum = defaults.IndexKeyMaximum
	}
	if resolved.IndexIncludeMaximum == 0 {
		resolved.IndexIncludeMaximum = defaults.IndexIncludeMaximum
	}
	if resolved.PartitionCountMaximum == 0 {
		resolved.PartitionCountMaximum = defaults.PartitionCountMaximum
	}
	if resolved.IdentityInt2Rows == 0 {
		resolved.IdentityInt2Rows = defaults.IdentityInt2Rows
	}
	if resolved.IdentityInt4Rows == 0 {
		resolved.IdentityInt4Rows = defaults.IdentityInt4Rows
	}
	if resolved.DefaultPartitionMinimumShare == 0 {
		resolved.DefaultPartitionMinimumShare = defaults.DefaultPartitionMinimumShare
	}
	if resolved.IdentifierMaximumBytes == 0 {
		resolved.IdentifierMaximumBytes = defaults.IdentifierMaximumBytes
	}
	return resolved, nil
}

func resolvedRulePolicy(policy RulePolicy) RulePolicy {
	resolved, err := policy.Resolve()
	if err != nil {
		resolved, _ = DefaultRulePolicy().Resolve()
	}
	return resolved
}
