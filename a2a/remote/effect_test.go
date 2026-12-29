package remote

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// 宿主只允许重试结果已知的失败：响应丢失或对端 5xx 不得重发，对端明确拒绝仍可重试。
func TestRetryFailedOnlyForKnownFailures(t *testing.T) {
	reject := func(code int) func(http.ResponseWriter, any) {
		return func(w http.ResponseWriter, id any) {
			data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": "拒绝"}})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(data)
		}
	}
	lost := func(http.ResponseWriter, any) { panic(http.ErrAbortHandler) }
	for _, tc := range []struct {
		name  string
		opts  []Option
		reply func(http.ResponseWriter, any)
		kind  string
		sent  int32
	}{
		{"响应丢失", nil, lost, "effect_unknown", 1},
		{"持久输入响应丢失", []Option{WithDurableInput("v1")}, lost, "effect_unknown", 1},
		{"网关错误", nil, func(w http.ResponseWriter, _ any) { w.WriteHeader(http.StatusBadGateway) }, "effect_unknown", 1},
		{"对端内部错误", nil, reject(-32603), "effect_unknown", 1},
		{"取消任务响应丢失", nil, lost, "effect_unknown", 1},
		{"参数被拒绝", nil, reject(-32602), "execution", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent atomic.Int32
			var server *httptest.Server
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/.well-known/agent-card.json" {
					data, _ := json.Marshal(&a2a.AgentCard{Name: "remote", SupportedInterfaces: []*a2a.AgentInterface{a2a.NewAgentInterface(server.URL+"/rpc", a2a.TransportProtocolJSONRPC)}})
					_, _ = w.Write(data)
					return
				}
				var rpc struct {
					ID     any    `json:"id"`
					Method string `json:"method"`
				}
				body, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(body, &rpc)
				if rpc.Method == "GetTask" { // 取消前的归属查询
					data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": &a2a.Task{
						ID: "退款任务-1", ContextID: derivedID("goagent-ctx-", "refund", "s1"), Status: a2a.TaskStatus{State: a2a.TaskStateWorking},
					}})
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(data)
					return
				}
				sent.Add(1)
				tc.reply(w, rpc.ID)
			}))
			t.Cleanup(server.Close)
			client, err := Connect(t.Context(), server.URL, server.Client())
			require.NoError(t, err)
			t.Cleanup(func() { _ = client.Destroy() })
			tool, err := Tool(client, "refund", "退款服务", tc.opts...)
			require.NoError(t, err)
			reg := tools.NewRegistry()
			require.NoError(t, reg.Register(tool))
			d, err := tools.NewDispatcher(reg, tools.DispatchConfig{MetadataOverrides: map[string]tools.MetadataOverride{
				"refund": {Danger: interfaces.DangerMedium, UntrustedOutput: true, DurablePolicy: &tools.DurablePolicyOverride{MaxAttempts: 2, RetryFailed: true}},
			}})
			require.NoError(t, err)
			store, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			ctx := tools.WithSessionID(durable.WithJournal(durable.WithExecutionKey(t.Context(), "p"), store), "s1")
			args := map[string]any{"action": "send", "input": "退款 100 元"}
			if tc.name == "取消任务响应丢失" {
				args = map[string]any{"action": "cancel", "task_id": "退款任务-1"}
			}
			req := tools.ToolRequest{Name: "refund", Input: &interfaces.ToolInput{CallID: "c1", Args: args}}
			_, err = d.Invoke(ctx, req)
			require.Error(t, err)
			record, inspectErr := durable.InspectOperation(ctx, "tool/c1")
			require.NoError(t, inspectErr)
			require.Equal(t, tc.kind, record.FailureKind)
			_, err = d.Invoke(ctx, req)
			require.Error(t, err)
			require.Equal(t, tc.sent, sent.Load(), "对端收到次数")
			if tc.kind == "effect_unknown" {
				out, err := d.Invoke(tools.WithReconciliation(ctx, tools.Reconciliation{Resolution: "applied", Operations: []durable.OperationRef{{ParentKey: "p", ID: "tool/c1"}}}), req)
				require.NoError(t, err, "宿主核对后可以定案")
				require.True(t, out.Success)
				require.Equal(t, tc.sent, sent.Load())
			}
		})
	}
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
	require.NoError(t, callFailure(ctx, nil))
	cancel()
	require.Equal(t, io.EOF, callFailure(ctx, io.EOF), "ctx 结束由 durable.Do 记为中断")
}
