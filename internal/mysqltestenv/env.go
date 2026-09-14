// Package mysqltestenv centralizes environment-variable names used by optional
// MySQL integration tests and test utilities.
package mysqltestenv

import (
	"fmt"
	"net"
	"os"
	"strings"

	gomysql "github.com/go-sql-driver/mysql"
)

const (
	// IntegrationDSNEnv is the canonical DSN variable for tests that may alter a
	// disposable MySQL schema.
	IntegrationDSNEnv = "SQL_GUNYU_MYSQL_TEST_DSN"
	// ShadowDSNEnv is the canonical DSN variable for shadow-plan tests that
	// create and remove invisible indexes.
	ShadowDSNEnv = "SQL_GUNYU_MYSQL_SHADOW_DSN"
	// AllowRemoteDDLEnv explicitly permits destructive test helpers to connect
	// to a remote disposable schema. It is false unless set to "1" or "true".
	AllowRemoteDDLEnv = "SQL_GUNYU_MYSQL_ALLOW_REMOTE_DDL"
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

// AllowRemoteDDL reports whether remote DDL has been explicitly authorized for
// MySQL test helpers. A disposable schema name is still required.
func AllowRemoteDDL() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(AllowRemoteDDLEnv))) {
	case "1", "true":
		return true
	default:
		return false
	}
}

// ValidateMutationTarget validates a DSN before a test helper can execute DDL
// or DML. It deliberately omits the DSN from errors so credentials cannot leak.
func ValidateMutationTarget(dsn string, allowRemote bool) (*gomysql.Config, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, fmt.Errorf("mysql mutation target DSN is empty")
	}
	cfg, err := gomysql.ParseDSN(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse mysql mutation target DSN: %w", err)
	}
	if strings.TrimSpace(cfg.DBName) == "" {
		return nil, fmt.Errorf("mysql mutation target must include a database name")
	}
	if !IsDisposableSchema(cfg.DBName) {
		return nil, fmt.Errorf("mysql mutation target database %q is not recognizably disposable", cfg.DBName)
	}
	if !IsLocalConfig(cfg) && !allowRemote {
		return nil, fmt.Errorf("mysql mutation target is remote; set %s only for an authorized disposable database", AllowRemoteDDLEnv)
	}
	return cfg, nil
}

// IsLocalConfig reports whether a MySQL config uses a Unix socket or loopback
// TCP address.
func IsLocalConfig(cfg *gomysql.Config) bool {
	if cfg == nil {
		return false
	}
	if strings.HasPrefix(strings.ToLower(cfg.Net), "unix") {
		return true
	}
	host := strings.TrimSpace(cfg.Addr)
	if parsedHost, _, err := net.SplitHostPort(host); err == nil {
		host = parsedHost
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// IsDisposableSchema conservatively recognizes database names that visibly
// identify a test, shadow, scratch, benchmark, or temporary schema.
func IsDisposableSchema(schema string) bool {
	tokens := strings.FieldsFunc(strings.ToLower(strings.TrimSpace(schema)), func(r rune) bool {
		return r == '_' || r == '-' || r == '.'
	})
	for _, token := range tokens {
		switch token {
		case "test", "testing", "shadow", "scratch", "sandbox", "benchmark", "bench", "temp", "tmp":
			return true
		}
	}
	return false
}

func configuredDSN(name string) (dsn, source string) {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value, name
	}
	return "", ""
}
