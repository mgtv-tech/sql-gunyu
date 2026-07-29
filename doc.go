// Package sqlgunyu provides SQL parsing, analysis, and optimization capabilities
// with internationalization support for different SQL dialects.
//
// This package serves as the main entry point for the sql-gunyu library, offering
// functionality for:
// - SQL parsing and analysis
// - Query optimization
// - Cost estimation
// - Internationalization (i18n) support for different SQL dialects
//
// Example usage:
//
//	// Create a custom catalog for one dialect (recommended for runtime isolation)
//	catalog, err := sqlgunyu.NewCatalog(
//	    sqlgunyu.WithDialects(sqlgunyu.DialectMySQL),
//	    sqlgunyu.WithLanguages("zh", "en"),
//	)
//	if err != nil {
//	    log.Fatal(err)
//	}
//
//	// Optional: initialize the shared default catalog.
//	// Prefer explicit dialect/language scopes to avoid loading unnecessary locales.
//	if err := sqlgunyu.Init(
//	    sqlgunyu.WithDialects(sqlgunyu.DialectMySQL),
//	    sqlgunyu.WithLanguages("zh", "en"),
//	); err != nil {
//	    log.Fatal(err)
//	}
//
// Supported dialects:
//   - MySQL
//   - PostgreSQL 16 and 17
//
// Supported languages:
//   - English (en)
//   - Chinese (zh)
//
// Note: This package embeds locale files for built-in dialects and languages.
// Custom translation files can be loaded using the WithFiles option.
// For multi-dialect applications, prefer catalog-per-dialect to avoid key collisions.
package sqlgunyu
