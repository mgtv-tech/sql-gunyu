package i18n

import (
	"errors"
	"io/fs"
	"log/slog"
	"maps"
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
	Localizers = maps.Clone(defaultCatalog.localizers)
}

func NewCatalog() *Catalog {
	bundle := goi18n.NewBundle(language.English)
	bundle.RegisterUnmarshalFunc("toml", toml.Unmarshal)

	catalog := &Catalog{
		bundle:     bundle,
		localizers: make(map[string]*goi18n.Localizer),
	}
	catalog.localizers[language.English.String()] = goi18n.NewLocalizer(bundle, language.English.String())
	return catalog
}

func DefaultCatalog() *Catalog {
	return defaultCatalog
}

func (c *Catalog) LoadTranslateFile(fp string) error {
	if c == nil {
		return errors.New("i18n catalog is nil")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	mf, err := c.bundle.LoadMessageFile(fp)
	if err != nil {
		return err
	}
	if mf != nil {
		c.registerTagLocked(mf.Tag)
	}
	return nil
}

func (c *Catalog) LoadTranslateFileFS(fsys fs.FS, fp string) error {
	if c == nil {
		return errors.New("i18n catalog is nil")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	mf, err := c.bundle.LoadMessageFileFS(fsys, fp)
	if err != nil {
		return err
	}
	if mf != nil {
		c.registerTagLocked(mf.Tag)
	}
	return nil
}

func (c *Catalog) registerTagLocked(tag language.Tag) {
	if tag == language.Und {
		return
	}
	exact := tag.String()
	if exact != "" {
		c.localizers[exact] = goi18n.NewLocalizer(c.bundle, exact, language.English.String())
	}
	base, _ := tag.Base()
	if baseStr := base.String(); baseStr != "" && baseStr != "und" && baseStr != exact {
		if _, exists := c.localizers[baseStr]; !exists {
			c.localizers[baseStr] = goi18n.NewLocalizer(c.bundle, baseStr, language.English.String())
		}
	}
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
	if msg == nil {
		return ""
	}
	if c == nil {
		c = defaultCatalog
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	localizer := c.localizerLocked(lang)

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

func (c *Catalog) localizerLocked(lang string) *goi18n.Localizer {
	if lang != "" {
		if tag, err := language.Parse(lang); err == nil {
			if localizer, ok := c.localizers[tag.String()]; ok {
				return localizer
			}
			base, _ := tag.Base()
			if baseStr := base.String(); baseStr != "" && baseStr != "und" {
				if localizer, ok := c.localizers[baseStr]; ok {
					return localizer
				}
			}
		}
	}
	return c.localizers[language.English.String()]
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
