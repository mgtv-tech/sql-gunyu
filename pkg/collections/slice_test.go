package collections

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSliceSort(t *testing.T) {
	slice := NewSlice[int]()
	slice.Append(4, 1, 2, 5)

	slice.Sort(func(i, j int) bool {
		return slice.Get(i) < slice.Get(j)
	})

	assert.Equal(t, []int{1, 2, 4, 5}, slice.Data())

}

func TestSliceAppend(t *testing.T) {
	newInt := func(i int) *int {
		x := i
		return &x
	}
	slice := NewSlice[*int]()
	slice.Append(newInt(2), newInt(1), newInt(3))
	slice.Append(nil)

	assert.Len(t, slice.Data(), 4)
}
