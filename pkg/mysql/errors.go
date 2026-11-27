package mysql

import (
	"errors"

	sqlgunyu "github.com/mgtv-tech/sql-gunyu"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
)

var (
	// ErrDatabaseRequired indicates that a connected request cannot establish a
	// deterministic session database.
	ErrDatabaseRequired = errors.New("MySQL database is required")
	// ErrInvalidDatabaseName indicates an unsafe or invalid database identifier.
	ErrInvalidDatabaseName = errors.New("invalid MySQL database name")
	// ErrDatabaseSwitchFailed indicates that USE failed on the pinned connection.
	ErrDatabaseSwitchFailed = errors.New("switch MySQL database failed")
	// ErrExplainRelationAmbiguous identifies non-fatal native plan ambiguity.
	ErrExplainRelationAmbiguous = explain.ErrExplainRelationAmbiguous
)

// checkExplainCapability rejects statement types that the parser can
// positively identify as unsupported. Parser-inconclusive SQL is left to the
// database so newer server syntax is not rejected by an older parser.
func checkExplainCapability(sql string) error {
	err := optimizer.CheckExplainSupport(sql)
	if errors.Is(err, sqlgunyu.ErrExplainUnsupported) {
		return sqlgunyu.ErrExplainUnsupported
	}
	return nil
}
