package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
)

const (
	statusOK       = "ok"
	statusFailed   = "failed"
	statusCanceled = "canceled"
)

// 三个分支函数都已进入后放行 a，之后上一个分支的 branch_end 到达才放行下一个，
// 共放行 released 个；未放行的分支只能因取消结束，没被取消则测试超时失败。
func TestParallelCompletionMatrix(t *testing.T) {
	quorum2 := func(policy BranchErrorPolicy) Completion {
		return Completion{Mode: CompleteQuorum, N: 2, OnBranchError: policy}
	}
	cases := []struct {
		name       string
		completion Completion
		succeed    []bool
		released   int
		want       []string
		merged     bool
	}{
		{"All/FailFast 首个失败取消其余", Completion{}, []bool{false, true, true}, 1, []string{statusFailed, statusCanceled, statusCanceled}, false},
		{"All/Isolate 失败后其余跑完", Completion{OnBranchError: BranchIsolate}, []bool{false, true, true}, 3, []string{statusFailed, statusOK, statusOK}, false},
		{"All 全部成功", Completion{}, []bool{true, true, true}, 3, []string{statusOK, statusOK, statusOK}, true},
		{"Any/FailFast 首个成功取消其余", Completion{Mode: CompleteAny}, []bool{false, true, true}, 2, []string{statusFailed, statusOK, statusCanceled}, true},
		{"Any/Isolate 首个成功取消其余", Completion{Mode: CompleteAny, OnBranchError: BranchIsolate}, []bool{false, true, true}, 2, []string{statusFailed, statusOK, statusCanceled}, true},
		{"Any 全部失败", Completion{Mode: CompleteAny}, []bool{false, false, false}, 3, []string{statusFailed, statusFailed, statusFailed}, false},
		{"Quorum/FailFast 无法达成即取消", quorum2(BranchFailFast), []bool{false, false, true}, 2, []string{statusFailed, statusFailed, statusCanceled}, false},
		{"Quorum/Isolate 无法达成仍跑完", quorum2(BranchIsolate), []bool{false, false, true}, 3, []string{statusFailed, statusFailed, statusOK}, false},
		{"Quorum/FailFast 部分失败仍达成", quorum2(BranchFailFast), []bool{true, false, true}, 3, []string{statusOK, statusFailed, statusOK}, true},
		{"Quorum/Isolate 达成后取消其余", quorum2(BranchIsolate), []bool{true, true, false}, 2, []string{statusOK, statusOK, statusCanceled}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			names := []string{"a", "b", "c"}
			gates := make([]chan struct{}, len(names))
			causes := make([]error, len(names))
			failures := make([]error, len(names))
			branches := make([]Branch[int], len(names))
			entered := make(chan struct{}, len(names))
			for i, name := range names {
				gates[i] = make(chan struct{})
				failures[i] = fmt.Errorf("%s unavailable", name)
				branches[i] = Branch[int]{Name: name, Run: func(ctx context.Context, in int) (int, error) {
					entered <- struct{}{}
					select {
					case <-gates[i]:
						if tc.succeed[i] {
							return in + 1<<i, nil
						}
						return 0, failures[i]
					case <-ctx.Done():
						causes[i] = context.Cause(ctx)
						return 0, ctx.Err()
					}
				}}
			}
			var merged []BranchResult[int]
			g := NewGraph[int](Config{MaxConcurrency: len(names)})
			require.NoError(t, g.AddParallel("fork", ParallelConfig[int]{
				Branches: branches, Clone: func(in int) int { return in }, Completion: tc.completion,
				Merge: func(_ context.Context, in int, results []BranchResult[int]) (int, error) {
					merged = results
					return in, nil
				},
			}))
			require.NoError(t, g.AddEdge(constants.WorkflowStart, "fork"))
			require.NoError(t, g.AddEdge("fork", constants.WorkflowEnd))
			r, err := g.Compile(context.Background())
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			stream, err := r.Stream(ctx, 0)
			require.NoError(t, err)

			// branch_start 在派发时发出，此时分支函数可能尚未进入；等函数都进入再放行，
			// 否则首个分支定局时其余分支来不及运行，取消原因无从记录。
			go func() {
				for range names {
					<-entered
				}
				close(gates[0])
			}()
			released := 1
			got := make([]string, len(names))
			var final error
			for chunk := range stream {
				if chunk.Error != nil {
					final = chunk.Error
				}
				if chunk.Event == nil || chunk.Event.Type != "branch_end" {
					continue
				}
				i := strings.Index("abc", strings.TrimPrefix(chunk.Event.Step, "fork/"))
				require.Empty(t, got[i], "分支 %d 重复结束", i)
				switch f := chunk.Event.Failure; {
				case f == nil:
					got[i] = statusOK
				case f.Code == string(agentErrors.CodeContextCanceled):
					got[i] = statusCanceled
				default:
					got[i] = statusFailed
					require.Equal(t, names[i], f.Branch)
					require.Equal(t, 1, f.Attempt)
				}
				if i == released-1 && released < tc.released {
					close(gates[released])
					released++
				}
			}
			require.NoError(t, ctx.Err(), "未放行的分支没有被取消")
			require.Equal(t, tc.want, got)
			for i, status := range tc.want {
				if status == statusCanceled {
					require.ErrorIs(t, causes[i], agentErrors.ErrBranchCanceled)
				}
			}
			if !tc.merged {
				require.Error(t, final)
				require.Nil(t, merged)
				require.NotErrorIs(t, final, agentErrors.ErrBranchCanceled)
				for i, status := range tc.want {
					if status == statusFailed {
						require.ErrorIs(t, final, failures[i])
					}
				}
				return
			}
			require.NoError(t, final)
			require.Len(t, merged, len(names))
			for i, res := range merged {
				require.Equal(t, i, res.Index)
				switch tc.want[i] {
				case statusOK:
					require.NoError(t, res.Err)
					require.Nil(t, res.Failure)
					require.Equal(t, 1<<i, res.Value)
				case statusFailed:
					require.ErrorIs(t, res.Err, failures[i])
					require.NotErrorIs(t, res.Err, agentErrors.ErrBranchCanceled)
					require.Equal(t, failures[i].Error(), res.Failure.Message)
				case statusCanceled:
					require.ErrorIs(t, res.Err, agentErrors.ErrBranchCanceled)
					require.Equal(t, agentErrors.CodeContextCanceled, agentErrors.GetCode(res.Err))
					require.Equal(t, names[i], res.Failure.Branch)
				}
			}
		})
	}
}

func TestCompletionValidation(t *testing.T) {
	cases := []struct {
		name       string
		completion Completion
		valid      bool
	}{
		{"零值", Completion{}, true},
		{"Any", Completion{Mode: CompleteAny, OnBranchError: BranchIsolate}, true},
		{"Quorum 下界", Completion{Mode: CompleteQuorum, N: 1}, true},
		{"Quorum 上界", Completion{Mode: CompleteQuorum, N: 2}, true},
		{"Quorum N 为 0", Completion{Mode: CompleteQuorum}, false},
		{"Quorum N 超过分支数", Completion{Mode: CompleteQuorum, N: 3}, false},
		{"All 带 N", Completion{N: 1}, false},
		{"Any 带 N", Completion{Mode: CompleteAny, N: 1}, false},
		{"未知模式", Completion{Mode: CompletionMode(9)}, false},
		{"未知策略", Completion{OnBranchError: BranchErrorPolicy(9)}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := NewGraph[int]().AddParallel("fork", ParallelConfig[int]{
				Branches:   []Branch[int]{{Name: "a", Run: increment}, {Name: "b", Run: increment}},
				Clone:      func(in int) int { return in },
				Merge:      func(_ context.Context, in int, _ []BranchResult[int]) (int, error) { return in, nil },
				Completion: tc.completion,
			})
			if tc.valid {
				require.NoError(t, err)
				return
			}
			require.Equal(t, agentErrors.CodeInvalidConfig, agentErrors.GetCode(err))
		})
	}
}

// 只有被取消的分支时，汇总错误不能是取消哨兵，否则调用方会误判为主动取消。
func TestFailureErrorWithoutRealFailures(t *testing.T) {
	results := []BranchResult[int]{canceledResult[int](0, "a", 1)}
	err := failureError(results)
	require.Equal(t, agentErrors.CodeInternal, agentErrors.GetCode(err))
	require.False(t, errors.Is(err, agentErrors.ErrBranchCanceled))
}

// 结果已定后才返回的真实错误仍是失败：不能因工作 context 已取消就记成被取消，丢掉错误本身。
func TestParallelRealFailureAfterDecision(t *testing.T) {
	errA, errB := errors.New("a: db down"), errors.New("b: payment rejected")
	bStarted := make(chan struct{})
	g := NewGraph[int](Config{MaxConcurrency: 2})
	require.NoError(t, g.AddParallel("fork", ParallelConfig[int]{
		Branches: []Branch[int]{
			{Name: "a", Run: func(context.Context, int) (int, error) { <-bStarted; return 0, errA }},
			// b 在被取消之后才返回自己的真实错误。
			{Name: "b", Run: func(ctx context.Context, _ int) (int, error) { close(bStarted); <-ctx.Done(); return 0, errB }},
		},
		Clone: func(in int) int { return in },
		Merge: func(_ context.Context, in int, _ []BranchResult[int]) (int, error) { return in, nil },
	}))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "fork"))
	require.NoError(t, g.AddEdge("fork", constants.WorkflowEnd))
	r, err := g.Compile(context.Background())
	require.NoError(t, err)
	stream, err := r.Stream(context.Background(), 0)
	require.NoError(t, err)
	var final error
	messages := map[string]string{}
	for chunk := range stream {
		if chunk.Error != nil {
			final = chunk.Error
		}
		if e := chunk.Event; e != nil && e.Type == "branch_end" {
			messages[strings.TrimPrefix(e.Step, "fork/")] = e.Failure.Message
		}
	}
	require.ErrorIs(t, final, errA)
	require.ErrorIs(t, final, errB)
	require.Equal(t, map[string]string{"a": errA.Error(), "b": errB.Error()}, messages)
}

// 并发上限小于分支数时，结果已定后未派发的分支不发任何事件；在等待上暂停的分支不发 branch_end。
func TestParallelBranchEvents(t *testing.T) {
	wait := &durable.WaitError{Path: []durable.WaitStep{{ID: "approval"}}}
	cases := []struct {
		name       string
		limit      int
		completion Completion
		runs       map[string]error
		starts     []string
		ends       []string
		waiting    bool
	}{
		{"未派发分支无事件", 1, Completion{Mode: CompleteAny}, map[string]error{"a": nil, "b": nil, "c": nil}, []string{"a"}, []string{"a"}, false},
		{"等待分支无 branch_end", 2, Completion{}, map[string]error{"a": wait, "b": nil}, []string{"a", "b"}, []string{"b"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var branches []Branch[int]
			for _, name := range []string{"a", "b", "c"} {
				if err, ok := tc.runs[name]; ok {
					branches = append(branches, Branch[int]{Name: name, Run: func(context.Context, int) (int, error) { return 1, err }})
				}
			}
			var merged []BranchResult[int]
			g := NewGraph[int](Config{MaxConcurrency: tc.limit})
			require.NoError(t, g.AddParallel("fork", ParallelConfig[int]{
				Branches: branches, Clone: func(in int) int { return in }, Completion: tc.completion,
				Merge: func(_ context.Context, in int, results []BranchResult[int]) (int, error) {
					merged = results
					return in, nil
				},
			}))
			require.NoError(t, g.AddEdge(constants.WorkflowStart, "fork"))
			require.NoError(t, g.AddEdge("fork", constants.WorkflowEnd))
			r, err := g.Compile(context.Background())
			require.NoError(t, err)
			stream, err := r.Stream(context.Background(), 0)
			require.NoError(t, err)
			var starts, ends []string
			var final error
			for chunk := range stream {
				if chunk.Error != nil {
					final = chunk.Error
				}
				if e := chunk.Event; e != nil && e.Type == "branch_start" {
					starts = append(starts, strings.TrimPrefix(e.Step, "fork/"))
				}
				if e := chunk.Event; e != nil && e.Type == "branch_end" {
					ends = append(ends, strings.TrimPrefix(e.Step, "fork/"))
				}
			}
			require.ElementsMatch(t, tc.starts, starts)
			require.ElementsMatch(t, tc.ends, ends)
			if tc.waiting {
				require.NotEmpty(t, durable.Waits(final), "等待必须原样上报：%v", final)
				return
			}
			require.NoError(t, final)
			require.Len(t, merged, len(branches))
			for _, res := range merged[1:] {
				require.ErrorIs(t, res.Err, agentErrors.ErrBranchCanceled)
			}
		})
	}
}
