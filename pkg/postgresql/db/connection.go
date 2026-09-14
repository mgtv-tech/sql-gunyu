package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// ConnectionConfig fixes session state that can alter PostgreSQL planning.
type ConnectionConfig struct {
	SearchPath []string
}

// Store owns the PostgreSQL database/sql pool and its homogeneous session
// initialization policy.
type Store struct {
	database *sql.DB
	config   ConnectionConfig
}

// Open creates a pgx/v5 database/sql pool with after-connect and reset hooks.
func Open(ctx context.Context, dsn string, config ConnectionConfig) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pgxConfig, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse PostgreSQL DSN: %w", err)
	}
	initialize := func(ctx context.Context, connection *pgx.Conn) error {
		if err := resetPlanningSession(ctx, connection, config); err != nil {
			return errors.Join(driver.ErrBadConn, err)
		}
		return nil
	}
	database := stdlib.OpenDB(
		*pgxConfig,
		stdlib.OptionAfterConnect(initialize),
		stdlib.OptionResetSession(initialize),
	)
	database.SetMaxOpenConns(5)
	database.SetMaxIdleConns(1)
	database.SetConnMaxIdleTime(2 * time.Minute)
	database.SetConnMaxLifetime(time.Hour)
	if err := database.PingContext(ctx); err != nil {
		_ = database.Close()
		return nil, fmt.Errorf("connect PostgreSQL: %w", err)
	}
	return &Store{database: database, config: config}, nil
}

// Close releases the connection pool.
func (store *Store) Close() error {
	if store == nil || store.database == nil {
		return nil
	}
	return store.database.Close()
}

// PlanningContext captures the current homogeneous pool context.
func (store *Store) PlanningContext(ctx context.Context) (PlanningContext, error) {
	if store == nil || store.database == nil {
		return PlanningContext{}, errors.New("PostgreSQL store is not connected")
	}
	return CapturePlanningContext(ctx, store.database)
}

// SQLDB returns the PostgreSQL-owned pool to sibling PostgreSQL packages. It
// must not be exposed through the public analysis DTO.
func (store *Store) SQLDB() *sql.DB {
	if store == nil {
		return nil
	}
	return store.database
}

func resetPlanningSession(ctx context.Context, connection *pgx.Conn, config ConnectionConfig) error {
	if _, err := connection.Exec(ctx, "RESET ROLE"); err != nil {
		return fmt.Errorf("reset PostgreSQL role: %w", err)
	}
	if _, err := connection.Exec(ctx, "RESET row_security"); err != nil {
		return fmt.Errorf("reset PostgreSQL row_security: %w", err)
	}
	if len(config.SearchPath) == 0 {
		if _, err := connection.Exec(ctx, "RESET search_path"); err != nil {
			return fmt.Errorf("reset PostgreSQL search_path: %w", err)
		}
		return nil
	}
	quoted := make([]string, 0, len(config.SearchPath))
	for _, schema := range config.SearchPath {
		quoted = append(quoted, quoteIdentifier(schema))
	}
	if _, err := connection.Exec(ctx, "SELECT pg_catalog.set_config('search_path', $1, false)", strings.Join(quoted, ", ")); err != nil {
		return fmt.Errorf("set PostgreSQL search_path: %w", err)
	}
	return nil
}

func quoteIdentifier(identifier string) string {
	return `"` + strings.ReplaceAll(identifier, `"`, `""`) + `"`
}
