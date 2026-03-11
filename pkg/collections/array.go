package collections

type NestedArray[T any] struct {
	Data [][]T
}

func NewNestedArray[T any]() *NestedArray[T] {
	return &NestedArray[T]{
		Data: make([][]T, 0),
	}
}

func (n *NestedArray[T]) AddRow(row []T) {
	n.Data = append(n.Data, row)
}

func (n *NestedArray[T]) GetRowLen() int {
	return len(n.Data)
}

func (n *NestedArray[T]) GetColLen(row int) int {
	if row < 0 || row >= len(n.Data) {
		return 0
	}
	return len(n.Data[row])
}

// SortedSlice 维护插入顺序，并支持通过 Key 快速检索
type SortedSlice[K comparable, V any] struct {
	values    []V       // 存储 Value 实体，维护插入顺序
	valuesMap map[K]int // 映射 Key 到 values 切片的索引下标
}

// NewSortedSlice 初始化
func NewSortedSlice[K comparable, V any]() *SortedSlice[K, V] {
	return &SortedSlice[K, V]{
		values:    make([]V, 0),
		valuesMap: make(map[K]int),
	}
}

// Set 插入或更新元素
func (s *SortedSlice[K, V]) Set(key K, value V) {
	if pos, exists := s.valuesMap[key]; exists {
		s.values[pos] = value
	} else {
		s.valuesMap[key] = len(s.values)
		s.values = append(s.values, value)
	}
}

// GetByKey 通过 Key 快速查询: O(1)
func (s *SortedSlice[K, V]) GetByKey(key K) (V, bool) {
	pos, exists := s.valuesMap[key]
	if !exists {
		var zero V
		return zero, false
	}
	return s.values[pos], true
}

// GetByIndex 通过索引查询
func (s *SortedSlice[K, V]) GetByIndex(index int) V {
	if index < 0 || index >= len(s.values) {
		var zero V
		return zero
	}
	return s.values[index]
}

// Len 返回当前元素数量
func (s *SortedSlice[K, V]) Len() int {
	return len(s.values)
}

func (s *SortedSlice[K, V]) Values() []V {
	return s.values
}
