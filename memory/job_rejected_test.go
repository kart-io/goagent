package memory

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/llm"
)

// 业务拒绝（如模型按内容策略拒答）重试也不会成功，任务直接标记失败；其余失败仍按 JobAttempts 重试，
// 预算窗口耗尽与预算池冻结优先于拒绝判断，保持待处理且不计次数。
func TestFinishJobRejectedFailsImmediately(t *testing.T) {
	rejected := agentErrors.New(agentErrors.KindRejected, "记忆模型的回复被内容策略拦截")
	cases := []struct {
		name     string
		result   error
		status   JobStatus
		attempts int
	}{
		{"业务拒绝", rejected, JobFailed, 1},
		{"包装的业务拒绝", fmt.Errorf("抽取：%w", rejected), JobFailed, 1},
		{"可重试的依赖不可用", agentErrors.New(agentErrors.KindUnavailable, "模型暂时不可用"), JobPending, 1},
		{"未分类的普通错误", errors.New("模型连接中断"), JobPending, 1},
		{"冲突", agentErrors.New(agentErrors.KindConflict, "记录被并发修改"), JobPending, 1},
		{"拒绝与故障同时出现时按故障重试", errors.Join(rejected, errors.New("写入失败")), JobPending, 1},
		{"拒绝与预算窗口耗尽同时出现", errors.Join(errBackgroundBudget, rejected), JobPending, 0},
		{"拒绝与预算池冻结同时出现", errors.Join(errBackgroundFrozen, rejected), JobPending, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := newHookStore(t)
			m := workerMemory(t, Config{Durable: st, JobAttempts: 3, Background: maintenanceConfig(t, st, "root", 10)})
			ns := []string{"u"}
			ctx := WithNamespace(context.Background(), ns...)
			j := emptyJob("k", ns, initialScope)
			require.NoError(t, m.Enqueue(ctx, j))
			require.NoError(t, m.finishJob(ctx, j, c.result))
			got, ok, err := m.Job(ctx, "k")
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, c.status, got.Status)
			require.Equal(t, c.attempts, got.Attempts)
			require.Equal(t, c.result.Error(), got.Error)
		})
	}
}

// Worker 处理时模型拒答（回复被内容策略拦截或供应方返回拒绝错误），任务第一次处理后即为 failed，不再调用模型。
func TestProcessPendingRejectedJobFails(t *testing.T) {
	cases := []struct {
		name  string
		model *scriptedModel
	}{
		{"回复被内容策略拦截", &scriptedModel{finish: constants.FinishReasonContentFilter, reply: func(string, string) (string, error) { return "", nil }}},
		{"供应方拒绝", &scriptedModel{reply: func(string, string) (string, error) {
			return "", agentErrors.New(agentErrors.KindRejected, "anthropic: request refused")
		}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sessions := session.NewMemoryStore()
			m := newMemory(t, Config{Model: c.model, Sessions: sessions, JobAttempts: 3})
			ns := []string{"u"}
			ctx := WithNamespace(context.Background(), ns...)
			turn, err := m.Turn(ctx)
			require.NoError(t, err)
			from, to := appendTurn(t, sessions, "s", false, llm.UserMessage("我喜欢咖啡"), llm.Message{Role: "assistant", Content: "好的"})
			require.NoError(t, m.Enqueue(ctx, Job{Key: "k", Namespace: ns, Session: "s", From: from, To: to, Scope: turn.Scope, TurnSeq: turn.Seq}))

			_, err = m.ProcessPending(ctx)
			require.NoError(t, err)
			got, ok, err := m.Job(ctx, "k")
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, JobFailed, got.Status)
			require.Equal(t, 1, got.Attempts)
			require.Len(t, c.model.calls, 1, "拒答不触发 JSON 重写，也不重试")

			_, err = m.ProcessPending(ctx)
			require.NoError(t, err)
			require.Len(t, c.model.calls, 1, "failed 的任务不再处理")
			requireQueueEmpty(t, m)
		})
	}
}
