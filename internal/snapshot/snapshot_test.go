package snapshot

import (
	"errors"
	"maps"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
)

func TestCloneErrorClassification(t *testing.T) {
	for _, value := range []interface{}{sync.Mutex{}, invalidCloner{}, opaqueValue{data: []byte{1}}, make(chan int)} {
		_, err := Clone(value)
		require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err), "%T 必须使用明确的输入错误分类", value)
		var classified *agentErrors.Error
		require.ErrorAs(t, err, &classified)
	}
}

type (
	namedBytes []byte
	namedMap   map[string]namedBytes
	cycleNode  struct {
		Value  namedMap
		Next   *cycleNode
		Shared *cycleNode
	}
)

type (
	opaqueValue  struct{ data []byte }
	namedMutex   sync.Mutex
	cloningValue struct{ data []byte }
)

func (v *cloningValue) CloneSnapshot() (interface{}, error) {
	return &cloningValue{data: append([]byte(nil), v.data...)}, nil
}

type invalidCloner struct{}

func (invalidCloner) CloneSnapshot() (interface{}, error) { return "错误类型", nil }

type failingCloner struct{}

func (failingCloner) CloneSnapshot() (interface{}, error) { return nil, errors.New("拒绝复制") }

func TestClonePreservesTypesCyclesAndAliases(t *testing.T) {
	original := &cycleNode{Value: namedMap{"v": namedBytes{1}}}
	original.Next = original
	original.Shared = original
	cloned, err := Clone(original)
	require.NoError(t, err)
	copy := cloned.(*cycleNode)
	require.NotSame(t, original, copy)
	require.Same(t, copy, copy.Next)
	require.Same(t, copy, copy.Shared)
	copy.Value["v"][0] = 9
	require.Equal(t, byte(1), original.Value["v"][0])

	m := map[string]interface{}{}
	m["self"] = m
	mCopy, err := Clone(m)
	require.NoError(t, err)
	require.Equal(t, reflect.ValueOf(mCopy).Pointer(), reflect.ValueOf(mCopy.(map[string]interface{})["self"]).Pointer())
	require.NotEqual(t, reflect.ValueOf(m).Pointer(), reflect.ValueOf(mCopy).Pointer())

	s := make([]interface{}, 1)
	s[0] = s
	sCopy, err := Clone(s)
	require.NoError(t, err)
	require.Equal(t, reflect.ValueOf(sCopy).Pointer(), reflect.ValueOf(sCopy.([]interface{})[0]).Pointer())
	require.NotEqual(t, reflect.ValueOf(s).Pointer(), reflect.ValueOf(sCopy).Pointer())
}

func TestCloneNilTimeAndArray(t *testing.T) {
	for _, original := range []interface{}{nil, (*cycleNode)(nil), namedMap(nil), namedBytes(nil), (func())(nil), (chan int)(nil)} {
		copy, err := Clone(original)
		require.NoError(t, err)
		require.Equal(t, reflect.TypeOf(original), reflect.TypeOf(copy))
		require.True(t, reflect.DeepEqual(original, copy))
	}
	type record struct {
		At      time.Time
		Items   [1]namedBytes
		private string
	}
	original := record{At: time.Now(), Items: [1]namedBytes{{1}}, private: "保留"}
	copy, err := Clone(original)
	require.NoError(t, err)
	require.Equal(t, original, copy)
	copy.(record).Items[0][0] = 9
	require.Equal(t, byte(1), original.Items[0][0])
}

func TestCloneRejectsOpaqueResources(t *testing.T) {
	for _, value := range []interface{}{
		func() {}, make(chan int),
		opaqueValue{data: []byte{1}},
		sync.Mutex{},
		namedMutex{},
		sync.RWMutex{},
		sync.Once{},
		sync.WaitGroup{},
		sync.Map{},
		atomic.Int64{},
		struct{ Lock sync.Mutex }{},
		struct{ private sync.Once }{},
		invalidCloner{},
		failingCloner{},
	} {
		_, err := Clone(value)
		require.Error(t, err, "%T 必须显式拒绝", value)
	}
	original := &cloningValue{data: []byte{1}}
	copy, err := Clone(original)
	require.NoError(t, err)
	copy.(*cloningValue).data[0] = 9
	require.Equal(t, byte(1), original.data[0])
}

func TestClonePreservesInteriorAliases(t *testing.T) {
	type nested struct{ Values [2]int }
	type record struct {
		Alias       *int
		ArrayAlias  *int
		NestedAlias *nested
		Value       int
		Nested      nested
	}
	original := &record{Value: 1, Nested: nested{Values: [2]int{2, 3}}}
	original.Alias = &original.Value
	original.ArrayAlias = &original.Nested.Values[1]
	original.NestedAlias = &original.Nested
	value, err := Clone(original)
	require.NoError(t, err)
	copy := value.(*record)
	require.Same(t, &copy.Value, copy.Alias, "指针字段必须指向副本的内部字段")
	require.Same(t, &copy.Nested.Values[1], copy.ArrayAlias)
	require.Same(t, &copy.Nested, copy.NestedAlias)
	copy.Value = 9
	copy.Nested.Values[1] = 8
	require.Equal(t, 9, *copy.Alias)
	require.Equal(t, 8, *copy.ArrayAlias)
	require.Equal(t, 1, original.Value)
	require.Equal(t, 3, original.Nested.Values[1])
}

func TestClonePreservesNamedPointerAliases(t *testing.T) {
	type intPointer *int
	t.Run("指针字段在值前", func(t *testing.T) {
		type record struct {
			Alias intPointer
			Plain *int
			Value int
		}
		original := &record{Value: 1}
		original.Alias, original.Plain = &original.Value, &original.Value
		value, err := Clone(original)
		require.NoError(t, err)
		copy := value.(*record)
		require.Same(t, &copy.Value, (*int)(copy.Alias))
		require.Same(t, copy.Plain, (*int)(copy.Alias))
		copy.Value = 9
		require.Equal(t, 9, *copy.Alias)
		require.Equal(t, 1, original.Value)
	})
	t.Run("指针字段在值后", func(t *testing.T) {
		type record struct {
			Value int
			Plain *int
			Alias intPointer
		}
		original := &record{Value: 1}
		original.Alias, original.Plain = &original.Value, &original.Value
		value, err := Clone(original)
		require.NoError(t, err)
		copy := value.(*record)
		require.Same(t, &copy.Value, (*int)(copy.Alias))
		require.Same(t, copy.Plain, (*int)(copy.Alias))
		*copy.Alias = 9
		require.Equal(t, 9, copy.Value)
		require.Equal(t, 1, original.Value)
	})
	t.Run("命名指针先分配与普通视图同址", func(t *testing.T) {
		type record struct {
			Alias intPointer
			Plain *int
		}
		integer := 1
		original := record{Alias: &integer, Plain: &integer}
		value, err := Clone(original)
		require.NoError(t, err)
		copy := value.(record)
		require.Same(t, copy.Plain, (*int)(copy.Alias))
		*copy.Alias = 9
		require.Equal(t, 9, *copy.Plain)
		require.Equal(t, 1, integer)
	})
}

func TestCloneScalarSliceCost(t *testing.T) {
	data := make([]byte, 1<<20)
	data[1<<19] = 7
	result := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			out, err := Clone(data)
			if err != nil || out.([]byte)[1<<19] != 7 {
				b.Fatalf("Clone: %v", err)
			}
		}
	})
	if got := result.AllocedBytesPerOp(); got > 2<<20 {
		t.Fatalf("复制 1 MB 数据分配了 %d 字节，应与数据大小相当", got)
	}
}

func TestClonePreservesScalarSliceElementAliases(t *testing.T) {
	type 价格 float64
	type 报价单 struct {
		Prices  []价格
		Current *价格
		Last    *价格
		Outside *价格
	}
	outside := 价格(1)
	in := &报价单{Prices: []价格{10, 20, 30}, Outside: &outside}
	in.Current, in.Last = &in.Prices[1], &in.Prices[2]
	cloned, err := Clone(in)
	if err != nil {
		t.Fatal(err)
	}
	out := cloned.(*报价单)
	if out.Current != &out.Prices[1] || out.Last != &out.Prices[2] {
		t.Error("指向切片元素的指针应指向副本的对应元素")
	}
	if out.Current == in.Current || out.Outside == in.Outside || *out.Outside != 1 {
		t.Error("副本不应与原值共享指针")
	}
}

// 重叠切片中较短的一段不能遮住较长的一段，否则指向后者元素的指针会变成独立副本。
func TestClonePreservesElementAliasWithOverlappingSlices(t *testing.T) {
	type 报价单 struct {
		All, Part []int
		Last      *int
	}
	all := []int{100, 200, 300, 400, 500}
	cloned, err := Clone(&报价单{All: all, Part: all[1:2], Last: &all[4]})
	if err != nil {
		t.Fatal(err)
	}
	if out := cloned.(*报价单); out.Last != &out.All[4] {
		t.Error("指向切片元素的指针应指向副本的对应元素")
	}
}

// 登记代价须与数据量成正比：地址乱序的大量小切片不能逐次移动整张表。
func TestCloneManyScalarSlicesIndexIsLinear(t *testing.T) {
	const n = 20000
	backing := make([]float64, n*8)
	graph := &cloneGraph{seen: make(map[cloneVisit]reflect.Value)}
	for i := range n {
		j := (i * 7919) % n
		part := backing[j*8 : j*8+8]
		graph.addRange(reflect.ValueOf(part), reflect.ValueOf(make([]float64, 8)))
	}
	longest := 0
	for _, ranges := range graph.pages {
		longest = max(longest, len(ranges))
	}
	if longest > scalarPage/64+1 {
		t.Errorf("单页登记了 %d 个区间，查找代价不再有界", longest)
	}
}

type 金额 struct{ Cents int }

func (m 金额) CloneSnapshot() (any, error) { return m, nil }

type 标签集 struct{ names map[string]bool }

func (l *标签集) CloneSnapshot() (any, error) { return &标签集{names: maps.Clone(l.names)}, nil }

type cloner interface{ CloneSnapshot() (any, error) }

func TestCloneValueReceiverProtocol(t *testing.T) {
	in := &金额{Cents: 100}
	type 订单 struct{ A, B *金额 }
	cloned, err := Clone(订单{in, in})
	if err != nil {
		t.Fatal(err)
	}
	out := cloned.(订单)
	if out.A == in || out.A.Cents != 100 || out.A != out.B {
		t.Errorf("应得到保持指针共享关系的独立副本: %+v", out)
	}
}

func TestCloneNilEmbeddedProtocolReturnsError(t *testing.T) {
	type 嵌入指针 struct{ *标签集 }
	type 嵌入接口 struct{ cloner }
	for _, in := range []any{嵌入指针{}, &嵌入指针{}, 嵌入接口{}} {
		if _, err := Clone(in); !agentErrors.IsKind(err, agentErrors.KindInvalidInput) {
			t.Errorf("%T: err=%v，应为 invalid_input", in, err)
		}
	}
}
