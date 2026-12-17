package workflow

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
)

// 分支 panic 在 worker 内被转成该分支的失败，coordinate 本身正常返回，其余分支照常完成，worker 全部退出。
func TestCoordinateBranchPanicBecomesBranchError(t *testing.T) {
	tests := []struct {
		name      string
		limit     int
		panicAt   map[int]any
		wantPanic []int
	}{
		{"单个分支 panic，单 worker 仍能继续后续分支", 1, map[int]any{1: "boom"}, []int{1}},
		{"panic 值为 error", 2, map[int]any{0: errors.New("坏了")}, []int{0}},
		{"多个分支同时 panic", 3, map[int]any{0: "a", 2: "b"}, []int{0, 2}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const total = 4
			pending := make([]int, total)
			for i := range pending {
				pending[i] = i
			}
			errs := map[int]error{}
			kinds := map[int]branchKind{}
			tl := newTally(Completion{Mode: CompleteAll, OnBranchError: BranchIsolate}, total)
			err := coordinate(context.Background(), tt.limit, pending, tl,
				func(_ context.Context, i int) (int, error) {
					if v, ok := tt.panicAt[i]; ok {
						panic(v)
					}
					return i, nil
				},
				func(int) error { return nil },
				func(i, _ int, err error, kind branchKind) error {
					errs[i], kinds[i] = err, kind
					return nil
				})
			require.NoError(t, err)
			require.Len(t, errs, total, "每个分支都必须有完成回调")
			for i := range total {
				if _, isPanic := tt.panicAt[i]; isPanic {
					var pe *agentErrors.PanicError
					require.ErrorAs(t, errs[i], &pe, "分支 %d", i)
					require.Equal(t, "workflow.branch", pe.Op)
					require.Equal(t, branchFailed, kinds[i])
					continue
				}
				require.NoError(t, errs[i], "分支 %d", i)
				require.Equal(t, branchSucceeded, kinds[i])
			}
			require.Equal(t, len(tt.wantPanic), tl.failed)

			require.Eventually(t, func() bool { return !coordinateGoroutineAlive() },
				2*time.Second, 5*time.Millisecond, "coordinate 返回后不得残留 worker 协程")
		})
	}
}

// coordinateGoroutineAlive 按栈上的函数名判断 coordinate 派生的协程是否仍在运行，不受其他协程干扰。
func coordinateGoroutineAlive() bool {
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	return strings.Contains(string(buf), "workflow.coordinate[")
}
