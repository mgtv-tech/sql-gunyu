package profile

import (
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

// CapabilitySet is one source of PostgreSQL capability constraints.
type CapabilitySet map[analysis.CapabilityID]analysis.CapabilityStatus

// Clone returns a map that can be changed without mutating the source.
func (set CapabilitySet) Clone() CapabilitySet {
	if set == nil {
		return nil
	}
	clone := make(CapabilitySet, len(set))
	for id, status := range set {
		clone[id] = status
	}
	return clone
}

// MergeCapabilities intersects the constraints supplied by the version
// profile, build, runtime probe, and configuration. An omitted capability does
// not constrain other sources. Output and combined reasons are stable.
func MergeCapabilities(sources ...CapabilitySet) []analysis.CapabilityStatus {
	ids := make(map[analysis.CapabilityID]struct{})
	for _, source := range sources {
		for id := range source {
			ids[id] = struct{}{}
		}
	}

	orderedIDs := make([]analysis.CapabilityID, 0, len(ids))
	for id := range ids {
		orderedIDs = append(orderedIDs, id)
	}
	sort.Slice(orderedIDs, func(i, j int) bool { return orderedIDs[i] < orderedIDs[j] })

	result := make([]analysis.CapabilityStatus, 0, len(orderedIDs))
	for _, id := range orderedIDs {
		status := analysis.CapabilityStatus{ID: id, Status: analysis.CapabilitySupported}
		reasons := make(map[string]struct{})
		seen := false
		for _, source := range sources {
			candidate, ok := source[id]
			if !ok {
				continue
			}
			seen = true
			if supportRank(candidate.Status) > supportRank(status.Status) {
				status.Status = candidate.Status
			}
			if candidate.Reason != "" {
				reasons[candidate.Reason] = struct{}{}
			}
		}
		if !seen {
			continue
		}
		orderedReasons := make([]string, 0, len(reasons))
		for reason := range reasons {
			orderedReasons = append(orderedReasons, reason)
		}
		sort.Strings(orderedReasons)
		status.Reason = strings.Join(orderedReasons, "; ")
		result = append(result, status)
	}
	return result
}

func supportRank(status analysis.CapabilitySupport) int {
	switch status {
	case analysis.CapabilityUnavailable:
		return 2
	case analysis.CapabilityDegraded:
		return 1
	default:
		return 0
	}
}
