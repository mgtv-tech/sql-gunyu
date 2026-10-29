package i18n

import (
	"errors"
	"io/fs"
	"log/slog"
	"sync"
	"text/template"

	"github.com/BurntSushi/toml"
	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
)

type Catalog struct {
	bundle *goi18n.Bundle

	mu         sync.RWMutex
	localizers map[string]*goi18n.Localizer
}

var (
	defaultCatalog *Catalog
	Bundle         *goi18n.Bundle
	Localizers     map[string]*goi18n.Localizer
)

func init() {
	defaultCatalog = NewCatalog()
	Bundle = defaultCatalog.bundle
	Localizers = defaultCatalog.localizers
}

func NewCatalog() *Catalog {
	bundle := goi18n.NewBundle(language.English)
	bundle.RegisterUnmarshalFunc("toml", toml.Unmarshal)

	catalog := &Catalog{
		bundle:     bundle,
		localizers: make(map[string]*goi18n.Localizer),
	}
	catalog.localizers[language.English.String()] = goi18n.NewLocalizer(bundle, language.English.String())
	catalog.localizers[language.Chinese.String()] = goi18n.NewLocalizer(bundle, language.Chinese.String())
	return catalog
}

func DefaultCatalog() *Catalog {
	return defaultCatalog
}

func (c *Catalog) LoadTranslateFile(fp string) error {
	_, err := c.bundle.LoadMessageFile(fp)
	return err
}

func (c *Catalog) LoadTranslateFileFS(fsys fs.FS, fp string) error {
	_, err := c.bundle.LoadMessageFileFS(fsys, fp)
	return err
}

func (c *Catalog) LoadTranslateFiles(files ...string) error {
	for _, file := range files {
		if file == "" {
			continue
		}
		if err := c.LoadTranslateFile(file); err != nil {
			return err
		}
	}
	return nil
}

func (c *Catalog) LoadTranslateFilesFS(fsys fs.FS, files ...string) error {
	for _, file := range files {
		if file == "" {
			continue
		}
		if err := c.LoadTranslateFileFS(fsys, file); err != nil {
			return err
		}
	}
	return nil
}

func (c *Catalog) Localize(lang string, msg *goi18n.Message, args map[string]any) string {
	localizer := c.localizer(lang)

	localized, err := localizer.Localize(&goi18n.LocalizeConfig{
		DefaultMessage: msg,
		TemplateData:   args,
		Funcs:          template.FuncMap{"formatPercent": FormatPercent, "formatMultiple": FormatMultiple},
	})
	if err != nil {
		var notFoundErr *goi18n.MessageNotFoundErr
		if errors.As(err, &notFoundErr) {
			slog.Debug("translation missing, fallback to default message", "lang", lang, "msg", msg.ID)
			if localized != "" {
				return localized
			}
		}
		slog.Error("error localizing message", "error", err, "msg", msg.ID, "lang", lang)
		return msg.Other
	}
	return localized
}

func (c *Catalog) localizer(lang string) *goi18n.Localizer {
	normalized := normalizeLanguage(lang)

	c.mu.RLock()
	localizer, ok := c.localizers[normalized]
	c.mu.RUnlock()
	if ok {
		return localizer
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if localizer, ok = c.localizers[normalized]; ok {
		return localizer
	}

	localizer = goi18n.NewLocalizer(c.bundle, normalized, language.English.String())
	c.localizers[normalized] = localizer
	return localizer
}

func normalizeLanguage(lang string) string {
	if lang == "" {
		return language.English.String()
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

func LoadTranslateFile(fp string) error {
	return defaultCatalog.LoadTranslateFile(fp)
}

func LoadTranslateFileFS(fsys fs.FS, fp string) error {
	return defaultCatalog.LoadTranslateFileFS(fsys, fp)
}

func Localize(lang string, msg *goi18n.Message, args map[string]any) string {
	return defaultCatalog.Localize(lang, msg, args)
}

func LocalizeWithCatalog(catalog *Catalog, lang string, msg *goi18n.Message, args map[string]any) string {
	if catalog == nil {
		catalog = defaultCatalog
	}
	return catalog.Localize(lang, msg, args)
}
