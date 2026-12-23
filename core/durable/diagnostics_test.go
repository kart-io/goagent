package durable

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
)

// 诊断不能把未完成检查点当成失败证据，也不能执行步骤、审批钩子、加锁或写入。
func TestRunnerDiagnoseEvidenceAndReadOnly(t *testing.T) {
	ctx := context.Background()
	store, err := NewFileStore(t.TempDir())
	require.NoError(t, err)
	calls := 0
	r := &Runner{Store: store, Version: "v1", Steps: []Step{{Name: "effect", RequireApproval: true, Run: func(context.Context, StepInput) (json.RawMessage, error) {
		calls++
		return nil, errors.New("SECRET failure")
	}}}}
	cp, err := r.Run(ctx, "run", json.RawMessage(`"SECRET input"`), "")
	require.ErrorIs(t, err, ErrApprovalRequired)
	r.Store = diagnosticReadOnlyStore{Store: store}
	r.BeforeApprove = func(context.Context, string, *Snapshot) error { t.Fatal("approval hook executed"); return nil }
	report, err := r.Diagnose(ctx, "run")
	require.NoError(t, err)
	require.Equal(t, "approval_waiting", report.Status)
	require.Zero(t, calls)
	r.Store = store
	r.BeforeApprove = nil
	_, err = r.Run(ctx, "run", nil, cp.Key)
	require.Error(t, err)
	r.Store = diagnosticReadOnlyStore{Store: store}
	report, err = r.Diagnose(ctx, "run")
	require.NoError(t, err)
	require.Equal(t, "outcome_unknown", report.Status)
	require.Contains(t, report.Actions, "reconcile_effects_before_resume")
	raw, err := json.Marshal(report)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "SECRET")
	require.Equal(t, 1, calls)
	r.Version = "v2"
	report, err = r.Diagnose(ctx, "run")
	require.NoError(t, err)
	require.Equal(t, "blocked", report.Status)
	require.Contains(t, report.Blockers, "version_mismatch")
	r.Version = "v1"
	r.Steps[0].RequireApproval = false
	report, err = r.Diagnose(ctx, "run")
	require.NoError(t, err)
	require.Contains(t, report.Blockers, "plan_mismatch")
}

type diagnosticReadOnlyStore struct{ Store }

func (diagnosticReadOnlyStore) Lock(context.Context, string) (context.Context, func() error, error) {
	panic("diagnosis attempted lock")
}

func (diagnosticReadOnlyStore) Save(context.Context, string, *Snapshot) error {
	panic("diagnosis attempted write")
}

type diagnosticFailStore struct {
	Store
	err error
}

func (s diagnosticFailStore) Load(context.Context, string) (*Snapshot, error) { return nil, s.err }

func TestDiagnoseStoreFailureAndMissing(t *testing.T) {
	secret := errors.New("SECRET store error")
	r := &Runner{Store: diagnosticFailStore{err: secret}, Version: "v1"}
	_, err := r.Diagnose(context.Background(), "run")
	require.ErrorIs(t, err, secret)
	require.NotContains(t, err.Error(), "SECRET")
	r.Store = diagnosticFailStore{err: os.ErrNotExist}
	report, err := r.Diagnose(context.Background(), "run")
	require.NoError(t, err)
	require.Equal(t, "not_found", report.Status)
}

func TestDiagnoseOperationsUseOnlyExplicitEvidence(t *testing.T) {
	ctx := context.Background()
	store, err := NewFileStore(t.TempDir())
	require.NoError(t, err)
	r := &Runner{Store: store, Version: "v1"}
	_, err = r.Run(ctx, "run", nil, "")
	require.NoError(t, err)
	for _, status := range []string{"pending", "failed", "completed", "waiting"} {
		key := ChildKey("parent", status)
		rec := &OperationRecord{ID: status, Key: key, InputHash: "hash", Status: status, Attempts: 1, MaxAttempts: 2, Value: json.RawMessage(`"SECRET output"`), FailureKind: "SECRET injected category"}
		if status == "waiting" {
			rec.Continuation = json.RawMessage(`[{"continuation":{"secret":"SECRET continuation"}}]`)
		}
		require.NoError(t, saveOperation(ctx, store, OperationStorageID(key), rec))
	}
	r.Store = diagnosticReadOnlyStore{Store: store}
	report, err := r.Diagnose(ctx, "run", OperationRef{ParentKey: "parent", ID: "pending"}, OperationRef{ParentKey: "parent", ID: "failed"}, OperationRef{ParentKey: "parent", ID: "completed"}, OperationRef{ParentKey: "parent", ID: "waiting"}, OperationRef{ParentKey: "parent", ID: "missing"})
	require.NoError(t, err)
	require.Equal(t, "completed", report.Status)
	require.Equal(t, "pending", report.Operations[0].Status)
	require.Contains(t, report.Operations[0].Actions, "reconcile_effects_before_resume")
	require.Equal(t, "failed", report.Operations[1].Status)
	require.Contains(t, report.Operations[1].Actions, "review_failure_and_retry_policy")
	require.Equal(t, "completed", report.Operations[2].Status)
	require.Equal(t, "waiting", report.Operations[3].Status)
	require.Equal(t, "not_found", report.Operations[4].Status)
	raw, err := json.Marshal(report)
	require.NoError(t, err)
	require.False(t, strings.Contains(string(raw), "SECRET"))
}

// 每个阻塞原因对应各自的建议动作，结构损坏的检查点不能提示去恢复匹配的计划。
func TestDiagnoseBlockerActions(t *testing.T) {
	tests := []struct {
		name     string
		mutate   func(r *Runner, cp *Snapshot)
		blockers []string
		actions  []string
	}{
		{"计划不符", func(r *Runner, _ *Snapshot) { r.Steps[0].RequireApproval = true }, []string{"plan_mismatch"}, []string{"restore_matching_plan_or_migrate_checkpoint"}},
		{"版本不符", func(r *Runner, _ *Snapshot) { r.Version = "v2" }, []string{"version_mismatch", "plan_mismatch"}, []string{"restore_matching_plan_or_migrate_checkpoint"}},
		{"检查点损坏", func(_ *Runner, cp *Snapshot) { cp.Next = 9 }, []string{"invalid_checkpoint"}, []string{"restore_valid_checkpoint"}},
		{"版本不符且检查点损坏", func(r *Runner, cp *Snapshot) { r.Version = "v2"; cp.Next = 9 }, []string{"version_mismatch", "plan_mismatch", "invalid_checkpoint"}, []string{"restore_matching_plan_or_migrate_checkpoint", "restore_valid_checkpoint"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			store, err := NewFileStore(t.TempDir())
			require.NoError(t, err)
			r := &Runner{Store: store, Version: "v1", Steps: []Step{{Name: "a", Run: func(context.Context, StepInput) (json.RawMessage, error) {
				return json.RawMessage(`1`), nil
			}}}}
			_, err = r.Run(ctx, "run", json.RawMessage(`0`), "")
			require.NoError(t, err)
			cp, err := store.Load(ctx, "run")
			require.NoError(t, err)
			tt.mutate(r, cp)
			require.NoError(t, store.Save(ctx, "run", cp))
			report, err := r.Diagnose(ctx, "run")
			require.NoError(t, err)
			require.Equal(t, "blocked", report.Status)
			require.Equal(t, tt.blockers, report.Blockers)
			require.Equal(t, tt.actions, report.Actions)
		})
	}
}

// 已知失败类别原样报告，effect_unknown 不能被归为 unknown；未知类别不泄露原文。
func TestDiagnoseOperationsFailureKinds(t *testing.T) {
	tests := []struct{ stored, want string }{
		{"execution", "execution"},
		{"canceled", "canceled"},
		{"deadline", "deadline"},
		{"not_resumable", "not_resumable"},
		{"effect_unknown", "effect_unknown"},
		{"SECRET injected category", "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.stored, func(t *testing.T) {
			ctx := context.Background()
			store, err := NewFileStore(t.TempDir())
			require.NoError(t, err)
			key := ChildKey("parent", "op")
			rec := &OperationRecord{ID: "op", Key: key, InputHash: "hash", Status: "failed", Attempts: 1, MaxAttempts: 1, FailureKind: tt.stored}
			require.NoError(t, saveOperation(ctx, store, OperationStorageID(key), rec))
			items, err := DiagnoseOperations(ctx, store, OperationRef{ParentKey: "parent", ID: "op"})
			require.NoError(t, err)
			require.Equal(t, tt.want, items[0].FailureKind)
		})
	}
}
