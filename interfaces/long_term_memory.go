package interfaces

import (
	"context"
	"time"
)

// MemoryNamespaceVersion identifies the erasure and rewind state of one read
// namespace so model caches can invalidate entries after memory deletion.
type MemoryNamespaceVersion struct {
	Namespace     []string
	Scope         string
	LastForgetSeq int64
	LastRewindSeq int64
}

// MemoryTurnJob describes an asynchronous memory extraction job scheduled when
// a session turn ends.
type MemoryTurnJob struct {
	Key     string
	Session string
	From    int64
	To      int64
	Aborted bool
	Turn    []byte
}

// LongTermMemory is the narrow contract between builder and a long-term memory
// backend (such as *memory.Memory). Turn bindings, recall snapshots, and
// adopted reference sets are carried as opaque JSON bytes owned by the backend
// so builder stays decoupled from any concrete memory implementation.
//
// Cache-version invalidation and physical erasure windows are split into the
// optional MemoryCacheErasure interface, and coordinated session rewind into
// the optional RewindableMemory interface, so minimal memory backends only
// implement the core recall and turn lifecycle methods (K-06, K-10).
type LongTermMemory interface {
	// RecallPrefix returns the message prefix marking recalled memory blocks.
	RecallPrefix() string
	// NamespaceFrom extracts the active memory namespace from ctx, if any.
	NamespaceFrom(ctx context.Context) []string
	// BindTurn creates or validates a turn's memory binding. When stored is
	// non-empty, the backend validates that it matches ctx; otherwise it
	// creates a new binding. It returns a context carrying the turn binding,
	// the serialized binding JSON, and the turn's read namespaces.
	BindTurn(ctx context.Context, stored []byte) (boundCtx context.Context, binding []byte, readNamespaces [][]string, err error)
	// EnqueueTurn schedules asynchronous memory extraction for a finished turn.
	// It must be idempotent by job.Key: a turn may be enqueued again on replay or
	// before the next turn starts.
	EnqueueTurn(ctx context.Context, job MemoryTurnJob) error
	// SnapshotRecall captures durable recall references for query without text.
	SnapshotRecall(ctx context.Context, query string) ([]byte, error)
	// HydrateRecall renders recalled text for snapshot and refs. When refs is
	// nil/empty, the backend hydrates all references in snapshot. It returns
	// the rendered text, the adopted reference subset JSON for journaling, and
	// a stable digest for durable intent placeholders (empty when no refs were
	// adopted).
	HydrateRecall(ctx context.Context, snapshot, refs []byte) (text string, adopted []byte, digest string, err error)
}

// MemoryCacheErasure is an optional interface implemented by LongTermMemory
// backends that participate in model-cache invalidation and physical erasure
// guarantees (K-06).
type MemoryCacheErasure interface {
	// NamespaceCacheVersions returns the erasure/rewind versions for read.
	NamespaceCacheVersions(ctx context.Context, read [][]string) ([]MemoryNamespaceVersion, error)
	// EraseWithin returns the physical erasure window used to validate cache TTL.
	EraseWithin() time.Duration
	// ErasesOnDelete reports whether memory deletes trigger cache erasure.
	ErasesOnDelete() bool
}

// RewindableMemory is an optional interface implemented by LongTermMemory
// backends that invalidate or re-extract memories when a session log is
// rewound (K-10).
type RewindableMemory interface {
	// Rewound notifies the memory backend that sessionID was rewound to event
	// sequence to by the rewind event with sequence seq (as returned by
	// session.Rewind), so memories derived from masked turns are invalidated.
	// Turns that started after seq are not affected, so a failed call can be
	// retried with the same arguments even after the session appended new turns.
	Rewound(ctx context.Context, sessionID string, to, seq int64) error
}
