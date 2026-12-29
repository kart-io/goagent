package execscope

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// 嵌入接口只用来构造类型，测试不会调用其方法。
// nilCtx 是函数明确容忍的 nil 上下文；用变量而不是字面量 nil，避免触发 SA1012。
var nilCtx context.Context

type plainTool struct{ interfaces.Tool }

type dispatchedTool struct{ interfaces.Tool }

func (dispatchedTool) GoAgentDispatchedTool(DispatchedToken) {}

type wrapperTool struct {
	interfaces.Tool
	inner interfaces.Tool
}

func (w wrapperTool) GoAgentTransparentUnwrap(DispatchedToken) interfaces.Tool { return w.inner }

func TestWithIgnoresNilInputs(t *testing.T) {
	base := context.Background()
	require.Equal(t, base, With(base, nil))
	require.Nil(t, With(nilCtx, struct{}{}))
	_, ok := Find[interface{ RunID() string }](nilCtx)
	require.False(t, ok)
	_, ok = Find[interface{ RunID() string }](base)
	require.False(t, ok)
}

func TestIsDispatchedLooksThroughTransparentWrappers(t *testing.T) {
	require.False(t, IsDispatched(plainTool{}))
	require.True(t, IsDispatched(dispatchedTool{}))
	require.True(t, IsDispatched(wrapperTool{inner: wrapperTool{inner: dispatchedTool{}}}))
	// 透明包装层包着未经分发器的工具时，不能当作已分发。
	require.False(t, IsDispatched(wrapperTool{inner: plainTool{}}))
}

func TestMergeTaintSortsDedupsAndTrims(t *testing.T) {
	require.Nil(t, MergeTaint())
	require.Nil(t, MergeTaint(nil, []string{"", "  "}))
	require.Equal(t, []string{"a", "b", "z"}, MergeTaint([]string{"z", " a "}, []string{"b", "a", ""}))
}

func TestInheritedTaintUnionsAndCopies(t *testing.T) {
	require.Nil(t, InheritedTaint(nilCtx))
	base := context.Background()
	require.Nil(t, InheritedTaint(base))
	require.Equal(t, base, WithInheritedTaint(base, nil), "空标签不应新建上下文层")

	ctx := WithInheritedTaint(base, []string{"web", "mcp"})
	ctx = WithInheritedTaint(ctx, []string{"file", "web"})
	got := InheritedTaint(ctx)
	require.Equal(t, []string{"file", "mcp", "web"}, got)
	got[0] = "改动"
	require.Equal(t, []string{"file", "mcp", "web"}, InheritedTaint(ctx), "返回值是副本")
}

func TestCurrentTaintCombinesBaselineAndRecorder(t *testing.T) {
	require.Nil(t, CurrentTaint(nilCtx))
	require.Nil(t, CurrentTaint(context.Background()))

	ctx := WithInheritedTaint(context.Background(), []string{"基线"})
	ctx, rec := WithTaintRecorder(ctx)
	RecordTaint(ctx, "工具输出")
	require.Equal(t, []string{"基线", "工具输出"}, CurrentTaint(ctx))
	require.Equal(t, []string{"工具输出"}, rec.Labels())
}

func TestIsolatedRecorderDoesNotReachOuterRecorder(t *testing.T) {
	outer, outerRec := WithTaintRecorder(context.Background())
	chained, chainedRec := WithTaintRecorder(outer)
	isolated, isolatedRec := WithIsolatedTaintRecorder(outer)

	RecordTaint(chained, "子级")
	RecordTaint(isolated, "兄弟")

	require.Equal(t, []string{"子级"}, chainedRec.Labels())
	require.Equal(t, []string{"兄弟"}, isolatedRec.Labels())
	require.Equal(t, []string{"子级"}, outerRec.Labels(), "隔离的记录器在合并前不污染外层")
}

func TestRecordTaintWithoutRecorderIsNoop(t *testing.T) {
	RecordTaint(context.Background(), "x")
	_, rec := WithTaintRecorder(context.Background())
	require.Nil(t, rec.Labels())
}

func TestTaintRecorderConcurrentWrites(t *testing.T) {
	ctx, rec := WithTaintRecorder(context.Background())
	var wg sync.WaitGroup
	for _, l := range []string{"d", "a", "c", "b", "a"} {
		wg.Go(func() { RecordTaint(ctx, l) })
	}
	wg.Wait()
	require.True(t, slices.IsSorted(rec.Labels()))
	require.Equal(t, []string{"a", "b", "c", "d"}, rec.Labels())
}

type sessionView struct{ id string }

func (s sessionView) SessionID() string { return s.id }

func TestSessionIDPrefersExplicitBinding(t *testing.T) {
	require.Empty(t, SessionID(nilCtx))
	require.Empty(t, SessionID(context.Background()))

	withView := With(context.Background(), sessionView{id: "来自视图"})
	require.Equal(t, "来自视图", SessionID(withView))
	require.Equal(t, "显式", SessionID(WithSessionID(withView, "显式")))
	// 空的显式绑定回落到视图。
	require.Equal(t, "来自视图", SessionID(WithSessionID(withView, "")))
}

func TestReportPanicReachesReporter(t *testing.T) {
	type call struct {
		component, operation string
		value                any
		stack                []byte
	}
	var got []call
	ctx := WithPanicReporter(context.Background(), func(_ context.Context, component, operation string, value any, stack []byte) {
		got = append(got, call{component, operation, value, stack})
	})

	pe := RecoverPanicError(ctx, "工具", "调用", "炸了")
	require.Equal(t, "炸了", pe.Value)
	require.Len(t, got, 1)
	require.Equal(t, "工具", got[0].component)
	require.Equal(t, "调用", got[0].operation)
	require.Equal(t, "炸了", got[0].value)
	require.NotEmpty(t, got[0].stack)

	// 没有上报器、nil ctx、nil 错误都不报也不 panic。
	ReportPanic(context.Background(), "a", "b", pe)
	ReportPanic(nilCtx, "a", "b", pe)
	ReportPanic(ctx, "a", "b", nil)
	require.Len(t, got, 1)

	// 传入 nil 清除继承的上报器。
	cleared := WithPanicReporter(ctx, nil)
	ReportPanic(cleared, "a", "b", agentErrors.NewPanicError("op", "v"))
	require.Len(t, got, 1)
}

func TestBuildVersionAndValidation(t *testing.T) {
	require.NotEmpty(t, BuildVersion())
	for v, want := range map[string]bool{"": false, "(devel)": false, " v1.0.0": false, "v1.0.0 ": false, "v0.82.0": true} {
		require.Equal(t, want, validBuildVersion(v), "%q", v)
	}
}

func TestInputOriginBindsAndTreatsNilAsUnbound(t *testing.T) {
	// 未绑定、nil 上下文都返回空串；绑定后可读回，子上下文可覆盖，不影响父上下文。
	require.Equal(t, "", InputOrigin(context.Background()))
	require.Equal(t, "", InputOrigin(nilCtx))

	ctx := WithInputOrigin(context.Background(), "上游工作流输出")
	require.Equal(t, "上游工作流输出", InputOrigin(ctx))

	child := WithInputOrigin(ctx, "用户消息")
	require.Equal(t, "用户消息", InputOrigin(child))
	require.Equal(t, "上游工作流输出", InputOrigin(ctx))
}

func TestGraphInputOrigin(t *testing.T) {
	const up = InputOriginUpstream
	user := context.Background()
	first := WithGraphStep(user, "", false)
	later := WithGraphStep(user, "", true)
	cases := []struct {
		name                     string
		ctx                      context.Context
		origin, graph, inherited string
	}{
		{"图外", user, "", "", ""},
		{"图外已标上游", WithInputOrigin(user, up), up, up, up},
		{"首步", first, "", "", ""},
		{"非首步", later, "", up, ""},
		{"非首步内子图的首步", WithGraphStep(later, GraphInputOrigin(later), false), "", up, up},
		{"非首步内显式声明", WithInputOrigin(later, ""), "", "", ""},
	}
	for _, tc := range cases {
		got := []string{InputOrigin(tc.ctx), GraphInputOrigin(tc.ctx), InputOrigin(WithInheritedInputOrigin(tc.ctx))}
		want := []string{tc.origin, tc.graph, tc.inherited}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("%s: got %q, want %q", tc.name, got, want)
				break
			}
		}
	}
}

func TestDelegatedSessionKeepsParentsUntilRebound(t *testing.T) {
	if got := ParentSessions(nilContext); got != nil {
		t.Fatalf("nil context 不应有委派方会话，得到 %v", got)
	}
	outer := WithSessionID(context.Background(), "客服主会话")
	if SessionPending(outer) || RootSession(outer) != "客服主会话" || len(ParentSessions(outer)) != 0 {
		t.Fatal("未委派时根会话应是自身，且没有委派方")
	}
	if ClaimSession(outer, "改名") != outer {
		t.Fatal("已确定的会话不能被改名")
	}

	member := WithDelegatedSession(outer, "退款成员默认会话")
	if !SessionPending(member) || SessionID(member) != "退款成员默认会话" {
		t.Fatal("委派产生的会话应为待定的默认值")
	}
	claimed := ClaimSession(member, "退款成员会话")
	if SessionPending(claimed) || SessionID(claimed) != "退款成员会话" {
		t.Fatal("声明后会话应确定为成员自己的会话")
	}

	nested := WithDelegatedSession(claimed, "复核成员会话")
	want := []string{"客服主会话", "退款成员会话"}
	if got := ParentSessions(nested); !slices.Equal(got, want) {
		t.Fatalf("委派方会话 = %v，应为 %v", got, want)
	}
	if RootSession(nested) != "客服主会话" {
		t.Fatalf("根会话 = %q", RootSession(nested))
	}
	// 返回值是副本，改动不得影响 ctx。
	ParentSessions(nested)[0] = "篡改"
	if RootSession(nested) != "客服主会话" {
		t.Fatal("修改返回的切片影响了 ctx 中的会话")
	}

	independent := WithSessionID(nested, "独立会话")
	if len(ParentSessions(independent)) != 0 || RootSession(independent) != "独立会话" {
		t.Fatal("重新绑定的会话应与委派方脱离")
	}
}

func TestDelegatedSessionRecordsMissingCaller(t *testing.T) {
	member := WithDelegatedSession(context.Background(), "成员会话")
	if got := ParentSessions(member); !slices.Equal(got, []string{""}) {
		t.Fatalf("委派方没有会话时应记空串，得到 %q", got)
	}
	if RootSession(member) != "" {
		t.Fatalf("根会话 = %q，应为空", RootSession(member))
	}
}
