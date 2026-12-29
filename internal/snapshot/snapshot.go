package snapshot

import (
	"reflect"
	"slices"
	"time"

	agentErrors "github.com/kart-io/goagent/errors"
)

// Cloner 为包含私有可变状态的业务类型提供快照协议。
// 实现须返回同类型、完全独立的副本，且不得修改接收者；该方法必须可重复调用。
// 协议须为纯复制，不得重入存储、缓存或状态操作，也不得获取可能与调用方形成锁反转的锁。
// 部分原子更新与通知边界会在锁内调用协议；返回错误或panic不能遗留协议自己持有的资源。
type Cloner interface {
	CloneSnapshot() (interface{}, error)
}

// Clone 保留具体类型并复制 map、slice、指针、数组和导出结构字段。
// 支持循环引用；不透明的可变私有字段及非空函数、通道、unsafe.Pointer 必须由 Cloner 处理。
// 调用期间，调用方不得并发修改输入。time.Time 按其不可变值契约复制。
// 保留同一可寻址结构体、数组的导出内联字段的内部指针关系；不承诺跨独立分配对象或重叠切片视图的内部地址关系。
func Clone(value interface{}) (interface{}, error) {
	if value == nil {
		return nil, nil
	}
	v, err := cloneReflect(reflect.ValueOf(value), &cloneGraph{seen: make(map[cloneVisit]reflect.Value)})
	if err != nil {
		return nil, err
	}
	return v.Interface(), nil
}

type cloneVisit struct {
	typ reflect.Type
	ptr uintptr
	len int
}

// cloneGraph 记录已复制的节点，用于循环引用与指针别名。
type cloneGraph struct {
	seen map[cloneVisit]reflect.Value
	// pages 按内存页索引整块复制的标量切片；元素不逐个登记，指向元素的指针按地址换算。
	pages map[uintptr][]scalarRange
}

const scalarPage = 4096

type scalarRange struct {
	elem      reflect.Type
	base, end uintptr
	out       reflect.Value
}

// addRange 把切片登记到它跨越的每一页，代价与数据量成正比。
func (g *cloneGraph) addRange(v, out reflect.Value) {
	r := scalarRange{elem: v.Type().Elem(), base: v.Pointer(), out: out}
	r.end = r.base + uintptr(v.Len())*r.elem.Size()
	if g.pages == nil {
		g.pages = make(map[uintptr][]scalarRange)
	}
	for page := r.base / scalarPage; page <= (r.end-1)/scalarPage; page++ {
		g.pages[page] = append(g.pages[page], r)
	}
}

// element 返回指针在整块复制的切片中对应的新地址；切片重叠时取最后登记的一个。
func (g *cloneGraph) element(p cloneVisit) (reflect.Value, bool) {
	if len(g.pages) == 0 || !plainScalar(p.typ.Elem()) {
		return reflect.Value{}, false
	}
	for _, r := range slices.Backward(g.pages[p.ptr/scalarPage]) {
		if p.typ.Elem() == r.elem && p.ptr >= r.base && p.ptr < r.end {
			return r.out.Index(int((p.ptr - r.base) / r.elem.Size())).Addr(), true
		}
	}
	return reflect.Value{}, false
}

// plainScalar 报告类型的值是否不含指针（string 不可变，视同标量）且没有自定义快照协议。
func plainScalar(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128:
		return !reflect.PointerTo(t).Implements(reflect.TypeFor[Cloner]())
	}
	return false
}

func cloneReflect(v reflect.Value, graph *cloneGraph) (reflect.Value, error) {
	return cloneReflectInto(v, graph, reflect.Value{})
}

func cloneReflectInto(v reflect.Value, graph *cloneGraph, destination reflect.Value) (reflect.Value, error) {
	if synchronizationType(v.Type()) {
		return reflect.Value{}, agentErrors.Newf(agentErrors.KindInvalidInput, "同步类型 %v 不可复制为快照", v.Type())
	}
	if v.Kind() == reflect.Interface {
		out := reflect.New(v.Type()).Elem()
		if v.IsNil() {
			return out, nil
		}
		item, err := cloneReflect(v.Elem(), graph)
		if err != nil {
			return reflect.Value{}, err
		}
		out.Set(item)
		return out, nil
	}
	if v.Type() == reflect.TypeFor[time.Time]() {
		return v, nil
	}
	if (v.Kind() == reflect.Pointer || v.Kind() == reflect.Map || v.Kind() == reflect.Slice) && v.IsNil() {
		return reflect.Zero(v.Type()), nil
	}
	var visit cloneVisit
	if v.Kind() == reflect.Pointer || v.Kind() == reflect.Map || v.Kind() == reflect.Slice {
		visit = cloneVisit{typ: v.Type(), ptr: v.Pointer()}
		// 同一元素类型的命名/普通指针使用同一地址身份，返回时恢复请求的具体类型。
		if v.Kind() == reflect.Pointer {
			visit.typ = reflect.PointerTo(v.Type().Elem())
		}
		if v.Kind() == reflect.Slice {
			visit.len = v.Len()
		}
		prior, ok := graph.seen[visit]
		if !ok && v.Kind() == reflect.Pointer {
			prior, ok = graph.element(visit)
		}
		if ok {
			if prior.Type() != v.Type() {
				return prior.Convert(v.Type()), nil
			}
			return prior, nil
		}
	}
	if v.CanInterface() {
		if cloner, ok := v.Interface().(Cloner); ok {
			result, err := callCloner(cloner, v)
			if err != nil {
				return reflect.Value{}, err
			}
			copy := reflect.ValueOf(result)
			if v.Kind() == reflect.Pointer && copy.IsValid() && copy.Type() == v.Type().Elem() {
				// 值接收者的实现经指针调用时返回元素类型，补回指针。
				ptr := reflect.New(copy.Type())
				ptr.Elem().Set(copy)
				copy = ptr.Convert(v.Type())
			}
			if !copy.IsValid() || copy.Type() != v.Type() {
				return reflect.Value{}, agentErrors.Newf(agentErrors.KindInvalidInput, "存储快照协议必须返回同类型副本：%v", v.Type())
			}
			if visit.typ != nil {
				graph.seen[visit] = copy
			}
			return copy, nil
		}
	}
	copyChild := func(dst, src reflect.Value) error {
		item, err := cloneReflectInto(src, graph, dst)
		if err == nil {
			dst.Set(item)
		}
		return err
	}
	switch v.Kind() {
	case reflect.Pointer:
		out := reflect.New(v.Type().Elem())
		if out.Type() != v.Type() {
			out = out.Convert(v.Type())
		}
		graph.seen[visit] = out
		if err := copyChild(out.Elem(), v.Elem()); err != nil {
			return reflect.Value{}, err
		}
		return out, nil
	case reflect.Map:
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		graph.seen[visit] = out
		iter := v.MapRange()
		for iter.Next() {
			key, err := cloneReflect(iter.Key(), graph)
			if err != nil {
				return reflect.Value{}, err
			}
			item, err := cloneReflect(iter.Value(), graph)
			if err != nil {
				return reflect.Value{}, err
			}
			out.SetMapIndex(key, item)
		}
		return out, nil
	case reflect.Slice:
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		graph.seen[visit] = out
		if v.Len() > 0 && plainScalar(v.Type().Elem()) {
			reflect.Copy(out, v)
			graph.addRange(v, out)
			return out, nil
		}
		for i := 0; i < v.Len(); i++ {
			registerInterior(v.Index(i), out.Index(i), graph)
		}
		for i := 0; i < v.Len(); i++ {
			if err := copyChild(out.Index(i), v.Index(i)); err != nil {
				return reflect.Value{}, err
			}
		}
		return out, nil
	case reflect.Array:
		out := destination
		if !out.IsValid() {
			out = reflect.New(v.Type()).Elem()
		}
		registerInterior(v, out, graph)
		for i := 0; i < v.Len(); i++ {
			if err := copyChild(out.Index(i), v.Index(i)); err != nil {
				return reflect.Value{}, err
			}
		}
		return out, nil
	case reflect.Struct:
		out := destination
		if !out.IsValid() {
			out = reflect.New(v.Type()).Elem()
		}
		registerInterior(v, out, graph)
		out.Set(v)
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).PkgPath != "" {
				if hasMutableState(v.Field(i)) {
					return reflect.Value{}, agentErrors.Newf(agentErrors.KindInvalidInput, "快照类型 %v 的私有字段 %s 需要实现 CloneSnapshot", v.Type(), v.Type().Field(i).Name)
				}
				continue
			}
			if err := copyChild(out.Field(i), v.Field(i)); err != nil {
				return reflect.Value{}, err
			}
		}
		return out, nil
	case reflect.Chan, reflect.Func, reflect.UnsafePointer:
		if v.IsNil() {
			return reflect.Zero(v.Type()), nil
		}
		return reflect.Value{}, agentErrors.Newf(agentErrors.KindInvalidInput, "类型 %v 不支持快照，需要实现 CloneSnapshot", v.Type())
	default:
		return v, nil
	}
}

// callCloner 调用快照协议。协议方法经嵌入字段提升而该字段为 nil 时返回错误；其他 panic 原样传出。
func callCloner(cloner Cloner, v reflect.Value) (result interface{}, err error) {
	if name, ok := nilEmbeddedCloner(v); ok {
		defer func() {
			if recover() != nil {
				err = agentErrors.Newf(agentErrors.KindInvalidInput, "快照类型 %v 嵌入的 %s 为 nil，需要自行实现 CloneSnapshot", v.Type(), name)
			}
		}()
	}
	return cloner.CloneSnapshot()
}

func nilEmbeddedCloner(v reflect.Value) (string, bool) {
	if v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return "", false
	}
	for i := range v.NumField() {
		f := v.Type().Field(i)
		if !f.Anonymous || !f.Type.Implements(reflect.TypeFor[Cloner]()) {
			continue
		}
		if (f.Type.Kind() == reflect.Pointer || f.Type.Kind() == reflect.Interface) && v.Field(i).IsNil() {
			return f.Name, true
		}
		if name, ok := nilEmbeddedCloner(v.Field(i)); ok {
			return name, true
		}
	}
	return "", false
}

// registerInterior 先登记内联字段的最终地址，避免Alias先于目标字段时生成独立副本。
// 结构体与数组直接写入最终目标位置；指针指向的独立对象仍由普通图遍历分配。
func registerInterior(src, dst reflect.Value, graph *cloneGraph) {
	if !src.CanAddr() || !src.CanInterface() || !dst.CanAddr() || !dst.CanSet() {
		return
	}
	graph.seen[cloneVisit{typ: src.Addr().Type(), ptr: src.Addr().Pointer()}] = dst.Addr()
	if src.Type() == reflect.TypeFor[time.Time]() {
		return
	}
	if _, custom := src.Interface().(Cloner); custom {
		return
	}
	switch src.Kind() {
	case reflect.Struct:
		for i := 0; i < src.NumField(); i++ {
			if src.Type().Field(i).PkgPath == "" {
				registerInterior(src.Field(i), dst.Field(i), graph)
			}
		}
	case reflect.Array:
		for i := 0; i < src.Len(); i++ {
			registerInterior(src.Index(i), dst.Index(i), graph)
		}
	}
}

func hasMutableState(v reflect.Value) bool {
	if synchronizationType(v.Type()) {
		return true
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Chan, reflect.Func, reflect.UnsafePointer:
		return !v.IsNil()
	case reflect.Interface:
		return !v.IsNil() && hasMutableState(v.Elem())
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return false
		}
		for i := 0; i < v.NumField(); i++ {
			if hasMutableState(v.Field(i)) {
				return true
			}
		}
	case reflect.Array:
		for i := 0; i < v.Len(); i++ {
			if hasMutableState(v.Index(i)) {
				return true
			}
		}
	}
	return false
}

func synchronizationType(t reflect.Type) bool {
	return t.PkgPath() == "sync" || t.PkgPath() == "sync/atomic" || t.PkgPath() == "internal/sync"
}
