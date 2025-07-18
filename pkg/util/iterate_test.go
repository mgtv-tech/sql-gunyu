package util

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPermute(t *testing.T) {
	nums := []string{"1", "2", "3", "4", "5", "6"}
	count := map[string]string{}
	res := Permute(nums)
	for _, r := range res {
		v := strings.Join(r, ",")
		count[v] = v
	}
	expect := permutationValue(6, 6)
	assert.Equal(t, expect, len(count))
}

func TestCombination(t *testing.T) {
	nums := []string{"1", "2", "3", "4", "5", "6"}
	res := Combination(nums)

	expect := CombinationValue(6)
	assert.Equal(t, expect, len(res))
	fmt.Println(res)
}
