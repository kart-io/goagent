package execution

import (
	"context"
	"runtime"
	"strconv"

	agentErrors "github.com/kart-io/goagent/errors"
)

// ErrorReport carries structured metadata for a reported system fault without
// forcing 32-frame stack capture on ordinary errors.
type ErrorReport struct {
	Err      error
	Code     agentErrors.Kind
	Type     string
	Location string
}

// ErrorPolicy configures how an execution Scope filters and reports system
// faults. Expected outcomes (errors.IsFault(err) == false) are always skipped.
type ErrorPolicy struct {
	// Ignore returns true for faults that should not be reported.
	Ignore func(err error) bool
	// Report receives each non-ignored fault with its callsite location and
	// underlying Go error type.
	Report func(ctx context.Context, report ErrorReport)
}

// Report records err as a fault without aborting the current operation.
// Expected outcomes (validation, not-found, access denied, budget/approval
// signals, caller cancellation) and errors matched by ErrorPolicy.Ignore are
// silently skipped.
func (s *Scope) Report(ctx context.Context, err error) {
	s.reportWithSkip(ctx, err, 2)
}

// Report records err on the Scope bound to ctx without aborting the current
// operation. If ctx carries no Scope, Report is a no-op.
func Report(ctx context.Context, err error) {
	if s, ok := FromContext(ctx); ok {
		s.reportWithSkip(ctx, err, 2)
	}
}

func (s *Scope) reportWithSkip(ctx context.Context, err error, skip int) {
	if s == nil || !s.valid || err == nil || !agentErrors.IsFault(err) {
		return
	}
	if s.config.Errors.Ignore != nil && s.config.Errors.Ignore(err) {
		return
	}
	if s.config.Errors.Report == nil {
		return
	}
	s.config.Errors.Report(ctx, ErrorReport{
		Err:      err,
		Code:     agentErrors.KindOf(err),
		Type:     agentErrors.ErrorType(err),
		Location: callerLocation(skip + 2),
	})
}

func callerLocation(skip int) string {
	var pc [1]uintptr
	if runtime.Callers(skip, pc[:]) == 0 {
		return ""
	}
	frame, _ := runtime.CallersFrames(pc[:]).Next()
	if frame.File == "" {
		return ""
	}
	return frame.File + ":" + strconv.Itoa(frame.Line)
}
