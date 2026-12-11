package env

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLocalFSReadLimitOption(t *testing.T) {
	cases := []struct {
		name    string
		limit   int64
		content string
		ifVer   bool
		wantErr string
	}{
		{name: "恰好等于上限可以读取", limit: 4, content: "abcd"},
		{name: "超过上限返回错误", limit: 4, content: "abcde", wantErr: "exceeds the 4-byte read limit"},
		{name: "IfVersion 写入读取旧内容同样受上限约束", limit: 4, content: "abcde", ifVer: true, wantErr: "exceeds the 4-byte read limit"},
		{name: "上限大于文件时 IfVersion 正常比对", limit: 8, content: "abcde", ifVer: true},
		{name: "最大 int64 上限读到完整内容", limit: math.MaxInt64, content: "abcde"},
		{name: "最大 int64 上限下 IfVersion 正常比对", limit: math.MaxInt64, content: "abcde", ifVer: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(root, "f"), []byte(tc.content), 0o600))
			fsys, err := NewLocalFS(root, WithReadLimit(tc.limit))
			require.NoError(t, err)
			ctx := context.Background()
			if tc.ifVer {
				_, err = fsys.WriteFile(ctx, "f", []byte("x"), WriteIntent{IfVersion: versionOf([]byte(tc.content))})
			} else {
				var data []byte
				data, _, err = fsys.ReadFile(ctx, "f")
				if err == nil {
					require.Equal(t, tc.content, string(data))
				}
			}
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestLocalFSRejectsNonPositiveReadLimit(t *testing.T) {
	for _, limit := range []int64{0, -1} {
		_, err := NewLocalFS(t.TempDir(), WithReadLimit(limit))
		require.Error(t, err, "上限 %d 应被拒绝", limit)
	}
}

func TestLocalFSDefaultReadLimit(t *testing.T) {
	fsys, err := NewLocalFS(t.TempDir())
	require.NoError(t, err)
	require.Equal(t, int64(256<<20), fsys.maxRead)
}
