package changelogcheck_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// PATH 只含列出的工具，go 与超时命令换成桩，故可模拟缺少 timeout 的系统。
func TestVerifyAllExamplesReportsRealOutcome(t *testing.T) {
	const passthrough = "#!/bin/sh\nshift\nexec \"$@\"\n"
	cases := []struct {
		name    string
		timeout string // 超时命令名；空表示系统没有
		goBody  string
		wantOK  bool
		want    string
	}{
		{name: "正常示例", timeout: "timeout", goBody: "echo 正常", wantOK: true, want: "Passed: 1"},
		{name: "只有 gtimeout", timeout: "gtimeout", goBody: "echo 正常", wantOK: true, want: "Passed: 1"},
		{name: "没有超时命令", goBody: "echo 正常", want: "timeout"},
		{name: "缺少密钥按配置问题处理", timeout: "timeout", goBody: "echo '未设置 API key'; exit 1", wantOK: true, want: "Passed: 1"},
		{name: "panic 文本含配置字样", timeout: "timeout", goBody: "echo 'panic: tool not found: connecting refused'; exit 2", wantOK: true, want: "Failed: 1"},
		{name: "引用不存在的包", timeout: "timeout", goBody: "echo 'package example.com/m/removed not found'; exit 1", wantOK: true, want: "Failed: 1"},
	}
	script, err := os.ReadFile("../verify_all_examples.sh")
	if err != nil {
		t.Fatal(err)
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			bin := filepath.Join(root, "bin")
			write := func(name, body string) {
				t.Helper()
				name = filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(name), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(name, []byte(body), 0o700); err != nil { //nolint:gosec // 测试用可执行桩
					t.Fatal(err)
				}
			}
			write("scripts/verify_all_examples.sh", string(script))
			write("examples/orders/main.go", "package main\n\nfunc main() {}\n")
			write("bin/go", "#!/bin/sh\n"+tc.goBody+"\n")
			if tc.timeout != "" {
				write("bin/"+tc.timeout, passthrough)
			}
			for _, tool := range []string{"date", "find", "xargs", "grep", "sort", "wc", "dirname", "basename"} {
				path, err := exec.LookPath(tool)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path, filepath.Join(bin, tool)); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(bash, filepath.Join(root, "scripts/verify_all_examples.sh"))
			cmd.Env = []string{"PATH=" + bin}
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.wantOK || !strings.Contains(string(out), tc.want) {
				t.Fatalf("wantOK=%v want=%q, err=%v\n%s", tc.wantOK, tc.want, err, out)
			}
		})
	}
}
