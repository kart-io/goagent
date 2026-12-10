package protocol_test

import (
	"context"
	"errors"
	"testing"

	api "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/errordetails"
	"github.com/stretchr/testify/require"

	mg "github.com/kart-io/goagent/management"
	"github.com/kart-io/goagent/management/internal/managementtest"
)

// 容量已满属于可稍后重试的状况，客户端必须能把它与服务端内部故障区分开。
func TestA2ABusyIsRetryableServerError(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	ag, _ := f.Register(t)
	cfg := f.Config()
	cfg.Limits.ActorPending = 1
	svc, err := mg.New(cfg)
	require.NoError(t, err)
	f.Service = svc
	// 第一条任务一直运行到测试结束，占满该调用者的未完成名额。
	f.Factory.RunFunc = func(ctx context.Context, _ mg.RunSpec) (mg.RunResult, error) {
		<-ctx.Done()
		return mg.RunResult{}, ctx.Err()
	}
	f.StartWorker(t)
	c := a2aAs(t, ctx, svc, ag.ID, f.Actor)

	first := message("m1", "conv-1", "工作")
	first.Config = &api.SendMessageConfig{ReturnImmediately: true}
	_, err = sendTask(ctx, c, first)
	require.NoError(t, err)

	second := message("m2", "conv-2", "工作")
	second.Config = &api.SendMessageConfig{ReturnImmediately: true}
	_, err = sendTask(ctx, c, second)
	require.Error(t, err)
	require.ErrorIs(t, err, api.ErrServerError)
	require.NotErrorIs(t, err, api.ErrInternalError)
	var a2aErr *api.Error
	require.True(t, errors.As(err, &a2aErr), "应返回带详情的协议错误：%v", err)
	var info *errordetails.Typed
	for _, d := range a2aErr.TypedDetails {
		if d.TypeURL == errordetails.ErrorInfoType {
			info = d
		}
	}
	require.NotNil(t, info, "应附带 ErrorInfo")
	meta, ok := info.Value["metadata"].(map[string]string)
	require.True(t, ok, "ErrorInfo 元数据类型：%T", info.Value["metadata"])
	require.Equal(t, "true", meta["retryable"])
}
