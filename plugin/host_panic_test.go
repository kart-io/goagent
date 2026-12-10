package plugin

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
)

func TestHostStartPanicRollsBack(t *testing.T) {
	rec := &recorder{}
	var leaked *Env
	boom := &lifecyclePlugin{testPlugin: testPlugin{name: "b", version: "1"}, requires: []string{"a"}, start: func(_ context.Context, env *Env) error {
		leaked = env
		rec.add("start b")
		panic("插件内部错误")
	}}
	h, err := NewHost(tracked(rec, "a", nil, nil, nil), boom)
	require.NoError(t, err)
	var startErr error
	require.NotPanics(t, func() { startErr = h.Start(context.Background()) }, "插件 Start 的 panic 不能穿透 Host")
	require.ErrorContains(t, startErr, `插件 "b" 启动失败`)
	var pe *agentErrors.PanicError
	require.ErrorAs(t, startErr, &pe, "panic 应转成 PanicError 保留原值与堆栈")
	require.Equal(t, "插件内部错误", pe.Value)
	require.Equal(t, []string{"start a", "start b", "stop a"}, rec.list(), "panic 后逆序停止已启动的插件")
	require.ErrorContains(t, leaked.Provide("b.late", 1), "只能在 Start 中", "panic 后不能继续提供资源")
	require.ErrorContains(t, h.Start(context.Background()), "只能启动一次")
}
