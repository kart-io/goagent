package errors

import (
	"errors"
	"fmt"
	"log/slog"
	"reflect"
)

// Kinded lets any domain error declare its orthogonal Kind without wrapping
// into *Error.
type Kinded interface {
	error
	ErrorKind() Kind
}

// Fault lets any domain error explicitly classify whether it is a system fault
// (true) or an expected business/control outcome (false).
type Fault interface {
	error
	IsFault() bool
}

// Public lets any domain error supply a safe external/model-facing message
// independent of fmt.Errorf wrapping context and underlying causes.
type Public interface {
	error
	PublicMessage() string
}

// Retryable lets any domain error declare whether retrying the operation is safe.
type Retryable interface {
	error
	Retryable() bool
}

// ModelVisible lets any domain error supply a sanitized message safe to hand
// back to an LLM for argument correction.
type ModelVisible interface {
	error
	ModelArgumentMessage() (string, bool)
}

// Error is a minimal, zero-stack-capture boundary error carrying an orthogonal
// Kind, a safe Message, an optional underlying Err, and optional structured
// slog attributes (emitted via LogValue, never concatenated into Error()).
//
// Each *Error value has unique pointer identity under errors.Is, making it safe
// for both domain sentinels and one-off boundary errors.
type Error struct {
	Kind         Kind
	Message      string
	Err          error
	Attrs        []slog.Attr
	Retry        *bool
	FaultFlag    *bool
	ModelVisible bool
}

// New creates a new *Error with kind and message.
func New(kind Kind, message string) *Error {
	return &Error{Kind: kind, Message: message}
}

// Newf creates a new *Error with kind and a formatted message.
func Newf(kind Kind, format string, args ...any) *Error {
	return &Error{Kind: kind, Message: fmt.Sprintf(format, args...)}
}

// Wrap wraps err with kind and message. Returns nil when err is nil.
func Wrap(err error, kind Kind, message string) error {
	if err == nil {
		return nil
	}
	return &Error{Kind: kind, Message: message, Err: err}
}

// Wrapf wraps err with kind and a formatted message. Returns nil when err is nil.
func Wrapf(err error, kind Kind, format string, args ...any) error {
	if err == nil {
		return nil
	}
	return &Error{Kind: kind, Message: fmt.Sprintf(format, args...), Err: err}
}

// MarkModelArgument returns a copy of an *Error returned as an error interface
// marked so its Message can be returned verbatim to the model for argument
// correction, without mutating shared sentinel errors (E-06). Returns nil when
// err is nil.
func MarkModelArgument(err error) error {
	if err == nil {
		return nil
	}
	if e, ok := err.(*Error); ok {
		if e == nil {
			return nil
		}
		return e.MarkModelArgument()
	}
	return err
}

// MarkModelArgument returns a shallow copy of e marked so its Message can be
// returned verbatim to the model for argument correction, leaving the original
// error (including shared sentinels) untouched (E-06). Message must not contain
// internal details.
func (e *Error) MarkModelArgument() *Error {
	if e == nil {
		return nil
	}
	cp := *e
	cp.ModelVisible = true
	return &cp
}

// ModelArgumentMessage implements ModelVisible.
func (e *Error) ModelArgumentMessage() (string, bool) {
	if e == nil || !e.ModelVisible {
		return "", false
	}
	return e.Message, true
}

// ErrorKind implements Kinded.
func (e *Error) ErrorKind() Kind {
	if e == nil || e.Kind == "" {
		return KindInternal
	}
	return e.Kind
}

// IsFault implements Fault when FaultFlag is explicitly set, or falls back to
// Kind.DefaultFault().
func (e *Error) IsFault() bool {
	if e == nil {
		return false
	}
	if e.FaultFlag != nil {
		return *e.FaultFlag
	}
	return e.ErrorKind().DefaultFault()
}

// Retryable implements Retryable when Retry is explicitly set, or falls back to
// Kind.DefaultRetryable().
func (e *Error) Retryable() bool {
	if e == nil {
		return false
	}
	if e.Retry != nil {
		return *e.Retry
	}
	return e.ErrorKind().DefaultRetryable()
}

// Error implements error. Structured Attrs are intentionally excluded so logs
// and model inputs never leak internal metadata.
func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	msg := e.Message
	if msg == "" {
		msg = string(e.ErrorKind())
	}
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", msg, e.Err)
	}
	return msg
}

// Unwrap returns the underlying cause for errors.Is / errors.As.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// LogValue implements slog.LogValuer, emitting structured fields and Attrs.
func (e *Error) LogValue() slog.Value {
	if e == nil {
		return slog.StringValue("<nil>")
	}
	attrs := make([]slog.Attr, 0, 3+len(e.Attrs))
	attrs = append(attrs, slog.String("kind", string(e.ErrorKind())))
	if e.Message != "" {
		attrs = append(attrs, slog.String("message", e.Message))
	}
	if e.Err != nil {
		attrs = append(attrs, slog.String("cause", fmt.Sprint(e.Err)))
	}
	attrs = append(attrs, e.Attrs...)
	return slog.GroupValue(attrs...)
}

// KindOf returns the effective Kind of err: the Kind of the first fault branch,
// otherwise of the first branch that is not canceled, otherwise KindCanceled.
// It returns "" for nil. A Kind whose only causes are cancellations yields
// KindCanceled; unclassified errors and nodes classified only by Public or
// ModelVisible yield KindInternal.
func KindOf(err error) Kind {
	if err == nil {
		return ""
	}
	return kindOf(classify(err))
}

func kindOf(bs []branch) Kind {
	for _, b := range bs {
		if b.fault {
			return b.kind
		}
	}
	for _, b := range bs {
		if b.kind != KindCanceled {
			return b.kind
		}
	}
	return KindCanceled
}

// IsKind reports whether KindOf(err) == kind.
func IsKind(err error, kind Kind) bool {
	return err != nil && KindOf(err) == kind
}

// IsFault reports whether err represents a system fault (logged and reported to
// operators) as opposed to an expected business/control outcome. Each branch of
// the error tree is decided by its outermost classified error; err is a fault
// when any branch is, so a cancellation never masks a fault in another branch.
// An explicit declaration (*PanicError, a Fault implementation, *Error with
// FaultFlag) is never overridden by cancellation.
func IsFault(err error) bool {
	return err != nil && anyFault(classify(err))
}

func anyFault(bs []branch) bool {
	for _, b := range bs {
		if b.fault {
			return true
		}
	}
	return false
}

// IsRetryable reports whether err is safe to retry: every branch must be
// retryable, by explicit declaration or by its effective Kind's default.
// Canceled branches are never retryable.
func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	for _, b := range classify(err) {
		if !b.retry {
			return false
		}
	}
	return true
}

// ModelMessage extracts a sanitized argument error message safe to hand back to
// an LLM via ModelVisible. The outermost ModelVisible of each branch of the
// error tree decides that branch; the first visible message is returned.
func ModelMessage(err error) (string, bool) {
	nodes := 0
	return modelMessage(err, 0, &nodes)
}

func modelMessage(err error, depth int, nodes *int) (string, bool) {
	*nodes++
	if depth >= maxClassifyDepth || *nodes > maxClassifyNodes || isNilError(err) {
		return "", false
	}
	m, ok := err.(ModelVisible)
	if !ok {
		if as, has := err.(interface{ As(any) bool }); has {
			ok = as.As(&m) && m != nil
		}
	}
	if ok {
		return m.ModelArgumentMessage()
	}
	for _, child := range unwrapAll(err) {
		if msg, visible := modelMessage(child, depth+1, nodes); visible {
			return msg, true
		}
	}
	return "", false
}

// PublicMessage returns a safe message for external callers or LLM feedback,
// classified by the same rules as IsFault. The Error() text of err and of every
// error in its tree is never used. For a fault it returns the first Public
// message among the fault branches, otherwise "internal error". For a non-fault
// it returns, in order: a Public message, a visible ModelVisible message, the
// Message of an *Error that itself declares a non-fault outcome, or the
// KindOf name (for example "not_found" or "canceled"). Text is taken only from
// the outermost classified error of each branch, never from errors beneath it.
func PublicMessage(err error) string {
	if err == nil {
		return ""
	}
	bs := classify(err)
	if anyFault(bs) {
		for _, b := range bs {
			if p, ok := b.decider.(Public); ok && b.fault {
				return p.PublicMessage()
			}
		}
		return "internal error"
	}
	for _, b := range bs {
		if p, ok := b.decider.(Public); ok {
			return p.PublicMessage()
		}
	}
	for _, b := range bs {
		if m, ok := b.decider.(ModelVisible); ok {
			if msg, visible := m.ModelArgumentMessage(); visible {
				return msg
			}
		}
	}
	for _, b := range bs {
		if e, ok := b.decider.(*Error); ok && b.message && e.Message != "" {
			return e.Message
		}
	}
	return string(kindOf(bs))
}

// ErrorType returns the Go type name of the concrete error beneath fmt.Errorf
// wrappers for structured logging and error reporting.
func ErrorType(err error) string {
	if err == nil {
		return ""
	}
	for {
		t := reflect.TypeOf(err)
		if t != nil && t.String() != "*fmt.wrapError" && t.String() != "*fmt.wrapErrors" {
			return fmt.Sprintf("%T", err)
		}
		unwrapped := errors.Unwrap(err)
		if unwrapped == nil {
			return fmt.Sprintf("%T", err)
		}
		err = unwrapped
	}
}

// ErrorChain returns all errors along the primary Unwrap chain.
func ErrorChain(err error) []error {
	var chain []error
	for err != nil {
		chain = append(chain, err)
		err = errors.Unwrap(err)
	}
	return chain
}

// RootCause returns the deepest error along the primary Unwrap chain.
func RootCause(err error) error {
	for {
		unwrapped := errors.Unwrap(err)
		if unwrapped == nil {
			return err
		}
		err = unwrapped
	}
}
