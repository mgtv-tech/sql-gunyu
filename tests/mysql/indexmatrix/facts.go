package indexmatrix

import (
	"fmt"
	"reflect"
	"slices"
	"sync"
)

// Facts are exact logical data observations. They are never passed to the cost
// backend or used to pre-populate an Agent prediction.
type Facts struct {
	Rows, Prefix, Qualifying, Nth, Nulls, Other, Overlap int64
	Marginals                                            [3]int64
}

type factKey struct{ id, profile, sql, role string }

var factCache sync.Map

// DataFacts independently counts the targeted logical rows, without calling
// SQL, the optimizer, or the code that builds histogram or index statistics.
func DataFacts(s Scenario) Facts {
	key := factKey{s.ID, s.Profile, s.SQL, s.Role}
	if f, ok := factCache.Load(key); ok {
		return f.(Facts)
	}
	p := profiles[s.Profile]
	if s.Group == 20 || s.Group == 16 || s.Group == 17 {
		// Independent counts for both branches of UNION ALL, including duplicates.
		f := Facts{Rows: 100000}
		e, o := tables[3], tables[1]
		for i := int64(0); i < e.rows; i++ {
			if kind := synthRow(e, p, i)[3]; (s.Group == 20 && kind == "click") || (s.Group != 20 && kind == "purchase") {
				f.Qualifying++
			}
		}
		if s.Group == 17 {
			for i := int64(0); i < e.rows; i++ {
				row := synthRow(e, p, i)
				match := row[2] == int64(2000)
				if s.Role == "negative" {
					match = row[3] == "purchase"
				}
				if match {
					f.Other++
					if row[3] == "purchase" {
						f.Overlap++
					}
				}
			}
		} else {
			for i := int64(0); i < o.rows; i++ {
				if synthRow(o, p, i)[3] == "CANCELLED" {
					f.Other++
				}
			}
		}
		factCache.Store(key, f)
		return f
	}
	i := slices.IndexFunc(tables, func(t table) bool { return t.name == s.Tables[len(s.Tables)-1] })
	t := tables[i]
	f := Facts{Rows: p.rows(t)}
	for i := int64(0); i < f.Rows; i++ {
		row := synthRow(t, p, i)
		switch t.name {
		case "orders":
			if row[7] == nil {
				f.Nulls++
			}
			if row[3] == "PAID" {
				f.Marginals[0]++
			}
			if row[4].(int64) != baseTime+(t.rows-i)*60 {
				panic("nonmonotonic order fixture")
			}
			if row[5] == int64(90) {
				f.Marginals[1]++
			}
			if row[1] == int64(1001) {
				f.Marginals[2]++
			}
			if s.Group == 10 {
				if (s.Role == "positive" && row[3] == "CANCELLED") || (s.Role == "negative" && row[3] == "PAID") {
					f.Qualifying++
				}
				continue
			}
			if (row[1] != int64(1001) && !(s.Group == 13 && s.Role == "negative")) || row[3] != "PAID" {
				continue
			}
			f.Prefix++
			if (s.Group == 1 || s.Group == 8 || s.Group == 13) && row[5] != int64(90) {
				continue
			}
			f.Qualifying++
			if f.Qualifying == 20 {
				f.Nth = f.Prefix
			}
		case "events":
			if row[2] == nil {
				f.Nulls++
			}
			if row[3] == "purchase" {
				f.Marginals[0]++
			}
			if row[3] == "view" {
				f.Marginals[1]++
			}
			if row[3] == "click" {
				f.Marginals[2]++
			}
			switch s.Group {
			case 14:
				a, b := row[2] == int64(2000), row[3] == "purchase" // COALESCE does not alter NOT NULL event_type
				if a || b {
					f.Qualifying++
				}
				if a && b {
					f.Overlap++
				}
			case 18:
				if (s.Role == "positive" && row[2] == int64(2000)) || (s.Role == "boundary" && row[2] == nil) {
					f.Qualifying++
				}
			case 9, 11:
				if row[3] == "click" {
					f.Qualifying++
				}
			case 19:
				if row[3] == "purchase" || row[3] == "click" {
					f.Qualifying++
				}
			case 5:
				if (s.Role == "positive" && row[3] == "purchase") || (s.Role == "negative" && row[3] == "view") {
					f.Qualifying++
				}
			default:
				if row[3] == "purchase" {
					f.Qualifying++
				}
			}
		case "customers":
			region, tier := row[2] == "NORTH", row[3] == int64(3)
			if region {
				f.Marginals[0]++
			}
			if tier {
				f.Marginals[1]++
			}
			if row[3] == int64(1) {
				f.Marginals[2]++
			}
			if region && tier {
				f.Qualifying++
			}
		case "order_items":
			if row[2] == int64(1) {
				f.Marginals[0]++
			}
			if row[1] == int64(1) {
				f.Qualifying++
			}
			if row[1] == int64(1) {
				f.Other++
			}
		}
	}
	factCache.Store(key, f)
	return f
}

var checkFacts = sync.OnceValue(func() error {
	want := map[string]int64{
		"01-common": 25000, "01-rare": 20, "02-early": 100000, "02-beyond": 100000, "02-at-boundary": 100000,
		"03-full": 100000, "03-mixed": 100000, "04-stream": 100000, "04-blocking": 100000,
		"05-cold": 1000, "05-hot": 95000, "06-large": 1000, "06-small": 1,
		"07-strong": 1000, "07-weak": 100, "08-front": 25000, "08-back": 25000,
		"09-covered": 4000, "09-lookup": 4000, "10-sparse": 20000, "10-dense": 200000,
		"11-absent": 4000, "11-present": 4000, "12-prefix": 100000, "12-complete": 100000,
		"13-bound": 25000, "13-unbound": 50000, "14-indexed": 1032, "14-wrapped": 1032,
		"15-low": 2, "15-high": 1010, "16-both": 1000, "16-one": 1000, "17-distinct": 1000, "17-shared": 1000,
		"18-nonnull": 32, "18-is-null": 1000, "18-equals-null": 0, "19-available": 5000, "19-missing": 5000,
		"20-complete": 4000, "20-truncated": 4000, "20-failed": 4000,
	}
	facts := map[string]Facts{}
	for _, s := range Cases() {
		f := DataFacts(s)
		q, ok := want[s.ID]
		if !ok || f.Qualifying != q {
			return fmt.Errorf("%s %s exact facts = %+v; expected %d matching rows", s.ID, s.Profile, f, q)
		}
		facts[s.ID] = f
	}
	for id, nth := range map[string]int64{"01-common": 80, "01-rare": 100000, "08-front": 20, "08-back": 75020} {
		if f := facts[id]; f.Nth != nth || f.Prefix != 100000 || f.Nulls != 24000 {
			return fmt.Errorf("%s ordered data = %+v; wanted Nth=%d", id, f, nth)
		}
	}
	if a, b := facts["07-strong"], facts["07-weak"]; a.Marginals != [3]int64{6000, 1000, 4500} || b.Marginals != a.Marginals {
		return fmt.Errorf("customers margins changed: %+v vs %+v", a, b)
	}
	if a, b := facts["06-large"], facts["06-small"]; !sameFraction(a.Qualifying, a.Rows, b.Qualifying, b.Rows) ||
		!sameFraction(a.Marginals[1], a.Rows, b.Marginals[1], b.Rows) || !sameFraction(a.Nulls, a.Rows, b.Nulls, b.Rows) {
		return fmt.Errorf("small-table changes distribution: %+v vs %+v", a, b)
	}
	if a, b := facts["15-low"], facts["15-high"]; a.Rows != 490000 || b.Rows != a.Rows || a.Other != 2 || b.Other != 1010 ||
		a.Marginals[0] != b.Marginals[0] || a.Marginals[0] < a.Rows/5 {
		return fmt.Errorf("fanout or SKU hotspot mismatch: %+v vs %+v", a, b)
	}
	if facts["18-is-null"].Nulls != 1000 || facts["14-indexed"].Overlap != 0 || facts["17-distinct"].Other != 32 ||
		facts["17-shared"].Other != 1000 || facts["17-shared"].Overlap != 1000 || facts["16-both"].Other != 20000 {
		return fmt.Errorf("NULL, OR overlap, or UNION cardinality contract violated")
	}
	return checkSnapshots()
})

func checkSnapshots() error {
	cases := Cases()
	read := func(name string) Scenario {
		return cases[slices.IndexFunc(cases, func(s Scenario) bool { return s.ID == name })]
	}
	for _, s := range Cases() {
		for _, info := range Infos(s) {
			n := info.Stats.TotalRows
			if n <= 0 && !(s.ID == "19-missing" && n == -1) {
				return fmt.Errorf("%s: missing unexpected row estimate", s.ID)
			}
			if info.PageConfig.EstimatedPages <= 0 || info.PageConfig.AvgRowLength <= 0 || n != info.Meta.Rows || n != info.PageConfig.TotalRows {
				return fmt.Errorf("%s: inconsistent row/page evidence for %s", s.ID, info.Meta.Name)
			}
			for _, c := range info.Stats.Columns {
				if c.NullCount < 0 || c.DistinctCount <= 0 || (n > 0 && c.DistinctCount+int64(c.NullCount) > n) {
					return fmt.Errorf("%s: invalid NDV or NULLs for %s.%s", s.ID, info.Meta.Name, c.Name)
				}
			}
			for _, h := range info.Stats.Histograms {
				prev := 0.0
				for _, b := range h.Buckets {
					if b.Frequency <= prev || b.Frequency > 1 {
						return fmt.Errorf("%s invalid histogram %+v", s.ID, h)
					}
					prev = b.Frequency
				}
				if !equalNumber(prev, 1) {
					return fmt.Errorf("%s: incomplete histogram %+v", s.ID, h)
				}
			}
			for _, idx := range info.Stats.Indexes {
				if len(idx.PrefixCardinalities) != len(idx.Columns) || !slices.IsSorted(idx.PrefixCardinalities) ||
					idx.PrefixCardinalities[len(idx.Columns)-1] != idx.Cardinality || idx.LeafPages <= 0 {
					return fmt.Errorf("%s: invalid prefix stats for %s: %+v", s.ID, info.Meta.Name, idx)
				}
			}
			if n > 0 && s.Agent && len(info.Stats.PageSamples) == 0 {
				return fmt.Errorf("%s: Agent fixture lacks raw sampled values", s.ID)
			}
		}
	}
	o := tables[1]
	common, rare := statsSnapshot(o, profiles["priority-common"]), statsSnapshot(o, profiles["priority-rare"])
	if !equalNumber(1-common.columns[5].hist.Buckets[0].Frequency, 0.25) ||
		!equalNumber(1-rare.columns[5].hist.Buckets[0].Frequency, 0.0002) {
		return fmt.Errorf("priority-common and priority-rare histogram masses do not match independent row counts")
	}
	common.columns = slices.Clone(common.columns)
	common.columns[5] = rare.columns[5]
	if !reflect.DeepEqual(common.columns, rare.columns) {
		return fmt.Errorf("group 01 changed non-priority statistics")
	}
	front, back := statsSnapshot(o, profiles["priority-front"]), statsSnapshot(o, profiles["priority-back"])
	if !reflect.DeepEqual(front.columns, back.columns) || !reflect.DeepEqual(front.prefix, back.prefix) {
		return fmt.Errorf("group 08 changed visible positional statistics")
	}
	items := tables[2]
	low, high := statsSnapshot(items, profile{}), statsSnapshot(items, profiles["high-fanout"])
	if low.columns[1].ndv != 240000 || high.columns[1].ndv != 48000 {
		return fmt.Errorf("invalid order_id NDV for fanout profiles: %d and %d", low.columns[1].ndv, high.columns[1].ndv)
	}
	low.columns = slices.Clone(low.columns)
	low.columns[1] = high.columns[1]
	if !reflect.DeepEqual(low.columns, high.columns) {
		return fmt.Errorf("fanout profiles change evidence for columns other than order_id")
	}
	c := tables[0]
	if !reflect.DeepEqual(statsSnapshot(c, profile{}).columns, statsSnapshot(c, profiles["weak-correlation"]).columns) {
		return fmt.Errorf("group 07 changes customer column marginals")
	}
	a, b := Infos(read("19-available"))[0], Infos(read("19-missing"))[0]
	a.Stats.TotalRows, a.Meta.Rows, a.PageConfig.TotalRows = -1, -1, -1
	if !reflect.DeepEqual(a.Stats.Histograms, b.Stats.Histograms) ||
		!reflect.DeepEqual(a.Stats.Columns, b.Stats.Columns) || !reflect.DeepEqual(a.Stats.Indexes, b.Stats.Indexes) ||
		!reflect.DeepEqual(a.Stats.PageSamples, b.Stats.PageSamples) || *a.PageConfig != *b.PageConfig {
		return fmt.Errorf("group 19 changed evidence beyond the row estimate")
	}
	a = Infos(read("05-cold"))[0]
	a.Stats.Histograms["event_type"].Buckets[0].Frequency = 0
	a.Stats.PageSamples[0].Rows[0]["id"] = -1
	b = Infos(read("05-cold"))[0]
	if b.Stats.Histograms["event_type"].Buckets[0].Frequency == 0 || b.Stats.PageSamples[0].Rows[0]["id"] == -1 {
		return fmt.Errorf("mutated stats leaked into another snapshot")
	}
	return nil
}
