package changelogcheck_test

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestCodeownersCoversGatesAndStablePackages(t *testing.T) {
	lines := func(path string) []string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for line := range strings.Lines(string(data)) {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
				out = append(out, line)
			}
		}
		return out
	}
	want := []string{"/.github/", "/scripts/"}
	for _, pkg := range lines("../stable-packages.txt") {
		want = append(want, "/"+pkg+"/*")
	}
	var got []string
	for _, line := range lines("../../.github/CODEOWNERS") {
		fields := strings.Fields(line)
		if !slices.Equal(fields[1:], []string{"@kart-io"}) {
			t.Errorf("%s 的 owner = %v, want @kart-io", fields[0], fields[1:])
		}
		if _, err := os.Stat("../.." + strings.TrimSuffix(fields[0], "*")); err != nil {
			t.Errorf("%s 指向不存在的目录: %v", fields[0], err)
		}
		got = append(got, fields[0])
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("CODEOWNERS 路径 = %v, want %v", got, want)
	}
}
