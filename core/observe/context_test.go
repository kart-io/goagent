package observe

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// nilContext 用变量传入而非字面量 nil，刻意验证对 nil context 的容错。
var nilContext context.Context

func TestRunIDFromContext(t *testing.T) {
	require.Empty(t, RunIDFromContext(nilContext))
	require.Empty(t, RunIDFromContext(context.Background()))
	ctx := WithRunID(context.Background(), "run")
	require.Equal(t, "run", RunIDFromContext(ctx))
	require.Equal(t, "run", RunIDFromContext(context.WithValue(ctx, struct{}{}, true)))
	require.NotEmpty(t, RunIDFromContext(WithRunID(context.Background(), "")))
}
