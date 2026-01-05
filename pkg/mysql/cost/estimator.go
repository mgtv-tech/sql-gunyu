package cost

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
)

// Estimator is the main interface for cost estimation
type Estimator struct {
	ctx        *db.DBContext
	tableStats *db.TableStats
}

func NewEstimator(ctx *db.DBContext, tableStats *db.TableStats) *Estimator {
	return &Estimator{ctx: ctx, tableStats: tableStats}
}
