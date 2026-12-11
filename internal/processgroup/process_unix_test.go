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
