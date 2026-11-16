package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
)

func TestAnalyzeQueryBoundary(t *testing.T) {
	tests := []struct {
		name, sql string
		status    int
	}{
		{"default query", defaultSQL, http.StatusOK},
		{"qualified query", "/* sample */ SELECT id FROM sql_gunyu_demo.orders", http.StatusOK},
		{"one set operation", "SELECT id FROM orders UNION SELECT id FROM customers", http.StatusOK},
		{"empty", "", http.StatusBadRequest},
		{"invalid syntax", "SELECT id FRM orders", http.StatusBadRequest},
		{"multiple statements", "SELECT 1; SELECT 2", http.StatusBadRequest},
		{"write", "DELETE FROM orders WHERE id = 1", http.StatusBadRequest},
		{"locking read", "SELECT id FROM orders FOR UPDATE", http.StatusBadRequest},
		{"export", "SELECT id FROM orders INTO OUTFILE '/tmp/orders'", http.StatusBadRequest},
		{"session variable", "SELECT @counter := 1", http.StatusBadRequest},
		{"nested lock function", "SELECT (SELECT GET_LOCK('demo', 1))", http.StatusBadRequest},
		{"external schema", "SELECT * FROM mysql.user", http.StatusBadRequest},
		{"executable comment", "SELECT 1 /*!80000 + SLEEP(1) */", http.StatusBadRequest},
		{"optimizer settings hint", "SELECT /*+ SET_VAR(sort_buffer_size=16777216) */ 1", http.StatusBadRequest},
		{"exact byte limit", "SELECT '" + strings.Repeat("a", maxSQLBytes-len("SELECT ''")) + "'", http.StatusOK},
		{"over byte limit", "SELECT '" + strings.Repeat("a", maxSQLBytes) + "'", http.StatusRequestEntityTooLarge},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			handler := newDemoHandler(func(ctx context.Context, sql string, _ ...analysis.RequestOption) (*analysis.AnalyzeResult, error) {
				called = true
				if sql != tt.sql {
					t.Fatalf("analyzer received different SQL")
				}
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("analysis has no deadline")
				}
				return &analysis.AnalyzeResult{SchemaVersion: analysis.ReportSchemaVersion}, nil
			}, nil)
			payload, err := json.Marshal(map[string]string{"sql": tt.sql})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/analyze", strings.NewReader(string(payload)))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tt.status || called != (tt.status == http.StatusOK) {
				t.Fatalf("status=%d, analyzer called=%v, response=%s", rec.Code, called, rec.Body)
			}
		})
	}
}

func TestAnalyzeReportLanguage(t *testing.T) {
	tests := []struct {
		name, query, language string
		status                int
	}{
		{"defaults to English", "", "en", http.StatusOK},
		{"explicit English", "?lang=en", "en", http.StatusOK},
		{"Chinese", "?lang=zh", "zh", http.StatusOK},
		{"unsupported", "?lang=fr", "", http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got string
			handler := newDemoHandler(func(_ context.Context, _ string, opts ...analysis.RequestOption) (*analysis.AnalyzeResult, error) {
				got = analysis.ResolveRequestOptions(opts...).Language
				return &analysis.AnalyzeResult{Context: analysis.AnalysisContext{Language: got}}, nil
			}, nil)
			req := httptest.NewRequest(http.MethodPost, "/analyze"+tt.query, strings.NewReader(`{"sql":"SELECT 1"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tt.status || got != tt.language || rec.Header().Get("Content-Language") != tt.language {
				t.Fatalf("status=%d, analysis language=%q, content language=%q", rec.Code, got, rec.Header().Get("Content-Language"))
			}
		})
	}
}
