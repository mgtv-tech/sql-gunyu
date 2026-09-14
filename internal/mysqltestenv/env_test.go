package mysqltestenv

import (
	"strings"
	"testing"
)

func TestIntegrationDSNReadsCanonicalVariable(t *testing.T) {
	clearTestEnv(t)
	t.Setenv(IntegrationDSNEnv, "canonical")

	dsn, source := IntegrationDSN()
	if dsn != "canonical" || source != IntegrationDSNEnv {
		t.Fatalf("IntegrationDSN() = (%q, %q)", dsn, source)
	}
}

func TestIntegrationDSNReturnsEmptyWhenCanonicalVariableIsUnset(t *testing.T) {
	clearTestEnv(t)

	dsn, source := IntegrationDSN()
	if dsn != "" || source != "" {
		t.Fatalf("IntegrationDSN() = (%q, %q)", dsn, source)
	}
}

func TestIntegrationDSNFromReadsCustomVariable(t *testing.T) {
	clearTestEnv(t)
	t.Setenv("CUSTOM_MYSQL_DSN", "custom")

	dsn, source := IntegrationDSNFrom("CUSTOM_MYSQL_DSN")
	if dsn != "custom" || source != "CUSTOM_MYSQL_DSN" {
		t.Fatalf("IntegrationDSNFrom() = (%q, %q)", dsn, source)
	}
}

func TestShadowDSNReadsCanonicalVariable(t *testing.T) {
	clearTestEnv(t)
	t.Setenv(ShadowDSNEnv, "shadow")

	dsn, source := ShadowDSN()
	if dsn != "shadow" || source != ShadowDSNEnv {
		t.Fatalf("ShadowDSN() = (%q, %q)", dsn, source)
	}
}

func TestValidateMutationTarget(t *testing.T) {
	tests := []struct {
		name        string
		dsn         string
		allowRemote bool
		wantDB      string
		wantError   string
	}{
		{name: "loopback disposable", dsn: "user:secret@tcp(127.0.0.1:3306)/test_gunyu", wantDB: "test_gunyu"},
		{name: "unix disposable", dsn: "user:secret@unix(/tmp/mysql.sock)/shadow_gunyu", wantDB: "shadow_gunyu"},
		{name: "remote explicitly allowed", dsn: "user:secret@tcp(10.0.0.8:3306)/benchmark_gunyu", allowRemote: true, wantDB: "benchmark_gunyu"},
		{name: "malformed", dsn: "user:secret@tcp(127.0.0.1:3306/test_gunyu", wantError: "parse mysql mutation target DSN"},
		{name: "missing database", dsn: "user:secret@tcp(127.0.0.1:3306)/", wantError: "database name"},
		{name: "non disposable", dsn: "user:secret@tcp(127.0.0.1:3306)/production", wantError: "not recognizably disposable"},
		{name: "remote denied", dsn: "user:secret@tcp(10.0.0.8:3306)/test_gunyu", wantError: "is remote"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg, err := ValidateMutationTarget(test.dsn, test.allowRemote)
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("ValidateMutationTarget() error = %v, want substring %q", err, test.wantError)
				}
				if err != nil && strings.Contains(err.Error(), "secret") {
					t.Fatalf("validation error leaked credentials: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateMutationTarget() error = %v", err)
			}
			if cfg.DBName != test.wantDB {
				t.Fatalf("ValidateMutationTarget() database = %q, want %q", cfg.DBName, test.wantDB)
			}
		})
	}
}

func TestAllowRemoteDDLRequiresExplicitTrue(t *testing.T) {
	for _, value := range []string{"", "0", "false", "yes", "invalid"} {
		t.Setenv(AllowRemoteDDLEnv, value)
		if AllowRemoteDDL() {
			t.Fatalf("AllowRemoteDDL() = true for %q", value)
		}
	}
	for _, value := range []string{"1", "true", " TRUE "} {
		t.Setenv(AllowRemoteDDLEnv, value)
		if !AllowRemoteDDL() {
			t.Fatalf("AllowRemoteDDL() = false for %q", value)
		}
	}
}

func clearTestEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		IntegrationDSNEnv,
		ShadowDSNEnv,
		AllowRemoteDDLEnv,
		"CUSTOM_MYSQL_DSN",
	} {
		t.Setenv(name, "")
	}
}
