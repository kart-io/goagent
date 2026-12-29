package env

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// defaultMaxOutputBytes 是未显式指定 MaxOutputBytes 时单次命令采集的默认输出上限（4 MiB），
// 防止子进程持续写入 stdout/stderr 耗尽宿主机内存。
const (
	defaultMaxOutputBytes = 4 << 20
	defaultTmpfsSize      = "128m"
)

// localBaseEnv 是 LocalExecutor 子进程默认可见的最小宿主环境变量白名单，不含密钥与凭据。
var localBaseEnv = []string{"PATH", "LANG", "LC_ALL", "TZ", "TMPDIR"}

// LocalExecutor 在宿主机工作区目录中直接执行命令，不做文件系统与网络隔离。
// 默认仅继承最小环境变量白名单（PATH、LANG、LC_ALL、TZ、TMPDIR），避免泄露宿主密钥；
// 需透传额外变量时通过 Env 显式声明。
// Unix 上命令在独立进程组中运行，命令结束或超时后结束整个进程组；用 setsid 等方式脱离进程组的子进程不在此列。
type LocalExecutor struct {
	// Root 是工作区根目录，与 FileSystem 的根目录一致。
	Root string
	// MaxOutputBytes 限制合并后的 stdout/stderr 采集字节数；0 表示使用默认 4 MiB，负数报错。
	MaxOutputBytes int
	// Env 显式追加给子进程的环境变量：含 "=" 的条目直接传入（KEY=VALUE），其余按变量名从宿主环境透传。
	Env []string
}

func (e LocalExecutor) environ() []string {
	out := make([]string, 0, len(localBaseEnv)+len(e.Env))
	for _, name := range localBaseEnv {
		if v, ok := os.LookupEnv(name); ok {
			out = append(out, name+"="+v)
		}
	}
	for _, item := range e.Env {
		if strings.Contains(item, "=") {
			out = append(out, item)
			continue
		}
		if v, ok := os.LookupEnv(item); ok {
			out = append(out, item+"="+v)
		}
	}
	return out
}

// Capabilities 实现 Executor。
func (LocalExecutor) Capabilities() Capabilities { return Capabilities{Network: true} }

// Run 实现 Executor。
func (e LocalExecutor) Run(ctx context.Context, cmd Command) (Result, error) {
	if len(cmd.Argv) == 0 {
		return Result{}, errors.New("empty command")
	}
	maxOutput, err := resolveMaxOutputBytes(e.MaxOutputBytes)
	if err != nil {
		return Result{}, err
	}
	root, rel, err := workDir(e.Root, cmd.Dir)
	if err != nil {
		return Result{}, err
	}
	c := exec.CommandContext(ctx, cmd.Argv[0], cmd.Argv[1:]...) // #nosec G204 -- 执行调用方给出的命令正是 LocalExecutor 的职责；参数按 argv 传递，不经 shell
	c.Dir = filepath.Join(root, filepath.FromSlash(rel))
	c.Env = e.environ()
	// 后台子进程可能一直持有输出管道，命令退出或超时后最多再等 1 秒。
	c.WaitDelay = time.Second
	isolateProcessGroup(c)
	res, err := runExec(ctx, c, maxOutput)
	_ = killProcessGroup(c)
	return res, err
}

// DockerExecutor 在一次性容器中执行命令：工作区挂载到 /workspace，默认断网、
// 丢弃全部 Linux capabilities 并禁止提权（--cap-drop ALL --security-opt no-new-privileges），
// 在宿主机上以当前用户的 uid:gid 运行以免生成 root 所有的文件，HOME 设为 /tmp。
type DockerExecutor struct {
	// Root 是挂载进容器的宿主机工作区目录。
	Root string
	// Image 是容器镜像，需包含要执行的命令（如 git、go）；镜像自带的 ENTRYPOINT 与 CMD 不参与执行。
	Image string
	// Network 是 docker --network 的取值，空串表示 "none"。
	Network string
	// ReadOnly 以只读方式挂载工作区。
	ReadOnly bool
	// ReadOnlyRootFS 为 true 时启用 --read-only 并挂载有界 --tmpfs /tmp:rw,noexec,nosuid。
	// 注意：noexec 会阻止在 /tmp 下直接执行临时二进制（如默认 GOTMPDIR=/tmp 的 go test / go run），
	// 此类工作负载需设置可执行的临时目录或保持 ReadOnlyRootFS 为 false。
	ReadOnlyRootFS bool
	// TmpfsSize 配合 ReadOnlyRootFS 控制 /tmp tmpfs 大小（如 "128m"）；空串表示默认 "128m"。
	TmpfsSize string
	// Runtime 是 docker --runtime 的取值（如 "runsc" 用于 gVisor）；空串使用守护进程默认运行时。
	Runtime string
	// Memory 是 docker --memory 的取值（如 "512m"、"1g"）；空串不设上限。
	Memory string
	// CPUs 是 docker --cpus 的取值（如 "1"、"0.5"）；空串不设上限。
	CPUs string
	// PIDsLimit 是 docker --pids-limit 的取值（如 128）；0 不设上限，负数报错。
	PIDsLimit int
	// MaxOutputBytes 限制合并后的 stdout/stderr 采集字节数；0 表示使用默认 4 MiB，负数报错。
	MaxOutputBytes int
	// Docker 是 docker 可执行文件，空串表示 "docker"。
	Docker string
}

// Capabilities 实现 Executor。
func (e DockerExecutor) Capabilities() Capabilities {
	return Capabilities{Container: true, Network: e.Network != "" && e.Network != "none", ReadOnlyRoot: e.ReadOnly}
}

// Run 实现 Executor。先创建再启动容器，结束时强制删除，ctx 何时结束都会尝试删除容器；
// 删除失败时返回的 error 含容器名，即使命令已正常结束，此时 Result 仍是命令的结果。
// docker 自身失败（守护进程不可用、镜像拉取失败、运行时或网络无效）返回 error，不会当作命令的退出码。
func (e DockerExecutor) Run(ctx context.Context, cmd Command) (res Result, err error) {
	if len(cmd.Argv) == 0 {
		return Result{}, errors.New("empty command")
	}
	// docker 把空的 --entrypoint 当作清除入口，会改为执行 Argv[1]。
	if cmd.Argv[0] == "" {
		return Result{}, errors.New("command name is empty")
	}
	if e.Image == "" {
		return Result{}, errors.New("docker executor image is required")
	}
	// 镜像名作为位置参数传给 docker，以 - 开头时会被当作选项解析。
	if strings.HasPrefix(e.Image, "-") {
		return Result{}, fmt.Errorf("docker executor image %q must not start with '-'", e.Image)
	}
	maxOutput, err := resolveMaxOutputBytes(e.MaxOutputBytes)
	if err != nil {
		return Result{}, err
	}
	if err := validateDockerOptions(e); err != nil {
		return Result{}, err
	}
	docker := e.Docker
	if docker == "" {
		docker = "docker"
	}
	network := e.Network
	if network == "" {
		network = "none"
	}
	root, rel, err := workDir(e.Root, cmd.Dir)
	if err != nil {
		return Result{}, err
	}
	// -v 以冒号分隔源、目标与选项，源路径里（盘符之外）的冒号会被误拆。
	if strings.Contains(root[len(filepath.VolumeName(root)):], ":") {
		return Result{}, fmt.Errorf("docker executor root %q must not contain ':'", root)
	}
	name, err := containerName()
	if err != nil {
		return Result{}, err
	}
	mount := root + ":/workspace"
	if e.ReadOnly {
		mount += ":ro"
	}
	// 不用 --rm：没能启动的容器会随即被守护进程删除，之后查不到它是否运行过。
	args := []string{
		"--name", name, "--network", network,
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"-v", mount, "-w", path.Join("/workspace", rel),
		// 以宿主机 uid 运行时镜像里没有对应用户，HOME 默认为不可写的 /，工具链缓存会写失败。
		"-e", "HOME=/tmp",
	}
	if e.ReadOnlyRootFS {
		tmpfsSize := e.TmpfsSize
		if tmpfsSize == "" {
			tmpfsSize = defaultTmpfsSize
		}
		args = append(args, "--read-only", "--tmpfs", "/tmp:rw,noexec,nosuid,size="+tmpfsSize)
	}
	if e.Runtime != "" {
		args = append(args, "--runtime", e.Runtime)
	}
	if e.Memory != "" {
		args = append(args, "--memory", e.Memory)
	}
	if e.CPUs != "" {
		args = append(args, "--cpus", e.CPUs)
	}
	if e.PIDsLimit > 0 {
		args = append(args, "--pids-limit", strconv.Itoa(e.PIDsLimit))
	}
	if uid, gid := os.Getuid(), os.Getgid(); uid >= 0 && gid >= 0 {
		args = append(args, "--user", strconv.Itoa(uid)+":"+strconv.Itoa(gid))
	}
	// 镜像自带的 ENTRYPOINT 会把 Argv 当成它的参数，显式覆盖才能执行 Argv[0]。
	args = append(args, "--entrypoint="+cmd.Argv[0], e.Image)
	args = append(args, cmd.Argv[1:]...)

	defer func() {
		// -v 连同镜像 VOLUME 声明的匿名卷一起删除。
		rmCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		out, rmErr := exec.CommandContext(rmCtx, docker, "rm", "-fv", name).CombinedOutput() // #nosec G204 -- docker 可执行文件由宿主配置，容器名由 containerName 随机生成
		// 创建失败时容器本就不存在，新旧版本的 docker 对此返回码不同。
		if rmErr != nil && !strings.Contains(strings.ToLower(string(out)), "no such container") {
			err = errors.Join(err, fmt.Errorf("remove container %s: %w: %s", name, rmErr, bytes.TrimSpace(out)))
		}
	}()
	if res, err = createContainer(ctx, docker, e.Image, args); err != nil {
		return res, err
	}
	c := exec.CommandContext(ctx, docker, "start", "-a", name) // #nosec G204 -- docker 可执行文件由宿主配置，容器名由 containerName 随机生成
	c.WaitDelay = time.Second
	res, err = runExec(ctx, c, maxOutput)
	if err != nil || res.ExitCode == 0 {
		return res, err
	}
	// docker start 自身失败也以 1 退出，输出又可由命令任意写出，只有容器状态能说明命令是否运行过。
	res.ExitCode, err = containerExitCode(ctx, docker, name, res)
	return res, err
}

func resolveMaxOutputBytes(n int) (int, error) {
	if n < 0 {
		return 0, fmt.Errorf("executor max output bytes must not be negative, got %d", n)
	}
	if n == 0 {
		return defaultMaxOutputBytes, nil
	}
	return n, nil
}

func validateDockerOptions(e DockerExecutor) error {
	if e.PIDsLimit < 0 {
		return fmt.Errorf("docker executor pids limit must not be negative, got %d", e.PIDsLimit)
	}
	for _, opt := range []struct {
		name string
		val  string
	}{
		{"runtime", e.Runtime},
		{"memory", e.Memory},
		{"cpus", e.CPUs},
		{"network", e.Network},
	} {
		if strings.HasPrefix(opt.val, "-") {
			return fmt.Errorf("docker executor %s %q must not start with '-'", opt.name, opt.val)
		}
	}
	if e.TmpfsSize != "" {
		if strings.HasPrefix(e.TmpfsSize, "-") || strings.ContainsAny(e.TmpfsSize, ", \t\r\n") {
			return fmt.Errorf("docker executor tmpfs size %q is invalid", e.TmpfsSize)
		}
	}
	return nil
}

// workDir 解析工作区根目录与 Command.Dir 的符号链接，返回真实根目录和其下的相对目录；
// 经 .. 或符号链接落到根目录之外时返回 ErrOutsideWorkspace，目录不存在或不是目录时返回错误。
func workDir(root, dir string) (realRoot, rel string, err error) {
	// 空根目录会被 filepath.Abs 当成当前目录，宿主进程的工作目录不应被当作工作区。
	if root == "" {
		return "", "", errors.New("executor root is required")
	}
	l, err := NewLocalFS(root)
	if err != nil {
		return "", "", err
	}
	if dir == "" {
		return l.Root(), ".", nil
	}
	abs, rel, err := l.abs(dir)
	if err != nil {
		return "", "", err
	}
	// 不存在的目录交给 docker -w 会在宿主机工作区里被创建出来。
	info, err := os.Stat(abs)
	if err != nil {
		return "", "", err
	}
	if !info.IsDir() {
		return "", "", fmt.Errorf("working directory %q is not a directory", dir)
	}
	return l.Root(), rel, nil
}

// createTimeout 限制不随 ctx 取消的 docker create。镜像已在本地，创建通常一两秒内完成。
const createTimeout = time.Minute

// createContainer 创建容器但不启动。docker run 被中断时守护进程可能仍在创建容器，之后的 rm 删不到它，
// 所以创建不随 ctx 取消，等容器确实存在后再由调用方删除。镜像不在本地时先拉取，拉取可以随 ctx 取消。
func createContainer(ctx context.Context, docker, image string, args []string) (Result, error) {
	for pulled := false; ; pulled = true {
		createCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), createTimeout)
		c := exec.CommandContext(createCtx, docker, append([]string{"create", "--pull", "never"}, args...)...) // #nosec G204 -- docker 与镜像由宿主配置且镜像名不以 - 开头，命令按 argv 传给容器，不经 shell
		c.WaitDelay = time.Second
		res, err := runExec(createCtx, c, defaultMaxOutputBytes)
		cancel()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return res, ctxErr
		}
		if err != nil || res.ExitCode == 0 || pulled {
			if err == nil && res.ExitCode != 0 {
				err = dockerFailure("create", res)
			}
			return res, err
		}
		inspect := exec.CommandContext(ctx, docker, "image", "inspect", image) // #nosec G204 -- docker 与镜像由宿主配置，镜像名不以 - 开头
		inspect.WaitDelay = time.Second
		if inspect.Run() == nil {
			return res, dockerFailure("create", res)
		}
		pull := exec.CommandContext(ctx, docker, "pull", "-q", image) // #nosec G204 -- docker 与镜像由宿主配置，镜像名不以 - 开头
		pull.WaitDelay = time.Second
		pullRes, pullErr := runExec(ctx, pull, defaultMaxOutputBytes)
		if pullErr != nil || pullRes.ExitCode != 0 {
			pullRes.Output = append(res.Output, pullRes.Output...)
			pullRes.Truncated = res.Truncated || pullRes.Truncated
			if pullErr == nil {
				pullErr = dockerFailure("pull", pullRes)
			}
			return pullRes, pullErr
		}
	}
}

// containerExitCode 在 docker start 非零退出后按容器状态返回命令的退出码。命令没有运行过时返回错误，
// 但守护进程判定为找不到命令（127）或不可执行（126）时与 docker run 一致，作为退出码返回。
func containerExitCode(ctx context.Context, docker, name string, started Result) (int, error) {
	c := exec.CommandContext(ctx, docker, "inspect", "--type", "container",
		"--format", "{{.State.Running}} {{.State.ExitCode}} {{.State.StartedAt}}", name) // #nosec G204 -- docker 可执行文件由宿主配置，容器名由 containerName 随机生成
	c.WaitDelay = time.Second
	state, err := runExec(ctx, c, defaultMaxOutputBytes)
	if err != nil {
		return started.ExitCode, err
	}
	if state.ExitCode != 0 {
		return started.ExitCode, errors.Join(dockerFailure("start", started), dockerFailure("inspect", state))
	}
	var running bool
	var code int
	var startedAt string
	if _, err := fmt.Sscan(string(state.Output), &running, &code, &startedAt); err != nil {
		return started.ExitCode, fmt.Errorf("parse docker inspect output %q: %w", state.Output, err)
	}
	if running {
		return started.ExitCode, fmt.Errorf("docker client exited while the command was still running: %w", dockerFailure("start", started))
	}
	// 从未启动的容器 StartedAt 是零值时间。
	if strings.HasPrefix(startedAt, "0001-01-01") && code != 126 && code != 127 {
		return started.ExitCode, dockerFailure("start", started)
	}
	return code, nil
}

// maxFailureOutput 限制错误文本里附带的 docker 输出，完整输出在 Result 中。
const maxFailureOutput = 1024

func dockerFailure(op string, res Result) error {
	out := bytes.TrimSpace(res.Output)
	if len(out) > maxFailureOutput {
		out = out[len(out)-maxFailureOutput:]
	}
	return fmt.Errorf("docker %s exited with status %d: %s", op, res.ExitCode, strings.ToValidUTF8(string(out), ""))
}

func containerName() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "goagent-env-" + hex.EncodeToString(b), nil
}

// limitedBuffer 在不超过 limit 的前提下收集 stdout/stderr；超出后继续丢弃数据并返回 len(p), nil，
// 防止子进程因输出管道写满阻塞或因无限输出耗尽宿主机内存。
type limitedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if rem := b.limit - b.buf.Len(); rem > 0 {
		if len(p) <= rem {
			_, _ = b.buf.Write(p)
		} else {
			_, _ = b.buf.Write(p[:rem])
			b.truncated = true
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return len(p), nil
}

func (b *limitedBuffer) snapshot() ([]byte, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes()), b.truncated
}

func runExec(ctx context.Context, c *exec.Cmd, maxOutputBytes int) (Result, error) {
	buf := &limitedBuffer{limit: maxOutputBytes}
	c.Stdout = buf
	c.Stderr = buf
	err := c.Run()
	out, truncated := buf.snapshot()
	res := Result{Output: out, Truncated: truncated}
	if err == nil {
		return res, nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return res, ctxErr
	}
	// 命令已退出，只是留在后台的子进程仍持有输出管道。
	if errors.Is(err, exec.ErrWaitDelay) && c.ProcessState != nil {
		res.ExitCode = c.ProcessState.ExitCode()
		return res, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		res.ExitCode = exitErr.ExitCode()
		return res, nil
	}
	return res, err
}
