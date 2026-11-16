package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// MetadataLevel selects PostgreSQL catalog depth without sampling user data.
type MetadataLevel string

const (
	// MetadataBase reads relation, column, index, and partition facts.
	MetadataBase MetadataLevel = "BASE"
	// MetadataStats additionally reads pg_stats and extended statistics.
	MetadataStats MetadataLevel = "STATS"
)

// Relation is an immutable-after-construction PostgreSQL relation snapshot.
type Relation struct {
	OID             uint32
	NamespaceOID    uint32
	Schema          string
	Name            string
	Kind            string
	Pages           int64
	Tuples          float64
	AllVisiblePages int64
	// HasSubclasses is pg_class.relhassubclass; parent indexes do not constrain
	// traditional inheritance descendants scanned without ONLY.
	HasSubclasses         bool `json:",omitempty"`
	Columns               []Column
	Indexes               []Index
	Statistics            []ColumnStatistics
	ExtendedStatistics    []ExtendedStatistics
	Partitions            []Partition
	PartitionInventory    []Partition `json:",omitempty"`
	StatisticsMaintenance StatisticsMaintenance
	// ReplicaIdentity is pg_class.relreplident: d, n, f, or i.
	ReplicaIdentity string `json:",omitempty"`
	// Publications lists publications that include this relation.
	Publications []Publication `json:",omitempty"`
}

// Publication is a pg_publication snapshot that includes a relation.
type Publication struct {
	Name   string
	Update bool
	Delete bool
}

// Column is a PostgreSQL attribute snapshot.
type Column struct {
	AttributeNumber   int16
	Name              string
	TypeOID           uint32
	TypeName          string
	TypeModifier      int32
	Nullable          bool
	CollationOID      uint32
	CollationName     string
	StatisticsTarget  int32
	Identity          string `json:",omitempty"`
	Generated         string `json:",omitempty"`
	DefaultExpression string `json:",omitempty"`
	SequenceBacked    bool   `json:",omitempty"`
}

// Index is a PostgreSQL access-method index snapshot.
type Index struct {
	OID              uint32
	Name             string
	AccessMethod     string
	Pages            int64   `json:"Pages,omitempty"`
	Tuples           float64 `json:"Tuples,omitempty"`
	Unique           bool
	Primary          bool
	Valid            bool
	Ready            bool
	Live             bool
	Clustered        bool
	NullsNotDistinct bool
	KeyColumns       []string
	IncludeColumns   []string
	Directions       []string
	NullOrdering     []string
	OperatorClasses  []string
	Collations       []string
	// OperatorClassBuiltinDefault proves each search key uses the pg_catalog
	// default opclass for its attribute type and this index's access method.
	OperatorClassBuiltinDefault []bool `json:",omitempty"`
	// CollationOIDs preserves exact key collation identities; names alone can
	// collide across schemas. Noncollatable keys have OID zero.
	CollationOIDs []uint32 `json:",omitempty"`
	// UniqueImmediate excludes deferrable uniqueness from row-uniqueness proofs.
	UniqueImmediate bool `json:",omitempty"`
	Expression      string
	Predicate       string
}

// ColumnStatistics is a pg_stats snapshot. JSON values retain PostgreSQL's
// textual representation without persisting sampled table rows.
type ColumnStatistics struct {
	Column              string
	Inherited           bool
	NullFraction        float64
	AverageWidth        int32
	NDistinct           float64
	MostCommonValues    []string
	MostCommonFreqs     []float64
	HistogramBounds     []string
	Correlation         float64
	HasMostCommonValues bool
	HasHistogram        bool
	HasCorrelation      bool
}

// ExtendedStatistics is one pg_statistic_ext definition summary.
type ExtendedStatistics struct {
	Name                      string
	Columns                   []string
	Kinds                     []string
	Definition                string
	NDistinct                 string
	Dependencies              string
	MostCommonValues          string
	MostCommonFrequencies     []float64
	MostCommonBaseFrequencies []float64
}

// StatisticsMaintenance retains catalog-only signals used to diagnose
// missing or stale planner statistics. Times are zero when PostgreSQL has not
// recorded the corresponding manual or automatic ANALYZE.
type StatisticsMaintenance struct {
	LastAnalyze               time.Time
	LastAutoAnalyze           time.Time
	ModificationsSinceAnalyze int64
	LiveTuples                int64
	DefaultStatisticsTarget   int32
	AnalyzeThreshold          float64
	AutoAnalyzeEnabled        bool
	ChildStatisticsChanged    bool
}

// StatisticsPermissionError reports that pg_stats intentionally hides a
// relation from the effective role.
type StatisticsPermissionError struct {
	OID      uint32
	Schema   string
	Relation string
}

// Error implements error without exposing driver or connection details.
func (e *StatisticsPermissionError) Error() string {
	if e == nil {
		return "PostgreSQL planner statistics are not readable"
	}
	return fmt.Sprintf("PostgreSQL planner statistics are not readable for %s.%s", e.Schema, e.Relation)
}

// Partition describes parentage, key, and bound text from pg_catalog.
type Partition struct {
	RelationOID   uint32 `json:",omitempty"`
	Schema        string `json:",omitempty"`
	Name          string `json:",omitempty"`
	ParentOID     uint32
	Strategy      string
	KeyDefinition string
	Bound         string
}

const relationsSQL = `SELECT c.oid, n.oid, n.nspname, c.relname, c.relkind,
       c.relpages::bigint, c.reltuples::double precision, c.relallvisible::bigint, c.relhassubclass
FROM pg_catalog.pg_class AS c
JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
WHERE c.oid = ANY($1::oid[])
ORDER BY c.oid`

const columnsSQL = `SELECT a.attrelid, a.attnum, a.attname, a.atttypid, t.typname,
       a.atttypmod, a.attnotnull, a.attcollation,
       COALESCE(coll.collname, ''), COALESCE(a.attstattarget, -1)::integer,
       a.attidentity::text, a.attgenerated::text,
       COALESCE(pg_catalog.pg_get_expr(def.adbin, def.adrelid), ''),
       pg_catalog.pg_get_serial_sequence(
           pg_catalog.quote_ident(n.nspname) || '.' || pg_catalog.quote_ident(c.relname),
           a.attname
       ) IS NOT NULL
FROM pg_catalog.pg_attribute AS a
JOIN pg_catalog.pg_type AS t ON t.oid = a.atttypid
JOIN pg_catalog.pg_class AS c ON c.oid = a.attrelid
JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
LEFT JOIN pg_catalog.pg_collation AS coll ON coll.oid = a.attcollation
LEFT JOIN pg_catalog.pg_attrdef AS def
  ON def.adrelid = a.attrelid AND def.adnum = a.attnum
WHERE a.attrelid = ANY($1::oid[]) AND a.attnum > 0 AND NOT a.attisdropped
ORDER BY a.attrelid, a.attnum`

const indexesSQL = `SELECT i.indrelid, i.indexrelid, idx.relname, am.amname,
	       i.indisunique, i.indisprimary, i.indisvalid, i.indisready, i.indislive,
	       i.indisclustered, i.indnullsnotdistinct,
	       idx.relpages::bigint, idx.reltuples::double precision,
       COALESCE((SELECT json_agg(COALESCE(a.attname, '') ORDER BY k.ordinality)::text
                 FROM unnest(i.indkey) WITH ORDINALITY AS k(attnum, ordinality)
                 LEFT JOIN pg_catalog.pg_attribute AS a
                   ON a.attrelid = i.indrelid AND a.attnum = k.attnum
                 WHERE k.ordinality <= i.indnkeyatts), '[]'),
       COALESCE((SELECT json_agg(COALESCE(a.attname, '') ORDER BY k.ordinality)::text
                 FROM unnest(i.indkey) WITH ORDINALITY AS k(attnum, ordinality)
                 LEFT JOIN pg_catalog.pg_attribute AS a
                   ON a.attrelid = i.indrelid AND a.attnum = k.attnum
                 WHERE k.ordinality > i.indnkeyatts), '[]'),
       COALESCE((SELECT json_agg(CASE WHEN (i.indoption[k.ordinality - 1] & 1) = 1 THEN 'DESC' ELSE 'ASC' END ORDER BY k.ordinality)::text
                 FROM generate_series(1, i.indnkeyatts) AS k(ordinality)), '[]'),
       COALESCE((SELECT json_agg(CASE WHEN (i.indoption[k.ordinality - 1] & 2) = 2 THEN 'NULLS FIRST' ELSE 'NULLS LAST' END ORDER BY k.ordinality)::text
                 FROM generate_series(1, i.indnkeyatts) AS k(ordinality)), '[]'),
       COALESCE((SELECT json_agg(opc.opcname ORDER BY k.ordinality)::text
                 FROM unnest(i.indclass) WITH ORDINALITY AS k(opcoid, ordinality)
                 JOIN pg_catalog.pg_opclass AS opc ON opc.oid = k.opcoid), '[]'),
       COALESCE((SELECT json_agg(COALESCE(coll.collname, '') ORDER BY k.ordinality)::text
                 FROM unnest(i.indcollation) WITH ORDINALITY AS k(colloid, ordinality)
                 LEFT JOIN pg_catalog.pg_collation AS coll ON coll.oid = k.colloid), '[]'),
       COALESCE(pg_catalog.pg_get_expr(i.indexprs, i.indrelid), ''),
       COALESCE(pg_catalog.pg_get_expr(i.indpred, i.indrelid), ''),
       COALESCE((SELECT json_agg(COALESCE(
                       opc.opcnamespace = 11 AND opc.opcdefault AND opc.opcmethod = idx.relam
                       AND (opc.opcintype = a.atttypid OR (a.atttypid = 1043 AND opc.opcintype = 25)), false)
                       ORDER BY k.ordinality)::text
                 FROM unnest(i.indclass) WITH ORDINALITY AS k(opcoid, ordinality)
                 LEFT JOIN pg_catalog.pg_opclass AS opc ON opc.oid = k.opcoid
                 LEFT JOIN pg_catalog.pg_attribute AS a
                   ON a.attrelid = i.indrelid AND a.attnum = i.indkey[k.ordinality - 1]), '[]'),
       COALESCE((SELECT json_agg(k.colloid::bigint ORDER BY k.ordinality)::text
                 FROM unnest(i.indcollation) WITH ORDINALITY AS k(colloid, ordinality)), '[]'),
       i.indimmediate
FROM pg_catalog.pg_index AS i
JOIN pg_catalog.pg_class AS idx ON idx.oid = i.indexrelid
JOIN pg_catalog.pg_am AS am ON am.oid = idx.relam
WHERE i.indrelid = ANY($1::oid[])
ORDER BY i.indrelid, i.indexrelid`

const statisticsPrivilegesSQL = `SELECT c.oid,
       pg_catalog.has_table_privilege(c.oid, 'SELECT')
FROM pg_catalog.pg_class AS c
WHERE c.oid = ANY($1::oid[])
ORDER BY c.oid`

const statisticsMaintenanceSQL = `WITH RECURSIVE descendants(parent_oid, child_oid) AS (
    SELECT i.inhparent, i.inhrelid
    FROM pg_catalog.pg_inherits AS i
    WHERE i.inhparent = ANY($1::oid[])
  UNION ALL
    SELECT d.parent_oid, i.inhrelid
    FROM descendants AS d
    JOIN pg_catalog.pg_inherits AS i ON i.inhparent = d.child_oid
)
SELECT c.oid, st.last_analyze, st.last_autoanalyze,
       COALESCE(st.n_mod_since_analyze, 0), COALESCE(st.n_live_tup, 0),
       current_setting('default_statistics_target')::integer,
       COALESCE((SELECT o.option_value::double precision
                 FROM pg_catalog.pg_options_to_table(c.reloptions) AS o
                 WHERE o.option_name = 'autovacuum_analyze_threshold'),
                current_setting('autovacuum_analyze_threshold')::double precision)
       + COALESCE((SELECT o.option_value::double precision
                   FROM pg_catalog.pg_options_to_table(c.reloptions) AS o
                   WHERE o.option_name = 'autovacuum_analyze_scale_factor'),
                  current_setting('autovacuum_analyze_scale_factor')::double precision)
         * GREATEST(c.reltuples::double precision, 0),
       COALESCE((SELECT o.option_value::boolean
                 FROM pg_catalog.pg_options_to_table(c.reloptions) AS o
                 WHERE o.option_name = 'autovacuum_enabled'),
                current_setting('autovacuum')::boolean)
       AND current_setting('track_counts')::boolean,
       EXISTS (
           SELECT 1
           FROM descendants AS d
           LEFT JOIN pg_catalog.pg_stat_all_tables AS child_stats ON child_stats.relid = d.child_oid
           WHERE d.parent_oid = c.oid
             AND (
                 COALESCE(child_stats.n_mod_since_analyze, 0) > 0
                 OR COALESCE(child_stats.last_autoanalyze, '-infinity'::timestamptz)
                    > GREATEST(
                        COALESCE(st.last_analyze, '-infinity'::timestamptz),
                        COALESCE(st.last_autoanalyze, '-infinity'::timestamptz)
                    )
             )
       )
FROM pg_catalog.pg_class AS c
LEFT JOIN pg_catalog.pg_stat_all_tables AS st ON st.relid = c.oid
WHERE c.oid = ANY($1::oid[])
ORDER BY c.oid`

const columnStatisticsSQL = `SELECT s.schemaname, s.tablename, s.attname, s.inherited, s.null_frac,
       s.avg_width, s.n_distinct,
       COALESCE(pg_catalog.to_json(s.most_common_vals)::text, '[]'),
       s.most_common_vals IS NOT NULL,
       COALESCE(pg_catalog.to_json(s.most_common_freqs)::text, '[]'),
       COALESCE(pg_catalog.to_json(s.histogram_bounds)::text, '[]'),
       s.histogram_bounds IS NOT NULL,
       COALESCE(s.correlation, 0), s.correlation IS NOT NULL
FROM pg_catalog.pg_stats AS s
JOIN pg_catalog.pg_namespace AS n ON n.nspname = s.schemaname
JOIN pg_catalog.pg_class AS c ON c.relnamespace = n.oid AND c.relname = s.tablename
WHERE c.oid = ANY($1::oid[])
ORDER BY c.oid, s.attname`

const extendedStatisticsSQL = `SELECT e.stxrelid, e.stxname,
       COALESCE((SELECT json_agg(a.attname ORDER BY k.ordinality)::text
                 FROM unnest(e.stxkeys) WITH ORDINALITY AS k(attnum, ordinality)
                 JOIN pg_catalog.pg_attribute AS a
                   ON a.attrelid = e.stxrelid AND a.attnum = k.attnum), '[]'),
       COALESCE(pg_catalog.to_json(e.stxkind)::text, '[]'),
       pg_catalog.pg_get_statisticsobjdef(e.oid),
       COALESCE(s.n_distinct::text, ''),
       COALESCE(s.dependencies::text, ''),
       COALESCE(pg_catalog.to_json(s.most_common_vals)::text, '[]'),
       COALESCE(pg_catalog.to_json(s.most_common_freqs)::text, '[]'),
       COALESCE(pg_catalog.to_json(s.most_common_base_freqs)::text, '[]')
FROM pg_catalog.pg_statistic_ext AS e
JOIN pg_catalog.pg_namespace AS sn ON sn.oid = e.stxnamespace
LEFT JOIN pg_catalog.pg_stats_ext AS s
  ON s.statistics_schemaname = sn.nspname AND s.statistics_name = e.stxname
WHERE e.stxrelid = ANY($1::oid[])
ORDER BY e.stxrelid, e.stxname`

const partitionsSQL = `WITH RECURSIVE inventory(root_oid, relation_oid) AS (
    SELECT requested_oid, requested_oid
    FROM unnest($1::oid[]) AS requested(requested_oid)
  UNION ALL
    SELECT inventory.root_oid, inheritance.inhrelid
    FROM inventory
    JOIN pg_catalog.pg_class AS parent
      ON parent.oid = inventory.relation_oid AND parent.relkind = 'p'
    JOIN pg_catalog.pg_inherits AS inheritance
      ON inheritance.inhparent = inventory.relation_oid
)
SELECT inventory.root_oid, c.oid, n.nspname, c.relname,
       COALESCE(inh.inhparent, 0), COALESCE(p.partstrat::text, ''),
       COALESCE(pg_catalog.pg_get_partkeydef(c.oid), ''),
       COALESCE(pg_catalog.pg_get_expr(c.relpartbound, c.oid), '')
FROM inventory
JOIN pg_catalog.pg_class AS c ON c.oid = inventory.relation_oid
JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
LEFT JOIN pg_catalog.pg_inherits AS inh ON inh.inhrelid = c.oid
LEFT JOIN pg_catalog.pg_partitioned_table AS p ON p.partrelid = c.oid
ORDER BY inventory.root_oid, c.oid, inh.inhparent`

// Collector batches PostgreSQL catalog reads by relation OID.
type Collector struct {
	database *sql.DB
}

// NewCollector constructs a catalog collector.
func NewCollector(database *sql.DB) *Collector {
	return &Collector{database: database}
}

// Collect reads PostgreSQL catalog facts without reading user table data.
func (collector *Collector) Collect(ctx context.Context, relationOIDs []uint32, level MetadataLevel) ([]*Relation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if collector == nil || collector.database == nil {
		return nil, fmt.Errorf("PostgreSQL metadata collector has no database")
	}
	if len(relationOIDs) == 0 {
		return nil, nil
	}
	argument := oidArrayLiteral(relationOIDs)
	relations, order, err := collector.collectRelations(ctx, argument)
	if err != nil {
		return nil, err
	}
	if err := collector.collectColumns(ctx, argument, relations); err != nil {
		return nil, err
	}
	if err := collector.collectIndexes(ctx, argument, relations); err != nil {
		return nil, err
	}
	partial := func(err error) ([]*Relation, error) {
		base := make([]*Relation, 0, len(order))
		for _, oid := range order {
			base = append(base, baseRelation(relations[oid]))
		}
		return nil, &CollectionError{cause: err, base: base}
	}
	if level == MetadataStats {
		if err := collector.checkStatisticsPrivileges(ctx, argument, relations); err != nil {
			return partial(err)
		}
		if err := collector.collectStatisticsMaintenance(ctx, argument, relations); err != nil {
			return partial(err)
		}
		if err := collector.collectColumnStatistics(ctx, argument, relations); err != nil {
			return partial(err)
		}
		if err := collector.collectExtendedStatistics(ctx, argument, relations); err != nil {
			return partial(err)
		}
	}
	if err := collector.collectPartitions(ctx, argument, relations); err != nil {
		return partial(err)
	}
	if err := collector.collectPublications(ctx, argument, relations); err != nil {
		return partial(err)
	}
	result := make([]*Relation, 0, len(order))
	for _, oid := range order {
		result = append(result, relations[oid])
	}
	return result, nil
}

func (collector *Collector) collectRelations(ctx context.Context, argument string) (map[uint32]*Relation, []uint32, error) {
	rows, err := collector.database.QueryContext(ctx, relationsSQL, argument)
	if err != nil {
		return nil, nil, fmt.Errorf("query PostgreSQL relations: %w", err)
	}
	defer rows.Close()
	result := make(map[uint32]*Relation)
	order := make([]uint32, 0)
	for rows.Next() {
		relation := &Relation{}
		if err := rows.Scan(&relation.OID, &relation.NamespaceOID, &relation.Schema, &relation.Name, &relation.Kind, &relation.Pages, &relation.Tuples, &relation.AllVisiblePages, &relation.HasSubclasses); err != nil {
			return nil, nil, fmt.Errorf("scan PostgreSQL relation: %w", err)
		}
		result[relation.OID] = relation
		order = append(order, relation.OID)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate PostgreSQL relations: %w", err)
	}
	return result, order, nil
}

func (collector *Collector) collectColumns(ctx context.Context, argument string, relations map[uint32]*Relation) error {
	rows, err := collector.database.QueryContext(ctx, columnsSQL, argument)
	if err != nil {
		return fmt.Errorf("query PostgreSQL columns: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var oid uint32
		var column Column
		var notNull bool
		var statisticsTarget sql.NullInt32
		if err := rows.Scan(&oid, &column.AttributeNumber, &column.Name, &column.TypeOID, &column.TypeName, &column.TypeModifier, &notNull, &column.CollationOID, &column.CollationName, &statisticsTarget, &column.Identity, &column.Generated, &column.DefaultExpression, &column.SequenceBacked); err != nil {
			return fmt.Errorf("scan PostgreSQL column: %w", err)
		}
		column.Nullable = !notNull
		column.StatisticsTarget = -1
		if statisticsTarget.Valid {
			column.StatisticsTarget = statisticsTarget.Int32
		}
		if relation := relations[oid]; relation != nil {
			relation.Columns = append(relation.Columns, column)
		}
	}
	return rows.Err()
}

func (collector *Collector) checkStatisticsPrivileges(ctx context.Context, argument string, relations map[uint32]*Relation) error {
	rows, err := collector.database.QueryContext(ctx, statisticsPrivilegesSQL, argument)
	if err != nil {
		return fmt.Errorf("query PostgreSQL statistics privileges: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var oid uint32
		var allowed bool
		if err := rows.Scan(&oid, &allowed); err != nil {
			return fmt.Errorf("scan PostgreSQL statistics privileges: %w", err)
		}
		if !allowed {
			relation := relations[oid]
			if relation == nil {
				return &StatisticsPermissionError{OID: oid}
			}
			return &StatisticsPermissionError{OID: oid, Schema: relation.Schema, Relation: relation.Name}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate PostgreSQL statistics privileges: %w", err)
	}
	return nil
}

func (collector *Collector) collectStatisticsMaintenance(ctx context.Context, argument string, relations map[uint32]*Relation) error {
	rows, err := collector.database.QueryContext(ctx, statisticsMaintenanceSQL, argument)
	if err != nil {
		return fmt.Errorf("query PostgreSQL statistics maintenance: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var oid uint32
		var lastAnalyze, lastAutoAnalyze sql.NullTime
		var maintenance StatisticsMaintenance
		if err := rows.Scan(
			&oid, &lastAnalyze, &lastAutoAnalyze, &maintenance.ModificationsSinceAnalyze,
			&maintenance.LiveTuples, &maintenance.DefaultStatisticsTarget,
			&maintenance.AnalyzeThreshold, &maintenance.AutoAnalyzeEnabled,
			&maintenance.ChildStatisticsChanged,
		); err != nil {
			return fmt.Errorf("scan PostgreSQL statistics maintenance: %w", err)
		}
		if lastAnalyze.Valid {
			maintenance.LastAnalyze = lastAnalyze.Time
		}
		if lastAutoAnalyze.Valid {
			maintenance.LastAutoAnalyze = lastAutoAnalyze.Time
		}
		if relation := relations[oid]; relation != nil {
			relation.StatisticsMaintenance = maintenance
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate PostgreSQL statistics maintenance: %w", err)
	}
	return nil
}

func (collector *Collector) collectIndexes(ctx context.Context, argument string, relations map[uint32]*Relation) error {
	rows, err := collector.database.QueryContext(ctx, indexesSQL, argument)
	if err != nil {
		return fmt.Errorf("query PostgreSQL indexes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var oid uint32
		var index Index
		var keyColumns, includeColumns, directions, nullOrdering, operatorClasses, collations string
		var builtinDefaultClasses, collationOIDs string
		if err := rows.Scan(
			&oid, &index.OID, &index.Name, &index.AccessMethod, &index.Unique, &index.Primary,
			&index.Valid, &index.Ready, &index.Live, &index.Clustered, &index.NullsNotDistinct,
			&index.Pages, &index.Tuples,
			&keyColumns, &includeColumns, &directions, &nullOrdering, &operatorClasses,
			&collations, &index.Expression, &index.Predicate, &builtinDefaultClasses, &collationOIDs, &index.UniqueImmediate,
		); err != nil {
			return fmt.Errorf("scan PostgreSQL index: %w", err)
		}
		arrays := []struct {
			label  string
			raw    string
			target *[]string
		}{
			{label: "key columns", raw: keyColumns, target: &index.KeyColumns},
			{label: "include columns", raw: includeColumns, target: &index.IncludeColumns},
			{label: "directions", raw: directions, target: &index.Directions},
			{label: "null ordering", raw: nullOrdering, target: &index.NullOrdering},
			{label: "operator classes", raw: operatorClasses, target: &index.OperatorClasses},
			{label: "collations", raw: collations, target: &index.Collations},
		}
		for _, item := range arrays {
			if err := json.Unmarshal([]byte(item.raw), item.target); err != nil {
				return fmt.Errorf("decode PostgreSQL index %s: %w", item.label, err)
			}
		}
		if err := json.Unmarshal([]byte(builtinDefaultClasses), &index.OperatorClassBuiltinDefault); err != nil {
			return fmt.Errorf("decode PostgreSQL index builtin opclass evidence: %w", err)
		}
		if err := json.Unmarshal([]byte(collationOIDs), &index.CollationOIDs); err != nil {
			return fmt.Errorf("decode PostgreSQL index collation identities: %w", err)
		}
		if relation := relations[oid]; relation != nil {
			relation.Indexes = append(relation.Indexes, index)
		}
	}
	return rows.Err()
}

func (collector *Collector) collectColumnStatistics(ctx context.Context, argument string, relations map[uint32]*Relation) error {
	rows, err := collector.database.QueryContext(ctx, columnStatisticsSQL, argument)
	if err != nil {
		return fmt.Errorf("query PostgreSQL column statistics: %w", err)
	}
	defer rows.Close()
	byName := relationNameMap(relations)
	for rows.Next() {
		var schema, table, mcv, frequencies, histogram string
		var statistic ColumnStatistics
		if err := rows.Scan(
			&schema, &table, &statistic.Column, &statistic.Inherited,
			&statistic.NullFraction, &statistic.AverageWidth, &statistic.NDistinct,
			&mcv, &statistic.HasMostCommonValues, &frequencies,
			&histogram, &statistic.HasHistogram, &statistic.Correlation,
			&statistic.HasCorrelation,
		); err != nil {
			return fmt.Errorf("scan PostgreSQL column statistics: %w", err)
		}
		statistic.MostCommonValues, err = decodeStatisticTextValues(mcv)
		if err != nil {
			return fmt.Errorf("decode PostgreSQL most-common values: %w", err)
		}
		if err := json.Unmarshal([]byte(frequencies), &statistic.MostCommonFreqs); err != nil {
			return fmt.Errorf("decode PostgreSQL most-common frequencies: %w", err)
		}
		statistic.HistogramBounds, err = decodeStatisticTextValues(histogram)
		if err != nil {
			return fmt.Errorf("decode PostgreSQL histogram: %w", err)
		}
		if relation := byName[schema+"\x00"+table]; relation != nil {
			relation.Statistics = append(relation.Statistics, statistic)
		}
	}
	return rows.Err()
}

// decodeStatisticTextValues preserves pg_stats' type-independent values as
// text. PostgreSQL's to_json(anyarray) emits JSON numbers and booleans for
// typed columns, so decoding directly into []string rejects valid statistics.
// JSON strings are unquoted; other values retain their compact JSON spelling.
func decodeStatisticTextValues(raw string) ([]string, error) {
	var values []json.RawMessage
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return nil, err
	}
	result := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := bytes.TrimSpace(value)
		if len(trimmed) > 0 && trimmed[0] == '"' {
			var text string
			if err := json.Unmarshal(trimmed, &text); err != nil {
				return nil, err
			}
			result = append(result, text)
			continue
		}
		result = append(result, string(trimmed))
	}
	return result, nil
}

func (collector *Collector) collectExtendedStatistics(ctx context.Context, argument string, relations map[uint32]*Relation) error {
	rows, err := collector.database.QueryContext(ctx, extendedStatisticsSQL, argument)
	if err != nil {
		return fmt.Errorf("query PostgreSQL extended statistics: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var oid uint32
		var statistic ExtendedStatistics
		var columns, kinds, frequencies, baseFrequencies string
		if err := rows.Scan(
			&oid, &statistic.Name, &columns, &kinds, &statistic.Definition,
			&statistic.NDistinct, &statistic.Dependencies, &statistic.MostCommonValues,
			&frequencies, &baseFrequencies,
		); err != nil {
			return fmt.Errorf("scan PostgreSQL extended statistics: %w", err)
		}
		if err := json.Unmarshal([]byte(columns), &statistic.Columns); err != nil {
			return fmt.Errorf("decode PostgreSQL extended statistics columns: %w", err)
		}
		if err := json.Unmarshal([]byte(kinds), &statistic.Kinds); err != nil {
			return fmt.Errorf("decode PostgreSQL extended statistics kinds: %w", err)
		}
		if err := json.Unmarshal([]byte(frequencies), &statistic.MostCommonFrequencies); err != nil {
			return fmt.Errorf("decode PostgreSQL extended most-common frequencies: %w", err)
		}
		if err := json.Unmarshal([]byte(baseFrequencies), &statistic.MostCommonBaseFrequencies); err != nil {
			return fmt.Errorf("decode PostgreSQL extended base frequencies: %w", err)
		}
		if relation := relations[oid]; relation != nil {
			relation.ExtendedStatistics = append(relation.ExtendedStatistics, statistic)
		}
	}
	return rows.Err()
}

func (collector *Collector) collectPartitions(ctx context.Context, argument string, relations map[uint32]*Relation) error {
	rows, err := collector.database.QueryContext(ctx, partitionsSQL, argument)
	if err != nil {
		return fmt.Errorf("query PostgreSQL partitions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var rootOID uint32
		var partition Partition
		if err := rows.Scan(&rootOID, &partition.RelationOID, &partition.Schema, &partition.Name, &partition.ParentOID, &partition.Strategy, &partition.KeyDefinition, &partition.Bound); err != nil {
			return fmt.Errorf("scan PostgreSQL partition: %w", err)
		}
		if relation := relations[rootOID]; relation != nil {
			relation.PartitionInventory = append(relation.PartitionInventory, partition)
			if partition.RelationOID == rootOID {
				relation.Partitions = append(relation.Partitions, partition)
			}
		}
	}
	return rows.Err()
}

const publicationsSQL = `SELECT c.oid, c.relreplident::text,
       COALESCE((SELECT json_agg(json_build_object('Name', p.pubname, 'Update', p.pubupdate, 'Delete', p.pubdelete) ORDER BY p.pubname)::text
                   FROM pg_catalog.pg_publication AS p
                  WHERE p.puballtables
                     OR EXISTS (
                            SELECT 1
                            FROM pg_catalog.pg_publication_rel AS pr
                            WHERE pr.prpubid = p.oid AND pr.prrelid = c.oid
                        )), '[]')
FROM pg_catalog.pg_class AS c
WHERE c.oid = ANY($1::oid[])
ORDER BY c.oid`

func (collector *Collector) collectPublications(ctx context.Context, argument string, relations map[uint32]*Relation) error {
	rows, err := collector.database.QueryContext(ctx, publicationsSQL, argument)
	if err != nil {
		return fmt.Errorf("query PostgreSQL publications: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var oid uint32
		var identity, encoded string
		if err := rows.Scan(&oid, &identity, &encoded); err != nil {
			return fmt.Errorf("scan PostgreSQL publications: %w", err)
		}
		relation := relations[oid]
		if relation == nil {
			continue
		}
		relation.ReplicaIdentity = identity
		if err := json.Unmarshal([]byte(encoded), &relation.Publications); err != nil {
			return fmt.Errorf("decode PostgreSQL publications: %w", err)
		}
	}
	return rows.Err()
}

func relationNameMap(relations map[uint32]*Relation) map[string]*Relation {
	result := make(map[string]*Relation, len(relations))
	for _, relation := range relations {
		result[relation.Schema+"\x00"+relation.Name] = relation
	}
	return result
}

func oidArrayLiteral(oids []uint32) string {
	copyOfOIDs := append([]uint32(nil), oids...)
	sort.Slice(copyOfOIDs, func(i, j int) bool { return copyOfOIDs[i] < copyOfOIDs[j] })
	parts := make([]string, 0, len(copyOfOIDs))
	var previous uint32
	for i, oid := range copyOfOIDs {
		if i > 0 && oid == previous {
			continue
		}
		parts = append(parts, strconv.FormatUint(uint64(oid), 10))
		previous = oid
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// SnapshotDigest returns a stable catalog/statistics fingerprint.
func SnapshotDigest(relations []*Relation) string {
	clones := make([]*Relation, 0, len(relations))
	for _, relation := range relations {
		clone := cloneRelation(relation)
		if clone == nil {
			continue
		}
		sort.Slice(clone.PartitionInventory, func(i, j int) bool {
			left, right := clone.PartitionInventory[i], clone.PartitionInventory[j]
			if left.RelationOID != right.RelationOID {
				return left.RelationOID < right.RelationOID
			}
			if left.ParentOID != right.ParentOID {
				return left.ParentOID < right.ParentOID
			}
			if left.Schema != right.Schema {
				return left.Schema < right.Schema
			}
			return left.Name < right.Name
		})
		clones = append(clones, clone)
	}
	sort.Slice(clones, func(i, j int) bool { return clones[i].OID < clones[j].OID })
	payload, _ := json.Marshal(clones)
	return digest(string(payload))
}
