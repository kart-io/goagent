//go:build unix

package processgroup

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestKillReturnsProcessDone(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T) *exec.Cmd
	}{
		{"未启动", func(*testing.T) *exec.Cmd { return exec.Command("true") }},
		{"进程组已退出", func(t *testing.T) *exec.Cmd {
			cmd := exec.CommandContext(t.Context(), "true")
			Configure(cmd)
			if err := cmd.Run(); err != nil {
				t.Fatal(err)
			}
			return cmd
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := Kill(tt.setup(t)); !errors.Is(err, os.ErrProcessDone) {
				t.Fatalf("Kill = %v，期望 os.ErrProcessDone", err)
			}
		})
	}
}

// 命令已回收、进程组已空后，系统可能把编号分配给无关进程；Kill 与 Cancel 都不得误杀它。
func TestKillSparesReusedPID(t *testing.T) {
	victim := exec.Command("sleep", "30")
	victim.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := victim.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = victim.Wait(); close(exited) }()
	defer func() { _ = victim.Process.Kill(); <-exited }()

	cmd := exec.CommandContext(t.Context(), "true")
	Configure(cmd)
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	cmd.Process.Pid = victim.Process.Pid // 模拟编号被无关进程组长复用
	for name, kill := range map[string]func() error{"Kill": func() error { return Kill(cmd) }, "Cancel": cmd.Cancel} {
		if err := kill(); !errors.Is(err, os.ErrProcessDone) {
			t.Errorf("%s = %v，期望 os.ErrProcessDone", name, err)
		}
	}
	select {
	case <-exited:
		t.Fatal("无关进程被误杀")
	case <-time.After(200 * time.Millisecond):
	}
}

// 命令已回收但同组后台进程仍在时，仍须清理。
func TestKillCleansBackgroundAfterReap(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "sh", "-c", "sleep 30 >/dev/null 2>&1 &")
	Configure(cmd)
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if err := Kill(cmd); err != nil {
		t.Fatalf("Kill = %v，期望清理后台进程", err)
	}
}

func TestConfigureCancelKillsGrandchild(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", "sleep 30 & echo $!; wait")
	Configure(cmd)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(out)
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	grandchild, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	// 孙进程持有 stdout 写端，读到 EOF 说明它已退出；不依赖 PID，僵尸进程也不影响判断。
	eof := make(chan error, 1)
	go func() { _, err := io.Copy(io.Discard, r); eof <- err }()
	select {
	case err = <-eof:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		_ = syscall.Kill(grandchild, syscall.SIGKILL)
		<-eof
		_ = cmd.Wait()
		t.Fatalf("孙进程 %d 在取消后仍存活", grandchild)
	}
	if err = cmd.Wait(); err == nil {
		t.Fatal("取消后命令应以错误结束")
	}
}
