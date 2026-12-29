// Package shell 提供 Shell 命令工具的测试
// 本文件测试 ShellTool 命令执行工具的功能
package shell

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/interfaces"
)

// TestNewShellTool 测试创建 Shell 工具
func TestNewShellTool(t *testing.T) {
	allowedCommands := []string{"echo", "ls", "pwd"}
	timeout := 10 * time.Second

	tool := NewShellTool(allowedCommands, timeout)

	if tool.Name() != "shell" {
		t.Errorf("Expected name 'shell', got: %s", tool.Name())
	}

	if tool.Description() == "" {
		t.Error("Expected non-empty description")
	}

	if tool.ArgsSchema() == "" {
		t.Error("Expected non-empty args schema")
	}

	if tool.timeout != timeout {
		t.Errorf("Expected timeout %v, got: %v", timeout, tool.timeout)
	}
}

// TestNewShellTool_DefaultTimeout 测试默认超时设置
func TestNewShellTool_DefaultTimeout(t *testing.T) {
	tool := NewShellTool([]string{"echo"}, 0)

	if tool.timeout != 30*time.Second {
		t.Errorf("Expected default timeout 30s, got: %v", tool.timeout)
	}
}

// TestShellTool_Run_Success 测试成功执行命令
func TestShellTool_Run_Success(t *testing.T) {
	tool := NewShellTool([]string{"echo"}, 30*time.Second)
	ctx := context.Background()

	input := &interfaces.ToolInput{
		Args: map[string]interface{}{
			"command": "echo",
			"args":    []interface{}{"hello", "world"},
		},
	}

	output, err := tool.Invoke(ctx, input)
	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if !output.Success {
		t.Errorf("Expected successful output, got error: %s", output.Error)
	}

	result, ok := output.Result.(map[string]interface{})
	if !ok {
		t.Fatal("Expected result to be a map")
	}

	if result["exit_code"] != 0 {
		t.Errorf("Expected exit code 0, got: %v", result["exit_code"])
	}

	outputStr, ok := result["output"].(string)
	if !ok {
		t.Fatal("Expected output to be a string")
	}

	if !strings.Contains(outputStr, "hello") {
		t.Errorf("Expected output to contain 'hello', got: %s", outputStr)
	}
}

// TestShellTool_Run_EmptyCommand 测试空命令的错误处理
func TestShellTool_Run_EmptyCommand(t *testing.T) {
	tool := NewShellTool([]string{"echo"}, 30*time.Second)
	ctx := context.Background()

	input := &interfaces.ToolInput{
		Args: map[string]interface{}{
			"command": "",
		},
	}

	output, err := tool.Invoke(ctx, input)
	if err == nil {
		t.Error("Expected error for empty command")
	}

	if output.Success {
		t.Error("Expected unsuccessful output")
	}
}

// TestShellTool_Run_NoCommand 测试缺少命令参数的错误处理
func TestShellTool_Run_NoCommand(t *testing.T) {
	tool := NewShellTool([]string{"echo"}, 30*time.Second)
	ctx := context.Background()

	input := &interfaces.ToolInput{
		Args: map[string]interface{}{},
	}

	output, err := tool.Invoke(ctx, input)
	if err == nil {
		t.Error("Expected error when command is missing")
	}

	if output.Success {
		t.Error("Expected unsuccessful output")
	}
}

// TestShellTool_Run_CommandNotAllowed 测试未授权命令的错误处理
func TestShellTool_Run_CommandNotAllowed(t *testing.T) {
	tool := NewShellTool([]string{"echo"}, 30*time.Second)
	ctx := context.Background()

	input := &interfaces.ToolInput{
		Args: map[string]interface{}{
			"command": "rm", // Not in whitelist
		},
	}

	output, err := tool.Invoke(ctx, input)
	if err == nil {
		t.Error("Expected error for command not in whitelist")
	}

	if output.Success {
		t.Error("Expected unsuccessful output")
	}

	if !strings.Contains(output.Error, "not allowed") {
		t.Errorf("Expected error message about command not allowed, got: %s", output.Error)
	}

	// Check metadata contains allowed commands
	if output.Metadata == nil {
		t.Error("Expected metadata to be present")
	}
}

// TestShellTool_Run_DangerousCharacters 测试危险字符的安全性检查
func TestShellTool_Run_DangerousCharacters(t *testing.T) {
	// Add the dangerous commands to whitelist to test the dangerous character validation
	tool := NewShellTool([]string{"echo;rm", "echo|grep", "echo&ls", "echo`pwd`", "echo$HOME", "echo>file", "echo<file"}, 30*time.Second)
	ctx := context.Background()

	dangerousCommands := []string{
		"echo;rm",
		"echo|grep",
		"echo&ls",
		"echo`pwd`",
		"echo$HOME",
		"echo>file",
		"echo<file",
	}

	for _, cmd := range dangerousCommands {
		input := &interfaces.ToolInput{
			Args: map[string]interface{}{
				"command": cmd,
			},
		}

		output, err := tool.Invoke(ctx, input)

		// Should fail due to dangerous characters, even though they're in whitelist
		if err == nil && output.Success {
			t.Errorf("Expected error for dangerous command: %s", cmd)
		}

		// Check that error message mentions dangerous characters
		errorFound := false
		if err != nil && strings.Contains(err.Error(), "dangerous") {
			errorFound = true
		}
		if output.Error != "" && strings.Contains(output.Error, "dangerous") {
			errorFound = true
		}

		if !errorFound {
			t.Errorf("Expected error about dangerous characters for: %s, got err: %v, output.Error: %s", cmd, err, output.Error)
		}
	}
}

// TestShellTool_Run_WithWorkDir 测试指定工作目录执行命令
func TestShellTool_Run_WithWorkDir(t *testing.T) {
	// Skip on Windows due to path differences
	if runtime.GOOS == "windows" {
		t.Skip("Skipping on Windows")
	}

	tool := NewShellTool([]string{"pwd"}, 30*time.Second)
	ctx := context.Background()

	input := &interfaces.ToolInput{
		Args: map[string]interface{}{
			"command":  "pwd",
			"work_dir": "/tmp",
		},
	}

	output, err := tool.Invoke(ctx, input)
	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if !output.Success {
		t.Errorf("Expected successful output, got error: %s", output.Error)
	}

	result, ok := output.Result.(map[string]interface{})
	if !ok {
		t.Fatal("Expected result to be a map")
	}

	outputStr, ok := result["output"].(string)
	if !ok {
		t.Fatal("Expected output to be a string")
	}

	if !strings.Contains(outputStr, "tmp") {
		t.Errorf("Expected output to contain 'tmp', got: %s", outputStr)
	}
}

// TestShellTool_Run_WithTimeout 测试超时控制
func TestShellTool_Run_WithTimeout(t *testing.T) {
	tool := NewShellTool([]string{"sleep"}, 30*time.Second)
	ctx := context.Background()

	input := &interfaces.ToolInput{
		Args: map[string]interface{}{
			"command": "sleep",
			"args":    []interface{}{"10"}, // Sleep for 10 seconds
			"timeout": float64(1),          // But timeout after 1 second
		},
	}

	start := time.Now()
	output, _ := tool.Invoke(ctx, input)
	duration := time.Since(start)

	if duration > 3*time.Second {
		t.Errorf("Expected command to timeout quickly, took: %v", duration)
	}

	if output.Success {
		t.Error("Expected unsuccessful output due to timeout")
	}
}

// TestShellTool_GetAllowedCommands 测试获取允许的命令列表
func TestShellTool_GetAllowedCommands(t *testing.T) {
	allowedCommands := []string{"echo", "ls", "pwd"}
	tool := NewShellTool(allowedCommands, 30*time.Second)

	commands := tool.GetAllowedCommands()

	if len(commands) != 3 {
		t.Errorf("Expected 3 allowed commands, got: %d", len(commands))
	}

	// Check all commands are present
	commandMap := make(map[string]bool)
	for _, cmd := range commands {
		commandMap[cmd] = true
	}

	for _, expected := range allowedCommands {
		if !commandMap[expected] {
			t.Errorf("Expected command %s to be in allowed commands", expected)
		}
	}
}

// TestShellTool_IsCommandAllowed 测试检查命令是否被允许
func TestShellTool_IsCommandAllowed(t *testing.T) {
	tool := NewShellTool([]string{"echo", "ls"}, 30*time.Second)

	if !tool.IsCommandAllowed("echo") {
		t.Error("Expected 'echo' to be allowed")
	}

	if !tool.IsCommandAllowed("ls") {
		t.Error("Expected 'ls' to be allowed")
	}

	if tool.IsCommandAllowed("rm") {
		t.Error("Expected 'rm' to not be allowed")
	}
}

// TestShellToolBuilder_New 测试创建 ShellTool 构建器
func TestShellToolBuilder_New(t *testing.T) {
	builder := NewShellToolBuilder()

	if builder == nil {
		t.Fatal("Expected non-nil builder")
	}

	if builder.timeout != 30*time.Second {
		t.Errorf("Expected default timeout 30s, got: %v", builder.timeout)
	}
}

// TestShellToolBuilder_WithAllowedCommands 测试设置允许的命令
func TestShellToolBuilder_WithAllowedCommands(t *testing.T) {
	builder := NewShellToolBuilder()
	builder.WithAllowedCommands("echo", "ls").WithAllowedCommands("pwd")

	if len(builder.allowedCommands) != 3 {
		t.Errorf("Expected 3 allowed commands, got: %d", len(builder.allowedCommands))
	}
}

// TestShellToolBuilder_WithTimeout 测试设置超时时间
func TestShellToolBuilder_WithTimeout(t *testing.T) {
	builder := NewShellToolBuilder()
	timeout := 60 * time.Second

	builder.WithTimeout(timeout)

	if builder.timeout != timeout {
		t.Errorf("Expected timeout %v, got: %v", timeout, builder.timeout)
	}
}

// TestShellToolBuilder_Build 测试使用构建器构建工具
func TestShellToolBuilder_Build(t *testing.T) {
	builder := NewShellToolBuilder()
	tool := builder.
		WithAllowedCommands("echo", "ls").
		WithTimeout(45 * time.Second).
		Build()

	if tool == nil {
		t.Fatal("Expected non-nil tool")
	}

	if tool.timeout != 45*time.Second {
		t.Errorf("Expected timeout 45s, got: %v", tool.timeout)
	}

	if !tool.IsCommandAllowed("echo") {
		t.Error("Expected 'echo' to be allowed")
	}
}

// TestCommonShellTools 测试获取常用 Shell 工具列表
func TestCommonShellTools(t *testing.T) {
	tools := CommonShellTools()

	if len(tools) == 0 {
		t.Error("Expected at least one common tool")
	}

	for _, tool := range tools {
		if tool == nil {
			t.Error("Expected non-nil tool")
		}

		if tool.Name() != "shell" {
			t.Errorf("Expected name 'shell', got: %s", tool.Name())
		}
	}
}

// TestShellTool_Run_CommandSuccess 测试命令成功执行
func TestShellTool_Run_CommandSuccess(t *testing.T) {
	tool := NewShellTool([]string{"echo"}, 30*time.Second)
	ctx := context.Background()

	input := &interfaces.ToolInput{
		Args: map[string]interface{}{
			"command": "echo",
			"args":    []interface{}{"test"},
		},
	}

	output, err := tool.Invoke(ctx, input)
	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if !output.Success {
		t.Error("Expected successful output")
	}

	result := output.Result.(map[string]interface{})
	if result["command"] != "echo" {
		t.Errorf("Expected command 'echo' in result, got: %v", result["command"])
	}
}

// TestShellTool_Run_InvalidCommand 测试无效命令的错误处理
func TestShellTool_Run_InvalidCommand(t *testing.T) {
	tool := NewShellTool([]string{"nonexistentcommand123"}, 30*time.Second)
	ctx := context.Background()

	input := &interfaces.ToolInput{
		Args: map[string]interface{}{
			"command": "nonexistentcommand123",
		},
	}

	output, err := tool.Invoke(ctx, input)

	// Should fail either with error or unsuccessful output
	if err == nil && output.Success {
		t.Error("Expected error or unsuccessful output for non-existent command")
	}

	// If we get a result, it should contain execution info
	if output.Result != nil {
		result, ok := output.Result.(map[string]interface{})
		if ok {
			// Exit code might be 0 if the command failed before execution
			// The important thing is that the operation failed overall
			_ = result["exit_code"]
		}
	}
}

// TestShellTool_Metadata 测试命令执行的元数据
func TestShellTool_Metadata(t *testing.T) {
	tool := NewShellTool([]string{"echo"}, 30*time.Second)
	ctx := context.Background()

	input := &interfaces.ToolInput{
		Args: map[string]interface{}{
			"command":  "echo",
			"args":     []interface{}{"test"},
			"work_dir": "/tmp",
			"timeout":  float64(10),
		},
	}

	output, err := tool.Invoke(ctx, input)
	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if output.Metadata == nil {
		t.Fatal("Expected metadata to be present")
	}

	if output.Metadata["work_dir"] != "/tmp" {
		t.Error("Expected work_dir in metadata")
	}

	if output.Metadata["timeout"] == nil {
		t.Error("Expected timeout in metadata")
	}
}

func shellOutput(t *testing.T, out *interfaces.ToolOutput, err error) string {
	t.Helper()
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	result, ok := out.Result.(map[string]interface{})
	if !ok {
		t.Fatal("Expected result to be a map")
	}
	return result["output"].(string)
}

// TestShellTool_ExecuteScriptPassesArgs 测试脚本参数传给 bash
func TestShellTool_ExecuteScriptPassesArgs(t *testing.T) {
	script := filepath.Join(t.TempDir(), "args.sh")
	if err := os.WriteFile(script, []byte("echo \"$1-$2\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := NewShellTool([]string{"bash"}, 5*time.Second)
	out, err := tool.ExecuteScript(context.Background(), script, []string{"a", "b"})
	if got := shellOutput(t, out, err); !strings.Contains(got, "a-b") {
		t.Errorf("Expected script output 'a-b', got: %q", got)
	}
}

// TestShellTool_ExecutePipeline 测试管道执行，以及参数中的 shell 元字符被拒绝（否则经 bash -c 绕过白名单）
func TestShellTool_ExecutePipeline(t *testing.T) {
	tool := NewShellTool([]string{"bash", "echo", "tr"}, 5*time.Second)
	out, err := tool.ExecutePipeline(context.Background(), []string{"echo hello", "tr a-z A-Z"})
	if got := shellOutput(t, out, err); !strings.Contains(got, "HELLO") {
		t.Errorf("Expected 'HELLO', got: %q", got)
	}
	if _, err := NewShellTool([]string{"bash"}, 5*time.Second).ExecutePipeline(context.Background(), []string{"echo hello"}); err == nil {
		t.Error("Expected error for pipeline with non-whitelisted commands")
	}
	for _, cmd := range []string{"echo $(id)", "echo `id`", "echo a; id", "echo a && id", "echo a > /tmp/x"} {
		if _, err := tool.ExecutePipeline(context.Background(), []string{cmd}); err == nil {
			t.Errorf("Expected %q to be rejected", cmd)
		}
	}
}

// TestShellTool_TimeoutAcceptsInteger 测试整数超时（Go 调用方）同样生效
func TestShellTool_TimeoutAcceptsInteger(t *testing.T) {
	tool := NewShellTool([]string{"sleep"}, 10*time.Second)
	started := time.Now()
	output, _ := tool.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]interface{}{"command": "sleep", "args": []interface{}{"5"}, "timeout": 1}})
	if output.Success || time.Since(started) > 4*time.Second {
		t.Errorf("Expected timeout after 1s, took: %v", time.Since(started))
	}
}

// 命令输出可能含二进制或 GBK 字节，工具事件与持久记录编码时不能因此失败。
func TestShellToolNonUTF8OutputEncodes(t *testing.T) {
	out, err := NewShellTool([]string{"printf"}, 0).Invoke(context.Background(), &interfaces.ToolInput{
		Args: map[string]interface{}{"command": "printf", "args": []interface{}{`\377\376`}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := json.Marshal(out); err != nil {
		t.Fatalf("编码含非法 UTF-8 的输出失败: %v", err)
	}
}

// 模型给出的超时不能超过工具配置的超时。
func TestShellTool_TimeoutCappedByConfig(t *testing.T) {
	tool := NewShellTool([]string{"sleep"}, time.Second)
	started := time.Now()
	output, _ := tool.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]interface{}{"command": "sleep", "args": []interface{}{"5"}, "timeout": float64(3600)}})
	if output.Success || time.Since(started) > 4*time.Second {
		t.Errorf("Expected timeout capped at 1s, took: %v", time.Since(started))
	}
}

// 输出超过上限时截断，避免把无界输出读进内存和模型上下文。
func TestShellTool_OutputLimited(t *testing.T) {
	tool := NewShellTool([]string{"head"}, 10*time.Second)
	out, err := tool.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]interface{}{"command": "head", "args": []interface{}{"-c", "5000000", "/dev/zero"}}})
	if err != nil {
		t.Fatalf("Expected success, got: %v", err)
	}
	result := out.Result.(map[string]interface{})
	if got := len(result["output"].(string)); got != constants.DefaultShellMaxOutputBytes {
		t.Errorf("Expected output truncated to %d bytes, got %d", constants.DefaultShellMaxOutputBytes, got)
	}
	if result["truncated"] != true {
		t.Error("Expected truncated flag")
	}
}

// 换行在 bash -c 中等同于命令分隔符，不能借此绕过管道白名单。
func TestShellTool_ExecutePipelineRejectsNewline(t *testing.T) {
	tool := NewShellTool([]string{"bash", "echo"}, 5*time.Second)
	for _, cmd := range []string{"echo a\nid", "echo a\rid"} {
		if _, err := tool.ExecutePipeline(context.Background(), []string{cmd}); err == nil {
			t.Errorf("Expected %q to be rejected", cmd)
		}
	}
}

// 预设工具不能包含可经参数执行任意程序的命令。
func TestCommonShellToolsExcludeExecCapableCommands(t *testing.T) {
	for _, tool := range CommonShellTools() {
		for _, cmd := range []string{"find", "git", "curl", "wget"} {
			if tool.IsCommandAllowed(cmd) {
				t.Errorf("CommonShellTools should not allow %q", cmd)
			}
		}
	}
}

// 设置根目录后，工作目录默认为根目录，work_dir 不能经 .. 或符号链接离开根目录。
func TestShellTool_RootDirConfinesWorkDir(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	tool := NewShellToolBuilder().WithAllowedCommands("pwd").WithRootDir(root).Build()
	pwd := func(workDir string) (string, error) {
		args := map[string]interface{}{"command": "pwd"}
		if workDir != "" {
			args["work_dir"] = workDir
		}
		out, err := tool.Invoke(context.Background(), &interfaces.ToolInput{Args: args})
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(out.Result.(map[string]interface{})["output"].(string)), nil
	}
	resolved := func(p string) string { r, _ := filepath.EvalSymlinks(p); return r }

	for workDir, want := range map[string]string{"": root, "sub": sub, sub: sub, ".": root} {
		got, err := pwd(workDir)
		if err != nil || resolved(got) != resolved(want) {
			t.Errorf("work_dir %q: got %q, %v; want %q", workDir, got, err, want)
		}
	}
	for _, workDir := range []string{"..", "../", "/", outside, "escape", "sub/../.."} {
		if _, err := pwd(workDir); err == nil {
			t.Errorf("work_dir %q should be rejected", workDir)
		}
	}
}

// 命令没有启动时没有退出码，写 0 会被模型读成执行成功。
func TestShellTool_ExitCodeWhenNotStarted(t *testing.T) {
	tool := NewShellTool([]string{"not-installed-cmd"}, time.Second)
	out, err := tool.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{"command": "not-installed-cmd"}})
	require.ErrorContains(t, err, "executable file not found")
	require.False(t, out.Success)
	require.Equal(t, -1, out.Result.(map[string]any)["exit_code"])
}

func TestShellTool_RelativeRootDir(t *testing.T) {
	t.Chdir(t.TempDir())
	wd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll("项目/src", 0o755))
	tool := NewShellToolBuilder().WithAllowedCommands("pwd").WithTimeout(5 * time.Second).WithRootDir("项目").Build()
	run := func(dir string) error {
		_, err := tool.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{"command": "pwd", "work_dir": dir}})
		return err
	}
	require.NoError(t, run("src"))
	require.NoError(t, run(filepath.Join(wd, "项目", "src")))
	require.ErrorContains(t, run(wd), "inside the root dir")
}
