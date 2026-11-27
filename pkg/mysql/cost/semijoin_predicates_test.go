package cost

import (
	"context"
	"math"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/require"
)

func buildSemijoinTestQuery(t *testing.T, sql string, infos map[string]*db.TableInfo) (*LogicalQuery, map[relation.Key]*db.TableInfo) {
	t.Helper()
	parsed, err := parser.ParseOneStmt(sql)
	require.NoError(t, err)
	stmt := parser.ConvertTiDBStmtToCustom(parsed)
	keyed := make(map[relation.Key]*db.TableInfo, len(infos))
	for name, info := range infos {
		if info.Meta.Schema == "" {
			info.Meta.Schema = "test"
		}
		if info.Meta.Engine == "" {
			info.Meta.Engine = "InnoDB"
		}
		if info.Stats != nil && info.Stats.MySQLVersion.Major == 0 {
			v := util.ParseVersion("8.0.36")
			info.Stats.MySQLVersion = v
			info.Stats.OptimizerSwitches = db.DefaultOptimizerSwitchesFor(&v)
		}
		keyed[relation.Key{Database: info.Meta.Schema, Table: name}] = info
	}
	vt, err := explain.NewVirtualTableBuilder().
		WithDefaultDatabase("test").
		WithCanonicalizer(relation.MustCanonicalizer(1)).
		WithColumnProvider(indexmatrix.Provider{Tables: infos}).
		BuildVirtualTable(stmt)
	require.NoError(t, err)
	q, err := BuildLogicalQuery(stmt, vt)
	require.NoError(t, err)
	return q, keyed
}

func makeTypedSemijoinTableInfo(name string, rows int64, cols []*db.TableColumnMeta, colStats []*db.ColumnStats) *db.TableInfo {
	info := createTestTableInfo(name, rows)
	info.Meta.Schema = "test"
	info.Meta.Engine = "InnoDB"
	v := util.ParseVersion("8.0.36")
	info.Stats.MySQLVersion = v
	info.Stats.OptimizerSwitches = db.DefaultOptimizerSwitchesFor(&v)
	info.Meta.Columns = nil
	info.Meta.ColumnMap = collections.NewMap[string, *db.TableColumnMeta]()
	info.Meta.Indexes = collections.NewMap[string, *db.TableIndexMeta]()
	info.Columns = nil
	info.Stats.Columns = nil
	for i, c := range cols {
		c.TableSchema = "test"
		c.TableName = name
		c.OrdinalPosition = uint64(i + 1)
		info.Meta.Columns = append(info.Meta.Columns, c)
		info.Meta.ColumnMap.Set(c.NameL, c)
		cs := colStats[i]
		info.Columns = append(info.Columns, &db.TableColumnInfo{Meta: c, Stats: cs})
		info.Stats.Columns = append(info.Stats.Columns, cs)
	}
	info.Stats.InitColumnsMap()
	pkMeta := &db.TableIndexMeta{
		Name: "PRIMARY", Table: name,
		Columns: []*db.IndexColMeta{{
			IndexName: "PRIMARY", ColumnName: "id", ColumnNameL: "id",
			SeqInIndex: 1, IsPrimary: true, IsUnique: true, Cardinality: rows,
		}},
	}
	pkStats := &db.IndexStats{
		Name: "PRIMARY", IsPrimary: true, IsUnique: true,
		Cardinality: rows, PrefixCardinalities: []int64{rows},
		Columns:    []*db.IndexColumn{{Name: "id", NameL: "id", Position: 1}},
		IndexPages: max(rows/64, 1) + 1, LeafPages: max(rows/64, 1), TreeHeight: 2, KeyLength: 8,
	}
	full := true
	pkIdx := (&db.TableIndexInfo{Meta: pkMeta, Stats: pkStats}).WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
		"id": {FullWidth: &full, Collation: "A", IndexType: "BTREE"},
	})
	info.Meta.Indexes.Set("PRIMARY", pkIdx.Meta)
	info.Indexes = []*db.TableIndexInfo{pkIdx}
	info.Stats.Indexes = []*db.IndexStats{pkIdx.Stats}
	info.FirstColIndexes = map[string][]*db.TableIndexInfo{"id": {pkIdx}}
	info.ColIndexes = map[string][]*db.TableIndexInfo{"id": {pkIdx}}
	return info
}

func addSemijoinTestCandidateIndex(t *testing.T, design *PhysicalDesign, infos map[relation.Key]*db.TableInfo, table string, cols []string) *db.VirtualIndex {
	t.Helper()
	rk := relation.Key{Database: "test", Table: table}
	idx, err := infos[rk].BuildVirtualIndex(table, cols, false)
	require.NoError(t, err)
	design.Tables[rk].AddedIndexes = append(design.Tables[rk].AddedIndexes, idx)
	return idx
}

func findPlanByStrategy(root *PlanNode, strategy string) *PlanNode {
	if root == nil {
		return nil
	}
	if s, _ := root.Details["strategy"].(string); s == strategy {
		return root
	}
	for _, child := range root.Children {
		if found := findPlanByStrategy(child, strategy); found != nil {
			return found
		}
	}
	return nil
}

func TestCheckCorrelationCompatibility(t *testing.T) {
	cases := []struct {
		name      string
		outerCol  *db.TableColumnMeta
		innerCol  *db.TableColumnMeta
		wantMatch bool
	}{
		{
			name:      "same_signed_int_different_display_width",
			outerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "int", ColumnType: "int(10)", DataTypeClass: db.ColumnDataTypeInt},
			innerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "int", ColumnType: "int(11)", DataTypeClass: db.ColumnDataTypeInt},
			wantMatch: true,
		},
		{
			name:      "same_unsigned_bigint_zerofill",
			outerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "bigint", ColumnType: "bigint(20) unsigned", DataTypeClass: db.ColumnDataTypeInt},
			innerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "bigint", ColumnType: "bigint(20) unsigned zerofill", DataTypeClass: db.ColumnDataTypeInt},
			wantMatch: true,
		},
		{
			name:      "varchar_same_charset_collation",
			outerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
			innerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "varchar", ColumnType: "varchar(64)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
			wantMatch: true,
		},
		{
			name:      "char_same_charset_collation",
			outerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "char", ColumnType: "char(16)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_bin"},
			innerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "char", ColumnType: "char(32)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_bin"},
			wantMatch: true,
		},
		{
			name:      "datetime_same_family",
			outerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "datetime", ColumnType: "datetime", DataTypeClass: db.ColumnDataTypeOther},
			innerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "datetime", ColumnType: "datetime(6)", DataTypeClass: db.ColumnDataTypeOther},
			wantMatch: true,
		},
		{
			name:      "date_same_family",
			outerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "date", ColumnType: "date", DataTypeClass: db.ColumnDataTypeOther},
			innerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "date", ColumnType: "date", DataTypeClass: db.ColumnDataTypeOther},
			wantMatch: true,
		},
		{
			name:      "decimal_same_scale",
			outerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "decimal", ColumnType: "decimal(10,2)", DataTypeClass: db.ColumnDataTypeFloat},
			innerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "decimal", ColumnType: "decimal(12,2)", DataTypeClass: db.ColumnDataTypeFloat},
			wantMatch: true,
		},
		// Counterexamples: reject implicit conversion / collation / scale mismatch.
		{
			name:      "counterexample_char_vs_varchar",
			outerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
			innerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "char", ColumnType: "char(16)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
			wantMatch: false,
		},
		{
			name:      "counterexample_cross_signedness_int",
			outerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
			innerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "int", ColumnType: "int unsigned", DataTypeClass: db.ColumnDataTypeInt},
			wantMatch: false,
		},
		{
			name:      "counterexample_cross_family_int_bigint",
			outerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
			innerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
			wantMatch: false,
		},
		{
			name:      "counterexample_cross_collation",
			outerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
			innerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_bin"},
			wantMatch: false,
		},
		{
			name:      "counterexample_cross_charset",
			outerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_general_ci"},
			innerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "latin1", CollationName: "latin1_swedish_ci"},
			wantMatch: false,
		},
		{
			name:      "counterexample_missing_collation",
			outerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: ""},
			innerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: ""},
			wantMatch: false,
		},
		{
			name:      "counterexample_decimal_scale_mismatch",
			outerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "decimal", ColumnType: "decimal(10,2)", DataTypeClass: db.ColumnDataTypeFloat},
			innerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "decimal", ColumnType: "decimal(10,4)", DataTypeClass: db.ColumnDataTypeFloat},
			wantMatch: false,
		},
		{
			name:      "counterexample_date_vs_datetime",
			outerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "date", ColumnType: "date", DataTypeClass: db.ColumnDataTypeOther},
			innerCol:  &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "datetime", ColumnType: "datetime", DataTypeClass: db.ColumnDataTypeOther},
			wantMatch: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			compat := CheckCorrelationCompatibility(tc.outerCol, tc.innerCol, parser.OpEQ)
			require.Equal(t, tc.wantMatch, compat.IndexRefUsable, "CheckCorrelationCompatibility(%s): %+v", tc.name, compat)

			pInfo := makeTypedSemijoinTableInfo("p", 1000,
				[]*db.TableColumnMeta{
					{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
					tc.outerCol,
				},
				[]*db.ColumnStats{
					{Name: "id", DistinctCount: 1000},
					{Name: "k", DistinctCount: 1000},
				},
			)
			cInfo := makeTypedSemijoinTableInfo("c", 200000,
				[]*db.TableColumnMeta{
					{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
					tc.innerCol,
					{Name: "flag", NameL: "flag", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
				},
				[]*db.ColumnStats{
					{Name: "id", DistinctCount: 200000},
					{Name: "k", DistinctCount: 10000},
					{Name: "flag", DistinctCount: 10},
				},
			)
			q, keyed := buildSemijoinTestQuery(t,
				"SELECT p.id FROM p WHERE EXISTS (SELECT 1 FROM c WHERE c.k = p.k AND c.flag = 1)",
				map[string]*db.TableInfo{"p": pInfo, "c": cInfo})
			backend := NewInternalWhatIfBackend(nil, keyed)
			design := NewPhysicalDesign(keyed)
			addSemijoinTestCandidateIndex(t, design, keyed, "c", []string{"k", "flag"})
			plan, err := backend.Optimize(context.Background(), q, design, RecommendationOptimizeOptions())
			require.NoError(t, err)
			require.True(t, plan.Valid)
			hasParam := findPlanByStrategy(plan.Root, parameterizedExistenceStrategy) != nil
			require.Equal(t, tc.wantMatch, hasParam, "PARAMETERIZED_EXISTS eligibility mismatch for %s (root=%s)", tc.name, plan.Root)
		})
	}
}

func TestNullableCorrelationNullEqAndNotInSemantics(t *testing.T) {
	t.Run("nullable_outer_key_deducts_NonNullOuterFrac_and_forbids_early_stop", func(t *testing.T) {
		buildCase := func(outerNulls int, outerNullable bool) (*QueryPlanEstimate, *existenceProbe) {
			pInfo := makeTypedSemijoinTableInfo("p", 1000,
				[]*db.TableColumnMeta{
					{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
					{Name: "k", NameL: "k", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, IsNullable: outerNullable},
				},
				[]*db.ColumnStats{
					{Name: "id", DistinctCount: 1000},
					{Name: "k", DistinctCount: 500, NullCount: outerNulls},
				},
			)
			cInfo := makeTypedSemijoinTableInfo("c", 100000,
				[]*db.TableColumnMeta{
					{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
					{Name: "k", NameL: "k", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
					{Name: "flag", NameL: "flag", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
				},
				[]*db.ColumnStats{
					{Name: "id", DistinctCount: 100000},
					{Name: "k", DistinctCount: 1000},
					{Name: "flag", DistinctCount: 10},
				},
			)
			q, keyed := buildSemijoinTestQuery(t,
				"SELECT p.id FROM p WHERE EXISTS (SELECT 1 FROM c WHERE c.k = p.k AND c.flag = 1) ORDER BY p.id LIMIT 10",
				map[string]*db.TableInfo{"p": pInfo, "c": cInfo})
			backend := NewInternalWhatIfBackend(nil, keyed)
			design := NewPhysicalDesign(keyed)
			addSemijoinTestCandidateIndex(t, design, keyed, "c", []string{"k", "flag"})
			opts := RecommendationOptimizeOptions()
			probe := backend.buildExistenceProbe(q.Subqueries[0], q.Tables[0], design, opts, maxExistenceProbeDepth)
			require.NotNil(t, probe)
			plan, err := backend.Optimize(context.Background(), q, design, opts)
			require.NoError(t, err)
			return plan, probe
		}

		_, probeNonNull := buildCase(0, false)
		planHalfNull, probeHalfNull := buildCase(500, true)

		require.InDelta(t, 1.0, probeNonNull.nonNullOuterFrac, 1e-6)
		require.InDelta(t, 0.5, probeHalfNull.nonNullOuterFrac, 1e-6)
		require.Equal(t, EvidenceHeuristic, probeHalfNull.tier, "nullable correlation must degrade to EvidenceHeuristic")
		require.InDelta(t, probeNonNull.cost*0.5, probeHalfNull.cost, probeNonNull.cost*0.05)
		require.InDelta(t, probeNonNull.rowsRead*0.5, probeHalfNull.rowsRead, probeNonNull.rowsRead*0.05)
		require.InDelta(t, probeNonNull.hit*0.5, probeHalfNull.hit, 1e-6)
		require.NotContains(t, planHalfNull.Warnings, parameterizedExistenceWarning)
		if limitNode := findCorrelatedSubqueryTestPlanNode(planHalfNull.Root, PlanLimit); limitNode != nil {
			_, hasEarlyStop := limitNode.Details["processed_outer_bindings"]
			require.False(t, hasEarlyStop, "nullable EvidenceHeuristic probe must not apply LIMIT early-stop")
		}
	})

	t.Run("counterexample_null_safe_eq_nullable_never_unique_or_null_eliminating", func(t *testing.T) {
		nullableCol := &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, IsNullable: true}
		nonNullCol := &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, IsNullable: false}

		for _, pair := range [][2]*db.TableColumnMeta{
			{nullableCol, nullableCol},
			{nullableCol, nonNullCol},
			{nonNullCol, nullableCol},
		} {
			compat := CheckCorrelationCompatibility(pair[0], pair[1], parser.OpNullEQ)
			require.True(t, compat.NullSafeMatch)
			require.True(t, compat.HasNullableSide)
			require.False(t, compat.IndexEqRefUnique, "<=> touching any nullable side must NEVER be treated as unique single-row eq_ref")
		}

		compatNonNull := CheckCorrelationCompatibility(nonNullCol, nonNullCol, parser.OpNullEQ)
		require.True(t, compatNonNull.IndexRefUsable)
		require.True(t, compatNonNull.IndexEqRefUnique)
		require.False(t, compatNonNull.HasNullableSide)
	})

	t.Run("counterexample_not_in_nullable_either_side_never_enters_antijoin", func(t *testing.T) {
		for _, tc := range []struct {
			name          string
			outerNullable bool
			outerNulls    int
			innerNullable bool
			innerNulls    int
			wantAntiJoin  bool
			wantNullAware bool
			wantZeroRows  bool
		}{
			{"inner_nullable_with_nulls", false, 0, true, 50, false, true, true},
			{"outer_nullable_with_nulls", true, 400, false, 0, false, true, false},
			{"both_non_null_80_allows_antijoin", false, 0, false, 0, true, false, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pInfo := makeTypedSemijoinTableInfo("p", 1000,
					[]*db.TableColumnMeta{
						{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
						{Name: "k", NameL: "k", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, IsNullable: tc.outerNullable},
					},
					[]*db.ColumnStats{
						{Name: "id", DistinctCount: 1000},
						{Name: "k", DistinctCount: 600, NullCount: tc.outerNulls},
					},
				)
				cRows := int64(5000)
				if tc.wantAntiJoin {
					cRows = 5
				}
				cInfo := makeTypedSemijoinTableInfo("c", cRows,
					[]*db.TableColumnMeta{
						{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
						{Name: "k", NameL: "k", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, IsNullable: tc.innerNullable},
					},
					[]*db.ColumnStats{
						{Name: "id", DistinctCount: cRows},
						{Name: "k", DistinctCount: min(cRows, int64(500)), NullCount: tc.innerNulls},
					},
				)
				q, keyed := buildSemijoinTestQuery(t,
					"SELECT p.id FROM p WHERE p.k NOT IN (SELECT c.k FROM c)",
					map[string]*db.TableInfo{"p": pInfo, "c": cInfo})
				backend := NewInternalWhatIfBackend(nil, keyed)
				require.Equal(t, tc.wantAntiJoin, backend.notInBothSidesNonNull(q, q.Subqueries[0]))
				plan, err := backend.Optimize(context.Background(), q, NewPhysicalDesign(keyed), RecommendationOptimizeOptions())
				require.NoError(t, err)
				require.True(t, plan.Valid)

				antiNode := findPlanByStrategy(plan.Root, "HASH_ANTI_JOIN")
				if !tc.wantAntiJoin {
					require.Nil(t, antiNode, "nullable NOT IN must NEVER enter HASH_ANTI_JOIN, root=%s", plan.Root)
					require.Equal(t, true, plan.Root.Details["null_aware"], "nullable NOT IN must keep null_aware=true")
				} else {
					require.NotNil(t, antiNode, "both-non-null NOT IN on MySQL 8.0.36 should select HASH_ANTI_JOIN on small inner table, root=%s", plan.Root)
				}
				if tc.wantZeroRows {
					require.Equal(t, int64(0), plan.OutputRows)
				} else if tc.outerNullable && tc.outerNulls > 0 {
					require.LessOrEqual(t, plan.OutputRows, int64(600))
					require.Contains(t, plan.Warnings, "NOT IN outer operand is nullable; rows with NULL outer values evaluate to UNKNOWN and are discarded by WHERE")
				}
			})
		}
	})

	t.Run("typed_constant_and_table_unique_after_bindings", func(t *testing.T) {
		info := makeTypedSemijoinTableInfo("tenants", 1000,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
				{Name: "tenant_code", NameL: "tenant_code", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
				{Name: "account_no", NameL: "account_no", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
			},
			[]*db.ColumnStats{
				{Name: "id", DistinctCount: 1000},
				{Name: "tenant_code", DistinctCount: 10},
				{Name: "account_no", DistinctCount: 100},
			},
		)
		full := true
		ukMeta := &db.TableIndexMeta{
			Name: "uk_tenant_acct", Table: "tenants",
			Columns: []*db.IndexColMeta{
				{IndexName: "uk_tenant_acct", ColumnName: "tenant_code", ColumnNameL: "tenant_code", SeqInIndex: 1, IsUnique: true, Cardinality: 10},
				{IndexName: "uk_tenant_acct", ColumnName: "account_no", ColumnNameL: "account_no", SeqInIndex: 2, IsUnique: true, Cardinality: 1000},
			},
		}
		ukStats := &db.IndexStats{
			Name: "uk_tenant_acct", IsUnique: true, Cardinality: 1000, PrefixCardinalities: []int64{10, 1000},
			Columns: []*db.IndexColumn{{Name: "tenant_code", NameL: "tenant_code", Position: 1}, {Name: "account_no", NameL: "account_no", Position: 2}},
		}
		uk := (&db.TableIndexInfo{Meta: ukMeta, Stats: ukStats}).WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
			"tenant_code": {FullWidth: &full, Collation: "A", IndexType: "BTREE"},
			"account_no":  {FullWidth: &full, Collation: "A", IndexType: "BTREE"},
		})
		info.Indexes = append(info.Indexes, uk)
		info.Meta.Indexes.Set("uk_tenant_acct", ukMeta)

		qUnbound, _ := buildSemijoinTestQuery(t, "SELECT t.id FROM tenants t", map[string]*db.TableInfo{"tenants": info})
		uniqueUnbound, _, _ := TableUniqueAfterBindings(qUnbound.Tables[0], info, []string{"account_no"}, nil, nil)
		require.False(t, uniqueUnbound, "without binding tenant_code, account_no alone is not unique")

		bound := map[string]TypedConstant{"tenant_code": {Kind: TypedConstString, StrVal: "ACME"}}
		uniqueBound, _, _ := TableUniqueAfterBindings(qUnbound.Tables[0], info, []string{"account_no"}, bound, nil)
		require.True(t, uniqueBound, "after binding tenant_code='ACME', account_no is unique via uk_tenant_acct")
	})
}

func TestBindParameterizedIndexAccessAndFirstMatchWork(t *testing.T) {
	oInfo := makeTypedSemijoinTableInfo("orders", 10000,
		[]*db.TableColumnMeta{
			{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
			{Name: "customer_id", NameL: "customer_id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
			{Name: "status", NameL: "status", DataType: "varchar", ColumnType: "varchar(16)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
			{Name: "amount", NameL: "amount", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
			{Name: "note", NameL: "note", DataType: "varchar", ColumnType: "varchar(64)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
		},
		[]*db.ColumnStats{
			{Name: "id", DistinctCount: 10000},
			{Name: "customer_id", DistinctCount: 100},
			{Name: "status", DistinctCount: 5},
			{Name: "amount", DistinctCount: 1000},
			{Name: "note", DistinctCount: 100},
		},
	)
	costCtx := NewCostContext(nil)
	costCtx.wholeQueryCost = true

	t.Run("100_keys_x_100_rows_1pct_non_indexed_residual_independent_arithmetic", func(t *testing.T) {
		idxNonCov, err := oInfo.BuildVirtualIndex("orders", []string{"customer_id"}, false)
		require.NoError(t, err)
		idxCov, err := oInfo.BuildVirtualIndex("orders", []string{"customer_id", "note"}, false)
		require.NoError(t, err)

		// Controlled population: 100 keys x 100 rows/key (F_span = 100),
		// c_span = 1.0, s_idx = 1.0, s_tbl = 0.01 (1% non-indexed residual).
		// Failed keys (c_span - c_qual) MUST pay full F_span index scan & table fetches;
		// hit keys pay order-statistic (F_span+1)/(m_hit+1).
		fSpan := 100.0
		cSpan := 1.0
		sIdx := 1.0
		sTbl := 0.01
		cQual := -math.Expm1(-fSpan * sIdx * sTbl)
		mHit := (fSpan * sIdx * sTbl) / cQual
		expectedHitRows := (fSpan + 1.0) / (mHit + 1.0)
		expectedTotalRows := (cSpan-cQual)*fSpan + cQual*expectedHitRows

		nonCovering := &ParameterizedIndexBinding{
			Index:              idxNonCov,
			EqPrefixParts:      []string{"customer_id"},
			CoveringProbe:      false,
			TableResidualPreds: []TableResidualPredicate{{Selectivity: sTbl}},
		}
		workNonCov := computeFirstMatchProbeWork(costCtx, oInfo, nonCovering, cSpan, fSpan, sIdx, sTbl, 1.0, 100.0, false)
		require.InDelta(t, cQual, workNonCov.QualHitProb, 1e-6)
		require.InDelta(t, expectedTotalRows, workNonCov.ExpectedIndexReads, 1e-4)
		require.InDelta(t, expectedTotalRows, workNonCov.ExpectedTableFetch, 1e-4)
		require.Greater(t, workNonCov.ExpectedTableFetch, 55.0)

		covering := &ParameterizedIndexBinding{
			Index:            idxCov,
			EqPrefixParts:    []string{"customer_id"},
			CoveringProbe:    true,
			IndexFilterPreds: []IndexFilterPredicate{{Column: "note", Selectivity: sTbl}},
		}
		workCov := computeFirstMatchProbeWork(costCtx, oInfo, covering, cSpan, fSpan, sTbl, 1.0, 1.0, 100.0, false)
		require.InDelta(t, cQual, workCov.QualHitProb, 1e-6)
		require.Equal(t, 0.0, workCov.ExpectedTableFetch, "covering probe must incur 0 clustered table fetches")
		require.InDelta(t, expectedTotalRows, workCov.ExpectedIndexReads, 1e-4)
		require.Less(t, workCov.LocalCost, workNonCov.LocalCost, "covering probe must cost strictly less than clustered-fetch probe")
	})

	t.Run("pure_interval_hit_reads_one_row_and_suffix_monotone_skew_protection", func(t *testing.T) {
		idxCov, err := oInfo.BuildVirtualIndex("orders", []string{"customer_id", "amount"}, false)
		require.NoError(t, err)

		pureBinding := &ParameterizedIndexBinding{
			Index:         idxCov,
			EqPrefixParts: []string{"customer_id"},
			CoveringProbe: true,
		}
		workPure := computeFirstMatchProbeWork(costCtx, oInfo, pureBinding, 0.8, 50.0, 1.0, 1.0, 1.0, 100.0, false)
		require.InDelta(t, 0.8, workPure.QualHitProb, 1e-6)
		require.InDelta(t, 0.8, workPure.ExpectedIndexReads, 1e-6)
		require.Equal(t, 0.0, workPure.ExpectedTableFetch)

		uniformBinding := &ParameterizedIndexBinding{
			Index:            idxCov,
			EqPrefixParts:    []string{"customer_id"},
			CoveringProbe:    true,
			IndexFilterPreds: []IndexFilterPredicate{{Column: "amount", Selectivity: 0.1, SuffixEndSkew: false}},
		}
		skewedBinding := &ParameterizedIndexBinding{
			Index:            idxCov,
			EqPrefixParts:    []string{"customer_id"},
			CoveringProbe:    true,
			SuffixEndSkew:    true,
			SuffixEndSkewSel: 0.1,
			IndexFilterPreds: []IndexFilterPredicate{{Column: "amount", Selectivity: 0.1, SuffixEndSkew: true}},
		}
		wUniform := computeFirstMatchProbeWork(costCtx, oInfo, uniformBinding, 1.0, 100.0, 0.1, 1.0, 1.0, 100.0, false)
		wSkewed := computeFirstMatchProbeWork(costCtx, oInfo, skewedBinding, 1.0, 100.0, 0.1, 1.0, 1.0, 100.0, false)
		require.Greater(t, wSkewed.ExpectedIndexReads, wUniform.ExpectedIndexReads*3.0,
			"end-skewed suffix monotone predicate must penalize scan depth: skewed=%.2f uniform=%.2f",
			wSkewed.ExpectedIndexReads, wUniform.ExpectedIndexReads)
	})

	t.Run("in_list_deduplicates_values_and_drops_null_in_span_count", func(t *testing.T) {
		cInfo := makeTypedSemijoinTableInfo("customers", 1000,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
			},
			[]*db.ColumnStats{{Name: "id", DistinctCount: 1000}},
		)
		q, keyed := buildSemijoinTestQuery(t,
			"SELECT c.id FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status IN ('PAID', 'PAID', NULL, 'PENDING') AND o.amount >= 500)",
			map[string]*db.TableInfo{"customers": cInfo, "orders": oInfo})
		rk := relation.Key{Database: "test", Table: "orders"}
		idxCov, err := keyed[rk].BuildVirtualIndex("orders", []string{"customer_id", "status", "amount"}, false)
		require.NoError(t, err)
		idxNonCov, err := keyed[rk].BuildVirtualIndex("orders", []string{"customer_id", "status"}, false)
		require.NoError(t, err)

		sub := q.Subqueries[0]
		innerTable := sub.Query.Tables[0]
		req := existenceLookupRequest{
			subquery:   sub,
			parent:     q.Tables[0],
			table:      innerTable,
			parentInfo: cInfo,
			info:       keyed[rk],
		}
		spec, ok := extractExistenceLookupSpec(req)
		require.True(t, ok)

		bindCov := BindParameterizedIndexAccess(innerTable, keyed[rk], idxCov, spec)
		require.NotNil(t, bindCov)
		require.Len(t, bindCov.EqPrefixParts, 1)
		require.NotNil(t, bindCov.RangeSpanPart)
		require.True(t, bindCov.RangeSpanPart.IsInList)
		require.Equal(t, 2, bindCov.RangeSpanPart.SpanCount, "IN ('PAID','PAID',NULL,'PENDING') must deduplicate to 2 non-NULL spans")
		require.True(t, bindCov.CoveringProbe)
		require.Empty(t, bindCov.TableResidualPreds)
		require.Len(t, bindCov.IndexFilterPreds, 1)
		require.True(t, bindCov.IndexFilterPreds[0].SuffixEndSkew, "ASC suffix column with >= must trigger monotone end-skew flag")

		bindNonCov := BindParameterizedIndexAccess(innerTable, keyed[rk], idxNonCov, spec)
		require.NotNil(t, bindNonCov)
		require.False(t, bindNonCov.CoveringProbe)
		require.Len(t, bindNonCov.TableResidualPreds, 1)
	})
}
