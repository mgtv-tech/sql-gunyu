package mysqltestenv

import "testing"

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

func clearTestEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		IntegrationDSNEnv,
		ShadowDSNEnv,
		"CUSTOM_MYSQL_DSN",
	} {
		t.Setenv(name, "")
	}
}
