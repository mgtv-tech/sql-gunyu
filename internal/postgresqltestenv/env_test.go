package postgresqltestenv

import (
	"strings"
	"testing"
)

func TestValidateMutationTarget(t *testing.T) {
	tests := []struct {
		name        string
		dsn         string
		schema      string
		allowRemote bool
		wantErr     string
	}{
		{name: "loopback URL", dsn: "postgres://tester@127.0.0.1:5432/sql_gunyu_test?sslmode=disable", schema: "sql_gunyu_planbench_17"},
		{name: "localhost keywords", dsn: "host=localhost port=5432 user=tester dbname=sql_gunyu_test sslmode=disable", schema: "sql_gunyu_cost_calibration"},
		{name: "unix socket", dsn: "host=/var/run/postgresql user=tester dbname=sql_gunyu_test", schema: "sql_gunyu_unix_socket"},
		{name: "remote rejected", dsn: "postgres://tester@db.example.com/sql_gunyu_test", schema: "sql_gunyu_planbench_17", wantErr: "remote PostgreSQL DDL"},
		{name: "remote explicitly allowed", dsn: "postgres://tester@db.example.com/sql_gunyu_test", schema: "sql_gunyu_planbench_17", allowRemote: true},
		{name: "missing database", dsn: "host=127.0.0.1 user=tester", schema: "sql_gunyu_planbench_17", wantErr: "database"},
		{name: "unsafe schema", dsn: "postgres://tester@127.0.0.1/sql_gunyu_test", schema: "public", wantErr: "disposable schema"},
		{name: "quoted schema injection", dsn: "postgres://tester@127.0.0.1/sql_gunyu_test", schema: `sql_gunyu_bad" CASCADE`, wantErr: "disposable schema"},
		{name: "bad DSN", dsn: "://", schema: "sql_gunyu_planbench_17", wantErr: "parse"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateMutationTarget(test.dsn, test.schema, test.allowRemote)
			if test.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("error=%v want substring %q", err, test.wantErr)
			}
		})
	}
}

func TestIntegrationDSN(t *testing.T) {
	t.Setenv(IntegrationDSNEnv, "  postgres://tester@localhost/sql_gunyu_test  ")
	dsn, source := IntegrationDSN()
	if dsn != "postgres://tester@localhost/sql_gunyu_test" || source != IntegrationDSNEnv {
		t.Fatalf("dsn=%q source=%q", dsn, source)
	}
	t.Setenv(IntegrationDSNEnv, "   ")
	if dsn, source := IntegrationDSN(); dsn != "" || source != "" {
		t.Fatalf("empty environment returned dsn=%q source=%q", dsn, source)
	}
}

func TestManagedObjectNames(t *testing.T) {
	for _, name := range []string{"idx_pg_s3_01_tenant_created", "sql_gunyu_temp_index"} {
		if err := ValidateManagedObjectName(name); err != nil {
			t.Fatalf("name %q: %v", name, err)
		}
	}
	for _, name := range []string{"", "orders_tenant_idx", `idx_pg_bad"`, "idx_pg_含中文"} {
		if err := ValidateManagedObjectName(name); err == nil {
			t.Fatalf("unsafe managed object name %q accepted", name)
		}
	}
}

func TestValidateServerMajorHonorsExplicitExpectedMajor(t *testing.T) {
	t.Setenv(ExpectedMajorEnv, "")
	if err := ValidateServerMajor(17); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name     string
		expected string
		actual   int
		wantErr  string
	}{
		{name: "PG17 match", expected: "17", actual: 17},
		{name: "PG16 match", expected: "16", actual: 16},
		{name: "major mismatch", expected: "17", actual: 16, wantErr: "expected 17"},
		{name: "invalid expected", expected: "18", actual: 17, wantErr: "must be 16 or 17"},
		{name: "unsupported actual", expected: "17", actual: 18, wantErr: "server major 18"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(ExpectedMajorEnv, test.expected)
			err := ValidateServerMajor(test.actual)
			if test.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("error=%v want substring %q", err, test.wantErr)
			}
		})
	}
}
