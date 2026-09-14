// Package db implements PostgreSQL-only connections, planning-context
// identity, catalog metadata, statistics, and caches.
package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
)

const planningContextSQL = `SELECT
    current_setting('server_version_num')::integer,
    current_setting('server_version'),
    d.oid,
    r.oid,
    current_setting('search_path'),
    current_setting('row_security')
FROM pg_catalog.pg_database AS d
JOIN pg_catalog.pg_roles AS r ON r.rolname = current_user
WHERE d.datname = current_database()`

const searchPathSQL = `SELECT n.oid, n.nspname, p.ordinality
FROM unnest(current_schemas(true)) WITH ORDINALITY AS p(nspname, ordinality)
JOIN pg_catalog.pg_namespace AS n ON n.nspname = p.nspname
ORDER BY p.ordinality`

const plannerSettingsSQL = `SELECT name, setting, COALESCE(unit, '')
FROM pg_catalog.pg_settings
WHERE name IN (
    'seq_page_cost', 'random_page_cost', 'cpu_tuple_cost',
    'cpu_index_tuple_cost', 'cpu_operator_cost', 'effective_cache_size',
    'work_mem', 'parallel_setup_cost', 'parallel_tuple_cost',
	'min_parallel_index_scan_size',
    'max_parallel_workers_per_gather', 'enable_seqscan', 'enable_indexscan',
    'enable_indexonlyscan', 'enable_bitmapscan', 'enable_nestloop',
    'enable_hashjoin', 'enable_mergejoin', 'enable_sort',
    'enable_incremental_sort', 'enable_memoize', 'enable_partition_pruning'
)
ORDER BY name`

type contextQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// NamespaceIdentity is one effective search_path namespace in lookup order.
type NamespaceIdentity struct {
	OID  uint32
	Name string
}

// PlannerSetting is one explicitly captured setting consumed by analysis.
type PlannerSetting struct {
	Name    string
	Setting string
	Unit    string
}

// PlanningContext is the captured PostgreSQL identity for one connected stage.
type PlanningContext struct {
	ServerVersionNum int
	ServerVersion    string
	DatabaseOID      uint32
	EffectiveRoleOID uint32
	RawSearchPath    string
	SearchPath       []NamespaceIdentity
	RowSecurity      string
	PlannerSettings  []PlannerSetting
}

// PlanningIdentity is the comparable and cacheable context summary.
type PlanningIdentity struct {
	Profile               string
	ServerVersionNum      int
	DatabaseOID           uint32
	EffectiveRoleOID      uint32
	SearchPathDigest      string
	RLSContextDigest      string
	PlannerSettingsDigest string
	SnapshotDigest        string
}

// PlanningContextMismatchError identifies the first non-comparable field.
type PlanningContextMismatchError struct {
	Field string
}

// Error implements error.
func (e *PlanningContextMismatchError) Error() string {
	return fmt.Sprintf("PostgreSQL planning context differs in %s", e.Field)
}

// CapturePlanningContext reads server, database, role, search_path, RLS, and
// planner setting identity using only pg_catalog/current_setting.
func CapturePlanningContext(ctx context.Context, queryer contextQueryer) (PlanningContext, error) {
	if err := ctx.Err(); err != nil {
		return PlanningContext{}, err
	}
	var result PlanningContext
	if err := queryer.QueryRowContext(ctx, planningContextSQL).Scan(
		&result.ServerVersionNum,
		&result.ServerVersion,
		&result.DatabaseOID,
		&result.EffectiveRoleOID,
		&result.RawSearchPath,
		&result.RowSecurity,
	); err != nil {
		return PlanningContext{}, fmt.Errorf("capture PostgreSQL server/database/role context: %w", err)
	}

	rows, err := queryer.QueryContext(ctx, searchPathSQL)
	if err != nil {
		return PlanningContext{}, fmt.Errorf("capture PostgreSQL effective search_path: %w", err)
	}
	type orderedNamespace struct {
		NamespaceIdentity
		ordinal int
	}
	ordered := make([]orderedNamespace, 0)
	for rows.Next() {
		var namespace orderedNamespace
		if err := rows.Scan(&namespace.OID, &namespace.Name, &namespace.ordinal); err != nil {
			_ = rows.Close()
			return PlanningContext{}, fmt.Errorf("scan PostgreSQL search_path namespace: %w", err)
		}
		ordered = append(ordered, namespace)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return PlanningContext{}, fmt.Errorf("iterate PostgreSQL search_path namespaces: %w", err)
	}
	if err := rows.Close(); err != nil {
		return PlanningContext{}, fmt.Errorf("close PostgreSQL search_path rows: %w", err)
	}
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].ordinal < ordered[j].ordinal })
	for _, namespace := range ordered {
		result.SearchPath = append(result.SearchPath, namespace.NamespaceIdentity)
	}

	rows, err = queryer.QueryContext(ctx, plannerSettingsSQL)
	if err != nil {
		return PlanningContext{}, fmt.Errorf("capture PostgreSQL planner settings: %w", err)
	}
	for rows.Next() {
		var setting PlannerSetting
		if err := rows.Scan(&setting.Name, &setting.Setting, &setting.Unit); err != nil {
			_ = rows.Close()
			return PlanningContext{}, fmt.Errorf("scan PostgreSQL planner setting: %w", err)
		}
		result.PlannerSettings = append(result.PlannerSettings, setting)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return PlanningContext{}, fmt.Errorf("iterate PostgreSQL planner settings: %w", err)
	}
	if err := rows.Close(); err != nil {
		return PlanningContext{}, fmt.Errorf("close PostgreSQL planner setting rows: %w", err)
	}
	sort.SliceStable(result.PlannerSettings, func(i, j int) bool {
		return result.PlannerSettings[i].Name < result.PlannerSettings[j].Name
	})
	return result, nil
}

// Identity returns a stable digest-based identity. Planner settings are sorted
// on a copy so caller-owned order and data are not mutated.
func (planning PlanningContext) Identity(profile, snapshotDigest string) PlanningIdentity {
	settings := append([]PlannerSetting(nil), planning.PlannerSettings...)
	sort.SliceStable(settings, func(i, j int) bool {
		if settings[i].Name != settings[j].Name {
			return settings[i].Name < settings[j].Name
		}
		if settings[i].Setting != settings[j].Setting {
			return settings[i].Setting < settings[j].Setting
		}
		return settings[i].Unit < settings[j].Unit
	})
	pathParts := make([]string, 0, len(planning.SearchPath))
	for _, namespace := range planning.SearchPath {
		pathParts = append(pathParts, fmt.Sprintf("%d:%s", namespace.OID, namespace.Name))
	}
	settingParts := make([]string, 0, len(settings))
	for _, setting := range settings {
		settingParts = append(settingParts, setting.Name+"="+setting.Setting+setting.Unit)
	}
	return PlanningIdentity{
		Profile:               profile,
		ServerVersionNum:      planning.ServerVersionNum,
		DatabaseOID:           planning.DatabaseOID,
		EffectiveRoleOID:      planning.EffectiveRoleOID,
		SearchPathDigest:      digest(strings.Join(pathParts, "\x00")),
		RLSContextDigest:      digest(fmt.Sprintf("role=%d\x00row_security=%s", planning.EffectiveRoleOID, planning.RowSecurity)),
		PlannerSettingsDigest: digest(strings.Join(settingParts, "\x00")),
		SnapshotDigest:        snapshotDigest,
	}
}

// ComparePlanningIdentities rejects cross-context result composition.
func ComparePlanningIdentities(expected, actual PlanningIdentity) error {
	tests := []struct {
		field string
		equal bool
	}{
		{field: "profile", equal: expected.Profile == actual.Profile},
		{field: "server_version_num", equal: expected.ServerVersionNum == actual.ServerVersionNum},
		{field: "database_oid", equal: expected.DatabaseOID == actual.DatabaseOID},
		{field: "effective_role_oid", equal: expected.EffectiveRoleOID == actual.EffectiveRoleOID},
		{field: "search_path", equal: expected.SearchPathDigest == actual.SearchPathDigest},
		{field: "rls_context", equal: expected.RLSContextDigest == actual.RLSContextDigest},
		{field: "planner_settings", equal: expected.PlannerSettingsDigest == actual.PlannerSettingsDigest},
		{field: "snapshot", equal: expected.SnapshotDigest == actual.SnapshotDigest},
	}
	for _, test := range tests {
		if !test.equal {
			return &PlanningContextMismatchError{Field: test.field}
		}
	}
	return nil
}

func digest(value string) string {
	hash := sha256.Sum256([]byte(value))
	return hex.EncodeToString(hash[:])
}
