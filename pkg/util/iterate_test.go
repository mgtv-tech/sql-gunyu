package util

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPermute(t *testing.T) {
	nums := []string{"1", "2", "3", "1", "2", "3"}
	count := map[string]string{}
	res := Permute(nums)
	for _, r := range res {
		v := strings.Join(r, ",")
		count[v] = v
	}
	expect := permutationValue(6, 6)
	assert.Equal(t, expect, len(count))
}
