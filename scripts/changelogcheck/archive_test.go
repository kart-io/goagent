package changelogcheck_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	archiveLinks = "\n[Unreleased]: https://github.com/kart-io/goagent/compare/v0.1.0...HEAD\n"
	releasedLog  = "# Changelog\n\n## [Unreleased]\n\n### 修复\n\n- 修正记忆召回顺序\n" + archiveLinks
	archivedLog  = "# Changelog\n\n## [Unreleased]\n\n## [0.2.0] - 2026-12-28\n\n### 修复\n\n- 修正记忆召回顺序\n" + archiveLinks
	lateEntry    = "\n### 新增\n\n- 发版后才合并的条目\n"
)

func TestChangelogArchiveCheck(t *testing.T) {
	script, err := filepath.Abs("../check_changelog_archive.sh")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		tagged string // tag v0.2.0 处的内容；空表示不打 tag
		base   string
		head   string
		wantOK bool
	}{
		{name: "正常归档", tagged: releasedLog, base: releasedLog, head: archivedLog, wantOK: true},
		{name: "新条目留在 Unreleased", tagged: releasedLog, base: strings.Replace(releasedLog, archiveLinks, lateEntry+archiveLinks, 1),
			head: strings.Replace(archivedLog, "## [Unreleased]\n", "## [Unreleased]\n"+lateEntry, 1), wantOK: true},
		{name: "新条目混进已发布版本", tagged: releasedLog, base: strings.Replace(releasedLog, archiveLinks, lateEntry+archiveLinks, 1),
			head: strings.Replace(archivedLog, archiveLinks, lateEntry+archiveLinks, 1)},
		{name: "归档丢了条目", tagged: releasedLog, base: releasedLog, head: strings.Replace(archivedLog, "- 修正记忆召回顺序\n", "", 1)},
		{name: "归档时更正措辞", tagged: releasedLog, base: releasedLog, head: strings.Replace(archivedLog, "召回顺序", "召回的排序", 1), wantOK: true},
		{name: "新条目混进已有标题下", tagged: releasedLog, base: releasedLog, head: strings.Replace(archivedLog, archiveLinks, "- 发版后才合并的条目\n"+archiveLinks, 1)},
		{name: "已归档的段再改", tagged: releasedLog, base: archivedLog, head: strings.Replace(archivedLog, "- 修正记忆召回顺序\n", "- 修正记忆召回顺序\n- 补记\n", 1), wantOK: true},
		{name: "tag 处已有版本段", tagged: archivedLog, base: releasedLog, head: archivedLog, wantOK: true},
		{name: "尚未打 tag", base: releasedLog, head: archivedLog, wantOK: true},
		{name: "补记 tag 处没有条目的版本", tagged: "# Changelog\n\n## [Unreleased]\n" + archiveLinks, base: releasedLog, head: archivedLog, wantOK: true},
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
			commit := func(body string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, "CHANGELOG.md"), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
				git("add", "-A")
				git("commit", "-q", "--allow-empty", "-m", "c")
			}
			git("init", "-q")
			if tc.tagged != "" {
				commit(tc.tagged)
				git("-c", "tag.gpgsign=false", "tag", "v0.2.0")
			}
			commit(tc.base)
			commit(tc.head)
			cmd := exec.Command("bash", script, "HEAD^1")
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.wantOK {
				t.Fatalf("wantOK=%v, err=%v\n%s", tc.wantOK, err, out)
			}
			if !tc.wantOK && !strings.Contains(string(out), "不一致") {
				t.Fatalf("失败原因不是归档不一致：\n%s", out)
			}
		})
	}
}

func TestFinalizeChangelogExplainsMissingCompareLink(t *testing.T) {
	script, err := os.ReadFile("../finalize_changelog.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "scripts"), 0o750); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"scripts/finalize_changelog.sh": string(script), "CHANGELOG.md": "## [Unreleased]\n\n- 修正订单查询\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out, err := exec.Command("bash", filepath.Join(dir, "scripts/finalize_changelog.sh"), "v0.2.0", "v0.1.0").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "找不到 [Unreleased] 比较链接") {
		t.Fatalf("应说明缺少比较链接：%v\n%s", err, out)
	}
}
