package db

import (
	"context"
	"errors"
	"reflect"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestCapturePlanningContextAndStableIdentity(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })

	mock.ExpectQuery(regexp.QuoteMeta(planningContextSQL)).WillReturnRows(
		sqlmock.NewRows([]string{"server_version_num", "server_version", "database_oid", "role_oid", "search_path", "row_security"}).
			AddRow(170002, "17.2", 5, 10, `"$user", public`, "on"),
	)
	mock.ExpectQuery(regexp.QuoteMeta(searchPathSQL)).WillReturnRows(
		sqlmock.NewRows([]string{"oid", "name", "ordinality"}).
			AddRow(2200, "public", 2).
			AddRow(16384, "app", 1),
	)
	mock.ExpectQuery(regexp.QuoteMeta(plannerSettingsSQL)).WillReturnRows(
		sqlmock.NewRows([]string{"name", "setting", "unit"}).
			AddRow("work_mem", "4096", "kB").
			AddRow("random_page_cost", "4", ""),
	)

	got, err := CapturePlanningContext(context.Background(), database)
	if err != nil {
		t.Fatalf("CapturePlanningContext: %v", err)
	}
	if got.ServerVersionNum != 170002 || got.DatabaseOID != 5 || got.EffectiveRoleOID != 10 {
		t.Fatalf("context=%#v", got)
	}
	if want := []NamespaceIdentity{{OID: 16384, Name: "app"}, {OID: 2200, Name: "public"}}; !reflect.DeepEqual(got.SearchPath, want) {
		t.Fatalf("search path order=%#v", got.SearchPath)
	}
	if got.PlannerSettings[0].Name != "random_page_cost" || got.PlannerSettings[1].Name != "work_mem" {
		t.Fatalf("planner settings not sorted: %#v", got.PlannerSettings)
	}

	left := got.Identity("postgresql/17/v1", "snapshot-a")
	reversed := got
	reversed.PlannerSettings[0], reversed.PlannerSettings[1] = reversed.PlannerSettings[1], reversed.PlannerSettings[0]
	right := reversed.Identity("postgresql/17/v1", "snapshot-a")
	if left != right {
		t.Fatalf("identity depends on settings row order\n%#v\n%#v", left, right)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestPlanningIdentityMismatchIsStructured(t *testing.T) {
	base := PlanningIdentity{
		Profile: "postgresql/17/v1", DatabaseOID: 5, EffectiveRoleOID: 10,
		SearchPathDigest: "path", PlannerSettingsDigest: "settings", SnapshotDigest: "snapshot",
	}
	tests := []struct {
		name   string
		mutate func(*PlanningIdentity)
		field  string
	}{
		{name: "profile", mutate: func(identity *PlanningIdentity) { identity.Profile = "postgresql/16/v1" }, field: "profile"},
		{name: "database", mutate: func(identity *PlanningIdentity) { identity.DatabaseOID++ }, field: "database_oid"},
		{name: "role", mutate: func(identity *PlanningIdentity) { identity.EffectiveRoleOID++ }, field: "effective_role_oid"},
		{name: "search path", mutate: func(identity *PlanningIdentity) { identity.SearchPathDigest = "other" }, field: "search_path"},
		{name: "settings", mutate: func(identity *PlanningIdentity) { identity.PlannerSettingsDigest = "other" }, field: "planner_settings"},
		{name: "snapshot", mutate: func(identity *PlanningIdentity) { identity.SnapshotDigest = "other" }, field: "snapshot"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual := base
			tt.mutate(&actual)
			err := ComparePlanningIdentities(base, actual)
			var mismatch *PlanningContextMismatchError
			if !errors.As(err, &mismatch) || mismatch.Field != tt.field {
				t.Fatalf("error=%T %#v", err, err)
			}
		})
	}
	if err := ComparePlanningIdentities(base, base); err != nil {
		t.Fatalf("equal identities mismatch: %v", err)
	}
}
