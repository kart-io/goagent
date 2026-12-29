package execscope

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// 链上外层已读到的来源对内层可见；隔离 recorder 之外不可见；内层自己的 Labels 不混入外层来源。
func TestCurrentTaintReadsRecorderChain(t *testing.T) {
	outerCtx, _ := WithTaintRecorder(context.Background())
	RecordTaint(outerCtx, "source:网页")
	innerCtx, inner := WithTaintRecorder(outerCtx)
	RecordTaint(innerCtx, "source:邮件")
	require.Equal(t, []string{"source:网页", "source:邮件"}, CurrentTaint(innerCtx))
	require.Equal(t, []string{"source:邮件"}, inner.Labels())

	isolatedCtx, _ := WithIsolatedTaintRecorder(outerCtx)
	require.Empty(t, CurrentTaint(isolatedCtx))
	require.Empty(t, CurrentTaint(context.Background()))
}
