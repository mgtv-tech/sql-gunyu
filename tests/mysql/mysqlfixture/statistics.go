package mysqlfixture

import (
	"database/sql/driver"
	"encoding/json"

	"git.imgo.tv/ft/sql-gunyu/tests/mysql/testkit"
	"github.com/DATA-DOG/go-sqlmock"
)

const histogramConfigQuery = `SELECT
 HISTOGRAM->>'$."number-of-buckets-specified"' AS buckets_specified,
 JSON_LENGTH(HISTOGRAM->>'$."buckets"') AS buckets_created
 FROM information_schema.column_statistics
 WHERE SCHEMA_NAME = ? AND TABLE_NAME = ? LIMIT 1`

// The profile supplies raw rows; the production collector computes all NDVs,
// histograms, index statistics, and candidate decisions. No core result is mocked.
func expectSampledStatistics(m sqlmock.Sqlmock, t testkit.Table, s testkit.TableStatistics) {
	p := s.Sample
	table := "`" + t.Database + "`.`" + t.Name + "`"
	column := "`" + p.Column + "`"
	m.ExpectQuery("SELECT MIN(" + column + ") as min_val, MAX(" + column + ") as max_val FROM " + table).
		WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(p.Min, p.Max)).RowsWillBeClosed()
	columns := make([]string, len(t.Columns))
	for i, c := range t.Columns {
		columns[i] = c.Name
	}
	// Pin the externally visible 8.x request budget rather than importing the
	// sampler constant: changing the production budget must fail this contract.
	for page := 0; page < 100; page++ {
		rows := sqlmock.NewRows(columns)
		for _, group := range p.Rows {
			values := make([]driver.Value, len(group.Values))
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
				} else {
					var v string
					if err := json.Unmarshal(raw, &v); err != nil {
						panic(err)
					}
					values[i] = v
				}
			}
			for n := 0; n < group.Count; n++ {
				rows.AddRow(values...)
			}
		}
		m.ExpectQuery("SELECT * FROM "+table+" WHERE "+column+" >= ? AND "+column+" <= ? LIMIT ?").
			WithArgs(p.Min, p.Max, 1000).WillReturnRows(rows).RowsWillBeClosed()
	}
	m.ExpectQuery(histogramConfigQuery).WithArgs(t.Database, t.Name).WillReturnRows(
		sqlmock.NewRows([]string{"buckets_specified", "buckets_created"}).AddRow("100", "2")).RowsWillBeClosed()
	m.ExpectQuery("SELECT @@innodb_buffer_pool_size").WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(134217728)).RowsWillBeClosed()
	m.ExpectQuery("SELECT @@join_buffer_size AS join_buffer_size, @@read_rnd_buffer_size AS read_rnd_buffer_size").
		WillReturnRows(sqlmock.NewRows([]string{"join_buffer_size", "read_rnd_buffer_size"}).AddRow(262144, 262144)).RowsWillBeClosed()
	m.ExpectQuery("SELECT @@eq_range_index_dive_limit").WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(200)).RowsWillBeClosed()
	m.ExpectQuery("SELECT @@optimizer_switch").WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow("index_merge=on,mrr=on,mrr_cost_based=on")).RowsWillBeClosed()
}
