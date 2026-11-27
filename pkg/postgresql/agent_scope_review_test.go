package postgresql

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestRelationRequestsRespectCTEVisibility(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		count     int
	}{
		{"out of scope table", `SELECT * FROM q, (WITH q AS (SELECT 1) SELECT * FROM q) nested`, 1},
		{"nonrecursive own body", `WITH q AS (SELECT * FROM q) SELECT * FROM q`, 1},
		{"later sibling", `WITH earlier AS (SELECT * FROM q), q AS (SELECT 1) SELECT * FROM earlier`, 1},
		{"preceding sibling", `WITH q AS (SELECT 1), later AS (SELECT * FROM q) SELECT * FROM later`, 0},
		{"recursive later sibling", `WITH RECURSIVE earlier AS (SELECT * FROM q), q AS (SELECT 1) SELECT * FROM earlier`, 0},
		{"recursive own body", `WITH RECURSIVE q(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM q WHERE n<10) SELECT * FROM q`, 0},
		{"qualified table", `WITH q AS (SELECT 1) SELECT * FROM public.q`, 1},
		{"nested shadow", `WITH q AS (SELECT 1) SELECT * FROM (WITH q AS (SELECT * FROM q) SELECT * FROM q) nested`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := parser.Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			requests := relationRequests(statement)
			if len(requests) != tc.count {
				t.Fatalf("requests=%#v, want %d", requests, tc.count)
			}
			for _, request := range requests {
				if request.Name != "q" {
					t.Fatalf("unexpected physical relation: %#v", request)
				}
			}
		})
	}
}

func TestRelationRequestsRetainWriteTargetsShadowedByCTEs(t *testing.T) {
	statement, err := parser.Parse(`WITH events AS (SELECT 7 AS id) INSERT INTO events(id) SELECT id FROM events`)
	if err != nil {
		t.Fatal(err)
	}
	requests := relationRequests(statement)
	if len(requests) != 1 || requests[0].Name != "events" {
		t.Fatalf("write target metadata request missing: %#v", requests)
	}
}
