package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
)

const resolveRelationsSQL = `WITH requested AS (
    SELECT position, schema_name, relation_name
    FROM pg_catalog.json_to_recordset($1::json) AS r(
        position integer, schema_name text, relation_name text
    )
), effective_path AS (
    SELECT n.oid, p.ordinality
    FROM unnest(current_schemas(true)) WITH ORDINALITY AS p(nspname, ordinality)
    JOIN pg_catalog.pg_namespace AS n ON n.nspname = p.nspname
), candidates AS (
    SELECT r.position, c.oid, n.oid AS namespace_oid, n.nspname, c.relname,
           row_number() OVER (
               PARTITION BY r.position
               ORDER BY CASE WHEN r.schema_name <> '' THEN 0 ELSE p.ordinality END
           ) AS priority
    FROM requested AS r
    JOIN pg_catalog.pg_class AS c ON c.relname = r.relation_name
    JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
    LEFT JOIN effective_path AS p ON p.oid = n.oid
    WHERE (r.schema_name <> '' AND n.nspname = r.schema_name)
       OR (r.schema_name = '' AND p.oid IS NOT NULL)
)
SELECT position, oid, namespace_oid, nspname, relname
FROM candidates
WHERE priority = 1
ORDER BY position`

// RelationRequest is a source-positioned relation name for batch OID lookup.
type RelationRequest struct {
	Position int    `json:"position"`
	Schema   string `json:"schema_name"`
	Name     string `json:"relation_name"`
}

// ResolvedRelation is the effective PostgreSQL catalog identity.
type ResolvedRelation struct {
	Position     int
	OID          uint32
	NamespaceOID uint32
	Schema       string
	Name         string
}

// ResolveRelationOIDs resolves explicit schemas and unqualified names in
// current_schemas(true) order with one pg_catalog query.
func ResolveRelationOIDs(ctx context.Context, database *sql.DB, requests []RelationRequest) ([]ResolvedRelation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if database == nil {
		return nil, fmt.Errorf("resolve PostgreSQL relations: database is nil")
	}
	if len(requests) == 0 {
		return nil, nil
	}
	ordered := append([]RelationRequest(nil), requests...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Position != ordered[j].Position {
			return ordered[i].Position < ordered[j].Position
		}
		if ordered[i].Schema != ordered[j].Schema {
			return ordered[i].Schema < ordered[j].Schema
		}
		return ordered[i].Name < ordered[j].Name
	})
	payload, err := json.Marshal(ordered)
	if err != nil {
		return nil, fmt.Errorf("encode PostgreSQL relation requests: %w", err)
	}
	rows, err := database.QueryContext(ctx, resolveRelationsSQL, string(payload))
	if err != nil {
		return nil, fmt.Errorf("query PostgreSQL relation OIDs: %w", err)
	}
	defer rows.Close()
	result := make([]ResolvedRelation, 0, len(ordered))
	for rows.Next() {
		var relation ResolvedRelation
		if err := rows.Scan(&relation.Position, &relation.OID, &relation.NamespaceOID, &relation.Schema, &relation.Name); err != nil {
			return nil, fmt.Errorf("scan PostgreSQL relation OID: %w", err)
		}
		result = append(result, relation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate PostgreSQL relation OIDs: %w", err)
	}
	if len(result) != len(ordered) {
		return nil, fmt.Errorf("resolve PostgreSQL relations: resolved %d of %d names", len(result), len(ordered))
	}
	return result, nil
}
