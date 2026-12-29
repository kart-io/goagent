package changelogcheck_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// releaseFixture 是带本地裸远端的临时仓库；make、cat 换成桩，发布说明因此不占用 stdin。
type releaseFixture struct {
	t           *testing.T
	origin, dir string
	env         []string
}

func newReleaseFixture(t *testing.T) *releaseFixture {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	f := &releaseFixture{t: t, origin: filepath.Join(root, "origin.git"), dir: filepath.Join(root, "work")}
	f.env = append(os.Environ(),
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=发布者", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=发布者", "GIT_COMMITTER_EMAIL=t@example.invalid")
	script, err := os.ReadFile("../create_release.sh")
	if err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(bin, "make"), "#!/bin/sh\nexit 0\n")
	f.write(filepath.Join(bin, "cat"), "#!/bin/sh\necho '### 修复'\necho '- 修正订单查询'\n")
	f.write(filepath.Join(f.dir, "scripts/create_release.sh"), string(script))
	f.write(filepath.Join(f.dir, "scripts/verify_imports.sh"), "#!/bin/sh\necho 导入层级检查通过\n")
	f.write(filepath.Join(f.dir, "CHANGELOG.md"), "## [1.2.0] - 2026-12-29\n")
	f.git("init", "-q", "-b", "master")
	f.git("add", "-A")
	f.git("commit", "-q", "-m", "首个提交")
	f.git("init", "-q", "--bare", f.origin)
	f.git("remote", "add", "origin", f.origin)
	f.git("push", "-q", "origin", "master")
	return f
}

func (f *releaseFixture) write(name, body string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o750); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(body), 0o700); err != nil { //nolint:gosec // 测试用可执行桩
		f.t.Fatal(err)
	}
}

func (f *releaseFixture) git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = f.dir, f.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *releaseFixture) release(answers string, args ...string) (string, error) {
	cmd := exec.Command("bash", append([]string{"scripts/create_release.sh"}, args...)...)
	cmd.Dir, cmd.Env, cmd.Stdin = f.dir, f.env, strings.NewReader(answers)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestCreateReleasePushesTagFromMaster(t *testing.T) {
	f := newReleaseFixture(t)
	if out, err := f.release("y", "1.2.0"); err != nil {
		t.Fatalf("发布失败：%v\n%s", err, out)
	}
	if got := f.git("ls-remote", "origin", "refs/tags/v1.2.0^{}"); !strings.HasPrefix(got, f.git("rev-parse", "HEAD")) {
		t.Fatalf("远端 tag 指向 %q", got)
	}
	if note := f.git("tag", "-l", "--format=%(contents)", "v1.2.0"); !strings.Contains(note, "### 修复") {
		t.Fatalf("tag 说明丢失标题：\n%s", note)
	}
}

func TestCreateReleaseShowsLayeringFailure(t *testing.T) {
	f := newReleaseFixture(t)
	f.write(filepath.Join(f.dir, "scripts/verify_imports.sh"), "#!/bin/sh\necho 'core 不得导入 builder'\nexit 1\n")
	f.git("commit", "-q", "-am", "层级检查失败")
	f.git("push", "-q", "origin", "master")
	out, err := f.release("y", "1.2.0")
	if err == nil || !strings.Contains(out, "core 不得导入 builder") {
		t.Fatalf("应保留层级检查输出：%v\n%s", err, out)
	}
}

func TestCreateReleaseNumbersPrereleases(t *testing.T) {
	f := newReleaseFixture(t)
	for _, tag := range []string{"v1.2.0-rc.2", "v1.2.0-rc.10"} {
		f.git("tag", tag)
	}
	if out, err := f.release("y", "1.2.0", "rc"); err != nil {
		t.Fatalf("发布失败：%v\n%s", err, out)
	}
	if got := f.git("ls-remote", "origin", "refs/tags/v1.2.0-rc.11"); got == "" {
		t.Fatal("远端没有 v1.2.0-rc.11")
	}
}

func TestCreateReleaseRejectsUnpushedCommit(t *testing.T) {
	for _, args := range [][]string{{"1.2.0"}, {"1.2.0", "rc"}} {
		f := newReleaseFixture(t)
		f.git("commit", "-q", "--allow-empty", "-m", "未推送的修复")
		out, err := f.release("yy", args...)
		if err == nil || !strings.Contains(out, "not on origin/master") {
			t.Fatalf("%v：应拒绝未推送的提交：%v\n%s", args, err, out)
		}
		if got := f.git("ls-remote", "--tags", "origin"); got != "" {
			t.Fatalf("%v：不应推送 tag：%s", args, got)
		}
	}
}

func TestCreateReleaseCanRetryAfterPushFailure(t *testing.T) {
	f := newReleaseFixture(t)
	hook := filepath.Join(f.origin, "hooks/pre-receive")
	f.write(hook, "#!/bin/sh\nexit 1\n")
	if out, err := f.release("y", "1.2.0"); err == nil {
		t.Fatalf("推送被拒时应失败：\n%s", out)
	}
	f.write(hook, "#!/bin/sh\nexit 0\n")
	if out, err := f.release("y", "1.2.0"); err != nil {
		t.Fatalf("远端恢复后重跑失败：%v\n%s", err, out)
	}
}
