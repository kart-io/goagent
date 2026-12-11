package contextpolicy

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/llm"
)

func TestOffloadAliasNoCollisionAfterCompaction(t *testing.T) {
	file, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	store, err := NewDurableResultStore(file)
	require.NoError(t, err)
	ctx := WithResultScope(durable.WithJournal(durable.WithExecutionKey(context.Background(), "run-1"), file), "run-1")
	cfg := OffloadConfig{Store: store, MaxToolResultRunes: 10, KeepRecentToolRounds: 1}
	p1, err := NewOffload(cfg)
	require.NoError(t, err)

	big := func(ch string) string { return strings.Repeat(ch, 60) }
	msgs := []llm.Message{
		llm.UserMessage("go"),
		toolRound("c1", "fetch"),
		{Role: "tool", ToolCallID: "c1", Content: big("a")},
		toolRound("c2", "fetch"),
		{Role: "tool", ToolCallID: "c2", Content: big("b")},
		toolRound("c3", "fetch"),
		{Role: "tool", ToolCallID: "c3", Content: big("c")},
	}
	reduced, err := p1.Reduce(ctx, msgs, false)
	require.NoError(t, err)
	a1, _, ok1 := parse("run-1", reduced[2].Content)
	a2, _, ok2 := parse("run-1", reduced[4].Content)
	require.True(t, ok1)
	require.True(t, ok2)
	require.Equal(t, "r1", a1)
	require.Equal(t, "r2", a2)

	// Simulate compaction dropping r1 while keeping r2, then adding round 4 on a fresh Offload instance.
	compacted := append([]llm.Message{reduced[0]}, reduced[3:]...)
	compacted = append(compacted,
		toolRound("c4", "fetch"),
		llm.Message{Role: "tool", ToolCallID: "c4", Content: big("d")},
	)
	p2, err := NewOffload(cfg)
	require.NoError(t, err)
	next1, err := p1.Reduce(ctx, compacted, false)
	require.NoError(t, err)
	next2, err := p2.Reduce(ctx, compacted, false)
	require.NoError(t, err)

	// Both original and resumed Offload must assign "r3" (never colliding with "r2").
	a3Original, _, ok := parse("run-1", next1[4].Content)
	require.True(t, ok)
	a3Resumed, _, ok := parse("run-1", next2[4].Content)
	require.True(t, ok)
	require.Equal(t, "r3", a3Original)
	require.Equal(t, "r3", a3Resumed)
}

func TestOffloadRestoreReservesOmissionBudget(t *testing.T) {
	file, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	store, err := NewDurableResultStore(file)
	require.NoError(t, err)
	ctx := WithResultScope(durable.WithJournal(durable.WithExecutionKey(context.Background(), "run-budget"), file), "run-budget")
	cfg := OffloadConfig{
		Store:                 store,
		MaxToolResultRunes:    10,
		KeepRecentToolRounds:  0,
		MaxFinalRestoreTokens: 100,
	}
	p, err := NewOffload(cfg)
	require.NoError(t, err)

	// Two results of 300 bytes (~100 tokens) each.
	msgs := []llm.Message{
		llm.UserMessage("go"),
		toolRound("c1", "fetch"),
		{Role: "tool", ToolCallID: "c1", Content: strings.Repeat("a", 300)},
		toolRound("c2", "fetch"),
		{Role: "tool", ToolCallID: "c2", Content: strings.Repeat("b", 300)},
	}
	reduced, err := p.Reduce(ctx, msgs, false)
	require.NoError(t, err)
	restored, err := p.Reduce(ctx, reduced, true)
	require.NoError(t, err)

	totalTokens := len(restored[2].Content)/3 + len(restored[4].Content)/3
	require.LessOrEqual(t, totalTokens, cfg.MaxFinalRestoreTokens)
}
