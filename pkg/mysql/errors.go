package mysql

import (
	"errors"

	sqlgunyu "git.imgo.tv/ft/sql-gunyu"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer"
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
