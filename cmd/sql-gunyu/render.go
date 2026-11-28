package main

import (
	"embed"
	"encoding/json"
	"html/template"
	"io"

	"github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
)

//go:embed report.html zh.toml
var assets embed.FS

var catalog = func() *i18n.Catalog {
	c := i18n.NewCatalog()
	if err := c.LoadTranslateFileFS(assets, "zh.toml"); err != nil {
		panic(err)
	}
	return c
}()

func tr(lang, key string) string {
	return catalog.Localize(lang, &goi18n.Message{ID: key, Other: key}, nil)
}

var errorText = map[string]string{
	"EMPTY_INPUT":                   "No SQL statements found.",
	"INVALID_UTF8":                  "Invalid UTF-8 in the remaining input.",
	"UNCLOSED_QUOTE":                "Unterminated quoted text.",
	"UNCLOSED_COMMENT":              "Unterminated block comment.",
	"READ_ERROR":                    "Reading the remaining input failed.",
	"SESSION_DIRECTIVE":             "A session or client directive stops independent analysis here.",
	"COMPOUND_STATEMENT":            "A compound SQL body stops independent analysis here.",
	"CANCELLED":                     "Analysis was cancelled.",
	"TIMEOUT":                       "The statement deadline expired.",
	"PARSE_ERROR":                   "The engine could not parse this statement.",
	"UNSUPPORTED_SQL_SHAPE":         "The engine does not support this statement.",
	"UNSUPPORTED_PARAMETERIZED_SQL": "Parameterized SQL is unsupported.",
	"INSUFFICIENT_PRIVILEGES":       "Insufficient privileges to collect evidence.",
	"EXPLAIN_ERROR":                 "Native EXPLAIN failed.",
	"INCOMPLETE_ANALYSIS":           "A complete analysis report is unavailable.",
}

func render(w io.Writer, c options, b batch) error {
	if c.format == "json" {
		e := json.NewEncoder(w)
		e.SetIndent("", "  ")
		return e.Encode(b)
	}
	t, err := template.New("report.html").Funcs(template.FuncMap{"t": func(key string) string { return tr(c.lang, key) }}).ParseFS(assets, "report.html")
	if err != nil {
		return err
	}
	return t.Execute(w, struct {
		batch
		Lang string
	}{b, c.lang})
}
