// apicheck 检查导入层级、格式转换入口、错误定义归属与业务错误构造。
package main

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const module = "github.com/kart-io/goagent/"

type finding struct {
	line    int
	message string
}

// layers 是模块内包的分层，从低到高；非测试文件只能导入同层或更低层的包。
// 按路径最长前缀归层（"core/usage" 优先于 "core"）；新增顶层目录须先在此声明。
// 下面 forbidden 中的专门规则在分层之外进一步收紧个别包。
var layers = [][]string{
	{"constants", "errors", "interfaces", "codec", "core/logging"},
	{"internal", "utils", "cache", "parsers", "skills", "core/usage", "core/state", "core/internal", "tools/toolargs"},
	{"llm", "store", "revision", "harness", "core/durable", "core/middleware", "core/session", "core/budget", "core/observe", "core/taskspace"},
	{"core"},
	{"tools", "workflow", "memory", "observability"},
	{"builder", "a2a", "mcp", "devtools"},
	{"execution", "multiagent", "plugin", "evaluation"},
	{"management", "testing", "scripts", "cmd", "examples"},
}

// layerOf 返回模块内相对路径 dir 所在的层。
func layerOf(dir string) (int, bool) {
	layer, longest := 0, -1
	for i, prefixes := range layers {
		for _, prefix := range prefixes {
			if (dir == prefix || strings.HasPrefix(dir, prefix+"/")) && len(prefix) > longest {
				layer, longest = i, len(prefix)
			}
		}
	}
	return layer, longest >= 0
}

func forbidden(file, path string) bool {
	source := strings.Split(filepath.ToSlash(file), "/")[0]
	// 常量是叶子层，只能依赖标准库，不能借常量包反向导入实现或第三方 SDK。
	if source == "constants" {
		return strings.Contains(strings.Split(path, "/")[0], ".")
	}
	// 核心不得反向依赖上层 Harness，示例也不能把它重新带回主模块依赖图。
	const harnessModule = "github.com/kart-io/goagent-harness"
	if path == harnessModule || strings.HasPrefix(path, harnessModule+"/") {
		return true
	}
	for _, external := range []string{"github.com/kart-io/goagent-contrib", "github.com/jackc/pgx"} {
		if path == external || strings.HasPrefix(path, external+"/") {
			return true
		}
	}
	if !strings.HasPrefix(path, module) {
		if source == "skills" && !strings.HasSuffix(file, "_test.go") {
			return strings.Contains(strings.Split(path, "/")[0], ".")
		}
		return false
	}
	dep := strings.TrimPrefix(path, module)
	dest := strings.Split(dep, "/")[0]
	if !strings.HasSuffix(file, "_test.go") {
		from, ok := layerOf(filepath.ToSlash(filepath.Dir(file)))
		if to, known := layerOf(dep); ok && known && to > from {
			return true
		}
	}
	// tools 根包不得导入工具中间件：其日志中间件依赖带 OTLP/gRPC 的日志引擎，会被带进所有使用 Builder 的程序。
	if dep == "tools/middleware" && filepath.ToSlash(filepath.Dir(file)) == "tools" && !strings.HasSuffix(file, "_test.go") {
		return true
	}
	// management 位于执行和装配之上，下层不得反向依赖管理服务。
	if dest == "management" && source != "management" && source != "examples" && source != "cmd" && source != "testing" && source != "evaluation" && source != "scripts" {
		return true
	}
	// execution 是宿主装配薄层，基础和执行机制不得反向依赖它。
	if dest == "execution" {
		switch source {
		case "interfaces", "errors", "utils", "cache", "core", "builder", "tools", "parsers", "llm", "workflow", "memory", "store", "observability", "devtools", "harness", "multiagent":
			return true
		}
	}
	// multiagent 组合 workflow、builder 与 tools 的预置模式，基础与执行机制不得反向依赖它。
	if dest == "multiagent" {
		switch source {
		case "interfaces", "errors", "utils", "cache", "core", "builder", "tools", "parsers", "llm", "workflow", "memory", "store", "observability", "devtools", "harness":
			return true
		}
	}
	// plugin 在 builder 之上组合能力，执行机制不得反向依赖它。
	if dest == "plugin" {
		switch source {
		case "interfaces", "errors", "utils", "cache", "core", "builder", "tools", "parsers", "llm", "workflow", "memory", "store", "observability", "multiagent":
			return true
		}
	}
	if dest == "examples" && source != "examples" {
		return true
	}
	switch source {
	case "interfaces", "errors":
		return dep != "constants"
	case "codec":
		// codec 及其子包是统一的格式转换入口，只依赖标准库、格式库与彼此，任何包都能导入它而不成环。
		return dest != "codec"
	case "skills":
		// Skills 加载与执行/装配分离，只依赖格式编解码、错误与叶子常量。
		return dest != "skills" && dest != "codec" && dep != "errors" && dep != "constants"
	case "revision":
		return dest != "revision" && dest != "skills" && dest != "codec" && dep != "errors" && dep != "constants"
	case "utils":
		// errors 只可能依赖常量叶子层，utils 依赖它不会成环。
		return dest != "utils" && dep != "errors" && dest != "codec" && dep != "constants"
	case "cache":
		// interfaces 根包只依赖 constants，cache 的契约以别名指向它不会成环。
		return dest != "cache" && dest != "codec" && dep != "constants" && dep != "errors" && dep != "interfaces"
	case "core":
		return dest == "tools" || dest == "parsers" || dest == "builder" || dest == "skills" || dest == "revision"
	}
	return false
}

// formatLibs 是只允许 codec 及其子包导入的格式库（含测试，含 JSON/YAML/TOML/XML 的常见第三方实现与 mapstructure）：
// 数据格式转换统一经 codec/json、codec/yaml 与 codec，其余代码通过它们的类型、选项与函数拿到结果。
var formatLibs = []string{
	"encoding/json", "encoding/xml",
	"go.yaml.in/yaml/", "gopkg.in/yaml.", "sigs.k8s.io/yaml", "github.com/goccy/go-yaml",
	"github.com/go-viper/mapstructure", "github.com/mitchellh/mapstructure",
	"github.com/bytedance/sonic", "github.com/json-iterator/go", "github.com/goccy/go-json", "github.com/mailru/easyjson",
	"github.com/tidwall/gjson", "github.com/tidwall/sjson", "github.com/buger/jsonparser",
	"github.com/pelletier/go-toml", "github.com/BurntSushi/toml",
}

func inspect(fset *token.FileSet, file string, node *ast.File) []finding {
	return inspectWithConstantTypes(fset, file, node, newConstantTypeContext(node))
}

func inspectWithConstantTypes(fset *token.FileSet, file string, node *ast.File, types *constantTypeContext) []finding {
	var out []finding
	if dir := filepath.ToSlash(filepath.Dir(file)); dir != "." && !strings.HasSuffix(file, "_test.go") {
		if _, ok := layerOf(dir); !ok {
			out = append(out, finding{1, "package " + dir + " is not declared in the layer table"})
		}
	}
	for _, imp := range node.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		if forbidden(file, path) {
			out = append(out, finding{fset.Position(imp.Pos()).Line, "disallowed import " + path})
		}
	}
	out = append(out, errorConstantFindings(fset, file, node)...)
	out = append(out, forwardingConstantFindings(fset, file, node)...)
	out = append(out, sharedConstantFindings(fset, file, node, types)...)
	out = append(out, retiredAPIFindings(fset, file, node, types)...)
	out = append(out, wallClockFindings(fset, file, node)...)
	return append(out, formatFindings(fset, file, node)...)
}

// 外层包不得为中央常量建立重复入口；本地领域枚举、派生策略值不在此限制内。
func forwardingConstantFindings(fset *token.FileSet, file string, node *ast.File) []finding {
	source := strings.Split(filepath.ToSlash(file), "/")[0]
	if source == "constants" || source == "errors" {
		return nil
	}
	aliases := map[string]bool{}
	for _, imp := range node.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		if path != module+"constants" && path != module+"errors" {
			continue
		}
		name := filepath.Base(path)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		aliases[name] = true
	}
	var out []finding
	for _, decl := range node.Decls {
		g, ok := decl.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, spec := range g.Specs {
			for _, value := range spec.(*ast.ValueSpec).Values {
				for {
					p, ok := value.(*ast.ParenExpr)
					if !ok {
						break
					}
					value = p.X
				}
				s, ok := value.(*ast.SelectorExpr)
				if !ok {
					continue
				}
				id, ok := s.X.(*ast.Ident)
				if ok && id.Obj == nil && aliases[id.Name] {
					out = append(out, finding{fset.Position(value.Pos()).Line, "共享常量和错误码应直接引用 constants/errors，禁止重复转发入口"})
				}
			}
		}
	}
	return out
}

// 错误分类、提示及错误上下文字段由 errors 维护，避免再次混入协议常量。
func errorConstantFindings(fset *token.FileSet, file string, node *ast.File) []finding {
	if strings.Split(filepath.ToSlash(file), "/")[0] != "constants" {
		return nil
	}
	var out []finding
	for _, decl := range node.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.CONST {
			continue
		}
		for _, spec := range group.Specs {
			for _, name := range spec.(*ast.ValueSpec).Names {
				owned := strings.HasPrefix(name.Name, "Err") || strings.HasPrefix(name.Name, "Code")
				switch name.Name {
				case "StatusBadRequest", "StatusInvalidAPIKey", "StatusAPIKeyLacksPermissions", "StatusModelNotFound", "StatusEndpointNotFound", "StatusRateLimitExceeded", "StatusServerError":
					owned = true
				}
				if owned {
					out = append(out, finding{fset.Position(name.Pos()).Line, "错误常量须由 errors 包管理: " + name.Name})
				}
			}
		}
	}
	return out
}

func formatFindings(fset *token.FileSet, file string, node *ast.File) []finding {
	if strings.Split(filepath.ToSlash(file), "/")[0] == "codec" {
		return nil
	}
	var out []finding
	for _, imp := range node.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		if formatLib(path) {
			out = append(out, finding{fset.Position(imp.Pos()).Line, "数据格式转换须经 github.com/kart-io/goagent/codec 及其子包，不得直接导入 " + path})
		}
	}
	return out
}

func formatLib(path string) bool {
	for _, lib := range formatLibs {
		if path == lib || strings.HasPrefix(path, strings.TrimSuffix(lib, "/")+"/") || strings.HasSuffix(lib, ".") && strings.HasPrefix(path, lib) {
			return true
		}
	}
	return false
}

func scan(root string) (int, error) {
	fset := token.NewFileSet()
	type sourceFile struct {
		path, relative string
		node           *ast.File
	}
	var files []sourceFile
	packages := map[string][]*ast.File{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "vendor" || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		node, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		files = append(files, sourceFile{path: path, relative: rel, node: node})
		if !strings.HasSuffix(path, "_test.go") {
			key := constantPackageKey(rel, node)
			packages[key] = append(packages[key], node)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	// 先建立包级生产类型上下文，避免较晚解析的别名以及测试声明改变默认值归属。
	contexts := map[string]*constantTypeContext{}
	for key, nodes := range packages {
		contexts[key] = newConstantTypeContext(nodes...)
	}
	count := 0
	for _, file := range files {
		var findings []finding
		if strings.HasSuffix(file.path, "_test.go") {
			findings = formatFindings(fset, file.relative, file.node)
		} else {
			findings = inspectWithConstantTypes(fset, file.relative, file.node, contexts[constantPackageKey(file.relative, file.node)])
		}
		for _, finding := range findings {
			fmt.Printf("%s:%d: %s\n", file.path, finding.line, finding.message)
			count++
		}
	}
	return count, nil
}

func main() {
	root := flag.String("root", ".", "source root")
	mode := flag.String("mode", "imports", "imports")
	verbose := flag.Bool("verbose", false, "print checked root")
	flag.Parse()
	if *mode != "imports" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "expected -mode imports -root directory")
		os.Exit(2)
	}
	count, err := scan(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if *verbose {
		fmt.Println("checked", *root)
	}
	fmt.Printf("%s: %d findings\n", *mode, count)
	if count > 0 {
		os.Exit(1)
	}
}
