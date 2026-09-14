package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
)

// DDLRelationRequest is one source relation reference used by the destructive
// DDL analyzer. Ordinal is request-local and need not be a SQL byte offset.
type DDLRelationRequest struct {
	Ordinal int    `json:"ordinal"`
	Schema  string `json:"schema_name"`
	Name    string `json:"relation_name"`
}

// DDLType identifies a target type resolved under the connected session.
type DDLType struct {
	OID  uint32
	Name string
}

// DDLConstraint is catalog evidence for a table constraint.
type DDLConstraint struct {
	OID     uint32
	Name    string
	Kind    string
	Columns []string
	// BackingIndex is populated only for PRIMARY KEY, UNIQUE, and EXCLUSION
	// constraints. A foreign key's conindid identifies a referenced index and
	// is deliberately excluded.
	BackingIndex     string
	DependentObjects int64
	// Dependencies contains at most five descriptions from the address-deduped
	// direct dependency set; DependentObjects retains the complete count.
	Dependencies []string
}

// DDLColumn is catalog evidence for a live user column.
type DDLColumn struct {
	AttributeNumber int16
	Name            string
	TypeOID         uint32
	TypeName        string
	TypeModifier    int32
	// NotNull is pg_attribute.attnotnull for supported PG16/17 profiles.
	NotNull          bool
	DependentObjects int64
	Dependencies     []string
}

// DDLRelation is a request-local catalog snapshot used only to qualify
// destructive DDL diagnostics.
type DDLRelation struct {
	RequestOrdinal   int
	OID              uint32
	Schema           string
	Name             string
	Kind             string
	Persistence      string
	Tuples           float64
	DependentObjects int64
	Dependencies     []string
	Columns          []DDLColumn
	Constraints      []DDLConstraint
	Partitions       []Partition
	// PartitionKeyColumns is set only when every partition key is a plain column.
	PartitionKeyColumns []string
	// PartitionKeyHasExpression is true when any partition key is an expression.
	PartitionKeyHasExpression bool
	// RowSecurityPolicies is the number of pg_policy rows visible for the relation.
	RowSecurityPolicies int
}

// DDLCatalog contains nullable relation lookups. Missing request ordinals mean
// that no table-like object was visible under the captured search path.
type DDLCatalog struct {
	Relations   map[int]*DDLRelation
	TargetTypes map[string]DDLType
	BinaryCasts map[[2]uint32]bool
}

// Relation returns the catalog relation resolved for one request ordinal.
func (catalog *DDLCatalog) Relation(ordinal int) *DDLRelation {
	if catalog == nil {
		return nil
	}
	return catalog.Relations[ordinal]
}

const ddlRelationsSQL = `WITH requested AS (
    SELECT ordinal, schema_name, relation_name
    FROM pg_catalog.json_to_recordset($1::json) AS r(
        ordinal integer, schema_name text, relation_name text
    )
), effective_path AS (
    SELECT n.oid, p.ordinality
    FROM unnest(current_schemas(true)) WITH ORDINALITY AS p(nspname, ordinality)
    JOIN pg_catalog.pg_namespace AS n ON n.nspname = p.nspname
), candidates AS (
    SELECT r.ordinal, c.oid, n.nspname, c.relname, c.relkind, c.relpersistence,
           c.reltuples::double precision,
           row_number() OVER (
               PARTITION BY r.ordinal
               ORDER BY CASE WHEN r.schema_name <> '' THEN 0 ELSE p.ordinality END
           ) AS priority
    FROM requested AS r
    JOIN pg_catalog.pg_class AS c ON c.relname = r.relation_name
    JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
    LEFT JOIN effective_path AS p ON p.oid = n.oid
    WHERE (r.schema_name <> '' AND n.nspname = r.schema_name)
       OR (r.schema_name = '' AND p.oid IS NOT NULL)
)
SELECT ordinal, oid, nspname, relname, relkind::text, relpersistence::text, reltuples
FROM candidates
WHERE priority = 1 AND relkind IN ('r', 'p', 'f', 'm')
ORDER BY ordinal`

const ddlColumnsSQL = `SELECT a.attrelid, a.attnum, a.attname, a.atttypid,
       pg_catalog.format_type(a.atttypid, NULL), a.atttypmod, a.attnotnull,
       dep.dependent_objects, dep.dependencies
FROM pg_catalog.pg_attribute AS a
LEFT JOIN LATERAL (
    WITH dependent_addresses AS (
        SELECT DISTINCT d.classid, d.objid, d.objsubid
        FROM pg_catalog.pg_depend AS d
        WHERE d.refclassid = 'pg_catalog.pg_class'::pg_catalog.regclass
          AND d.refobjid = a.attrelid AND d.refobjsubid = a.attnum
          AND d.deptype <> 'i'
    )
    SELECT count(*) AS dependent_objects,
           COALESCE((SELECT json_agg(described.description ORDER BY described.description)::text
                       FROM (SELECT pg_catalog.pg_describe_object(classid, objid, objsubid) AS description
                               FROM dependent_addresses
                              ORDER BY description LIMIT 5) AS described), '[]') AS dependencies
    FROM dependent_addresses
) AS dep ON true
WHERE a.attrelid = ANY($1::oid[])
  AND a.attnum > 0 AND NOT a.attisdropped
ORDER BY a.attrelid, a.attnum`

const ddlConstraintsSQL = `SELECT con.conrelid, con.oid, con.conname, con.contype::text,
       COALESCE((SELECT json_agg(a.attname ORDER BY k.ordinality)::text
                   FROM unnest(con.conkey) WITH ORDINALITY AS k(attnum, ordinality)
                   JOIN pg_catalog.pg_attribute AS a
                     ON a.attrelid = con.conrelid AND a.attnum = k.attnum), '[]'),
       CASE WHEN con.contype IN ('p', 'u', 'x') THEN COALESCE(idx.relname, '') ELSE '' END,
       dep.dependent_objects, dep.dependencies
FROM pg_catalog.pg_constraint AS con
LEFT JOIN pg_catalog.pg_class AS idx
  ON idx.oid = con.conindid AND con.contype IN ('p', 'u', 'x')
LEFT JOIN LATERAL (
    WITH dependent_addresses AS (
        SELECT DISTINCT d.classid, d.objid, d.objsubid
        FROM pg_catalog.pg_depend AS d
        WHERE d.deptype <> 'i'
          AND ((d.refclassid = 'pg_catalog.pg_constraint'::pg_catalog.regclass AND d.refobjid = con.oid)
            OR (con.contype IN ('p', 'u', 'x') AND con.conindid <> 0
                AND d.refclassid = 'pg_catalog.pg_class'::pg_catalog.regclass
                AND d.refobjid = con.conindid))
    )
    SELECT count(*) AS dependent_objects,
           COALESCE((SELECT json_agg(described.description ORDER BY described.description)::text
                       FROM (SELECT pg_catalog.pg_describe_object(classid, objid, objsubid) AS description
                               FROM dependent_addresses
                              ORDER BY description LIMIT 5) AS described), '[]') AS dependencies
    FROM dependent_addresses
) AS dep ON true
WHERE con.conrelid = ANY($1::oid[])
ORDER BY con.conrelid, con.conname, con.oid`

const ddlRelationDependenciesSQL = `SELECT requested.oid, dep.dependent_objects, dep.dependencies
FROM unnest($1::oid[]) AS requested(oid)
LEFT JOIN LATERAL (
    WITH dependent_addresses AS (
        SELECT DISTINCT d.classid, d.objid, d.objsubid
        FROM pg_catalog.pg_depend AS d
        WHERE d.refclassid = 'pg_catalog.pg_class'::pg_catalog.regclass
          AND d.refobjid = requested.oid AND d.deptype <> 'i'
    )
    SELECT count(*) AS dependent_objects,
           COALESCE((SELECT json_agg(described.description ORDER BY described.description)::text
                       FROM (SELECT pg_catalog.pg_describe_object(classid, objid, objsubid) AS description
                               FROM dependent_addresses
                              ORDER BY description LIMIT 5) AS described), '[]') AS dependencies
    FROM dependent_addresses
) AS dep ON true
ORDER BY requested.oid`

const ddlPartitionKeysSQL = `SELECT p.partrelid,
       COALESCE((SELECT json_agg(CASE WHEN k.attnum = 0 THEN '' ELSE COALESCE(a.attname, '') END ORDER BY k.ordinality)::text
                   FROM unnest(p.partattrs) WITH ORDINALITY AS k(attnum, ordinality)
                   LEFT JOIN pg_catalog.pg_attribute AS a
                     ON a.attrelid = p.partrelid AND a.attnum = k.attnum), '[]')
FROM pg_catalog.pg_partitioned_table AS p
WHERE p.partrelid = ANY($1::oid[])
ORDER BY p.partrelid`

const ddlTargetTypesSQL = `WITH requested AS (
    SELECT type_name
    FROM pg_catalog.json_to_recordset($1::json) AS r(type_name text)
)
SELECT requested.type_name, t.oid, pg_catalog.format_type(t.oid, NULL)
FROM requested
LEFT JOIN pg_catalog.pg_type AS t ON t.oid = pg_catalog.to_regtype(requested.type_name)
ORDER BY requested.type_name`

const ddlBinaryCastsSQL = `SELECT castsource, casttarget
FROM pg_catalog.pg_cast
WHERE castsource = ANY($1::oid[]) AND casttarget = ANY($2::oid[])
  AND castmethod = 'b'
ORDER BY castsource, casttarget`

// CollectDDLCatalog resolves visible table-like objects without requiring every
// request to exist, then reads only pg_catalog. It never executes supplied DDL.
func CollectDDLCatalog(ctx context.Context, database *sql.DB, requests []DDLRelationRequest, targetTypes []string) (*DDLCatalog, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if database == nil {
		return nil, fmt.Errorf("collect PostgreSQL DDL catalog: database is nil")
	}
	catalog := &DDLCatalog{
		Relations: make(map[int]*DDLRelation), TargetTypes: make(map[string]DDLType), BinaryCasts: make(map[[2]uint32]bool),
	}
	if err := collectDDLTargetTypes(ctx, database, targetTypes, catalog); err != nil {
		return nil, err
	}
	if len(requests) == 0 {
		return catalog, nil
	}
	ordered := append([]DDLRelationRequest(nil), requests...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Ordinal < ordered[j].Ordinal })
	payload, err := json.Marshal(ordered)
	if err != nil {
		return nil, fmt.Errorf("encode PostgreSQL DDL relation requests: %w", err)
	}
	rows, err := database.QueryContext(ctx, ddlRelationsSQL, string(payload))
	if err != nil {
		return nil, fmt.Errorf("query PostgreSQL DDL relations: %w", err)
	}
	byOID := make(map[uint32][]*DDLRelation)
	for rows.Next() {
		relation := &DDLRelation{}
		if err := rows.Scan(&relation.RequestOrdinal, &relation.OID, &relation.Schema, &relation.Name, &relation.Kind, &relation.Persistence, &relation.Tuples); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan PostgreSQL DDL relation: %w", err)
		}
		catalog.Relations[relation.RequestOrdinal] = relation
		byOID[relation.OID] = append(byOID[relation.OID], relation)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("iterate PostgreSQL DDL relations: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close PostgreSQL DDL relation rows: %w", err)
	}
	if len(byOID) == 0 {
		return catalog, nil
	}
	oids := make([]uint32, 0, len(byOID))
	for oid := range byOID {
		oids = append(oids, oid)
	}
	argument := oidArrayLiteral(oids)
	if err := collectDDLColumns(ctx, database, argument, byOID); err != nil {
		return nil, err
	}
	if err := collectDDLConstraints(ctx, database, argument, byOID); err != nil {
		return nil, err
	}
	if err := collectDDLPartitionKeys(ctx, database, argument, byOID); err != nil {
		return nil, err
	}
	if err := collectDDLRowSecurityPolicies(ctx, database, argument, byOID); err != nil {
		return nil, err
	}
	if err := collectDDLRelationDependencies(ctx, database, argument, byOID); err != nil {
		return nil, err
	}
	if err := collectDDLBinaryCasts(ctx, database, byOID, catalog); err != nil {
		return nil, err
	}
	return catalog, nil
}

func collectDDLTargetTypes(ctx context.Context, database *sql.DB, targetTypes []string, catalog *DDLCatalog) error {
	type request struct {
		Name string `json:"type_name"`
	}
	seen := make(map[string]bool)
	requests := make([]request, 0, len(targetTypes))
	for _, name := range targetTypes {
		if name != "" && !seen[name] {
			seen[name] = true
			requests = append(requests, request{Name: name})
		}
	}
	if len(requests) == 0 {
		return nil
	}
	sort.Slice(requests, func(i, j int) bool { return requests[i].Name < requests[j].Name })
	payload, err := json.Marshal(requests)
	if err != nil {
		return fmt.Errorf("encode PostgreSQL DDL target types: %w", err)
	}
	rows, err := database.QueryContext(ctx, ddlTargetTypesSQL, string(payload))
	if err != nil {
		return fmt.Errorf("query PostgreSQL DDL target types: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var requested string
		var oid sql.NullInt64
		var name sql.NullString
		if err := rows.Scan(&requested, &oid, &name); err != nil {
			return fmt.Errorf("scan PostgreSQL DDL target type: %w", err)
		}
		if oid.Valid && name.Valid {
			catalog.TargetTypes[requested] = DDLType{OID: uint32(oid.Int64), Name: name.String}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate PostgreSQL DDL target types: %w", err)
	}
	return nil
}

func collectDDLBinaryCasts(ctx context.Context, database *sql.DB, relations map[uint32][]*DDLRelation, catalog *DDLCatalog) error {
	sources := make(map[uint32]bool)
	for _, matches := range relations {
		for _, relation := range matches {
			for _, column := range relation.Columns {
				sources[column.TypeOID] = true
			}
		}
	}
	targets := make(map[uint32]bool)
	for _, target := range catalog.TargetTypes {
		targets[target.OID] = true
	}
	if len(sources) == 0 || len(targets) == 0 {
		return nil
	}
	sourceOIDs := make([]uint32, 0, len(sources))
	targetOIDs := make([]uint32, 0, len(targets))
	for oid := range sources {
		sourceOIDs = append(sourceOIDs, oid)
	}
	for oid := range targets {
		targetOIDs = append(targetOIDs, oid)
	}
	rows, err := database.QueryContext(ctx, ddlBinaryCastsSQL, oidArrayLiteral(sourceOIDs), oidArrayLiteral(targetOIDs))
	if err != nil {
		return fmt.Errorf("query PostgreSQL binary casts for DDL: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var source, target uint32
		if err := rows.Scan(&source, &target); err != nil {
			return fmt.Errorf("scan PostgreSQL binary cast for DDL: %w", err)
		}
		catalog.BinaryCasts[[2]uint32{source, target}] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate PostgreSQL binary casts for DDL: %w", err)
	}
	return nil
}

func collectDDLColumns(ctx context.Context, database *sql.DB, argument string, relations map[uint32][]*DDLRelation) error {
	rows, err := database.QueryContext(ctx, ddlColumnsSQL, argument)
	if err != nil {
		return fmt.Errorf("query PostgreSQL DDL columns: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var oid uint32
		var column DDLColumn
		var dependencies string
		if err := rows.Scan(&oid, &column.AttributeNumber, &column.Name, &column.TypeOID, &column.TypeName, &column.TypeModifier, &column.NotNull, &column.DependentObjects, &dependencies); err != nil {
			return fmt.Errorf("scan PostgreSQL DDL column: %w", err)
		}
		if err := json.Unmarshal([]byte(dependencies), &column.Dependencies); err != nil {
			return fmt.Errorf("decode PostgreSQL DDL column dependencies: %w", err)
		}
		for _, relation := range relations[oid] {
			relation.Columns = append(relation.Columns, column)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate PostgreSQL DDL columns: %w", err)
	}
	return nil
}

func collectDDLConstraints(ctx context.Context, database *sql.DB, argument string, relations map[uint32][]*DDLRelation) error {
	rows, err := database.QueryContext(ctx, ddlConstraintsSQL, argument)
	if err != nil {
		return fmt.Errorf("query PostgreSQL DDL constraints: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var oid uint32
		var constraint DDLConstraint
		var columns, dependencies string
		if err := rows.Scan(&oid, &constraint.OID, &constraint.Name, &constraint.Kind, &columns, &constraint.BackingIndex, &constraint.DependentObjects, &dependencies); err != nil {
			return fmt.Errorf("scan PostgreSQL DDL constraint: %w", err)
		}
		if err := json.Unmarshal([]byte(columns), &constraint.Columns); err != nil {
			return fmt.Errorf("decode PostgreSQL DDL constraint columns: %w", err)
		}
		if err := json.Unmarshal([]byte(dependencies), &constraint.Dependencies); err != nil {
			return fmt.Errorf("decode PostgreSQL DDL constraint dependencies: %w", err)
		}
		for _, relation := range relations[oid] {
			relation.Constraints = append(relation.Constraints, constraint)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate PostgreSQL DDL constraints: %w", err)
	}
	return nil
}

func collectDDLPartitionKeys(ctx context.Context, database *sql.DB, argument string, relations map[uint32][]*DDLRelation) error {
	rows, err := database.QueryContext(ctx, ddlPartitionKeysSQL, argument)
	if err != nil {
		return fmt.Errorf("query PostgreSQL DDL partition keys: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var oid uint32
		var encoded string
		if err := rows.Scan(&oid, &encoded); err != nil {
			return fmt.Errorf("scan PostgreSQL DDL partition keys: %w", err)
		}
		var names []string
		if err := json.Unmarshal([]byte(encoded), &names); err != nil {
			return fmt.Errorf("decode PostgreSQL DDL partition keys: %w", err)
		}
		hasExpression := false
		columns := make([]string, 0, len(names))
		for _, name := range names {
			if name == "" {
				hasExpression = true
				continue
			}
			columns = append(columns, name)
		}
		for _, relation := range relations[oid] {
			relation.PartitionKeyHasExpression = hasExpression
			if !hasExpression {
				relation.PartitionKeyColumns = append([]string(nil), columns...)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate PostgreSQL DDL partition keys: %w", err)
	}
	return nil
}

const ddlRowSecurityPoliciesSQL = `SELECT polrelid, count(*)::integer
FROM pg_catalog.pg_policy
WHERE polrelid = ANY($1::oid[])
GROUP BY polrelid
ORDER BY polrelid`

func collectDDLRowSecurityPolicies(ctx context.Context, database *sql.DB, argument string, relations map[uint32][]*DDLRelation) error {
	rows, err := database.QueryContext(ctx, ddlRowSecurityPoliciesSQL, argument)
	if err != nil {
		return fmt.Errorf("query PostgreSQL row security policies: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var oid uint32
		var count int
		if err := rows.Scan(&oid, &count); err != nil {
			return fmt.Errorf("scan PostgreSQL row security policies: %w", err)
		}
		for _, relation := range relations[oid] {
			relation.RowSecurityPolicies = count
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate PostgreSQL row security policies: %w", err)
	}
	return nil
}

func collectDDLRelationDependencies(ctx context.Context, database *sql.DB, argument string, relations map[uint32][]*DDLRelation) error {
	rows, err := database.QueryContext(ctx, ddlRelationDependenciesSQL, argument)
	if err != nil {
		return fmt.Errorf("query PostgreSQL DDL relation dependencies: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var oid uint32
		var dependencies int64
		var descriptions string
		if err := rows.Scan(&oid, &dependencies, &descriptions); err != nil {
			return fmt.Errorf("scan PostgreSQL DDL relation dependencies: %w", err)
		}
		for _, relation := range relations[oid] {
			relation.DependentObjects = dependencies
			if err := json.Unmarshal([]byte(descriptions), &relation.Dependencies); err != nil {
				return fmt.Errorf("decode PostgreSQL DDL relation dependencies: %w", err)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate PostgreSQL DDL relation dependencies: %w", err)
	}
	return nil
}
