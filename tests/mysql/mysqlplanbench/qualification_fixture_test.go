package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	gomysql "github.com/go-sql-driver/mysql"
	"github.com/mgtv-tech/sql-gunyu/internal/mysqltestenv"
)

const qualificationSchema = "sql_gunyu_phase3d_test"

type qualificationPreflightConfig struct {
	DSN             string
	Mutate          string
	ExpectedVersion string
}

// validateQualificationPreflight evaluates all environment preconditions up front
// so callers see every missing requirement in one failure without leaking DSNs.
func validateQualificationPreflight(in qualificationPreflightConfig) (*gomysql.Config, error) {
	var missing []string
	if in.Mutate != "1" {
		missing = append(missing, "Phase 3D fixture mutation requires SQL_GUNYU_PHASE3D_MUTATE=1")
	}
	cfg, err := mysqltestenv.ValidateMutationTarget(in.DSN, false)
	if err != nil {
		missing = append(missing, err.Error())
	} else if cfg.DBName != qualificationSchema {
		missing = append(missing, fmt.Sprintf("Phase 3D requires its dedicated empty %s schema (got %q)", qualificationSchema, cfg.DBName))
	}
	if !strings.HasPrefix(in.ExpectedVersion, "8.0.") {
		missing = append(missing, fmt.Sprintf("set the exact authorized MySQL 8.0 patch in SQL_GUNYU_PHASE3D_VERSION (got %q)", in.ExpectedVersion))
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("Phase 3D qualification preflight failed (%d issues):\n- %s", len(missing), strings.Join(missing, "\n- "))
	}
	return cfg, nil
}

func qualificationCleanup(ctx context.Context, conn *sql.DB, schema string) error {
	var failures []error
	for _, table := range []string{qualificationItems, qualificationOrders} {
		if _, err := conn.ExecContext(ctx, "DROP TABLE IF EXISTS "+table); err != nil {
			failures = append(failures, fmt.Errorf("owned table cleanup: %w", err))
		}
	}
	var remaining int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=?", schema).Scan(&remaining); err != nil {
		failures = append(failures, fmt.Errorf("independent leftover audit: %w", err))
	} else if remaining != 0 {
		failures = append(failures, fmt.Errorf("independent leftover audit: %d tables remain", remaining))
	}
	return errors.Join(failures...)
}

const qualificationOrders = "p3d_orders"
const qualificationItems = "p3d_items"

// These names belong only to the qualification harness. Never reuse an existing
// object, initialize a shared fixture, or clean up objects by a broad prefix.
func qualificationCases() []benchCase {
	index := func(table, name string, columns ...string) benchIndex {
		return benchIndex{Table: table, Name: name, Columns: columns}
	}
	branchA := "SELECT o.id FROM p3d_orders o JOIN p3d_items i ON i.sku_id=o.user_id WHERE o.note LIKE 'prefix-a%' AND o.amount>15 AND i.price>=10 AND i.price<22"
	branchB := "SELECT o.id FROM p3d_orders o JOIN p3d_items i ON i.sku_id=o.user_id WHERE o.note LIKE 'prefix-b%' AND o.amount BETWEEN 40 AND 90 AND i.qty=5 AND i.price<18"
	cases := []benchCase{
		{ID: "low_ndv_covering", SQL: "SELECT status FROM p3d_orders WHERE status=1", CandidateIndexes: []benchIndex{index(qualificationOrders, "p3d_status", "status")}},
		{ID: "high_ndv_unhelpful", SQL: "SELECT note FROM p3d_orders WHERE serial_no>=1", CandidateIndexes: []benchIndex{index(qualificationOrders, "p3d_serial", "serial_no")}},
		{ID: "skew_noncovering", SQL: "SELECT note FROM p3d_orders WHERE status=0", CandidateIndexes: []benchIndex{index(qualificationOrders, "p3d_status", "status")}},
		{ID: "skew_covering", SQL: "SELECT note FROM p3d_orders WHERE status=0", CandidateIndexes: []benchIndex{index(qualificationOrders, "p3d_status_note", "status", "note")}},
		{ID: "join_branch_a", SQL: branchA, CandidateIndexes: []benchIndex{index(qualificationItems, "p3d_price", "price")}},
		{ID: "join_branch_b", SQL: branchB, CandidateIndexes: []benchIndex{index(qualificationItems, "p3d_sku", "sku_id")}},
	}
	for _, design := range []struct {
		name    string
		indexes []benchIndex
	}{
		{"sku", []benchIndex{index(qualificationItems, "p3d_sku", "sku_id")}},
		{"price", []benchIndex{index(qualificationItems, "p3d_price", "price")}},
		{"both", []benchIndex{index(qualificationItems, "p3d_sku", "sku_id"), index(qualificationItems, "p3d_price", "price")}},
		{"composite", []benchIndex{index(qualificationItems, "p3d_sku_price_qty", "sku_id", "price", "qty")}},
	} {
		cases = append(cases, benchCase{ID: "union_" + design.name, SQL: "SELECT COUNT(*) FROM (" + branchA + " UNION " + branchB + ") u", CandidateIndexes: design.indexes})
	}
	for i := range cases {
		cases[i].Tables = []string{qualificationOrders, qualificationItems}
	}
	// Preserve the original JOIN matrix, including its negative combination.
	// These independent branches require different leading keys on one table.
	complementSQL := "SELECT id FROM p3d_items WHERE sku_id=42 UNION SELECT id FROM p3d_items WHERE price=7"
	for _, design := range []struct {
		name    string
		indexes []benchIndex
	}{
		{"sku", []benchIndex{index(qualificationItems, "p3d_sku", "sku_id")}},
		{"price", []benchIndex{index(qualificationItems, "p3d_price", "price")}},
		{"both", []benchIndex{index(qualificationItems, "p3d_sku", "sku_id"), index(qualificationItems, "p3d_price", "price")}},
	} {
		cases = append(cases, benchCase{ID: "complement_" + design.name, SQL: complementSQL, Tables: []string{qualificationOrders, qualificationItems}, CandidateIndexes: design.indexes})
	}
	return cases
}
func qualificationInsert(table string, start, end int) string {
	sql := "INSERT INTO " + table + " VALUES "
	for id := start; id <= end; id++ {
		if id > start {
			sql += ","
		}
		if table == qualificationOrders {
			status := 0
			if id%20 == 0 {
				status = 1
			}
			note := "prefix-a"
			if id%3 == 0 {
				note = "prefix-b"
			}
			value := fmt.Sprintf("'%s-%04d'", note, id)
			if id%97 == 0 {
				value = "NULL"
			}
			sql += fmt.Sprintf("(%d,%d,%d,%d,%d,%s)", id, id%200, status, id, id%100, value)
		} else {
			// The domains overlap on keys 0..199; keys 200..299 have no order.
			sql += fmt.Sprintf("(%d,%d,%d,%d)", id, id%300, (id/7)%50, id%5+1)
		}
	}
	return sql
}
