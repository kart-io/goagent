package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEachStepSeesDifferentTools(t *testing.T) {
	offered, result, err := run(context.Background())
	require.NoError(t, err)
	require.Equal(t, [][]string{{"calculator", "search"}, {"search"}, {}}, offered)
	require.Equal(t, "2+3=5，已搜索相关资料", result)
}
