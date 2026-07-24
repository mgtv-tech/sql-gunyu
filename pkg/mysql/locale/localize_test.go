package locale

import (
	"os"
	"path/filepath"
	"testing"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
)

func TestNewCatalogLoadsFileWithoutMutatingDefaultCatalog(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "zh.toml")
	if err := os.WriteFile(file, []byte(`
[LocaleScopedMessage]
other = "方言局部翻译"
`), 0o600); err != nil {
		t.Fatalf("write translation file: %v", err)
	}

	catalog := NewCatalog()
	if err := catalog.LoadTranslateFile(file); err != nil {
		t.Fatalf("load translation file: %v", err)
	}

	msg := &goi18n.Message{ID: "LocaleScopedMessage", Other: "Default locale"}
	if got := LocalizeWithCatalog(catalog, "zh", msg, nil); got != "方言局部翻译" {
		t.Fatalf("scoped catalog localized to %q", got)
	}
	if got := LocalizeWithCatalog(DefaultCatalog(), "zh", msg, nil); got != "Default locale" {
		t.Fatalf("default catalog should remain isolated, got %q", got)
	}
}
