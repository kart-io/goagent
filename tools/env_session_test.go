package tools_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/harness/env"
	"github.com/kart-io/goagent/tools"
)

// H-01: 共享装配下多会话经 tools.WithSessionID 读写同一文件时，观察记录与回滚记录须按会话隔离，
// 避免 A 读、B 读、B 写、A 写全部成功导致 B 的写入丢失。
func TestObservedAndCheckpointedIsolateSessions(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "shared.txt"), []byte("v0"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "only_a.txt"), []byte("a0"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "only_b.txt"), []byte("b0"), 0o644))

	local, err := env.NewLocalFS(dir)
	require.NoError(t, err)
	cp := env.NewCheckpointed(local)
	obs := env.NewObserved(cp)

	ctxA := tools.WithSessionID(context.Background(), "session-A")
	ctxB := tools.WithSessionID(context.Background(), "session-B")

	t.Run("并发读后交错写不丢失更新", func(t *testing.T) {
		_, _, err := obs.ReadFile(ctxA, "shared.txt")
		require.NoError(t, err)
		_, _, err = obs.ReadFile(ctxB, "shared.txt")
		require.NoError(t, err)

		_, err = obs.WriteFile(ctxB, "shared.txt", []byte("from-B"), env.WriteIntent{})
		require.NoError(t, err)

		// A 仍持有旧版本，写入必须报 ErrStale 而不得覆盖 B 的内容。
		_, err = obs.WriteFile(ctxA, "shared.txt", []byte("from-A"), env.WriteIntent{})
		require.ErrorIs(t, err, env.ErrStale)

		data, err := os.ReadFile(filepath.Join(dir, "shared.txt"))
		require.NoError(t, err)
		require.Equal(t, "from-B", string(data))
	})

	t.Run("未读取过文件的会话不能借另一会话的读取记录直接写", func(t *testing.T) {
		_, _, err := obs.ReadFile(ctxA, "only_a.txt")
		require.NoError(t, err)

		_, err = obs.WriteFile(ctxB, "only_a.txt", []byte("hijack"), env.WriteIntent{})
		require.ErrorIs(t, err, env.ErrNotObserved)
	})

	t.Run("Checkpointed回滚按会话隔离不撤销其他会话改动", func(t *testing.T) {
		_, _, err := obs.ReadFile(ctxA, "only_a.txt")
		require.NoError(t, err)
		_, err = obs.WriteFile(ctxA, "only_a.txt", []byte("a1"), env.WriteIntent{})
		require.NoError(t, err)

		_, _, err = obs.ReadFile(ctxB, "only_b.txt")
		require.NoError(t, err)
		_, err = obs.WriteFile(ctxB, "only_b.txt", []byte("b1"), env.WriteIntent{})
		require.NoError(t, err)

		require.NoError(t, cp.Revert(ctxB))

		dataA, err := os.ReadFile(filepath.Join(dir, "only_a.txt"))
		require.NoError(t, err)
		require.Equal(t, "a1", string(dataA), "会话 B 回滚不应撤销会话 A 的修改")

		dataB, err := os.ReadFile(filepath.Join(dir, "only_b.txt"))
		require.NoError(t, err)
		require.Equal(t, "b0", string(dataB), "会话 B 的修改应被回滚")
	})
}
