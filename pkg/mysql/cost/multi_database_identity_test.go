package cost

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func crossDatabaseUsersKey(database string) relation.Key {
	return relation.Key{Database: database, Table: "users"}
}

func crossDatabaseUsersInfo(database string, rows int64) *db.TableInfo {
	info := createTestTableInfo("users", rows)
	info.Meta.Schema = database
	info.Stats.Database = database
	info.Stats.TotalRows = rows
	return info
}

func crossDatabaseUsersIndex(name string, columns []string, cardinality int64) *db.VirtualIndex {
	return db.NewVirtualIndex("users", name, columns, &db.IndexStats{
		Name: name, Cardinality: cardinality, PrefixCardinalities: []int64{cardinality},
	})
}

func TestTableInfoMapIsolatesSameTableNameAcrossDatabases(t *testing.T) {
	keyA := crossDatabaseUsersKey("db_a")
	keyB := crossDatabaseUsersKey("db_b")
	infoA := crossDatabaseUsersInfo("db_a", 100)
	infoB := crossDatabaseUsersInfo("db_b", 5000)
	infos := map[relation.Key]*db.TableInfo{keyA: infoA, keyB: infoB}
	tim := TableInfoMap{TableInfos: infos}

	if tim.Len() != 2 {
		t.Fatalf("Len()=%d, want 2", tim.Len())
	}
	if got := tim.GetTableInfo(keyA); got != infoA || got.Stats.TotalRows != 100 {
		t.Fatalf("db_a.users lookup=%#v, want 100-row infoA", got)
	}
	if got := tim.GetTableInfo(keyB); got != infoB || got.Stats.TotalRows != 5000 {
		t.Fatalf("db_b.users lookup=%#v, want 5000-row infoB", got)
	}
	if got := tim.GetTableStat(keyA); got == nil || got.TotalRows != 100 {
		t.Fatalf("db_a stats=%#v", got)
	}
	if got := tim.GetTableStat(keyB); got == nil || got.TotalRows != 5000 {
		t.Fatalf("db_b stats=%#v", got)
	}

	missingA := TableInfoMap{TableInfos: map[relation.Key]*db.TableInfo{keyB: infoB}}
	if got := missingA.GetTableInfo(keyA); got != nil {
		t.Fatalf("explicit db_a key must not fall back to db_b.users, got %#v", got)
	}

	boundA := explain.NewVirtualTable(parser.NewCIStr("users"), explain.VTablePhysical, nil)
	boundA.RealName = parser.NewCIStr("users")
	boundA.Schema = parser.NewCIStr("db_a")
	if got := missingA.GetTableInfoFor(boundA); got != nil {
		t.Fatalf("GetTableInfoFor db_a.users must not fall back to db_b, got %#v", got)
	}

	if got := tim.GetTableInfo(relation.Key{Table: "users"}); got != nil {
		t.Fatalf("empty-database exact key must miss, got %#v", got)
	}
	if got := tim.GetTableInfoByName("users"); got != nil {
		t.Fatalf("bare users name with two databases must be nil, got %#v", got)
	}

	unbound := explain.NewVirtualTable(parser.NewCIStr("users"), explain.VTablePhysical, nil)
	unbound.RealName = parser.NewCIStr("users")
	if got := tim.GetTableInfoFor(unbound); got != nil {
		t.Fatalf("unqualified users with two databases must be nil, got %#v", got)
	}
}

func TestPhysicalDesignIndexesAndFingerprintsIsolateDatabases(t *testing.T) {
	keyA := crossDatabaseUsersKey("db_a")
	keyB := crossDatabaseUsersKey("db_b")
	idxA := crossDatabaseUsersIndex("idx_db_a_id", []string{"id"}, 100)
	idxB := crossDatabaseUsersIndex("idx_db_b_status", []string{"status"}, 12)
	design := &PhysicalDesign{Tables: map[relation.Key]*TablePhysicalDesign{
		keyA: {ExistingIndexes: []*db.VirtualIndex{idxA}, RemovedIndexes: map[string]bool{}},
		keyB: {ExistingIndexes: []*db.VirtualIndex{idxB}, RemovedIndexes: map[string]bool{}},
	}}

	gotA := design.AvailableIndexes(keyA)
	if len(gotA) != 1 || gotA[0] != idxA {
		t.Fatalf("db_a AvailableIndexes=%#v, want idx_db_a_id", gotA)
	}
	gotB := design.AvailableIndexes(keyB)
	if len(gotB) != 1 || gotB[0] != idxB {
		t.Fatalf("db_b AvailableIndexes=%#v, want idx_db_b_status", gotB)
	}
	if got := design.AvailableIndexes(relation.Key{Table: "users"}); got != nil {
		t.Fatalf("bare users AvailableIndexes must be nil when two databases exist, got %#v", got)
	}
	if got := design.AvailableIndexes(crossDatabaseUsersKey("db_c")); got != nil {
		t.Fatalf("missing db_c.users must not fall back, got %#v", got)
	}

	fpA := design.TableFingerprint(keyA)
	fpB := design.TableFingerprint(keyB)
	if fpA == "" || fpB == "" || fpA == fpB {
		t.Fatalf("TableFingerprint must differ by database, a=%q b=%q", fpA, fpB)
	}
	if design.TableFingerprint(keyA) != fpA || design.TableFingerprint(keyB) != fpB {
		t.Fatal("TableFingerprint must be deterministic")
	}
	whole := design.Fingerprint()
	if whole == "" || design.Fingerprint() != whole {
		t.Fatalf("Fingerprint not deterministic: %q", whole)
	}
	onlyA := &PhysicalDesign{Tables: map[relation.Key]*TablePhysicalDesign{
		keyA: {ExistingIndexes: []*db.VirtualIndex{idxA}, RemovedIndexes: map[string]bool{}},
	}}
	if onlyA.Fingerprint() == design.Fingerprint() {
		t.Fatal("whole-design Fingerprint must include both databases")
	}
}

func TestLogicalTableRelationDoesNotCrossDatabases(t *testing.T) {
	keyA := crossDatabaseUsersKey("db_a")
	keyB := crossDatabaseUsersKey("db_b")
	infoA := crossDatabaseUsersInfo("db_a", 100)
	infoB := crossDatabaseUsersInfo("db_b", 5000)
	backend := NewInternalWhatIfBackend(nil, map[relation.Key]*db.TableInfo{keyA: infoA, keyB: infoB})

	logicalA := &LogicalTable{ID: 0, RealName: "users", Alias: "u", Relation: keyA}
	logicalB := &LogicalTable{ID: 1, RealName: "users", Alias: "u", Relation: keyB}
	if logicalRelationKey(logicalA) != keyA || logicalRelationKey(logicalB) != keyB {
		t.Fatalf("LogicalTable.Relation leaked: a=%+v b=%+v", logicalRelationKey(logicalA), logicalRelationKey(logicalB))
	}
	if got := backend.tableInfoForLogical(logicalA); got != infoA {
		t.Fatalf("logical db_a.users=%#v, want infoA", got)
	}
	if got := backend.tableInfoForLogical(logicalB); got != infoB {
		t.Fatalf("logical db_b.users=%#v, want infoB", got)
	}

	missing := NewInternalWhatIfBackend(nil, map[relation.Key]*db.TableInfo{keyB: infoB})
	if got := missing.tableInfoForLogical(logicalA); got != nil {
		t.Fatalf("explicit db_a logical lookup must not fall back to db_b, got %#v", got)
	}
	if got := missing.tableInfoForName("users"); got != infoB {
		t.Fatalf("unique remaining bare name should resolve, got %#v", got)
	}
	if got := backend.tableInfoForName("users"); got != nil {
		t.Fatalf("bare users with two databases must be nil, got %#v", got)
	}
}

func TestOptimizationCacheIdentityDiffersByBoundDatabase(t *testing.T) {
	keyA := crossDatabaseUsersKey("db_a")
	keyB := crossDatabaseUsersKey("db_b")
	infoA := crossDatabaseUsersInfo("db_a", 100)
	infoB := crossDatabaseUsersInfo("db_b", 5000)
	idxA := crossDatabaseUsersIndex("idx_db_a_id", []string{"id"}, 100)
	idxB := crossDatabaseUsersIndex("idx_db_b_status", []string{"status"}, 12)
	designA := &PhysicalDesign{Tables: map[relation.Key]*TablePhysicalDesign{
		keyA: {ExistingIndexes: []*db.VirtualIndex{idxA}, RemovedIndexes: map[string]bool{}},
	}}
	designB := &PhysicalDesign{Tables: map[relation.Key]*TablePhysicalDesign{
		keyB: {ExistingIndexes: []*db.VirtualIndex{idxB}, RemovedIndexes: map[string]bool{}},
	}}

	stmt, err := parser.ParseOneStmt("SELECT id FROM users WHERE id = 1")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	node := parser.ConvertTiDBStmtToCustom(stmt)
	queryA := &LogicalQuery{
		Statement: node,
		Tables:    []*LogicalTable{{ID: 0, RealName: "users", Alias: "users", Relation: keyA}},
	}
	queryB := &LogicalQuery{
		Statement: node,
		Tables:    []*LogicalTable{{ID: 0, RealName: "users", Alias: "users", Relation: keyB}},
	}

	backendA := NewInternalWhatIfBackend(nil, map[relation.Key]*db.TableInfo{keyA: infoA})
	backendB := NewInternalWhatIfBackend(nil, map[relation.Key]*db.TableInfo{keyB: infoB})
	options := DefaultGlobalOptimizeOptions()

	cacheA := backendA.optimizationCacheKey(queryA, designA, options)
	cacheB := backendB.optimizationCacheKey(queryB, designB, options)
	if cacheA == "" || cacheB == "" || cacheA == cacheB {
		t.Fatalf("optimization cache key must differ by bound database, a=%q b=%q", cacheA, cacheB)
	}
	if backendA.optimizationCacheKey(queryA, designA, options) != cacheA {
		t.Fatal("optimizationCacheKey must be deterministic")
	}

	if backendA.CacheVersion() == backendB.CacheVersion() {
		t.Fatalf("CacheVersion must differ, a=%q b=%q", backendA.CacheVersion(), backendB.CacheVersion())
	}
	if TableStatsVersion(map[relation.Key]*db.TableInfo{keyA: infoA}) == TableStatsVersion(map[relation.Key]*db.TableInfo{keyB: infoB}) {
		t.Fatal("TableStatsVersion must include relation identity and row counts")
	}

	joinA := backendA.joinAccessPathCacheKey(queryA.Tables[0], designA, nil)
	joinB := backendB.joinAccessPathCacheKey(queryB.Tables[0], designB, nil)
	if joinA == "" || joinB == "" || joinA == joinB {
		t.Fatalf("join access-path cache key must differ by database, a=%q b=%q", joinA, joinB)
	}
	if backendA.joinAccessPathCacheKey(queryA.Tables[0], designA, nil) != joinA {
		t.Fatal("joinAccessPathCacheKey must be deterministic")
	}
}
