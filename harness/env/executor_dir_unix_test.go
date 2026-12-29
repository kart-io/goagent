//go:build unix

package env

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// 工作目录必须落在工作区内：.. 与指向外部的符号链接都不能让命令跑到根目录之外。
func TestExecutorDirStaysInWorkspace(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "sub"), 0o755))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "escape")))
	require.NoError(t, os.Symlink("sub", filepath.Join(root, "inner")))
	realRoot, err := filepath.EvalSymlinks(root)
	require.NoError(t, err)

	docker, argsFile := recordingDocker(t)
	tests := []struct {
		name      string
		dir       string
		wantLocal string
		wantW     string
		wantErr   bool
	}{
		{name: "根目录", dir: "", wantLocal: realRoot, wantW: "/workspace"},
		{name: "子目录", dir: "sub", wantLocal: filepath.Join(realRoot, "sub"), wantW: "/workspace/sub"},
		{name: "内部符号链接", dir: "inner", wantLocal: filepath.Join(realRoot, "sub"), wantW: "/workspace/sub"},
		{name: "上级目录", dir: "../..", wantErr: true},
		{name: "先进后出", dir: "sub/../../x", wantErr: true},
		{name: "外部符号链接", dir: "escape", wantErr: true},
		{name: "根内绝对路径", dir: filepath.Join(root, "sub"), wantLocal: filepath.Join(realRoot, "sub"), wantW: "/workspace/sub"},
		{name: "根外绝对路径", dir: outside, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := LocalExecutor{Root: root}.Run(context.Background(), Command{Argv: []string{"pwd"}, Dir: tt.dir})
			if tt.wantErr {
				require.ErrorIs(t, err, ErrOutsideWorkspace)
			} else {
				require.NoError(t, err)
				require.Equal(t, tt.wantLocal+"\n", string(res.Output))
			}

			if err := os.Remove(argsFile); err != nil && !os.IsNotExist(err) {
				require.NoError(t, err)
			}
			_, err = DockerExecutor{Root: root, Image: "fake", Docker: docker}.Run(context.Background(), Command{Argv: []string{"pwd"}, Dir: tt.dir})
			args, readErr := os.ReadFile(argsFile)
			if tt.wantErr {
				require.ErrorIs(t, err, ErrOutsideWorkspace)
				require.True(t, os.IsNotExist(readErr), "越界时不应调用 docker")
				return
			}
			require.NoError(t, err)
			require.NoError(t, readErr)
			require.Contains(t, string(args), "\n-v\n"+realRoot+":/workspace\n")
			require.Contains(t, string(args), "\n-w\n"+tt.wantW+"\n")
		})
	}
}

// 工作目录不存在或是文件时两种执行器都报错，且不调用 docker：docker -w 会在宿主机工作区里创建该目录。
func TestExecutorRejectsMissingDir(t *testing.T) {
	l := newLocal(t)
	put(t, l, "说明.txt", "内容")
	docker, argsFile := recordingDocker(t)
	require.NoError(t, os.Remove(argsFile))
	for _, dir := range []string{"没有/这个目录", "说明.txt"} {
		for _, e := range []Executor{
			LocalExecutor{Root: l.Root()},
			DockerExecutor{Root: l.Root(), Image: "fake", Docker: docker},
		} {
			_, err := e.Run(t.Context(), Command{Argv: []string{"pwd"}, Dir: dir})
			require.Error(t, err, "%T %s", e, dir)
		}
	}
	require.NoFileExists(t, argsFile)
	require.NoDirExists(t, filepath.Join(l.Root(), "没有"))
}

// docker -v 用冒号分隔字段，根目录含冒号会被拆错；相对根目录会被当作命名卷。
func TestDockerExecutorRejectsAmbiguousRoot(t *testing.T) {
	base := t.TempDir()
	colon := filepath.Join(base, "a:b")
	require.NoError(t, os.Mkdir(colon, 0o755))
	docker, argsFile := recordingDocker(t)
	require.NoError(t, os.Remove(argsFile))

	_, err := DockerExecutor{Root: colon, Image: "fake", Docker: docker}.Run(context.Background(), Command{Argv: []string{"pwd"}})
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), ":"), "err=%v", err)
	_, statErr := os.Stat(argsFile)
	require.True(t, os.IsNotExist(statErr), "根目录不合法时不应调用 docker")
}

// 以 - 开头的镜像名会被 docker create、image inspect、pull 当作选项解析，必须在调用 docker 前拒绝。
func TestDockerExecutorRejectsFlagLikeImage(t *testing.T) {
	tests := []struct {
		name     string
		image    string
		rejected bool
	}{
		{"短选项", "-v", true},
		{"长选项", "--privileged", true},
		{"只有连字符", "-", true},
		{"合法镜像会调用 docker", "fake", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// 任何子命令（含延迟执行的 rm）都留下标记；合法镜像一例确认标记机制本身有效。
			dir := t.TempDir()
			called := filepath.Join(dir, "called")
			docker := filepath.Join(dir, "docker")
			require.NoError(t, os.WriteFile(docker, []byte("#!/bin/sh\ntouch '"+called+"'\n"), 0o755))

			_, err := DockerExecutor{Root: t.TempDir(), Image: tt.image, Docker: docker}.Run(context.Background(), Command{Argv: []string{"pwd"}})
			_, statErr := os.Stat(called)
			if !tt.rejected {
				require.NoError(t, err)
				require.NoError(t, statErr, "合法镜像应调用 docker")
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.image)
			require.True(t, os.IsNotExist(statErr), "镜像名不合法时不应调用 docker")
		})
	}
}

// 根目录为空时不能退化为宿主进程的当前目录；相对根目录按绝对路径挂载，不会被 docker 当作命名卷。
func TestExecutorRoot(t *testing.T) {
	base := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(base, "ws"), 0o755))
	realWS, err := filepath.EvalSymlinks(filepath.Join(base, "ws"))
	require.NoError(t, err)
	t.Chdir(base)
	docker, argsFile := recordingDocker(t)

	tests := []struct {
		name    string
		root    string
		wantDir string
	}{
		{name: "空根目录", root: ""},
		{name: "相对根目录", root: "ws", wantDir: realWS},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := LocalExecutor{Root: tt.root}.Run(context.Background(), Command{Argv: []string{"pwd"}})
			_, dockerErr := DockerExecutor{Root: tt.root, Image: "fake", Docker: docker}.Run(context.Background(), Command{Argv: []string{"pwd"}})
			if tt.wantDir == "" {
				require.Error(t, err)
				require.Error(t, dockerErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantDir+"\n", string(res.Output))
			require.NoError(t, dockerErr)
			args, err := os.ReadFile(argsFile)
			require.NoError(t, err)
			require.Contains(t, string(args), "\n-v\n"+tt.wantDir+":/workspace\n")
		})
	}
}

// recordingDocker 记录 create 的参数（每行一个），其余子命令直接成功。
func recordingDocker(t *testing.T) (docker, argsFile string) {
	t.Helper()
	dir := t.TempDir()
	argsFile = filepath.Join(dir, "args")
	script := `#!/bin/bash
case "$1" in
create) printf '\n' > ` + argsFile + `; printf '%s\n' "$@" >> ` + argsFile + `; echo id ;;
esac
exit 0
`
	docker = filepath.Join(dir, "docker")
	require.NoError(t, os.WriteFile(docker, []byte(script), 0o755))
	require.NoError(t, os.WriteFile(argsFile, nil, 0o600))
	return docker, argsFile
}
