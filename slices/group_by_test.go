package slices

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGroupBy(t *testing.T) {
	assert.Equal(
		t,
		map[int64][]int64{0: {2, 4}, 1: {1, 3, 5}},
		GroupBy([]int64{1, 2, 3, 4, 5}, func(v int64) int64 { return v % 2 }),
	)

	assert.Empty(t, GroupBy([]int64{}, func(v int64) int64 { return v }))
}
