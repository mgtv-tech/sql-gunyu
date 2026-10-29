package analysis

// TableSnapshot projects only metadata already collected for this request.
type TableSnapshot struct {
	ID         string           `json:"id"`
	Identity   RelationIdentity `json:"identity"`
	References []TableReference `json:"references"`
	Structure  TableStructure   `json:"structure"`
	Statistics TableStatistics  `json:"statistics"`
}

// RelationIdentity preserves schema and identifier case.
type RelationIdentity struct {
	Catalog string `json:"catalog,omitempty"`
	Schema  string `json:"schema"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
}

// TableReference identifies one binder-owned physical-table occurrence.
type TableReference struct {
	ID           string    `json:"id"`
	QueryBlockID string    `json:"query_block_id"`
	Alias        string    `json:"alias,omitempty"`
	Role         string    `json:"role"`
	Location     *Location `json:"location,omitempty"`
}

// TableStructure declares its collected scope; an empty catalog is not assumed.
type TableStructure struct {
	Status      string                 `json:"status"`
	Scope       []string               `json:"scope"`
	SnapshotID  string                 `json:"snapshot_id,omitempty"`
	Columns     []ColumnDefinition     `json:"columns"`
	Indexes     []IndexDefinition      `json:"indexes"`
	Constraints []ConstraintDefinition `json:"constraints"`
	Properties  *TableProperties       `json:"properties,omitempty"`
	Limitations []Notice               `json:"limitations"`
}

// ColumnDefinition distinguishes unknown properties from known false values.
type ColumnDefinition struct {
	Name      string `json:"name"`
	Position  int    `json:"position"`
	Type      string `json:"type"`
	Nullable  *bool  `json:"nullable"`
	Charset   string `json:"charset,omitempty"`
	Collation string `json:"collation,omitempty"`
	Generated *bool  `json:"generated"`
	Identity  *bool  `json:"identity"`
}

// IndexDefinition is shared by existing and hypothetical designs.
type IndexDefinition struct {
	ID              string                     `json:"id"`
	Name            string                     `json:"name"`
	Method          string                     `json:"method"`
	Unique          *bool                      `json:"unique"`
	Primary         *bool                      `json:"primary"`
	Visible         *bool                      `json:"visible"`
	Valid           *bool                      `json:"valid"`
	Keys            []IndexKeyPart             `json:"keys"`
	Include         []string                   `json:"include"`
	PredicateStatus string                     `json:"predicate_status"`
	MySQL           *MySQLIndexProperties      `json:"mysql,omitempty"`
	PostgreSQL      *PostgreSQLIndexProperties `json:"postgresql,omitempty"`
}

// IndexKeyPart preserves order, prefix units and expression availability.
type IndexKeyPart struct {
	Column           string `json:"column,omitempty"`
	ExpressionStatus string `json:"expression_status,omitempty"`
	Direction        string `json:"direction"`
	PrefixLength     *int64 `json:"prefix_length"`
	PrefixUnit       string `json:"prefix_unit,omitempty"`
	NullOrdering     string `json:"null_ordering,omitempty"`
	OperatorClass    string `json:"operator_class,omitempty"`
	Collation        string `json:"collation,omitempty"`
}

// MySQLIndexProperties holds dialect-specific visibility evidence.
type MySQLIndexProperties struct {
	Invisible *bool `json:"invisible"`
}

// PostgreSQLIndexProperties preserves independently observed catalog flags.
type PostgreSQLIndexProperties struct {
	Ready            *bool `json:"ready"`
	Live             *bool `json:"live"`
	UniqueImmediate  *bool `json:"unique_immediate"`
	NullsNotDistinct *bool `json:"nulls_not_distinct"`
}

// ConstraintDefinition is emitted only from collected constraint evidence.
type ConstraintDefinition struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Columns []string `json:"columns"`
}

// TableProperties contains collected dialect storage properties.
type TableProperties struct {
	StorageEngine string `json:"storage_engine,omitempty"`
}

// Metric preserves known zero and distinguishes unavailable estimates.
type Metric[T any] struct {
	Status   string  `json:"status"`
	Value    *T      `json:"value"`
	Source   string  `json:"source,omitempty"`
	Accuracy string  `json:"accuracy,omitempty"`
	Reason   *Notice `json:"reason,omitempty"`
}

// TableStatistics never exposes samples, histogram boundaries or MCV values.
type TableStatistics struct {
	Status        string             `json:"status"`
	Scope         []string           `json:"scope"`
	SnapshotID    string             `json:"snapshot_id,omitempty"`
	Freshness     string             `json:"freshness"`
	EstimatedRows Metric[float64]    `json:"estimated_rows"`
	DataBytes     Metric[int64]      `json:"data_bytes"`
	IndexBytes    Metric[int64]      `json:"index_bytes"`
	Columns       []ColumnStatistics `json:"columns"`
	Indexes       []IndexStatistics  `json:"indexes"`
	Limitations   []Notice           `json:"limitations"`
}

// ColumnStatistics exposes estimates and availability, not business values.
type ColumnStatistics struct {
	Name                    string          `json:"name"`
	EstimatedDistinctValues Metric[float64] `json:"estimated_distinct_values"`
	DistinctRatio           Metric[float64] `json:"distinct_ratio"`
	NullFraction            Metric[float64] `json:"null_fraction"`
	AverageWidthBytes       Metric[float64] `json:"average_width_bytes"`
	HistogramStatus         string          `json:"histogram_status"`
}

// IndexStatistics describes observed prefix cardinalities.
type IndexStatistics struct {
	IndexID             string            `json:"index_id"`
	PrefixCardinalities []Metric[float64] `json:"prefix_cardinalities"`
}
