package main

import (
	"go/ast"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
)

// wallClockGuardedRoots 限制核心执行包的非测试代码不得裸读系统时钟（time.Now、time.Since、time.Until），
// 业务/事件时间须经 internal/execscope.Now(ctx) 或显式注入的 Clock 获取；
// 确属单调墙钟或租约过期判断的调用须使用 // wallclock: 注释或在白名单文件中声明。
var wallClockGuardedRoots = map[string]bool{
	"core":      true,
	"builder":   true,
	"tools":     true,
	"workflow":  true,
	"cache":     true,
	"llm":       true,
	"store":     true,
	"memory":    true,
	"execution": true,
	"mcp":       true,
}

// wallClockReads 是读取系统时钟的 time 包函数。
var wallClockReads = map[string]bool{"Now": true, "Since": true, "Until": true}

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
	dotTime := false
	for _, imp := range node.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		if path != "time" {
			continue
		}
		name := "time"
		if imp.Name != nil {
			name = imp.Name.Name
		}
		switch name {
		case ".":
			dotTime = true
		case "_":
		default:
			timeAliases[name] = true
		}
	}
	if len(timeAliases) == 0 && !dotTime {
		return nil
	}

	// 行尾注释只豁免本行，独占一行的注释只豁免下一行。
	firstCode := map[int]token.Pos{}
	ast.Inspect(node, func(n ast.Node) bool {
		switch n.(type) {
		case nil, *ast.CommentGroup, *ast.Comment:
			return false
		}
		// 结束位置也登记，使 `} // wallclock:` 这类收尾行被视为有代码。
		for _, p := range []token.Pos{n.Pos(), n.End() - 1} {
			line := fset.Position(p).Line
			if q, ok := firstCode[line]; !ok || p < q {
				firstCode[line] = p
			}
		}
		return true
	})
	wallClockLines := map[int]bool{}
	for _, cg := range node.Comments {
		for _, c := range cg.List {
			if strings.Contains(c.Text, "wallclock:") {
				line := fset.Position(c.Pos()).Line
				if p, ok := firstCode[line]; ok && p < c.Pos() {
					wallClockLines[line] = true
				} else {
					wallClockLines[line+1] = true
				}
			}
		}
	}

	// 按引用而非调用匹配，方法值（f := time.Now）同样算读取系统时钟。
	// selNames 收集不可能指向 time 包的标识符：选择子、方法名、字面量键与字段名。
	selNames := map[*ast.Ident]bool{}
	var out []finding
	ast.Inspect(node, func(n ast.Node) bool {
		var name string
		var pos token.Pos
		switch x := n.(type) {
		case *ast.FuncDecl:
			selNames[x.Name] = true
			return true
		case *ast.KeyValueExpr:
			if id, ok := x.Key.(*ast.Ident); ok {
				selNames[id] = true
			}
			return true
		case *ast.Field:
			for _, id := range x.Names {
				selNames[id] = true
			}
			return true
		case *ast.SelectorExpr:
			selNames[x.Sel] = true
			id, ok := x.X.(*ast.Ident)
			if !ok || !timeAliases[id.Name] {
				return true
			}
			name, pos = x.Sel.Name, x.Pos()
		case *ast.Ident:
			// 点导入 time 后的裸 Now/Since/Until；Obj 非空说明是本文件声明的同名标识符。
			if !dotTime || selNames[x] || x.Obj != nil {
				return true
			}
			name, pos = x.Name, x.Pos()
		default:
			return true
		}
		if !wallClockReads[name] {
			return true
		}
		line := fset.Position(pos).Line
		if wallClockLines[line] {
			return true
		}
		out = append(out, finding{
			line:    line,
			message: "核心包禁止裸读 time." + name + "：请改用 execscope.Now(ctx)/注入 Clock，或确属墙钟时标注 // wallclock: <原因>",
		})
		return true
	})
	return out
}
