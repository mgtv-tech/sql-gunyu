package parser

import (
	"reflect"
	"testing"
)

func TestParsePartitionKeyColumnsDirectCatalogDefinitions(t *testing.T) {
	for _, test := range []struct {
		definition string
		strategy   string
		want       []string
	}{
		{`RANGE (created_at)`, "RANGE", []string{"created_at"}},
		{`LIST (tenant_id, region_id)`, "LIST", []string{"tenant_id", "region_id"}},
		{`HASH ("TenantID")`, "HASH", []string{"TenantID"}},
	} {
		definition, ok := ParsePartitionKeyDefinition(test.definition)
		if !ok || definition.Strategy != test.strategy || !reflect.DeepEqual(definition.Columns, test.want) {
			t.Fatalf("definition=%q parsed=%#v ok=%v want strategy=%s columns=%#v", test.definition, definition, ok, test.strategy, test.want)
		}
		got, ok := ParsePartitionKeyColumns(test.definition)
		if !ok || !reflect.DeepEqual(got, test.want) {
			t.Fatalf("column compatibility definition=%q columns=%#v ok=%v want=%#v", test.definition, got, ok, test.want)
		}
	}
}

func TestParsePartitionKeyColumnsRejectsUnprovedOrMalformedDefinitions(t *testing.T) {
	for _, definition := range []string{
		``,
		`created_at`,
		`RANGE ()`,
		`RANGE (date_trunc('month', created_at))`,
		`RANGE ((created_at::date))`,
		`RANGE (created_at COLLATE "C")`,
		`RANGE (created_at custom_ops)`,
		`RANGE (created_at, created_at)`,
		`RANGE (created_at)); DROP TABLE important; --`,
		`RANGE (created_at) trailing`,
	} {
		if columns, ok := ParsePartitionKeyColumns(definition); ok || len(columns) != 0 {
			t.Fatalf("definition=%q columns=%#v ok=%v", definition, columns, ok)
		}
	}
}
