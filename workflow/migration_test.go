package workflow_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/workflow"
)

func TestDurableGraphMigrationCompatibleMidNodeApprovalAndInterrupt(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)

	// v1: node "work" requires approval and performs a durable child operation.
	childCalls := 0
	makeGraph := func(delta int) *workflow.Graph[int] {
		g := workflow.NewGraph[int]()
		require.NoError(t, g.AddNode("work", func(ctx context.Context, n int) (int, error) {
			rec, err := durable.Do(ctx, "step-a", json.RawMessage(`{"op":"a"}`), durable.OperationPolicy{}, func(context.Context) (json.RawMessage, error) {
				childCalls++
				return json.RawMessage(`10`), nil
			})
			if err != nil {
				return 0, err
			}
			var v int
			if err := json.Unmarshal(rec.Value, &v); err != nil {
				return 0, err
			}
			ans, err := durable.Await(ctx, durable.WaitToken[json.RawMessage]("confirm"), json.RawMessage(`{"q":"ok?"}`), nil)
			if err != nil {
				return 0, err
			}
			var extra int
			if err := json.Unmarshal(ans, &extra); err != nil {
				return 0, err
			}
			return n + v + extra + delta, nil
		}))
		require.NoError(t, g.AddEdge(constants.WorkflowStart, "work"))
		require.NoError(t, g.AddEdge("work", constants.WorkflowEnd))
		return g
	}

	dV1, err := makeGraph(1).CompileDurable(ctx, workflow.DurableConfig{
		Store:         store,
		Version:       "v1",
		ApprovalNodes: []string{"work"},
	})
	require.NoError(t, err)

	// Pause at approval wait under v1.
	waitApproval, err := dV1.Run(ctx, "run-1", 5, "")
	require.ErrorIs(t, err, durable.ErrApprovalRequired)
	require.True(t, waitApproval.Waiting)

	// Approve under v1, then pause at mid-node Await after child op completes.
	waitInterrupt, err := dV1.Run(ctx, "run-1", 0, waitApproval.Key)
	require.ErrorIs(t, err, durable.ErrApprovalRequired)
	require.Len(t, waitInterrupt.Interrupts, 1)
	require.Equal(t, 1, childCalls)

	// Without migration policy, v2 refuses the v1 checkpoint.
	dV2NoMig, err := makeGraph(2).CompileDurable(ctx, workflow.DurableConfig{
		Store:         store,
		Version:       "v2",
		ApprovalNodes: []string{"work"},
		Components:    map[string]string{"prompt": "v2"},
	})
	require.NoError(t, err)
	_, err = dV2NoMig.Resume(ctx, "run-1", workflow.ResumeRequest{Key: waitInterrupt.Interrupts[0].Key, Input: json.RawMessage(`3`)})
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err))

	// Diagnose without policy reports blocked; with policy reports migratable (read-only).
	dV2, err := makeGraph(2).CompileDurable(ctx, workflow.DurableConfig{
		Store:         store,
		Version:       "v2",
		ApprovalNodes: []string{"work"},
		Components:    map[string]string{"prompt": "v2"},
	}, workflow.WithMigrationPolicy(workflow.MigrationPolicy[int]{
		Rules: []workflow.MigrationRule[int]{
			{FromVersion: "v1", Kind: workflow.MigrationCompatible},
		},
	}))
	require.NoError(t, err)

	dV2ReadOnly, err := makeGraph(2).CompileDurable(ctx, workflow.DurableConfig{
		Store:         graphDiagnosticReadOnly{store},
		Version:       "v2",
		ApprovalNodes: []string{"work"},
		Components:    map[string]string{"prompt": "v2"},
	}, workflow.WithMigrationPolicy(workflow.MigrationPolicy[int]{
		Rules: []workflow.MigrationRule[int]{
			{FromVersion: "v1", Kind: workflow.MigrationCompatible},
		},
	}))
	require.NoError(t, err)
	diag, err := dV2ReadOnly.Diagnose(ctx, "run-1")
	require.NoError(t, err)
	require.Equal(t, "migratable", diag.Status)
	require.Empty(t, diag.Blockers)
	require.Contains(t, diag.Actions, "resume_to_migrate_checkpoint")

	// Snapshot previews the migratable checkpoint without mutating the store.
	preview, err := dV2.Snapshot(ctx, "run-1")
	require.NoError(t, err)
	require.True(t, preview.Waiting)
	require.Len(t, preview.Interrupts, 1)
	require.Equal(t, waitInterrupt.Interrupts[0].Key, preview.Interrupts[0].Key)
	rawBeforeRun, err := store.Load(ctx, "run-1")
	require.NoError(t, err)
	require.Equal(t, "v1", rawBeforeRun.Version)

	// Resume under v2: migrates in-place, preserves cp.Key, replays child op without re-running it.
	done, err := dV2.Resume(ctx, "run-1", workflow.ResumeRequest{Key: waitInterrupt.Interrupts[0].Key, Input: json.RawMessage(`3`)})
	require.NoError(t, err)
	require.True(t, done.Done)
	require.Equal(t, 5+10+3+2, done.State)
	require.Equal(t, 1, childCalls, "completed child operation must replay rather than rerun")
}

func TestDurableGraphMigrationBreakingBoundaryVsMidNode(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)

	type stateV1 struct {
		Value int `json:"value"`
	}
	type stateV2 struct {
		Value int    `json:"value"`
		Label string `json:"label"`
	}

	// v1 graph: step1 -> step2 (approval)
	gV1 := workflow.NewGraph[stateV1]()
	require.NoError(t, gV1.AddNode("step1", func(_ context.Context, s stateV1) (stateV1, error) {
		s.Value += 10
		return s, nil
	}))
	require.NoError(t, gV1.AddNode("step2", func(_ context.Context, s stateV1) (stateV1, error) {
		s.Value += 1
		return s, nil
	}))
	require.NoError(t, gV1.AddEdge(constants.WorkflowStart, "step1"))
	require.NoError(t, gV1.AddEdge("step1", "step2"))
	require.NoError(t, gV1.AddEdge("step2", constants.WorkflowEnd))

	dV1, err := gV1.CompileDurable(ctx, workflow.DurableConfig{
		Store:         store,
		Version:       "v1",
		ApprovalNodes: []string{"step2"},
	})
	require.NoError(t, err)

	// Run 1 pauses mid-node at step2 approval (cp.Key != "").
	_, err = dV1.Run(ctx, "mid-node", stateV1{Value: 1}, "")
	require.ErrorIs(t, err, durable.ErrApprovalRequired)

	// Run 2 simulates a clean node-boundary checkpoint (routing=true after step1, cp.Key == "").
	cpBoundary, err := store.Load(ctx, "mid-node")
	require.NoError(t, err)
	boundaryData, err := json.Marshal(map[string]any{
		"node":    "step1",
		"routing": true,
		"state":   stateV1{Value: 11},
	})
	require.NoError(t, err)
	require.NoError(t, store.Save(ctx, "boundary", &durable.Snapshot{
		Version: cpBoundary.Version,
		Plan:    cpBoundary.Plan,
		RunID:   "boundary",
		Next:    1,
		Data:    boundaryData,
	}))

	// v2 graph renames step1->stage1, step2->stage2 and evolves stateV1->stateV2.
	gV2 := workflow.NewGraph[stateV2]()
	require.NoError(t, gV2.AddNode("stage1", func(_ context.Context, s stateV2) (stateV2, error) {
		s.Value += 100
		return s, nil
	}))
	require.NoError(t, gV2.AddNode("stage2", func(_ context.Context, s stateV2) (stateV2, error) {
		s.Value += 2
		return s, nil
	}))
	require.NoError(t, gV2.AddEdge(constants.WorkflowStart, "stage1"))
	require.NoError(t, gV2.AddEdge("stage1", "stage2"))
	require.NoError(t, gV2.AddEdge("stage2", constants.WorkflowEnd))

	dV2, err := gV2.CompileDurable(ctx, workflow.DurableConfig{
		Store:   store,
		Version: "v2",
	}, workflow.WithMigrationPolicy(workflow.MigrationPolicy[stateV2]{
		Rules: []workflow.MigrationRule[stateV2]{
			{
				FromVersion: "v1",
				Kind:        workflow.MigrationBreaking,
				NodeMap:     map[string]string{"step1": "stage1", "step2": "stage2"},
				TransformState: func(_ context.Context, raw json.RawMessage) (stateV2, error) {
					var old stateV1
					if err := json.Unmarshal(raw, &old); err != nil {
						return stateV2{}, err
					}
					return stateV2{Value: old.Value, Label: "upgraded"}, nil
				},
			},
		},
	}))
	require.NoError(t, err)

	// Mid-node paused checkpoint must be refused by breaking migration.
	_, err = dV2.Run(ctx, "mid-node", stateV2{}, "")
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err))

	// Boundary checkpoint migrates cleanly, routes stage1->stage2, and finishes without re-running stage1.
	done, err := dV2.Run(ctx, "boundary", stateV2{}, "")
	require.NoError(t, err)
	require.True(t, done.Done)
	require.Equal(t, stateV2{Value: 13, Label: "upgraded"}, done.State)
}

func TestDurableGraphMigrationPolicyValidationAndTransformFailure(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	g := oneNode(t, func(_ context.Context, n int) (int, error) { return n + 1, nil })

	for _, tc := range []struct {
		name   string
		policy workflow.MigrationPolicy[int]
	}{
		{"empty FromVersion", workflow.MigrationPolicy[int]{Rules: []workflow.MigrationRule[int]{{Kind: workflow.MigrationCompatible}}}},
		{"invalid Kind", workflow.MigrationPolicy[int]{Rules: []workflow.MigrationRule[int]{{FromVersion: "v1", Kind: "other"}}}},
		{"duplicate rule", workflow.MigrationPolicy[int]{Rules: []workflow.MigrationRule[int]{
			{FromVersion: "v1", Kind: workflow.MigrationCompatible},
			{FromVersion: "v1", Kind: workflow.MigrationBreaking},
		}}},
		{"compatible with NodeMap", workflow.MigrationPolicy[int]{Rules: []workflow.MigrationRule[int]{
			{FromVersion: "v1", Kind: workflow.MigrationCompatible, NodeMap: map[string]string{"a": "effect"}},
		}}},
		{"unknown NodeMap target", workflow.MigrationPolicy[int]{Rules: []workflow.MigrationRule[int]{
			{FromVersion: "v1", Kind: workflow.MigrationBreaking, NodeMap: map[string]string{"a": "missing"}},
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v2"}, workflow.WithMigrationPolicy(tc.policy))
			require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
		})
	}

	// TransformState error leaves checkpoint untouched.
	dV1, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1", ApprovalNodes: []string{"effect"}})
	require.NoError(t, err)
	_, err = dV1.Run(ctx, "err-run", 1, "")
	require.ErrorIs(t, err, durable.ErrApprovalRequired)

	sentinel := errors.New("transform failed")
	dV2, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v2", ApprovalNodes: []string{"effect"}},
		workflow.WithMigrationPolicy(workflow.MigrationPolicy[int]{
			Rules: []workflow.MigrationRule[int]{
				{
					FromVersion: "v1",
					Kind:        workflow.MigrationCompatible,
					TransformState: func(context.Context, json.RawMessage) (int, error) {
						return 0, sentinel
					},
				},
			},
		}))
	require.NoError(t, err)
	_, err = dV2.Run(ctx, "err-run", 0, "")
	require.ErrorIs(t, err, sentinel)
	cp, err := store.Load(ctx, "err-run")
	require.NoError(t, err)
	require.Equal(t, "v1", cp.Version)
}
