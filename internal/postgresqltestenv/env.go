// Package postgresqltestenv centralizes environment variables and destructive
// PostgreSQL test safety checks. Library analysis code must never import this
// package or execute mutations.
package postgresqltestenv

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	// IntegrationDSNEnv is the canonical DSN variable for optional PostgreSQL
	// integration tests and test utilities.
	IntegrationDSNEnv = "SQL_GUNYU_POSTGRES_TEST_DSN"
	// AllowRemoteDDLEnv is the explicit opt-in for destructive remote tests.
	AllowRemoteDDLEnv = "SQL_GUNYU_POSTGRES_ALLOW_REMOTE_DDL"
	// ExpectedMajorEnv pins a connected test job to PostgreSQL 16 or 17.
	ExpectedMajorEnv = "SQL_GUNYU_POSTGRES_EXPECT_MAJOR"
)

var (
	disposableSchema = regexp.MustCompile(`^sql_gunyu_[a-z0-9_]+$`)
	managedObject    = regexp.MustCompile(`^(?:idx_pg_|sql_gunyu_)[a-z0-9_]+$`)
	explicitDBName   = regexp.MustCompile(`(?:^|\s)(?:dbname|database)\s*=`)
)

// IntegrationDSN returns the configured PostgreSQL test DSN.
func IntegrationDSN() (dsn, source string) {
	if value := strings.TrimSpace(os.Getenv(IntegrationDSNEnv)); value != "" {
		return value, IntegrationDSNEnv
	}
	return "", ""
}

// ValidateMutationTarget proves that a test DSN and schema stay within the
// explicitly selected disposable boundary. It never returns or logs the DSN.
func ValidateMutationTarget(dsn, schema string, allowRemote bool) error {
	if !disposableSchema.MatchString(schema) || len(schema) > 63 {
		return fmt.Errorf("PostgreSQL test disposable schema must match sql_gunyu_[a-z0-9_]+ and fit 63 bytes")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return fmt.Errorf("parse PostgreSQL mutation DSN failed without exposing its contents")
	}
	if !hasExplicitDatabase(dsn) {
		return fmt.Errorf("PostgreSQL mutation DSN must name an explicit database")
	}
	if config.Database == "" {
		return fmt.Errorf("PostgreSQL mutation DSN must name an explicit database")
	}
	if !allowRemote && !isLocalHost(config.Host) {
		return fmt.Errorf("remote PostgreSQL DDL is disabled; set %s=1 only for an explicitly disposable remote target", AllowRemoteDDLEnv)
	}
	return nil
}

// AllowRemoteDDL reports the separate, explicit remote-mutation opt-in.
func AllowRemoteDDL() bool {
	value := strings.TrimSpace(strings.ToLower(os.Getenv(AllowRemoteDDLEnv)))
	return value == "1" || value == "true" || value == "yes"
}

// ValidateServerMajor prevents one PostgreSQL major from satisfying another
// fixed-image job. When ExpectedMajorEnv is unset it still rejects unsupported
// server majors, preserving direct opt-in test compatibility.
func ValidateServerMajor(actual int) error {
	if actual != 16 && actual != 17 {
		return fmt.Errorf("PostgreSQL test server major %d is unsupported; want 16 or 17", actual)
	}
	raw := strings.TrimSpace(os.Getenv(ExpectedMajorEnv))
	if raw == "" {
		return nil
	}
	expected, err := strconv.Atoi(raw)
	if err != nil || (expected != 16 && expected != 17) {
		return fmt.Errorf("%s must be 16 or 17", ExpectedMajorEnv)
	}
	if actual != expected {
		return fmt.Errorf("PostgreSQL test server major is %d; expected %d", actual, expected)
	}
	return nil
}

// ValidateManagedObjectName restricts cleanup to runner-owned objects.
func ValidateManagedObjectName(name string) error {
	if !managedObject.MatchString(name) || len(name) > 63 {
		return fmt.Errorf("managed PostgreSQL object name %q is outside idx_pg_*/sql_gunyu_*", name)
	}
	return nil
}

func hasExplicitDatabase(dsn string) bool {
	trimmed := strings.TrimSpace(dsn)
	if strings.HasPrefix(trimmed, "postgres://") || strings.HasPrefix(trimmed, "postgresql://") {
		parsed, err := url.Parse(trimmed)
		return err == nil && strings.Trim(parsed.Path, "/") != ""
	}
	return explicitDBName.MatchString(trimmed)
}

func isLocalHost(host string) bool {
	if host == "" || strings.HasPrefix(host, "/") || strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}
