package changelogcheck_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// 发布前校验 tag 指向的提交：须在 origin/master 上，且有 CI 通过的 push 运行。
func TestReleaseCommitCheck(t *testing.T) {
	script, err := filepath.Abs("../check_release_commit.sh")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		tag  string
		gh   string // 假 gh 的脚本正文，$SHA 为 tag 应指向的提交
		want string // 失败时输出须包含的内容；空表示通过
	}{
		{name: "master 上且 CI 已通过", tag: "v0.2.0", gh: `echo 1`},
		{name: "附注 tag 按所指提交判断", tag: "v0.2.1", gh: `echo 1`},
		{name: "master 上较早的提交", tag: "v0.1.0", gh: `echo 1`},
		{name: "提交不在 master 上", tag: "v0.3.0", gh: `echo 1`, want: "不在 master 上"},
		{name: "没有 CI 通过记录", tag: "v0.2.0", gh: `echo 0`, want: "没有 CI 通过"},
		{name: "查询 CI 失败时拒绝", tag: "v0.2.0", gh: `echo 'HTTP 502' >&2; exit 1`, want: "HTTP 502"},
		{name: "tag 不存在", tag: "v9.9.9", gh: `echo 1`, want: "v9.9.9"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			origin, clone, bin := filepath.Join(root, "origin"), filepath.Join(root, "clone"), filepath.Join(root, "bin")
			git := func(dir string, args ...string) string {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
				cmd.Dir = dir
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
				return strings.TrimSpace(string(out))
			}
			git(root, "init", "-q", "-b", "master", origin)
			git(origin, "commit", "-q", "--allow-empty", "-m", "首个提交")
			git(origin, "tag", "v0.1.0")
			git(origin, "commit", "-q", "--allow-empty", "-m", "修正订单查询")
			git(origin, "tag", "v0.2.0")
			git(origin, "tag", "-a", "v0.2.1", "-m", "附注")
			git(origin, "switch", "-q", "-c", "hotfix")
			git(origin, "commit", "-q", "--allow-empty", "-m", "未合并的修复")
			git(origin, "tag", "v0.3.0")
			git(origin, "switch", "-q", "master")
			git(root, "clone", "-q", origin, clone)

			sha := ""
			if tc.tag != "v9.9.9" {
				sha = git(origin, "rev-parse", tc.tag+"^{commit}")
			}
			// 查询条件不对时假 gh 直接失败，防止漏掉提交、事件、分支或结论的限定。
			fake := "#!/usr/bin/env bash\nfor want in repos/kart-io/goagent/ /ci.yml/ \"head_sha=$SHA\" event=push branch=master status=success; do\n" +
				"\t[[ \"$*\" == *\"$want\"* ]] || { echo \"查询缺少 $want：$*\" >&2; exit 1; }\ndone\n" + tc.gh + "\n"
			if err := os.MkdirAll(bin, 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(fake), 0o700); err != nil { //nolint:gosec // 测试用可执行桩
				t.Fatal(err)
			}
			cmd := exec.Command("bash", script, tc.tag)
			cmd.Dir = clone
			cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "REPO=kart-io/goagent", "SHA="+sha)
			out, err := cmd.CombinedOutput()
			if (err == nil) != (tc.want == "") {
				t.Fatalf("want=%q, err=%v\n%s", tc.want, err, out)
			}
			if !strings.Contains(string(out), tc.want) {
				t.Fatalf("输出缺少 %q：\n%s", tc.want, out)
			}
		})
	}
}
