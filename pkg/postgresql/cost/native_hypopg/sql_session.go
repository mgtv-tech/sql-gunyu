package native_hypopg

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"

	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

const probeSQL = `SELECT n.nspname, e.extversion,
       EXISTS (
         SELECT 1 FROM pg_catalog.pg_proc p
         JOIN pg_catalog.pg_depend d ON d.classid = 'pg_proc'::regclass AND d.objid = p.oid
         WHERE p.pronamespace = e.extnamespace AND p.proname = 'hypopg_create_index'
           AND d.refclassid = 'pg_extension'::regclass AND d.refobjid = e.oid AND d.deptype = 'e'
       ),
       EXISTS (
         SELECT 1 FROM pg_catalog.pg_proc p
         JOIN pg_catalog.pg_depend d ON d.classid = 'pg_proc'::regclass AND d.objid = p.oid
         WHERE p.pronamespace = e.extnamespace AND p.proname = 'hypopg_reset'
           AND d.refclassid = 'pg_extension'::regclass AND d.refobjid = e.oid AND d.deptype = 'e'
       )
FROM pg_catalog.pg_extension e
JOIN pg_catalog.pg_namespace n ON n.oid = e.extnamespace
WHERE e.extname = 'hypopg'`

// SQLFactory acquires database/sql.Conn values from one PostgreSQL pool.
type SQLFactory struct {
	database *sql.DB
}

// NewSQLFactory constructs a factory for dedicated physical connections.
func NewSQLFactory(database *sql.DB) *SQLFactory {
	return &SQLFactory{database: database}
}

// Acquire implements Factory.
func (factory *SQLFactory) Acquire(ctx context.Context) (Session, error) {
	if factory == nil || factory.database == nil {
		return nil, fmt.Errorf("PostgreSQL pool is unavailable")
	}
	connection, err := factory.database.Conn(ctx)
	if err != nil {
		return nil, err
	}
	return &sqlSession{connection: connection}, nil
}

type sqlSession struct {
	connection *sql.Conn
}

func (session *sqlSession) Probe(ctx context.Context) (Extension, error) {
	if session == nil || session.connection == nil {
		return Extension{}, fmt.Errorf("HypoPG session is unavailable")
	}
	var extension Extension
	var createOK, resetOK bool
	if err := session.connection.QueryRowContext(ctx, probeSQL).Scan(&extension.Schema, &extension.Version, &createOK, &resetOK); err != nil {
		if err == sql.ErrNoRows {
			return Extension{}, fmt.Errorf("HypoPG extension is not installed")
		}
		return Extension{}, err
	}
	if !createOK || !resetOK {
		return Extension{}, fmt.Errorf("installed HypoPG extension does not own required functions")
	}
	return extension, nil
}

func (session *sqlSession) Begin(ctx context.Context) error {
	_, err := session.connection.ExecContext(ctx, "BEGIN TRANSACTION ISOLATION LEVEL REPEATABLE READ")
	return err
}

func (session *sqlSession) SaveCandidateScope(ctx context.Context) error {
	_, err := session.connection.ExecContext(ctx, "SAVEPOINT sql_gunyu_hypopg_candidates")
	return err
}

func (session *sqlSession) RestoreCandidateScope(ctx context.Context) error {
	_, err := session.connection.ExecContext(ctx, "ROLLBACK TO SAVEPOINT sql_gunyu_hypopg_candidates")
	return err
}

func (session *sqlSession) ValidatePlanningIdentity(ctx context.Context, expected pgdb.PlanningIdentity) error {
	current, err := pgdb.CapturePlanningContext(ctx, session.connection)
	if err != nil {
		return err
	}
	// The catalog digest describes the already-collected Agent evidence.
	// Only the parts derived from the database session are recaptured here.
	return pgdb.ComparePlanningIdentities(expected, current.Identity(expected.Profile, expected.SnapshotDigest))
}

func (session *sqlSession) Reset(ctx context.Context, extension Extension) error {
	_, err := session.connection.ExecContext(ctx, "SELECT "+quoteIdentifier(extension.Schema)+".hypopg_reset()")
	return err
}

func (session *sqlSession) Explain(ctx context.Context, sqlText, serverVersion string) (*pgexplain.NativePlan, error) {
	return pgexplain.Execute(ctx, session.connection, sqlText, serverVersion)
}

func (session *sqlSession) CreateIndex(ctx context.Context, extension Extension, ddl string) (uint32, string, error) {
	query := "SELECT * FROM " + quoteIdentifier(extension.Schema) + ".hypopg_create_index($1)"
	var oid int64
	var name string
	if err := session.connection.QueryRowContext(ctx, query, ddl).Scan(&oid, &name); err != nil {
		return 0, "", err
	}
	if oid <= 0 || oid > int64(^uint32(0)) {
		return 0, "", fmt.Errorf("HypoPG returned invalid index OID")
	}
	return uint32(oid), name, nil
}

func (session *sqlSession) Rollback(ctx context.Context) error {
	_, err := session.connection.ExecContext(ctx, "ROLLBACK")
	return err
}

func (session *sqlSession) Release() error {
	if session == nil || session.connection == nil {
		return nil
	}
	return session.connection.Close()
}

func (session *sqlSession) Discard() error {
	if session == nil || session.connection == nil {
		return nil
	}
	rawErr := session.connection.Raw(func(any) error { return driver.ErrBadConn })
	closeErr := session.connection.Close()
	if errors.Is(rawErr, driver.ErrBadConn) || errors.Is(rawErr, sql.ErrConnDone) {
		rawErr = nil
	}
	if errors.Is(closeErr, sql.ErrConnDone) {
		closeErr = nil
	}
	return errors.Join(rawErr, closeErr)
}

func quoteIdentifier(identifier string) string {
	return `"` + strings.ReplaceAll(identifier, `"`, `""`) + `"`
}
