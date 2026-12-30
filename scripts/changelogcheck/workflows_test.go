package changelogcheck_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kart-io/goagent/codec/yaml"
)

type workflowStep struct {
	Name string `json:"name"`
	If   string `json:"if"`
	Run  string `json:"run"`
}

type workflow struct {
	Concurrency struct {
		Group string `json:"group"`
		Queue string `json:"queue"`
	} `json:"concurrency"`
	Jobs map[string]struct {
		Steps []workflowStep `json:"steps"`
	} `json:"jobs"`
}

func loadWorkflow(t *testing.T, name string) workflow {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("../../.github/workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	var w workflow
	if err := yaml.Unmarshal(data, &w); err != nil {
		t.Fatal(err)
	}
	return w
}

func findStep(t *testing.T, file, job, name string) workflowStep {
	t.Helper()
	for _, s := range loadWorkflow(t, file).Jobs[job].Steps {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("%s 的 %s 作业没有步骤 %q", file, job, name)
	return workflowStep{}
}

// workflowRepo 在临时仓库里按 Actions 的默认 shell（bash -e）执行工作流步骤，远端是本地裸仓库。
type workflowRepo struct {
	*releaseFixture
	bin string
}

func newWorkflowRepo(t *testing.T) *workflowRepo {
	t.Helper()
	root := t.TempDir()
	r := &workflowRepo{bin: filepath.Join(root, "bin")}
	r.releaseFixture = &releaseFixture{t: t, origin: filepath.Join(root, "origin.git"), dir: filepath.Join(root, "work")}
	r.env = append(os.Environ(),
		"PATH="+r.bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=发布者", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=发布者", "GIT_COMMITTER_EMAIL=t@example.invalid",
		"GITHUB_REPOSITORY=kart-io/goagent", "REPO=kart-io/goagent")
	r.write(filepath.Join(r.dir, "go.mod"), "module github.com/kart-io/goagent\n\ngo 1.27.0\n")
	r.write(filepath.Join(r.dir, "CHANGELOG.md"), "## [Unreleased]\n")
	r.git("init", "-q", "-b", "master")
	r.commit("首个提交")
	r.git("init", "-q", "--bare", r.origin)
	r.git("remote", "add", "origin", r.origin)
	r.git("push", "-q", "origin", "master")
	return r
}

func (r *workflowRepo) commit(message string) {
	r.t.Helper()
	r.git("add", "-A")
	r.git("commit", "-q", "--allow-empty", "-m", message)
}

// step 执行一个步骤，返回它写入 GITHUB_OUTPUT 的键值、合并输出与错误。
func (r *workflowRepo) step(file, job, name string, env ...string) (map[string]string, string, error) {
	r.t.Helper()
	output := filepath.Join(r.t.TempDir(), "output")
	r.write(output, "")
	cmd := exec.Command("bash", "-e", "-c", findStep(r.t, file, job, name).Run)
	cmd.Dir = r.dir
	cmd.Env = append(append(append([]string{}, r.env...), "GITHUB_OUTPUT="+output, "GITHUB_STEP_SUMMARY="+output+".md"), env...)
	log, err := cmd.CombinedOutput()
	data, readErr := os.ReadFile(output)
	if readErr != nil {
		r.t.Fatal(readErr)
	}
	values := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			values[k] = v
		}
	}
	return values, string(log), err
}

func (r *workflowRepo) nextVersion(manual string) (map[string]string, string, error) {
	r.t.Helper()
	const file, job = "auto-tag.yml", "auto-tag"
	tags, log, err := r.step(file, job, "Get latest tag")
	if err != nil {
		r.t.Fatalf("%v\n%s", err, log)
	}
	bump, log, err := r.step(file, job, "Analyze commits since last tag", "LATEST_TAG="+tags["latest_tag"])
	if err != nil {
		r.t.Fatalf("%v\n%s", err, log)
	}
	return r.step(file, job, "Calculate new version", "LATEST_TAG="+tags["latest_tag"], "EXISTING_TAG="+tags["existing_tag"],
		"RELEASED_BY="+tags["released_by"], "AUTO_BUMP="+bump["bump_type"], "MANUAL_BUMP="+manual)
}

func TestAutoTagVersion(t *testing.T) {
	const v2Module = "module github.com/kart-io/goagent/v2\n"
	cases := []struct {
		name, from, commit, manual string
		changelog, gomod           string // 随提交写入的内容；空表示不改
		wantTag, wantBump, wantErr string
	}{
		{name: "修复按 patch", from: "v0.3.1", commit: "fix(memory): 修正召回顺序", wantTag: "v0.3.2", wantBump: "patch"},
		{name: "中文破坏性变更标题", from: "v0.3.1", commit: "fix(memory): 修正召回顺序", changelog: "### 破坏性变更（`memory`）：改召回顺序\n", wantTag: "v0.4.0", wantBump: "minor"},
		{name: "英文破坏性变更标题", from: "v0.3.1", commit: "fix(memory): 修正召回顺序", changelog: "### Breaking change (memory): recall order\n", wantTag: "v0.4.0", wantBump: "minor"},
		{name: "新功能标题漏写感叹号", from: "v1.3.1", commit: "feat(memory): 改召回接口", changelog: "### 破坏性变更（`memory`）：改召回接口\n", gomod: v2Module, wantTag: "v2.0.0", wantBump: "major"},
		{name: "0.x 的感叹号标题", from: "v0.3.1", commit: "feat(memory)!: 改召回接口", wantTag: "v0.4.0", wantBump: "minor"},
		{name: "手动指定类型", from: "v0.3.1", commit: "fix(memory): 修正召回顺序", manual: "minor", wantTag: "v0.4.0", wantBump: "minor"},
		{name: "手动进入 v1", from: "v0.3.1", commit: "fix(memory): 修正召回顺序", manual: "major", wantTag: "v1.0.0", wantBump: "major"},
		{name: "升 v2 但模块路径未改", from: "v1.3.1", commit: "feat(memory)!: 改召回接口", wantErr: "go.mod"},
		{name: "升 v2 且模块路径已改", from: "v1.3.1", commit: "feat(memory)!: 改召回接口", gomod: v2Module, wantTag: "v2.0.0", wantBump: "major"},
		{name: "模块路径已改但仍是 v1", from: "v1.3.1", commit: "feat(memory): 新增召回接口", gomod: v2Module, wantErr: "go.mod"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newWorkflowRepo(t)
			r.git("tag", tc.from)
			if tc.changelog != "" {
				r.write(filepath.Join(r.dir, "CHANGELOG.md"), "## [Unreleased]\n\n"+tc.changelog)
			}
			if tc.gomod != "" {
				r.write(filepath.Join(r.dir, "go.mod"), tc.gomod)
			}
			r.commit(tc.commit)
			got, log, err := r.nextVersion(tc.manual)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(log, tc.wantErr) || got["new_tag"] != "" {
					t.Fatalf("应因 %q 失败：%v %v\n%s", tc.wantErr, got, err, log)
				}
				return
			}
			if err != nil || got["new_tag"] != tc.wantTag || got["bump_type"] != tc.wantBump {
				t.Fatalf("want %s/%s, got %v, err=%v\n%s", tc.wantTag, tc.wantBump, got, err, log)
			}
		})
	}
}

// 合并提交与中文标题看不出是否要发版，以 [Unreleased] 新增的条目为准。
func TestAutoTagUntypedTitleUsesChangelog(t *testing.T) {
	const old = "## [Unreleased]\n\n### 新增\n\n- 订单查询\n"
	for _, tc := range []struct {
		name, commit, changelog string
		wantTag                 string // 空表示不发版
	}{
		{name: "新增破坏性变更", commit: "Merge pull request #91 from kart-io/fix/stream-final", changelog: old + "\n### 破坏性变更（`core`）：取消语义\n\n- 说明\n", wantTag: "v0.4.0"},
		{name: "在原有新增标题下加条目", commit: "补充退款查询", changelog: old + "- 退款查询\n", wantTag: "v0.4.0"},
		{name: "新增修复条目", commit: "修正召回顺序", changelog: old + "\n### 修复\n\n- 召回顺序\n", wantTag: "v0.3.2"},
		{name: "归档只移走条目", commit: "归档 v0.3.1 更新日志", changelog: "## [Unreleased]\n\n## [0.3.1] - 2026-12-29\n\n### 新增\n\n- 订单查询\n"},
		{name: "只改措辞", commit: "润色更新日志", changelog: "## [Unreleased]\n\n### 新增\n\n- 按编号查询订单\n"},
		{name: "没有改更新日志", commit: "调整注释", changelog: old},
		{name: "带类型的标题以类型为准", commit: "docs: 补记更新日志", changelog: old + "- 退款查询\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWorkflowRepo(t)
			path := filepath.Join(r.dir, "CHANGELOG.md")
			r.write(path, old)
			r.commit("feat(tools): 新增订单查询")
			r.git("tag", "v0.3.1")
			// 分支内的提交不单独判断，只看合入主线的那一个。
			r.git("checkout", "-q", "-b", "work")
			r.write(path, tc.changelog)
			r.commit("分支内提交")
			r.git("checkout", "-q", "master")
			r.git("merge", "-q", "--no-ff", "-m", tc.commit, "work")
			got, log, err := r.nextVersion("")
			if err != nil || got["new_tag"] != tc.wantTag {
				t.Fatalf("want %q, got %v, err=%v\n%s", tc.wantTag, got, err, log)
			}
		})
	}
}

// 上一版尚未归档时，新的破坏性条目会加在已有标题下，同样要升级。
func TestAutoTagCountsEntriesUnderExistingBreakingHeading(t *testing.T) {
	const old = "## [Unreleased]\n\n### 破坏性变更\n\n- 取消语义\n"
	for _, commit := range []string{"修正召回顺序", "fix(memory): 修正召回顺序"} {
		r := newWorkflowRepo(t)
		path := filepath.Join(r.dir, "CHANGELOG.md")
		r.write(path, old)
		r.commit("feat(core)!: 改取消语义")
		r.git("tag", "v0.3.1")
		r.write(path, old+"- 召回顺序\n")
		r.commit(commit)
		// 随后归档移走条目，不能抵消上面的新增。
		r.write(path, "## [Unreleased]\n\n## [0.3.1] - 2026-12-29\n\n### 破坏性变更\n\n- 取消语义\n- 召回顺序\n")
		r.commit("docs(changelog): 发布 v0.3.1")
		got, log, err := r.nextVersion("")
		if err != nil || got["new_tag"] != "v0.4.0" {
			t.Fatalf("%s：want v0.4.0, got %v, err=%v\n%s", commit, got, err, log)
		}
	}
}

// 归档分支合并并删除后单独重跑作业，不能再推同名分支。
func TestAutoTagArchiveRerunAfterMerge(t *testing.T) {
	const branch = "refs/heads/changelog/v0.2.0"
	r := newWorkflowRepo(t)
	script, err := os.ReadFile("../finalize_changelog.sh")
	if err != nil {
		t.Fatal(err)
	}
	r.write(filepath.Join(r.dir, "scripts", "finalize_changelog.sh"), string(script))
	r.write(filepath.Join(r.dir, "CHANGELOG.md"), releasedLog)
	r.commit("feat(memory): 修正召回顺序")
	r.git("push", "-q", "origin", "master")
	released := r.git("rev-parse", "HEAD")
	archive := func() {
		t.Helper()
		if _, log, err := r.step("auto-tag.yml", "auto-tag", "Push CHANGELOG archive branch", "NEW_TAG=v0.2.0", "LATEST_TAG=v0.1.0"); err != nil {
			t.Fatalf("%v\n%s", err, log)
		}
	}
	archive()
	if r.git("ls-remote", "origin", branch) == "" {
		t.Fatal("首次运行应推送归档分支")
	}
	r.git("push", "-q", "origin", "changelog/v0.2.0:master")
	r.git("push", "-q", "origin", "--delete", "changelog/v0.2.0")
	r.git("checkout", "-q", "--detach", released)
	r.git("branch", "-D", "changelog/v0.2.0")
	archive()
	if got := r.git("ls-remote", "origin", branch); got != "" {
		t.Fatalf("已归档仍推送了分支：%s", got)
	}
}

// 只重跑失败作业时不经过 gate；提交已随更高版本发布的，不能再打更低的版本。
func TestAutoTagRerunSkipsCommitReleasedLater(t *testing.T) {
	r := newWorkflowRepo(t)
	r.git("tag", "v0.3.0")
	r.commit("fix(memory): 修正召回顺序")
	older := r.git("rev-parse", "HEAD")
	r.commit("feat(tools): 新增订单查询")
	r.git("tag", "v0.4.0")
	r.git("checkout", "-q", older)
	got, log, err := r.nextVersion("")
	if err != nil || got["should_release"] != "false" || got["new_tag"] != "" {
		t.Fatalf("不应再发版：%v, err=%v\n%s", got, err, log)
	}
}

func TestAutoTagGateRequiresCIOnMaster(t *testing.T) {
	r := newWorkflowRepo(t)
	sha := r.git("rev-parse", "HEAD")
	// 该提交只在 develop 上跑过 CI：查询限定 master 时没有记录。
	r.write(filepath.Join(r.bin, "gh"), "#!/bin/sh\ncase \"$*\" in *branch=master*) echo 0 ;; *) echo 1 ;; esac\n")
	got, log, err := r.step("auto-tag.yml", "gate", "Resolve and verify release commit", "EVENT=workflow_dispatch", "INPUT_SHA="+sha)
	if err == nil || got["proceed"] == "true" {
		t.Fatalf("应拒绝没有 master CI 记录的提交：%v\n%s", got, log)
	}
}

// 默认只保留一个排队运行，旧提交的运行会顶替最新提交的运行。
func TestAutoTagQueuesAllRuns(t *testing.T) {
	if c := loadWorkflow(t, "auto-tag.yml").Concurrency; c.Group == "" || c.Queue != "max" {
		t.Fatalf("concurrency = %+v", c)
	}
}

func TestAutoTagKeepsNoteHeadings(t *testing.T) {
	r := newWorkflowRepo(t)
	r.commit("feat(tools): 新增订单查询")
	sha := r.git("rev-parse", "HEAD")
	for _, name := range []string{"Generate changelog", "Create and push tag"} {
		if _, log, err := r.step("auto-tag.yml", "auto-tag", name, "LATEST_TAG=v0.0.0", "NEW_TAG=v0.1.0", "CI_SHA="+sha); err != nil {
			t.Fatalf("%v\n%s", err, log)
		}
	}
	if note := r.git("tag", "-l", "--format=%(contents)", "v0.1.0"); !strings.Contains(note, "## 🚀 Features") {
		t.Fatalf("tag 说明丢失标题：\n%s", note)
	}
}

func TestReleaseNotesRewriteOnlyMarkdownLinks(t *testing.T) {
	r := newWorkflowRepo(t)
	const base = "https://github.com/kart-io/goagent/blob/v0.2.0/"
	body := "- `builder.NewAgentBuilder[S](client)` 见[迁移](docs/a.md)与[`Agent`](docs/b.md)\n" +
		"- ``m[`k`](a)``、[外链](https://example.com/x)、[锚点](#升级)\n" +
		"- 单个 ` 不影响[后文](docs/c.md)\n\n```go\nrun[S](client)\n```\n\n[文末](docs/d.md)\n"
	want := strings.NewReplacer("](docs/", "]("+base+"docs/").Replace(body)
	r.write(filepath.Join(r.dir, "CHANGELOG.md"), "## [0.2.0] - 2026-12-29\n\n"+body)
	if _, log, err := r.step("release.yml", "release", "Extract release notes", "GITHUB_REF_NAME=v0.2.0"); err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	got, err := os.ReadFile(filepath.Join(r.dir, "release_notes.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != strings.TrimSpace(want) {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

// 一次推送多个提交时，须检查整次推送新增的版本段，而不只是最后一个提交。
func TestCIArchiveCheckCoversWholePush(t *testing.T) {
	r := newWorkflowRepo(t)
	script, err := os.ReadFile("../check_changelog_archive.sh")
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(r.dir, "CHANGELOG.md")
	r.write(filepath.Join(r.dir, "scripts/check_changelog_archive.sh"), string(script))
	r.write(log, "## [Unreleased]\n\n- 修正订单查询\n")
	r.commit("发版")
	r.git("tag", "v0.2.0")
	before := r.git("rev-parse", "HEAD")
	r.write(log, "## [Unreleased]\n\n## [0.2.0] - 2026-12-29\n\n- 修正订单查询\n- 发版后才合并的条目\n")
	r.commit("归档")
	run := func(before string) error {
		_, _, err := r.step("ci.yml", "lint", "Check CHANGELOG archive", "BEFORE="+before)
		return err
	}
	if run("") == nil {
		t.Fatal("PR 须与第一父提交比较")
	}
	r.commit("无关改动")
	if run(before) == nil {
		t.Fatal("漏检同一次推送中较早的提交")
	}
	// 新分支的 before 全零，强推后的 before 可能不在本地：退回第一父提交。
	if err := run(strings.Repeat("0", 40)); err != nil {
		t.Fatalf("before 不可用时应退回 HEAD^1：%v", err)
	}
}

func TestNightlyRerunsOnlyFailedPackages(t *testing.T) {
	r := newWorkflowRepo(t)
	r.write(filepath.Join(r.bin, "gotestsum"), "#!/bin/sh\nprintf '%s\\n' \"$@\"\n")
	_, log, err := r.step("nightly.yml", "nightly", "Run all tests")
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	_, goArgs, _ := strings.Cut(log, "\n--\n")
	// -- 之后的包模式会并入重跑命令，使其他包的同名测试也重跑。
	if !strings.Contains(log, "--packages=./...") || !strings.Contains(goArgs, "-count") || strings.Contains(goArgs, "./...") {
		t.Fatalf("gotestsum 参数：\n%s", log)
	}
}

func TestNightlyIssueTracksMasterOnly(t *testing.T) {
	for _, name := range []string{"Notify on failure", "Close issue on success"} {
		if cond := findStep(t, "nightly.yml", "nightly", name).If; !strings.Contains(cond, "github.ref == 'refs/heads/master'") {
			t.Errorf("%s 未限定 master：%s", name, cond)
		}
	}
}
