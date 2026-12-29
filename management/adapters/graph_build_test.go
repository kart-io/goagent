package adapters

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	mg "github.com/kart-io/goagent/management"
	"github.com/kart-io/goagent/workflow"
)

// 构建失败时不得返回 Runtime：worker 以 Runtime 为 nil 判断没有执行过，才会重试构建。
func TestGraphBuildErrorReturnsNoRuntime(t *testing.T) {
	ctx, r := adapterResources(t)
	unavailable := &mg.RetryableBuildError{Err: errors.New("模型网关暂不可用")}
	cleaned := false
	f := GraphFactory[int]{
		Check:   func(context.Context, mg.Version) error { return nil },
		Initial: func(json.RawMessage) (int, error) { return 0, nil },
		BuildGraph: func(context.Context, mg.Version, mg.Resources) (*workflow.DurableGraph[int], func(context.Context) error, error) {
			return nil, func(context.Context) error { cleaned = true; return nil }, unavailable
		},
	}
	binding, err := f.Build(ctx, mg.Version{}, r)
	require.ErrorIs(t, err, unavailable)
	require.Nil(t, binding.Runtime)
	require.NoError(t, binding.Cleanup(ctx))
	require.True(t, cleaned)
}
