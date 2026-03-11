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
//  // Initialize with default settings (all dialects and languages)
//  if err := sqlgunyu.Init(); err != nil {
//      log.Fatal(err)
//  }
//
//  // Initialize with specific dialects and languages
//  if err := sqlgunyu.Init(
//      sqlgunyu.WithDialects(sqlgunyu.DialectMySQL),
//      sqlgunyu.WithLanguages("zh"),
//  ); err != nil {
//      log.Fatal(err)
//  }
//
//  // Create a custom catalog
//  catalog, err := sqlgunyu.NewCatalog(
//      sqlgunyu.WithDialects(sqlgunyu.DialectMySQL),
//  )
//  if err != nil {
//      log.Fatal(err)
//  }
//
// Supported dialects:
// - MySQL
//
// Supported languages:
// - Chinese (zh)
//
// Note: This package embeds locale files for built-in dialects and languages.
// Custom translation files can be loaded using the WithFiles option.
package sqlgunyu
