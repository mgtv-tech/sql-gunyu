package i18n

import (
	"testing"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
)

func TestPublicReportTemplateFunctions(t *testing.T) {
	catalog := NewCatalog()
	msg := &goi18n.Message{ID: "test.report.format", Other: "{{formatPercent .Percent}}% / {{formatMultiple .Multiple}}x"}
	for _, tc := range []struct {
		percent, multiple float64
		want              string
	}{
		{50, 2, "50.0% / 2x"},
		{99.99977249220048, 439545, "99.9998% / 439,545x"},
		{0.04, 1.5, "0.04% / 1.5x"},
	} {
		args := map[string]any{"Percent": tc.percent, "Multiple": tc.multiple}
		if got := catalog.Localize("en", msg, args); got != tc.want {
			t.Fatalf("formatted report=%q, want %q", got, tc.want)
		}
		if args["Percent"] != tc.percent {
			t.Fatal("formatting mutated evidence")
		}
	}
}
