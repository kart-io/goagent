package builder

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

func TestTurnMigrationDeclarativeCompatibleVsBreaking(t *testing.T) {
	baseReq := func(sys, model string, maxTokens int) *llm.CompletionRequest {
		return &llm.CompletionRequest{
			Model:     model,
			MaxTokens: maxTokens,
			Messages: []llm.Message{
				{Role: "system", Content: sys},
				{Role: "user", Content: "check order"},
			},
		}
	}
	makeTool := func(name, desc, schema string) interfaces.Tool {
		return tools.NewBaseTool(name, desc, schema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return &interfaces.ToolOutput{Success: true, Result: "ok"}, nil
		})
	}
	v1Schema := `{"type":"object","properties":{"id":{"type":"string"}}}`
	v2Schema := `{"type":"object","properties":{"id":{"type":"integer"}}}`

	cases := []struct {
		name       string
		v2Req      *llm.CompletionRequest
		v2Tools    []interfaces.Tool
		policy     *TurnMigrationPolicy
		wantReplay bool
	}{
		{
			name:       "prompt wording changed without policy refused",
			v2Req:      baseReq("v2 prompt wording", "m1", 100),
			v2Tools:    []interfaces.Tool{makeTool("lookup", "v1 desc", v1Schema)},
			policy:     nil,
			wantReplay: false,
		},
		{
			name:       "prompt wording changed with AllowPromptWording accepted",
			v2Req:      baseReq("v2 prompt wording", "m1", 100),
			v2Tools:    []interfaces.Tool{makeTool("lookup", "v1 desc", v1Schema)},
			policy:     &TurnMigrationPolicy{AllowPromptWording: true},
			wantReplay: true,
		},
		{
			name:       "tool description changed with AllowToolDescription accepted",
			v2Req:      baseReq("v1 prompt", "m1", 100),
			v2Tools:    []interfaces.Tool{makeTool("lookup", "v2 desc", v1Schema)},
			policy:     &TurnMigrationPolicy{AllowToolDescription: true},
			wantReplay: true,
		},
		{
			name:       "tool description changed with only AllowPromptWording refused",
			v2Req:      baseReq("v1 prompt", "m1", 100),
			v2Tools:    []interfaces.Tool{makeTool("lookup", "v2 desc", v1Schema)},
			policy:     &TurnMigrationPolicy{AllowPromptWording: true},
			wantReplay: false,
		},
		{
			name:       "max tokens relaxed with AllowThresholdRelaxation accepted",
			v2Req:      baseReq("v1 prompt", "m1", 256),
			v2Tools:    []interfaces.Tool{makeTool("lookup", "v1 desc", v1Schema)},
			policy:     &TurnMigrationPolicy{AllowThresholdRelaxation: true},
			wantReplay: true,
		},
		{
			name:       "model changed refused even with all declarative flags",
			v2Req:      baseReq("v1 prompt", "m2", 100),
			v2Tools:    []interfaces.Tool{makeTool("lookup", "v1 desc", v1Schema)},
			policy:     &TurnMigrationPolicy{AllowPromptWording: true, AllowToolDescription: true, AllowThresholdRelaxation: true},
			wantReplay: false,
		},
		{
			name:       "tool schema changed refused even with all declarative flags",
			v2Req:      baseReq("v1 prompt", "m1", 100),
			v2Tools:    []interfaces.Tool{makeTool("lookup", "v1 desc", v2Schema)},
			policy:     &TurnMigrationPolicy{AllowPromptWording: true, AllowToolDescription: true, AllowThresholdRelaxation: true},
			wantReplay: false,
		},
		{
			name:       "extra tool added refused even with all declarative flags",
			v2Req:      baseReq("v1 prompt", "m1", 100),
			v2Tools:    []interfaces.Tool{makeTool("lookup", "v1 desc", v1Schema), makeTool("write", "w", v1Schema)},
			policy:     &TurnMigrationPolicy{AllowPromptWording: true, AllowToolDescription: true, AllowThresholdRelaxation: true},
			wantReplay: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "node"), store)
			model := nativeModel([]*llm.StreamChunk{{Done: true, FinishReason: "stop", Content: "v1-answer"}})
			emit := func(AgentEvent) error { return nil }

			turn1, err := readJournaledTurn(ctx, 0, model, baseReq("v1 prompt", "m1", 100), []interfaces.Tool{makeTool("lookup", "v1 desc", v1Schema)}, false, false, recallSlot{}, nil, emit)
			require.NoError(t, err)
			require.Equal(t, "v1-answer", turn1.Content)
			require.Len(t, model.requests, 1)

			resumeCtx := withTurnMigration(ctx, tc.policy)
			turn2, err := readJournaledTurn(resumeCtx, 0, model, tc.v2Req, tc.v2Tools, false, false, recallSlot{}, nil, emit)
			if tc.wantReplay {
				require.NoError(t, err)
				require.Equal(t, "v1-answer", turn2.Content)
				require.Len(t, model.requests, 1, "replayed turn must not call model again")
			} else {
				require.ErrorIs(t, err, durable.ErrOperationIntentChanged)
				require.Len(t, model.requests, 1)
			}
		})
	}
}

func TestTurnMigrationPriorIntentsMatchesLegacyRecordWithoutFingerprint(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "node"), store)
	model := nativeModel([]*llm.StreamChunk{{Done: true, FinishReason: "stop", Content: "legacy-answer"}})
	emit := func(AgentEvent) error { return nil }

	oldReq := &llm.CompletionRequest{
		Model: "m1",
		Messages: []llm.Message{
			{Role: "system", Content: "old prompt"},
			{Role: "user", Content: "hi"},
		},
	}
	// Seed a legacy completed record without turn_fingerprint in savedTurn.
	legacyIntent, err := json.Marshal(struct {
		Provider string
		Request  *llm.CompletionRequest
		Tools    []ToolIntentDefinition
	}{string(model.Provider()), oldReq, []ToolIntentDefinition{}})
	require.NoError(t, err)
	_, err = durable.Do(ctx, "model/turn/0", legacyIntent, durable.OperationPolicy{}, func(context.Context) (json.RawMessage, error) {
		return json.Marshal(savedTurn{StreamChunk: llm.StreamChunk{Done: true, FinishReason: "stop", Content: "legacy-answer"}})
	})
	require.NoError(t, err)

	newReq := &llm.CompletionRequest{
		Model: "m1",
		Messages: []llm.Message{
			{Role: "system", Content: "new prompt"},
			{Role: "user", Content: "hi"},
		},
	}
	// Declarative AllowPromptWording alone cannot verify a legacy record without fingerprint -> fails closed.
	_, err = readJournaledTurn(withTurnMigration(ctx, &TurnMigrationPolicy{AllowPromptWording: true}), 0, model, newReq, nil, false, false, recallSlot{}, nil, emit)
	require.ErrorIs(t, err, durable.ErrOperationIntentChanged)

	// PriorIntents maps new prompt back to old prompt -> matches stored InputHash and replays.
	migCtx := withTurnMigration(ctx, &TurnMigrationPolicy{
		PriorIntents: []func(TurnIntent) TurnIntent{
			func(ti TurnIntent) TurnIntent {
				ti.Request.Messages[0].Content = "old prompt"
				return ti
			},
		},
	})
	turn, err := readJournaledTurn(migCtx, 0, model, newReq, nil, false, false, recallSlot{}, nil, emit)
	require.NoError(t, err)
	require.Equal(t, "legacy-answer", turn.Content)
	require.Empty(t, model.requests)

	// Once upgraded, subsequent resumes succeed even without migration policy.
	turn2, err := readJournaledTurn(ctx, 0, model, newReq, nil, false, false, recallSlot{}, nil, emit)
	require.NoError(t, err)
	require.Equal(t, "legacy-answer", turn2.Content)
}

func TestWithTurnMigrationBuilderOptionEndToEnd(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "node"), store)
	registry := tools.NewRegistry()
	require.NoError(t, registry.Register(tools.NewBaseTool("lookup", "lookup v1", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true, Result: "ok"}, nil
	})))
	dispatcher, err := tools.NewDispatcher(registry, tools.DispatchConfig{})
	require.NoError(t, err)
	model := nativeModel([]*llm.StreamChunk{{Done: true, FinishReason: "stop", Content: "final"}})

	agentV1, err := Build(context.Background(), Spec{Client: model, SystemPrompt: "be concise", Tools: dispatcher.Tools(), Identity: IdentityConfig{DurableScope: "scope-1"}, Loop: LoopConfig{MaxIterations: 2}})
	require.NoError(t, err)
	out1, err := agentV1.AsRunnable().Invoke(ctx, "hello")
	require.NoError(t, err)
	require.Equal(t, "final", out1.Result)
	require.Len(t, model.requests, 1)

	// Without WithTurnMigration, changed system prompt refuses replay.
	agentV2NoMig, err := Build(context.Background(), Spec{Client: model, SystemPrompt: "be concise and polite", Tools: dispatcher.Tools(), Identity: IdentityConfig{DurableScope: "scope-1"}, Loop: LoopConfig{MaxIterations: 2}})
	require.NoError(t, err)
	_, err = agentV2NoMig.AsRunnable().Invoke(ctx, "hello")
	require.ErrorIs(t, err, durable.ErrOperationIntentChanged)

	// With WithTurnMigration(AllowPromptWording: true), replays seamlessly without calling model.
	agentV2, err := Build(context.Background(), Spec{Client: model, SystemPrompt: "be concise and polite", Tools: dispatcher.Tools(), Identity: IdentityConfig{DurableScope: "scope-1", TurnMigration: &TurnMigrationPolicy{AllowPromptWording: true}}, Loop: LoopConfig{MaxIterations: 2}})
	require.NoError(t, err)
	out2, err := agentV2.AsRunnable().Invoke(ctx, "hello")
	require.NoError(t, err)
	require.Equal(t, "final", out2.Result)
	require.Len(t, model.requests, 1)
}

func TestTurnMigrationBudgetThresholdRelaxation(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	baseCtx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "node"), store)
	model := nativeModel([]*llm.StreamChunk{{Done: true, FinishReason: "stop", Content: "budget-ok"}})
	emit := func(AgentEvent) error { return nil }
	req := &llm.CompletionRequest{Model: "m1", Messages: []llm.Message{{Role: "user", Content: "hi"}}}

	b1, err := budget.NewDurable(budget.Config{RootKey: "r1", Version: "v1", MaxModelRequests: 5}, store)
	require.NoError(t, err)
	turn1, err := readJournaledTurn(budget.WithController(baseCtx, b1), 0, model, req, nil, false, false, recallSlot{}, nil, emit)
	require.NoError(t, err)
	require.Equal(t, "budget-ok", turn1.Content)

	// Relaxing MaxModelRequests from 5 to 10 in a new deployment (with matching prior reservation).
	store2, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	b2, err := budget.NewDurable(budget.Config{RootKey: "r1", Version: "v1", MaxModelRequests: 10}, store2)
	require.NoError(t, err)
	require.NoError(t, b2.Reserve(context.Background(), durable.ChildKey("node", "model/turn/0")))
	ctx2 := budget.WithController(baseCtx, b2)

	// Without AllowThresholdRelaxation, refused.
	_, err = readJournaledTurn(ctx2, 0, model, req, nil, false, false, recallSlot{}, nil, emit)
	require.ErrorIs(t, err, durable.ErrOperationIntentChanged)

	// With AllowThresholdRelaxation, replays without calling model.
	turn2, err := readJournaledTurn(withTurnMigration(ctx2, &TurnMigrationPolicy{AllowThresholdRelaxation: true}), 0, model, req, nil, false, false, recallSlot{}, nil, emit)
	require.NoError(t, err)
	require.Equal(t, "budget-ok", turn2.Content)
	require.Len(t, model.requests, 1)
}
