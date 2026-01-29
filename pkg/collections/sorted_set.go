package collections

type OrderedSet[T comparable] struct {
	indexMap map[T]int
	items    []T
}

func NewOrderedSet[T comparable]() *OrderedSet[T] {
	return &OrderedSet[T]{
		indexMap: make(map[T]int),
		items:    make([]T, 0),
	}
}

func (s *OrderedSet[T]) Add(item T) {
	if _, exists := s.indexMap[item]; !exists {
		s.indexMap[item] = len(s.items)
		s.items = append(s.items, item)
	}
}

func (s *OrderedSet[T]) Contains(item T) bool {
	_, exists := s.indexMap[item]
	return exists
}

func (s *OrderedSet[T]) Len() int {
	return len(s.items)
}

func (s *OrderedSet[T]) Get(index int) T {
	if s == nil || index < 0 || index >= len(s.items) {
		var t T
		return t
	}
	return s.items[index]
}

func (s *OrderedSet[T]) At(index int) *T {
	if index < 0 || index >= len(s.items) {
		return nil
	}
	return &s.items[index]
}

func (s *OrderedSet[T]) Items() []T {
	return s.items
}

func (s *OrderedSet[T]) Remove(item T) bool {
	index, exists := s.indexMap[item]
	if !exists {
		return false
	}

	s.items = append(s.items[:index], s.items[index+1:]...)
	delete(s.indexMap, item)

	for i := index; i < len(s.items); i++ {
		s.indexMap[s.items[i]] = i
	}

	return true
}

func (s *OrderedSet[T]) Clear() {
	s.indexMap = make(map[T]int)
	s.items = make([]T, 0)
}

type SortedMap[K comparable, V any] struct {
	keys   []K
	values map[K]V
}

func NewSortedMap[K comparable, V any]() *SortedMap[K, V] {
	return &SortedMap[K, V]{
		keys:   make([]K, 0),
		values: make(map[K]V),
	}
}

func (sm *SortedMap[K, V]) Exists(key K) bool {
	if sm == nil {
		return false
	}
	_, exists := sm.values[key]
	return exists
}

func (sm *SortedMap[K, V]) Put(key K, value V) {
	if sm == nil {
		return
	}
	if _, exists := sm.values[key]; !exists {
		sm.keys = append(sm.keys, key)
	}
	sm.values[key] = value
}

func (sm *SortedMap[K, V]) Get(key K) (V, bool) {
	if sm == nil {
		var v V
		return v, false
	}
	val, exists := sm.values[key]
	return val, exists
}

func (sm *SortedMap[K, V]) Delete(key K) {
	if sm == nil {
		return
	}
	if _, exists := sm.values[key]; exists {
		delete(sm.values, key)
		for i, k := range sm.keys {
			if k == key {
				sm.keys = append(sm.keys[:i], sm.keys[i+1:]...)
				break
			}
		}
	}
}

func (sm *SortedMap[K, V]) Keys() []K {
	if sm == nil {
		return nil
	}
	return sm.keys
}

func (sm *SortedMap[K, V]) Values() []V {
	if sm == nil {
		return nil
	}
	vals := make([]V, 0, len(sm.keys))
	for _, k := range sm.keys {
		vals = append(vals, sm.values[k])
	}
	return vals
}

func (sm *SortedMap[K, V]) Len() int {
	if sm == nil {
		return 0
	}
	return len(sm.keys)
}

// Range : break when fn return false
func (sm *SortedMap[K, V]) Range(fn func(key K, value V) bool) {
	if sm == nil {
		return
	}
	for _, k := range sm.keys {
		if !fn(k, sm.values[k]) {
			break
		}
	}
}
