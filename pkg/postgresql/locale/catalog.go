// Package locale provides PostgreSQL-scoped message catalogs.
package locale

import (
	sqlgunyu "github.com/mgtv-tech/sql-gunyu"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
)

// Catalog is the shared localization catalog type.
type Catalog = sqli18n.Catalog

// NewCatalog loads only common and PostgreSQL embedded translations.
func NewCatalog() (*Catalog, error) {
	return sqlgunyu.NewCatalog(sqlgunyu.WithDialects(sqlgunyu.DialectPostgreSQL))
}
