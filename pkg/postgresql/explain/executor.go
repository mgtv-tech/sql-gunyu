package explain

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// ExplainPrefix is the only EXPLAIN form executed by the library. It omits
// ANALYZE so SELECT and DML statements are planned but never executed.
const ExplainPrefix = "EXPLAIN (FORMAT JSON, VERBOSE TRUE, SETTINGS TRUE, COSTS TRUE) "

type explainQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// Execute validates the SQL safety boundary before issuing native EXPLAIN.
func Execute(ctx context.Context, queryer explainQueryer, sqlText, serverVersion string) (*NativePlan, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := parser.Parse(sqlText); err != nil {
		return nil, err
	}
	if queryer == nil {
		return nil, fmt.Errorf("execute PostgreSQL EXPLAIN: queryer is nil")
	}
	rows, err := queryer.QueryContext(ctx, ExplainPrefix+sqlText)
	if err != nil {
		return nil, fmt.Errorf("execute PostgreSQL JSON EXPLAIN: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("read PostgreSQL JSON EXPLAIN: %w", err)
		}
		return nil, fmt.Errorf("read PostgreSQL JSON EXPLAIN: no rows")
	}
	var raw []byte
	if err := rows.Scan(&raw); err != nil {
		return nil, fmt.Errorf("scan PostgreSQL JSON EXPLAIN: %w", err)
	}
	if rows.Next() {
		return nil, fmt.Errorf("read PostgreSQL JSON EXPLAIN: multiple rows")
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read PostgreSQL JSON EXPLAIN: %w", err)
	}
	return Decode(raw, serverVersion)
}
