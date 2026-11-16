package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"strings"
	"time"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

//go:embed web/*
var webFiles embed.FS

var page = template.Must(template.ParseFS(webFiles, "web/index.html"))

const defaultSQL = `SELECT *
FROM orders
WHERE tenant_id = 1001
  AND status = 'PAID'
  AND DATE(created_at) >= '2026-04-01'
ORDER BY created_at DESC
LIMIT 20;`

const lookupSQL = `SELECT name, region
FROM customers
WHERE id = 2000;`

const maxSQLBytes = 8 << 10

type analyzeFunc func(context.Context, string, ...analysis.RequestOption) (*analysis.AnalyzeResult, error)

func newDemoHandler(analyze analyzeFunc, tables []demoTable) http.Handler {
	mux := http.NewServeMux()
	assets, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic(err)
	}
	files := http.FileServer(http.FS(assets))
	mux.Handle("GET /app.js", files)
	mux.Handle("GET /i18n.js", files)
	mux.Handle("GET /style.css", files)

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		data := struct {
			DefaultSQL string
			LookupSQL  string
			Tables     []demoTable
		}{defaultSQL, lookupSQL, tables}
		_ = page.ExecuteTemplate(w, "index.html", data)
	})

	// Limit parallel model evaluations on this local demo.
	slot := make(chan struct{}, 1)
	mux.HandleFunc("POST /analyze", func(w http.ResponseWriter, r *http.Request) {
		language := r.URL.Query().Get("lang")
		switch language {
		case "":
			language = "en"
		case "en", "zh":
		default:
			writeError(w, http.StatusBadRequest, "Choose English or Chinese.")
			return
		}
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			writeError(w, http.StatusUnsupportedMediaType, "Send the query as JSON.")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 2*maxSQLBytes)
		var req struct {
			SQL string `json:"sql"`
		}
		dec := json.NewDecoder(r.Body)
		if err := dec.Decode(&req); err != nil {
			var limit *http.MaxBytesError
			if errors.As(err, &limit) {
				writeError(w, http.StatusRequestEntityTooLarge, "The SQL is too long (limit: 8 KiB).")
				return
			}
			writeError(w, http.StatusBadRequest, "Expected a JSON object with a SQL string.")
			return
		}
		if err := dec.Decode(new(any)); err != io.EOF {
			writeError(w, http.StatusBadRequest, "Expected one JSON object.")
			return
		}
		if len(req.SQL) > maxSQLBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "The SQL is too long (limit: 8 KiB).")
			return
		}

		select {
		case slot <- struct{}{}:
			defer func() { <-slot }()
		default:
			writeError(w, http.StatusTooManyRequests, "An analysis is in progress. Try again in a moment.")
			return
		}

		query := strings.TrimSpace(req.SQL)
		if err := validateQuery(query); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		report, err := analyze(ctx, query, analysis.WithLanguage(language))
		if report == nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				writeError(w, http.StatusGatewayTimeout, "Analysis timed out. Try a simpler query.")
			} else if err != nil {
				writeError(w, http.StatusUnprocessableEntity, "Analysis could not complete. Check the SQL and demo schema.")
			} else {
				writeError(w, http.StatusServiceUnavailable, "No analysis report is available.")
			}
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Language", language)
		_ = json.NewEncoder(w).Encode(report)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; frame-ancestors 'none'")
		mux.ServeHTTP(w, r)
	})
}

func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func validateQuery(query string) error {
	if strings.Contains(query, "/*!") {
		return errors.New("Executable SQL comments are disabled in the demo.")
	}

	stmt, err := parser.ParseOneStmt(query)
	if err != nil {
		return errors.New("Enter one valid MySQL SELECT statement.")
	}
	switch stmt.(type) {
	case *ast.SelectStmt, *ast.SetOprStmt:
	default:
		return errors.New("The demo accepts one SELECT statement.")
	}
	check := new(queryCheck)
	stmt.Accept(check)
	return check.err
}

type queryCheck struct {
	err error
}

func (v *queryCheck) Enter(node ast.Node) (ast.Node, bool) {
	switch stmt := node.(type) {
	case *ast.SelectStmt:
		if stmt.Kind != ast.SelectStmtKindSelect || stmt.SelectIntoOpt != nil ||
			(stmt.LockInfo != nil && stmt.LockInfo.LockType != ast.SelectLockNone) || len(stmt.TableHints) > 0 {
			v.err = errors.New("Use SELECT without INTO, locking clauses, or optimizer hints.")
		}
	case *ast.TableName:
		if stmt.Schema.L != "" && stmt.Schema.L != demoSchema {
			v.err = errors.New("Only the demo schema is available.")
		}
	case *ast.VariableExpr:
		v.err = errors.New("SQL variables are disabled in the demo.")
	case *ast.FuncCallExpr:
		switch stmt.FnName.L {
		case "benchmark", "get_lock", "load_file", "release_all_locks", "release_lock", "sleep":
			v.err = errors.New("This SQL function is disabled in the demo.")
		}
	}
	return node, v.err != nil
}

func (v *queryCheck) Leave(node ast.Node) (ast.Node, bool) {
	return node, v.err == nil
}
