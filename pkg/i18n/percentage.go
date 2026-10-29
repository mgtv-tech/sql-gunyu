package i18n

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// FormatPercent rounds display text only. Values that would round across 0%
// or 100% keep enough decimals to avoid claiming a complete elimination or no
// change. Persisted message arguments retain their precision.
func FormatPercent(value any) string {
	raw := fmt.Sprint(value)
	number, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
		return raw
	}
	for digits := 1; digits <= 6; digits++ {
		text := strconv.FormatFloat(number, 'f', digits, 64)
		rounded, convErr := strconv.ParseFloat(text, 64)
		if convErr != nil || !percentRoundingCrossesBound(number, rounded) {
			return text
		}
	}
	return strconv.FormatFloat(number, 'f', 6, 64)
}

func percentRoundingCrossesBound(actual, rounded float64) bool {
	if actual < 100 && rounded >= 100 || actual > -100 && rounded <= -100 {
		return true
	}
	if actual > 0 && rounded <= 0 || actual < 0 && rounded >= 0 {
		return true
	}
	return false
}

// ImprovementMultiple is baseline/candidate when that ratio is a finite
// improvement that still displays as more than 1x. Cost reduction percent
// cannot exceed 100; this ratio is the separate "how many times" figure.
func ImprovementMultiple(baseline, candidate float64) (float64, bool) {
	if baseline <= 0 || candidate <= 0 || math.IsNaN(baseline) || math.IsNaN(candidate) || math.IsInf(baseline, 0) || math.IsInf(candidate, 0) {
		return 0, false
	}
	multiple := baseline / candidate
	if math.IsNaN(multiple) || math.IsInf(multiple, 0) || multiple <= 1 || FormatMultiple(multiple) == "1" {
		return 0, false
	}
	return multiple, true
}

// FormatMultiple rounds a baseline/candidate ratio for display and groups
// thousands. Persisted arguments keep the unrounded ratio.
func FormatMultiple(value any) string {
	raw := fmt.Sprint(value)
	number, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(number) || math.IsInf(number, 0) || number < 0 {
		return raw
	}
	digits := 2
	switch {
	case number >= 100:
		digits = 0
	case number >= 10:
		digits = 1
	}
	text := strconv.FormatFloat(number, 'f', digits, 64)
	if strings.Contains(text, ".") {
		text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
	}
	return groupThousands(text)
}

func groupThousands(text string) string {
	sign := ""
	if strings.HasPrefix(text, "-") {
		sign, text = "-", text[1:]
	}
	whole, frac, hasFrac := strings.Cut(text, ".")
	parts := []string{}
	for len(whole) > 3 {
		parts = append([]string{whole[len(whole)-3:]}, parts...)
		whole = whole[:len(whole)-3]
	}
	parts = append([]string{whole}, parts...)
	out := sign + strings.Join(parts, ",")
	if hasFrac {
		out += "." + frac
	}
	return out
}
