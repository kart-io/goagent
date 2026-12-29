package observe

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/logging"
	"github.com/kart-io/goagent/core/usage"
)

func textLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{
		Level: slog.LevelDebug,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	}))
}

func TestLogObserverLevels(t *testing.T) {
	for _, tc := range []struct {
		event Event
		level string
	}{
		{Event{Type: "model_start"}, "DEBUG"},
		{Event{Type: "model_end"}, "INFO"},
		{Event{Type: "tool_replayed"}, "INFO"},
		{Event{Type: "agent_waiting", ErrorKind: "waiting"}, "INFO"},
		{Event{Type: "model_error", ErrorKind: "execution"}, "ERROR"},
		{Event{Type: "node_error", ErrorKind: "panic"}, "ERROR"},
		{Event{Type: "model_error", ErrorKind: "canceled"}, "WARN"},
		{Event{Type: "model_cache_read_error"}, "WARN"},
		{Event{Type: "model_retry_start"}, "WARN"},
		{Event{Type: "model_usage"}, "DEBUG"},
		{Event{Type: "model_cache_hit"}, "DEBUG"},
	} {
		t.Run(tc.event.Type+"/"+tc.event.ErrorKind, func(t *testing.T) {
			var buf bytes.Buffer
			NewLogObserver(textLogger(&buf)).Observe(context.Background(), tc.event)
			require.Equal(t, "level="+tc.level+" msg="+tc.event.Type+orEmpty(tc.event.ErrorKind)+"\n", buf.String())
		})
	}
}

func orEmpty(kind string) string {
	if kind == "" {
		return ""
	}
	return " error_kind=" + kind
}

// 生命周期经 AddObserver 同时投递给既有观察者与日志；日志只含事件元数据，不含原始错误文本。
func TestLogObserverRecordsLifecycleWithoutRawError(t *testing.T) {
	var buf bytes.Buffer
	sink := &collector{}
	ctx := AddObserver(WithObserver(context.Background(), sink), NewLogObserver(textLogger(&buf)))
	ctx = WithRunID(ctx, "run-1")
	ctx = usage.WithInvocation(ctx, usage.Invocation{Owner: usage.Owner{RunID: "run-1", AgentID: "客服"}})
	_, end := Start(ctx, Event{Type: "model", Path: "turn", OperationKey: "op"})
	end(errors.New("secret-provider-error"), false)

	require.Len(t, sink.events, 2)
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	require.Len(t, lines, 2)
	require.True(t, strings.HasPrefix(lines[0], "level=DEBUG msg=model_start run_id=run-1 path=turn operation_key=op agent_id=客服"), lines[0])
	require.True(t, strings.HasPrefix(lines[1], "level=ERROR msg=model_error run_id=run-1 path=turn operation_key=op duration="), lines[1])
	require.Contains(t, lines[1], "error_kind=execution")
	require.NotContains(t, buf.String(), "secret")
}

func TestLogObserverWritesUsage(t *testing.T) {
	var buf bytes.Buffer
	ev := &usage.ModelEvidence{Provider: "deepseek", Model: "chat", Attempt: 1}
	ev.Tokens.PromptTokens, ev.Tokens.CompletionTokens, ev.Tokens.TotalTokens = 10, 5, 15
	ev.KnownFields = usage.BasicFields | usage.Cached
	NewLogObserver(textLogger(&buf)).Observe(context.Background(), Event{Type: "model_usage", Usage: ev})
	require.Equal(t, "level=DEBUG msg=model_usage usage.provider=deepseek usage.model=chat usage.attempt=1 usage.prompt_tokens=10 usage.completion_tokens=5 usage.total_tokens=15 usage.cached_tokens=0\n", buf.String())

	buf.Reset()
	NewLogObserver(textLogger(&buf)).Observe(context.Background(), Event{Type: "model_attempt_start", Usage: &usage.ModelEvidence{Provider: "deepseek", Model: "chat", Attempt: 1}})
	require.Equal(t, "level=DEBUG msg=model_attempt_start usage.provider=deepseek usage.model=chat usage.attempt=1\n", buf.String(), "未上报的用量不能记成 0")
}

func TestLogObserverWritesHostConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		confirmed bool
		want      string
	}{
		{"宿主确认", true, "level=INFO msg=tool_end host_confirmed=true\n"},
		{"未确认时省略字段", false, "level=INFO msg=tool_end\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			NewLogObserver(textLogger(&buf)).Observe(context.Background(), Event{Type: "tool_end", HostConfirmed: tc.confirmed})
			require.Equal(t, tc.want, buf.String())
		})
	}
}

func TestAddObserverIsolatesPanics(t *testing.T) {
	sink := &collector{}
	ctx := AddObserver(WithObserver(context.Background(), panicObserver{}), sink)
	Emit(ctx, Event{Type: "model_usage"})
	require.Len(t, sink.events, 1)

	only := &collector{}
	Emit(AddObserver(context.Background(), only), Event{Type: "model_usage"})
	require.Len(t, only.events, 1)
}

// 事件不是在某个调用点产生的：处理器开启 AddSource 时也不能把本观察者记成来源。
func TestLogObserverRecordsNoSource(t *testing.T) {
	for _, tc := range []struct {
		name   string
		logger func(*bytes.Buffer) logging.Logger
	}{
		{"slog.Logger", func(buf *bytes.Buffer) logging.Logger {
			return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{AddSource: true}))
		}},
		{"logging.Default", func(buf *bytes.Buffer) logging.Logger {
			prev := slog.Default()
			t.Cleanup(func() { slog.SetDefault(prev) })
			slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{AddSource: true})))
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			NewLogObserver(tc.logger(&buf)).Observe(context.Background(), Event{Type: "model_error", ErrorKind: "execution"})
			require.Contains(t, buf.String(), "level=ERROR msg=model_error error_kind=execution")
			require.NotContains(t, buf.String(), "source=")
		})
	}
}

type recordingLogger struct{ calls []string }

func (r *recordingLogger) rec(level, msg string, args []any) {
	keys := []string{}
	for _, a := range args {
		if attr, ok := a.(slog.Attr); ok {
			keys = append(keys, attr.Key)
		}
	}
	r.calls = append(r.calls, fmt.Sprint(level, " ", msg, " ", keys))
}

func (r *recordingLogger) DebugContext(_ context.Context, msg string, a ...any) {
	r.rec("DEBUG", msg, a)
}

func (r *recordingLogger) InfoContext(_ context.Context, msg string, a ...any) { r.rec("INFO", msg, a) }

func (r *recordingLogger) WarnContext(_ context.Context, msg string, a ...any) { r.rec("WARN", msg, a) }

func (r *recordingLogger) ErrorContext(_ context.Context, msg string, a ...any) {
	r.rec("ERROR", msg, a)
}

// 日志器不暴露处理器时按事件级别走对应方法；处理器未启用该级别时不写记录。
func TestLogObserverLoggerShapes(t *testing.T) {
	t.Run("无处理器的日志器按级别分派", func(t *testing.T) {
		rec := &recordingLogger{}
		obs := NewLogObserver(rec)
		obs.Observe(context.Background(), Event{Type: "model_start"})
		obs.Observe(context.Background(), Event{Type: "model_end", RunID: "r1"})
		obs.Observe(context.Background(), Event{Type: "model_error", ErrorKind: "canceled"})
		obs.Observe(context.Background(), Event{Type: "model_error", ErrorKind: "execution"})
		require.Equal(t, []string{"DEBUG model_start []", "INFO model_end [run_id]", "WARN model_error [error_kind]", "ERROR model_error [error_kind]"}, rec.calls)
	})
	t.Run("处理器未启用级别时丢弃", func(t *testing.T) {
		var buf bytes.Buffer
		l := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
		obs := NewLogObserver(l)
		obs.Observe(context.Background(), Event{Type: "model_start"})
		obs.Observe(context.Background(), Event{Type: "model_end"})
		require.Empty(t, buf.String())
		obs.Observe(context.Background(), Event{Type: "model_error", ErrorKind: "execution"})
		require.Contains(t, buf.String(), "level=ERROR msg=model_error")
	})
}

func TestLogObserverWritesGovernanceAndTraceMetadata(t *testing.T) {
	var buf bytes.Buffer
	NewLogObserver(textLogger(&buf)).Observe(context.Background(), Event{
		Type:         "tool_waiting",
		ErrorKind:    ErrorKindWaiting,
		ParentSpanID: "pspan-1",
		IntentID:     "intent-1",
		ApprovalID:   "appr-1",
		OutcomeKey:   "order-42",
	})
	got := buf.String()
	require.Contains(t, got, "parent_span_id=pspan-1")
	require.Contains(t, got, "intent_id=intent-1")
	require.Contains(t, got, "approval_id=appr-1")
	require.Contains(t, got, "outcome_key=order-42")
}

func TestAddLogObserverDeduplicatesAndSurvivesWithObserverOverride(t *testing.T) {
	t.Run("已通过 WithObserver 绑定 NewLogObserver 时不重复附加", func(t *testing.T) {
		var first, second bytes.Buffer
		ctx := WithObserver(context.Background(), NewLogObserver(textLogger(&first)))
		ctx = AddLogObserver(ctx, textLogger(&second))
		Emit(ctx, Event{Type: "model_usage"})
		require.Equal(t, 1, strings.Count(first.String(), "msg=model_usage"))
		require.Empty(t, second.String())
	})

	t.Run("外层 AddLogObserver 被 WithObserver 覆盖后内层 AddLogObserver 仍能生效", func(t *testing.T) {
		var outer, inner bytes.Buffer
		sink := &collector{}
		ctx := AddLogObserver(context.Background(), textLogger(&outer))
		ctx = WithObserver(ctx, sink)
		ctx = AddLogObserver(ctx, textLogger(&inner))
		Emit(ctx, Event{Type: "model_usage"})
		require.Len(t, sink.events, 1)
		require.Empty(t, outer.String())
		require.Equal(t, 1, strings.Count(inner.String(), "msg=model_usage"))
	})

	t.Run("经 AsyncObserver 包装的 NewLogObserver 不重复附加", func(t *testing.T) {
		var asyncBuf, second bytes.Buffer
		asyncObs, err := NewAsyncObserver(NewLogObserver(textLogger(&asyncBuf)), 4, 1)
		require.NoError(t, err)
		ctx := WithObserver(context.Background(), asyncObs)
		ctx = AddLogObserver(ctx, textLogger(&second))
		Emit(ctx, Event{Type: "model_usage"})
		require.NoError(t, asyncObs.Close(context.Background()))
		require.Equal(t, 1, strings.Count(asyncBuf.String(), "msg=model_usage"))
		require.Empty(t, second.String())
	})
}
