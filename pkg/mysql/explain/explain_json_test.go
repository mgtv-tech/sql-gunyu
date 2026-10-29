package explain

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestExplainJSONFilteredAcceptsStringAndNumber(t *testing.T) {
	tests := []struct {
		name        string
		filtered    string
		wantRaw     string
		wantPercent float64
	}{
		{name: "quoted decimal", filtered: `"42.50"`, wantRaw: "42.50", wantPercent: 42.5},
		{name: "integer number", filtered: `100`, wantRaw: "100", wantPercent: 100},
		{name: "decimal number", filtered: `37.5`, wantRaw: "37.5", wantPercent: 37.5},
		{name: "non-finite string", filtered: `"NaN"`, wantRaw: "NaN", wantPercent: 0},
		{name: "null", filtered: `null`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := `{"query_block":{"ordering_operation":{"table":{"table_name":"orders","filtered":` + tt.filtered + `}}}}`
			var decoded ExplainJsonResult
			if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
				t.Fatalf("unmarshal EXPLAIN JSON: %v", err)
			}

			table := decoded.QueryBlock.ExplainJsonOrderingOperation.Table
			if table.Filtered != tt.wantRaw {
				t.Fatalf("raw filtered = %q, want %q", table.Filtered, tt.wantRaw)
			}

			converted := ConvertToQueryBlock(decoded.QueryBlock)
			if converted.OrderingOperation.Table.Filtered != tt.wantPercent {
				t.Fatalf("converted filtered = %v, want %v", converted.OrderingOperation.Table.Filtered, tt.wantPercent)
			}
		})
	}
}

func TestExplainJSONFilteredRejectsNonNumericJSONType(t *testing.T) {
	raw := `{"query_block":{"table":{"table_name":"orders","filtered":true}}}`
	var decoded ExplainJsonResult
	err := json.Unmarshal([]byte(raw), &decoded)
	if err == nil {
		t.Fatal("expected boolean filtered value to fail")
	}
	if !strings.Contains(err.Error(), "expected a JSON string or number") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestExplainJSONMySQL56RowsAreNormalized(t *testing.T) {
	// MySQL 5.6 reports rows + filtered and has neither of the newer per-scan
	// and per-join row fields. This shape is based on 5.6 JSON EXPLAIN output.
	raw := `{
  "query_block": {
    "select_id": 1,
    "table": {
      "table_name": "stream_runtime_log",
      "access_type": "index",
      "possible_keys": null,
      "key": "PRIMARY",
      "used_key_parts": ["id"],
      "key_length": "8",
      "rows": 96300000,
      "filtered": 0.01,
      "attached_condition": "((stream_runtime_log.app_name = 'live_test-100001') and (stream_runtime_log.stream_id = 'ZVjlJ1'))"
    }
  }
}`

	var decoded ExplainJsonResult
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("unmarshal MySQL 5.6 EXPLAIN JSON: %v", err)
	}
	converted := ConvertToQueryBlock(decoded.QueryBlock)
	if converted == nil || converted.Table == nil {
		t.Fatalf("converted query block = %#v, want table access", converted)
	}
	if got, want := converted.Table.RowsExaminedPerScan, int64(96300000); got != want {
		t.Fatalf("rows examined = %d, want %d", got, want)
	}
	if got, want := converted.Table.RowsProducedPerJoin, int64(9630); got != want {
		t.Fatalf("rows produced = %d, want %d", got, want)
	}
	if got, want := converted.Table.Filtered, 0.01; got != want {
		t.Fatalf("filtered = %v, want %v", got, want)
	}
}

func TestExplainJSONModernRowsTakePrecedenceOverLegacyRows(t *testing.T) {
	raw := `{"query_block":{"table":{"table_name":"orders","rows":999,"rows_examined_per_scan":7,"rows_produced_per_join":3,"filtered":"42.86"}}}`
	var decoded ExplainJsonResult
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("unmarshal EXPLAIN JSON: %v", err)
	}
	table := ConvertToQueryBlock(decoded.QueryBlock).Table
	if table.RowsExaminedPerScan != 7 || table.RowsProducedPerJoin != 3 {
		t.Fatalf("normalized rows = examined %d produced %d, want 7/3", table.RowsExaminedPerScan, table.RowsProducedPerJoin)
	}
}

func TestExplainJSONFilteredIsBoundedPercentage(t *testing.T) {
	raw := `{"query_block":{"table":{"table_name":"orders","rows":2,"filtered":96300000}}}`
	var decoded ExplainJsonResult
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("unmarshal EXPLAIN JSON: %v", err)
	}
	table := ConvertToQueryBlock(decoded.QueryBlock).Table
	if table.Filtered != 100 {
		t.Fatalf("filtered = %v, want percentage bounded at 100", table.Filtered)
	}
	if table.RowsProducedPerJoin != 2 {
		t.Fatalf("rows produced = %d, want bounded derivation 2", table.RowsProducedPerJoin)
	}
}

func TestExplainJSONMySQL56UsingTemporaryTableForUpdate(t *testing.T) {
	// MySQL 5.6 emits the string "for update" on a single-table UPDATE whose
	// modified key forces a temporary table. Later versions emit a boolean.
	tests := []struct {
		name  string
		value string
		want  bool
	}{
		{name: "for update string", value: `"for update"`, want: true},
		{name: "boolean true", value: `true`, want: true},
		{name: "boolean false", value: `false`, want: false},
		{name: "null", value: `null`, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := `{
  "query_block": {
    "select_id": 1,
    "table": {
      "table_name": "orders",
      "access_type": "index",
      "key": "PRIMARY",
      "rows": 10,
      "filtered": 100,
      "using_temporary_table": ` + tt.value + `
    }
  }
}`
			var decoded ExplainJsonResult
			if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
				t.Fatalf("unmarshal EXPLAIN JSON: %v", err)
			}
			if decoded.QueryBlock == nil || decoded.QueryBlock.Table == nil {
				t.Fatal("query block table is nil")
			}
			if decoded.QueryBlock.Table.UsingTemporaryTable != tt.want {
				t.Fatalf("raw using_temporary_table = %v, want %v", decoded.QueryBlock.Table.UsingTemporaryTable, tt.want)
			}

			converted := ConvertToQueryBlock(decoded.QueryBlock)
			if converted == nil || converted.Table == nil {
				t.Fatalf("converted query block = %#v, want table access", converted)
			}
			if converted.Table.UsingTemporaryTable != tt.want {
				t.Fatalf("converted using_temporary_table = %v, want %v", converted.Table.UsingTemporaryTable, tt.want)
			}
		})
	}
}

func TestExplainJSONUsingTemporaryTableRejectsUnsupportedValues(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		wantErr string
	}{
		{name: "unknown string", value: `"filesort"`, wantErr: `unsupported string "filesort"`},
		{name: "number", value: `1`, wantErr: "expected a JSON boolean or string"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := `{"query_block":{"table":{"table_name":"orders","using_temporary_table":` + tt.value + `}}}`
			var decoded ExplainJsonResult
			err := json.Unmarshal([]byte(raw), &decoded)
			if err == nil {
				t.Fatal("expected unsupported using_temporary_table value to fail")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
