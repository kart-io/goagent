package management

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// 槽位属主被他人接管后，旧 Worker 的命令写入必须被围栏拒绝，且不留下任何写入；仍是属主时照常落盘。
func TestWorkerWritesFencedByOwnerSlot(t *testing.T) {
	ops := []struct {
		name    string
		command string
		task    TaskState
		run     func(w *Worker, c Command) error
		// wantOwned 描述仍是属主时命令与任务应落到的状态
		wantCommand string
		wantTask    TaskState
	}{
		{
			name: "retrySession", command: "pending", task: Running,
			run: func(w *Worker, c Command) error {
				_, err := w.retrySession(context.Background(), c, "build_failed")
				return err
			},
			wantCommand: "pending", wantTask: Running,
		},
		{
			name: "commandState", command: "pending", task: Running,
			run: func(w *Worker, c Command) error {
				return w.commandState(context.Background(), c, "applied", nil)
			},
			wantCommand: "applied", wantTask: Running,
		},
		{
			name: "start", command: "pending", task: Succeeded,
			run:         func(w *Worker, c Command) error { return w.start(context.Background(), c) },
			wantCommand: "applied", wantTask: Succeeded,
		},
		{
			name: "retryUnconfirmed", command: "applying", task: Running,
			run:         func(w *Worker, _ Command) error { return w.retryUnconfirmed(context.Background()) },
			wantCommand: "pending", wantTask: Queued,
		},
	}
	owners := []struct {
		name  string
		owner func(w *Worker) string
		fence bool
	}{
		{"仍是属主", func(w *Worker) string { return w.id }, false},
		{"槽位被其他实例接管", func(*Worker) string { return "other-worker" }, true},
		{"槽位已释放", func(*Worker) string { return "" }, true},
	}
	for _, op := range ops {
		for _, o := range owners {
			t.Run(op.name+"/"+o.name, func(t *testing.T) {
				ctx := context.Background()
				st := reviewStore{}
				w := NewWorker(&Service{cfg: Config{Store: st, Now: time.Now, Limits: DefaultLimits()}})
				cmd := Command{Meta: Meta{ID: "command", TenantID: "tenant", Revision: 1}, TaskID: "task", State: op.command}
				task := Task{Meta: Meta{ID: "task", TenantID: "tenant", Revision: 1}, State: op.task}
				owner := WorkerOwner{Meta: Meta{ID: w.slot, TenantID: "__system", Revision: 1}, OwnerID: o.owner(w)}
				for kind, doc := range map[string]any{"commands": cmd, "tasks": task, "workers": owner} {
					require.NoError(t, insert(ctx, st, kind, doc))
				}
				before := maps.Clone(st)

				err := op.run(w, cmd)

				gotCmd, readErr := read[Command](ctx, st, "commands", "tenant", "command")
				require.NoError(t, readErr)
				gotTask, readErr := read[Task](ctx, st, "tasks", "tenant", "task")
				require.NoError(t, readErr)
				if o.fence {
					require.ErrorIs(t, err, ErrManagementOwner)
					require.Equal(t, before, st, "失去属主后不得有任何写入")
					return
				}
				require.NoError(t, err)
				require.Equal(t, op.wantCommand, gotCmd.State)
				require.Equal(t, op.wantTask, gotTask.State)
				require.NotEqual(t, before, st, "属主有效时应发生写入")
			})
		}
	}
}

// 任务记录已不存在的 applying 命令要结掉，不能让同批其余命令和后续 poll 一起失败。
func TestRetryUnconfirmedSkipsMissingTask(t *testing.T) {
	ctx := context.Background()
	st := reviewStore{}
	var reported []string
	w := NewWorker(&Service{cfg: Config{Store: st, Now: time.Now, Limits: DefaultLimits(), Report: func(op string, _ error) { reported = append(reported, op) }}})
	docs := []struct {
		kind string
		doc  any
	}{
		{"workers", WorkerOwner{Meta: Meta{ID: w.slot, TenantID: "__system", Revision: 1}, OwnerID: w.id}},
		{"commands", Command{Meta: Meta{ID: "orphan", TenantID: "tenant", Revision: 1}, TaskID: "gone", State: "applying"}},
		{"commands", Command{Meta: Meta{ID: "live", TenantID: "tenant", Revision: 1}, TaskID: "task", State: "applying"}},
		{"tasks", Task{Meta: Meta{ID: "task", TenantID: "tenant", Revision: 1}, State: Running}},
	}
	for _, d := range docs {
		require.NoError(t, insert(ctx, st, d.kind, d.doc))
	}

	require.NoError(t, w.retryUnconfirmed(ctx))
	require.NoError(t, w.retryUnconfirmed(ctx))

	for id, want := range map[string]string{"orphan": "conflict", "live": "pending"} {
		got, err := read[Command](ctx, st, "commands", "tenant", id)
		require.NoError(t, err)
		require.Equal(t, want, got.State, id)
	}
	require.Equal(t, []string{"recover"}, reported)
}
