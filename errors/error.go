package errors

import (
	"context"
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
func Wrap(err error, kind Kind, message string) *Error {
	if err == nil {
		return nil
	}
	return &Error{Kind: kind, Message: message, Err: err}
}

// Wrapf wraps err with kind and a formatted message. Returns nil when err is nil.
func Wrapf(err error, kind Kind, format string, args ...any) *Error {
	if err == nil {
		return nil
	}
	return &Error{Kind: kind, Message: fmt.Sprintf(format, args...), Err: err}
}

// MarkModelArgument marks e so its Message can be returned verbatim to the
// model for argument correction. Message must not contain internal details.
func (e *Error) MarkModelArgument() *Error {
	if e == nil {
		return nil
	}
	e.ModelVisible = true
	return e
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

// KindOf extracts the first Kind in err's chain, returning "" for nil and
// KindInternal for unclassified errors.
func KindOf(err error) Kind {
	if err == nil {
		return ""
	}
	if kind, ok := findKind(err); ok {
		return kind
	}
	if errors.Is(err, context.Canceled) {
		return KindCanceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return KindTimeout
	}
	return KindInternal
}

func findKind(err error) (Kind, bool) {
	for err != nil {
		if k, ok := err.(Kinded); ok {
			if kind := k.ErrorKind(); kind != "" {
				return kind, true
			}
		}
		if projected, ok := err.(interface{ As(any) bool }); ok {
			var k Kinded
			if projected.As(&k) && k != nil {
				if kind := k.ErrorKind(); kind != "" {
					return kind, true
				}
			}
		}
		switch node := err.(type) {
		case interface{ Unwrap() error }:
			err = node.Unwrap()
		case interface{ Unwrap() []error }:
			for _, child := range node.Unwrap() {
				if kind, ok := findKind(child); ok {
					return kind, true
				}
			}
			return "", false
		default:
			return "", false
		}
	}
	return "", false
}

// IsKind reports whether KindOf(err) == kind.
func IsKind(err error, kind Kind) bool {
	return err != nil && KindOf(err) == kind
}

// IsFault reports whether err represents a system fault (logged and reported to
// operators) as opposed to an expected business/control outcome.
func IsFault(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var f Fault
	if errors.As(err, &f) && f != nil {
		return f.IsFault()
	}
	return KindOf(err).DefaultFault()
}

// IsRetryable reports whether err is safe to retry.
func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	var r Retryable
	if errors.As(err, &r) && r != nil {
		return r.Retryable()
	}
	return KindOf(err).DefaultRetryable()
}

// ModelMessage extracts a sanitized argument error message safe to hand back to
// an LLM via ModelVisible.
func ModelMessage(err error) (string, bool) {
	var m ModelVisible
	if errors.As(err, &m) && m != nil {
		return m.ModelArgumentMessage()
	}
	return "", false
}

// PublicMessage returns a safe message for external callers or LLM feedback.
// Developer context added with fmt.Errorf and underlying causes are never
// exposed; system faults default to "internal error".
func PublicMessage(err error) string {
	if err == nil {
		return ""
	}
	var p Public
	if errors.As(err, &p) && p != nil {
		return p.PublicMessage()
	}
	if msg, ok := ModelMessage(err); ok {
		return msg
	}
	if IsFault(err) {
		return "internal error"
	}
	var e *Error
	if errors.As(err, &e) && e != nil {
		if e.Message != "" {
			return e.Message
		}
		return string(e.ErrorKind())
	}
	return RootCause(err).Error()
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
