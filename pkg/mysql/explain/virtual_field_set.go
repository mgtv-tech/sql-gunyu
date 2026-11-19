package explain

import "strings"

// VirtualFieldSet 字段集合，支持按名字查询
type VirtualFieldSet struct {
	fields []*VirtualField

	// 索引：支持快速查找
	byFullName map[string]*VirtualField   // "schema.table.col" -> field
	byTableCol map[string]*VirtualField   // "table.col" -> field
	byColName  map[string][]*VirtualField // "col" -> fields（可能多个同名列）
	byAlias    map[string]*VirtualField   // "alias" -> field
}

func (s *VirtualFieldSet) HasExpr() bool {
	return s.Any(func(f *VirtualField) bool {
		return f.Expr != nil
	})
}

func (s *VirtualFieldSet) GetCol(schema, table, col string) *VirtualField {
	for _, fd := range s.fields {
		if schema != "" && fd.Schema() != schema {
			continue
		}
		if table != "" && fd.Table() != table {
			continue
		}
		if fd.Alias() == col {
			return fd
		}
	}
	return nil
}

// NewVirtualFieldSet 创建新的字段集合
func NewVirtualFieldSet() *VirtualFieldSet {
	return &VirtualFieldSet{
		fields:     make([]*VirtualField, 0),
		byFullName: make(map[string]*VirtualField),
		byTableCol: make(map[string]*VirtualField),
		byColName:  make(map[string][]*VirtualField),
		byAlias:    make(map[string]*VirtualField),
	}
}

// Add 添加字段到集合
func (s *VirtualFieldSet) Add(f *VirtualField) {
	if f == nil {
		return
	}
	if s.containsDuplicateJoinField(f) {
		return
	}

	s.fields = append(s.fields, f)
	s.updateIndex(f)
}

func (s *VirtualFieldSet) containsDuplicateJoinField(f *VirtualField) bool {
	if f == nil || (f.FieldType != VFieldJoinOn && f.FieldType != VFieldUsing) || f.Column == nil {
		return false
	}

	for _, existing := range s.fields {
		if sameJoinField(existing, f) {
			return true
		}
	}
	return false
}

func sameJoinField(a, b *VirtualField) bool {
	if a == nil || b == nil || a.Column == nil || b.Column == nil {
		return false
	}
	if a.FieldType != b.FieldType {
		return false
	}
	// 不同 JOIN 子句的同名列不视为重复
	if a.JoinID != b.JoinID {
		return false
	}
	// The resolved physical table can be the same for both operands of a
	// self join. Keep their bound FROM sources or original qualifiers distinct.
	if a.Column.CachedTableRef != nil && b.Column.CachedTableRef != nil {
		if a.Column.CachedTableRef != b.Column.CachedTableRef {
			return false
		}
	} else if !strings.EqualFold(a.Column.Table.L, b.Column.Table.L) {
		return false
	}
	if !strings.EqualFold(a.Schema(), b.Schema()) {
		return false
	}
	if !strings.EqualFold(a.Table(), b.Table()) {
		return false
	}
	if !strings.EqualFold(a.Name(), b.Name()) {
		return false
	}
	return strings.EqualFold(a.SelectAlias, b.SelectAlias)
}

// AddAll 添加多个字段
func (s *VirtualFieldSet) AddAll(fields []*VirtualField) {
	for _, f := range fields {
		s.Add(f)
	}
}

// updateIndex 更新索引
func (s *VirtualFieldSet) updateIndex(f *VirtualField) {
	// 索引 schema.table.col
	fullName := f.FullName()
	if fullName != "" {
		s.byFullName[fullName] = f
	}

	// 索引 table.col
	tableCol := f.TableColumn()
	if tableCol != "" && tableCol != fullName {
		s.byTableCol[tableCol] = f
	}
	for _, col := range f.GetExprTableColumns() {
		s.byTableCol[col] = f
	}

	// 索引 col（可能有多个同名列）
	name := f.Name()
	if name != "" {
		s.byColName[name] = append(s.byColName[name], f)
	}
	for _, col := range f.GetExprColumns() {
		s.byColName[col] = append(s.byColName[col], f)
	}

	// 索引别名
	alias := f.SelectAlias
	if alias != "" {
		s.byAlias[alias] = f
	}
}

// All 返回所有字段
func (s *VirtualFieldSet) All() []*VirtualField {
	return s.fields
}

// Len 返回字段数量
func (s *VirtualFieldSet) Len() int {
	if s == nil {
		return 0
	}
	return len(s.fields)
}

// IsEmpty 检查是否为空
func (s *VirtualFieldSet) IsEmpty() bool {
	return s == nil || len(s.fields) == 0
}

// Get 按索引获取字段
func (s *VirtualFieldSet) Get(index int) *VirtualField {
	if s == nil || index < 0 || index >= len(s.fields) {
		return nil
	}
	return s.fields[index]
}

// FindByFullName 按完整名称查找（schema.table.col）
func (s *VirtualFieldSet) FindByFullName(schema, table, col string) *VirtualField {
	key := ""
	if schema != "" {
		key = schema + "." + table + "." + col
	} else if table != "" {
		key = table + "." + col
	} else {
		key = col
	}
	return s.byFullName[key]
}

// FindByTableCol 按表名和列名查找（table.col）
func (s *VirtualFieldSet) FindByTableCol(table, col string) *VirtualField {
	key := table + "." + col
	if f, ok := s.byTableCol[key]; ok {
		return f
	}
	// 也尝试在 fullName 索引中查找
	return s.byFullName[key]
}

// FindByColName 按列名查找（可能返回多个同名列）
func (s *VirtualFieldSet) FindByColName(col string) []*VirtualField {
	return s.byColName[col]
}

// FindFirstByColName 按列名查找第一个匹配的字段
func (s *VirtualFieldSet) FindFirstByColName(col string) *VirtualField {
	fields := s.byColName[col]
	if len(fields) > 0 {
		return fields[0]
	}
	return nil
}

// FindByAlias 按别名查找
func (s *VirtualFieldSet) FindByAlias(alias string) *VirtualField {
	return s.byAlias[alias]
}

// FindByAliasOrName 按别名或列名查找
func (s *VirtualFieldSet) FindByAliasOrName(name string) *VirtualField {
	// 先尝试别名
	if f := s.byAlias[name]; f != nil {
		return f
	}
	// 再尝试列名
	return s.FindFirstByColName(name)
}

// Contains 检查是否包含指定表和列的字段
func (s *VirtualFieldSet) Contains(table, col string) bool {
	if table == "" {
		return s.ContainsColumn(col)
	}
	return s.FindByTableCol(table, col) != nil
}

// ContainsColumn 检查是否包含指定列名的字段（不考虑表名）
func (s *VirtualFieldSet) ContainsColumn(col string) bool {
	return len(s.byColName[col]) > 0
}

// ContainsAlias 检查是否包含指定别名的字段
func (s *VirtualFieldSet) ContainsAlias(alias string) bool {
	return s.byAlias[alias] != nil
}

// FilterByType 按类型过滤字段
func (s *VirtualFieldSet) FilterByType(t VirtualFieldType) *VirtualFieldSet {
	result := NewVirtualFieldSet()
	for _, f := range s.fields {
		if f.FieldType&t != 0 {
			result.Add(f)
		}
	}
	return result
}

// FilterByTable 按表名过滤字段
func (s *VirtualFieldSet) FilterByTable(table string) *VirtualFieldSet {
	result := NewVirtualFieldSet()
	for _, f := range s.fields {
		if f.Table() == table {
			result.Add(f)
		}
	}
	return result
}

// FilterPushedDown 获取所有下推的字段
func (s *VirtualFieldSet) FilterPushedDown() *VirtualFieldSet {
	result := NewVirtualFieldSet()
	for _, f := range s.fields {
		if f.IsPushedDown {
			result.Add(f)
		}
	}
	return result
}

// FilterNotPushedDown 获取所有非下推的字段
func (s *VirtualFieldSet) FilterNotPushedDown() *VirtualFieldSet {
	result := NewVirtualFieldSet()
	for _, f := range s.fields {
		if !f.IsPushedDown {
			result.Add(f)
		}
	}
	return result
}

// Clone 克隆整个集合
func (s *VirtualFieldSet) Clone() *VirtualFieldSet {
	result := NewVirtualFieldSet()
	for _, f := range s.fields {
		result.Add(f.Clone())
	}
	return result
}

// Merge 合并另一个集合（不去重）
func (s *VirtualFieldSet) Merge(other *VirtualFieldSet) {
	if other == nil {
		return
	}
	for _, f := range other.fields {
		s.Add(f)
	}
}

// MergeCloned 合并另一个集合的克隆（不去重）
func (s *VirtualFieldSet) MergeCloned(other *VirtualFieldSet) {
	if other == nil {
		return
	}
	for _, f := range other.fields {
		s.Add(f.Clone())
	}
}

// GetTableNames 获取所有涉及的表名
func (s *VirtualFieldSet) GetTableNames() []string {
	tables := make(map[string]struct{})
	for _, f := range s.fields {
		if t := f.Table(); t != "" {
			tables[t] = struct{}{}
		}
	}

	result := make([]string, 0, len(tables))
	for t := range tables {
		result = append(result, t)
	}
	return result
}

// GetColumnNames 获取所有列名
func (s *VirtualFieldSet) GetColumnNames() []string {
	result := make([]string, 0, len(s.fields))
	for _, f := range s.fields {
		if name := f.Name(); name != "" {
			result = append(result, name)
		}
	}
	return result
}

// ForEach 遍历所有字段
func (s *VirtualFieldSet) ForEach(fn func(f *VirtualField) bool) {
	for _, f := range s.fields {
		if !fn(f) {
			break
		}
	}
}

// Map 映射所有字段
func (s *VirtualFieldSet) Map(fn func(f *VirtualField) *VirtualField) *VirtualFieldSet {
	result := NewVirtualFieldSet()
	for _, f := range s.fields {
		if mapped := fn(f); mapped != nil {
			result.Add(mapped)
		}
	}
	return result
}

// Any 检查是否有任意字段满足条件
func (s *VirtualFieldSet) Any(fn func(f *VirtualField) bool) bool {
	for _, f := range s.fields {
		if fn(f) {
			return true
		}
	}
	return false
}

// All 检查是否所有字段满足条件
func (s *VirtualFieldSet) AllMatch(fn func(f *VirtualField) bool) bool {
	for _, f := range s.fields {
		if !fn(f) {
			return false
		}
	}
	return true
}

// Clear 清空集合
func (s *VirtualFieldSet) Clear() {
	s.fields = s.fields[:0]
	s.byFullName = make(map[string]*VirtualField)
	s.byTableCol = make(map[string]*VirtualField)
	s.byColName = make(map[string][]*VirtualField)
	s.byAlias = make(map[string]*VirtualField)
}
