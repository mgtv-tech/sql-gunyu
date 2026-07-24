// Package mysqltestenv centralizes environment-variable names used by optional
// MySQL integration tests and test utilities.
package mysqltestenv

import (
	"os"
	"strings"
)

const (
	// IntegrationDSNEnv is the canonical DSN variable for tests that may alter a
	// disposable MySQL schema.
	IntegrationDSNEnv = "SQL_GUNYU_MYSQL_TEST_DSN"
	// ShadowDSNEnv is the canonical DSN variable for shadow-plan tests that
	// create and remove invisible indexes.
	ShadowDSNEnv = "SQL_GUNYU_MYSQL_SHADOW_DSN"
)

// IntegrationDSN returns the configured general MySQL test DSN.
func IntegrationDSN() (dsn, source string) {
	return configuredDSN(IntegrationDSNEnv)
}

// IntegrationDSNFrom resolves an explicitly selected environment variable.
func IntegrationDSNFrom(preferred string) (dsn, source string) {
	preferred = strings.TrimSpace(preferred)
	if preferred == "" {
		preferred = IntegrationDSNEnv
	}
	return configuredDSN(preferred)
}

// ShadowDSN returns the configured shadow MySQL test DSN.
func ShadowDSN() (dsn, source string) {
	return configuredDSN(ShadowDSNEnv)
}

func configuredDSN(name string) (dsn, source string) {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value, name
	}
	return "", ""
}
