package session

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// 首次追加没有写完整的文件等于会话不存在：可以读到“不存在”、作为分叉目标，也能重新创建。
func TestFileStoreFirstAppendResidueIsNotASession(t *testing.T) {
	header := `{"session":"订单会话","version":"` + fileVersion + `"}` + "\n"
	for name, content := range map[string]string{
		"空文件":      "",
		"半截文件头":    header[:12],
		"文件头加半截批次": header + `[{"seq":1`,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := newFileStore(t)
			_, err := s.Append(ctx, "来源会话", 0, userEvent(t, "查订单"))
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(s.path("订单会话"), []byte(content), 0o600))

			_, err = s.Read(ctx, "订单会话", 0)
			require.ErrorIs(t, err, ErrSessionNotFound)
			ids, err := s.List(ctx)
			require.NoError(t, err)
			require.Equal(t, []string{"来源会话"}, ids)
			require.ErrorIs(t, s.Fork(ctx, "订单会话", "另一会话", 0), ErrSessionNotFound)
			require.NoError(t, s.Fork(ctx, "来源会话", "订单会话", 0))
			events, err := s.Read(ctx, "订单会话", 0)
			require.NoError(t, err)
			require.Len(t, events, 1)
		})
	}
}

// 分叉空会话只写文件头，它是存在的会话。
func TestFileStoreForkedEmptySessionExists(t *testing.T) {
	ctx := context.Background()
	s := newFileStore(t)
	header := `{"session":"空会话","version":"` + fileVersion + `"}` + "\n"
	require.NoError(t, os.WriteFile(s.path("空会话"), []byte(header), 0o600))
	require.NoError(t, s.Fork(ctx, "空会话", "空分支", 0))
	for _, id := range []string{"空会话", "空分支"} {
		events, err := s.Read(ctx, id, 0)
		require.NoError(t, err)
		require.Empty(t, events)
	}
	ids, err := s.List(ctx)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"空会话", "空分支"}, ids)
	require.ErrorIs(t, s.Fork(ctx, "空会话", "空分支", 0), ErrSessionExists)
}
