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
			name: "time.Since 与 time.Until 同样读系统时钟",
			file: "llm/sample.go",
			src:  `package llm; import "time"; func f(t time.Time) time.Duration { return time.Since(t) + time.Until(t) }`,
			want: 2,
		},
		{
			name: "store 与 memory 纳入检查",
			file: "store/memory/sample.go",
			src:  `package memory; import "time"; func f() time.Time { return time.Now() }`,
			want: 1,
		},
		{
			name: "行尾 wallclock 注释放行",
			file: "memory/sample.go",
			src:  "package memory\nimport \"time\"\nfunc f() time.Time {\n\treturn time.Now() // wallclock: 耗时统计\n}\n",
			want: 0,
		},
		{
			name: "同名的非 time 包函数不算",
			file: "core/sample.go",
			src:  `package core; import "time"; type c struct{}; func (c) Since(time.Time) int { return 0 }; func f(x c) int { return x.Since(time.Time{}) }`,
			want: 0,
		},
		{
			name: "方法值引用 time.Now 同样被拒绝",
			file: "memory/sample.go",
			src:  `package memory; import "time"; var now = time.Now`,
			want: 1,
		},
		{
			name: "别名导入 time 照样识别",
			file: "core/sample.go",
			src:  `package core; import t "time"; func f() t.Time { return t.Now() }`,
			want: 1,
		},
		{
			name: "点导入 time 后裸调 Now 被拒绝",
			file: "core/sample.go",
			src:  `package core; import . "time"; func f() Time { return Now() }`,
			want: 1,
		},
		{
			name: "点导入 time 只用类型与本文件同名函数不算",
			file: "core/sample.go",
			src:  `package core; import . "time"; func Since(Duration) int { return 0 }; func f() int { return Since(Second) }`,
			want: 0,
		},
		{
			name: "行尾 wallclock 注释不豁免下一行",
			file: "core/sample.go",
			src:  "package core\nimport \"time\"\nfunc f() (time.Time, time.Time) {\n\ta := time.Now() // wallclock: 耗时统计\n\tb := time.Now()\n\treturn a, b\n}\n",
			want: 1,
		},
		{
			name: "独占一行的 wallclock 注释只豁免下一行",
			file: "core/sample.go",
			src:  "package core\nimport \"time\"\nfunc f() (time.Time, time.Time) {\n\t// wallclock: 耗时统计\n\ta := time.Now()\n\tb := time.Now()\n\treturn a, b\n}\n",
			want: 1,
		},
		{
			name: "点导入 time 时同名方法、字段与字面量键不算",
			file: "core/sample.go",
			src:  `package core; import . "time"; type C struct{ Now func() Time }; func (C) Since() Duration { return 0 }; var _ = C{Now: nil}`,
			want: 0,
		},
		{
			name: "收尾括号后的行尾 wallclock 注释不豁免下一行",
			file: "core/sample.go",
			src:  "package core\nimport \"time\"\nfunc f(ok bool) time.Time {\n\tif ok {\n\t} // wallclock: x\n\treturn time.Now()\n}\n",
			want: 1,
		},
		{
			name: "多行调用收尾行的 wallclock 注释不豁免下一行",
			file: "core/sample.go",
			src:  "package core\nimport \"time\"\nfunc g(int) {}\nfunc f() time.Time {\n\tg(\n\t\t1,\n\t) // wallclock: x\n\treturn time.Now()\n}\n",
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
