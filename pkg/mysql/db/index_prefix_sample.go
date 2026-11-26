package db

import (
	"math"
	"sort"
	"strings"
)

type sampledKeyPart struct {
	name         string
	bit          int // position in the bounded subset cache
	card, domain int64
}

type sampledPrefixEstimator struct {
	stats   *TableStats
	columns map[string]*ColumnStats
	rows    int64
	memo    []int64
	wideKey []string
	batches []sampledRowBatch
}

func (p *sampledPrefixEstimator) columnDomain(name string) int64 {
	column := p.columns[name]
	var card int64
	if h := p.stats.Histograms[name]; h != nil && h.HistogramType == "singleton" && h.SamplingRate == 1 && len(h.Buckets) > 0 {
		card = int64(len(h.Buckets))
	} else if column != nil {
		card = column.DistinctCount
	}
	if column != nil && column.NullCount > 0 && card < p.stats.TotalRows {
		card++
	}
	return min(card, p.stats.TotalRows)
}

// joint reconciles population estimates: projecting a tuple onto any subset
// cannot create more distinct keys. Each subset with evidence contributes the
// same floor regardless of which key part the index places first.
func (p *sampledPrefixEstimator) joint(parts []sampledKeyPart) int64 {
	if len(parts) == 1 {
		return parts[0].card
	}
	var mask int
	var floor int64
	for _, part := range parts {
		mask |= part.bit
		floor = max(floor, part.card)
	}
	useMemo := p.memo != nil && len(parts) <= maxSampledSubsetWidth
	if useMemo && p.memo[mask] > 0 {
		return p.memo[mask]
	}
	names := make([]string, len(parts))
	for i, part := range parts {
		names[i] = part.name
	}
	card, subsetBound := p.estimate(names, floor, p.domainProduct(parts))
	if card > 0 && len(parts) > 2 && card < subsetBound {
		sub := make([]sampledKeyPart, len(parts)-1)
		for i := range parts {
			copy(sub, parts[:i])
			copy(sub[i:], parts[i+1:])
			// A marginal product can understate the sample, which has
			// at most one distinct tuple per sampled row.
			if card >= min(subsetBound, max(p.domainProduct(sub), p.rows)) {
				continue
			}
			if len(parts) > maxSampledSubsetWidth {
				card = -1 // bounds alone cannot certify this wide estimate
				break
			}
			card = max(card, p.joint(sub))
			if card >= subsetBound {
				break
			}
		}
	}
	if useMemo {
		p.memo[mask] = card
	}
	return card
}

// At six columns there are 57 non-singleton projections. Wider indexes still
// use the direct estimate when its bounds settle the result. Otherwise leave
// the point estimate unavailable for catalog or shorter-prefix fallback.
const maxSampledSubsetWidth = 6

func (p *sampledPrefixEstimator) domainProduct(parts []sampledKeyPart) int64 {
	product := int64(1)
	for _, part := range parts {
		if part.domain <= 0 || product > p.stats.TotalRows/part.domain {
			return p.stats.TotalRows
		}
		product *= part.domain
	}
	return product
}

func (p *sampledPrefixEstimator) estimate(columns []string, marginalFloor, maxKeys int64) (int64, int64) {
	stats := p.stats
	var key []byte
	// Collect all catalog-anchored columns in this composite prefix so joint
	// estimation is symmetric across column renames and permutations.
	var trackers []prefixAnchorTracker
	if len(columns) > 1 {
		for idx, name := range columns {
			cs := p.columns[name]
			if cs == nil || !cs.catalogAnchored || cs.DistinctCount <= 0 {
				continue
			}
			c := min(cs.DistinctCount, stats.TotalRows)
			if cs.NullCount > 0 && c < stats.TotalRows {
				c++
			}
			trackers = append(trackers, prefixAnchorTracker{
				part:   idx,
				card:   c,
				groups: make(map[string]*prefixAnchorGroup),
			})
		}
	}

	// Single pass over sampled pages: encode complete tuples once, count
	// frequencies/singletons/doubletons, and record per-anchor groups only
	// when at least one column in this prefix is catalog-anchored.
	frequencies := make(map[string]*int)
	var sampledRows int64
	var frequencyCounts [3]int64 // number of complete tuples occurring once or twice
	hasAnchors := len(trackers) > 0
	p.prepareProjection(columns)
	countRow := func(row map[string]any, multiplicity int) {
		key = key[:0]
		nextAnchor := 0
		for colIdx, name := range columns {
			v, ok := sampledColumnValue(row, name)
			if !ok {
				return
			}
			start := len(key)
			key = appendSampleKeyPart(key, v)
			if nextAnchor < len(trackers) && trackers[nextAnchor].part == colIdx {
				trackers[nextAnchor].start, trackers[nextAnchor].end = start, len(key)
				nextAnchor++
			}
		}
		count := frequencies[string(key)]
		if count == nil {
			count = new(int)
			frequencies[string(key)] = count
		}
		before := *count
		if before == 1 || before == 2 {
			frequencyCounts[before]--
		}
		*count += multiplicity
		if *count <= 2 {
			frequencyCounts[*count]++
		}
		rows := int64(multiplicity)
		sampledRows += rows
		// Each row in this batch pairs with each earlier occurrence of
		// its tuple and once with every other row in the batch.
		newPairs := int64(before)*rows + rows*(rows-1)/2
		for tIdx := range trackers {
			t := &trackers[tIdx]
			group := t.groups[string(key[t.start:t.end])]
			if group == nil {
				group = new(prefixAnchorGroup)
				t.groups[string(key[t.start:t.end])] = group
			}
			group.rows += rows
			group.equalPairs += newPairs
		}
	}
	if p.batches != nil {
		for _, batch := range p.batches {
			countRow(batch.row, batch.count)
		}
	} else {
		for _, page := range stats.PageSamples {
			if page != nil {
				for _, row := range page.Rows {
					countRow(row, 1)
				}
			}
		}
	}
	singletons, doubletons := frequencyCounts[1], frequencyCounts[2]
	observed := int64(len(frequencies))
	if observed == 0 {
		return 0, 0
	}
	maxKeys = max(observed, marginalFloor, maxKeys)
	upperBound := min(maxKeys, stats.TotalRows)
	worCard := observed
	if len(columns) == 1 || (int64(len(stats.PageSamples)) < stats.TotalPages && float64(observed) < 0.8*float64(maxKeys)) {
		worCard = min(estimateDistinctFromCounts(observed, sampledRows, singletons, doubletons, stats.TotalRows), maxKeys)
	}
	worCard = min(worCard, stats.TotalRows)

	card := max(worCard, marginalFloor)
	if hasAnchors {
		lowerBound := min(max(observed, marginalFloor), upperBound)
		card = blendAnchoredPrefixCardinality(trackers, sampledRows, stats.TotalRows, worCard, lowerBound, upperBound)
	}
	// On a common sample projection, a coarser tuple has at most as
	// many distinct values and singletons. The WOR increment is bounded
	// by f1 * (population-sample)/sample regardless of its doubletons.
	subsetBound := stats.TotalRows
	if sampledRows == p.rows && len(trackers) == len(columns) {
		// If each anchor induces the full tuple partition, every nonempty
		// projection has identical frequencies. Equal anchor domains give
		// identical collision estimates; a smaller domain cap can only
		// reduce them.
		same := true
		for _, t := range trackers {
			if int64(len(t.groups)) != observed || t.card != trackers[0].card {
				same = false
				break
			}
		}
		if same {
			return card, card
		}
	}
	if sampledRows == p.rows && !hasAnchors {
		if sampledRows >= stats.TotalRows || int64(len(stats.PageSamples)) >= stats.TotalPages {
			subsetBound = max(observed, marginalFloor)
		} else {
			unseen := math.Ceil(float64(singletons) * float64(stats.TotalRows-sampledRows) / float64(sampledRows))
			if unseen < float64(stats.TotalRows-observed) {
				subsetBound = max(marginalFloor, observed+int64(unseen))
			}
		}
	}
	return card, subsetBound
}

type prefixAnchorGroup struct {
	rows       int64
	equalPairs int64
}

type prefixAnchorTracker struct {
	card             int64
	groups           map[string]*prefixAnchorGroup
	part, start, end int
}

// blendAnchoredPrefixCardinality evaluates every catalog-anchored column in a
// composite prefix symmetrically, smoothly blends each column's conditional
// collision occupancy estimate with the global WOR estimate in log space using
// a continuous two-factor confidence weight (repeated group count and repeated
// row share), and takes the minimum of the resulting point estimates so the result
// is invariant to column names and column permutations.
func blendAnchoredPrefixCardinality(trackers []prefixAnchorTracker, sampledRows, totalRows, worCard, lowerBound, upperBound int64) int64 {
	worClamped := min(max(worCard, lowerBound), upperBound)
	if sampledRows <= 0 || totalRows <= 0 || worClamped <= 0 {
		return worClamped
	}
	var best int64
	hasEstimate := false
	for idx := range trackers {
		t := &trackers[idx]
		if t.card <= 0 {
			continue
		}
		pCollValues := make([]float64, 0, len(t.groups))
		var repRows int64
		for _, group := range t.groups {
			if group.rows < 2 {
				continue
			}
			repRows += group.rows
			pairs := group.rows * (group.rows - 1) / 2
			pCollValues = append(pCollValues, float64(group.equalPairs)/float64(pairs))
		}
		repeatedGroups := len(pCollValues)
		if repeatedGroups == 0 {
			continue
		}
		sort.Float64s(pCollValues)
		var sumPColl float64
		for _, v := range pCollValues {
			sumPColl += v
		}
		pColl := sumPColl / float64(repeatedGroups)
		m := float64(totalRows) / float64(t.card)
		var occ float64
		switch {
		case m <= 1.0 || pColl >= 1.0:
			occ = float64(t.card)
		case pColl <= 0.0:
			occ = float64(totalRows)
		default:
			occ = float64(t.card) * (1.0 / pColl) * (1.0 - math.Pow(1.0-pColl, m))
		}
		if math.IsNaN(occ) || math.IsInf(occ, 0) {
			continue
		}
		occ = math.Min(math.Max(occ, float64(lowerBound)), float64(upperBound))

		g := float64(repeatedGroups)
		g0 := math.Min(50.0, math.Max(5.0, float64(t.card)/20.0))
		rRep := float64(repRows) / float64(sampledRows)
		const r0 = 0.08
		wG := (g * g) / (g*g + g0*g0)
		wR := (rRep * rRep) / (rRep*rRep + r0*r0)
		w := wG * wR

		blended := math.Exp(w*math.Log(math.Max(occ, 1.0)) + (1.0-w)*math.Log(math.Max(float64(worClamped), 1.0)))
		if math.IsNaN(blended) || math.IsInf(blended, 0) {
			continue
		}
		est := min(max(int64(math.Round(blended)), lowerBound), upperBound)
		if !hasEstimate || est < best {
			best = est
			hasEstimate = true
		}
	}
	if !hasEstimate {
		return worClamped
	}
	return best
}

type sampledRowBatch struct {
	row   map[string]any
	count int
}

// Group repeated rows only when subset reconciliation first asks for a
// non-leading projection. Rows equal on the entire key are interchangeable
// for every projection of it, including which parts are missing.
func (p *sampledPrefixEstimator) prepareProjection(columns []string) {
	if len(p.wideKey) == 0 || len(columns) < 2 {
		return
	}
	for i, name := range columns {
		if !strings.EqualFold(p.wideKey[i], name) {
			p.batches = groupSampleRows(p.stats.PageSamples, p.wideKey)
			p.wideKey = nil
			return
		}
	}
}

func groupSampleRows(pages []*PageSample, columns []string) []sampledRowBatch {
	names := make([]string, len(columns))
	for i, name := range columns {
		names[i] = strings.ToLower(name)
	}
	byKey := make(map[string]int)
	var batches []sampledRowBatch
	var key []byte
	for _, page := range pages {
		if page == nil {
			continue
		}
		for _, row := range page.Rows {
			key = key[:0]
			for _, name := range names {
				if value, present := sampledColumnValue(row, name); present {
					key = appendSampleKeyPart(key, value)
				} else {
					// appendSampleKeyPart uses 0 for NULL and 1 for a framed value.
					key = append(key, 2)
				}
			}
			if i, exists := byKey[string(key)]; exists {
				batches[i].count++
			} else {
				byKey[string(key)] = len(batches)
				batches = append(batches, sampledRowBatch{row: row, count: 1})
			}
		}
	}
	return batches
}
