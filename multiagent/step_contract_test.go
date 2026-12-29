package multiagent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core"
	agentErrors "github.com/kart-io/goagent/errors"
)

func TestTopologyMetadataFillsMissingFields(t *testing.T) {
	step := func(name string) Step[string] { return Step[string]{Name: name} }
	got := TopologyMetadata("主管路由",
		step("分诊"),
		step("退款").WithMeta(StepMeta{Role: "退款专员", DesignPattern: "人工复核"}),
	)
	require.Equal(t, map[string]StepMeta{
		"分诊": {Role: "分诊", DesignPattern: "主管路由"},
		"退款": {Role: "退款专员", DesignPattern: "人工复核"},
	}, got)
}

// rawStream 原样返回给定的流，用来模拟不守约定的节点。
type rawStream struct {
	core.Runnable[string, string]
	chunks []core.StreamChunk[string]
	null   bool
}

func (rawStream) StreamMode() core.StreamMode { return core.StreamModeSteps }

func (r rawStream) Stream(context.Context, string) (<-chan core.StreamChunk[string], error) {
	if r.null {
		return nil, nil
	}
	out := make(chan core.StreamChunk[string], len(r.chunks))
	for _, chunk := range r.chunks {
		out <- chunk
	}
	close(out)
	return out, nil
}

func TestIsolatedStepRejectsMalformedNodeStream(t *testing.T) {
	done := core.StreamChunk[string]{Data: "已退款", Done: true}
	for name, node := range map[string]rawStream{
		"nil 流": {null: true},
		"重复最终块": {chunks: []core.StreamChunk[string]{done, done}},
	} {
		t.Run(name, func(t *testing.T) {
			step := isolated(t, Step[string]{Name: "refund", Run: node}, IsolationPolicy{}, nil)
			out, err := step.Run.Invoke(parentAuthority(t, "read"), "订单 1024")
			require.True(t, agentErrors.IsKind(err, agentErrors.KindInternal), "%v", err)
			require.Empty(t, out, "失败的节点不得交出结果")
		})
	}
}

func TestIsolatedStepDoesNotStartAfterCancel(t *testing.T) {
	step := isolated(t, Step[string]{Name: "refund", Run: core.NewRunnableFunc(func(context.Context, string) (string, error) {
		t.Error("ctx 已取消，节点不应执行")
		return "", nil
	})}, IsolationPolicy{}, nil)
	ctx, cancel := context.WithCancel(parentAuthority(t, "read"))
	cancel()
	_, err := step.Run.Invoke(ctx, "订单 1024")
	require.ErrorIs(t, err, context.Canceled)
	_, err = step.Run.Stream(ctx, "订单 1024")
	require.ErrorIs(t, err, context.Canceled)
}
