package sqlgunyu

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"

	"golang.org/x/text/language"

	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
)

// Catalog is the locale catalog used for message localization.
type Catalog = sqli18n.Catalog

// Dialect identifies a SQL engine family for loading dialect-specific locales.
type Dialect string

const (
	// DialectMySQL is the MySQL dialect.
	DialectMySQL Dialect = "mysql"
	// DialectPostgreSQL is the PostgreSQL dialect.
	DialectPostgreSQL Dialect = "postgresql"
	// DialectMongoDB    Dialect = "mongodb"
)

//go:embed locales/*/*.toml
var builtinLocales embed.FS

var builtinDialectDirs = map[Dialect]string{
	DialectMySQL:      "locales/mysql",
	DialectPostgreSQL: "locales/postgresql",
}

const builtinCommonDir = "locales/common"

// InitOption configures catalog initialization behavior.
type InitOption func(*initConfig)

type initConfig struct {
	dialects     []Dialect
	allDialects  bool
	languages    []string
	allLanguages bool
	catalog      *Catalog
	files        []string
}

// Init loads embedded/custom locale files into the default shared catalog.
func Init(opts ...InitOption) error {
	cfg := defaultInitConfig()
	for _, opt := range opts {
		opt(cfg)
	}
	if cfg.catalog == nil {
		cfg.catalog = sqli18n.DefaultCatalog()
	}
	return loadCatalog(cfg)
}

// NewCatalog creates a new catalog and loads embedded/custom locale files into it.
func NewCatalog(opts ...InitOption) (*Catalog, error) {
	cfg := defaultInitConfig()
	for _, opt := range opts {
		opt(cfg)
	}
	if cfg.catalog == nil {
		cfg.catalog = sqli18n.NewCatalog()
	}
	if err := loadCatalog(cfg); err != nil {
		return nil, err
	}
	return cfg.catalog, nil
}

// DefaultCatalog returns the process-wide shared i18n catalog.
func DefaultCatalog() *Catalog {
	return sqli18n.DefaultCatalog()
}

// WithDialects limits embedded locale loading to the specified dialects.
func WithDialects(dialects ...Dialect) InitOption {
	return func(cfg *initConfig) {
		cfg.allDialects = false
		cfg.dialects = append(cfg.dialects, dialects...)
	}
}

// WithAllDialects enables loading locales for all built-in dialects.
func WithAllDialects() InitOption {
	return func(cfg *initConfig) {
		cfg.allDialects = true
		cfg.dialects = nil
	}
}

// WithLanguages limits embedded locale loading to the specified languages.
func WithLanguages(langs ...string) InitOption {
	return func(cfg *initConfig) {
		cfg.allLanguages = false
		cfg.languages = append(cfg.languages, langs...)
	}
}

// WithAllLanguages enables loading all discovered built-in languages.
func WithAllLanguages() InitOption {
	return func(cfg *initConfig) {
		cfg.allLanguages = true
		cfg.languages = nil
	}
}

// WithCatalog sets the target catalog to load locale files into.
func WithCatalog(catalog *Catalog) InitOption {
	return func(cfg *initConfig) {
		cfg.catalog = catalog
	}
}

// WithFiles appends custom translation files to load after embedded locales.
func WithFiles(files ...string) InitOption {
	return func(cfg *initConfig) {
		cfg.files = append(cfg.files, files...)
	}
}

func defaultInitConfig() *initConfig {
	return &initConfig{
		allDialects:  true,
		allLanguages: true,
	}
}

func loadCatalog(cfg *initConfig) error {
	if cfg == nil {
		return errors.New("init config is nil")
	}
	if cfg.catalog == nil {
		return errors.New("catalog is nil")
	}

	dialects, err := resolveDialects(cfg)
	if err != nil {
		return err
	}
	languages, err := resolveLanguages(cfg, dialects)
	if err != nil {
		return err
	}

	for _, lang := range languages {
		if err := loadEmbeddedLocaleIfExists(cfg.catalog, path.Join(builtinCommonDir, lang+".toml")); err != nil {
			return err
		}
		for _, dialect := range dialects {
			dir := builtinDialectDirs[dialect]
			if dir == "" {
				continue
			}
			if err := loadEmbeddedLocaleIfExists(cfg.catalog, path.Join(dir, lang+".toml")); err != nil {
				return err
			}
		}
	}

	if len(cfg.files) > 0 {
		if err := cfg.catalog.LoadTranslateFiles(cfg.files...); err != nil {
			return fmt.Errorf("load custom translation files failed: %w", err)
		}
	}

	return nil
}

func resolveDialects(cfg *initConfig) ([]Dialect, error) {
	if cfg.allDialects {
		dialects := make([]Dialect, 0, len(builtinDialectDirs))
		for dialect := range builtinDialectDirs {
			dialects = append(dialects, dialect)
		}
		sort.Slice(dialects, func(i, j int) bool { return dialects[i] < dialects[j] })
		return dialects, nil
	}

	if len(cfg.dialects) == 0 {
		return nil, nil
	}

	seen := make(map[Dialect]bool, len(cfg.dialects))
	dialects := make([]Dialect, 0, len(cfg.dialects))
	for _, dialect := range cfg.dialects {
		if seen[dialect] {
			continue
		}
		if _, ok := builtinDialectDirs[dialect]; !ok {
			return nil, fmt.Errorf("unsupported dialect %q", dialect)
		}
		seen[dialect] = true
		dialects = append(dialects, dialect)
	}
	return dialects, nil
}

func resolveLanguages(cfg *initConfig, dialects []Dialect) ([]string, error) {
	if !cfg.allLanguages {
		if len(cfg.languages) == 0 {
			return nil, nil
		}
		seen := make(map[string]bool, len(cfg.languages))
		langs := make([]string, 0, len(cfg.languages))
		for _, lang := range cfg.languages {
			normalized := normalizeLanguage(lang)
			if normalized == "" || seen[normalized] {
				continue
			}
			seen[normalized] = true
			langs = append(langs, normalized)
		}
		sort.Strings(langs)
		return langs, nil
	}

	seen := make(map[string]bool)
	langs := make([]string, 0)
	dirs := []string{builtinCommonDir}
	for _, dialect := range dialects {
		if dir := builtinDialectDirs[dialect]; dir != "" {
			dirs = append(dirs, dir)
		}
	}
	for _, dir := range dirs {
		entries, err := fs.ReadDir(builtinLocales, dir)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("read embedded locale dir %q: %w", dir, err)
		}
		for _, entry := range entries {
			if entry.IsDir() || path.Ext(entry.Name()) != ".toml" {
				continue
			}
			lang := strings.TrimSuffix(entry.Name(), path.Ext(entry.Name()))
			normalized := normalizeLanguage(lang)
			if normalized == "" || seen[normalized] {
				continue
			}
			seen[normalized] = true
			langs = append(langs, normalized)
		}
	}
	sort.Strings(langs)
	return langs, nil
}

func loadEmbeddedLocaleIfExists(catalog *Catalog, file string) error {
	if _, err := fs.Stat(builtinLocales, file); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat embedded locale %q: %w", file, err)
	}
	if err := catalog.LoadTranslateFileFS(builtinLocales, file); err != nil {
		return fmt.Errorf("load embedded locale %q: %w", file, err)
	}
	return nil
}

func normalizeLanguage(lang string) string {
	if lang == "" {
		return ""
	}
	tag, err := language.Parse(lang)
	if err != nil {
		return lang
	}
	base, _ := tag.Base()
	if base.String() == "und" {
		return tag.String()
	}
	return base.String()
}
