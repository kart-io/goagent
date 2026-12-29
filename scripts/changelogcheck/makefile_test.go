package changelogcheck_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runMake 以 dash 执行 Makefile 目标：Debian、Ubuntu 的 /bin/sh 就是 dash。
// PATH 只含桩与系统目录，每个桩把自己的调用记入日志，不联网也不碰本机工具。
func runMake(t *testing.T, target string, stubs map[string]string) string {
	t.Helper()
	dash, err := exec.LookPath("dash")
	if err != nil {
		t.Skip("没有 dash")
	}
	makefile, err := filepath.Abs("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	f := &releaseFixture{t: t, dir: t.TempDir()}
	bin, log := filepath.Join(f.dir, "bin"), filepath.Join(f.dir, "log")
	f.write(log, "")
	for name, body := range stubs {
		f.write(filepath.Join(bin, name), "#!/bin/sh\necho \""+name+" $*\" >>'"+log+"'\n"+body)
	}
	cmd := exec.Command("make", "-f", makefile, "SHELL="+dash, "GOPATH="+f.dir, "GOTOOLCHAIN=local", target)
	cmd.Dir = f.dir
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + f.dir}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("make %s: %v\n%s", target, err, out)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return string(calls) + string(out)
}

func TestMakeMockReportsMissingMockgen(t *testing.T) {
	got := runMake(t, "mock", map[string]string{"go": ""})
	if !strings.Contains(got, "mockgen not found") || strings.Contains(got, "go generate") {
		t.Fatalf("缺少 mockgen 时应提示安装：\n%s", got)
	}
}

func TestMakeLintUsesPinnedVersion(t *testing.T) {
	for _, target := range []string{"lint", "lint-fix"} {
		for version, install := range map[string]bool{"2.15.0": false, "2.6.2": true, "2.16.0": true} {
			got := runMake(t, target, map[string]string{
				"golangci-lint": "[ \"$1\" = version ] && echo 'golangci-lint has version " + version + " built with go1.27'\nexit 0\n",
				// 安装脚本装回一个同名桩。
				"curl": "echo \"printf '#!/bin/sh\\\\nexit 0\\\\n' > '$HOME/bin/golangci-lint'; chmod +x '$HOME/bin/golangci-lint'\"\n",
			})
			if strings.Contains(got, "curl ") != install {
				t.Errorf("%s 遇到 %s，重新安装应为 %v：\n%s", target, version, install, got)
			}
		}
	}
}

func TestMakeSecurityUsesPinnedVersion(t *testing.T) {
	const install = "go install github.com/securego/gosec/v2/cmd/gosec@v2.30.0"
	for version, want := range map[string]bool{"v2.30.0": false, "v2.21.0": true, "": true} {
		stubs := map[string]string{
			// go install 出来的 gosec 自报版本为 dev，只有模块信息可信。
			"go": "[ \"$1\" = version ] && printf '\\tmod\\tgithub.com/securego/gosec/v2\\t" + version + "\\th1:x=\\n'\n" +
				"[ \"$1\" = install ] && printf '#!/bin/sh\\n' >\"$HOME/bin/gosec\" && chmod +x \"$HOME/bin/gosec\"\nexit 0\n",
		}
		if version != "" {
			stubs["gosec"] = "echo 'Version: dev'\n"
		}
		if got := runMake(t, "security", stubs); strings.Contains(got, install) != want {
			t.Errorf("本机 gosec 为 %q，安装应为 %v：\n%s", version, want, got)
		}
	}
}
