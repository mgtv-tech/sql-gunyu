package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

// TrigramOpclass is an accessible, extension-owned text operator class.
type TrigramOpclass struct {
	Schema string
	Name   string
	Method string
}

// SpecialIndexCapabilities contains request-local catalog proof. It is not
// cached: extension installation, function visibility and collation state can
// change independently of relation snapshots. An absent proof grants nothing.
type SpecialIndexCapabilities struct {
	LowerImmutable          bool
	LowerVisible            bool
	DeterministicCollations []uint32
	TrigramOpclasses        []TrigramOpclass
}

const specialIndexCapabilitiesSQL = `SELECT
 EXISTS (SELECT 1 FROM pg_catalog.pg_proc p
   WHERE p.oid = 'pg_catalog.lower(text)'::pg_catalog.regprocedure
     AND p.provolatile = 'i' AND NOT p.proretset AND p.prorettype = 25
     AND p.proargtypes = '25'::pg_catalog.oidvector),
 pg_catalog.pg_function_is_visible('pg_catalog.lower(text)'::pg_catalog.regprocedure),
 COALESCE((SELECT json_agg(c.oid ORDER BY c.oid) FROM pg_catalog.pg_collation c
   WHERE c.collisdeterministic AND c.oid IN
     (SELECT a.attcollation FROM pg_catalog.pg_attribute a
       WHERE a.attrelid = ANY($1::oid[]) AND a.attnum > 0 AND NOT a.attisdropped)), '[]'::json),
 COALESCE((SELECT json_agg(x ORDER BY x."Method", x."Schema", x."Name") FROM (
   SELECT n.nspname AS "Schema", o.opcname AS "Name", a.amname AS "Method"
   FROM pg_catalog.pg_opclass o
   JOIN pg_catalog.pg_namespace n ON n.oid = o.opcnamespace
   JOIN pg_catalog.pg_am a ON a.oid = o.opcmethod
   JOIN pg_catalog.pg_depend d ON d.classid = 'pg_catalog.pg_opclass'::regclass
     AND d.objid = o.oid AND d.refclassid = 'pg_catalog.pg_extension'::regclass AND d.deptype = 'e'
   JOIN pg_catalog.pg_extension e ON e.oid = d.refobjid AND e.extname = 'pg_trgm'
   WHERE o.opcintype = 25 AND pg_catalog.has_schema_privilege(n.oid, 'USAGE')
     AND ((a.amname = 'gin' AND o.opcname = 'gin_trgm_ops')
       OR (a.amname = 'gist' AND o.opcname = 'gist_trgm_ops'))
 ) x), '[]'::json)`

// CollectSpecialIndexCapabilities performs one read-only catalog round trip.
// Call only when parsed expression or trigram candidates need these proofs.
func CollectSpecialIndexCapabilities(ctx context.Context, database *sql.DB, oids []uint32) (*SpecialIndexCapabilities, error) {
	if len(oids) == 0 {
		return nil, nil
	}
	if database == nil {
		return nil, fmt.Errorf("collect PostgreSQL special index capabilities: missing database")
	}
	var proof SpecialIndexCapabilities
	var collations, opclasses []byte
	if err := database.QueryRowContext(ctx, specialIndexCapabilitiesSQL, oidArrayLiteral(oids)).Scan(&proof.LowerImmutable, &proof.LowerVisible, &collations, &opclasses); err != nil {
		return nil, fmt.Errorf("collect PostgreSQL special index capabilities: %w", err)
	}
	if err := json.Unmarshal(collations, &proof.DeterministicCollations); err != nil {
		return nil, fmt.Errorf("decode special index collations: %w", err)
	}
	if err := json.Unmarshal(opclasses, &proof.TrigramOpclasses); err != nil {
		return nil, fmt.Errorf("decode pg_trgm operator classes: %w", err)
	}
	return &proof, nil
}
