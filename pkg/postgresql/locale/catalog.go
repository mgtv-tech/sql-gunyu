// Package locale provides PostgreSQL-scoped message catalogs.
package locale

import (
	sqlgunyu "git.imgo.tv/ft/sql-gunyu"
	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
)

// Catalog is the shared localization catalog type.
type Catalog = sqli18n.Catalog

// NewCatalog loads only common and PostgreSQL embedded translations.
func NewCatalog() (*Catalog, error) {
	return sqlgunyu.NewCatalog(sqlgunyu.WithDialects(sqlgunyu.DialectPostgreSQL))
}
