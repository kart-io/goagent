// Package changelogcheck_test covers scripts/check_breaking_changelog.sh.
package changelogcheck_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const baseLog = "# Changelog\n\n## [Unreleased]\n\n### 破坏性变更（`old`）：历史条目\n\n- 旧内容\n"

func TestBreakingChangelogCheck(t *testing.T) {
	script, err := filepath.Abs("../check_breaking_changelog.sh")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		files  map[string]string
		base   string
		wantOK bool
	}{
		{name: "未改 CHANGELOG", files: map[string]string{"a.go": "package a\n"}},
		{name: "只加普通条目", files: map[string]string{"CHANGELOG.md": baseLog + "- 修复某问题\n"}},
		{name: "正文提到破坏性变更", files: map[string]string{"CHANGELOG.md": baseLog + "- 与破坏性变更无关\n"}},
		{name: "只改旧标题措辞", files: map[string]string{"CHANGELOG.md": strings.Replace(baseLog, "历史条目", "历史条目修订", 1)}},
		{name: "只删除破坏性变更条目", files: map[string]string{"CHANGELOG.md": "# Changelog\n"}},
		{name: "条目写在已发布版本下", files: map[string]string{"CHANGELOG.md": baseLog + "\n## [0.1.0]\n\n### 破坏性变更：补记\n"}},
		{name: "其他文件出现破坏性变更字样", files: map[string]string{"README.md": "破坏性变更\n"}},
		{name: "新增中文条目", files: map[string]string{"CHANGELOG.md": baseLog + "\n### 破坏性变更（`x`）：说明\n"}, wantOK: true},
		{name: "新增英文条目", files: map[string]string{"CHANGELOG.md": baseLog + "\n### Breaking change (stable package x): why\n"}, wantOK: true},
		{name: "基线引用不存在", files: map[string]string{"CHANGELOG.md": baseLog + "### 破坏性变更\n"}, base: "no-such-ref"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			git := func(args ...string) {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
				cmd.Dir = dir
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			commit := func(files map[string]string) {
				t.Helper()
				for name, body := range files {
					if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				git("add", "-A")
				git("commit", "-q", "-m", "c")
			}
			git("init", "-q")
			commit(map[string]string{"CHANGELOG.md": baseLog})
			commit(tc.files)

			base := tc.base
			if base == "" {
				base = "HEAD^1"
			}
			cmd := exec.Command("bash", script, base)
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.wantOK {
				t.Fatalf("wantOK=%v, err=%v\n%s", tc.wantOK, err, out)
			}
		})
	}
}
