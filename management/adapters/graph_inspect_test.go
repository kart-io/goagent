package adapters

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	mg "github.com/kart-io/goagent/management"
	"github.com/kart-io/goagent/workflow"
)

func TestGraphInspectInterruptedNodeSnapshot(t *testing.T) {
	ctx, r := adapterResources(t)
	r.Task.Input = json.RawMessage(`1`)
	f := GraphFactory[int]{
		Check:   func(context.Context, mg.Version) error { return nil },
		Initial: func(raw json.RawMessage) (v int, err error) { err = json.Unmarshal(raw, &v); return },
		BuildGraph: func(ctx context.Context, _ mg.Version, r mg.Resources) (*workflow.DurableGraph[int], func(context.Context) error, error) {
			g := workflow.NewGraph[int]()
			require.NoError(t, g.AddNode("step", func(callCtx context.Context, v int) (int, error) {
				// 模拟节点意图落盘后执行中途被取消/崩溃。
				return 0, context.Canceled
			}))
			require.NoError(t, g.AddEdge(constants.WorkflowStart, "step"))
			require.NoError(t, g.AddEdge("step", constants.WorkflowEnd))
			compiled, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: r.Journal, Version: "v1"})
			return compiled, nil, err
		},
	}
	binding, err := f.Build(ctx, mg.Version{}, r)
	require.NoError(t, err)

	spec := mg.RunSpec{Task: r.Task}
	// 节点意图已落盘后在执行中途被取消（非 waiting、非 done），Inspect 必须返回 interrupted 而非 waiting。
	_, _ = binding.Runtime.Run(ctx, spec)
	evidence, err := binding.Runtime.Inspect(ctx, spec)
	require.NoError(t, err)
	require.Equal(t, "interrupted", evidence.State)
}
