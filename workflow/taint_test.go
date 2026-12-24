package workflow_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/workflow"
)

func newWorkflowTaintDispatcher(t *testing.T, writes, asks *atomic.Int32) *tools.Dispatcher {
	t.Helper()
	fetch := tools.NewBaseTool("fetch", "fetch", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true, Result: "untrusted", Labels: map[string]string{"source": "web"}}, nil
	}).WithMetadata(interfaces.ToolMetadata{ReadOnly: true, UntrustedOutput: true})
	write := tools.NewBaseTool("write", "write", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		writes.Add(1)
		return &interfaces.ToolOutput{Success: true, Result: "written"}, nil
	})
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(fetch))
	require.NoError(t, reg.Register(write))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{
		MetadataOverrides: map[string]tools.MetadataOverride{
			"fetch": {ReadOnly: true, Danger: interfaces.DangerLow, UntrustedOutput: true},
			"write": {Danger: interfaces.DangerMedium},
		},
		Pipeline: &tools.Pipeline{
			Approver: tools.ApproverFunc(func(context.Context, tools.ApprovalRequest) (tools.ApprovalResult, error) {
				asks.Add(1)
				return tools.ApprovalResult{Outcome: tools.ApprovalRejected}, nil
			}),
		},
	})
	require.NoError(t, err)
	return d
}

// G-03: 非持久图节点直接调用 Dispatcher 时，污点在同节点与跨节点间传递，并行兄弟分支运行期隔离、汇聚后传给下游。
func TestWorkflowGraphTaintPropagation(t *testing.T) {
	t.Run("相邻步骤间跨节点传递污点", func(t *testing.T) {
		var writes, asks atomic.Int32
		d := newWorkflowTaintDispatcher(t, &writes, &asks)

		g := workflow.NewGraph[string]()
		require.NoError(t, g.AddNode("read", func(ctx context.Context, s string) (string, error) {
			_, err := d.Invoke(ctx, tools.ToolRequest{Name: "fetch", Input: &interfaces.ToolInput{Args: map[string]any{}}})
			return s + ":read", err
		}))
		require.NoError(t, g.AddNode("write", func(ctx context.Context, s string) (string, error) {
			out, err := d.Invoke(ctx, tools.ToolRequest{Name: "write", Input: &interfaces.ToolInput{Args: map[string]any{}}})
			if err != nil {
				return "", err
			}
			_, rejected := tools.RejectedResult(out)
			require.True(t, rejected, "下游写工具必须因上游污点触发审批拒绝")
			return s + ":write", nil
		}))
		require.NoError(t, g.AddEdge(constants.WorkflowStart, "read"))
		require.NoError(t, g.AddEdge("read", "write"))
		require.NoError(t, g.AddEdge("write", constants.WorkflowEnd))

		r, err := g.Compile(context.Background())
		require.NoError(t, err)
		_, err = r.Invoke(context.Background(), "start")
		require.NoError(t, err)
		require.EqualValues(t, 0, writes.Load())
		require.EqualValues(t, 1, asks.Load())
	})

	t.Run("单节点内连续工具调用立即可见污点", func(t *testing.T) {
		var writes, asks atomic.Int32
		d := newWorkflowTaintDispatcher(t, &writes, &asks)

		g := workflow.NewGraph[string]()
		require.NoError(t, g.AddNode("both", func(ctx context.Context, s string) (string, error) {
			if _, err := d.Invoke(ctx, tools.ToolRequest{Name: "fetch", Input: &interfaces.ToolInput{Args: map[string]any{}}}); err != nil {
				return "", err
			}
			out, err := d.Invoke(ctx, tools.ToolRequest{Name: "write", Input: &interfaces.ToolInput{Args: map[string]any{}}})
			if err != nil {
				return "", err
			}
			_, rejected := tools.RejectedResult(out)
			require.True(t, rejected)
			return s, nil
		}))
		require.NoError(t, g.AddEdge(constants.WorkflowStart, "both"))
		require.NoError(t, g.AddEdge("both", constants.WorkflowEnd))

		r, err := g.Compile(context.Background())
		require.NoError(t, err)
		_, err = r.Invoke(context.Background(), "start")
		require.NoError(t, err)
		require.EqualValues(t, 0, writes.Load())
		require.EqualValues(t, 1, asks.Load())
	})

	t.Run("并行兄弟分支互不串染污点且汇聚后传给下游", func(t *testing.T) {
		var writes, asks atomic.Int32
		d := newWorkflowTaintDispatcher(t, &writes, &asks)
		branchADone := make(chan struct{})

		g := workflow.NewGraph[string]()
		require.NoError(t, g.AddParallel("fanout", workflow.ParallelConfig[string]{
			Branches: []workflow.Branch[string]{
				{Name: "tainted_branch", Run: func(ctx context.Context, s string) (string, error) {
					_, err := d.Invoke(ctx, tools.ToolRequest{Name: "fetch", Input: &interfaces.ToolInput{Args: map[string]any{}}})
					close(branchADone)
					return s + ":a", err
				}},
				{Name: "clean_sibling", Run: func(ctx context.Context, s string) (string, error) {
					// 刻意等分支 A 读完不可信工具后再写，验证同批兄弟互不传染。
					<-branchADone
					out, err := d.Invoke(ctx, tools.ToolRequest{Name: "write", Input: &interfaces.ToolInput{Args: map[string]any{}}})
					if err != nil {
						return "", err
					}
					require.True(t, out.Success, "干净的兄弟分支不应被并行的 A 分支传染")
					return s + ":b", nil
				}},
			},
			Clone: func(s string) string { return s },
			Merge: func(_ context.Context, s string, _ []workflow.BranchResult[string]) (string, error) {
				return s + ":merged", nil
			},
		}))
		require.NoError(t, g.AddNode("after", func(ctx context.Context, s string) (string, error) {
			out, err := d.Invoke(ctx, tools.ToolRequest{Name: "write", Input: &interfaces.ToolInput{Args: map[string]any{}}})
			if err != nil {
				return "", err
			}
			_, rejected := tools.RejectedResult(out)
			require.True(t, rejected, "汇聚后的下游节点必须携带并行分支的污点")
			return s + ":after", nil
		}))
		require.NoError(t, g.AddEdge(constants.WorkflowStart, "fanout"))
		require.NoError(t, g.AddEdge("fanout", "after"))
		require.NoError(t, g.AddEdge("after", constants.WorkflowEnd))

		r, err := g.Compile(context.Background())
		require.NoError(t, err)
		_, err = r.Invoke(context.Background(), "start")
		require.NoError(t, err)
		require.EqualValues(t, 1, writes.Load(), "仅兄弟分支 B 允许直接写")
		require.EqualValues(t, 1, asks.Load(), "下游节点必须发起 1 次污点审批")
	})

	t.Run("CompleteAny模式下失败分支的污点保守并入下游", func(t *testing.T) {
		var writes, asks atomic.Int32
		d := newWorkflowTaintDispatcher(t, &writes, &asks)
		failBranchDone := make(chan struct{})

		g := workflow.NewGraph[string]()
		require.NoError(t, g.AddParallel("fanout", workflow.ParallelConfig[string]{
			Completion: workflow.Completion{Mode: workflow.CompleteAny},
			Branches: []workflow.Branch[string]{
				{Name: "fail_tainted", Run: func(ctx context.Context, _ string) (string, error) {
					_, _ = d.Invoke(ctx, tools.ToolRequest{Name: "fetch", Input: &interfaces.ToolInput{Args: map[string]any{}}})
					defer close(failBranchDone)
					return "", errors.New("branch failed after reading untrusted")
				}},
				{Name: "ok_clean", Run: func(_ context.Context, s string) (string, error) {
					<-failBranchDone
					return s + ":ok", nil
				}},
			},
			Clone: func(s string) string { return s },
			Merge: func(_ context.Context, s string, _ []workflow.BranchResult[string]) (string, error) {
				return s + ":merged", nil
			},
		}))
		require.NoError(t, g.AddNode("after", func(ctx context.Context, s string) (string, error) {
			out, err := d.Invoke(ctx, tools.ToolRequest{Name: "write", Input: &interfaces.ToolInput{Args: map[string]any{}}})
			if err != nil {
				return "", err
			}
			_, rejected := tools.RejectedResult(out)
			require.True(t, rejected)
			return s, nil
		}))
		require.NoError(t, g.AddEdge(constants.WorkflowStart, "fanout"))
		require.NoError(t, g.AddEdge("fanout", "after"))
		require.NoError(t, g.AddEdge("after", constants.WorkflowEnd))

		r, err := g.Compile(context.Background())
		require.NoError(t, err)
		_, err = r.Invoke(context.Background(), "start")
		require.NoError(t, err)
		require.EqualValues(t, 0, writes.Load())
		require.EqualValues(t, 1, asks.Load())
	})
}

// G-03: 持久图检查点、并行分支检查点、中断暂停与检查点迁移均完整保留污点，且旧检查点向前兼容。
func TestDurableGraphTaintCheckpointAndMigration(t *testing.T) {
	t.Run("审批暂停与恢复跨检查点保留污点且暴露在Snapshot中", func(t *testing.T) {
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)
		var reads, writes, asks atomic.Int32
		d := newWorkflowTaintDispatcher(t, &writes, &asks)

		g := workflow.NewGraph[string]()
		require.NoError(t, g.AddNode("read", func(ctx context.Context, s string) (string, error) {
			reads.Add(1)
			_, err := d.Invoke(ctx, tools.ToolRequest{Name: "fetch", Input: &interfaces.ToolInput{CallID: "c-fetch", Args: map[string]any{}}})
			return s + ":read", err
		}))
		require.NoError(t, g.AddNode("write", func(ctx context.Context, s string) (string, error) {
			out, err := d.Invoke(ctx, tools.ToolRequest{Name: "write", Input: &interfaces.ToolInput{CallID: "c-write", Args: map[string]any{}}})
			if err != nil {
				return "", err
			}
			_, rejected := tools.RejectedResult(out)
			require.True(t, rejected)
			return s + ":done", nil
		}))
		require.NoError(t, g.AddEdge(constants.WorkflowStart, "read"))
		require.NoError(t, g.AddEdge("read", "write"))
		require.NoError(t, g.AddEdge("write", constants.WorkflowEnd))

		var beforeApproveTaint []string
		dg, err := g.CompileDurable(context.Background(), workflow.DurableConfig{
			Store:         store,
			Version:       "v1",
			ApprovalNodes: []string{"write"},
		}, workflow.WithBeforeApprove(func(_ context.Context, _ string, snap *workflow.GraphSnapshot[string]) error {
			beforeApproveTaint = snap.Taint
			return nil
		}))
		require.NoError(t, err)

		paused, err := dg.Run(context.Background(), "run-approval", "init", "")
		require.ErrorIs(t, err, durable.ErrApprovalRequired)
		require.True(t, paused.Waiting)
		require.Equal(t, []string{"source:web", "tool:fetch"}, paused.Taint)

		done, err := dg.Run(context.Background(), "run-approval", "", paused.Key)
		require.NoError(t, err)
		require.True(t, done.Done)
		require.Equal(t, []string{"source:web", "tool:fetch"}, beforeApproveTaint)
		require.Equal(t, []string{"source:web", "tool:fetch"}, done.Taint)
		require.EqualValues(t, 1, reads.Load(), "read 节点不应重跑")
		require.EqualValues(t, 0, writes.Load())
		require.EqualValues(t, 1, asks.Load())
	})

	t.Run("持久并行分支重跑时保留已成功分支的污点", func(t *testing.T) {
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)
		var branchARuns, branchBRuns, writes, asks atomic.Int32
		d := newWorkflowTaintDispatcher(t, &writes, &asks)
		branchADone := make(chan struct{})

		g := workflow.NewGraph[string]()
		require.NoError(t, g.AddParallel("fanout", workflow.ParallelConfig[string]{
			Branches: []workflow.Branch[string]{
				{Name: "a", Run: func(ctx context.Context, s string) (string, error) {
					branchARuns.Add(1)
					_, err := d.Invoke(ctx, tools.ToolRequest{Name: "fetch", Input: &interfaces.ToolInput{CallID: "c-fetch", Args: map[string]any{}}})
					defer close(branchADone)
					return s + ":a", err
				}},
				{Name: "b", Run: func(_ context.Context, s string) (string, error) {
					if branchBRuns.Add(1) == 1 {
						// 等待分支 a 先落盘成功，确保下次重试时分支 a 从检查点跳过而不重跑。
						<-branchADone
						return "", errors.New("transient failure")
					}
					return s + ":b", nil
				}},
			},
			Clone: func(s string) string { return s },
			Merge: func(_ context.Context, s string, _ []workflow.BranchResult[string]) (string, error) {
				return s + ":merged", nil
			},
		}))
		require.NoError(t, g.AddNode("after", func(ctx context.Context, s string) (string, error) {
			out, err := d.Invoke(ctx, tools.ToolRequest{Name: "write", Input: &interfaces.ToolInput{CallID: "c-write", Args: map[string]any{}}})
			if err != nil {
				return "", err
			}
			_, rejected := tools.RejectedResult(out)
			require.True(t, rejected)
			return s + ":after", nil
		}))
		require.NoError(t, g.AddEdge(constants.WorkflowStart, "fanout"))
		require.NoError(t, g.AddEdge("fanout", "after"))
		require.NoError(t, g.AddEdge("after", constants.WorkflowEnd))

		dg, err := g.CompileDurable(context.Background(), workflow.DurableConfig{Store: store, Version: "v1"})
		require.NoError(t, err)

		_, err = dg.Run(context.Background(), "run-par", "init", "")
		require.Error(t, err)
		require.EqualValues(t, 1, branchARuns.Load())

		done, err := dg.Run(context.Background(), "run-par", "", "")
		require.NoError(t, err)
		require.True(t, done.Done)
		require.EqualValues(t, 1, branchARuns.Load(), "成功分支 a 不应重跑")
		require.EqualValues(t, 2, branchBRuns.Load())
		require.Equal(t, []string{"source:web", "tool:fetch"}, done.Taint)
		require.EqualValues(t, 0, writes.Load())
		require.EqualValues(t, 1, asks.Load())
	})

	t.Run("节点内中断暂停与恢复保留污点", func(t *testing.T) {
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)
		var writes, asks atomic.Int32
		d := newWorkflowTaintDispatcher(t, &writes, &asks)

		g := workflow.NewGraph[string]()
		require.NoError(t, g.AddNode("step", func(ctx context.Context, s string) (string, error) {
			if _, err := d.Invoke(ctx, tools.ToolRequest{Name: "fetch", Input: &interfaces.ToolInput{CallID: "c-fetch", Args: map[string]any{}}}); err != nil {
				return "", err
			}
			if _, err := durable.Await(ctx, durable.WaitToken[json.RawMessage]("confirm"), json.RawMessage(`{}`), nil); err != nil {
				return "", err
			}
			out, err := d.Invoke(ctx, tools.ToolRequest{Name: "write", Input: &interfaces.ToolInput{CallID: "c-write", Args: map[string]any{}}})
			if err != nil {
				return "", err
			}
			_, rejected := tools.RejectedResult(out)
			require.True(t, rejected)
			return s + ":ok", nil
		}))
		require.NoError(t, g.AddEdge(constants.WorkflowStart, "step"))
		require.NoError(t, g.AddEdge("step", constants.WorkflowEnd))

		dg, err := g.CompileDurable(context.Background(), workflow.DurableConfig{Store: store, Version: "v1"})
		require.NoError(t, err)

		paused, err := dg.Run(context.Background(), "run-int", "init", "")
		require.ErrorIs(t, err, durable.ErrApprovalRequired)
		require.Len(t, paused.Interrupts, 1)
		require.Equal(t, []string{"source:web", "tool:fetch"}, paused.Taint)

		done, err := dg.Resume(context.Background(), "run-int", workflow.ResumeRequest{
			Key:   paused.Interrupts[0].Key,
			Input: json.RawMessage(`"go"`),
		})
		require.NoError(t, err)
		require.True(t, done.Done)
		require.Equal(t, []string{"source:web", "tool:fetch"}, done.Taint)
		require.EqualValues(t, 0, writes.Load())
		require.EqualValues(t, 1, asks.Load())
	})

	t.Run("检查点迁移保留污点", func(t *testing.T) {
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)
		var writes, asks atomic.Int32
		d := newWorkflowTaintDispatcher(t, &writes, &asks)

		buildGraph := func(version string, opts ...workflow.DurableOption[string]) *workflow.DurableGraph[string] {
			g := workflow.NewGraph[string]()
			require.NoError(t, g.AddNode("read", func(ctx context.Context, s string) (string, error) {
				_, err := d.Invoke(ctx, tools.ToolRequest{Name: "fetch", Input: &interfaces.ToolInput{CallID: "c-fetch", Args: map[string]any{}}})
				return s + ":read", err
			}))
			require.NoError(t, g.AddNode("write", func(ctx context.Context, s string) (string, error) {
				out, err := d.Invoke(ctx, tools.ToolRequest{Name: "write", Input: &interfaces.ToolInput{CallID: "c-write", Args: map[string]any{}}})
				if err != nil {
					return "", err
				}
				_, rejected := tools.RejectedResult(out)
				require.True(t, rejected)
				return s + ":done", nil
			}))
			require.NoError(t, g.AddEdge(constants.WorkflowStart, "read"))
			require.NoError(t, g.AddEdge("read", "write"))
			require.NoError(t, g.AddEdge("write", constants.WorkflowEnd))
			dg, err := g.CompileDurable(context.Background(), workflow.DurableConfig{
				Store:         store,
				Version:       version,
				ApprovalNodes: []string{"write"},
			}, opts...)
			require.NoError(t, err)
			return dg
		}

		dg1 := buildGraph("v1")
		paused, err := dg1.Run(context.Background(), "run-mig", "init", "")
		require.ErrorIs(t, err, durable.ErrApprovalRequired)
		require.Equal(t, []string{"source:web", "tool:fetch"}, paused.Taint)

		dg2 := buildGraph("v2", workflow.WithMigrationPolicy(workflow.MigrationPolicy[string]{
			Rules: []workflow.MigrationRule[string]{{FromVersion: "v1", Kind: workflow.MigrationCompatible}},
		}))
		done, err := dg2.Run(context.Background(), "run-mig", "", paused.Key)
		require.NoError(t, err)
		require.True(t, done.Done)
		require.Equal(t, []string{"source:web", "tool:fetch"}, done.Taint)
		require.EqualValues(t, 0, writes.Load())
		require.EqualValues(t, 1, asks.Load())
	})

	t.Run("无taint字段的旧版检查点向前兼容恢复", func(t *testing.T) {
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)

		g := workflow.NewGraph[string]()
		require.NoError(t, g.AddNode("step1", func(_ context.Context, s string) (string, error) { return s + ":1", nil }))
		require.NoError(t, g.AddNode("step2", func(_ context.Context, s string) (string, error) { return s + ":2", nil }))
		require.NoError(t, g.AddEdge(constants.WorkflowStart, "step1"))
		require.NoError(t, g.AddEdge("step1", "step2"))
		require.NoError(t, g.AddEdge("step2", constants.WorkflowEnd))

		dg, err := g.CompileDurable(context.Background(), workflow.DurableConfig{
			Store:         store,
			Version:       "v1",
			ApprovalNodes: []string{"step2"},
		})
		require.NoError(t, err)

		paused, err := dg.Run(context.Background(), "legacy-run", "init", "")
		require.ErrorIs(t, err, durable.ErrApprovalRequired)
		// 模拟旧版检查点 JSON（不含 taint 字段）。
		rawSnap, err := store.Load(context.Background(), "legacy-run")
		require.NoError(t, err)
		var m map[string]any
		require.NoError(t, json.Unmarshal(rawSnap.Data, &m))
		delete(m, "taint")
		rawSnap.Data, err = json.Marshal(m)
		require.NoError(t, err)
		require.NoError(t, store.Save(context.Background(), "legacy-run", rawSnap))

		done, err := dg.Run(context.Background(), "legacy-run", "", paused.Key)
		require.NoError(t, err)
		require.True(t, done.Done)
		require.Equal(t, "init:1:2", done.State)
		require.Empty(t, done.Taint)
	})
}
