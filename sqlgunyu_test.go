package sqlgunyu

import (
	"testing"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
)

func TestNewCatalogLoadsEmbeddedCommonAndDialectLocales(t *testing.T) {
	catalog, err := NewCatalog(
		WithDialects(DialectMySQL),
		WithLanguages("zh"),
	)
	if err != nil {
		t.Fatalf("NewCatalog() error = %v", err)
	}

	commonMsg := &goi18n.Message{ID: "SQLNoSchema", Other: "No schema specified"}
	if got := catalog.Localize("zh", commonMsg, nil); got != "没有指定schema" {
		t.Fatalf("unexpected common translation: %q", got)
	}

	mysqlMsg := &goi18n.Message{ID: "SQLExplainAccessTypeAll", Other: "Worst case scenario, full table scan from start to end."}
	if got := catalog.Localize("zh", mysqlMsg, nil); got != "最坏的情况，从头到尾全表扫描。" {
		t.Fatalf("unexpected mysql translation: %q", got)
	}
}

func TestNewCatalogSupportsCommonOnlyInitialization(t *testing.T) {
	catalog, err := NewCatalog(
		WithDialects(),
		WithLanguages("zh"),
	)
	if err != nil {
		t.Fatalf("NewCatalog() error = %v", err)
	}

	commonMsg := &goi18n.Message{ID: "SQLNoSchema", Other: "No schema specified"}
	if got := catalog.Localize("zh", commonMsg, nil); got != "没有指定schema" {
		t.Fatalf("unexpected common translation: %q", got)
	}

	mysqlMsg := &goi18n.Message{ID: "SQLExplainAccessTypeAll", Other: "Worst case scenario, full table scan from start to end."}
	got := catalog.Localize("zh", mysqlMsg, nil)
	if got != mysqlMsg.Other {
		t.Fatalf("expected mysql-specific message to fall back to default, got %q", got)
	}
}

func TestNewCatalogLoadsPostgreSQLDialectLocales(t *testing.T) {
	catalog, err := NewCatalog(
		WithDialects(DialectPostgreSQL),
		WithLanguages("zh"),
	)
	if err != nil {
		t.Fatalf("NewCatalog() error = %v", err)
	}

	commonMsg := &goi18n.Message{ID: "SQLNoSchema", Other: "No schema specified"}
	if got := catalog.Localize("zh", commonMsg, nil); got != "没有指定schema" {
		t.Fatalf("unexpected common translation: %q", got)
	}

	pgMsg := &goi18n.Message{ID: "PostgreSQLSupportNotImplemented", Other: "PostgreSQL support is not implemented."}
	if got := catalog.Localize("zh", pgMsg, nil); got != "PostgreSQL 支持尚未实现。" {
		t.Fatalf("unexpected postgresql translation: %q", got)
	}
}
