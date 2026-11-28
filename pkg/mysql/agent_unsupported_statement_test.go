package mysql

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/stretchr/testify/require"
)

func TestUnconvertedStatementReturnsStageError(t *testing.T) {
	ctx := context.Background()
	a, err := NewAgent(ctx, "")
	require.NoError(t, err)
	defer a.Close()
	for _, q := range []string{"GRANT SELECT ON tbl TO acct", "TRUNCATE TABLE other_table"} {
		for _, call := range []func(context.Context, string, ...analysis.RequestOption) (*analysis.AnalyzeResult, error){a.AnalyzeStatic, a.Analyze} {
			r, err := call(ctx, q)
			var cause *analysis.AnalysisError
			require.ErrorAs(t, err, &cause)
			require.Equal(t, analysis.ErrUnsupportedSQLShape, cause.Code)
			require.Equal(t, "NOT_AVAILABLE", r.Execution.ReportStatus)
			require.Equal(t, "FAILED", r.Execution.Stages[0].Status)
		}
	}
	r, err := a.AnalyzeStatic(ctx, "SELECT 1")
	require.NoError(t, err)
	require.Equal(t, "COMPLETED", r.Execution.Status)
}
