package mysqlfixture

import (
	"database/sql/driver"
	"encoding/json"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/testkit"
)

const histogramConfigQuery = `SELECT
 HISTOGRAM->>'$."number-of-buckets-specified"' AS buckets_specified,
 JSON_LENGTH(HISTOGRAM->>'$."buckets"') AS buckets_created
 FROM information_schema.column_statistics
 WHERE SCHEMA_NAME = ? AND TABLE_NAME = ? LIMIT 1`

// The profile supplies raw rows; the production collector computes all NDVs,
// histograms, index statistics, and candidate decisions. No core result is mocked.
func expectSampledStatistics(m sqlmock.Sqlmock, t testkit.Table, s testkit.TableStatistics) {
	expectSampledStatisticsWithBufferRequest(m, t, s, func() {
		m.ExpectQuery("SELECT @@innodb_buffer_pool_size").WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(134217728)).RowsWillBeClosed()
	})
}

func expectSampledStatisticsWithBufferRequest(m sqlmock.Sqlmock, t testkit.Table, s testkit.TableStatistics, expectBuffer func()) {
	p := s.Sample
	table := "`" + t.Database + "`.`" + t.Name + "`"
	column := "`" + p.Column + "`"
	m.ExpectQuery("SELECT MIN(" + column + ") as min_val, MAX(" + column + ") as max_val FROM " + table).
		WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(p.Min, p.Max)).RowsWillBeClosed()
	columns := make([]string, len(t.Columns))
	keyColIdx := -1
	for i, c := range t.Columns {
		columns[i] = c.Name
		if c.Name == p.Column {
			keyColIdx = i
		}
	}
	// Pin the externally visible 8.x request budget (up to 20 disjoint windows,
	// converging to distinct integer keys when max-min < 20) rather than importing
	// the sampler constant: changing the production budget must fail this contract.
	const maxSampleWindows = 20
	windowCount := maxSampleWindows
	converged := p.Max >= p.Min && p.Max-p.Min < maxSampleWindows
	if converged {
		windowCount = int(p.Max-p.Min) + 1
	}
	for page := 0; page < windowCount; page++ {
		rows := sqlmock.NewRows(columns)
		windowStart, windowEnd := p.Min, p.Max
		if converged {
			windowStart = p.Min + int64(page)
			windowEnd = windowStart
		}
		for _, group := range p.Rows {
			values := make([]driver.Value, len(group.Values))
			var keyVal int64
			hasKeyVal := false
			for i, raw := range group.Values {
				if string(raw) == "null" {
					continue
				}
				if t.Columns[i].Type == "bigint" {
					var v int64
					if err := json.Unmarshal(raw, &v); err != nil {
						panic(err)
					}
					values[i] = v
					if i == keyColIdx {
						keyVal = v
						hasKeyVal = true
					}
				} else {
					var v string
					if err := json.Unmarshal(raw, &v); err != nil {
						panic(err)
					}
					values[i] = v
				}
			}
			if converged && hasKeyVal && (keyVal < windowStart || keyVal > windowEnd) {
				continue
			}
			for n := 0; n < group.Count; n++ {
				rows.AddRow(values...)
			}
		}
		query := m.ExpectQuery("SELECT * FROM " + table + " WHERE " + column + " >= ? AND " + column + " <= ? LIMIT ?")
		if converged {
			query.WithArgs(windowStart, windowEnd, 1000).WillReturnRows(rows).RowsWillBeClosed()
		} else {
			query.WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), 1000).WillReturnRows(rows).RowsWillBeClosed()
		}
	}
	expectPostSamplingStatistics(m, t, expectBuffer)
}

func expectPostSamplingStatistics(m sqlmock.Sqlmock, t testkit.Table, expectBuffer func()) {
	m.ExpectQuery(histogramConfigQuery).WithArgs(t.Database, t.Name).WillReturnRows(
		sqlmock.NewRows([]string{"buckets_specified", "buckets_created"}).AddRow("100", "2")).RowsWillBeClosed()
	expectBuffer()
	m.ExpectQuery("SELECT @@join_buffer_size AS join_buffer_size, @@read_rnd_buffer_size AS read_rnd_buffer_size").
		WillReturnRows(sqlmock.NewRows([]string{"join_buffer_size", "read_rnd_buffer_size"}).AddRow(262144, 262144)).RowsWillBeClosed()
	m.ExpectQuery("SELECT @@eq_range_index_dive_limit").WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(200)).RowsWillBeClosed()
	m.ExpectQuery("SELECT @@optimizer_switch AS optimizer_switch, @@SESSION.max_heap_table_size AS max_heap_table_size").WillReturnRows(sqlmock.NewRows([]string{"optimizer_switch", "max_heap_table_size"}).AddRow("index_merge=on,mrr=on,mrr_cost_based=on", 16777216)).RowsWillBeClosed()
}
