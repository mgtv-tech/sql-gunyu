// Package indexmatrix contains only synthetic input and independent data oracles
// for the offline MySQL index recommendation tests.
package indexmatrix

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

const (
	// Database contains no live server or schema identity.
	Database = "index_fixture"
	// Catalog identifies the shared four-table schema.
	Catalog = "commerce-index-v1"
	// Version identifies the synthetic protocol and statistics profile.
	Version = "8.0.45"
)

// DefaultOptimizerSwitchString returns the official default MySQL
// optimizer_switch settings relevant to version (semijoin strategies,
// InnoDB index extensions, and index visibility).
func DefaultOptimizerSwitchString(version util.MySQLVersion) string {
	parts := []string{
		"semijoin=on",
		"firstmatch=on",
		"loosescan=on",
		"duplicateweedout=on",
		"materialization=on",
	}
	if version.Major < 8 || (version.Major == 8 && version.Minor == 0) {
		parts = append(parts, "block_nested_loop=on")
	}
	if version.Major > 5 || (version.Major == 5 && (version.Minor > 6 || (version.Minor == 6 && version.Patch >= 9))) {
		parts = append(parts, "use_index_extensions=on")
	}
	if version.Major >= 8 {
		parts = append(parts, "use_invisible_indexes=off")
	}
	return strings.Join(parts, ",")
}

// SemijoinSwitches returns the version-derived default optimizer_switch
// session string for the matrix catalog version.
func (s Scenario) SemijoinSwitches() string {
	return DefaultOptimizerSwitchString(util.ParseVersion(Version))
}

// Key describes a physical index in key order, independent of generated names.
type Key struct {
	Table   string
	Columns []string
}

// K identifies a physical table and ordered key columns.
func K(table string, columns ...string) Key { return Key{table, columns} }
func (k Key) String() string                { return k.Table + "(" + strings.Join(k.Columns, ",") + ")" }

type column struct {
	name, typ           string
	chars               int64
	nullable, histogram bool
}
type table struct {
	name        string
	rows, width int64
	columns     []column
}

var tables = []table{
	{"customers", 10000, 144, []column{
		{"id", "bigint", 0, false, false}, {"tenant_id", "int", 0, false, true}, {"region", "varchar", 8, false, true},
		{"tier", "int", 0, false, true}, {"email", "varchar", 128, false, false},
	}},
	{"orders", 240000, 640, []column{
		{"id", "bigint", 0, false, false}, {"tenant_id", "int", 0, false, true}, {"customer_id", "bigint", 0, false, false},
		{"status", "varchar", 12, false, true}, {"created_at", "datetime", 0, false, false}, {"priority", "int", 0, false, true},
		{"amount", "decimal", 0, false, false}, {"note", "text", 0, true, false},
	}},
	{"order_items", 490000, 64, []column{
		{"id", "bigint", 0, false, false}, {"order_id", "bigint", 0, false, false}, {"sku_id", "int", 0, false, true},
		{"quantity", "int", 0, false, true}, {"price", "decimal", 0, false, false},
	}},
	{"events", 100000, 1152, []column{
		{"id", "bigint", 0, false, false}, {"tenant_id", "int", 0, false, true}, {"user_id", "bigint", 0, true, false},
		{"event_type", "varchar", 16, false, true}, {"occurred_at", "datetime", 0, false, false}, {"payload", "text", 0, true, false},
	}},
}

type profile struct {
	period                                         int64
	position                                       string
	weakCorrelation, hotFanout, small, unknownRows bool
	existing                                       string
	review                                         string
	alternate                                      bool
	indexes                                        [2]reviewIndex
	indexCount                                     int
}

var profiles = map[string]profile{
	"priority-common":       {period: 4},
	"priority-rare":         {period: 5000},
	"priority-front":        {period: 4, position: "front"},
	"priority-back":         {period: 4, position: "back"},
	"weak-correlation":      {weakCorrelation: true},
	"high-fanout":           {hotFanout: true},
	"small-table":           {small: true},
	"missing-stats":         {unknownRows: true},
	"existing-event-index":  {existing: "event"},
	"existing-prefix-index": {existing: "prefix"},
	"existing-order-index":  {existing: "order"},
	"existing-status-index": {existing: "status"},
}

func (p profile) rows(t table) int64 {
	if p.small && t.name == "events" {
		return 100
	}
	return t.rows
}

func (p profile) index(t table) []string {
	switch {
	case p.existing == "event" && t.name == "events":
		return []string{"event_type"}
	case p.existing == "prefix" && t.name == "orders":
		return []string{"tenant_id", "status"}
	case p.existing == "order" && t.name == "orders":
		return []string{"tenant_id", "status", "created_at"}
	case p.existing == "status" && t.name == "orders":
		return []string{"status"}
	}
	return nil
}

const baseTime = int64(1767225600) // 2026-01-01T00:00:00Z

// synthRow is the only row generator. Order ID grows with time; rank 1 is
// newest within each tenant/status cell. Every set of 24 orders implements
// the same joint tenant/status distribution, before applying priority.
func synthRow(t table, p profile, i int64) []any {
	r := baseRow(t, p, i)
	if p.review != "" {
		return reviewRow(t, p, i, r)
	}
	return r
}

func baseRow(t table, p profile, i int64) []any {
	switch t.name {
	case "orders":
		cell := i % 24
		status := "PAID"
		if cell%12 >= 10 {
			status = []string{"CANCELLED", "PENDING"}[cell%2]
		}
		tenant, offsetInCell, cellSize := int64(1001), cell, int64(10)
		if cell >= 12 {
			tenant = 1002 + (i/24)%12
			offsetInCell %= 12
		}
		if status != "PAID" {
			offsetInCell, cellSize = 0, 1
		}
		rank := (i/24)*cellSize + offsetInCell + 1
		period := p.period
		if period == 0 {
			period = 4
		}
		pass := rank%period == 0
		// Position variants change only the order of the same priority values.
		if p.position == "front" {
			pass = rank <= (t.rows/24*cellSize)/period
		}
		if p.position == "back" {
			pass = rank > (t.rows/24*cellSize)*(period-1)/period
		}
		priority := int64(10)
		if pass {
			priority = 90
		}
		var note any
		if i%10 != 0 {
			note = syntheticNote
		}
		return []any{t.rows - i, tenant, 1 + i%10000, status, baseTime + (t.rows-i)*60, priority, i % 20000, note}
	case "customers":
		n := i % 100
		region := "NORTH"
		if n >= 60 {
			region = "SOUTH"
		}
		if n >= 85 {
			region = "WEST"
		}
		tier := int64(1 + n%2)
		if (!p.weakCorrelation && n < 10) || (p.weakCorrelation && (n == 0 || n >= 60 && n < 69)) {
			tier = 3
		}
		// Tier 1/2 counts are kept identical across correlation profiles.
		if p.weakCorrelation && n == 69 {
			tier = 1
		}
		return []any{i + 1, 1001 + i%13, region, tier, fmt.Sprintf("c%05d@example.invalid", i+1)}
	case "order_items":
		// The base has two rows per order except for ten hot orders. The
		// high profile changes only order_id: mean fanout grows, and the
		// ten hot orders include the one probed by group 15.
		order := 1 + i/2
		if p.hotFanout {
			order = 1 + i/10
		}
		if i >= 480000 {
			start := int64(12001)
			if p.hotFanout {
				start = 1
			}
			order = start + (i-480000)%10
		}
		sku := 1 + i%20000
		if i%5 == 0 {
			sku = 1
		}
		return []any{i + 1, order, sku, 1 + i%4, i % 1000}
	case "events":
		kind := "view"
		if i%100 < 5 {
			kind = "click"
		}
		if i%100 == 0 {
			kind = "purchase"
		}
		var user any = 1 + (i/100+i%100*31)%5000
		if i%100 == 1 {
			user = nil
		}
		// Two temporal regimes: recent events are spaced more tightly.
		when := baseTime + i*3600
		if i >= 80000 {
			when = baseTime + 80000*3600 + (i-80000)*60
		}
		return []any{i + 1, 1001 + i%13, user, kind, when, syntheticPayload}
	default:
		panic("unregistered table " + t.name)
	}
}

// Visible describes what is supplied to the model, as opposed to the full
// logical row oracle. Agent snapshots also contain sparse raw page samples.
func hasMatrixSamples(s Scenario) bool {
	return s.Agent || s.Group == 7 || (s.Review != nil && s.Review.Group == "P03")
}

func Visible(s Scenario) string {
	detail := "row/page/width estimates, NDV, NULLs, marginal histograms, existing index prefix NDV"
	if hasMatrixSamples(s) {
		detail += ", synthetic sampled rows"
	}
	if s.Profile == "missing-stats" {
		detail += ", except events row estimate unavailable"
	}
	return detail
}

type columnSnapshot struct {
	ndv, nulls int64
	avg        float64
	hist       *db.Histogram
}
type snapshot struct {
	columns     []columnSnapshot
	prefix      [][]int64
	rows, width int64
	samples     [][]any
}

type snapshotID struct {
	table string
	p     profile
}

var snapshotCache sync.Map
var syntheticNote = strings.Repeat("n", 640)
var syntheticPayload = strings.Repeat("p", 1024)

func summarize(t table, p profile) snapshot {
	n := p.rows(t)
	s := snapshot{rows: n, width: t.width}
	counts := make([]map[any]int64, len(t.columns))
	lengths := make([]int64, len(t.columns))
	for i := range counts {
		counts[i] = make(map[any]int64)
	}
	keys := reviewIndexKeys(p, t.name)
	if k := p.index(t); len(k) != 0 {
		keys = append(keys, k)
	}
	prefixes := make([][]map[string]bool, len(keys))
	positions := make([][]int, len(keys))
	for i, key := range keys {
		for _, name := range key {
			pos := slices.IndexFunc(t.columns, func(c column) bool { return c.name == name })
			positions[i] = append(positions[i], pos)
			prefixes[i] = append(prefixes[i], make(map[string]bool))
		}
	}
	for i := int64(0); i < n; i++ {
		r := synthRow(t, p, i)
		for j, v := range r {
			key := v
			if p.review == "P13" && t.columns[j].name == "email" {
				key = strings.ToLower(v.(string))
			}
			counts[j][key]++
			if str, ok := v.(string); ok {
				lengths[j] += int64(len(str))
			}
		}
		for k, key := range positions {
			prefix := ""
			for j, pos := range key {
				prefix += fmt.Sprintf("%T:%q;", r[pos], fmt.Sprint(r[pos]))
				prefixes[k][j][prefix] = true
			}
		}
	}
	for _, key := range prefixes {
		var cardinalities []int64
		for _, m := range key {
			cardinalities = append(cardinalities, int64(len(m)))
		}
		s.prefix = append(s.prefix, cardinalities)
	}
	for i, c := range t.columns {
		count := counts[i]
		cs := columnSnapshot{nulls: count[nil]}
		delete(count, nil)
		cs.ndv = int64(len(count))
		if lengths[i] != 0 {
			cs.avg = float64(lengths[i]) / float64(n-cs.nulls)
		}
		if c.histogram {
			values := make([]any, 0, len(count))
			for v := range count {
				values = append(values, v)
			}
			datatype := "numeric"
			if c.typ == "varchar" || c.typ == "date" {
				datatype = "string"
			}
			slices.SortFunc(values, func(a, b any) int {
				if datatype == "string" {
					return strings.Compare(a.(string), b.(string))
				}
				if a.(int64) < b.(int64) {
					return -1
				}
				if a.(int64) > b.(int64) {
					return 1
				}
				return 0
			})
			// Keep exact singleton histograms only for bounded domains. The SKU
			// hotspot uses NDV and raw samples; a dense bucket per SKU is not useful.
			if len(values) <= 32 || (p.review != "" && len(values) <= 128) {
				h := &db.Histogram{HistogramType: "singleton", ColumnName: c.name, DataType: datatype, SamplingRate: 1}
				if p.review == "P13" && c.name == "email" {
					h.CharsetName, h.CollationName = "utf8mb4", "utf8mb4_general_ci"
				}
				var cumulative int64
				for _, v := range values {
					cumulative += count[v]
					h.Buckets = append(h.Buckets, db.HistogramBucket{LowerBound: v, UpperBound: v, Frequency: float64(cumulative) / float64(n-cs.nulls), DistinctCount: 1})
				}
				cs.hist = h
			}
		}
		s.columns = append(s.columns, cs)
	}
	// Deterministic sample without replacement; 997 is coprime to these row
	// counts. A shuffled traversal gives evidence for common values, not an
	// oracle for rare events or the order of residual matches.
	for i := int64(0); i < min(n, 2400); i++ {
		s.samples = append(s.samples, synthRow(t, p, (i*997)%n))
	}
	return s
}

func profileForTable(p profile, t table) profile {
	q := profile{}
	switch t.name {
	case "orders":
		q.period, q.position = p.period, p.position
		if q.period == 0 {
			q.period = 4
		}
	case "customers":
		q.weakCorrelation = p.weakCorrelation
	case "order_items":
		q.hotFanout = p.hotFanout
	case "events":
		q.small = p.small
	}
	if len(p.index(t)) > 0 {
		q.existing = p.existing
	}
	return q
}

func statsSnapshot(t table, p profile) snapshot {
	if p.review != "" || p.indexCount != 0 {
		p = p.forReviewTable(t)
	} else {
		p = profileForTable(p, t)
	}
	id := snapshotID{t.name, p}
	if cached, ok := snapshotCache.Load(id); ok {
		return cached.(func() snapshot)()
	}
	fn := sync.OnceValue(func() snapshot { return summarize(reviewTable(t, p), p) })
	cached, _ := snapshotCache.LoadOrStore(id, fn)
	return cached.(func() snapshot)()
}

// Infos materializes a fresh catalog and statistics snapshot. No caller can
// mutate backing profile state or another evaluation's histograms/sample maps.
func Infos(s Scenario) []*db.TableInfo {
	p := scenarioProfile(s)
	var infos []*db.TableInfo
	for _, t := range tables {
		if !slices.Contains(s.Tables, t.name) {
			continue
		}
		stats := statsSnapshot(t, p)
		t = reviewTable(t, p.forReviewTable(t))
		rows := stats.rows
		if p.unknownRows && t.name == "events" {
			rows = -1
		}
		rpp := int64(15360) / stats.width
		pages := (stats.rows + rpp - 1) / rpp
		meta := &db.TableMeta{Schema: Database, Name: t.name, Engine: "InnoDB", Rows: rows, DataLength: pages * 16384,
			ColumnMap: collections.NewMap[string, *db.TableColumnMeta](), Indexes: collections.NewMap[string, *db.TableIndexMeta]()}
		info := db.NewTableInfo(meta)
		info.PageConfig = &db.PageConfig{PageSize: 16384, FillFactor: 0.9375, AvgRowLength: stats.width, DataLength: pages * 16384,
			TotalRows: rows, UsableSpace: 15360, RowsPerPage: rpp, EstimatedPages: pages}
		version := util.ParseVersion(Version)
		info.Stats = &db.TableStats{Database: Database, Table: t.name, TotalRows: rows, TotalPages: pages, RowsPerPage: rpp,
			MySQLVersion: version, Histograms: map[string]*db.Histogram{},
			OptimizerSwitches: db.ParseOptimizerSwitchFor(s.SemijoinSwitches(), &version)}
		for i, c := range t.columns {
			columnType := c.typ
			class := db.ColumnDataTypeInt
			switch c.typ {
			case "varchar":
				columnType += "(" + strconv.FormatInt(c.chars, 10) + ")"
				class = db.ColumnDataTypeString
			case "text":
				class = db.ColumnDataTypeString
			case "decimal":
				columnType = "decimal(12,2)"
				class = db.ColumnDataTypeFloat
			case "datetime", "date":
				class = db.ColumnDataTypeOther
			}
			m := &db.TableColumnMeta{TableSchema: Database, TableName: t.name, Name: c.name, NameL: c.name, OrdinalPosition: uint64(i + 1),
				DataType: c.typ, ColumnType: columnType, DataTypeClass: class, CharacterMaximumLength: c.chars, CharacterOctetLength: 4 * c.chars,
				IsNullable: c.nullable, PrimaryKey: i == 0, UniqueKey: i == 0}
			if class == db.ColumnDataTypeString {
				m.CharacterSetName, m.CollationName = "utf8mb4", "utf8mb4_bin"
			}
			if s.Review != nil {
				reviewColumnMetadata(s, m)
			}
			meta.Columns = append(meta.Columns, m)
			meta.ColumnMap.Set(c.name, m)
			cs := stats.columns[i]
			col := &db.ColumnStats{Name: c.name, DataType: c.typ, DistinctCount: cs.ndv, NullCount: int(cs.nulls), AvgLength: cs.avg}
			info.Columns = append(info.Columns, &db.TableColumnInfo{Meta: m, Stats: col})
			info.Stats.Columns = append(info.Stats.Columns, col)
			if cs.hist != nil {
				h := *cs.hist
				h.Buckets = slices.Clone(h.Buckets)
				info.Stats.Histograms[c.name] = &h
			}
		}
		info.Stats.InitColumnsMap()
		addIndex(info, "PRIMARY", []string{"id"}, []int64{stats.rows}, true, true)
		if keys := p.index(t); len(keys) > 0 {
			addIndex(info, "existing_"+strings.Join(keys, "_"), keys, stats.prefix[0], false, true)
		}
		for i, idx := range p.reviewIndexes(t.name) {
			addIndex(info, idx.name, strings.Split(idx.columns, ","), stats.prefix[i], false, false)
			if idx.unique {
				index := info.Indexes[len(info.Indexes)-1]
				index.Stats.IsUnique = true
				for _, c := range index.Meta.Columns {
					c.IsUnique = true
				}
			}
		}
		if s.Review != nil && s.Review.Group == "P03" {
			info.Stats.EqRangeIndexDiveLimit = 4
		}
		if hasMatrixSamples(s) {
			for off := 0; off < len(stats.samples); off += 64 {
				part := stats.samples[off:min(off+64, len(stats.samples))]
				page := &db.PageSample{PageNumber: off / 64, RecordCount: len(part), ApproxBytes: int64(len(part)) * stats.width, PageSource: db.PageSampleSourceCalibratedProxy}
				for _, values := range part {
					row := make(map[string]any, len(values))
					for i, v := range values {
						if t.columns[i].typ == "datetime" {
							v = time.Unix(v.(int64), 0).UTC()
						}
						row[t.columns[i].name] = v
					}
					page.Rows = append(page.Rows, row)
				}
				info.Stats.PageSamples = append(info.Stats.PageSamples, page)
			}
			info.Stats.SampledPages = len(info.Stats.PageSamples)
			info.Stats.SamplingMethod = "synthetic"
		}
		infos = append(infos, info)
	}
	return infos
}

func addIndex(info *db.TableInfo, name string, columns []string, prefix []int64, primary, withCatalogParts bool) {
	m := &db.TableIndexMeta{Name: name, Table: info.Meta.Name}
	s := &db.IndexStats{Name: name, IsPrimary: primary, IsUnique: primary, PrefixCardinalities: slices.Clone(prefix),
		Cardinality: prefix[len(prefix)-1], KeyLength: int64(8 * len(columns)), TreeHeight: 2}
	if primary {
		s.LeafPages = info.PageConfig.EstimatedPages
	} else {
		s.LeafPages = (info.Stats.Indexes[0].Cardinality + 511) / 512
	}
	s.IndexPages = s.LeafPages + 1
	var parts map[string]db.CatalogIndexPart
	fullWidth := true
	if withCatalogParts {
		parts = make(map[string]db.CatalogIndexPart, len(columns))
	}
	for i, col := range columns {
		m.Columns = append(m.Columns, &db.IndexColMeta{IndexName: name, ColumnName: col, ColumnNameL: col, IsPrimary: primary,
			IsUnique: primary, SeqInIndex: i + 1, Cardinality: prefix[i]})
		s.Columns = append(s.Columns, &db.IndexColumn{Name: col, NameL: col, Position: i + 1})
		if withCatalogParts {
			parts[col] = db.CatalogIndexPart{FullWidth: &fullWidth, Collation: "A", IndexType: "BTREE"}
		}
	}
	index := &db.TableIndexInfo{Meta: m, Stats: s}
	if withCatalogParts {
		index = index.WithCatalogPartSnapshot(parts)
	}
	info.Meta.Indexes.Set(name, index.Meta)
	info.Indexes = append(info.Indexes, index)
	info.Stats.Indexes = append(info.Stats.Indexes, index.Stats)
	info.FirstColIndexes[columns[0]] = append(info.FirstColIndexes[columns[0]], index)
	for _, col := range columns {
		info.ColIndexes[col] = append(info.ColIndexes[col], index)
		if len(columns) > 1 {
			info.CompositeIndexCols[col] = append(info.CompositeIndexCols[col], index)
		}
	}
}

// sameFraction compares exact-count ratios without taking model estimates as an oracle.
func sameFraction(a, an, b, bn int64) bool {
	return a*bn == b*an
}

func equalNumber(a, b float64) bool { return math.Abs(a-b) < 1e-12 }
