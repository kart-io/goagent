package memory

import (
	"context"
	"fmt"
	"slices"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/interfaces"
)

var (
	_ interfaces.LongTermMemory     = (*Memory)(nil)
	_ interfaces.MemoryCacheErasure = (*Memory)(nil)
	_ interfaces.RewindableMemory   = (*Memory)(nil)
)

// RecallPrefix returns the message prefix marking recalled memory blocks.
func (*Memory) RecallPrefix() string { return RecallPrefix }

// NamespaceFrom returns the active memory namespace bound to ctx.
func (*Memory) NamespaceFrom(ctx context.Context) []string { return NamespaceFrom(ctx) }

// BindTurn implements interfaces.LongTermMemory.
func (m *Memory) BindTurn(ctx context.Context, stored []byte) (context.Context, []byte, [][]string, error) {
	if len(stored) > 0 {
		var t TurnMemory
		if err := json.Unmarshal(stored, &t); err != nil {
			return ctx, nil, nil, fmt.Errorf("轮次的记忆绑定：%w", err)
		}
		if err := CheckTurn(ctx, t); err != nil {
			return ctx, nil, nil, err
		}
		markSharedRead(ctx, t)
		return WithTurn(ctx, t), stored, effectiveRead(ctx, t), nil
	}
	t, err := m.Turn(ctx)
	if err != nil {
		return ctx, nil, nil, err
	}
	raw, err := json.Marshal(t)
	if err != nil {
		return ctx, nil, nil, err
	}
	return WithTurn(ctx, t), raw, t.Read, nil
}

// EnqueueTurn implements interfaces.LongTermMemory.
func (m *Memory) EnqueueTurn(ctx context.Context, job interfaces.MemoryTurnJob) error {
	if len(job.Turn) == 0 {
		return nil
	}
	var t TurnMemory
	if err := json.Unmarshal(job.Turn, &t); err != nil {
		return fmt.Errorf("解码轮次记忆绑定: %w", err)
	}
	return m.Enqueue(ctx, Job{
		Key:       job.Key,
		Namespace: slices.Clone(t.Write),
		Session:   job.Session,
		From:      job.From,
		To:        job.To,
		Aborted:   job.Aborted,
		Scope:     t.Scope,
		TurnSeq:   t.Seq,
	})
}

// SnapshotRecall implements interfaces.LongTermMemory.
func (m *Memory) SnapshotRecall(ctx context.Context, query string) ([]byte, error) {
	s, err := m.Snapshot(ctx, query)
	if err != nil {
		return nil, err
	}
	return json.Marshal(s)
}

// HydrateRecall implements interfaces.LongTermMemory.
func (m *Memory) HydrateRecall(ctx context.Context, snapshot, refs []byte) (string, []byte, string, error) {
	var s Snapshot
	if err := json.Unmarshal(snapshot, &s); err != nil {
		return "", nil, "", fmt.Errorf("解码召回快照: %w", err)
	}
	target := s.Refs
	if len(refs) > 0 {
		target = nil
		if err := json.Unmarshal(refs, &target); err != nil {
			return "", nil, "", fmt.Errorf("解码召回引用: %w", err)
		}
	}
	r, adopted, err := m.Hydrate(ctx, s, target)
	if err != nil {
		return "", nil, "", err
	}
	adoptedRaw, err := json.Marshal(adopted)
	if err != nil {
		return "", nil, "", err
	}
	digestRefs := adopted
	if len(refs) > 0 {
		digestRefs = target
	}
	var digest string
	if len(digestRefs) > 0 {
		digest, err = s.Digest(digestRefs)
		if err != nil {
			return "", nil, "", err
		}
	}
	return r.Text, adoptedRaw, digest, nil
}

// NamespaceCacheVersions implements interfaces.LongTermMemory.
func (m *Memory) NamespaceCacheVersions(ctx context.Context, read [][]string) ([]interfaces.MemoryNamespaceVersion, error) {
	vs, err := m.CacheVersion(ctx, read)
	if err != nil {
		return nil, err
	}
	out := make([]interfaces.MemoryNamespaceVersion, len(vs))
	for i, v := range vs {
		out[i] = interfaces.MemoryNamespaceVersion{
			Namespace:     v.Namespace,
			Scope:         v.Scope,
			LastForgetSeq: v.LastForgetSeq,
			LastRewindSeq: v.LastRewindSeq,
		}
	}
	return out, nil
}
