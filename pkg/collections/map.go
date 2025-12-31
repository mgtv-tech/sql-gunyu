package collections

type Map[K comparable, V any] struct {
	data map[K]V
}

func NewMap[K comparable, V any]() *Map[K, V] {
	return &Map[K, V]{
		data: make(map[K]V),
	}
}

func (m *Map[K, V]) Set(key K, value V) {
	m.data[key] = value
}

func (m *Map[K, V]) TryGet(key K) (V, bool) {
	value, exists := m.data[key]
	return value, exists
}

func (m *Map[K, V]) Get(key K) V {
	value, _ := m.data[key]
	return value
}

func (m *Map[K, V]) Delete(key K) {
	delete(m.data, key)
}

func (m *Map[K, V]) Exists(key K) bool {
	_, exists := m.data[key]
	return exists
}

func (m *Map[K, V]) Keys() []K {
	keys := make([]K, 0, len(m.data))
	for key := range m.data {
		keys = append(keys, key)
	}
	return keys
}

func (m *Map[K, V]) Values() []V {
	values := make([]V, 0, len(m.data))
	for _, value := range m.data {
		values = append(values, value)
	}
	return values
}

func (m *Map[K, V]) Len() int {
	return len(m.data)
}

func (m *Map[K, V]) Empty() bool {
	return len(m.data) == 0
}

func (m *Map[K, V]) Each(f func(key K, value V)) {
	for key, value := range m.data {
		f(key, value)
	}
}

//// double map

// DoubleMap is a two-level nested generic Map structure
type DoubleMap[K1 comparable, K2 comparable, V any] struct {
	m map[K1]map[K2]V
}

func NewDoubleMap[K1 comparable, K2 comparable, V any]() *DoubleMap[K1, K2, V] {
	return &DoubleMap[K1, K2, V]{
		m: make(map[K1]map[K2]V),
	}
}

func (dm *DoubleMap[K1, K2, V]) Get(k1 K1, k2 K2) (V, bool) {
	inner, ok := dm.m[k1]
	if !ok {
		var zero V
		return zero, false
	}
	v, ok := inner[k2]
	return v, ok
}

func (dm *DoubleMap[K1, K2, V]) Set(k1 K1, k2 K2, v V) {
	if dm.m[k1] == nil {
		dm.m[k1] = make(map[K2]V)
	}
	dm.m[k1][k2] = v
}

func (dm *DoubleMap[K1, K2, V]) Delete(k1 K1, k2 K2) {
	if inner, ok := dm.m[k1]; ok {
		delete(inner, k2)
		// If inner map is empty, delete outer key
		if len(inner) == 0 {
			delete(dm.m, k1)
		}
	}
}

// DeleteAll deletes the outer key and all its inner key-values
func (dm *DoubleMap[K1, K2, V]) DeleteAll(k1 K1) {
	delete(dm.m, k1)
}

func (dm *DoubleMap[K1, K2, V]) HasKey(k1 K1) bool {
	_, ok := dm.m[k1]
	return ok
}

func (dm *DoubleMap[K1, K2, V]) HasInnerKey(k1 K1, k2 K2) bool {
	inner, ok := dm.m[k1]
	if !ok {
		return false
	}
	_, ok = inner[k2]
	return ok
}
