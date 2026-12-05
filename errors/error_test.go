package errors_test

import (
	"bytes"
	"context"
	stderrors "errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/errors"
)

func TestSentinelIdentityAndKind(t *testing.T) {
	errA := errors.New(errors.KindNotFound, "session not found")
	errB := errors.New(errors.KindNotFound, "tool not found")

	require.Equal(t, errors.KindNotFound, errors.KindOf(errA))
	require.True(t, errors.IsKind(errA, errors.KindNotFound))
	require.False(t, stderrors.Is(errA, errB), "同类 Kind 的不同哨兵必须保持独立身份")

	wrapped := fmt.Errorf("loading session 7: %w", errA)
	require.ErrorIs(t, wrapped, errA)
	require.Equal(t, errors.KindNotFound, errors.KindOf(wrapped))
	require.False(t, errors.IsFault(wrapped))
	require.Equal(t, "session not found", errors.PublicMessage(wrapped))
}

func TestFaultAndPublicMessageIsolation(t *testing.T) {
	dbErr := stderrors.New("dial tcp 10.0.0.9:5432: connection refused")
	fault := fmt.Errorf("tenant=acme: %w", errors.Wrap(dbErr, errors.KindUnavailable, "store down"))

	require.True(t, errors.IsFault(fault))
	require.True(t, errors.IsRetryable(fault))
	require.Equal(t, errors.KindUnavailable, errors.KindOf(fault))
	require.Equal(t, "internal error", errors.PublicMessage(fault))
	require.Equal(t, "*errors.Error", errors.ErrorType(fault))

	require.False(t, errors.IsFault(fmt.Errorf("caller left: %w", context.Canceled)))
	require.Equal(t, errors.KindCanceled, errors.KindOf(context.Canceled))
	require.Equal(t, errors.KindTimeout, errors.KindOf(context.DeadlineExceeded))
}

func TestStructuredLoggingExcludesAttrsFromErrorText(t *testing.T) {
	err := &errors.Error{
		Kind:    errors.KindInternal,
		Message: "execution failed",
		Attrs:   []slog.Attr{slog.String("secret", "hidden-value"), slog.Int("attempt", 2)},
	}
	require.Equal(t, "execution failed", err.Error())
	require.NotContains(t, err.Error(), "hidden-value")

	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Error("failed", "err", err)
	require.Contains(t, buf.String(), "hidden-value")
	require.Contains(t, buf.String(), `"kind":"internal"`)
}

func TestPanicErrorAndModelMessage(t *testing.T) {
	cause := stderrors.New("nil deref")
	pe := errors.NewPanicError("decoder", cause)
	require.True(t, errors.IsFault(pe))
	require.ErrorIs(t, pe, cause)
	require.Equal(t, "internal error", errors.PublicMessage(pe))

	argErr := errors.New(errors.KindInvalidInput, "id is required").MarkModelArgument()
	msg, ok := errors.ModelMessage(fmt.Errorf("validate: %w", argErr))
	require.True(t, ok)
	require.Equal(t, "id is required", msg)
	require.Equal(t, "id is required", errors.PublicMessage(argErr))
	require.True(t, strings.Contains(pe.Error(), "panic"))
}
