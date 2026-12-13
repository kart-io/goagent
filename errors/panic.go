package errors

import "runtime/debug"

// PanicError is an error recovered from a panic, preserving the panic value and
// the call stack at the time of the panic; it can be identified with errors.As.
// Error contains only the location, not the panic value or call stack: error
// text may enter logs, events, or the model and should not leak implementation
// details. Use errors.As to get Value and Stack when debugging.
type PanicError struct {
	// Op describes where the panic occurred, for example "checkpoint decoding".
	Op    string
	Value any
	Stack []byte
}

// Error implements the error interface without embedding the recovered panic value or stack.
func (e *PanicError) Error() string {
	if e == nil {
		return "发生 panic"
	}
	return e.Op + " 发生 panic"
}

// Unwrap returns e.Value when the recovered panic value implements error.
func (e *PanicError) Unwrap() error {
	if e == nil {
		return nil
	}
	err, _ := e.Value.(error)
	return err
}

// ErrorKind reports that a recovered panic is always KindInternal; the Kind of
// the panic value does not leak through Unwrap.
func (e *PanicError) ErrorKind() Kind { return KindInternal }

// IsFault reports that a recovered panic is always a system fault.
func (e *PanicError) IsFault() bool { return true }

// NewPanicError must be called at the deferred recover so that Stack points to
// where the panic occurred. When value is already a *PanicError (re-panicked
// after an inner recovery) it is returned as is, preserving the original
// location and call stack.
func NewPanicError(op string, value any) *PanicError {
	if p, ok := value.(*PanicError); ok && p != nil {
		return p
	}
	return &PanicError{Op: op, Value: value, Stack: debug.Stack()}
}
