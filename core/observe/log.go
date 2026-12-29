package observe

import (
	"context"
	"log/slog"
	"strings"

	"github.com/kart-io/goagent/core/logging"
	"github.com/kart-io/goagent/core/usage"
	"github.com/kart-io/goagent/internal/execscope"
)

// NewLogObserver returns an Observer that writes every event to l as one
// structured record whose message is the event type. Loggers that expose an
// slog.Handler get the event's At as the record time. Events carry no raw
// inputs, outputs or provider error text, so neither do the records.
//
// Levels: failed executions (error kind "execution" or "panic") are Error;
// other failures, cancellations and model retries are Warn; finished,
// replayed and waiting lifecycles are Info; starts and standalone events
// such as usage and cache hits are Debug. A nil l writes through
// logging.Default().
func NewLogObserver(l logging.Logger) Observer {
	return logObserver{logging.OrDefault(l)}
}

// AddLogObserver binds NewLogObserver(l) to ctx in addition to any existing
// observer, ensuring at most one log observer is attached to the active
// observer chain so nested scopes or agents do not emit duplicate records.
// A nil l or nil ctx is a no-op.
func AddLogObserver(ctx context.Context, l logging.Logger) context.Context {
	if l == nil || ctx == nil || hasLogObserver(observerFrom(ctx)) {
		return ctx
	}
	return AddObserver(ctx, NewLogObserver(l))
}

func hasLogObserver(o Observer) bool {
	switch x := o.(type) {
	case logObserver:
		return true
	case *AsyncObserver:
		return x != nil && hasLogObserver(x.sink)
	case tee:
		return hasLogObserver(x[0]) || hasLogObserver(x[1])
	default:
		return false
	}
}

// AddObserver binds o in addition to the observer already bound to ctx, so
// both receive every event; without one it is the same as WithObserver.
func AddObserver(ctx context.Context, o Observer) context.Context {
	if prev := observerFrom(ctx); prev != nil {
		return WithObserver(ctx, tee{prev, o})
	}
	return WithObserver(ctx, o)
}

type tee [2]Observer

// Observe 逐个投递并各自隔离 panic，前一个观察者出错不影响后一个。
func (t tee) Observe(ctx context.Context, e Event) {
	for _, o := range t {
		func() {
			defer func() { _ = recover() }()
			o.Observe(ctx, cloneEvent(e))
		}()
	}
}

type logObserver struct{ l logging.Logger }

// levelByType 按事件类型或其后缀定级，先查完整类型再查后缀，都不匹配时为 Debug。
var (
	levelByType = map[string]slog.Level{
		"model_retry_start": slog.LevelWarn,
	}
	levelBySuffix = map[string]slog.Level{
		SuffixEnd:      slog.LevelInfo,
		SuffixReplayed: slog.LevelInfo,
		SuffixWaiting:  slog.LevelInfo,
	}
	// errorLevelByKind 是 *_error 事件按 ErrorKind 的定级；未列出的类别（取消、超时、待处理、缓存降级）为 Warn。
	errorLevelByKind = map[string]slog.Level{
		ErrorKindExecution: slog.LevelError,
		ErrorKindPanic:     slog.LevelError,
	}
)

func eventLevel(e Event) slog.Level {
	if lv, ok := levelByType[e.Type]; ok {
		return lv
	}
	if strings.HasSuffix(e.Type, SuffixError) {
		if lv, ok := errorLevelByKind[e.ErrorKind]; ok {
			return lv
		}
		return slog.LevelWarn
	}
	if i := strings.LastIndexByte(e.Type, '_'); i >= 0 {
		if lv, ok := levelBySuffix[e.Type[i:]]; ok {
			return lv
		}
	}
	return slog.LevelDebug
}

var logAt = map[slog.Level]func(logging.Logger, context.Context, string, ...any){
	slog.LevelDebug: logging.Logger.DebugContext,
	slog.LevelInfo:  logging.Logger.InfoContext,
	slog.LevelWarn:  logging.Logger.WarnContext,
	slog.LevelError: logging.Logger.ErrorContext,
}

// handlerLogger 是暴露处理器的日志器，*slog.Logger、内嵌它的 *slogx.Logger 与 logging.Default() 都满足。
type handlerLogger interface{ Handler() slog.Handler }

// Observe 优先直接交给处理器并把 PC 置 0：事件不产生于某个调用点，否则 source/caller 恒为本文件。
func (o logObserver) Observe(ctx context.Context, e Event) {
	level := eventLevel(e)
	h, ok := o.l.(handlerLogger)
	if !ok {
		logAt[level](o.l, ctx, e.Type, eventAttrs(e)...)
		return
	}
	handler := h.Handler()
	if !handler.Enabled(ctx, level) {
		return
	}
	// 异步投递时处理晚于发生，记录事件自身的时间。
	at := e.At
	if at.IsZero() {
		at = execscope.Now(ctx)
	}
	r := slog.NewRecord(at, level, e.Type, 0)
	r.Add(eventAttrs(e)...)
	_ = handler.Handle(ctx, r)
}

// eventAttrs 只输出非零字段，避免每条记录带一串空值。
func eventAttrs(e Event) []any {
	attrs := make([]any, 0, 16)
	add := func(a slog.Attr, set bool) {
		if set {
			attrs = append(attrs, a)
		}
	}
	add(slog.String("run_id", e.RunID), e.RunID != "")
	add(slog.String("session_id", e.SessionID), e.SessionID != "")
	add(slog.String("workflow_id", e.WorkflowID), e.WorkflowID != "")
	add(slog.String("call_id", e.CallID), e.CallID != "")
	add(slog.String("path", e.Path), e.Path != "")
	add(slog.String("operation_key", e.OperationKey), e.OperationKey != "")
	add(slog.Duration("duration", e.Duration), e.Duration > 0)
	add(slog.String("error_kind", e.ErrorKind), e.ErrorKind != "")
	add(slog.Bool("replayed", true), e.Replayed)
	add(slog.Bool("cached", true), e.Cached)
	add(slog.Bool("host_confirmed", true), e.HostConfirmed)
	add(slog.String("policy_id", e.PolicyID), e.PolicyID != "")
	add(slog.String("policy_version", e.PolicyVersion), e.PolicyVersion != "")
	add(slog.Uint64("dropped", e.Dropped), e.Dropped > 0)
	add(slog.String("trace_id", e.TraceID), e.TraceID != "")
	add(slog.String("span_id", e.SpanID), e.SpanID != "")
	add(slog.String("parent_span_id", e.ParentSpanID), e.ParentSpanID != "")
	add(slog.String("intent_id", e.IntentID), e.IntentID != "")
	add(slog.String("approval_id", e.ApprovalID), e.ApprovalID != "")
	add(slog.String("outcome_key", e.OutcomeKey), e.OutcomeKey != "")
	if a := e.Agent; a != nil {
		add(slog.String("agent_id", a.AgentID), a.AgentID != "")
		add(slog.String("agent_call_key", a.AgentCallKey), a.AgentCallKey != "")
	}
	if u := e.Usage; u != nil {
		group := []any{slog.String("provider", u.Provider), slog.String("model", u.Model), slog.Int("attempt", u.Attempt)}
		// 未上报的字段是未知而不是 0，不输出。
		for _, f := range []struct {
			field usage.Fields
			name  string
			n     int
		}{
			{usage.Prompt, "prompt_tokens", u.Tokens.PromptTokens},
			{usage.Completion, "completion_tokens", u.Tokens.CompletionTokens},
			{usage.Total, "total_tokens", u.Tokens.TotalTokens},
			{usage.Cached, "cached_tokens", u.Tokens.CachedTokens},
			{usage.Reasoning, "reasoning_tokens", u.Tokens.ReasoningTokens},
			{usage.ToolUsePrompt, "tool_use_prompt_tokens", u.Tokens.ToolUsePromptTokens},
		} {
			if u.KnownFields&f.field != 0 {
				group = append(group, slog.Int(f.name, f.n))
			}
		}
		attrs = append(attrs, slog.Group("usage", group...))
	}
	return attrs
}
