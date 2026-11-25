package i18n

import (
	"fmt"
	"sync"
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

func TestCatalogLocalizersOnlyCreatedForLoadedLanguages(t *testing.T) {
	catalog := NewCatalog()
	if got := len(catalog.localizers); got != 1 {
		t.Fatalf("fresh catalog localizers=%d, want 1 (default en only)", got)
	}

	fsys := fstest.MapFS{
		"zh.toml": &fstest.MapFile{Data: []byte(`
[Greeting]
other = "你好 {{.Name}}"
`)},
		"fr.toml": &fstest.MapFile{Data: []byte(`
[Greeting]
other = "Bonjour {{.Name}}"
`)},
		"zh-TW.toml": &fstest.MapFile{Data: []byte(`
[Greeting]
other = "哈囉 {{.Name}}"
`)},
	}
	if err := catalog.LoadTranslateFilesFS(fsys, "zh.toml", "fr.toml", "zh-TW.toml"); err != nil {
		t.Fatalf("load translations: %v", err)
	}

	before := len(catalog.localizers)
	msg := &goi18n.Message{ID: "Greeting", Other: "Hello {{.Name}}"}
	args := map[string]any{"Name": "SQL"}

	// Loaded languages (exact and regional variants) resolve cleanly.
	for _, tc := range []struct {
		lang string
		want string
	}{
		{"en", "Hello SQL"},
		{"en-US", "Hello SQL"},
		{"zh", "你好 SQL"},
		{"zh-CN", "你好 SQL"},
		{"zh-TW", "哈囉 SQL"},
		{"fr", "Bonjour SQL"},
		{"fr-FR", "Bonjour SQL"},
	} {
		if got := catalog.Localize(tc.lang, msg, args); got != tc.want {
			t.Fatalf("Localize(%q) = %q, want %q", tc.lang, got, tc.want)
		}
	}

	// Unloaded, invalid, Accept-Language, and private-use tags fall back to default
	// English without mutating catalog.localizers.
	for i := 0; i < 64; i++ {
		for _, lang := range []string{
			fmt.Sprintf("not-a-valid-language-%d", i),
			fmt.Sprintf("en-US,en;q=0.9,zh;q=0.%d", i%10),
			fmt.Sprintf("x-private-%d", i),
			"de",
			"ja-JP",
		} {
			if got := catalog.Localize(lang, msg, args); got != "Hello SQL" {
				t.Fatalf("Localize(%q) = %q, want fallback %q", lang, got, "Hello SQL")
			}
		}
	}

	if got := len(catalog.localizers); got != before {
		t.Fatalf("catalog.localizers grew from %d to %d after unloaded/invalid requests", before, got)
	}
}

func TestCatalogLocalizeNilMessageReturnsEmpty(t *testing.T) {
	catalog := NewCatalog()
	if got := catalog.Localize("en", nil, nil); got != "" {
		t.Fatalf("Localize(nil) = %q, want empty string", got)
	}
}

func TestCatalogConcurrentLoadAndLocalize(t *testing.T) {
	catalog := NewCatalog()
	fsys := fstest.MapFS{
		"zh.toml": &fstest.MapFile{Data: []byte(`
[ConcurrentMsg]
other = "并发 {{.N}}"
`)},
	}
	msg := &goi18n.Message{ID: "ConcurrentMsg", Other: "Concurrent {{.N}}"}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				_ = catalog.Localize("zh-CN", msg, map[string]any{"N": id})
				_ = catalog.Localize(fmt.Sprintf("invalid-%d-%d", id, j), msg, map[string]any{"N": id})
			}
		}(i)
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if err := catalog.LoadTranslateFileFS(fsys, "zh.toml"); err != nil {
					t.Errorf("LoadTranslateFileFS failed: %v", err)
				}
			}
		}()
	}
	wg.Wait()
}
