// Package profile defines PostgreSQL-major version profiles and effective
// capability calculation. It has no dependency on PostgreSQL runtime state.
package profile

import (
	"fmt"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
)

// CostModelRevision identifies the cost formula and candidate-plan search
// space. Costs from different revisions must not be compared.
const CostModelRevision = "pg-cost-v4"

// Profile describes one supported PostgreSQL major version.
type Profile struct {
	ID                string
	Major             int
	Reference         bool
	CostModelRevision string
	capabilities      CapabilitySet
}

// Public returns the engine-neutral profile summary.
func (profile Profile) Public() analysis.VersionProfile {
	return analysis.VersionProfile{
		ID:                profile.ID,
		Major:             profile.Major,
		Reference:         profile.Reference,
		CostModelRevision: profile.CostModelRevision,
	}
}

// Capabilities returns a copy of the version-profile capability source.
func (profile Profile) Capabilities() CapabilitySet {
	return profile.capabilities.Clone()
}

// UnsupportedVersionError records a server_version_num outside the supported
// PostgreSQL 16/17 ranges.
type UnsupportedVersionError struct {
	VersionNum int
}

// Error implements error.
func (e *UnsupportedVersionError) Error() string {
	return fmt.Sprintf("PostgreSQL server_version_num %d is unsupported; supported majors are 16 and 17", e.VersionNum)
}

// ForServerVersionNum selects the PostgreSQL 16 or 17 profile.
func ForServerVersionNum(versionNum int) (Profile, error) {
	switch {
	case versionNum >= 160000 && versionNum < 170000:
		return newProfile("postgresql/16/v1", 16, false), nil
	case versionNum >= 170000 && versionNum < 180000:
		return newProfile("postgresql/17/v1", 17, true), nil
	default:
		return Profile{}, &UnsupportedVersionError{VersionNum: versionNum}
	}
}

func newProfile(id string, major int, reference bool) Profile {
	return Profile{
		ID:                id,
		Major:             major,
		Reference:         reference,
		CostModelRevision: CostModelRevision,
		capabilities:      baseCapabilities(),
	}
}

func baseCapabilities() CapabilitySet {
	supported := []analysis.CapabilityID{
		analysis.CapabilityParser,
		analysis.CapabilityJSONExplain,
		analysis.CapabilityMetadata,
		analysis.CapabilityStatistics,
		analysis.CapabilityExtendedStatistics,
		analysis.CapabilityStaticRules,
		analysis.CapabilityDynamicRules,
		analysis.CapabilityIndexSuggestion,
		analysis.CapabilityInternalCost,
		analysis.CapabilityHypoPG,
		analysis.CapabilitySamples,
	}
	result := make(CapabilitySet, len(supported)+1)
	for _, id := range supported {
		result[id] = analysis.CapabilityStatus{ID: id, Status: analysis.CapabilitySupported}
	}
	result[analysis.CapabilityParameterizedSQL] = analysis.CapabilityStatus{
		ID:     analysis.CapabilityParameterizedSQL,
		Status: analysis.CapabilityUnavailable,
		Reason: "PostgreSQL parameter references are not supported in the first version",
	}
	return result
}
