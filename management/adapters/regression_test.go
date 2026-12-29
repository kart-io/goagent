package adapters

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	mg "github.com/kart-io/goagent/management"
	"github.com/kart-io/goagent/workflow"
)

func TestReviewGraphLostConfirmationAtNextGate(t *testing.T) {
	ctx := context.Background()
	store, e := durable.NewFileStore(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	g := workflow.NewGraph[int]()
	for _, n := range []string{"a", "b"} {
		if e = g.AddNode(n, func(_ context.Context, s int) (int, error) { return s + 1, nil }); e != nil {
			t.Fatal(e)
		}
	}
	for _, x := range [][2]string{{constants.WorkflowStart, "a"}, {"a", "b"}, {"b", constants.WorkflowEnd}} {
		if e = g.AddEdge(x[0], x[1]); e != nil {
			t.Fatal(e)
		}
	}
	compiled, e := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1", ApprovalNodes: []string{"a", "b"}}, workflow.WithResumeHandler(func(_ context.Context, _ string, s *workflow.GraphSnapshot[int], _ json.RawMessage) (int, error) {
		return s.State, nil
	}))
	if e != nil {
		t.Fatal(e)
	}
	first, _ := compiled.Run(ctx, "task", 0, "")
	answer := mg.ApprovalAnswer{ApprovalID: "ap", Decision: "approve", IntentHash: "intent"}
	raw, _ := json.Marshal(answer)
	second, _ := compiled.Resume(ctx, "task", workflow.ResumeRequest{Key: first.Key, Input: raw})
	if second == nil || !second.Waiting || second.Key == first.Key {
		t.Fatal("did not advance to next gate")
	}
	adapter := graph[int]{g: compiled, initial: func(json.RawMessage) (int, error) { return 0, nil }, r: mg.Resources{ApprovalReader: func(context.Context, string) (mg.Approval, error) {
		return mg.Approval{TaskID: "task", Decision: "approve", State: "approved", Wait: mg.WaitPoint{Key: first.Key}}, nil
	}}}
	_, e = adapter.Run(ctx, mg.RunSpec{Task: mg.Task{Meta: mg.Meta{ID: "task"}, RunID: "task", Input: []byte(`0`)}, ResumeInputs: map[string]string{first.Key: string(raw)}})
	if e != nil {
		t.Fatalf("old decision accepted but management confirmation lost; expected current wait, got %v", e)
	}
}

func TestReviewGraphInputValidation(t *testing.T) {
	ctx := context.Background()
	store, e := durable.NewFileStore(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	g := workflow.NewGraph[int]()
	g.AddNode("ask", func(ctx context.Context, s int) (int, error) {
		_, e := durable.Await(ctx, durable.WaitToken[json.RawMessage]("amount"), json.RawMessage(`{}`), func(raw json.RawMessage) error { return fmt.Errorf("invalid amount") })
		return s, e
	})
	g.AddEdge(constants.WorkflowStart, "ask")
	g.AddEdge("ask", constants.WorkflowEnd)
	compiled, e := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1"})
	if e != nil {
		t.Fatal(e)
	}
	adapter := graph[int]{g: compiled, initial: func(json.RawMessage) (int, error) { return 0, nil }}
	spec := mg.RunSpec{Task: mg.Task{Meta: mg.Meta{ID: "task"}, RunID: "task", Input: []byte(`0`)}}
	first, e := adapter.Run(ctx, spec)
	if e != nil {
		t.Fatal(e)
	}
	spec.ResumeInputs = map[string]string{first.Waits[0].Key: `-1`}
	result, e := adapter.Run(ctx, spec)
	if e != nil || result.Outcome != "waiting" || len(result.Waits) != 1 || !result.Waits[0].Rejected {
		t.Fatalf("validation must preserve rejected wait, got outcome=%q waits=%+v err=%v", result.Outcome, result.Waits, e)
	}
}

// 并行分支各自等待输入时，只回答甲且被校验拒绝，乙的等待点不能标为被拒绝。
func TestGraphRejectsOnlyAnsweredWait(t *testing.T) {
	ctx := context.Background()
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ask := func(name string) workflow.Branch[int] {
		return workflow.Branch[int]{Name: name, Run: func(ctx context.Context, n int) (int, error) {
			_, err := durable.Await(ctx, durable.WaitToken[json.RawMessage]("金额"), json.RawMessage(`{"分支":"`+name+`"}`), func(json.RawMessage) error { return errors.New("金额必须为正数") })
			return n, err
		}}
	}
	g := workflow.NewGraph[int](workflow.Config{MaxConcurrency: 2})
	require.NoError(t, g.AddParallel("并行", workflow.ParallelConfig[int]{
		Branches: []workflow.Branch[int]{ask("甲"), ask("乙")},
		Clone:    func(n int) int { return n },
		Merge:    func(_ context.Context, n int, _ []workflow.BranchResult[int]) (int, error) { return n, nil },
	}))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "并行"))
	require.NoError(t, g.AddEdge("并行", constants.WorkflowEnd))
	compiled, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1"})
	require.NoError(t, err)
	adapter := graph[int]{g: compiled, initial: func(json.RawMessage) (int, error) { return 0, nil }}
	spec := mg.RunSpec{Task: mg.Task{Meta: mg.Meta{ID: "任务"}, RunID: "任务", Input: []byte(`0`)}}
	first, err := adapter.Run(ctx, spec)
	require.NoError(t, err)
	require.Len(t, first.Waits, 2)
	answered := first.Waits[1].ID
	spec.ResumeInputs = map[string]string{first.Waits[1].Key: `-1`}
	result, err := adapter.Run(ctx, spec)
	require.NoError(t, err)
	require.Len(t, result.Waits, 2)
	for _, point := range result.Waits {
		require.Equal(t, point.ID == answered, point.Rejected, string(point.Info))
	}
}
