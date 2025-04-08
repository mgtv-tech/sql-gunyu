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
