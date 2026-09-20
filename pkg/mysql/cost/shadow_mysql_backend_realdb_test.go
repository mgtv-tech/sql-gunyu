//go:build mysql_integration

package cost

import (
	"context"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"

	"git.imgo.tv/ft/sql-gunyu/internal/mysqltestenv"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
)

func TestShadowMySQLBackendWithRealInvisibleIndex(t *testing.T) {
	dsn, _ := mysqltestenv.ShadowDSN()
	if dsn == "" {
		t.Skipf("%s is not configured", mysqltestenv.ShadowDSNEnv)
	}
	config, err := mysqltestenv.ValidateMutationTarget(dsn, mysqltestenv.AllowRemoteDDL())
	if err != nil {
		t.Fatalf("unsafe shadow test target: %v", err)
	}
	gormDB, err := gorm.Open(mysql.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := gormDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	dbCtx := db.NewDBContext(ctx, gormDB)
	backend := NewShadowMySQLWhatIfBackend(dbCtx, ShadowMySQLBackendConfig{
		Enabled: true, AllowShadowDDL: true, ShadowSchema: config.DBName, IndexNamePrefix: "_sg_it_",
	})
	query := &LogicalQuery{Statement: parseShadowStatement(t,
		"SELECT id FROM users WHERE city = 'city_0001'")}
	baseline, err := backend.Optimize(ctx, query, nil, DefaultGlobalOptimizeOptions())
	if err != nil || baseline == nil || !baseline.Valid {
		t.Fatalf("baseline=%#v err=%v", baseline, err)
	}
	index := &db.VirtualIndex{TableL: "users", TableO: "users", Name: "idx_users_city", ColumnsL: []string{"city"}}
	design := &PhysicalDesign{Tables: map[relation.Key]*TablePhysicalDesign{
		tableKey("users"): {AddedIndexes: []*db.VirtualIndex{index}, RemovedIndexes: map[string]bool{}},
	}}
	candidate, err := backend.Optimize(ctx, query, design, DefaultGlobalOptimizeOptions())
	if err != nil || candidate == nil || !candidate.Valid {
		t.Fatalf("candidate=%#v err=%v", candidate, err)
	}
	if candidate.TotalCost >= baseline.TotalCost {
		t.Fatalf("candidate cost %.2f should be below baseline %.2f", candidate.TotalCost, baseline.TotalCost)
	}
	if len(candidate.UsedIndexes) != 1 || candidate.UsedIndexes[0].Name != index.Name {
		t.Fatalf("used indexes=%v, want %s", candidate.UsedIndexes, index.Name)
	}

	var remaining int64
	err = gormDB.Raw(`SELECT COUNT(*) FROM information_schema.statistics
		WHERE table_schema = ? AND table_name = 'users' AND index_name LIKE '\\_sg\\_it\\_%'`, config.DBName).
		Scan(&remaining).Error
	if err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("found %d leftover shadow indexes", remaining)
	}
}
