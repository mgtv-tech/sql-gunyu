package main

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func qualificationMeasure(ctx context.Context, conn *sql.DB, query string) (timing, error) {
	ordered, err := queryHasResultOrder(query)
	if err != nil {
		return timing{}, err
	}
	result := timing{OrderSensitive: ordered}
	for run := 0; run < 8; run++ {
		start := time.Now()
		rows, checksum, err := consumeQuery(ctx, conn, query, ordered)
		if err != nil {
			return timing{}, err
		}
		elapsed := float64(time.Since(start).Microseconds()) / 1000
		if run > 0 && (result.Rows != rows || result.Checksum != checksum) {
			return timing{}, fmt.Errorf("result changed between repetitions")
		}
		result.Rows, result.Checksum = rows, checksum
		if run > 0 {
			result.Runs = append(result.Runs, elapsed)
		}
	}
	result.summarize()
	return result, nil
}

func TestQualificationMeasurementRejectsChangedResults(t *testing.T) {
	for _, changed := range []bool{false, true} {
		conn, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		runs := 8
		if changed {
			runs = 2
		}
		for i := 0; i < runs; i++ {
			value := 1
			if changed && i == 1 {
				value = 2
			}
			mock.ExpectQuery("SELECT id FROM fixture").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(value))
		}
		result, err := qualificationMeasure(context.Background(), conn, "SELECT id FROM fixture")
		if changed && err == nil {
			t.Fatal("measurement accepted changed query results")
		}
		if !changed && (err != nil || len(result.Runs) != 7 || result.Rows != 1 || result.Checksum == "") {
			t.Fatalf("incomplete measurement: %+v %v", result, err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
		conn.Close()
	}
}
