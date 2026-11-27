//go:build mysql_integration

package cost

import (
	"context"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"

	"github.com/mgtv-tech/sql-gunyu/internal/mysqltestenv"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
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
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Errorf("close shadow db failed: %v", err)
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// Create a self-contained disposable table inside the validated shadow schema
	// so the test does not depend on external pre-seeding of test_gunyu_shadow.
	const shadowTable = "shadow_it_users"
	qualifiedTable := quoteMySQLIdentifier(config.DBName) + "." + quoteMySQLIdentifier(shadowTable)
	// Register cleanup before executing setup DDL so partial setup failures still
	// remove the disposable table and audit for leftover objects.
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		if err := gormDB.WithContext(cleanupCtx).Exec("DROP TABLE IF EXISTS " + qualifiedTable).Error; err != nil {
			t.Errorf("cleanup shadow table %s failed: %v", shadowTable, err)
			return
		}
		var leftoverTables int64
		if err := gormDB.WithContext(cleanupCtx).Raw(
			`SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = ? AND table_name = ?`,
			config.DBName, shadowTable,
		).Scan(&leftoverTables).Error; err != nil {
			t.Errorf("audit shadow table cleanup %s failed: %v", shadowTable, err)
			return
		}
		if leftoverTables != 0 {
			t.Errorf("found %d leftover shadow table(s) named %s", leftoverTables, shadowTable)
		}
	})
	setupStatements := []string{
		"DROP TABLE IF EXISTS " + qualifiedTable,
		"CREATE TABLE " + qualifiedTable + " (id BIGINT NOT NULL PRIMARY KEY, city VARCHAR(64) NOT NULL, payload VARCHAR(128) NOT NULL) ENGINE=InnoDB",
		`INSERT INTO ` + qualifiedTable + ` (id, city, payload)
		 SELECT n + 1, CONCAT('city_', LPAD(MOD(n, 200), 4, '0')), REPEAT('x', 80)
		 FROM (
		   SELECT ones.i + 10 * tens.i + 100 * hundreds.i + 1000 * thousands.i AS n
		   FROM (SELECT 0 i UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4 UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9) ones
		   CROSS JOIN (SELECT 0 i UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4 UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9) tens
		   CROSS JOIN (SELECT 0 i UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4 UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9) hundreds
		   CROSS JOIN (SELECT 0 i UNION ALL SELECT 1) thousands
		 ) seq`,
		"ANALYZE TABLE " + qualifiedTable,
	}
	for _, stmt := range setupStatements {
		if err := gormDB.WithContext(ctx).Exec(stmt).Error; err != nil {
			t.Fatalf("prepare shadow table failed (%s): %v", stmt, err)
		}
	}

	dbCtx := db.NewDBContext(ctx, gormDB)
	backend := NewShadowMySQLWhatIfBackend(dbCtx, ShadowMySQLBackendConfig{
		Enabled: true, AllowShadowDDL: true, ShadowSchema: config.DBName, IndexNamePrefix: "_sg_it_",
	})
	query := &LogicalQuery{Statement: parseShadowStatement(t,
		"SELECT id FROM "+shadowTable+" WHERE city = 'city_0001'")}
	baseline, err := backend.Optimize(ctx, query, nil, DefaultGlobalOptimizeOptions())
	if err != nil || baseline == nil || !baseline.Valid {
		t.Fatalf("baseline=%#v err=%v", baseline, err)
	}
	index := &db.VirtualIndex{TableL: shadowTable, TableO: shadowTable, Name: "idx_shadow_it_users_city", ColumnsL: []string{"city"}}
	design := &PhysicalDesign{Tables: map[relation.Key]*TablePhysicalDesign{
		tableKey(shadowTable): {AddedIndexes: []*db.VirtualIndex{index}, RemovedIndexes: map[string]bool{}},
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
		WHERE table_schema = ? AND table_name = ? AND index_name LIKE '\\_sg\\_it\\_%'`, config.DBName, shadowTable).
		Scan(&remaining).Error
	if err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("found %d leftover shadow indexes", remaining)
	}
}
