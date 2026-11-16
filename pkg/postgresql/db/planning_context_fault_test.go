package db

import (
	"context"
	"errors"
	"reflect"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestPlanningContextFaults(t *testing.T) {
	for _, tc := range []struct {
		id      string
		failure error
	}{{"analyze.session.canceled", context.Canceled}, {"analyze.session.deadline", context.DeadlineExceeded}, {"analyze.session.permission", &pgconn.PgError{Code: "42501", Message: "insufficient privilege"}}} {
		t.Run(tc.id, func(t *testing.T) {
			database, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = database.Close() })
			mock.ExpectQuery(regexp.QuoteMeta(planningContextSQL)).WillReturnError(tc.failure)
			planning, err := CapturePlanningContext(context.Background(), database)
			if !errors.Is(err, tc.failure) || !reflect.DeepEqual(planning, PlanningContext{}) {
				t.Fatalf("partial planning identity escaped failure: context=%+v error=%v", planning, err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
