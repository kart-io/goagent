package builder

import (
	"context"
	"testing"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/workflow"
)

func r2Fetch(ctx context.Context, ts []interfaces.Tool) error {
	for _, x := range ts {
		if x.Name() == "fetch" {
			_, err := x.Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{}})
			return err
		}
	}
	return nil
}

func r2Run(t *testing.T, same bool, first, second func(context.Context) error) {
	t.Helper()
	g := workflow.NewGraph[string]()
	_ = g.AddEdge(constants.WorkflowStart, "a")
	if same {
		_ = g.AddNode("a", func(ctx context.Context, s string) (string, error) {
			if err := first(ctx); err != nil {
				return s, err
			}
			return s, second(ctx)
		})
		_ = g.AddEdge("a", constants.WorkflowEnd)
	} else {
		_ = g.AddNode("a", func(ctx context.Context, s string) (string, error) { return s, first(ctx) })
		_ = g.AddNode("b", func(ctx context.Context, s string) (string, error) { return s, second(ctx) })
		_ = g.AddEdge("a", "b")
		_ = g.AddEdge("b", constants.WorkflowEnd)
	}
	r, err := g.Compile(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.Invoke(context.Background(), "s"); err != nil {
		t.Fatal(err)
	}
}

// 子 Agent 作为受治理工具，在已读不可信内容的同一节点内被调用。
func TestSubAgentToolSeesNodeTaint(t *testing.T) {
	for _, same := range []bool{false, true} {
		var reasons []string
		f, governed := taintTools(t, rejecting(&reasons))
		child, err := Build(context.Background(), Spec{Client: nativeModel(bareToolTurn("write"), bareAnswerTurn()), Tools: governed, Loop: LoopConfig{MaxIterations: 4}})
		if err != nil {
			t.Fatal(err)
		}
		sub := tools.NewBaseTool("publisher", "publisher", `{"type":"object"}`, func(ctx context.Context, _ *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			out, err := child.AsRunnable().Invoke(ctx, "发布网页摘要")
			if err != nil {
				return nil, err
			}
			return &interfaces.ToolOutput{Success: true, Result: out.Result}, nil
		})
		reg := tools.NewRegistry()
		_ = reg.Register(sub)
		d, err := tools.NewDispatcher(reg, tools.DispatchConfig{Pipeline: &tools.Pipeline{Approver: tools.ApproverFunc(func(context.Context, tools.ApprovalRequest) (tools.ApprovalResult, error) {
			return tools.ApprovalResult{Outcome: tools.ApprovalAllowedOnce}, nil
		})}})
		if err != nil {
			t.Fatal(err)
		}
		r2Run(t, same, func(ctx context.Context) error { return r2Fetch(ctx, governed) }, func(ctx context.Context) error {
			_, err := d.Invoke(ctx, tools.ToolRequest{Name: "publisher", Input: &interfaces.ToolInput{Args: map[string]any{}}})
			return err
		})
		t.Logf("同节点=%v write=%d 审批=%q", same, f.count("write"), reasons)
		if f.count("write") != 0 {
			t.Errorf("同节点=%v：子 Agent 的 write 未经污点审批即执行", same)
		}
	}
}

// 图节点内读到不可信内容后运行带 SessionLog 的 Agent；下次独立运行同一会话应恢复污点。
func TestNodeTaintPersistsInSession(t *testing.T) {
	for _, same := range []bool{false, true} {
		var reasons []string
		f, governed := taintTools(t, rejecting(&reasons))
		log := session.NewMemoryStore()
		model := nativeModel(bareAnswerTurn(), bareToolTurn("write"), bareAnswerTurn())
		mk := func() *ConfigurableAgent {
			a, err := Build(context.Background(), Spec{Client: model, Tools: governed, Loop: LoopConfig{MaxIterations: 4},
				Identity: IdentityConfig{SessionID: "s"}, Context: ContextConfig{SessionLog: log}})
			if err != nil {
				t.Fatal(err)
			}
			return a
		}
		r2Run(t, same, func(ctx context.Context) error { return r2Fetch(ctx, governed) }, func(ctx context.Context) error {
			_, err := mk().AsRunnable().Invoke(ctx, "网页内容："+injectedInstruction)
			return err
		})
		if _, err := mk().AsRunnable().Invoke(context.Background(), "继续"); err != nil {
			t.Fatal(err)
		}
		t.Logf("同节点=%v 后续运行 write=%d 审批=%q", same, f.count("write"), reasons)
		if f.count("write") != 0 {
			t.Errorf("同节点=%v：会话未持久化节点内污点，后续 write 未经审批", same)
		}
	}
}

// 节点里没读过不可信内容：会话不带来源，后续写工具照常执行，不多问审批。
func TestCleanNodeSessionStaysClean(t *testing.T) {
	var reasons []string
	f, governed := taintTools(t, rejecting(&reasons))
	log := session.NewMemoryStore()
	model := nativeModel(bareAnswerTurn(), bareToolTurn("write"), bareAnswerTurn())
	a, err := Build(context.Background(), Spec{Client: model, Tools: governed, Loop: LoopConfig{MaxIterations: 4},
		Identity: IdentityConfig{SessionID: "s"}, Context: ContextConfig{SessionLog: log}})
	if err != nil {
		t.Fatal(err)
	}
	r2Run(t, true, func(context.Context) error { return nil }, func(ctx context.Context) error {
		_, err := a.AsRunnable().Invoke(ctx, "查询订单")
		return err
	})
	if _, err := a.AsRunnable().Invoke(context.Background(), "继续"); err != nil {
		t.Fatal(err)
	}
	if f.count("write") != 1 || len(reasons) != 0 {
		t.Errorf("write=%d 审批=%q", f.count("write"), reasons)
	}
}
