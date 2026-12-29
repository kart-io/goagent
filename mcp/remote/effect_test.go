package remote

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// lossyServer 启动一个付款服务；drop 返回 true 的 tools/call 请求照常执行，但响应丢失。
func lossyServer(t *testing.T, handler mcp.ToolHandler, drop func() bool) (context.Context, *mcp.ClientSession) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	srv := mcp.NewServer(&mcp.Implementation{Name: "付款", Version: "1"}, nil)
	srv.AddTool(&mcp.Tool{Name: "pay", InputSchema: map[string]any{"type": "object"}}, handler)
	inner := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		rec := httptest.NewRecorder()
		inner.ServeHTTP(rec, r)
		if strings.Contains(string(body), `"tools/call"`) && drop() {
			panic(http.ErrAbortHandler)
		}
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}))
	t.Cleanup(h.Close)
	s, err := Connect(ctx, &mcp.StreamableClientTransport{Endpoint: h.URL})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return ctx, s
}

// 宿主只允许重试结果已知的失败：响应丢失不得重付，远端明确拒绝仍可重试。
func TestRetryFailedOnlyForKnownFailures(t *testing.T) {
	for _, tc := range []struct {
		name  string
		opts  []Option
		code  int64
		kind  string
		calls int32
	}{
		{"响应丢失", nil, 0, "effect_unknown", 1},
		{"持久输入响应丢失", []Option{WithDurableInput("v1")}, 0, "effect_unknown", 1},
		{"参数被拒绝", nil, jsonrpc.CodeInvalidParams, "execution", 2},
		{"远端内部错误", nil, jsonrpc.CodeInternalError, "effect_unknown", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			ctx, s := lossyServer(t, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				calls.Add(1)
				if tc.code != 0 {
					return nil, &jsonrpc.Error{Code: tc.code, Message: "拒绝"}
				}
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "已付款"}}}, nil
			}, func() bool { return tc.code == 0 && calls.Load() == 1 })
			got, err := Tools(ctx, s, tc.opts...)
			require.NoError(t, err)
			reg := tools.NewRegistry()
			require.NoError(t, reg.Register(got[0]))
			d, err := tools.NewDispatcher(reg, tools.DispatchConfig{MetadataOverrides: map[string]tools.MetadataOverride{
				"pay": {Danger: interfaces.DangerMedium, UntrustedOutput: true, DurablePolicy: &tools.DurablePolicyOverride{MaxAttempts: 2, RetryFailed: true}},
			}})
			require.NoError(t, err)
			store, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			ctx = durable.WithJournal(durable.WithExecutionKey(ctx, "p"), store)
			req := tools.ToolRequest{Name: "pay", Input: &interfaces.ToolInput{CallID: "c", Args: map[string]any{}}}
			_, err = d.Invoke(ctx, req)
			require.Error(t, err)
			record, inspectErr := durable.InspectOperation(ctx, "tool/c")
			require.NoError(t, inspectErr)
			require.Equal(t, tc.kind, record.FailureKind)
			_, err = d.Invoke(ctx, req)
			require.Error(t, err)
			require.Equal(t, tc.calls, calls.Load(), "远端执行次数")
			if tc.kind == "effect_unknown" {
				out, err := d.Invoke(tools.WithReconciliation(ctx, tools.Reconciliation{Resolution: "applied", Operations: []durable.OperationRef{{ParentKey: "p", ID: "tool/c"}}}), req)
				require.NoError(t, err, "宿主核对后可以定案")
				require.True(t, out.Success)
				require.Equal(t, tc.calls, calls.Load())
			}
		})
	}
}

// 续接已送达但响应丢失时不再交还旧检查点，宿主按 README 的用法也不会重复付款。
func TestContinueUnknownOutcomeDropsCheckpoint(t *testing.T) {
	var paid atomic.Int32
	ctx, s := lossyServer(t, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if req.Params.RequestState == "" {
			return &mcp.CallToolResult{RequestState: "s", InputRequests: mcp.InputRequestMap{"answer": &mcp.ElicitParams{Mode: "form", Message: "请确认付款", RequestedSchema: map[string]any{"type": "object", "properties": map[string]any{}}}}}, nil
		}
		paid.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "已付款"}}}, nil
	}, func() bool { return paid.Load() == 1 })
	got, err := Tools(ctx, s, WithInputHandler(func(context.Context, *InputRequiredError) (mcp.InputResponseMap, error) { return inputAnswer(), nil }, 2))
	require.NoError(t, err)
	_, err = got[0].Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{}})
	require.ErrorIs(t, err, durable.ErrEffectUnknown)
	var pending *InputRequiredError
	require.NotErrorAs(t, err, &pending)
	require.EqualValues(t, 1, paid.Load())
}

func TestCallFailureKeepsDefiniteFailures(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())
	_, refused := http.Get("http://" + addr)
	require.Error(t, refused)
	require.NotErrorIs(t, callFailure(ctx, refused), durable.ErrEffectUnknown, "连接未建立")
	require.ErrorIs(t, callFailure(ctx, io.EOF), durable.ErrEffectUnknown)
	cancel()
	require.Equal(t, io.EOF, callFailure(ctx, io.EOF), "ctx 结束由 durable.Do 记为中断")
}

// 远端的输入请求含 null 时 SDK 解码会 panic；裸工具与续接都应得到结果未知的错误。
func TestMalformedInputRequestReturnsError(t *testing.T) {
	ctx, s, _ := rawServer(t, `{"content":[],"resultType":"input_required","requestState":"s","inputRequests":{"审批":null}}`)
	got, err := Tools(ctx, s)
	require.NoError(t, err)
	_, err = got[0].Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{}})
	require.ErrorIs(t, err, durable.ErrEffectUnknown)
	pending := &InputRequiredError{Name: "pay", Arguments: json.RawMessage(`{}`), RequestState: "s"}
	_, err = pending.Continue(ctx, s, nil)
	require.ErrorIs(t, err, durable.ErrEffectUnknown)
}

// nil 参数按空对象发送，续接同样如此；null 会被按规范校验的服务端拒绝。
func TestNilArgsSentAsObject(t *testing.T) {
	ctx, s, bodies := rawServer(t, `{"content":[],"resultType":"input_required","requestState":"s","inputRequests":{}}`)
	got, err := Tools(ctx, s)
	require.NoError(t, err)
	_, err = got[0].Invoke(ctx, &interfaces.ToolInput{})
	var pending *InputRequiredError
	require.ErrorAs(t, err, &pending)
	_, err = pending.Continue(ctx, s, nil)
	require.ErrorAs(t, err, &pending)
	restored := &InputRequiredError{Name: "pay", Arguments: json.RawMessage(`null`), RequestState: "s"}
	_, err = restored.Continue(ctx, s, nil)
	require.ErrorAs(t, err, &pending)
	calls := bodies()
	require.Len(t, calls, 3)
	for _, body := range calls {
		require.Contains(t, body, `"arguments":{}`)
	}
}

// 错误说明不在文本块中时，依次取内嵌资源文本与 structuredContent。
func TestErrorDetailOutsideText(t *testing.T) {
	for name, tc := range map[string]struct{ result, want string }{
		"结构化内容": {`{"content":[],"structuredContent":{"code":"余额不足"},"isError":true}`, `{"code":"余额不足"}`},
		"内嵌资源":  {`{"content":[{"type":"resource","resource":{"uri":"error://1","text":"账户已冻结"}}],"structuredContent":{"code":1},"isError":true}`, "账户已冻结"},
		"文本优先":  {`{"content":[{"type":"text","text":"卡号无效"}],"structuredContent":{"code":1},"isError":true}`, "卡号无效"},
		"没有说明":  {`{"content":[],"isError":true}`, "no error message"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, s, _ := rawServer(t, tc.result)
			got, err := Tools(ctx, s)
			require.NoError(t, err)
			_, err = got[0].Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{}})
			require.EqualError(t, err, "MCP tool pay: "+tc.want)
		})
	}
	long := errorText(&mcp.CallToolResult{StructuredContent: map[string]any{"说明": strings.Repeat("错", maxErrorDetailBytes)}})
	require.LessOrEqual(t, len(long), maxErrorDetailBytes+len("..."))
	require.True(t, utf8.ValidString(long))
}

// rawServer 对 tools/call 固定返回 result，不经 SDK 服务端校验；第三个返回值给出收到的 tools/call 请求体。
func rawServer(t *testing.T, result string) (context.Context, *mcp.ClientSession, func() []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	rec := &bodyRecorder{}
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &m)
		if len(m.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		out := `"error":{"code":-32601,"message":"不支持"}`
		switch m.Method {
		case "initialize":
			out = `"result":{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"付款","version":"1"}}`
		case "tools/list":
			out = `"result":{"tools":[{"name":"pay","inputSchema":{"type":"object"}}]}`
		case "tools/call":
			out = `"result":` + result
		}
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,%s}`, m.ID, out)
	}))
	t.Cleanup(h.Close)
	s, err := Connect(ctx, &mcp.StreamableClientTransport{Endpoint: h.URL, HTTPClient: &http.Client{Transport: rec}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return ctx, s, func() []string {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		return slices.DeleteFunc(slices.Clone(rec.bodies), func(b string) bool { return !strings.Contains(b, `"tools/call"`) })
	}
}
