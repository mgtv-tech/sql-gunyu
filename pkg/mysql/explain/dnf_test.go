package explain

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	gunyuparser "github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func TestConvertToDNFBooleanShape(t *testing.T) {
	tests := []struct {
		name      string
		whereSQL  string
		wantConjs [][]string
		simpleAnd bool
	}{
		{
			name:      "simple and remains one conjunct",
			whereSQL:  "a = 1 AND b = 2 AND c > 3",
			wantConjs: [][]string{{"a:0:1", "b:0:2", "c:2:3"}},
			simpleAnd: true,
		},
		{
			name:      "or creates separate conjuncts",
			whereSQL:  "a = 1 OR b = 2 OR c = 3",
			wantConjs: [][]string{{"a:0:1"}, {"b:0:2"}, {"c:0:3"}},
		},
		{
			name:      "and distributes over right or",
			whereSQL:  "a = 1 AND (b = 2 OR c = 3)",
			wantConjs: [][]string{{"a:0:1", "b:0:2"}, {"a:0:1", "c:0:3"}},
		},
		{
			name:      "and distributes over both ors",
			whereSQL:  "(a = 1 OR b = 2) AND (c = 3 OR d = 4)",
			wantConjs: [][]string{{"a:0:1", "c:0:3"}, {"a:0:1", "d:0:4"}, {"b:0:2", "c:0:3"}, {"b:0:2", "d:0:4"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dnf := ConvertToDNF(parseWhereExpr(t, tt.whereSQL))
			require.False(t, dnf.Overflow)
			require.Equal(t, tt.simpleAnd, dnf.IsSimpleAnd)
			require.Equal(t, tt.wantConjs, conjunctSignatures(dnf))
		})
	}
}

func TestConvertToDNFClassifiesIndexableConditions(t *testing.T) {
	dnf := ConvertToDNF(parseWhereExpr(t,
		"tenant_id = 42 AND created_at BETWEEN '2024-01-01' AND '2024-01-31' AND status IN ('paid', 'refunded') AND name LIKE 'alice%'"))
	require.False(t, dnf.Overflow)
	require.True(t, dnf.IsSimpleAnd)
	require.Len(t, dnf.Conjuncts, 1)

	conj := dnf.Conjuncts[0]
	require.True(t, conj.HasIndexableConditions())
	require.Len(t, conj.GetEqCondsByCol("", "tenant_id"), 1)
	require.Len(t, conj.GetRangeCondsByCol("", "created_at"), 2)
	require.Len(t, conj.GetInCondsByCol("", "status"), 1)
	require.Len(t, conj.GetLikeCondsByCol("", "name"), 1)
	require.Empty(t, conj.OtherConditions.Data())

	inCond := conj.GetInCondsByCol("", "status")[0]
	values, ok := inCond.Value.([]any)
	require.True(t, ok)
	require.Equal(t, []any{"paid", "refunded"}, values)

	prefix, ok := GetLikePrefixValue(parseWhereExpr(t, "name LIKE 'alice%'"), "name")
	require.True(t, ok)
	require.Equal(t, "alice", prefix)
}

func TestConvertToDNFKeepsUnsafeOrUnsupportedConditionsAsOther(t *testing.T) {
	tests := []struct {
		name     string
		whereSQL string
	}{
		{name: "not in preserves null-aware semantics", whereSQL: "tenant_id NOT IN (1, 2)"},
		{name: "is null is not treated as equality", whereSQL: "deleted_at IS NULL"},
		{name: "leading wildcard like is not index prefix", whereSQL: "name LIKE '%alice%'"},
		{name: "function expression is not a direct column condition", whereSQL: "LOWER(name) = 'alice'"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dnf := ConvertToDNF(parseWhereExpr(t, tt.whereSQL))
			require.False(t, dnf.Overflow)
			require.True(t, dnf.IsSimpleAnd)
			require.Len(t, dnf.Conjuncts, 1)
			require.False(t, dnf.Conjuncts[0].HasIndexableConditions())
			require.Len(t, dnf.Conjuncts[0].OtherConditions.Data(), 1)
		})
	}
}

func TestConvertToDNFNilExpressionReturnsEmptySimpleConjunct(t *testing.T) {
	dnf := ConvertToDNF(nil)
	require.True(t, dnf.IsSimpleAnd)
	require.False(t, dnf.Overflow)
	require.Len(t, dnf.Conjuncts, 1)
	require.False(t, dnf.Conjuncts[0].HasIndexableConditions())
	require.Empty(t, dnf.Conjuncts[0].Conditions)
}

func TestConvertToDNFOverflowIsConservative(t *testing.T) {
	t.Run("too many or branches", func(t *testing.T) {
		branches := make([]string, 0, MaxConjuncts+1)
		for i := 0; i <= MaxConjuncts; i++ {
			branches = append(branches, fmt.Sprintf("a = %d", i))
		}
		dnf := ConvertToDNF(parseWhereExpr(t, strings.Join(branches, " OR ")))
		require.True(t, dnf.Overflow)
		require.False(t, dnf.IsSimpleAnd)
		require.NotEmpty(t, dnf.Conjuncts)
	})

	t.Run("distribution explosion keeps only a fallback conjunct", func(t *testing.T) {
		left := make([]string, 0, 9)
		for i := 1; i <= 9; i++ {
			left = append(left, fmt.Sprintf("a = %d", i))
		}
		right := make([]string, 0, 8)
		for i := 1; i <= 8; i++ {
			right = append(right, fmt.Sprintf("b = %d", i))
		}
		whereSQL := fmt.Sprintf("(%s) AND (%s)", strings.Join(left, " OR "), strings.Join(right, " OR "))

		dnf := ConvertToDNF(parseWhereExpr(t, whereSQL))
		require.True(t, dnf.Overflow)
		require.True(t, dnf.IsSimpleAnd)
		require.Equal(t, [][]string{{"a:0:1", "b:0:1"}}, conjunctSignatures(dnf))
	})
}

func parseWhereExpr(t *testing.T, whereSQL string) gunyuparser.ExprNode {
	t.Helper()
	tidbStmt, err := gunyuparser.ParseOneStmt("SELECT * FROM t WHERE " + whereSQL)
	require.NoError(t, err)
	stmt, ok := gunyuparser.ConvertTiDBStmtToCustom(tidbStmt).(*gunyuparser.SelectStmt)
	require.True(t, ok)
	require.NotNil(t, stmt.Where)
	return stmt.Where
}

func conjunctSignatures(dnf *DNFResult) [][]string {
	if dnf == nil {
		return nil
	}
	result := make([][]string, 0, len(dnf.Conjuncts))
	for _, conj := range dnf.Conjuncts {
		signature := make([]string, 0, conj.OpConditions.Len())
		for _, cond := range conj.OpConditions.Data() {
			signature = append(signature, fmt.Sprintf("%s:%d:%v", cond.ColumnL, cond.Code, cond.Value))
		}
		result = append(result, signature)
	}
	return result
}
