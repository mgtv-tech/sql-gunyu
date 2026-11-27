package optimizer

import (
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

// CTEExecutionMode 描述 CTE 在当前上下文中的执行模式
type CTEExecutionMode uint8

const (
	CTEExecUnknown CTEExecutionMode = iota
	CTEExecMaterialized
	CTEExecInlined
	CTEExecRecursiveMaterialized
)

// CTEColumnBinding 描述 CTE 输出列与底层物理列的映射关系
// 仅当可唯一映射时 Exact 为 true
type CTEColumnBinding struct {
	Relation relation.Key
	TableL   string
	ColumnL  string
	Exact    bool
}

// CTEEntry 表示一个 CTE 定义的归一化语义
type CTEEntry struct {
	NameL       string
	Def         *explain.VirtualTable
	IsRecursive bool
	RefCount    int
	ExecMode    CTEExecutionMode
	OutputBind  map[string]CTEColumnBinding // key: 输出列名（lowercase）
}

// CTESemantics 统一保存 CTE 的归一化语义
type CTESemantics struct {
	Entries  []*CTEEntry
	byDef    map[*explain.VirtualTable]*CTEEntry
	byNameL  map[string][]*CTEEntry
	refEntry map[*explain.VirtualTable]*CTEEntry
}

// BuildCTESemantics 从 VTable 与 EXPLAIN 信息构建 CTE 语义缓存
func BuildCTESemantics(vt *explain.VirtualTable, exp *explain.ExplainResult) *CTESemantics {
	s := &CTESemantics{
		byDef:    make(map[*explain.VirtualTable]*CTEEntry),
		byNameL:  make(map[string][]*CTEEntry),
		refEntry: make(map[*explain.VirtualTable]*CTEEntry),
	}
	if vt == nil {
		return s
	}

	seenDef := make(map[*explain.VirtualTable]bool)
	var collectDefs func(node *explain.VirtualTable)
	collectDefs = func(node *explain.VirtualTable) {
		if node == nil {
			return
		}
		for _, def := range node.CTEDefs {
			if def == nil || seenDef[def] {
				continue
			}
			seenDef[def] = true
			entry := &CTEEntry{
				NameL:       firstNonEmptyLower(def.GetRealNameL(), def.GetNameL()),
				Def:         def,
				IsRecursive: def.IsRecursiveCTE,
				ExecMode:    CTEExecUnknown,
				OutputBind:  buildCTEOutputBindings(def),
			}
			if entry.IsRecursive {
				entry.ExecMode = CTEExecRecursiveMaterialized
			}
			s.Entries = append(s.Entries, entry)
			s.byDef[def] = entry
			if entry.NameL != "" {
				s.byNameL[entry.NameL] = append(s.byNameL[entry.NameL], entry)
			}
			collectDefs(def)
		}
		for _, child := range node.Children {
			collectDefs(child)
		}
		for _, sub := range node.SelectSubs {
			collectDefs(sub)
		}
		for _, sub := range node.WhereSubs {
			collectDefs(sub)
		}
	}
	collectDefs(vt)

	vt.Walk(func(node *explain.VirtualTable) bool {
		if node == nil || !node.IsCTERef() || node.CTERef == nil {
			return true
		}
		entry := s.byDef[node.CTERef]
		if entry == nil {
			return true
		}
		entry.RefCount++
		s.refEntry[node] = entry
		if entry.IsRecursive {
			entry.ExecMode = CTEExecRecursiveMaterialized
			return true
		}
		if isLikelyMaterializedCTERef(node) {
			entry.ExecMode = CTEExecMaterialized
		}
		return true
	})

	// 仅在有 EXPLAIN 的动态模式下，将未判定为物化的 CTE 标记为内联
	if exp != nil {
		for _, entry := range s.Entries {
			if entry == nil || entry.IsRecursive || entry.RefCount == 0 {
				continue
			}
			if entry.ExecMode == CTEExecUnknown {
				entry.ExecMode = CTEExecInlined
			}
		}
	}

	return s
}

func buildCTEOutputBindings(def *explain.VirtualTable) map[string]CTEColumnBinding {
	bindings := make(map[string]CTEColumnBinding)
	if def == nil || def.SelectFields == nil {
		return bindings
	}
	for _, f := range def.SelectFields.All() {
		if f == nil {
			continue
		}
		outL := cteOutputNameL(f)
		if outL == "" {
			continue
		}
		if binding, ok := resolveBindingFromField(f); ok {
			if key, resolved := resolveCTEBindingRelation(def, f); resolved {
				binding.Relation = key
			}
			bindings[outL] = binding
		}
	}
	return bindings
}

func cteOutputNameL(f *explain.VirtualField) string {
	if f == nil {
		return ""
	}
	if f.SelectAlias != "" {
		return strings.ToLower(strings.TrimSpace(f.SelectAlias))
	}
	if f.Column != nil {
		return strings.ToLower(strings.TrimSpace(f.Column.GetColumnNameL()))
	}
	return ""
}

func resolveCTEBindingRelation(def *explain.VirtualTable, field *explain.VirtualField) (relation.Key, bool) {
	if def == nil || field == nil {
		return relation.Key{}, false
	}
	column := field.Column
	if column == nil && len(field.Columns) == 1 {
		column = field.Columns[0]
	}
	if column == nil {
		return relation.Key{}, false
	}
	database := firstNonEmpty(column.ResolvedSchema.O, column.Schema.O)
	tableName := firstNonEmpty(column.ResolvedTable.O, column.Table.O)
	var resolved relation.Key
	for _, table := range def.AllPhysicalTables() {
		key := table.RelationKey()
		canonicalizer := table.Canonicalizer()
		if database != "" && canonicalizer.Identifier(database) != key.Database {
			continue
		}
		if tableName != "" && canonicalizer.Identifier(tableName) != canonicalizer.Identifier(table.GetNameO()) &&
			canonicalizer.Identifier(tableName) != key.Table {
			continue
		}
		if !resolved.Empty() && resolved != key {
			return relation.Key{}, false
		}
		resolved = key
	}
	return resolved, !resolved.Empty()
}

func resolveBindingFromField(f *explain.VirtualField) (CTEColumnBinding, bool) {
	if f == nil {
		return CTEColumnBinding{}, false
	}
	if b, ok := resolveBindingFromColumnRef(f.Column); ok {
		return b, true
	}
	// 表达式字段只在“唯一单列映射”时返回精确绑定
	if len(f.Columns) != 1 {
		return CTEColumnBinding{}, false
	}
	return resolveBindingFromColumnRef(f.Columns[0])
}

func resolveBindingFromColumnRef(col *parser.ColumnName) (CTEColumnBinding, bool) {
	if col == nil {
		return CTEColumnBinding{}, false
	}
	tableL := firstNonEmptyLower(col.GetOriginalTableNameL(), col.GetResolvedPhysicalTableNameL(), col.GetTableNameL())
	colL := strings.ToLower(strings.TrimSpace(col.GetColumnNameL()))
	if tableL == "" || colL == "" {
		return CTEColumnBinding{}, false
	}
	return CTEColumnBinding{
		Relation: relation.Key{Database: strings.ToLower(strings.TrimSpace(col.GetSchemaNameL())), Table: tableL},
		TableL:   tableL,
		ColumnL:  colL,
		Exact:    true,
	}, true
}

func isLikelyMaterializedCTERef(vt *explain.VirtualTable) bool {
	if vt == nil || vt.TableAccess == nil {
		return false
	}
	if vt.TableAccess.MaterializedFromSubquery != nil {
		return true
	}
	// CTERef 在 EXPLAIN 中有独立 table_access 时，通常是物化后的访问。
	return strings.TrimSpace(vt.TableAccess.AccessType) != ""
}

func firstNonEmptyLower(items ...string) string {
	for _, item := range items {
		item = strings.ToLower(strings.TrimSpace(item))
		if item != "" {
			return item
		}
	}
	return ""
}

func firstNonEmpty(itemsL ...string) string {
	for _, item := range itemsL {
		if item != "" {
			return item
		}
	}
	return ""
}

func (s *CTESemantics) findByName(nameL string) *CTEEntry {
	if s == nil {
		return nil
	}
	nameL = strings.ToLower(strings.TrimSpace(nameL))
	if nameL == "" {
		return nil
	}
	entries := s.byNameL[nameL]
	if len(entries) == 0 {
		return nil
	}
	return entries[0]
}

func (s *CTESemantics) entryForRef(ref *explain.VirtualTable) *CTEEntry {
	if s == nil || ref == nil {
		return nil
	}
	if e := s.refEntry[ref]; e != nil {
		return e
	}
	if ref.CTERef != nil {
		return s.byDef[ref.CTERef]
	}
	return nil
}
