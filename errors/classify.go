package errors

import (
	"context"
	"reflect"
	"slices"
	"sync"
)

// 遍历按路径展开、不去重；上限只防自引用 Unwrap 与钻石形 Join 的指数展开，超限按故障处理，宁可保守。
const (
	maxClassifyDepth = 64
	maxClassifyNodes = 4096
)

// branch 是分类器对错误树中一条分支的判定。
type branch struct {
	// decider 是决定该分支的节点；nil 子节点、超限节点与未分类叶子为 nil，不提供任何文本。
	decider error
	kind    Kind
	fault   bool
	retry   bool
	// message 表示 decider 自身声明非故障，其 *Error.Message 可以对外。
	message bool
}

// classify 是 IsFault、KindOf、IsRetryable、PublicMessage 共用的唯一分类器，
// 规则见 docs/design/ERROR_SEMANTICS.md。err 不得为 nil；结果至少有一条分支。
func classify(err error) []branch {
	c := classifier{}
	return c.walk(err, 0, nil)
}

type classifier struct{ nodes int }

func (c *classifier) walk(err error, depth int, out []branch) []branch {
	c.nodes++
	if depth >= maxClassifyDepth || c.nodes > maxClassifyNodes || isNilError(err) {
		return append(out, branch{kind: KindInternal, fault: true})
	}
	if r, ok := err.(interface{ original() error }); ok && classified(r.original()) {
		// 脱敏副本只替换文本，分类取自原节点；原节点未分类时沿副本的子错误继续。
		err = r.original()
	}
	if f, ok := declaredFault(err); ok {
		kind, hasKind := nodeKind(err)
		if !hasKind {
			kind = KindInternal
		}
		fault := f.IsFault()
		return append(out, branch{decider: err, kind: kind, fault: fault, retry: retryOf(err, kind), message: !fault})
	}
	if kind, ok := nodeKind(err); ok {
		if children := c.children(err, depth); len(children) > 0 && allCanceled(children) {
			// 降级分支不保留 decider：作者为原 Kind 写的任何文本都不外露。
			return append(out, branch{kind: KindCanceled})
		}
		fault := kind.DefaultFault()
		return append(out, branch{decider: err, kind: kind, fault: fault, retry: retryOf(err, kind), message: !fault})
	}
	if publicNode(err) {
		return append(out, branch{decider: err, kind: KindInternal, retry: retryOf(err, KindInternal)})
	}
	if next := unwrapAll(err); hasNonNil(next) {
		for _, child := range next {
			if child != nil {
				out = c.walk(child, depth+1, out)
			}
		}
		return out
	}
	return append(out, leaf(err))
}

func (c *classifier) children(err error, depth int) []branch {
	var out []branch
	for _, child := range unwrapAll(err) {
		if child != nil {
			out = c.walk(child, depth+1, out)
		}
	}
	return out
}

func allCanceled(bs []branch) bool {
	for _, b := range bs {
		if b.fault || b.kind != KindCanceled {
			return false
		}
	}
	return true
}

func leaf(err error) branch {
	switch {
	case isSelf(err, context.Canceled):
		return branch{kind: KindCanceled}
	case isSelf(err, context.DeadlineExceeded):
		return branch{kind: KindTimeout, fault: true, retry: KindTimeout.DefaultRetryable()}
	default:
		return branch{kind: KindInternal, fault: true}
	}
}

// isSelf 只看节点自身（含其 Is 方法），不跨越子错误，以免 Join 中的取消掩盖其他分支。
func isSelf(err, target error) bool {
	if err == target {
		return true
	}
	is, ok := err.(interface{ Is(error) bool })
	return ok && is.Is(target)
}

func unwrapAll(err error) []error {
	switch node := err.(type) {
	case interface{ Unwrap() error }:
		return []error{node.Unwrap()}
	case interface{ Unwrap() []error }:
		return node.Unwrap()
	}
	return nil
}

func hasNonNil(errs []error) bool {
	for _, e := range errs {
		if e != nil {
			return true
		}
	}
	return false
}

// isNilError 识别 nil 接口、typed-nil，以及嵌入了 nil 错误语义值的结构体或指向它的指针，分类器不调用这类
// 节点的方法：嵌入的 nil 指针会把 nil 接收者的提升方法（如 *Error 的 IsFault）当作声明。
func isNilError(err error) bool {
	return err == nil || isNilValue(reflect.ValueOf(err), 0)
}

func isNilValue(v reflect.Value, depth int) bool {
	if depth >= maxClassifyDepth {
		return true
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		return v.IsNil() || isNilValue(v.Elem(), depth+1)
	case reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		// 指针指向的空 map 或切片是正常的零值，只有节点自身为 nil 才算。
		return depth == 0 && v.IsNil()
	case reflect.Struct:
		for _, path := range semanticEmbeds(v.Type()) {
			if isNilValue(v.FieldByIndex(path), depth+1) {
				return true
			}
		}
	}
	return false
}

var (
	semanticTypes = []reflect.Type{
		reflect.TypeFor[error](), reflect.TypeFor[Fault](), reflect.TypeFor[Kinded](),
		reflect.TypeFor[interface{ ErrorKindName() string }](),
		reflect.TypeFor[Retryable](), reflect.TypeFor[Public](), reflect.TypeFor[ModelVisible](),
	}
	embedCache sync.Map // reflect.Type -> [][]int
)

// semanticEmbeds 返回结构体中实现错误语义接口的嵌入指针或接口字段的路径，
// 递归进入值类型的嵌入结构体；结果按类型缓存。
func semanticEmbeds(t reflect.Type) [][]int {
	if cached, ok := embedCache.Load(t); ok {
		return cached.([][]int)
	}
	var paths [][]int
	var visit func(t reflect.Type, prefix []int)
	visit = func(t reflect.Type, prefix []int) {
		for i := range t.NumField() {
			f := t.Field(i)
			if !f.Anonymous {
				continue
			}
			path := append(slices.Clone(prefix), i)
			switch f.Type.Kind() {
			case reflect.Struct:
				visit(f.Type, path)
			case reflect.Pointer, reflect.Interface:
				if slices.ContainsFunc(semanticTypes, f.Type.Implements) {
					paths = append(paths, path)
				}
			}
		}
	}
	visit(t, nil)
	embedCache.Store(t, paths)
	return paths
}

// declaredFault 返回节点的显式故障声明。*Error 只有设置了 FaultFlag 才算声明，
// 否则其 IsFault 只是 Kind 默认值。
func declaredFault(err error) (Fault, bool) {
	switch v := err.(type) {
	case *Error:
		return v, v.FaultFlag != nil
	case Fault:
		return v, true
	}
	if p, ok := err.(interface{ As(any) bool }); ok {
		var f Fault
		if p.As(&f) && !isNilError(f) {
			if e, ok := f.(*Error); ok && e.FaultFlag == nil {
				return nil, false
			}
			return f, true
		}
	}
	return nil, false
}

// retryOf 取节点的显式可重试声明，没有时取有效 Kind 的默认值。
func retryOf(err error, kind Kind) bool {
	switch v := err.(type) {
	case *Error:
		if v.Retry != nil {
			return *v.Retry
		}
		return kind.DefaultRetryable()
	case Retryable:
		return v.Retryable()
	}
	if p, ok := err.(interface{ As(any) bool }); ok {
		var r Retryable
		if p.As(&r) && !isNilError(r) {
			if e, ok := r.(*Error); !ok || e.Retry != nil {
				return r.Retryable()
			}
		}
	}
	return kind.DefaultRetryable()
}

// classified 报告节点自身是否已分类，不看其子错误。
func classified(err error) bool {
	_, declared := declaredFault(err)
	_, kinded := nodeKind(err)
	return declared || kinded || publicNode(err)
}

func publicNode(err error) bool {
	if _, ok := err.(Public); ok {
		return true
	}
	m, ok := err.(ModelVisible)
	if !ok {
		return false
	}
	_, visible := m.ModelArgumentMessage()
	return visible
}

func nodeKind(err error) (Kind, bool) {
	if k, ok := err.(Kinded); ok {
		if kind := k.ErrorKind(); kind != "" {
			return kind, true
		}
	}
	if k, ok := err.(interface{ ErrorKindName() string }); ok {
		if kind := Kind(k.ErrorKindName()); kind != "" {
			return kind, true
		}
	}
	if projected, ok := err.(interface{ As(any) bool }); ok {
		var k Kinded
		if projected.As(&k) && !isNilError(k) {
			if kind := k.ErrorKind(); kind != "" {
				return kind, true
			}
		}
	}
	return "", false
}
