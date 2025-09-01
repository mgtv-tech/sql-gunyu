package mysql

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAnalyzeExplainRow(t *testing.T) {

	t.Run("low_filtered", func(t *testing.T) {
		ctx := &sqlContext{Language: "en"}
		rows := []ExplainRow{
			{
				keys: []string{""},
				Rows: ExplainInt64{
					RawValue: 200000,
				},
				Filtered: 19,
			},
		}

		rows = analyzeExplainRows(ctx, rows)
		assert.Len(t, rows, 1)
		assert.Len(t, rows[0].Rows.Results, 2)
	})

}
