package locale

import (
	"log/slog"

	"github.com/BurntSushi/toml"
	"golang.org/x/text/language"

	"github.com/nicksnyder/go-i18n/v2/i18n"
)

var (
	Bundle     *i18n.Bundle
	Localizers map[string]*i18n.Localizer
)

func init() {
	Bundle = i18n.NewBundle(language.English)
	Bundle.RegisterUnmarshalFunc("toml", toml.Unmarshal)
	Localizers = make(map[string]*i18n.Localizer)
	Localizers[language.English.String()] = i18n.NewLocalizer(Bundle, language.English.String())
	Localizers[language.Chinese.String()] = i18n.NewLocalizer(Bundle, language.Chinese.String())
}

func LoadTranslateFile(fp string) error {
	_, err := Bundle.LoadMessageFile(fp)
	return err
}

func Localize(lang string, msg *i18n.Message, args map[string]interface{}) string {
	localizer, ok := Localizers[lang]
	if !ok {
		localizer = Localizers[language.English.String()]
	}

	localized, err := localizer.Localize(&i18n.LocalizeConfig{
		DefaultMessage: msg,
		TemplateData:   args,
	})
	if err != nil {
		slog.Error("error localizing message", "error", err, "msg", msg.ID)
		return msg.Other
	}
	return localized
}
