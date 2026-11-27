package cost

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

type ShadowMySQLBackendConfig struct {
	Enabled             bool
	AllowShadowDDL      bool
	ShadowSchema        string
	RefreshStatistics   bool
	MaxCandidateIndexes int
	IndexNamePrefix     string
}

type ShadowMySQLWhatIfBackend struct {
	DBCtx  *db.DBContext
	Config ShadowMySQLBackendConfig
}

var shadowIndexSequence atomic.Uint64

func NewShadowMySQLWhatIfBackend(dbCtx *db.DBContext, config ShadowMySQLBackendConfig) *ShadowMySQLWhatIfBackend {
	if config.MaxCandidateIndexes <= 0 {
		config.MaxCandidateIndexes = 8
	}
	if config.IndexNamePrefix == "" {
		config.IndexNamePrefix = "_sg_whatif_"
	}
	return &ShadowMySQLWhatIfBackend{DBCtx: dbCtx, Config: config}
}

func (b *ShadowMySQLWhatIfBackend) Name() string { return "SHADOW_MYSQL_INVISIBLE_INDEX" }

type shadowCreatedIndex struct {
	table      string
	shadowName string
	original   string
}

type shadowSessionState struct {
	schema          sql.NullString
	optimizerSwitch string
}

func (b *ShadowMySQLWhatIfBackend) Optimize(ctx context.Context, query *LogicalQuery,
	design *PhysicalDesign, _ OptimizeOptions) (*QueryPlanEstimate, error) {
	if b == nil || !b.Config.Enabled || !b.Config.AllowShadowDDL {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"shadow MySQL backend is disabled or shadow DDL is not explicitly allowed"}}, nil
	}
	if strings.TrimSpace(b.Config.ShadowSchema) == "" {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"shadow schema is required"}}, nil
	}
	if b.DBCtx == nil || !b.DBCtx.ValidDB() {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"shadow MySQL connection is unavailable"}}, nil
	}
	if query == nil || query.Statement == nil {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"logical query SQL is unavailable"}}, nil
	}
	if schema := firstNonShadowSchema(query, b.Config.ShadowSchema); schema != "" {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{fmt.Sprintf("query references schema %s instead of configured shadow schema %s", schema, b.Config.ShadowSchema)}}, nil
	}
	sqlText := strings.TrimSpace(query.Statement.Text())
	if sqlText == "" {
		sqlText = strings.TrimSpace(query.Statement.OriginalText())
	}
	if sqlText == "" {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"original SQL text is unavailable"}}, nil
	}
	if err := explain.ValidateExplainSQL(sqlText); err != nil {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{fmt.Sprintf("SQL is not eligible for read-only shadow EXPLAIN: %v", err)}}, nil
	}

	added := shadowAddedIndexes(design)
	if len(added) > b.Config.MaxCandidateIndexes {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{fmt.Sprintf("shadow candidate index count %d exceeds limit %d", len(added), b.Config.MaxCandidateIndexes)}}, nil
	}

	var estimate *QueryPlanEstimate
	err := b.DBCtx.GetDB().WithContext(ctx).Connection(func(conn *gorm.DB) (callbackErr error) {
		state, err := captureShadowSessionState(conn)
		if err != nil {
			return err
		}

		created := make([]shadowCreatedIndex, 0, len(added))
		nameMap := make(map[string]IndexRef, len(added))
		var cleanupWarnings []string
		defer func() {
			cleanupConn := freshShadowSession(conn)
			cleanupTables := make(map[string]bool)
			for i := len(created) - 1; i >= 0; i-- {
				item := created[i]
				cleanupTables[item.table] = true
				statement := "DROP INDEX " + quoteMySQLIdentifier(item.shadowName) + " ON " +
					quoteMySQLIdentifier(b.Config.ShadowSchema) + "." + quoteMySQLIdentifier(item.table)
				if dropErr := cleanupConn.Exec(statement).Error; dropErr != nil {
					cleanupWarnings = append(cleanupWarnings, fmt.Sprintf("failed to drop shadow index %s: %v", item.shadowName, dropErr))
				}
			}
			if b.Config.RefreshStatistics {
				tables := make([]string, 0, len(cleanupTables))
				for table := range cleanupTables {
					tables = append(tables, table)
				}
				sort.Strings(tables)
				for _, table := range tables {
					statement := "ANALYZE TABLE " + quoteMySQLIdentifier(b.Config.ShadowSchema) + "." + quoteMySQLIdentifier(table)
					if analyzeErr := cleanupConn.Exec(statement).Error; analyzeErr != nil {
						cleanupWarnings = append(cleanupWarnings, fmt.Sprintf("failed to analyze shadow table %s after cleanup: %v", table, analyzeErr))
					}
				}
			}

			restoreWarnings := restoreShadowSessionState(conn, state)
			cleanupWarnings = append(cleanupWarnings, restoreWarnings...)
			if !state.schema.Valid || strings.TrimSpace(state.schema.String) == "" || len(restoreWarnings) > 0 {
				discardShadowConnection(conn)
			}
			if estimate != nil {
				estimate.Warnings = uniqueCostStrings(append(estimate.Warnings, cleanupWarnings...))
			}
			if len(cleanupWarnings) > 0 {
				callbackErr = errors.Join(callbackErr, fmt.Errorf("shadow cleanup failed: %s", strings.Join(cleanupWarnings, "; ")))
			}
		}()

		if err := conn.Exec("USE " + quoteMySQLIdentifier(b.Config.ShadowSchema)).Error; err != nil {
			return err
		}
		if err := conn.Exec("SET SESSION optimizer_switch='use_invisible_indexes=on'").Error; err != nil {
			return err
		}

		touchedTables := make(map[string]bool)
		for _, index := range added {
			shadowName := b.shadowIndexName(index)
			columns := make([]string, 0, len(index.ColumnsL))
			for _, column := range index.ColumnsL {
				columns = append(columns, quoteMySQLIdentifier(column))
			}
			statement := "CREATE INDEX " + quoteMySQLIdentifier(shadowName) + " ON " +
				quoteMySQLIdentifier(b.Config.ShadowSchema) + "." + quoteMySQLIdentifier(index.TableL) +
				" (" + strings.Join(columns, ",") + ") INVISIBLE"
			if err := conn.Exec(statement).Error; err != nil {
				return err
			}
			created = append(created, shadowCreatedIndex{table: index.TableL, shadowName: shadowName, original: index.Name})
			nameMap[strings.ToLower(shadowName)] = IndexRef{
				Relation: relation.Key{Database: strings.ToLower(b.Config.ShadowSchema), Table: strings.ToLower(index.TableL)},
				Table:    index.TableL, Name: index.Name,
			}
			touchedTables[index.TableL] = true
		}
		if b.Config.RefreshStatistics {
			tables := make([]string, 0, len(touchedTables))
			for table := range touchedTables {
				tables = append(tables, table)
			}
			sort.Strings(tables)
			for _, table := range tables {
				statement := "ANALYZE TABLE " + quoteMySQLIdentifier(b.Config.ShadowSchema) + "." + quoteMySQLIdentifier(table)
				if err := conn.Exec(statement).Error; err != nil {
					return err
				}
			}
		}

		var rawJSON string
		if err := conn.Raw("EXPLAIN FORMAT=JSON " + sqlText).Row().Scan(&rawJSON); err != nil {
			return err
		}
		var native explain.ExplainJsonResult
		if err := json.Unmarshal([]byte(rawJSON), &native); err != nil {
			return fmt.Errorf("parse shadow EXPLAIN JSON: %w", err)
		}
		result := &explain.ExplainResult{QueryBlock: explain.ConvertToQueryBlock(native.QueryBlock), RawJSON: []byte(rawJSON)}
		estimate = shadowExplainToPlan(result, nameMap, strings.ToLower(b.Config.ShadowSchema))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return estimate, nil
}

func captureShadowSessionState(conn *gorm.DB) (shadowSessionState, error) {
	var state shadowSessionState
	if err := conn.Raw("SELECT DATABASE(), @@SESSION.optimizer_switch").Row().
		Scan(&state.schema, &state.optimizerSwitch); err != nil {
		return shadowSessionState{}, fmt.Errorf("capture shadow session state: %w", err)
	}
	return state, nil
}

func restoreShadowSessionState(conn *gorm.DB, state shadowSessionState) []string {
	var warnings []string
	if err := freshShadowSession(conn).Exec("SET SESSION optimizer_switch = ?", state.optimizerSwitch).Error; err != nil {
		warnings = append(warnings, fmt.Sprintf("failed to restore optimizer_switch: %v", err))
	}
	if state.schema.Valid && strings.TrimSpace(state.schema.String) != "" {
		if err := freshShadowSession(conn).Exec("USE " + quoteMySQLIdentifier(state.schema.String)).Error; err != nil {
			warnings = append(warnings, fmt.Sprintf("failed to restore schema %s: %v", state.schema.String, err))
		}
	}
	return warnings
}

func freshShadowSession(conn *gorm.DB) *gorm.DB {
	fresh := conn.Session(&gorm.Session{NewDB: true})
	fresh.Error = nil
	return fresh
}

func discardShadowConnection(conn *gorm.DB) {
	if conn == nil || conn.Statement == nil {
		return
	}
	sqlConn, ok := conn.Statement.ConnPool.(*sql.Conn)
	if !ok {
		return
	}
	_ = sqlConn.Raw(func(any) error { return driver.ErrBadConn })
}

func shadowAddedIndexes(design *PhysicalDesign) []*db.VirtualIndex {
	if design == nil {
		return nil
	}
	keys := make([]relation.Key, 0, len(design.Tables))
	for key := range design.Tables {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Encode() < keys[j].Encode() })
	var result []*db.VirtualIndex
	for _, key := range keys {
		td := design.Tables[key]
		if td == nil {
			continue
		}
		for _, index := range td.AddedIndexes {
			if index != nil {
				result = append(result, index)
			}
		}
	}
	return result
}

func (b *ShadowMySQLWhatIfBackend) shadowIndexName(index *db.VirtualIndex) string {
	sequence := shadowIndexSequence.Add(1)
	sum := sha256.Sum256(fmt.Appendf(nil, "%s:%s:%v:%d:%d", b.Config.ShadowSchema, index.TableL,
		index.ColumnsL, time.Now().UnixNano(), sequence))
	suffix := hex.EncodeToString(sum[:5])
	prefix := b.Config.IndexNamePrefix
	maxPrefix := 63 - len(suffix)
	if len(prefix) > maxPrefix {
		prefix = prefix[:maxPrefix]
	}
	return prefix + suffix
}

func firstNonShadowSchema(query *LogicalQuery, shadowSchema string) string {
	shadowSchema = strings.ToLower(shadowSchema)
	var visit func(*LogicalQuery) string
	visit = func(current *LogicalQuery) string {
		if current == nil {
			return ""
		}
		for _, table := range current.Tables {
			if table == nil || table.Node == nil {
				continue
			}
			schema := strings.ToLower(table.Node.GetSchemaL())
			if schema != "" && schema != shadowSchema {
				return schema
			}
			if schema := visit(table.SourceQuery); schema != "" {
				return schema
			}
		}
		if current.SetOp != nil {
			for _, branch := range current.SetOp.Branches {
				if schema := visit(branch); schema != "" {
					return schema
				}
			}
		}
		if current.DML != nil {
			if schema := visit(current.DML.Source); schema != "" {
				return schema
			}
			return visit(current.DML.Read)
		}
		return ""
	}
	return visit(query)
}

func quoteMySQLIdentifier(identifier string) string {
	return "`" + strings.ReplaceAll(identifier, "`", "``") + "`"
}

func shadowExplainToPlan(result *explain.ExplainResult, nameMap map[string]IndexRef, shadowSchemas ...string) *QueryPlanEstimate {
	if result == nil || result.QueryBlock == nil {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"shadow EXPLAIN result is empty"}}
	}
	accesses := explain.GetExplainTableAccesses(result)
	if len(accesses) == 0 {
		costValue := float64(0)
		if result.QueryBlock.CostInfo != nil {
			costValue = result.QueryBlock.CostInfo.QueryCost
		}
		root := &PlanNode{Operator: PlanValues, TotalCost: costValue, RunCost: costValue, OutputRows: 1, Pipeline: true,
			Details: map[string]any{"source": "SHADOW_MYSQL"}}
		estimate := &QueryPlanEstimate{Valid: true, Root: root, Confidence: 0.95}
		finalizePlanEstimate(estimate)
		return estimate
	}
	shadowSchema := ""
	if len(shadowSchemas) > 0 {
		shadowSchema = strings.ToLower(shadowSchemas[0])
	}
	var root *PlanNode
	for i, access := range accesses {
		leaf := shadowAccessPlan(access, nameMap, shadowSchema)
		if root == nil {
			root = leaf
			continue
		}
		operator := PlanOperator(PlanNestedLoopJoin)
		buffer := strings.ToLower(access.UsingJoinBuffer)
		if strings.Contains(buffer, "hash") {
			operator = PlanOperator(PlanHashJoin)
		} else if strings.Contains(buffer, "batched key access") {
			operator = PlanOperator(PlanBatchedKeyAccess)
		}
		total := root.TotalCost + leaf.TotalCost
		if access.CostInfo != nil && access.CostInfo.PrefixCost > 0 {
			total = access.CostInfo.PrefixCost
		}
		outputRows := access.RowsProducedPerJoin
		if outputRows <= 0 {
			outputRows = clampRows(float64(root.OutputRows) * float64(leaf.OutputRows))
		}
		root = &PlanNode{
			Operator: operator, Children: []*PlanNode{root, leaf}, TotalCost: total,
			RunCost: math.Max(total-root.StartupCost, 0), OutputRows: outputRows,
			RowsExamined: clampRows(float64(root.RowsExamined) + float64(leaf.RowsExamined)),
			UsedIndexes:  mergeIndexRefs(root.UsedIndexes, leaf.UsedIndexes), Pipeline: true,
			Details: map[string]any{"source": "SHADOW_MYSQL", "join_position": i + 1},
		}
	}
	if result.QueryBlock.CostInfo != nil && result.QueryBlock.CostInfo.QueryCost > 0 {
		root.TotalCost = result.QueryBlock.CostInfo.QueryCost
		root.RunCost = math.Max(root.TotalCost-root.StartupCost, 0)
	}
	estimate := &QueryPlanEstimate{Valid: true, Root: root, Confidence: 0.95,
		Warnings: []string{"plan and cost were measured from an explicitly configured shadow MySQL schema"}}
	finalizePlanEstimate(estimate)
	return estimate
}

func shadowAccessPlan(access *explain.ExplainTableAccess, nameMap map[string]IndexRef, shadowSchemas ...string) *PlanNode {
	operator := PlanTableScan
	if !strings.EqualFold(access.AccessType, string(AccessMethodTableScan)) {
		operator = PlanIndexScan
	}
	total := float64(0)
	if access.CostInfo != nil {
		total = access.CostInfo.ReadCost + access.CostInfo.EvalCost
		if total <= 0 {
			total = access.CostInfo.PrefixCost
		}
	}
	rows := access.RowsExaminedPerScan
	if rows <= 0 {
		rows = 1
	}
	outputRows := access.RowsProducedPerJoin
	if outputRows <= 0 {
		outputRows = rows
	}
	shadowSchema := ""
	if len(shadowSchemas) > 0 {
		shadowSchema = strings.ToLower(shadowSchemas[0])
	}
	indexes := make([]IndexRef, 0, len(access.Keys))
	indexNames := make([]string, 0, len(access.Keys))
	for _, name := range access.Keys {
		tableName := strings.ToLower(access.TableName)
		relationKey := relation.Key{Database: shadowSchema, Table: tableName}
		if original := nameMap[strings.ToLower(name)]; original.Name != "" {
			name = original.Name
			tableName = original.Table
			relationKey = original.Relation
		}
		indexes = append(indexes, IndexRef{Relation: relationKey, Table: tableName, Name: name})
		indexNames = append(indexNames, name)
	}
	return &PlanNode{
		Operator: operator, TotalCost: total, RunCost: total, OutputRows: outputRows, RowsExamined: rows,
		UsedIndexes: indexes, Pipeline: true,
		Details: map[string]any{
			"source": "SHADOW_MYSQL", "database": shadowSchema, "table": strings.ToLower(access.TableName),
			"alias": strings.ToLower(access.TableName), "access_method": access.AccessType,
			"index_used": strings.Join(indexNames, ","), "using_mrr": access.UsingMRR,
		},
	}
}
