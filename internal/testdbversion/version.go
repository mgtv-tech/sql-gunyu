// Package testdbversion provides strict database-version selection for test
// fixtures and expectations. It is test infrastructure, not a support-policy API.
package testdbversion

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Dialect identifies the database versioning scheme used by a fixture.
type Dialect string

const (
	// MySQL uses major.minor.patch server versions.
	MySQL Dialect = "mysql"
	// PostgreSQL uses major.minor versions for supported releases 16 and 17.
	PostgreSQL Dialect = "postgresql"
)

var numericVersion = regexp.MustCompile(`(?i)(?:mysql\s+|postgresql\s+)?(\d+)\.(\d+)(?:\.(\d+))?`)

// Version is the normalized numeric part of a server version. Vendor suffixes
// are retained in Raw for diagnostics but never participate in comparison.
type Version struct {
	Dialect Dialect
	Major   int
	Minor   int
	Patch   int
	Parts   int
	Raw     string
}

// Parse extracts and validates the comparable numeric server version.
func Parse(dialect Dialect, raw string) (Version, error) {
	if dialect != MySQL && dialect != PostgreSQL {
		return Version{}, fmt.Errorf("unsupported database dialect %q", dialect)
	}
	match := numericVersion.FindStringSubmatch(strings.TrimSpace(raw))
	if match == nil {
		return Version{}, fmt.Errorf("%s version %q has no numeric major.minor component", dialect, raw)
	}
	parts := 2
	values := [3]int{}
	for i := 1; i <= 3; i++ {
		if match[i] == "" {
			continue
		}
		value, err := strconv.Atoi(match[i])
		if err != nil {
			return Version{}, fmt.Errorf("parse %s version %q: %w", dialect, raw, err)
		}
		values[i-1] = value
		if i == 3 {
			parts = 3
		}
	}
	if dialect == MySQL && parts != 3 {
		return Version{}, fmt.Errorf("MySQL version %q must include a patch component", raw)
	}
	return Version{Dialect: dialect, Major: values[0], Minor: values[1], Patch: values[2], Parts: parts, Raw: raw}, nil
}

// Canonical returns the normalized version without vendor suffixes.
func (version Version) Canonical() string {
	if version.Parts == 2 {
		return fmt.Sprintf("%d.%d", version.Major, version.Minor)
	}
	return fmt.Sprintf("%d.%d.%d", version.Major, version.Minor, version.Patch)
}

func compare(left, right Version) int {
	for _, pair := range [][2]int{{left.Major, right.Major}, {left.Minor, right.Minor}, {left.Patch, right.Patch}} {
		if pair[0] < pair[1] {
			return -1
		}
		if pair[0] > pair[1] {
			return 1
		}
	}
	return 0
}

// Constraint selects either one exact database version or a half-open range.
// Range bounds use [min_inclusive, max_exclusive).
type Constraint struct {
	Exact        string `json:"exact,omitempty"`
	MinInclusive string `json:"min_inclusive,omitempty"`
	MaxExclusive string `json:"max_exclusive,omitempty"`
}

// Match reports whether raw belongs to the exact version or half-open range.
func (constraint Constraint) Match(dialect Dialect, raw string) (bool, error) {
	version, err := Parse(dialect, raw)
	if err != nil {
		return false, err
	}
	exactMode := strings.TrimSpace(constraint.Exact) != ""
	rangeMode := strings.TrimSpace(constraint.MinInclusive) != "" || strings.TrimSpace(constraint.MaxExclusive) != ""
	if exactMode == rangeMode {
		return false, fmt.Errorf("version constraint must define exactly one of exact or range: %#v", constraint)
	}
	if exactMode {
		exact, err := Parse(dialect, constraint.Exact)
		if err != nil {
			return false, fmt.Errorf("invalid exact version: %w", err)
		}
		return compare(version, exact) == 0, nil
	}
	if constraint.MinInclusive != "" {
		minimum, err := Parse(dialect, constraint.MinInclusive)
		if err != nil {
			return false, fmt.Errorf("invalid minimum version: %w", err)
		}
		if compare(version, minimum) < 0 {
			return false, nil
		}
	}
	if constraint.MaxExclusive != "" {
		maximum, err := Parse(dialect, constraint.MaxExclusive)
		if err != nil {
			return false, fmt.Errorf("invalid maximum version: %w", err)
		}
		if compare(version, maximum) >= 0 {
			return false, nil
		}
	}
	return true, nil
}

// Expectation associates a value with one unambiguous version constraint.
type Expectation[T any] struct {
	Versions Constraint `json:"versions"`
	Value    T          `json:"value"`
}

// Select returns the only expectation matching rawVersion. Overlapping ranges
// fail instead of silently depending on declaration order.
func Select[T any](dialect Dialect, rawVersion string, candidates []Expectation[T]) (T, error) {
	var zero T
	match := -1
	for index, candidate := range candidates {
		ok, err := candidate.Versions.Match(dialect, rawVersion)
		if err != nil {
			return zero, fmt.Errorf("expectation %d: %w", index, err)
		}
		if !ok {
			continue
		}
		if match >= 0 {
			return zero, fmt.Errorf("database version %q matches overlapping expectations %d and %d", rawVersion, match, index)
		}
		match = index
	}
	if match < 0 {
		return zero, fmt.Errorf("no expectation matches %s version %q", dialect, rawVersion)
	}
	return candidates[match].Value, nil
}
