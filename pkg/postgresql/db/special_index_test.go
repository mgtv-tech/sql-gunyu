package db

import (
	"context"
	"errors"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestSpecialIndexCatalogSingleReadOnlyQuery(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	// This test proves query count/decoding, not server catalog behavior.
	mock.ExpectQuery(regexp.QuoteMeta(specialIndexCapabilitiesSQL)).WithArgs("{10,20}").WillReturnRows(sqlmock.NewRows([]string{"immutable", "visible", "collations", "opclasses"}).AddRow(true, false, `[100]`, `[{"Schema":"extensions","Name":"gin_trgm_ops","Method":"gin"}]`))
	oids := []uint32{20, 10, 20}
	proof, err := CollectSpecialIndexCapabilities(context.Background(), database, oids)
	if err != nil {
		t.Fatal(err)
	}
	if !proof.LowerImmutable || proof.LowerVisible || !reflect.DeepEqual(proof.DeterministicCollations, []uint32{100}) || len(proof.TrigramOpclasses) != 1 || proof.TrigramOpclasses[0].Schema != "extensions" || !reflect.DeepEqual(oids, []uint32{20, 10, 20}) {
		t.Fatalf("proof=%+v oids=%v", proof, oids)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{"p.provolatile = 'i'", "p.proargtypes = '25'", "pg_function_is_visible", "collisdeterministic", "d.deptype = 'e'", "e.extname = 'pg_trgm'", "o.opcintype = 25", "has_schema_privilege"} {
		if !strings.Contains(specialIndexCapabilitiesSQL, required) {
			t.Fatalf("missing proof clause: %s", required)
		}
	}
	if !strings.HasPrefix(specialIndexCapabilitiesSQL, "SELECT") {
		t.Fatal("not a read-only query")
	}
}

func TestSpecialIndexCatalogErrorsAndMissingEvidence(t *testing.T) {
	cause := errors.New("catalog denied")
	for _, tc := range []struct {
		name, collations, ops string
		queryErr              error
		wantError             bool
	}{
		{"uninstalled", `[]`, `[]`, nil, false},
		{"permission", "", "", cause, true},
		{"bad collation JSON", `[`, `[]`, nil, true},
		{"bad operator JSON", `[]`, `[`, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer database.Close()
			query := mock.ExpectQuery(regexp.QuoteMeta(specialIndexCapabilitiesSQL)).WithArgs("{10}")
			if tc.queryErr != nil {
				query.WillReturnError(tc.queryErr)
			} else {
				query.WillReturnRows(sqlmock.NewRows([]string{"immutable", "visible", "collations", "opclasses"}).AddRow(false, false, tc.collations, tc.ops))
			}
			proof, err := CollectSpecialIndexCapabilities(context.Background(), database, []uint32{10})
			if (err != nil) != tc.wantError {
				t.Fatalf("proof=%+v err=%v", proof, err)
			}
			if tc.queryErr != nil && !errors.Is(err, cause) {
				t.Fatalf("lost cause: %v", err)
			}
			if err == nil && (proof.LowerImmutable || len(proof.TrigramOpclasses) > 0) {
				t.Fatal("invented evidence")
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
	if proof, err := CollectSpecialIndexCapabilities(context.Background(), nil, nil); err != nil || proof != nil {
		t.Fatal("empty input must not perform I/O")
	}
	database, _, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := CollectSpecialIndexCapabilities(ctx, database, []uint32{10}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
}
