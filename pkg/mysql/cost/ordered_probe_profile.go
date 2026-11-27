package cost

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

// ProbeFilter is a bound local column equality. Kind is "integer" (decimal)
// or "string" (the exact literal under the column's comparison semantics).
type ProbeFilter struct {
	Column, Kind, Value string
}

// ProbeLink binds a column to a column of its immediate parent occurrence.
type ProbeLink struct {
	Column, ParentColumn string
}

// ProbeLevel describes one relation occurrence and its mandatory predicates.
type ProbeLevel struct {
	Relation relation.Key
	Filters  []ProbeFilter
	Links    []ProbeLink
	// OrderKey optionally records the unique key columns establishing the
	// witness traversal order at an intermediate level.
	OrderKey []string `json:",omitempty"`
}

// ProbeWorkCounts describes actual first-match work for a contiguous set of
// outer bindings. MiddleMisses counts empty intermediate lookups (zero for
// 2-level profiles). LeafProbes includes every unsuccessful leaf lookup plus
// the first successful leaf lookup for each hit.
type ProbeWorkCounts struct {
	Bindings, Hits, MiddleMisses, LeafProbes int64
}

func (w ProbeWorkCounts) valid() bool {
	// Double-precision cost arithmetic can distinguish successive counts in this range.
	const maxExact = 1 << 53
	return w.Bindings >= 0 && w.Bindings <= maxExact && w.Hits >= 0 && w.Hits <= w.Bindings &&
		w.MiddleMisses >= 0 && w.MiddleMisses <= w.Bindings-w.Hits &&
		w.LeafProbes >= w.Bindings-w.MiddleMisses && w.LeafProbes <= maxExact &&
		(w.Bindings > w.MiddleMisses || w.LeafProbes == 0)
}

// MaterializeBuildCounts describes an independent scan of the middle relation.
// Apply its local filters and equalities propagated from fixed outer key parts,
// without joining or restricting it to the set of existing outer rows.
// MatchingRows counts middle rows with at least one qualifying leaf, JoinedRows
// counts all matching pairs, and DistinctKeys counts complete middle-to-outer
// binding tuples among those pairs.
type MaterializeBuildCounts struct {
	EligibleRows, MatchingRows, JoinedRows, DistinctKeys int64
}

// OrderedProbeProfile is an independently observed, complete population of
// ordered outer bindings and its prefix ending at the Required-th success
// (or exhaustion) over a linear EXISTS chain of len(Levels) >= 2 relations.
// OuterKey is a unique (possibly composite) key of Levels[0]. For 3+ levels,
// MiddleKey (or Levels[i].OrderKey) specifies the unique ascending key order
// visited at intermediate levels, stopping at the first matching leaf.
// Both counts must come from the same immutable data as the planning snapshot.
//
// Scope boundary: exact physical inner-lookup read counts (MiddleMisses,
// LeafProbes) and optional Build counts apply to 2-level (outer -> leaf) and
// 3-level (outer -> middle -> leaf) chains. Chains of 4+ levels retain exact
// observed outer population and prefix rank while falling back to modeled inner
// probe costs.
type OrderedProbeProfile struct {
	StatisticsIdentity string
	Levels             []ProbeLevel
	OuterKey           []string
	MiddleKey          []string `json:",omitempty"`
	OuterDescending    bool
	Required           int64
	Full, Prefix       ProbeWorkCounts
	// Build optionally describes the full inner join before matching the outer relation.
	Build *MaterializeBuildCounts `json:",omitempty"`
}

// levelOrderKey returns the unique traversal key for intermediate level i.
func (p OrderedProbeProfile) levelOrderKey(i int) []string {
	if i >= 0 && i < len(p.Levels) && len(p.Levels[i].OrderKey) > 0 {
		return p.Levels[i].OrderKey
	}
	if i == 0 {
		return p.OuterKey
	}
	if i == 1 {
		return p.MiddleKey
	}
	return nil
}

// outerLinksCoverUniqueKey reports whether every non-constant column of
// OuterKey is bound by an equality link in Levels[1].Links. When true, distinct
// outer rows cannot share a middle-to-outer binding tuple (1:1 / 1:N); when
// false, multiple outer rows may share one correlation key (M:1 / M:N).
func (p OrderedProbeProfile) outerLinksCoverUniqueKey() bool {
	if len(p.Levels) < 2 || len(p.OuterKey) == 0 {
		return false
	}
	bound := make(map[string]bool, len(p.Levels[0].Filters)+len(p.Levels[1].Links))
	for _, f := range p.Levels[0].Filters {
		bound[f.Column] = true
	}
	for _, l := range p.Levels[1].Links {
		bound[l.ParentColumn] = true
	}
	for _, col := range p.OuterKey {
		if !bound[col] {
			return false
		}
	}
	return true
}

func (p OrderedProbeProfile) valid() bool {
	const maxExact = 1 << 53
	f, q := p.Full, p.Prefix
	// The fingerprint uses JSON. Reject ill-formed text so distinct byte strings
	// cannot share the replacement character in the cache key.
	validText := func(s string) bool { return s != "" && utf8.ValidString(s) }
	validKeyCols := func(cols []string) bool {
		if len(cols) == 0 {
			return false
		}
		seen := make(map[string]bool, len(cols))
		for _, c := range cols {
			if !validText(c) || seen[c] {
				return false
			}
			seen[c] = true
		}
		return true
	}
	if !validText(p.StatisticsIdentity) || len(p.Levels) < 2 || !validKeyCols(p.OuterKey) || p.Required <= 0 ||
		!f.valid() || !q.valid() || q.Hits != min(p.Required, f.Hits) || (f.Hits < p.Required && q != f) {
		return false
	}
	if len(p.Levels) == 2 {
		if len(p.MiddleKey) > 0 && !validKeyCols(p.MiddleKey) {
			return false
		}
		if f.MiddleMisses != 0 || q.MiddleMisses != 0 {
			return false
		}
	} else {
		if !validKeyCols(p.levelOrderKey(1)) {
			return false
		}
	}
	for i, level := range p.Levels {
		if !validText(level.Relation.Database) || !validText(level.Relation.Table) || (i == 0) != (len(level.Links) == 0) {
			return false
		}
		if len(level.OrderKey) > 0 && !validKeyCols(level.OrderKey) {
			return false
		}
		for _, flt := range level.Filters {
			if !validText(flt.Column) || (flt.Kind != "integer" && flt.Kind != "string") || !utf8.ValidString(flt.Value) {
				return false
			}
		}
		for _, link := range level.Links {
			if !validText(link.Column) || !validText(link.ParentColumn) {
				return false
			}
		}
	}
	if b := p.Build; b != nil {
		// MaterializeBuildCounts models either a direct single-table inner
		// scan (2-level EXISTS: MatchingRows == JoinedRows == EligibleRows) or
		// a two-table middle->leaf join (3-level EXISTS). Deeper chains lack
		// per-level intermediate build probe counts and cannot use Build.
		if len(p.Levels) != 2 && len(p.Levels) != 3 {
			return false
		}
		if b.EligibleRows < 0 || b.EligibleRows > maxExact ||
			b.MatchingRows < 0 || b.MatchingRows > b.EligibleRows ||
			b.JoinedRows < b.MatchingRows || b.JoinedRows > maxExact ||
			b.DistinctKeys < 0 || b.DistinctKeys > b.MatchingRows ||
			(b.JoinedRows == 0) != (b.DistinctKeys == 0) ||
			(b.MatchingRows == 0) != (b.JoinedRows == 0) {
			return false
		}
		if len(p.Levels) == 2 {
			// Without a nested leaf level, every locally eligible inner row is a match.
			if b.MatchingRows != b.EligibleRows || b.JoinedRows != b.EligibleRows {
				return false
			}
			if f.Hits > 0 && b.DistinctKeys == 0 {
				return false
			}
			if p.outerLinksCoverUniqueKey() && b.DistinctKeys < f.Hits {
				return false
			}
		} else {
			// Zero-existence consistency holds for both 1:N and M:1 correlations.
			if (f.LeafProbes > 0 && b.EligibleRows == 0) ||
				(f.Hits > 0 && b.DistinctKeys == 0) ||
				(f.LeafProbes > f.Hits && b.EligibleRows == b.MatchingRows) {
				return false
			}
			// Only when the correlation binds OuterKey are outer bindings guaranteed
			// to probe disjoint middle rows and match distinct correlation tuples.
			if p.outerLinksCoverUniqueKey() {
				if b.EligibleRows < f.LeafProbes || b.DistinctKeys < f.Hits ||
					f.LeafProbes-f.Hits > b.EligibleRows-b.MatchingRows {
					return false
				}
			}
		}
	}
	// The unconsumed suffix must itself describe a possible population.
	return (ProbeWorkCounts{f.Bindings - q.Bindings, f.Hits - q.Hits, f.MiddleMisses - q.MiddleMisses, f.LeafProbes - q.LeafProbes}).valid()
}

func (p OrderedProbeProfile) clone() OrderedProbeProfile {
	if p.Build != nil {
		b := *p.Build
		p.Build = &b
	}
	p.OuterKey = slices.Clone(p.OuterKey)
	p.MiddleKey = slices.Clone(p.MiddleKey)
	if len(p.Levels) > 0 {
		levels := make([]ProbeLevel, len(p.Levels))
		for i, level := range p.Levels {
			levels[i] = ProbeLevel{
				Relation: level.Relation,
				Filters:  slices.Clone(level.Filters),
				Links:    slices.Clone(level.Links),
				OrderKey: slices.Clone(level.OrderKey),
			}
		}
		p.Levels = levels
	}
	return p
}

func (p *OrderedProbeProfile) normalize() {
	for i := range p.OuterKey {
		p.OuterKey[i] = strings.ToLower(p.OuterKey[i])
	}
	for i := range p.MiddleKey {
		p.MiddleKey[i] = strings.ToLower(p.MiddleKey[i])
	}
	if len(p.MiddleKey) == 0 {
		p.MiddleKey = nil
	}
	for i := range p.Levels {
		l := &p.Levels[i]
		for j := range l.OrderKey {
			l.OrderKey[j] = strings.ToLower(l.OrderKey[j])
		}
		if len(l.OrderKey) == 0 {
			l.OrderKey = nil
		}
		for j := range l.Filters {
			l.Filters[j].Column = strings.ToLower(l.Filters[j].Column)
		}
		for j := range l.Links {
			l.Links[j].Column = strings.ToLower(l.Links[j].Column)
			l.Links[j].ParentColumn = strings.ToLower(l.Links[j].ParentColumn)
		}
		slices.SortFunc(l.Filters, func(a, b ProbeFilter) int {
			if c := cmp.Compare(a.Column, b.Column); c != 0 {
				return c
			}
			if c := cmp.Compare(a.Kind, b.Kind); c != 0 {
				return c
			}
			return cmp.Compare(a.Value, b.Value)
		})
		slices.SortFunc(l.Links, func(a, b ProbeLink) int {
			if c := cmp.Compare(a.Column, b.Column); c != 0 {
				return c
			}
			return cmp.Compare(a.ParentColumn, b.ParentColumn)
		})
		if len(l.Filters) == 0 {
			l.Filters = nil
		}
		if len(l.Links) == 0 {
			l.Links = nil
		}
	}
}

type orderedProbeContextKey struct{}

type orderedProbeObservation struct {
	profile OrderedProbeProfile
	id      string
}

// WithOrderedProbeProfile attaches a defensive copy of externally collected
// evidence to one Analyze request. Use this only while replaying the captured
// snapshot or analyzing the same immutable data. A matching catalog fingerprint
// alone cannot establish that row values have not changed. Invalid observations
// clear any inherited profile. This function performs no database reads.
func WithOrderedProbeProfile(ctx context.Context, profile OrderedProbeProfile) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	var obs *orderedProbeObservation
	p := profile.clone()
	p.normalize()
	if p.valid() {
		data, _ := json.Marshal(p) // The profile contains only primitive values and slices.
		sum := sha256.Sum256(data)
		obs = &orderedProbeObservation{profile: p, id: hex.EncodeToString(sum[:])}
	}
	return context.WithValue(ctx, orderedProbeContextKey{}, obs)
}

func orderedProbeObservationFromContext(ctx context.Context) *orderedProbeObservation {
	if ctx == nil {
		return nil
	}
	obs, _ := ctx.Value(orderedProbeContextKey{}).(*orderedProbeObservation)
	return obs
}

// OrderedProbeProfileFromContext returns an isolated copy of the request's observation.
func OrderedProbeProfileFromContext(ctx context.Context) *OrderedProbeProfile {
	if obs := orderedProbeObservationFromContext(ctx); obs != nil {
		p := obs.profile.clone()
		return &p
	}
	return nil
}

// OrderedProbeIdentityFromContext identifies supplementary evidence without copying it.
func OrderedProbeIdentityFromContext(ctx context.Context) string {
	if obs := orderedProbeObservationFromContext(ctx); obs != nil {
		return obs.id
	}
	return ""
}

func orderedProbeProfile(d *db.DBContext) *OrderedProbeProfile {
	if d == nil {
		return nil
	}
	return OrderedProbeProfileFromContext(d.Context)
}

func orderedProbeIdentity(d *db.DBContext) string {
	if d == nil {
		return ""
	}
	return OrderedProbeIdentityFromContext(d.Context)
}
