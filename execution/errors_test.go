package execution_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/execution"
)

func reportScope(t *testing.T, policy execution.ErrorPolicy) (*execution.Scope, context.Context) {
	t.Helper()
	scope, err := execution.NewScope(execution.Config{RunID: "run-report", Errors: policy})
	require.NoError(t, err)
	ctx, cancel, err := scope.Bind(context.Background())
	require.NoError(t, err)
	t.Cleanup(cancel)
	return scope, ctx
}

func TestReportFiltersAndReports(t *testing.T) {
	fault := agentErrors.Newf(agentErrors.KindInternal, "boom")
	for _, tc := range []struct {
		name   string
		err    error
		ignore func(error) bool
		want   bool
	}{
		{"系统故障被上报", fault, nil, true},
		{"nil 错误不上报", nil, nil, false},
		{"预期结果（非法输入）不上报", agentErrors.Newf(agentErrors.KindInvalidInput, "bad"), nil, false},
		{"预期结果（未找到）不上报", agentErrors.Newf(agentErrors.KindNotFound, "missing"), nil, false},
		{"调用方取消不上报", fmt.Errorf("wrap: %w", context.Canceled), nil, false},
		{"Ignore 命中时不上报", fault, func(error) bool { return true }, false},
		{"Ignore 未命中时上报", fault, func(error) bool { return false }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []execution.ErrorReport
			scope, ctx := reportScope(t, execution.ErrorPolicy{
				Ignore: tc.ignore,
				Report: func(_ context.Context, r execution.ErrorReport) { got = append(got, r) },
			})
			scope.Report(ctx, tc.err)
			execution.Report(ctx, tc.err)
			if !tc.want {
				require.Empty(t, got)
				return
			}
			require.Len(t, got, 2)
			for _, r := range got {
				require.Same(t, tc.err, r.Err)
				require.Equal(t, agentErrors.KindInternal, r.Code)
				require.Equal(t, agentErrors.ErrorType(tc.err), r.Type)
			}
		})
	}
}

// Location 必须指向调用 Report 的那一行，而不是框架内部帧。
func TestReportLocationPointsAtCaller(t *testing.T) {
	var got []execution.ErrorReport
	scope, ctx := reportScope(t, execution.ErrorPolicy{
		Report: func(_ context.Context, r execution.ErrorReport) { got = append(got, r) },
	})
	err := errors.New("plain failure")

	_, file, line, _ := runtime.Caller(0)
	scope.Report(ctx, err)
	execution.Report(ctx, err)

	require.Len(t, got, 2)
	require.Equal(t, file+":"+strconv.Itoa(line+1), got[0].Location)
	require.Equal(t, file+":"+strconv.Itoa(line+2), got[1].Location)
}

func TestReportIsNoopWithoutScopeOrPolicy(t *testing.T) {
	err := errors.New("plain failure")
	t.Run("ctx 未绑定 Scope", func(t *testing.T) {
		require.NotPanics(t, func() { execution.Report(context.Background(), err) })
	})
	t.Run("nil Scope", func(t *testing.T) {
		var s *execution.Scope
		require.NotPanics(t, func() { s.Report(context.Background(), err) })
	})
	t.Run("零值 Scope", func(t *testing.T) {
		require.NotPanics(t, func() { new(execution.Scope).Report(context.Background(), err) })
	})
	t.Run("未配置 Report 回调", func(t *testing.T) {
		scope, ctx := reportScope(t, execution.ErrorPolicy{})
		require.NotPanics(t, func() { scope.Report(ctx, err) })
	})
}
