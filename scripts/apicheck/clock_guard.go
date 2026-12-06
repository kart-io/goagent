package main

import (
	"go/ast"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
)

// wallClockGuardedRoots 限制核心执行包的非测试代码不得裸调 time.Now()，
// 业务/事件时间须经 internal/execscope.Now(ctx) 或显式注入的 Clock 获取；
// 确属单调墙钟或租约过期判断的调用须使用 // wallclock: 注释或在白名单文件中声明。
var wallClockGuardedRoots = map[string]bool{
	"core":     true,
	"builder":  true,
	"tools":    true,
	"workflow": true,
	"cache":    true,
}

var wallClockExemptFiles = map[string]bool{
	"core/durable/file_store.go":       true, // 已有 clock 注入，无注入时回退系统时钟
	"core/durable/leasestore/store.go": true, // 分布式租约过期必须使用单调墙钟
	"core/logging/logging.go":          true, // 第 0 层日志记录封装
}

func wallClockFindings(fset *token.FileSet, file string, node *ast.File) []finding {
	slash := filepath.ToSlash(file)
	if strings.HasSuffix(slash, "_test.go") || wallClockExemptFiles[slash] {
		return nil
	}
	parts := strings.Split(slash, "/")
	if len(parts) == 0 || !wallClockGuardedRoots[parts[0]] {
		return nil
	}
	// 跳过测试契约辅助包（如 storetest、sessiontest、cachetest、backendtest）。
	for _, seg := range parts[:len(parts)-1] {
		if strings.HasSuffix(seg, "test") {
			return nil
		}
	}

	timeAliases := map[string]bool{}
	for _, imp := range node.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		if path != "time" {
			continue
		}
		name := "time"
		if imp.Name != nil {
			name = imp.Name.Name
		}
		if name != "_" && name != "." {
			timeAliases[name] = true
		}
	}
	if len(timeAliases) == 0 {
		return nil
	}

	wallClockLines := map[int]bool{}
	for _, cg := range node.Comments {
		for _, c := range cg.List {
			if strings.Contains(c.Text, "wallclock:") {
				line := fset.Position(c.Pos()).Line
				wallClockLines[line] = true
				wallClockLines[line+1] = true
			}
		}
	}

	var out []finding
	ast.Inspect(node, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 0 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Now" {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok || !timeAliases[id.Name] {
			return true
		}
		line := fset.Position(call.Pos()).Line
		if wallClockLines[line] {
			return true
		}
		out = append(out, finding{
			line:    line,
			message: "核心包禁止裸调 time.Now()：请改用 execscope.Now(ctx)/注入 Clock，或确属墙钟时标注 // wallclock: <原因>",
		})
		return true
	})
	return out
}
