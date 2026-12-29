package changelogcheck_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// 稳定包以基线与当前清单的并集为准：删清单行不能绕过门禁。go 换成桩，apidiff 的输出由 APIDIFF_OUT 给出。
func TestAPICompatCheckCoversDelistedPackages(t *testing.T) {
	const (
		removed = "- package example.com/m/tools/spill: removed\n"
		changed = "- ./tools/spill.New: changed from func(string) to func(int)\n"
	)
	cases := []struct {
		name, base, head, diff string
		allow                  string
		want                   []string // 失败时须报告的内容；空表示通过
	}{
		{name: "清单与 API 都未变", base: "core\ntools/spill\n", head: "core\ntools/spill\n"},
		{name: "实验包的变更不拦", base: "core\n", head: "core\n", diff: changed + removed},
		{name: "清单保留时改签名", base: "tools/spill\n", head: "tools/spill\n", diff: changed, want: []string{changed}},
		{name: "删清单行并改签名", base: "core\ntools/spill\n", head: "core\n", diff: changed, want: []string{changed, "tools/spill"}},
		{name: "删清单行并删包", base: "core\ntools/spill\n", head: "core\n", diff: removed, want: []string{removed}},
		{name: "只删清单行", base: "core\ntools/spill\n", head: "core\n", want: []string{"- ./tools/spill: "}},
		{name: "只改清单注释与顺序", base: "core\ntools/spill\n", head: "# 说明\ntools/spill\n\ncore\n"},
		{name: "新列入清单的包", base: "core\n", head: "core\ntools/spill\n"},
		{name: "基线早于稳定包清单", head: "tools/spill\n", diff: changed, want: []string{changed}},
		{name: "已声明破坏性变更时只报告", base: "core\ntools/spill\n", head: "core\n", diff: removed, allow: "1"},
	}
	script, err := os.ReadFile("../check_api_compat.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir, bin := filepath.Join(root, "work"), filepath.Join(root, "bin")
			write := func(name, body string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(name), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(name, []byte(body), 0o700); err != nil { //nolint:gosec // 测试用可执行桩
					t.Fatal(err)
				}
			}
			git := func(args ...string) {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
				cmd.Dir = dir
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			write(filepath.Join(bin, "go"), "#!/bin/sh\ncase \"$*\" in\n'list -m') echo example.com/m ;;\n*-incompatible*) printf '%s' \"$APIDIFF_OUT\" ;;\nesac\n")
			write(filepath.Join(dir, "scripts/check_api_compat.sh"), string(script))
			write(filepath.Join(dir, "scripts/exposurecheck/.keep"), "")
			if tc.base != "" {
				write(filepath.Join(dir, "scripts/stable-packages.txt"), tc.base)
			}
			git("init", "-q")
			git("add", "-A")
			git("commit", "-q", "-m", "基线")
			write(filepath.Join(dir, "scripts/stable-packages.txt"), tc.head)

			cmd := exec.Command("bash", "scripts/check_api_compat.sh", "HEAD")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "APIDIFF_OUT="+tc.diff, "ALLOW_BREAKING="+tc.allow)
			out, err := cmd.CombinedOutput()
			if (err == nil) != (len(tc.want) == 0) {
				t.Fatalf("want=%q, err=%v\n%s", tc.want, err, out)
			}
			for _, w := range tc.want {
				if !strings.Contains(string(out), w) {
					t.Fatalf("输出缺少 %q：\n%s", w, out)
				}
			}
		})
	}
}
