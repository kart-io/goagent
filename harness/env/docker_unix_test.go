//go:build unix

package env

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func fileUID(info os.FileInfo) uint32 {
	return info.Sys().(*syscall.Stat_t).Uid
}

// fakeDocker 模拟守护进程：创建在后台完成，客户端被杀也照样建出容器，这正是 docker run 被中断时泄漏容器的原因。
// 状态目录里一个文件代表一个容器，calls 记录每次调用的子命令。
func fakeDocker(t *testing.T, createDelay string) (docker, state string) {
	t.Helper()
	dir := t.TempDir()
	state = filepath.Join(dir, "containers")
	require.NoError(t, os.Mkdir(state, 0o755))
	script := `#!/bin/bash
state=` + state + `
echo "$1" >> ` + dir + `/calls
if [ "$1" = create ]; then printf '%s\n' "$@" > ` + dir + `/create_args; fi
name=""; prev=""
for a in "$@"; do [ "$prev" = --name ] && name=$a; prev=$a; done
case "$1" in
run|create)
  [ -n "$FAKE_CREATE_FAILS" ] && { echo "Error response from daemon: unknown or invalid runtime name: x" >&2; exit 1; }
  [ -n "$FAKE_IMAGE_MISSING" ] && [ ! -e ` + dir + `/pulled ] && { echo "Error response from daemon: No such image: x" >&2; exit 1; }
  bash -c "sleep ` + createDelay + `; touch $state/$name" </dev/null >/dev/null 2>&1 &
  while [ ! -e "$state/$name" ]; do sleep 0.02; done
  [ "$1" = create ] && { echo id-$name; exit 0; }
  sleep 30 ;;
start)
  name=$3
  [ -e "$state/$name" ] || { echo "Error response from daemon: No such container: $name" >&2; exit 1; }
  # 状态文件内容即 docker inspect 的结果：是否运行、退出码、启动时间。
  never=0001-01-01T00:00:00Z; now=2026-12-29T08:00:00Z
  case "$FAKE_START" in
  missing) echo 'Error response from daemon: failed to create task for container: exec: "x": executable file not found in $PATH' >&2; echo "false 127 $never" > "$state/$name"; exit 1 ;;
  denied) echo 'Error response from daemon: failed to create task for container: exec: "/etc/passwd": permission denied' >&2; echo "false 126 $never" > "$state/$name"; exit 1 ;;
  nonetwork) echo 'Error response from daemon: failed to set up container networking: network x not found' >&2; echo "false 128 $never" > "$state/$name"; exit 1 ;;
  spoof) echo 'Error response from daemon: failed to create task for container: executable file not found'; echo "false 1 $now" > "$state/$name"; exit 1 ;;
  detached) echo 'error during connect: EOF' >&2; echo "true 0 $now" > "$state/$name"; exit 1 ;;
  gone) echo 'Cannot connect to the Docker daemon' >&2; rm -f "$state/$name"; exit 1 ;;
  exit7) echo out; echo "false 7 $now" > "$state/$name"; exit 7 ;;
  flood) printf '0123456789%.0s' {1..20}; exit 0 ;;
  *) sleep 30 ;;
  esac ;;
rm) [ -n "$FAKE_RM_FAILS" ] && { echo "Error response from daemon: $FAKE_RM_FAILS" >&2; exit 1; }
  echo "$2" > ` + dir + `/rm_flags; rm -f "$state/$3" ;;
inspect) for name in "$@"; do :; done; cat "$state/$name" ;;
image) [ -n "$FAKE_CREATE_FAILS" ] ; exit ;;
pull) [ -n "$FAKE_PULL_FAILS" ] && { echo "Error response from daemon: pull access denied" >&2; exit 1; }
  touch ` + dir + `/pulled ;;
esac
`
	docker = filepath.Join(dir, "docker")
	require.NoError(t, os.WriteFile(docker, []byte(script), 0o755))
	return docker, state
}

func remaining(t *testing.T, state string) []string {
	t.Helper()
	entries, err := os.ReadDir(state)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// 超时落在创建期间或运行期间，都不能留下容器。
func TestDockerExecutorTimeoutLeavesNoContainer(t *testing.T) {
	for name, tc := range map[string]struct {
		createDelay string
		timeout     time.Duration
	}{
		"创建期间": {"0.6", 100 * time.Millisecond},
		"运行期间": {"0.05", 400 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			docker, state := fakeDocker(t, tc.createDelay)
			e := DockerExecutor{Root: t.TempDir(), Image: "fake", Docker: docker}
			ctx, cancel := context.WithTimeout(context.Background(), tc.timeout)
			defer cancel()
			_, err := e.Run(ctx, Command{Argv: []string{"sleep", "60"}})
			require.ErrorIs(t, err, context.DeadlineExceeded)
			time.Sleep(time.Second)
			require.Empty(t, remaining(t, state), "超时后容器必须删除")
			flags, err := os.ReadFile(filepath.Join(filepath.Dir(docker), "rm_flags"))
			require.NoError(t, err)
			require.Equal(t, "-fv\n", string(flags), "镜像声明的匿名卷须一并删除")
		})
	}
}

// 容器删不掉时须报告容器名，原来的错误与命令结果都保留；创建失败本就没有容器，不算清理失败。
func TestDockerExecutorReportsRemovalFailure(t *testing.T) {
	docker, state := fakeDocker(t, "0")
	e := DockerExecutor{Root: t.TempDir(), Image: "fake", Docker: docker}
	t.Setenv("FAKE_RM_FAILS", "守护进程繁忙")
	ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
	defer cancel()
	_, err := e.Run(ctx, Command{Argv: []string{"sleep", "60"}})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	left := remaining(t, state)
	require.Len(t, left, 1)
	require.ErrorContains(t, err, left[0])
	require.ErrorContains(t, err, "守护进程繁忙")

	t.Setenv("FAKE_START", "flood")
	res, err := e.Run(t.Context(), Command{Argv: []string{"x"}})
	require.ErrorContains(t, err, "remove container goagent-env-")
	require.NotEmpty(t, res.Output)

	t.Setenv("FAKE_RM_FAILS", "No such container: x")
	_, err = e.Run(t.Context(), Command{Argv: []string{"x"}})
	require.NoError(t, err)
}

// 容器没能启动时，退出码与 docker run 一致：找不到命令 127，不可执行 126。
func TestDockerExecutorStartFailureExitCode(t *testing.T) {
	for mode, want := range map[string]int{"missing": 127, "denied": 126, "exit7": 7} {
		t.Run(mode, func(t *testing.T) {
			docker, state := fakeDocker(t, "0")
			t.Setenv("FAKE_START", mode)
			e := DockerExecutor{Root: t.TempDir(), Image: "fake", Docker: docker}
			res, err := e.Run(context.Background(), Command{Argv: []string{"x"}})
			require.NoError(t, err)
			require.Equal(t, want, res.ExitCode, string(res.Output))
			require.Empty(t, remaining(t, state))
		})
	}
}

// 退出码取自容器状态：命令写出与守护进程报错相同的文字不影响它，启动失败的输出被截断也仍能识别。
func TestDockerExecutorExitCodeIgnoresOutput(t *testing.T) {
	for mode, want := range map[string]int{"spoof": 1, "missing": 127} {
		t.Run(mode, func(t *testing.T) {
			docker, _ := fakeDocker(t, "0")
			t.Setenv("FAKE_START", mode)
			e := DockerExecutor{Root: t.TempDir(), Image: "fake", Docker: docker, MaxOutputBytes: 90}
			res, err := e.Run(t.Context(), Command{Argv: []string{"x"}})
			require.NoError(t, err)
			require.Equal(t, want, res.ExitCode, string(res.Output))
		})
	}
}

// 命令没有运行、或 docker 客户端中途断开而结果未知时必须返回 error，不能让调用方当成命令以 1 退出。
func TestDockerExecutorReportsDockerFailure(t *testing.T) {
	for name, tc := range map[string]struct{ env, value, want string }{
		"创建失败":   {"FAKE_CREATE_FAILS", "1", "invalid runtime name"},
		"拉取失败":   {"FAKE_PULL_FAILS", "1", "pull access denied"},
		"网络不存在":  {"FAKE_START", "nonetwork", "network x not found"},
		"客户端断开":  {"FAKE_START", "detached", "still running"},
		"守护进程失联": {"FAKE_START", "gone", "Cannot connect"},
	} {
		t.Run(name, func(t *testing.T) {
			docker, state := fakeDocker(t, "0")
			t.Setenv(tc.env, tc.value)
			if tc.env == "FAKE_PULL_FAILS" {
				t.Setenv("FAKE_IMAGE_MISSING", "1")
			}
			e := DockerExecutor{Root: t.TempDir(), Image: "fake", Docker: docker}
			res, err := e.Run(t.Context(), Command{Argv: []string{"grep", "订单"}})
			require.ErrorContains(t, err, tc.want)
			require.NotEmpty(t, res.Output)
			require.Empty(t, remaining(t, state))
		})
	}
}

// 镜像不在本地时先拉取再创建；拉取随 ctx 取消，不会留下容器。
func TestDockerExecutorPullsMissingImage(t *testing.T) {
	docker, state := fakeDocker(t, "0")
	t.Setenv("FAKE_IMAGE_MISSING", "1")
	t.Setenv("FAKE_START", "exit7")
	e := DockerExecutor{Root: t.TempDir(), Image: "fake", Docker: docker}
	res, err := e.Run(context.Background(), Command{Argv: []string{"x"}})
	require.NoError(t, err)
	require.Equal(t, 7, res.ExitCode, string(res.Output))
	calls, err := os.ReadFile(filepath.Join(filepath.Dir(docker), "calls"))
	require.NoError(t, err)
	require.Equal(t, "create\nimage\npull\ncreate\nstart\ninspect\nrm\n", string(calls))
	require.Empty(t, remaining(t, state))
}

// 默认必须丢弃全部 capabilities 并禁止提权；配置资源配额、只读根文件系统与运行时（如 runsc）时精确传递参数。
func TestDockerExecutorHardeningArgs(t *testing.T) {
	docker, state := fakeDocker(t, "0")
	t.Setenv("FAKE_START", "exit7")
	e := DockerExecutor{
		Root:           t.TempDir(),
		Image:          "alpine:3",
		Docker:         docker,
		ReadOnly:       true,
		ReadOnlyRootFS: true,
		TmpfsSize:      "64m",
		Runtime:        "runsc",
		Memory:         "512m",
		CPUs:           "1",
		PIDsLimit:      64,
	}
	res, err := e.Run(context.Background(), Command{Argv: []string{"echo", "hi"}})
	require.NoError(t, err)
	require.Equal(t, 7, res.ExitCode)
	require.Empty(t, remaining(t, state))

	raw, err := os.ReadFile(filepath.Join(filepath.Dir(docker), "create_args"))
	require.NoError(t, err)
	args := string(raw)
	for _, want := range []string{
		"--cap-drop\nALL\n",
		"--security-opt\nno-new-privileges\n",
		"--network\nnone\n",
		"--read-only\n",
		"--tmpfs\n/tmp:rw,noexec,nosuid,size=64m\n",
		"--runtime\nrunsc\n",
		"--memory\n512m\n",
		"--cpus\n1\n",
		"--pids-limit\n64\n",
	} {
		require.Contains(t, args, want)
	}

	// 默认不开启 ReadOnlyRootFS 时不应传 --read-only / --tmpfs，但仍保留默认安全加固参数。
	docker2, state2 := fakeDocker(t, "0")
	e2 := DockerExecutor{Root: t.TempDir(), Image: "alpine:3", Docker: docker2}
	_, err = e2.Run(context.Background(), Command{Argv: []string{"echo", "hi"}})
	require.NoError(t, err)
	require.Empty(t, remaining(t, state2))
	raw2, err := os.ReadFile(filepath.Join(filepath.Dir(docker2), "create_args"))
	require.NoError(t, err)
	args2 := string(raw2)
	require.Contains(t, args2, "--cap-drop\nALL\n")
	require.Contains(t, args2, "--security-opt\nno-new-privileges\n")
	require.NotContains(t, args2, "--read-only\n")
	require.NotContains(t, args2, "--tmpfs\n")
}

// 镜像可能自带 ENTRYPOINT，Argv[0] 须作为入口传入，镜像名之后只有参数。
func TestDockerExecutorOverridesEntrypoint(t *testing.T) {
	docker, _ := fakeDocker(t, "0")
	t.Setenv("FAKE_START", "flood")
	e := DockerExecutor{Root: t.TempDir(), Image: "带入口的镜像", Docker: docker}
	_, err := e.Run(t.Context(), Command{Argv: []string{"sh", "-c", "echo 你好"}})
	require.NoError(t, err)
	args, err := os.ReadFile(filepath.Join(filepath.Dir(docker), "create_args"))
	require.NoError(t, err)
	require.Contains(t, string(args), "\n--entrypoint=sh\n带入口的镜像\n-c\necho 你好\n")

	_, err = e.Run(t.Context(), Command{Argv: []string{"", "rm"}})
	require.Error(t, err)
}

func TestDockerExecutorRejectsInvalidOptions(t *testing.T) {
	root := t.TempDir()
	for name, e := range map[string]DockerExecutor{
		"negative pids":    {Root: root, Image: "alpine:3", PIDsLimit: -1},
		"negative output":  {Root: root, Image: "alpine:3", MaxOutputBytes: -1},
		"dash runtime":     {Root: root, Image: "alpine:3", Runtime: "--privileged"},
		"dash memory":      {Root: root, Image: "alpine:3", Memory: "-1g"},
		"dash cpus":        {Root: root, Image: "alpine:3", CPUs: "-1"},
		"dash network":     {Root: root, Image: "alpine:3", Network: "--host"},
		"comma tmpfs size": {Root: root, Image: "alpine:3", ReadOnlyRootFS: true, TmpfsSize: "64m,exec"},
		"dash tmpfs size":  {Root: root, Image: "alpine:3", ReadOnlyRootFS: true, TmpfsSize: "-64m"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := e.Run(context.Background(), Command{Argv: []string{"true"}})
			require.Error(t, err)
		})
	}
}

func TestExecutorBoundedOutput(t *testing.T) {
	t.Run("LocalExecutor truncates oversized output", func(t *testing.T) {
		e := LocalExecutor{Root: t.TempDir(), MaxOutputBytes: 16}
		res, err := e.Run(context.Background(), Command{Argv: []string{"sh", "-c", "printf '012345678901234567890123456789'"}})
		require.NoError(t, err)
		require.Equal(t, 0, res.ExitCode)
		require.True(t, res.Truncated)
		require.Equal(t, "0123456789012345", string(res.Output))
	})

	t.Run("LocalExecutor keeps exact limit output untruncated", func(t *testing.T) {
		e := LocalExecutor{Root: t.TempDir(), MaxOutputBytes: 5}
		res, err := e.Run(context.Background(), Command{Argv: []string{"sh", "-c", "printf 'hello'"}})
		require.NoError(t, err)
		require.False(t, res.Truncated)
		require.Equal(t, "hello", string(res.Output))
	})

	t.Run("LocalExecutor keeps small output untruncated", func(t *testing.T) {
		e := LocalExecutor{Root: t.TempDir(), MaxOutputBytes: 64}
		res, err := e.Run(context.Background(), Command{Argv: []string{"sh", "-c", "printf 'hello'"}})
		require.NoError(t, err)
		require.False(t, res.Truncated)
		require.Equal(t, "hello", string(res.Output))
	})

	t.Run("LocalExecutor rejects negative MaxOutputBytes", func(t *testing.T) {
		e := LocalExecutor{Root: t.TempDir(), MaxOutputBytes: -1}
		_, err := e.Run(context.Background(), Command{Argv: []string{"true"}})
		require.Error(t, err)
	})

	t.Run("DockerExecutor truncates oversized output", func(t *testing.T) {
		docker, state := fakeDocker(t, "0")
		t.Setenv("FAKE_START", "flood")
		e := DockerExecutor{Root: t.TempDir(), Image: "fake", Docker: docker, MaxOutputBytes: 25}
		res, err := e.Run(context.Background(), Command{Argv: []string{"x"}})
		require.NoError(t, err)
		require.Equal(t, 0, res.ExitCode)
		require.True(t, res.Truncated)
		require.Len(t, res.Output, 25)
		require.Empty(t, remaining(t, state))
	})
}
