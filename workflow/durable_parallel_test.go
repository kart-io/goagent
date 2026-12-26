package workflow_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/workflow"
)

func parallelGraph(t *testing.T, limit int, branches []workflow.Branch[int], merge func(context.Context, int, []workflow.BranchResult[int]) (int, error)) *workflow.Graph[int] {
	t.Helper()
	g := workflow.NewGraph[int](workflow.Config{MaxConcurrency: limit})
	require.NoError(t, g.AddParallel("fork", workflow.ParallelConfig[int]{Branches: branches, Clone: func(n int) int { return n }, Merge: merge}))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "fork"))
	require.NoError(t, g.AddEdge("fork", constants.WorkflowEnd))
	return g
}

func sumBranches(_ context.Context, _ int, out []workflow.BranchResult[int]) (int, error) {
	n := 0
	for _, r := range out {
		n += r.Value
	}
	return n, nil
}

func TestDurableParallelResumeAndMergeFailure(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	calls := []int{0, 0}
	keys := []string{}
	failBranch, failMerge := true, true
	branches := []workflow.Branch[int]{
		{Name: "first", Run: func(ctx context.Context, n int) (int, error) {
			calls[0]++
			keys = append(keys, workflow.DurableKey(ctx))
			return n + 1, nil
		}},
		{Name: "second", Run: func(ctx context.Context, n int) (int, error) {
			calls[1]++
			keys = append(keys, workflow.DurableKey(ctx))
			if failBranch {
				return n, errors.New("branch unavailable")
			}
			return n + 2, nil
		}},
	}
	merge := func(ctx context.Context, n int, out []workflow.BranchResult[int]) (int, error) {
		if failMerge {
			return n, errors.New("merge unavailable")
		}
		return sumBranches(ctx, n, out)
	}
	cfg := workflow.DurableConfig{Store: store, Version: "v1", ApprovalNodes: []string{"fork"}}
	g := parallelGraph(t, 1, branches, merge)
	run, err := g.CompileDurable(ctx, cfg)
	require.NoError(t, err)
	wait, err := run.Run(ctx, "parallel", 10, "")
	require.ErrorIs(t, err, durable.ErrApprovalRequired)
	failed, err := run.Run(ctx, "parallel", 999, wait.Key)
	require.ErrorContains(t, err, "branch unavailable")
	require.Equal(t, 10, failed.State)
	require.Equal(t, []int{1, 1}, calls)
	failBranch = false
	// Reconstruction emulates a new executor instance with the same version/plan.
	run, err = g.CompileDurable(ctx, cfg)
	require.NoError(t, err)
	_, err = run.Run(ctx, "parallel", 999, "")
	require.ErrorContains(t, err, "merge unavailable")
	require.Equal(t, []int{1, 2}, calls)
	failMerge = false
	done, err := run.Run(ctx, "parallel", 999, "")
	require.NoError(t, err)
	require.True(t, done.Done)
	require.Equal(t, 23, done.State)
	require.Equal(t, []int{1, 2}, calls)
	require.NotEqual(t, keys[0], keys[1])
	require.Equal(t, keys[1], keys[2])
	require.NotEqual(t, wait.Key, keys[0])
	// Branch order is part of the plan because Merge receives registration order.
	reversed := parallelGraph(t, 1, []workflow.Branch[int]{branches[1], branches[0]}, merge)
	changed, err := reversed.CompileDurable(ctx, cfg)
	require.NoError(t, err)
	_, err = changed.Run(ctx, "parallel", 0, "")
	require.ErrorContains(t, err, "versioned graph")
}

func TestDurableParallelConcurrencyAndCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	entered := make(chan struct{}, 4)
	var active, peak, exited atomic.Int32
	branch := func(ctx context.Context, n int) (int, error) {
		count := active.Add(1)
		defer active.Add(-1)
		defer exited.Add(1)
		for old := peak.Load(); count > old && !peak.CompareAndSwap(old, count); old = peak.Load() {
		}
		entered <- struct{}{}
		<-ctx.Done()
		return n, ctx.Err()
	}
	g := parallelGraph(t, 2, []workflow.Branch[int]{{Name: "a", Run: branch}, {Name: "b", Run: branch}, {Name: "c", Run: branch}}, sumBranches)
	run, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: newStore(t), Version: "v1"})
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { _, e := run.Run(ctx, "cancel", 1, ""); done <- e }()
	for range 2 {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("workers did not start")
		}
	}
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	require.EqualValues(t, 2, peak.Load())
	require.EqualValues(t, 2, exited.Load())
	require.Zero(t, active.Load())
}

type failBranchCheckpoint struct {
	durable.Store
	fail bool
}

func (s *failBranchCheckpoint) Save(ctx context.Context, id string, cp *durable.Snapshot) error {
	var state struct {
		Parallel *struct {
			Outputs map[string]json.RawMessage `json:"outputs"`
		} `json:"parallel"`
	}
	if err := json.Unmarshal(cp.Data, &state); err != nil {
		return err
	}
	if s.fail && state.Parallel != nil && len(state.Parallel.Outputs) > 0 {
		s.fail = false
		return errors.New("branch save failed")
	}
	return s.Store.Save(ctx, id, cp)
}

func TestDurableParallelSaveFailureRetainsEffectKey(t *testing.T) {
	ctx := context.Background()
	store := &failBranchCheckpoint{Store: newStore(t), fail: true}
	keys := []string{}
	g := parallelGraph(t, 1, []workflow.Branch[int]{{Name: "effect", Run: func(ctx context.Context, n int) (int, error) {
		keys = append(keys, workflow.DurableKey(ctx))
		return n + 1, nil
	}}}, sumBranches)
	run, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1"})
	require.NoError(t, err)
	_, err = run.Run(ctx, "save", 1, "")
	require.ErrorContains(t, err, "branch save failed")
	done, err := run.Run(ctx, "save", 100, "")
	require.NoError(t, err)
	require.Equal(t, 2, done.State)
	require.Len(t, keys, 2)
	require.Equal(t, keys[0], keys[1])
}

func TestDurableParallelProcessCrash(t *testing.T) {
	if dir := os.Getenv("GOAGENT_PARALLEL_CRASH_DIR"); dir != "" {
		ctx := context.Background()
		store, err := durable.NewFileStore(filepath.Join(dir, "checkpoints"))
		require.NoError(t, err)
		g := parallelGraph(t, 1, []workflow.Branch[int]{
			{Name: "saved", Run: func(_ context.Context, n int) (int, error) {
				f, e := os.OpenFile(filepath.Join(dir, "saved-once"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
				if e != nil {
					return n, errors.New("committed sibling reran")
				}
				return n + 1, f.Close()
			}},
			{Name: "ambiguous", Run: func(ctx context.Context, n int) (int, error) {
				f, e := os.OpenFile(filepath.Join(dir, workflow.DurableKey(ctx)+".effect"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
				if errors.Is(e, os.ErrExist) {
					return n + 2, nil
				}
				if e != nil {
					return n, e
				}
				if e = f.Sync(); e != nil {
					_ = f.Close()
					return n, e
				}
				if e = f.Close(); e != nil {
					return n, e
				}
				os.Exit(86)
				return n, nil
			}},
		}, sumBranches)
		run, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1"})
		require.NoError(t, err)
		done, err := run.Run(ctx, "crash", 10, "")
		require.NoError(t, err)
		require.True(t, done.Done)
		require.Equal(t, 23, done.State)
		return
	}
	dir := t.TempDir()
	for _, want := range []int{86, 0, 0} {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDurableParallelProcessCrash$")
		cmd.Env = append(os.Environ(), "GOAGENT_PARALLEL_CRASH_DIR="+dir)
		cmd.WaitDelay = time.Second
		output, err := cmd.CombinedOutput()
		cancel()
		if want == 0 {
			require.NoError(t, err, string(output))
		} else {
			var exit *exec.ExitError
			require.ErrorAs(t, err, &exit, string(output))
			require.Equal(t, want, exit.ExitCode())
		}
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.effect"))
	require.NoError(t, err)
	require.Len(t, files, 1)
}

func TestDurableRunnablePauseEventsAndResume(t *testing.T) {
	ctx := context.Background()
	g := oneNode(t, func(_ context.Context, n int) (int, error) { return n + 1, nil })
	run, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: newStore(t), Version: "v1", ApprovalNodes: []string{"effect"}})
	require.NoError(t, err)
	r := run.AsRunnable()
	paused, err := r.Invoke(ctx, workflow.RunRequest[int]{RunID: "r", Initial: 1})
	require.NoError(t, err)
	require.True(t, paused.Waiting)
	require.False(t, paused.Done)
	stream, err := r.Stream(ctx, workflow.RunRequest[int]{RunID: "r", ApprovalKey: paused.Key})
	require.NoError(t, err)
	events := []string{}
	finals := 0
	for c := range stream {
		require.NoError(t, c.Error)
		if c.Event != nil {
			events = append(events, c.Event.Type)
		}
		if c.Done {
			finals++
			require.True(t, c.Data.Done)
			require.Equal(t, 2, c.Data.State)
		}
	}
	require.Equal(t, []string{"node_start", "node_end"}, events)
	require.Equal(t, 1, finals)
}

func TestDurableStreamCancellationAfterCommit(t *testing.T) {
	ctx := context.Background()
	calls := 0
	g := oneNode(t, func(_ context.Context, n int) (int, error) { calls++; return n + 1, nil })
	run, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: newStore(t), Version: "v1"})
	require.NoError(t, err)
	// Cancel the event stream after node_end; context cancellation is observable
	// and a later Run can finish the same persisted invocation.
	cancelCtx, cancel := context.WithCancel(ctx)
	stream, err := run.AsRunnable().Stream(cancelCtx, workflow.RunRequest[int]{RunID: "r", Initial: 1})
	require.NoError(t, err)
	for c := range stream {
		if c.Event != nil && c.Event.Type == "node_end" {
			cancel()
		}
	}
	cancel()
	done, err := run.Run(ctx, "r", 999, "")
	require.NoError(t, err)
	require.Equal(t, 2, done.State)
	require.Equal(t, 1, calls)
}

func TestDurableSerialV1CheckpointCompatibility(t *testing.T) {
	data, err := os.ReadFile("testdata/durable-v1-waiting.json")
	require.NoError(t, err)
	var cp durable.Snapshot
	require.NoError(t, json.Unmarshal(data, &cp))
	store := newStore(t)
	ctx := context.Background()
	require.NoError(t, store.Save(ctx, "legacy", &cp))
	g := oneNode(t, func(_ context.Context, n int) (int, error) { return n + 1, nil })
	run, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1", ApprovalNodes: []string{"effect"}})
	require.NoError(t, err)
	status, err := run.Snapshot(ctx, "legacy")
	require.NoError(t, err)
	require.True(t, status.Waiting)
	done, err := run.Run(ctx, "legacy", 999, cp.Key)
	require.NoError(t, err)
	require.Equal(t, 42, done.State)
}

type panicJSONState struct{ Panic bool }

func (p panicJSONState) MarshalJSON() ([]byte, error) {
	if p.Panic {
		panic("marshal panic")
	}
	return []byte(`{"Panic":false}`), nil
}

func TestDurableParallelSerializationPanicIsContained(t *testing.T) {
	g := workflow.NewGraph[panicJSONState]()
	require.NoError(t, g.AddParallel("fork", workflow.ParallelConfig[panicJSONState]{
		Branches: []workflow.Branch[panicJSONState]{{Name: "panic", Run: func(context.Context, panicJSONState) (panicJSONState, error) { return panicJSONState{Panic: true}, nil }}},
		Clone:    func(s panicJSONState) panicJSONState { return s }, Merge: func(_ context.Context, s panicJSONState, _ []workflow.BranchResult[panicJSONState]) (panicJSONState, error) {
			return s, nil
		},
	}))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "fork"))
	require.NoError(t, g.AddEdge("fork", constants.WorkflowEnd))
	run, err := g.CompileDurable(context.Background(), workflow.DurableConfig{Store: newStore(t), Version: "v1"})
	require.NoError(t, err)
	_, err = run.Run(context.Background(), "panic", panicJSONState{}, "")
	require.Error(t, err)
	// Lock was released; the failed branch can be retried rather than hanging.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err = run.Snapshot(ctx, "panic")
	require.NoError(t, err)
}

// attemptStore 在第一次保存含 failOutput 输出的快照时失败，模拟尝试中途崩溃。
type attemptStore struct {
	durable.Store
	failOutput string
}

type parallelSnapshot struct {
	Outputs  map[string]json.RawMessage `json:"outputs"`
	Failures map[string]struct {
		Code    string `json:"code"`
		Attempt int    `json:"attempt"`
	} `json:"failures"`
	Attempt int  `json:"attempt"`
	Failed  bool `json:"failed"`
}

func (s *attemptStore) Save(ctx context.Context, id string, cp *durable.Snapshot) error {
	var state struct {
		Parallel *parallelSnapshot `json:"parallel"`
	}
	if err := json.Unmarshal(cp.Data, &state); err != nil {
		return err
	}
	if s.failOutput != "" && state.Parallel != nil && state.Parallel.Outputs[s.failOutput] != nil {
		s.failOutput = ""
		return errors.New("checkpoint save failed")
	}
	return s.Store.Save(ctx, id, cp)
}

func loadParallel(t *testing.T, store durable.Store, id string) parallelSnapshot {
	t.Helper()
	cp, err := store.Load(context.Background(), id)
	require.NoError(t, err)
	var state struct {
		Parallel *parallelSnapshot `json:"parallel"`
	}
	require.NoError(t, json.Unmarshal(cp.Data, &state))
	require.NotNil(t, state.Parallel)
	return *state.Parallel
}

func TestDurableParallelFailureAttempts(t *testing.T) {
	ctx := context.Background()
	store := &attemptStore{Store: newStore(t), failOutput: "b"}
	calls := map[string]int{}
	failA := true
	g := workflow.NewGraph[int](workflow.Config{MaxConcurrency: 1})
	require.NoError(t, g.AddParallel("fork", workflow.ParallelConfig[int]{
		Branches: []workflow.Branch[int]{
			{Name: "a", Run: func(_ context.Context, n int) (int, error) {
				calls["a"]++
				if failA {
					return n, errors.New("a unavailable")
				}
				return n + 1, nil
			}},
			{Name: "b", Run: func(_ context.Context, n int) (int, error) { calls["b"]++; return n + 2, nil }},
		},
		Clone: func(n int) int { return n }, Merge: sumBranches,
		Completion: workflow.Completion{OnBranchError: workflow.BranchIsolate},
	}))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "fork"))
	require.NoError(t, g.AddEdge("fork", constants.WorkflowEnd))
	run, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1"})
	require.NoError(t, err)

	// a 的失败已落盘，b 的输出保存失败：同一尝试内恢复只重跑 b。
	_, err = run.Run(ctx, "attempts", 10, "")
	require.ErrorContains(t, err, "checkpoint save failed")
	cp := loadParallel(t, store, "attempts")
	require.Equal(t, 1, cp.Attempt)
	require.False(t, cp.Failed)
	require.Contains(t, cp.Failures, "a")

	// a 的失败从检查点恢复，只带公开文本与分类。
	_, err = run.Run(ctx, "attempts", 999, "")
	require.ErrorContains(t, err, `parallel branch "a": internal error`)
	require.NotContains(t, err.Error(), "a unavailable")
	require.True(t, agentErrors.IsFault(err))
	require.Equal(t, map[string]int{"a": 1, "b": 2}, calls)
	cp = loadParallel(t, store, "attempts")
	require.True(t, cp.Failed)
	require.Equal(t, 1, cp.Failures["a"].Attempt)
	require.Contains(t, cp.Outputs, "b")

	// 节点整体失败后再次调用是新尝试：失败分支重跑，成功分支不重跑。
	_, err = run.Run(ctx, "attempts", 999, "")
	require.ErrorContains(t, err, "a unavailable")
	require.Equal(t, map[string]int{"a": 2, "b": 2}, calls)
	cp = loadParallel(t, store, "attempts")
	require.Equal(t, 2, cp.Attempt)
	require.Equal(t, 2, cp.Failures["a"].Attempt)

	failA = false
	done, err := run.Run(ctx, "attempts", 999, "")
	require.NoError(t, err)
	require.True(t, done.Done)
	require.Equal(t, 23, done.State)
	require.Equal(t, map[string]int{"a": 3, "b": 2}, calls)
}

// 检查点被改写成任一非法形态后恢复必须拒绝；合法失败记录作对照，证明改写本身不会被误拒。
// 改写出的失败记录是升级前格式（无 public 标记），message 为原文，恢复后不得外泄。
func TestDurableParallelRejectsCorruptCheckpoint(t *testing.T) {
	failures := func(code string, attempt int) func(map[string]json.RawMessage) {
		return func(parallel map[string]json.RawMessage) {
			parallel["failures"] = json.RawMessage(fmt.Sprintf(`{"a":{"branch":"a","code":%q,"message":"dial 10.0.0.1","attempt":%d}}`, code, attempt))
		}
	}
	cases := []struct {
		name    string
		mutate  func(map[string]json.RawMessage)
		corrupt bool
	}{
		{"缺少尝试次数", func(parallel map[string]json.RawMessage) { delete(parallel, "attempt") }, true},
		{"失败尝试为 0", failures("AGENT_EXECUTION", 0), true},
		{"失败尝试超过当前尝试", failures("AGENT_EXECUTION", 2), true},
		{"失败缺少错误码", failures("", 1), true},
		{"失败与成功重叠", func(parallel map[string]json.RawMessage) {
			failures("AGENT_EXECUTION", 1)(parallel)
			parallel["outputs"] = json.RawMessage(`{"a":2}`)
		}, true},
		{"合法失败记录", failures("AGENT_EXECUTION", 1), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := &attemptStore{Store: newStore(t), failOutput: "a"}
			g := parallelGraph(t, 1, []workflow.Branch[int]{{Name: "a", Run: func(_ context.Context, n int) (int, error) { return n + 1, nil }}}, sumBranches)
			run, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1"})
			require.NoError(t, err)
			_, err = run.Run(ctx, "edited", 1, "")
			require.ErrorContains(t, err, "checkpoint save failed")

			cp, err := store.Load(ctx, "edited")
			require.NoError(t, err)
			var data map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(cp.Data, &data))
			var parallel map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(data["parallel"], &parallel))
			tc.mutate(parallel)
			data["parallel"], err = json.Marshal(parallel)
			require.NoError(t, err)
			cp.Data, err = json.Marshal(data)
			require.NoError(t, err)
			require.NoError(t, store.Store.Save(ctx, "edited", cp))

			_, err = run.Run(ctx, "edited", 1, "")
			if tc.corrupt {
				require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err))
				return
			}
			require.ErrorContains(t, err, `parallel branch "a": internal error`)
			require.NotContains(t, err.Error(), "10.0.0.1")
		})
	}
}

// 持久路径的 branch_end 带 Failure；未派发的分支不发事件；等待与真实失败并存时上报失败而非等待；
// 结果已定后才返回的真实错误仍记为失败。
func TestDurableParallelBranchEvents(t *testing.T) {
	down := errors.New("a down")
	rejected := errors.New("b rejected")
	wait := &durable.WaitError{Path: []durable.WaitStep{{ID: "approval"}}}
	cases := []struct {
		name   string
		limit  int
		runs   []error
		late   bool
		starts []string
		ends   map[string]string
	}{
		{"失败后未派发分支无事件", 1, []error{down, nil}, false, []string{"a"}, map[string]string{"a": "internal error"}},
		{"等待与失败并存", 2, []error{down, wait}, false, []string{"a", "b"}, map[string]string{"a": "internal error"}},
		{"结果已定后的真实失败", 2, []error{down, rejected}, true, []string{"a", "b"}, map[string]string{"a": "internal error", "b": "internal error"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			release, bStarted := make(chan struct{}), make(chan struct{})
			branches := make([]workflow.Branch[int], len(tc.runs))
			for i, err := range tc.runs {
				name := string(rune('a' + i))
				branches[i] = workflow.Branch[int]{Name: name, Run: func(ctx context.Context, _ int) (int, error) {
					if i > 0 {
						// b 已启动后 a 才定局，a 的 branch_end 到达后 b 才返回，顺序才确定。
						close(bStarted)
						<-release
						if tc.late {
							<-ctx.Done()
						}
					} else if tc.limit > 1 {
						<-bStarted
					}
					return 1, err
				}}
			}
			g := parallelGraph(t, tc.limit, branches, sumBranches)
			run, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: newStore(t), Version: "v1"})
			require.NoError(t, err)
			stream, err := run.AsRunnable().Stream(ctx, workflow.RunRequest[int]{RunID: "r", Initial: 1})
			require.NoError(t, err)
			var starts []string
			ends := map[string]string{}
			var final error
			for c := range stream {
				if c.Error != nil {
					final = c.Error
				}
				e := c.Event
				if e == nil {
					continue
				}
				switch e.Type {
				case "branch_start":
					starts = append(starts, strings.TrimPrefix(e.Step, "fork/"))
				case "branch_end":
					name := strings.TrimPrefix(e.Step, "fork/")
					if e.Failure != nil {
						require.Equal(t, name, e.Failure.Branch)
						require.Equal(t, 1, e.Failure.Attempt)
						ends[name] = e.Failure.Message
					} else {
						ends[name] = ""
					}
					if name == "a" {
						close(release)
					}
				}
			}
			require.ElementsMatch(t, tc.starts, starts)
			require.Equal(t, tc.ends, ends)
			require.ErrorIs(t, final, down)
			require.Nil(t, durable.Waits(final), "真实失败不能被报告为等待")
			if tc.late {
				require.ErrorIs(t, final, rejected)
			}
		})
	}
}

type mergeView struct {
	text   string
	public string
	kind   agentErrors.Kind
	fault  bool
	retry  bool
}

func TestDurableParallelMergeSeesRestoredFailure(t *testing.T) {
	ctx := context.Background()
	sentinel := errors.New("哨兵")
	branches := []workflow.Branch[int]{
		{Name: "a", Run: func(_ context.Context, n int) (int, error) {
			return n, agentErrors.Wrap(sentinel, agentErrors.KindUnavailable, "dial 10.0.0.1")
		}},
		{Name: "b", Run: func(_ context.Context, n int) (int, error) { return n + 2, nil }},
	}

	t.Run("首次运行与恢复后 Merge 看到等价错误", func(t *testing.T) {
		var views []mergeView
		failMerge := true
		g := workflow.NewGraph[int](workflow.Config{MaxConcurrency: 1})
		require.NoError(t, g.AddParallel("fork", workflow.ParallelConfig[int]{
			Branches: branches, Clone: func(n int) int { return n },
			Completion: workflow.Completion{Mode: workflow.CompleteQuorum, N: 1, OnBranchError: workflow.BranchIsolate},
			Merge: func(ctx context.Context, n int, out []workflow.BranchResult[int]) (int, error) {
				e := out[0].Err
				views = append(views, mergeView{e.Error(), agentErrors.PublicMessage(e), agentErrors.KindOf(e), agentErrors.IsFault(e), agentErrors.IsRetryable(e)})
				if failMerge {
					return n, errors.New("merge unavailable")
				}
				return sumBranches(ctx, n, out)
			},
		}))
		require.NoError(t, g.AddEdge(constants.WorkflowStart, "fork"))
		require.NoError(t, g.AddEdge("fork", constants.WorkflowEnd))
		run, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: newStore(t), Version: "v1"})
		require.NoError(t, err)

		_, err = run.Run(ctx, "merge-view", 10, "")
		require.ErrorContains(t, err, "merge unavailable")
		failMerge = false
		done, err := run.Run(ctx, "merge-view", 999, "")
		require.NoError(t, err)
		require.True(t, done.Done)

		require.Len(t, views, 2)
		require.Equal(t, views[0], views[1], "恢复后 Merge 看到的错误与首次运行一致")
		require.Equal(t, mergeView{`parallel branch "a": internal error`, "internal error", agentErrors.KindUnavailable, true, true}, views[0])
	})

	t.Run("升级前检查点的失败原文不进入 Merge", func(t *testing.T) {
		var failureMsg string
		var view mergeView
		failMerge := true
		g := workflow.NewGraph[int](workflow.Config{MaxConcurrency: 1})
		require.NoError(t, g.AddParallel("fork", workflow.ParallelConfig[int]{
			Branches: branches, Clone: func(n int) int { return n },
			Completion: workflow.Completion{Mode: workflow.CompleteQuorum, N: 1, OnBranchError: workflow.BranchIsolate},
			Merge: func(ctx context.Context, n int, out []workflow.BranchResult[int]) (int, error) {
				failureMsg = out[0].Failure.Message
				e := out[0].Err
				view = mergeView{e.Error(), agentErrors.PublicMessage(e), agentErrors.KindOf(e), agentErrors.IsFault(e), agentErrors.IsRetryable(e)}
				if failMerge {
					return n, errors.New("merge unavailable")
				}
				return sumBranches(ctx, n, out)
			},
		}))
		require.NoError(t, g.AddEdge(constants.WorkflowStart, "fork"))
		require.NoError(t, g.AddEdge("fork", constants.WorkflowEnd))
		store := newStore(t)
		run, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1"})
		require.NoError(t, err)
		_, err = run.Run(ctx, "legacy", 10, "")
		require.ErrorContains(t, err, "merge unavailable")

		// 改写成升级前格式：没有 public 标记，message 是 err.Error() 原文。
		cp, err := store.Load(ctx, "legacy")
		require.NoError(t, err)
		var data map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(cp.Data, &data))
		var parallel map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(data["parallel"], &parallel))
		parallel["failures"] = json.RawMessage(`{"a":{"branch":"a","code":"unavailable","message":"dial 10.0.0.1","attempt":1}}`)
		data["parallel"], err = json.Marshal(parallel)
		require.NoError(t, err)
		cp.Data, err = json.Marshal(data)
		require.NoError(t, err)
		require.NoError(t, store.Save(ctx, "legacy", cp))

		failMerge = false
		done, err := run.Run(ctx, "legacy", 999, "")
		require.NoError(t, err)
		require.True(t, done.Done)
		require.Equal(t, "internal error", failureMsg, "Merge 读到的 Failure.Message")
		require.Equal(t, mergeView{`parallel branch "a": internal error`, "internal error", agentErrors.KindUnavailable, true, false}, view)
	})

	t.Run("节点失败错误保留本进程原始哨兵", func(t *testing.T) {
		run, err := parallelGraph(t, 1, branches, sumBranches).CompileDurable(ctx, workflow.DurableConfig{Store: newStore(t), Version: "v1"})
		require.NoError(t, err)
		_, err = run.Run(ctx, "sentinel", 10, "")
		require.ErrorIs(t, err, sentinel)
		require.True(t, agentErrors.IsKind(err, agentErrors.KindUnavailable))
	})
}

// Completion 纳入计划摘要：节点失败后改策略默认被拒绝；宿主以 MigrationCompatible 规则放行后，新尝试按新策略判定已保存的分支结果。
func TestDurableParallelCompletionChangeOnResume(t *testing.T) {
	isolateAll := workflow.Completion{OnBranchError: workflow.BranchIsolate}
	tests := []struct {
		name        string
		before      workflow.Completion
		after       workflow.Completion
		callsBefore map[string]int
		wantCalls   map[string]int
		wantState   int
	}{
		// b 的成功已保存，Any 立即满足；a 不再重跑。
		{"All 改 Any", isolateAll, workflow.Completion{Mode: workflow.CompleteAny, OnBranchError: workflow.BranchIsolate}, map[string]int{"a": 1, "b": 1}, map[string]int{"a": 1, "b": 1}, 12},
		// FailFast 下 a 失败后 b 被取消且未落盘，改为 Any 后新尝试重跑 a 与 b。
		{"FailFast 改 Any 隔离", workflow.Completion{}, workflow.Completion{Mode: workflow.CompleteAny, OnBranchError: workflow.BranchIsolate}, map[string]int{"a": 1}, map[string]int{"a": 2, "b": 1}, 12},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			store := newStore(t)
			calls := map[string]int{}
			build := func(c workflow.Completion, opts ...workflow.DurableOption[int]) *workflow.DurableGraph[int] {
				g := workflow.NewGraph[int](workflow.Config{MaxConcurrency: 1})
				require.NoError(t, g.AddParallel("fork", workflow.ParallelConfig[int]{
					Branches: []workflow.Branch[int]{
						{Name: "a", Run: func(_ context.Context, n int) (int, error) { calls["a"]++; return n, errors.New("a unavailable") }},
						{Name: "b", Run: func(_ context.Context, n int) (int, error) { calls["b"]++; return n + 2, nil }},
					},
					Clone: func(n int) int { return n }, Merge: sumBranches, Completion: c,
				}))
				require.NoError(t, g.AddEdge(constants.WorkflowStart, "fork"))
				require.NoError(t, g.AddEdge("fork", constants.WorkflowEnd))
				run, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1"}, opts...)
				require.NoError(t, err)
				return run
			}
			_, err := build(tt.before).Run(ctx, "completion", 10, "")
			require.ErrorContains(t, err, "a unavailable")
			old, err := store.Load(ctx, "completion")
			require.NoError(t, err)

			// 未声明迁移规则：旧检查点被拒绝，不执行任何分支。
			_, err = build(tt.after).Run(ctx, "completion", 999, "")
			require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err))
			require.Equal(t, tt.callsBefore, calls)

			// 宿主声明兼容迁移并固定旧计划摘要后放行。
			allow := workflow.WithMigrationPolicy(workflow.MigrationPolicy[int]{Rules: []workflow.MigrationRule[int]{
				{FromVersion: "v1", FromPlan: old.Plan, Kind: workflow.MigrationCompatible},
			}})
			done, err := build(tt.after, allow).Run(ctx, "completion", 999, "")
			require.NoError(t, err)
			require.True(t, done.Done)
			require.Equal(t, tt.wantState, done.State)
			require.Equal(t, tt.wantCalls, calls)
		})
	}
}
