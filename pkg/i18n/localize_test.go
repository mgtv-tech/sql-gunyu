package i18n

import (
	"testing"
	"testing/fstest"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
)

func TestCatalogLoadTranslateFilesFSSkipsEmptyAndNormalizesLanguage(t *testing.T) {
	catalog := NewCatalog()
	fsys := fstest.MapFS{
		"zh.toml": &fstest.MapFile{Data: []byte(`
[Greeting]
other = "你好 {{.Name}}"
`)},
	}
	if err := catalog.LoadTranslateFilesFS(fsys, "", "zh.toml"); err != nil {
		t.Fatalf("load translations from fs: %v", err)
	}

	msg := &goi18n.Message{ID: "Greeting", Other: "Hello {{.Name}}"}
	got := catalog.Localize("zh-CN", msg, map[string]any{"Name": "SQL"})
	if got != "你好 SQL" {
		t.Fatalf("localized message=%q, want zh translation via normalized language", got)
	}
}

func TestCatalogLocalizeFallsBackToDefaultMessage(t *testing.T) {
	catalog := NewCatalog()
	msg := &goi18n.Message{ID: "MissingMessage", Other: "Default {{.Name}}"}

	got := catalog.Localize("not-a-valid-language-tag", msg, map[string]any{"Name": "SQL"})
	if got != "Default SQL" {
		t.Fatalf("fallback message=%q, want default message with template data", got)
	}
}

func TestLocalizeWithCatalogUsesProvidedCatalogAndNilFallsBackToDefault(t *testing.T) {
	catalog := NewCatalog()
	fsys := fstest.MapFS{
		"zh.toml": &fstest.MapFile{Data: []byte(`
[ScopedMessage]
other = "局部翻译"
`)},
	}
	if err := catalog.LoadTranslateFileFS(fsys, "zh.toml"); err != nil {
		t.Fatalf("load scoped translation: %v", err)
	}

	msg := &goi18n.Message{ID: "ScopedMessage", Other: "Default scoped"}
	if got := LocalizeWithCatalog(catalog, "zh", msg, nil); got != "局部翻译" {
		t.Fatalf("provided catalog localized to %q", got)
	}
	if got := LocalizeWithCatalog(nil, "zh", msg, nil); got != "Default scoped" {
		t.Fatalf("nil catalog fallback localized to %q", got)
	}
}
