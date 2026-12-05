package durable

import (
	"context"
	"fmt"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
)

// WaitToken identifies an external resume signal and fixes the Go type T of
// the value delivered when resuming. Because its underlying type is string, it
// can be constructed with domain helper functions and passed directly across
// boundaries without reflection boilerplate.
type WaitToken[T any] string

// Await pauses the current resumable durable execution and waits for a typed
// value matching token. Both info and the resumed value are JSON-encoded; if
// decoding into T or validate fails, the operation stays waiting with the
// rejection recorded.
func Await[T any](ctx context.Context, token WaitToken[T], info any, validate func(T) error) (T, error) {
	var zero T
	if token == "" {
		return zero, agentErrors.Newf(agentErrors.KindInvalidInput, "WaitToken 不能为空")
	}
	rawInfo, err := marshalInput(info)
	if err != nil {
		return zero, fmt.Errorf("durable.Await 编码 info 失败: %w", err)
	}
	var rawValidate func(json.RawMessage) error
	if validate != nil {
		rawValidate = func(data json.RawMessage) error {
			var val T
			if uerr := json.Unmarshal(data, &val); uerr != nil {
				return fmt.Errorf("恢复值格式不匹配: %w", uerr)
			}
			return validate(val)
		}
	} else if _, isRaw := any(zero).(json.RawMessage); !isRaw {
		rawValidate = func(data json.RawMessage) error {
			var val T
			if uerr := json.Unmarshal(data, &val); uerr != nil {
				return fmt.Errorf("恢复值格式不匹配: %w", uerr)
			}
			return nil
		}
	}
	raw, err := awaitInput(ctx, string(token), rawInfo, rawValidate)
	if err != nil {
		return zero, err
	}
	if _, isRaw := any(zero).(json.RawMessage); isRaw {
		return any(raw).(T), nil
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		return zero, fmt.Errorf("durable.Await 解码恢复值失败: %w", err)
	}
	return out, nil
}

// WithResumeValue encodes value as JSON and attaches it to ctx for the waiting
// operation identified by parentKey and token.
func WithResumeValue[T any](ctx context.Context, parentKey string, token WaitToken[T], value T) (context.Context, error) {
	if parentKey == "" || token == "" {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "parentKey 与 WaitToken 均不能为空")
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("durable.WithResumeValue 编码失败: %w", err)
	}
	return WithResume(ctx, ChildKey(parentKey, interruptPrefix+string(token)), string(data)), nil
}

// StepOption customizes the OperationPolicy of a Run step.
type StepOption func(*OperationPolicy)

// WithStepPolicy overrides the OperationPolicy for a single durable step.
func WithStepPolicy(p OperationPolicy) StepOption {
	return func(dst *OperationPolicy) { *dst = p }
}

// Run provides a low-boilerplate, code-first wrapper over durable.Do for
// writing typed multi-step durable flows in plain Go.
type Run struct {
	ctx context.Context
}

// NewRun creates a Run bound to ctx (which should carry a durable execution key
// and journal store).
func NewRun(ctx context.Context) *Run {
	return &Run{ctx: ctx}
}

// Context returns the underlying context bound to r.
func (r *Run) Context() context.Context {
	return r.ctx
}

// Do executes a side-effect-only durable step with no typed return value.
func (r *Run) Do(id string, input any, fn func(context.Context) error, opts ...StepOption) error {
	_, err := Call(r, id, input, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, fn(ctx)
	}, opts...)
	return err
}

// Call executes a typed durable step backed by durable.Do, automatically
// handling JSON serialization of input intent and the return value T.
func Call[T any](r *Run, id string, input any, fn func(context.Context) (T, error), opts ...StepOption) (T, error) {
	var zero T
	if r == nil || r.ctx == nil {
		return zero, agentErrors.Newf(agentErrors.KindInvalidInput, "durable.Run 尚未初始化（请通过 durable.NewRun(ctx) 创建）")
	}
	rawInput, err := marshalInput(input)
	if err != nil {
		return zero, fmt.Errorf("durable.Step %q 编码输入意图失败: %w", id, err)
	}
	policy := OperationPolicy{MaxAttempts: 1}
	for _, opt := range opts {
		if opt != nil {
			opt(&policy)
		}
	}
	record, err := Do(r.ctx, id, rawInput, policy, func(ctx context.Context) (json.RawMessage, error) {
		val, ferr := fn(ctx)
		if ferr != nil {
			return nil, ferr
		}
		data, merr := json.Marshal(val)
		if merr != nil {
			return nil, fmt.Errorf("durable.Step %q 编码输出失败: %w", id, merr)
		}
		return data, nil
	})
	if err != nil {
		return zero, err
	}
	var out T
	if len(record.Value) > 0 {
		if err := json.Unmarshal(record.Value, &out); err != nil {
			return zero, fmt.Errorf("durable.Step %q 解码输出失败: %w", id, err)
		}
	}
	return out, nil
}

func marshalInput(v any) (json.RawMessage, error) {
	if v == nil {
		return json.RawMessage(`null`), nil
	}
	if raw, ok := v.(json.RawMessage); ok {
		return raw, nil
	}
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(data), nil
}
