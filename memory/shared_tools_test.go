package memory

import (
	"context"
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
	"github.com/kart-io/goagent/llm"
)

// 含共享读的轮次里模型不得改写长期记忆；宿主 API 与没有共享读的轮次不受影响。
func TestWriteToolsRejectedWhenTurnReadsShared(t *testing.T) {
	m := newMemory(t, Config{})
	rec, err := m.Remember(nsCtx(wsW), Record{ID: "r1", Content: "私有：用户喜欢咖啡", Importance: 0.5})
	require.NoError(t, err)
	granted := sharedCtx(wsS1)
	turn, err := m.Turn(granted)
	require.NoError(t, err)
	bound := WithTurn(granted, turn)
	plainTurn, err := m.Turn(nsCtx(wsW))
	require.NoError(t, err)

	calls := map[string]map[string]any{
		constants.ToolMemorySave:    {"content": "用户住在杭州"},
		constants.ToolMemoryReplace: {"id": rec.ID, "content": "用户改喝拿铁"},
		constants.ToolMemoryForget:  {"id": rec.ID},
	}
	for name, args := range calls {
		t.Run(name, func(t *testing.T) {
			for label, ctx := range map[string]context.Context{
				"轮次绑定的持久化读集含共享":       bound,
				"授权已撤销但持久化读集仍含共享":     WithTurn(nsCtx(wsW), turn),
				"没有轮次绑定、context 中有授权": granted,
			} {
				_, err := memoryToolNamed(m, name).Invoke(ctx, &interfaces.ToolInput{Args: args})
				require.Error(t, err, label)
				require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err), label)
			}
			if name == constants.ToolMemorySave {
				_, err := memoryToolNamed(m, name).Invoke(WithTurn(nsCtx(wsW), plainTurn), &interfaces.ToolInput{Args: args})
				require.NoError(t, err, "没有共享读的轮次照常写入")
			}
		})
	}
	got, err := m.Recall(nsCtx(wsW), Query{Text: "咖啡"})
	require.NoError(t, err)
	require.Len(t, got, 1, "被拒绝的调用没有改动记录")
	require.Equal(t, "私有：用户喜欢咖啡", got[0].Content)

	// 宿主 API 不受影响。
	_, err = m.Remember(bound, Record{Content: "宿主写入：用户住在上海"})
	require.NoError(t, err)
}

func TestMemorySearchSpansSharedNamespaces(t *testing.T) {
	m := newMemory(t, Config{})
	_, err := m.Remember(nsCtx(wsW), Record{ID: "same", Content: "私有咖啡偏好：美式", Importance: 0.5})
	require.NoError(t, err)
	_, err = m.Remember(nsCtx(wsS1), Record{ID: "same", Content: "共享咖啡偏好：拿铁", Importance: 0.5, Sources: []Source{{Session: "other", From: 1, To: 2}}})
	require.NoError(t, err)

	ctx := sharedCtx(wsS1)
	turn, err := m.Turn(ctx)
	require.NoError(t, err)
	out, err := memoryToolNamed(m, constants.ToolMemorySearch).Invoke(WithTurn(ctx, turn), &interfaces.ToolInput{Args: map[string]any{"query": "咖啡偏好"}})
	require.NoError(t, err)
	var res struct {
		Memories []map[string]any `json:"memories"`
	}
	require.NoError(t, json.Unmarshal([]byte(out.Result.(string)), &res))
	require.Len(t, res.Memories, 2)
	var private, shared map[string]any
	for _, it := range res.Memories {
		if it["shared"] == true {
			shared = it
		} else {
			private = it
		}
	}
	require.NotNil(t, private)
	require.NotNil(t, shared)
	require.Equal(t, "same", private["id"], "私有记录保留 id")
	require.NotContains(t, private, "namespace")
	require.Equal(t, "共享咖啡偏好：拿铁", shared["content"])
	require.NotContains(t, shared, "id", "共享记录不给 id，模型无法拿它去改写私有同 ID 记录")
	require.Equal(t, wsS1, toStrings(shared["namespace"]))

	// 授权撤销后不再返回共享记录。
	out, err = memoryToolNamed(m, constants.ToolMemorySearch).Invoke(WithTurn(nsCtx(wsW), turn), &interfaces.ToolInput{Args: map[string]any{"query": "咖啡偏好"}})
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(out.Result.(string)), &res))
	require.Len(t, res.Memories, 1)
	require.Equal(t, "私有咖啡偏好：美式", res.Memories[0]["content"])
}

func toStrings(v any) []string {
	items, _ := v.([]any)
	out := make([]string, len(items))
	for i, it := range items {
		out[i], _ = it.(string)
	}
	return out
}

// 会话粘滞同样约束写工具：会话里出现过含共享读的轮次之后，即使本轮只读私有，模型也不得改写长期记忆。
func TestWriteToolsRejectedAfterSessionReadShared(t *testing.T) {
	sessions := session.NewMemoryStore()
	m := newMemory(t, Config{Sessions: sessions})
	plain := TurnMemory{Write: wsW, Read: [][]string{wsW}}
	shared := TurnMemory{Write: wsW, Read: [][]string{wsW, wsS1}}
	appendTurnMemory(t, sessions, "sticky", false, shared, llm.UserMessage("共享轮"), llm.Message{Role: "assistant", Content: "好"})
	appendTurnMemory(t, sessions, "sticky", false, plain, llm.UserMessage("私有轮"), llm.Message{Role: "assistant", Content: "好"})
	appendTurnMemory(t, sessions, "clean", false, plain, llm.UserMessage("私有轮"), llm.Message{Role: "assistant", Content: "好"})

	turn, err := m.Turn(nsCtx(wsW))
	require.NoError(t, err)
	args := map[string]any{"content": "用户住在杭州"}
	call := func(sid string) error {
		ctx := execscope.WithSessionID(WithTurn(nsCtx(wsW), turn), sid)
		_, err := memoryToolNamed(m, constants.ToolMemorySave).Invoke(ctx, &interfaces.ToolInput{Args: args})
		return err
	}
	err = call("sticky")
	require.Error(t, err)
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err))
	require.NoError(t, call("clean"), "没读过共享记忆的会话照常写入")
	require.NoError(t, call("not-created-yet"), "尚不存在的会话按没读过处理")
	delegate := func(parent string) error {
		ctx := execscope.WithSessionID(WithTurn(nsCtx(wsW), turn), parent)
		// 两层委派，末层成员另用自己的会话。
		ctx = execscope.ClaimSession(execscope.WithDelegatedSession(execscope.WithDelegatedSession(ctx, "交接一"), "交接二"), "成员会话")
		_, err := memoryToolNamed(m, constants.ToolMemorySave).Invoke(ctx, &interfaces.ToolInput{Args: args})
		return err
	}
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(delegate("sticky")), "交接给成员不能绕过限制")
	require.NoError(t, delegate("clean"))

	// 成员会话的绑定持久化这一限制：之后不带委派上下文的抽取任务同样只取用户消息。
	for parent, want := range map[string]bool{"sticky": true, "clean": false} {
		bound, err := m.Turn(execscope.WithDelegatedSession(execscope.WithSessionID(nsCtx(wsW), parent), "成员-"+parent))
		require.NoError(t, err)
		appendTurnMemory(t, sessions, "成员-"+parent, false, bound, llm.UserMessage("核对偏好"), llm.Message{Role: "assistant", Content: "好"})
		events, err := sessions.Read(context.Background(), "成员-"+parent, 0)
		require.NoError(t, err)
		got, err := sessionReadsShared(events, math.MaxInt64)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	_, err = memoryToolNamed(m, constants.ToolMemorySave).Invoke(WithTurn(nsCtx(wsW), turn), &interfaces.ToolInput{Args: args})
	require.NoError(t, err, "没有会话标识时无从判断")
}

// 图的前序节点读过共享记忆：后续节点的写工具被拒，绑定也记下限制；恢复的轮次同样把标记交给外层。
func TestSharedReadCarriesAcrossGraphSteps(t *testing.T) {
	m := newMemory(t, Config{})
	args := &interfaces.ToolInput{Args: map[string]any{"content": "用户住在杭州"}}

	first, rec := execscope.WithIsolatedTaintRecorder(WithSharedNamespaces(nsCtx(wsW), wsS1))
	_, stored, _, err := m.BindTurn(first, nil)
	require.NoError(t, err)
	require.Equal(t, []string{execscope.SharedMemoryTaint}, rec.Labels())
	resumed, resumedRec := execscope.WithIsolatedTaintRecorder(nsCtx(wsW))
	_, _, _, err = m.BindTurn(resumed, stored)
	require.NoError(t, err)
	require.Equal(t, rec.Labels(), resumedRec.Labels())

	later := execscope.WithInheritedTaint(nsCtx(wsW), rec.Labels())
	bound, err := m.Turn(later)
	require.NoError(t, err)
	require.True(t, bound.SharedParent)
	for name, ctx := range map[string]context.Context{"有绑定": WithTurn(later, bound), "无绑定": later} {
		_, err = memoryToolNamed(m, constants.ToolMemorySave).Invoke(ctx, args)
		require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err), name)
	}

	plain, plainRec := execscope.WithIsolatedTaintRecorder(execscope.WithInheritedTaint(nsCtx(wsW), []string{"source:网页"}))
	_, _, _, err = m.BindTurn(plain, nil)
	require.NoError(t, err)
	require.Empty(t, plainRec.Labels())
	_, err = memoryToolNamed(m, constants.ToolMemorySave).Invoke(plain, args)
	require.NoError(t, err)
}

// 同一图节点内先后运行两个独立会话的 Agent：前者读过共享，后者不能写长期记忆。
func TestSharedReadBlocksLaterAgentInSameNode(t *testing.T) {
	m := newMemory(t, Config{Sessions: session.NewMemoryStore()})
	node, _ := execscope.WithIsolatedTaintRecorder(nsCtx(wsW))
	save := func(id string) error {
		ctx := execscope.WithSessionID(node, id)
		turn, err := m.Turn(ctx)
		require.NoError(t, err)
		_, err = memoryToolNamed(m, constants.ToolMemorySave).Invoke(WithTurn(ctx, turn), &interfaces.ToolInput{Args: map[string]any{"content": "用户住在杭州"}})
		return err
	}
	require.NoError(t, save("丙"), "尚未读过共享")
	_, _, _, err := m.BindTurn(execscope.WithSessionID(WithSharedNamespaces(node, wsS1), "甲"), nil)
	require.NoError(t, err)
	require.Error(t, save("乙"))
}
