package testkit

import (
	"encoding/json"
	"fmt"
	"strings"
)

func validateStatisticsVersion(s Statistics, version string) error {
	versions := s.Versions
	if len(versions) == 0 {
		versions = []string{"8.0.45"}
	}
	seen := map[string]bool{}
	for _, v := range versions {
		if (v != "8.0.45" && v != "8.4.0") || seen[v] {
			return fmt.Errorf("unsupported or duplicate synthetic statistics version %q", v)
		}
		seen[v] = true
	}
	if !seen[version] {
		return fmt.Errorf("statistics %s has no evidence for version %s", s.ID, version)
	}
	return nil
}

func validateStatistics(t Table, s TableStatistics) error {
	if s.RowEstimate == nil || *s.RowEstimate < 0 {
		return fmt.Errorf("missing or negative row estimate")
	}
	if s.Distribution == "unavailable" {
		if s.Reason != "permission" || s.Sample != nil {
			return fmt.Errorf("unavailable distributions require a reason and forbid samples")
		}
		return nil
	}
	p := s.Sample
	if s.Distribution != "sampled" || s.Reason != "" || p == nil || *s.RowEstimate == 0 {
		return fmt.Errorf("sampled distributions require positive rows and explicit evidence")
	}
	if len(t.Columns) == 0 || p.Column != t.Columns[0].Name || t.Columns[0].Type != "bigint" || p.Min < 0 || p.Max <= p.Min || p.Max-p.Min != 1 {
		return fmt.Errorf("deterministic sample requires adjacent nonnegative first-column bigint bounds")
	}
	// This bounded profile supports one nonunique sampling index and optional
	// string indexes. It must not silently change the collector's chosen index.
	for _, idx := range t.Indexes {
		if *idx.Unique || len(idx.Columns) != 1 {
			return fmt.Errorf("sample profile requires nonunique single-column indexes")
		}
		for _, c := range t.Columns {
			if c.Name == idx.Columns[0] && c.Name != p.Column && !strings.HasPrefix(c.Type, "varchar(") {
				return fmt.Errorf("sample profile has a competing numeric index")
			}
		}
	}
	if len(t.Indexes) == 0 || t.Indexes[0].Columns[0] != p.Column {
		return fmt.Errorf("sample profile requires its numeric sampling index")
	}
	count := 0
	seenMin, seenMax := false, false
	for _, row := range p.Rows {
		if row.Count <= 0 || row.Count > 1000-count || len(row.Values) != len(t.Columns) {
			return fmt.Errorf("invalid sample row count or column mapping")
		}
		count += row.Count
		for i, raw := range row.Values {
			c := t.Columns[i]
			if string(raw) == "null" {
				if !*c.Nullable || i == 0 {
					return fmt.Errorf("null sample for nonnullable column %s", c.Name)
				}
				continue
			}
			switch c.Type {
			case "bigint":
				var v int64
				if err := json.Unmarshal(raw, &v); err != nil {
					return fmt.Errorf("invalid integer sample for %s", c.Name)
				}
				if i == 0 {
					if v < p.Min || v > p.Max {
						return fmt.Errorf("sample outside declared bounds")
					}
					seenMin, seenMax = seenMin || v == p.Min, seenMax || v == p.Max
				}
			case "varchar(64)":
				var v string
				if err := json.Unmarshal(raw, &v); err != nil || len([]rune(v)) > 64 {
					return fmt.Errorf("invalid string sample for %s", c.Name)
				}
			default:
				return fmt.Errorf("unsupported sample column type %s", c.Type)
			}
		}
	}
	want := int64(1000)
	if *s.RowEstimate < want {
		want = *s.RowEstimate
	}
	if int64(count) != want || !seenMin || !seenMax {
		return fmt.Errorf("sample must fill the bounded read and include both bounds")
	}
	return nil
}
