package testkit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
)

// Catalog contains reusable structure, independently of distributions.
type Catalog struct {
	SchemaVersion int     `json:"schema_version"`
	ID            string  `json:"id"`
	Tables        []Table `json:"tables"`
}

// Table is a synthetic physical relation.
type Table struct {
	Database string   `json:"database"`
	Name     string   `json:"name"`
	Columns  []Column `json:"columns"`
	Indexes  []Index  `json:"indexes"`
}

// Column retains type, nullability, and collation evidence.
// Column retains the compact fixture type. Optional metadata fields preserve
// the legacy information_schema split without inferring missing lengths.
type Column struct {
	Name          string `json:"name"`
	Type          string `json:"type"`
	Nullable      *bool  `json:"nullable"`
	DataType      string `json:"data_type,omitempty"`
	ColumnType    string `json:"column_type,omitempty"`
	Charset       string `json:"charset,omitempty"`
	AutoIncrement *bool  `json:"auto_increment,omitempty"`
}

// Index preserves ordered column membership.
type Index struct {
	Name    string   `json:"name"`
	Columns []string `json:"columns"`
	Unique  *bool    `json:"unique"`
}

// Statistics explicitly distinguishes unavailable distributions from zero rows.
type Statistics struct {
	SchemaVersion int                        `json:"schema_version"`
	ID            string                     `json:"id"`
	CatalogID     string                     `json:"catalog_id"`
	Versions      []string                   `json:"versions,omitempty"`
	Tables        map[string]TableStatistics `json:"tables"`
}

// TableStatistics distinguishes missing evidence from synthetic sampled inputs.
type TableStatistics struct {
	RowEstimate  *int64          `json:"row_estimate"`
	Distribution string          `json:"distribution"`
	Reason       string          `json:"reason"`
	Sample       *SampleEvidence `json:"sample,omitempty"`
}

// SampleEvidence models database responses, not precomputed column statistics.
// Adjacent integer bounds make the production random dive deterministic.
type SampleEvidence struct {
	Column string      `json:"column"`
	Min    int64       `json:"min"`
	Max    int64       `json:"max"`
	Rows   []SampleRow `json:"rows"`
}

// SampleRow compresses repeated synthetic rows without hiding column values.
type SampleRow struct {
	Count  int               `json:"count"`
	Values []json.RawMessage `json:"values"`
}

// Variant supports one explicit index addition, without recursive inheritance.
type Variant struct {
	SchemaVersion int    `json:"schema_version"`
	CatalogID     string `json:"catalog_id"`
	StatisticsID  string `json:"statistics_id"`
	Relation      string `json:"relation"`
	AddIndex      Index  `json:"add_index"`
}

// Dataset is freshly allocated for each resolve; no mutable objects are cached.
type Dataset struct {
	Catalog     Catalog
	Statistics  Statistics
	Fingerprint string
}

var sqlName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// Resolve validates identities before materializing the requested relations.
func Resolve(root string, input Input) (Dataset, error) {
	var d Dataset
	if input.CatalogRef == "" {
		if input.StatisticsRef != "" || input.VariantRef != "" || len(input.Relations) > 0 {
			return d, fmt.Errorf("asset references require a catalog")
		}
		return d, nil
	}
	if !sqlName.MatchString(input.Database) {
		return d, fmt.Errorf("catalog requires an explicit database")
	}
	if err := Read(root, input.CatalogRef, "catalogs", &d.Catalog); err != nil {
		return d, err
	}
	if err := Read(root, input.StatisticsRef, "statistics", &d.Statistics); err != nil {
		return d, err
	}
	if d.Catalog.SchemaVersion != 1 || !identifier.MatchString(d.Catalog.ID) || d.Statistics.SchemaVersion != 1 || !identifier.MatchString(d.Statistics.ID) || d.Statistics.CatalogID != d.Catalog.ID {
		return d, fmt.Errorf("catalog/statistics identity mismatch")
	}
	if err := validateStatisticsVersion(d.Statistics, input.Version); err != nil {
		return d, err
	}
	seen := map[string]bool{}
	for _, table := range d.Catalog.Tables {
		key := table.Database + "." + table.Name
		if seen[key] || !sqlName.MatchString(table.Database) || !sqlName.MatchString(table.Name) {
			return d, fmt.Errorf("invalid/duplicate relation %q", key)
		}
		seen[key] = true
		if err := validateTable(table); err != nil {
			return d, err
		}
		stats, ok := d.Statistics.Tables[key]
		if !ok {
			return d, fmt.Errorf("%s: missing statistics", key)
		}
		if err := validateStatistics(table, stats); err != nil {
			return d, fmt.Errorf("%s: %w", key, err)
		}
		if stats.Sample != nil && (input.Execution != "" || input.Fault != "") {
			return d, fmt.Errorf("sampled profiles require the connected collection path without faults")
		}
	}
	if len(seen) == 0 || len(seen) != len(d.Statistics.Tables) {
		return d, fmt.Errorf("statistics relation mismatch")
	}
	if input.VariantRef != "" {
		var v Variant
		if err := Read(root, input.VariantRef, "variants", &v); err != nil {
			return d, err
		}
		if v.SchemaVersion != 1 || v.CatalogID != d.Catalog.ID || v.StatisticsID != d.Statistics.ID || !seen[v.Relation] {
			return d, fmt.Errorf("variant identity mismatch")
		}
		for i, t := range d.Catalog.Tables {
			if t.Database+"."+t.Name == v.Relation {
				d.Catalog.Tables[i].Indexes = append(t.Indexes, v.AddIndex)
				if err := validateTable(d.Catalog.Tables[i]); err != nil {
					return d, err
				}
				if err := validateStatistics(d.Catalog.Tables[i], d.Statistics.Tables[v.Relation]); err != nil {
					return d, err
				}
			}
		}
	}
	selected := map[string]bool{}
	var tables []Table
	stats := map[string]TableStatistics{}
	for _, key := range input.Relations {
		if !seen[key] || selected[key] {
			return d, fmt.Errorf("unknown/duplicate selected relation %q", key)
		}
		selected[key] = true
		for _, t := range d.Catalog.Tables {
			if t.Database+"."+t.Name == key {
				tables = append(tables, t)
			}
		}
		stats[key] = d.Statistics.Tables[key]
	}
	if len(tables) == 0 {
		return d, fmt.Errorf("empty relation selection")
	}
	d.Catalog.Tables = tables
	d.Statistics.Tables = stats
	raw, err := json.Marshal(struct {
		Input      Input
		Catalog    Catalog
		Statistics Statistics
	}{input, d.Catalog, d.Statistics})
	if err != nil {
		return d, err
	}
	sum := sha256.Sum256(raw)
	d.Fingerprint = hex.EncodeToString(sum[:])
	return d, nil
}

func validateTable(t Table) error {
	cols := map[string]bool{}
	if len(t.Columns) == 0 {
		return fmt.Errorf("empty columns")
	}
	for _, c := range t.Columns {
		if !sqlName.MatchString(c.Name) || cols[c.Name] || c.Nullable == nil {
			return fmt.Errorf("invalid/duplicate column %q", c.Name)
		}
		cols[c.Name] = true
		if err := validateColumn(c); err != nil {
			return err
		}
	}
	indexes := map[string]bool{}
	for _, idx := range t.Indexes {
		if (!sqlName.MatchString(idx.Name) && idx.Name != "PRIMARY") || indexes[idx.Name] || len(idx.Columns) == 0 || idx.Unique == nil {
			return fmt.Errorf("invalid/duplicate index %q", idx.Name)
		}
		indexes[idx.Name] = true
		seen := map[string]bool{}
		for _, c := range idx.Columns {
			if !cols[c] || seen[c] {
				return fmt.Errorf("unknown/duplicate index column %q", c)
			}
			seen[c] = true
		}
		if idx.Name == "PRIMARY" {
			if !*idx.Unique {
				return fmt.Errorf("primary index must be unique")
			}
			for _, c := range t.Columns {
				if seen[c.Name] && *c.Nullable {
					return fmt.Errorf("nullable primary column")
				}
			}
		}
	}
	return nil
}

func validateColumn(c Column) error {
	switch c.Type {
	case "bigint", "int", "datetime", "varchar(64)", "varchar(512)":
	default:
		return fmt.Errorf("unsupported column type %q", c.Type)
	}
	legacy := c.DataType != "" || c.ColumnType != "" || c.Charset != "" || c.AutoIncrement != nil
	if !legacy {
		if c.Type != "bigint" && c.Type != "varchar(64)" {
			return fmt.Errorf("column %s requires explicit metadata types", c.Name)
		}
		return nil
	}
	wantData, wantColumn := "", ""
	switch c.Type {
	case "bigint":
		wantData, wantColumn = "bigint", "bigint(20)"
	case "int":
		wantData, wantColumn = "int", "int(11)"
	case "datetime":
		wantData, wantColumn = "datetime", "datetime"
	case "varchar(64)":
		wantData, wantColumn = "varchar", "varchar(64)"
	case "varchar(512)":
		wantData, wantColumn = "varchar", "varchar(512)"
	}
	if c.DataType != wantData || c.ColumnType != wantColumn {
		return fmt.Errorf("column %s has inconsistent type metadata", c.Name)
	}
	switch c.Charset {
	case "", "utf8mb4", "latin1":
	default:
		return fmt.Errorf("unsupported charset %q", c.Charset)
	}
	if c.Charset == "latin1" && c.DataType != "varchar" {
		return fmt.Errorf("latin1 requires varchar")
	}
	if c.AutoIncrement != nil && *c.AutoIncrement && c.DataType != "bigint" && c.DataType != "int" {
		return fmt.Errorf("auto increment requires an integer column")
	}
	if c.AutoIncrement != nil && *c.AutoIncrement && c.Nullable != nil && *c.Nullable {
		return fmt.Errorf("auto increment column cannot be nullable")
	}
	return nil
}
