package main

import (
	"go/parser"
	"go/token"
	"testing"
)

func TestWallClockFindings(t *testing.T) {
	cases := []struct {
		name string
		file string
		src  string
		want int
	}{
		{
			name: "核心包裸调 time.Now 被拒绝",
			file: "core/observe/sample.go",
			src:  `package observe; import "time"; func f() time.Time { return time.Now() }`,
			want: 1,
		},
		{
			name: "带 wallclock 注释的墙钟调用放行",
			file: "tools/dispatcher_sample.go",
			src:  "package tools\nimport \"time\"\nfunc f() time.Time {\n\t// wallclock: 单调超时计算\n\treturn time.Now()\n}\n",
			want: 0,
		},
		{
			name: "测试辅助包放行",
			file: "cache/cachetest/sample.go",
			src:  `package cachetest; import "time"; func f() time.Time { return time.Now() }`,
			want: 0,
		},
		{
			name: "租约白名单文件放行",
			file: "core/durable/leasestore/store.go",
			src:  `package leasestore; import "time"; func f() time.Time { return time.Now() }`,
			want: 0,
		},
		{
			name: "非核心包放行",
			file: "management/sample.go",
			src:  `package management; import "time"; func f() time.Time { return time.Now() }`,
			want: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fset := token.NewFileSet()
			node, err := parser.ParseFile(fset, tc.file, tc.src, parser.ParseComments)
			if err != nil {
				t.Fatalf("parse failed: %v", err)
			}
			got := wallClockFindings(fset, tc.file, node)
			if len(got) != tc.want {
				t.Fatalf("want %d findings, got %d: %+v", tc.want, len(got), got)
			}
		})
	}
}
