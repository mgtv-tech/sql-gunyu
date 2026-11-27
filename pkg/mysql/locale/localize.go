package locale

import (
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
)

type Catalog = sqli18n.Catalog

var (
	Bundle     = sqli18n.Bundle
	Localizers = sqli18n.Localizers
)

func NewCatalog() *Catalog {
	return sqli18n.NewCatalog()
}

func DefaultCatalog() *Catalog {
	return sqli18n.DefaultCatalog()
}

func LoadTranslateFile(fp string) error {
	return sqli18n.LoadTranslateFile(fp)
}

func Localize(lang string, msg *goi18n.Message, args map[string]any) string {
	return sqli18n.Localize(lang, msg, args)
}

func LocalizeWithCatalog(catalog *Catalog, lang string, msg *goi18n.Message, args map[string]any) string {
	return sqli18n.LocalizeWithCatalog(catalog, lang, msg, args)
}
