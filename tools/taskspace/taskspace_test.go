package taskspace_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/taskspace"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
	tstools "github.com/kart-io/goagent/tools/taskspace"
)

func newSpace(t *testing.T) taskspace.Space {
	t.Helper()
	fs, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	sp, err := taskspace.New(fs, taskspace.Config{})
	require.NoError(t, err)
	return sp
}

func taskCtx(ctx context.Context) context.Context { return taskspace.WithTask(ctx, "t1") }

func call(t *testing.T, tool interfaces.Tool, ctx context.Context, in *interfaces.ToolInput) map[string]any {
	t.Helper()
	out, err := tool.Invoke(ctx, in)
	require.NoError(t, err)
	require.True(t, out.Success, "%v", out.Result)
	return out.Result.(map[string]any)
}

func rejected(t *testing.T, tool interfaces.Tool, ctx context.Context, args map[string]any) (string, *interfaces.ToolOutput) {
	t.Helper()
	out, err := tool.Invoke(ctx, &interfaces.ToolInput{Args: args})
	require.NoError(t, err)
	msg, ok := tools.RejectedResult(out)
	require.True(t, ok, "应为业务拒绝：%v", out)
	return msg, out
}

func msgOf(t *testing.T, out *interfaces.ToolOutput) string {
	t.Helper()
	msg, ok := tools.RejectedResult(out)
	require.True(t, ok)
	return msg
}

func TestToolsNamesAndMetadata(t *testing.T) {
	ts := tstools.Tools(newSpace(t))
	names := make([]string, 0, len(ts))
	for _, tool := range ts {
		names = append(names, tool.Name())
	}
	require.Equal(t, []string{constants.ToolWorkspaceList, constants.ToolWorkspaceRead, constants.ToolWorkspaceWrite}, names)
	for _, tc := range []struct {
		tool      interfaces.Tool
		readOnly  bool
		untrusted bool
	}{
		{tstools.ListTool(newSpace(t)), true, true},
		{tstools.ReadTool(newSpace(t)), true, true},
		{tstools.WriteTool(newSpace(t)), false, false},
	} {
		md := interfaces.DescribeTool(tc.tool)
		require.Equal(t, tc.readOnly, md.ReadOnly, tc.tool.Name())
		require.Equal(t, tc.untrusted, md.UntrustedOutput, tc.tool.Name())
	}
	_, ok := tstools.WriteTool(newSpace(t)).(tools.ReconcilableTool)
	require.True(t, ok, "workspace_write 须可核对")
}

func TestWriteReadListRoundTrip(t *testing.T) {
	sp := newSpace(t)
	ctx := taskCtx(context.Background())
	w, r, l := tstools.WriteTool(sp), tstools.ReadTool(sp), tstools.ListTool(sp)
	digest := strings.Repeat("a", 64)
	res := call(t, w, ctx, &interfaces.ToolInput{Args: map[string]any{
		"class": "finding", "key": "api/auth", "body": "token 未校验",
		"refs": []any{map[string]any{"kind": "file", "locator": "auth.go", "sha256": digest}},
	}})
	require.Equal(t, "finding", res["class"])
	require.EqualValues(t, 1, res["version"])

	got := call(t, r, ctx, &interfaces.ToolInput{Args: map[string]any{"class": "finding", "key": "api/auth"}})
	require.Equal(t, "token 未校验", got["body"])
	require.Equal(t, []taskspace.Ref{{Kind: taskspace.RefFile, Locator: "auth.go", SHA256: digest}}, got["refs"])
	require.NotContains(t, got, "next_offset")

	call(t, w, ctx, &interfaces.ToolInput{Args: map[string]any{"class": "note", "key": "n", "body": "x"}})
	list := call(t, l, ctx, &interfaces.ToolInput{Args: map[string]any{}})["entries"].([]map[string]any)
	require.Len(t, list, 2)
	require.Equal(t, "api/auth", list[0]["key"])
	require.Equal(t, "n", list[1]["key"])
	only := call(t, l, ctx, &interfaces.ToolInput{Args: map[string]any{"class": "note"}})["entries"].([]map[string]any)
	require.Len(t, only, 1)
}

func TestReadPagingKeepsUTF8(t *testing.T) {
	sp := newSpace(t)
	ctx := taskCtx(context.Background())
	body := "甲乙丙丁" // 每字 3 字节
	call(t, tstools.WriteTool(sp), ctx, &interfaces.ToolInput{Args: map[string]any{"class": "note", "key": "k", "body": body}})
	r := tstools.ReadTool(sp)
	for _, tc := range []struct {
		name          string
		offset, limit any
		want          string
		start         int
		next          any
	}{
		{"整字切页", 0, 6, "甲乙", 0, 6},
		{"limit 落在字中间向前收", 0, 5, "甲", 0, 3},
		{"limit 不足一字仍前进", 3, 1, "乙", 3, 6},
		{"offset 落在字中间退到字首", 4, 3, "乙", 3, 6},
		{"读到末尾无下一页", 9, nil, "丁", 9, nil},
		{"limit 恰好等于剩余字节", 3, 9, "乙丙丁", 3, nil},
		{"offset+limit 恰好到末尾", 9, 3, "丁", 9, nil},
		{"limit 恰好等于全文", 0, 12, "甲乙丙丁", 0, nil},
		{"offset 等于长度得空页", 12, nil, "", 12, nil},
		{"JSON 数字形式", float64(6), float64(100), "丙丁", 6, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := map[string]any{"class": "note", "key": "k", "offset": tc.offset}
			if tc.limit != nil {
				args["limit"] = tc.limit
			}
			got := call(t, r, ctx, &interfaces.ToolInput{Args: args})
			require.Equal(t, tc.want, got["body"])
			require.Equal(t, tc.start, got["offset"])
			require.Equal(t, len(body), got["total_bytes"])
			if tc.next == nil {
				require.NotContains(t, got, "next_offset")
			} else {
				require.Equal(t, tc.next, got["next_offset"])
			}
		})
	}
	for _, args := range []map[string]any{
		{"class": "note", "key": "k", "offset": 13},
		{"class": "note", "key": "k", "offset": -1},
		{"class": "note", "key": "k", "limit": 0},
		{"class": "note", "key": "k", "limit": 1.5},
		{"class": "note", "key": "k", "offset": "1"},
	} {
		rejected(t, r, ctx, args)
	}
}

func TestRejections(t *testing.T) {
	sp := newSpace(t)
	ctx := taskCtx(context.Background())
	w, r := tstools.WriteTool(sp), tstools.ReadTool(sp)
	call(t, w, ctx, &interfaces.ToolInput{Args: map[string]any{"class": "plan", "key": "p", "body": "v1"}})

	for _, tc := range []struct {
		name string
		tool interfaces.Tool
		args map[string]any
		want string
	}{
		{"正文超限", w, map[string]any{"class": "artifact", "key": "a", "body": strings.Repeat("x", 4*1024+1), "refs": []any{map[string]any{"kind": "url", "locator": "https://x"}}}, ""},
		{"缺 refs", w, map[string]any{"class": "finding", "key": "f", "body": "b"}, ""},
		{"refs 形状不对", w, map[string]any{"class": "note", "key": "n", "body": "b", "refs": "x"}, "refs"},
		{"body 非字符串", w, map[string]any{"class": "note", "key": "n", "body": 1}, "body"},
		{"未知分类", w, map[string]any{"class": "secret", "key": "n", "body": "b"}, ""},
		{"系统键", w, map[string]any{"class": "plan", "key": "approved", "body": "b"}, ""},
		{"expect_version 非整数", w, map[string]any{"class": "plan", "key": "p", "body": "b", "expect_version": 1.5}, "expect_version"},
		{"expect_version 为负", w, map[string]any{"class": "plan", "key": "p", "body": "b", "expect_version": -1}, "expect_version"},
		{"读不存在", r, map[string]any{"class": "note", "key": "none"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg, _ := rejected(t, tc.tool, ctx, tc.args)
			require.Contains(t, msg, tc.want)
		})
	}

	_, out := rejected(t, w, ctx, map[string]any{"class": "plan", "key": "p", "body": "v2", "expect_version": float64(0)})
	raw, err := json.Marshal(out.Result)
	require.NoError(t, err)
	require.JSONEq(t, `{"error":"rejected","message":"`+msgOf(t, out)+`","data":{"current_version":1}}`, string(raw), "冲突须带当前版本")
	res := call(t, w, ctx, &interfaces.ToolInput{Args: map[string]any{"class": "plan", "key": "p", "body": "v2", "expect_version": int64(1)}})
	require.EqualValues(t, 2, res["version"])

	view, err := taskspace.WithView(ctx, taskspace.View{Read: []string{"a/"}})
	require.NoError(t, err)
	rejected(t, w, view, map[string]any{"class": "note", "key": "a/x", "body": "b"})
	rejected(t, r, view, map[string]any{"class": "plan", "key": "p"})
}

func TestMissingTaskIsRejected(t *testing.T) {
	msg, _ := rejected(t, tstools.WriteTool(newSpace(t)), context.Background(), map[string]any{"class": "note", "key": "n", "body": "b"})
	require.Contains(t, msg, "未绑定任务")
}

func TestInfrastructureErrorIsNotRejection(t *testing.T) {
	sp := &flakySpace{Space: newSpace(t), fail: 1}
	out, err := tstools.WriteTool(sp).Invoke(taskCtx(context.Background()), &interfaces.ToolInput{Args: map[string]any{"class": "note", "key": "n", "body": "b"}})
	require.ErrorContains(t, err, "store unavailable", "存储故障交给 Dispatcher，不当作模型可纠正的拒绝")
	require.Nil(t, out)
}

// T3 工具层：只有持久执行、带 CallID 与执行键时才用执行键判重。
func TestWriteKeyNeedsJournalAndCallID(t *testing.T) {
	journal, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	durableCtx := taskCtx(durable.WithJournal(durable.WithExecutionKey(context.Background(), "run"), journal))
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		callID  string
		execKey string
		want    int64
	}{
		{"持久且带 CallID：重放返回首次结果", durableCtx, "c1", "run/tool/c1", 1},
		{"缺 CallID：两次都写入", durableCtx, "", "run/tool/c1", 2},
		{"缺执行键：两次都写入", durableCtx, "c1", "", 2},
		{"无日志：两次都写入", taskCtx(context.Background()), "c1", "run/tool/c1", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := tstools.WriteTool(newSpace(t))
			var last map[string]any
			for _, body := range []string{"first", "second"} {
				last = call(t, w, tc.ctx, &interfaces.ToolInput{CallID: tc.callID, ExecutionKey: tc.execKey, Args: map[string]any{"class": "note", "key": "n", "body": body}})
			}
			require.EqualValues(t, tc.want, last["version"])
		})
	}
}

func TestReconcileDirect(t *testing.T) {
	journal, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := taskCtx(durable.WithJournal(durable.WithExecutionKey(context.Background(), "run"), journal))
	sp := newSpace(t)
	w := tstools.WriteTool(sp)
	r := w.(tools.ReconcilableTool)
	args := map[string]any{"class": "note", "key": "n", "body": "b"}
	in := &interfaces.ToolInput{CallID: "c1", ExecutionKey: "run/tool/c1", Args: args}

	_, found, err := r.Reconcile(ctx, in)
	require.NoError(t, err)
	require.False(t, found, "未写入时核对为未生效")

	first := call(t, w, ctx, in)
	out, found, err := r.Reconcile(ctx, in)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, first, out.Result)

	for _, other := range []*interfaces.ToolInput{
		{CallID: "c2", ExecutionKey: "run/tool/c2", Args: args},
		{CallID: "", ExecutionKey: "run/tool/c1", Args: args},
		{CallID: "c1", ExecutionKey: "run/tool/c1", Args: map[string]any{"class": "note", "key": "n", "body": 1}},
	} {
		_, found, err := r.Reconcile(ctx, other)
		require.NoError(t, err)
		require.False(t, found)
	}
	_, found, err = r.Reconcile(taskCtx(context.Background()), in)
	require.NoError(t, err)
	require.False(t, found, "无日志时不判重，也不核对")

	narrowed, err := taskspace.WithView(ctx, taskspace.View{Write: []string{"x/"}})
	require.NoError(t, err)
	_, found, err = r.Reconcile(narrowed, in)
	require.NoError(t, err, "无权写的键交给重跑得到拒绝")
	require.False(t, found)
}

// crashResultSave 让日志在保存第二份快照（工具结果）时失败，模拟写入生效后、结果落盘前崩溃。
type crashResultSave struct {
	durable.Store
	saves int
}

func (s *crashResultSave) Save(ctx context.Context, id string, v *durable.Snapshot) error {
	s.saves++
	if s.saves == 2 {
		return errors.New("crash before result was saved")
	}
	return s.Store.Save(ctx, id, v)
}

// flakySpace 让前 fail 次写入失败且不落盘。
type flakySpace struct {
	taskspace.Space
	fail, writes int
}

func (s *flakySpace) Write(ctx context.Context, p taskspace.Put) (taskspace.Result, error) {
	s.writes++
	if s.fail > 0 {
		s.fail--
		return taskspace.Result{}, errors.New("store unavailable")
	}
	return s.Space.Write(ctx, p)
}

// T7：Dispatcher 在结果落盘前崩溃，重跑时经 Reconcile 得到首次结果或重新写入。
func TestDispatcherRecoversInterruptedWrite(t *testing.T) {
	for _, tc := range []struct {
		name      string
		failWrite int
		writes    int
	}{
		{"写入已生效：核对返回首次结果", 0, 1},
		{"写入未生效：核对未命中后重写", 1, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			journal, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			ctx := taskCtx(durable.WithJournal(durable.WithExecutionKey(context.Background(), "run"), &crashResultSave{Store: journal}))
			sp := &flakySpace{Space: newSpace(t), fail: tc.failWrite}
			reg := tools.NewRegistry()
			require.NoError(t, reg.Register(tstools.WriteTool(sp)))
			d, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
			require.NoError(t, err)

			req := tools.ToolRequest{Name: constants.ToolWorkspaceWrite, Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{"class": "note", "key": "n", "body": "b"}}}
			_, err = d.Invoke(ctx, req)
			require.ErrorContains(t, err, "crash")
			out, err := d.Invoke(ctx, req)
			require.NoError(t, err)
			require.Equal(t, tc.writes, sp.writes)
			res := out.Result.(map[string]any)
			require.Equal(t, "note", res["class"])
			require.Equal(t, "n", res["key"])
			require.Equal(t, "1", fmt.Sprint(res["version"]), "恢复后只生效一次")

			e, err := sp.Read(ctx, taskspace.ClassNote, "n")
			require.NoError(t, err)
			require.EqualValues(t, 1, e.Version)
		})
	}
}

func TestEntryLimitIsRejection(t *testing.T) {
	fs, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	sp, err := taskspace.New(fs, taskspace.Config{MaxEntries: 1})
	require.NoError(t, err)
	ctx := taskCtx(context.Background())
	w := tstools.WriteTool(sp)
	call(t, w, ctx, &interfaces.ToolInput{Args: map[string]any{"class": "note", "key": "a", "body": "1"}})
	msg, _ := rejected(t, w, ctx, map[string]any{"class": "note", "key": "b", "body": "2"})
	require.Contains(t, msg, "达到上限")
}

// 无效键的拒绝结果落盘前崩溃时，恢复须重跑得到同样的拒绝，而不是每次都在核对处报错。
func TestDispatcherRecoversInterruptedInvalidWrite(t *testing.T) {
	journal, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := taskCtx(durable.WithJournal(durable.WithExecutionKey(context.Background(), "run"), &crashResultSave{Store: journal}))
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(tstools.WriteTool(newSpace(t))))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
	require.NoError(t, err)

	req := tools.ToolRequest{Name: constants.ToolWorkspaceWrite, Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{"class": "note", "key": "/结论", "body": "先核对库存"}}}
	_, err = d.Invoke(ctx, req)
	require.ErrorContains(t, err, "crash")
	out, err := d.Invoke(ctx, req)
	require.NoError(t, err)
	require.Contains(t, msgOf(t, out), "/结论")
}

// lostStore 让前 left 次提交以 err 失败，模拟运行锁失效。
type lostStore struct {
	*durable.FileStore
	err  error
	left *int
}

type lostScope struct {
	durable.Store
	p lostStore
}

func (s lostStore) Scope(name string) durable.Store { return lostScope{s.FileStore.Scope(name), s} }

func (s lostScope) SaveAll(ctx context.Context, writes ...durable.Write) error {
	if *s.p.left > 0 {
		*s.p.left--
		return s.p.err
	}
	return s.Store.SaveAll(ctx, writes...)
}

// 锁失效时本进程已无权继续，写成拒绝结果会被日志固定下来，接手的进程恢复后条目永远缺失。
func TestLostFencingIsNotRejection(t *testing.T) {
	for name, lost := range map[string]error{"租约丢失": durable.ErrLeaseLost, "作用域已删除": durable.ErrScopeRemoved} {
		t.Run(name, func(t *testing.T) {
			journal, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			fs, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			left := 1
			sp, err := taskspace.New(lostStore{fs, lost, &left}, taskspace.Config{})
			require.NoError(t, err)
			ctx := taskCtx(durable.WithJournal(durable.WithExecutionKey(context.Background(), "run"), journal))
			reg := tools.NewRegistry()
			require.NoError(t, reg.Register(tstools.WriteTool(sp)))
			d, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
			require.NoError(t, err)

			req := tools.ToolRequest{Name: constants.ToolWorkspaceWrite, Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{"class": "note", "key": "结论", "body": "先核对库存"}}}
			_, err = d.Invoke(ctx, req)
			require.ErrorIs(t, err, lost)
			_, err = d.Invoke(ctx, req)
			require.NoError(t, err)
			_, err = sp.Read(ctx, taskspace.ClassNote, "结论")
			require.NoError(t, err)
		})
	}
}
