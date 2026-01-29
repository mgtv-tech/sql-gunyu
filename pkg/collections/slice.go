package collections

import (
	"slices"
	"sort"
)

type Slice[T any] struct {
	data []T
}

func NewSlice[T any](params ...int) *Slice[T] {
	if len(params) == 1 {
		return &Slice[T]{
			data: make([]T, params[0]),
		}
	} else if len(params) == 2 {
		return &Slice[T]{
			data: make([]T, params[0], params[1]),
		}
	}
	return &Slice[T]{
		data: make([]T, 0),
	}
}

func NewSliceFromData[T any](data []T) *Slice[T] {
	return &Slice[T]{
		data: data,
	}
}

func (s *Slice[T]) Data() []T {
	if s == nil {
		return nil
	}
	return s.data
}

func (s *Slice[T]) Each(f func(index int, value T)) {
	if s == nil {
		return
	}
	for index, value := range s.data {
		f(index, value)
	}
}

// For each element, if f returns false, stop iteration
func (s *Slice[T]) For(f func(index int, value T) bool) {
	if s == nil {
		return
	}
	for index, value := range s.data {
		if !f(index, value) {
			return
		}
	}
}

func (s *Slice[T]) Get(index int) T {
	if s == nil || index < 0 || index >= len(s.data) {
		var t T
		return t
	}
	return s.data[index]
}

func (s *Slice[T]) RemoveAt(index int) {
	if index < 0 || index >= len(s.data) {
		return
	}

	s.data = append(s.data[:index], s.data[index+1:]...)
}

func (s *Slice[T]) At(index int) *T {
	if s == nil || index < 0 || index >= len(s.data) {
		return nil
	}
	return &s.data[index]
}

func (s *Slice[T]) GetUncheck(index int) T {
	return s.data[index]
}

func (s *Slice[T]) Set(index int, value T) bool {
	if s == nil || index < 0 || index >= len(s.data) {
		return false
	}
	s.data[index] = value
	return true
}

func (s *Slice[T]) Append(values ...T) {
	s.data = append(s.data, values...)
}

func (s *Slice[T]) Clear() {
	s.data = s.data[:0]
}

func (s *Slice[T]) AppendSlice(b *Slice[T]) {
	s.data = append(s.data, b.data...)
}

func (s *Slice[T]) Len() int {
	if s == nil {
		return 0
	}
	return len(s.data)
}

func (s *Slice[T]) Cap() int {
	if s == nil {
		return 0
	}
	return cap(s.data)
}

func (s *Slice[T]) Filter(f func(index int, value T) bool) *Slice[T] {
	if s == nil {
		return s
	}
	var result []T
	for index, value := range s.data {
		if f(index, value) {
			result = append(result, value)
		}
	}
	return &Slice[T]{
		data: result,
	}
}

func (s *Slice[T]) Sort(less func(i int, j int) bool) *Slice[T] {
	if s == nil {
		return s
	}
	sort.Slice(s.data, less)
	return s
}

func (s *Slice[T]) Reverse() {
	slices.Reverse(s.data)
}

func SliceSetIntersection[T comparable](set1, set2 []T) []T {
	setMap := make(map[T]bool)
	for _, item := range set1 {
		setMap[item] = true
	}

	var result []T
	for _, item := range set2 {
		if setMap[item] {
			result = append(result, item)
		}
	}
	return result
}

func SliceSetIntersectionUncomparable[T any](set1, set2 []T, equalFunc func(a, b T) bool) []T {
	var result []T

	for _, item1 := range set1 {
		for _, item2 := range set2 {
			if equalFunc(item1, item2) {
				result = append(result, item1)
				break
			}
		}
	}
	return result
}

func SliceSetEqual[T comparable](set1, set2 []T) bool {
	if len(set1) != len(set2) {
		return false
	}
	setMap := make(map[T]struct{})
	for _, item := range set1 {
		setMap[item] = struct{}{}
	}

	for _, item := range set2 {
		if _, ok := setMap[item]; !ok {
			return false
		}
	}
	return true
}

func GoSliceJoin[T any](slices ...[]T) []T {
	var result []T
	for _, slice := range slices {
		result = append(result, slice...)
	}
	return result
}

func SliceJoin[T any](slices ...*Slice[T]) *Slice[T] {
	var cap int
	for _, slice := range slices {
		cap += slice.Len()
	}
	result := NewSlice[T](0, cap)
	for _, slice := range slices {
		result.Append(slice.Data()...)
	}
	return result
}

func ForeachSlice[T any](f func(index int, value T), slices ...*Slice[T]) {
	for _, slice := range slices {
		slice.Each(f)
	}
}
