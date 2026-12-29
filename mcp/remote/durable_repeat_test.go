package remote

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
)

// payLog 记录远端实际收到的付款参数；reply 决定第 n 次（从 1 起）的结果，nil 表示成功。
type payLog struct {
	mu    sync.Mutex
	seen  []string
	reply func(n int) *mcp.CallToolResult
}

func (p *payLog) handle(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen = append(p.seen, string(req.Params.Arguments))
	if p.reply != nil {
		if r := p.reply(len(p.seen)); r != nil {
			return r, nil
		}
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "已付款 " + string(req.Params.Arguments)}}}, nil
}

func (p *payLog) calls() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.seen...)
}

func pay(ctx context.Context, tool interfaces.Tool, order string) (string, error) {
	out, err := tool.Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{"订单": order}})
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(out.Result)
	return string(raw), err
}

// inOperation 在一个可恢复的宿主操作中运行 body；每次调用相当于一次（重新）进入。
func inOperation(t *testing.T, ctx context.Context) func(body func(context.Context) error) error {
	t.Helper()
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx = durable.WithJournal(durable.WithExecutionKey(ctx, "付款流程"), store)
	return func(body func(context.Context) error) error {
		_, err := durable.Do(ctx, "批量付款", json.RawMessage(`{}`), durable.OperationPolicy{MaxAttempts: 5, Resumable: true, RetryFailed: true}, func(ctx context.Context) (json.RawMessage, error) {
			return json.RawMessage(`null`), body(ctx)
		})
		return err
	}
}

func payTool(t *testing.T, log *payLog, drop func() bool, opts ...Option) (context.Context, interfaces.Tool) {
	t.Helper()
	if drop == nil {
		drop = func() bool { return false }
	}
	ctx, s := lossyServer(t, log.handle, drop)
	adapted, err := Tools(ctx, s, append([]Option{WithDurableInput("v1")}, opts...)...)
	require.NoError(t, err)
	return ctx, adapted[0]
}

// mcp-03：同一操作内的多次直接调用各自发送，中断恢复后已完成的不重发。
func TestDurableInputRepeatedInvokesInOneOperation(t *testing.T) {
	log := &payLog{}
	ctx, tool := payTool(t, log, nil)
	run := inOperation(t, ctx)

	stop := errors.New("进程中断")
	body := func(last bool) func(context.Context) error {
		return func(ctx context.Context) error {
			for _, order := range []string{"甲", "甲", "乙"} {
				out, err := pay(ctx, tool, order)
				if err != nil {
					return err
				}
				require.Contains(t, out, order)
			}
			if !last {
				return stop
			}
			_, err := pay(ctx, tool, "甲")
			return err
		}
	}
	require.ErrorIs(t, run(body(false)), stop)
	require.Equal(t, []string{`{"订单":"甲"}`, `{"订单":"甲"}`, `{"订单":"乙"}`}, log.calls(), "同参的第二次调用也要真正付款")
	require.NoError(t, run(body(true)))
	require.Len(t, log.calls(), 4, "恢复时回放前三次，只发送新的一次")
}

// 结果未知后在同一操作内原样重试，仍命中原记录，不能换一个键重付。
func TestDurableInputRetryAfterUnknownOutcomeIsNotResent(t *testing.T) {
	log := &payLog{}
	dropped := false
	ctx, tool := payTool(t, log, func() bool { d := !dropped; dropped = true; return d })
	err := inOperation(t, ctx)(func(ctx context.Context) error {
		_, first := pay(ctx, tool, "甲")
		require.ErrorIs(t, first, durable.ErrEffectUnknown)
		_, second := pay(ctx, tool, "甲")
		require.ErrorIs(t, second, durable.ErrOperationAttention)
		return second
	})
	require.Error(t, err)
	require.Len(t, log.calls(), 1)
}

// 远端报告工具错误后：同参重试回放该错误，换参数则是新的调用，恢复后次序不变。
func TestDurableInputFallbackAfterRemoteError(t *testing.T) {
	for name, opts := range map[string][]Option{"返回错误": nil, "返回拒绝结果": {WithToolErrorsAsRejected()}} {
		t.Run(name, func(t *testing.T) {
			log := &payLog{reply: func(n int) *mcp.CallToolResult {
				if n == 1 {
					return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "余额不足"}}}
				}
				return nil
			}}
			ctx, tool := payTool(t, log, nil, opts...)
			run := inOperation(t, ctx)
			stop := errors.New("进程中断")
			body := func(ctx context.Context) error {
				for range 2 {
					out, err := tool.Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{"订单": "甲"}})
					require.True(t, err != nil || !out.Success)
				}
				if _, err := pay(ctx, tool, "乙"); err != nil {
					return err
				}
				return stop
			}
			require.ErrorIs(t, run(body), stop)
			require.ErrorIs(t, run(body), stop)
			require.Equal(t, []string{`{"订单":"甲"}`, `{"订单":"乙"}`}, log.calls())
		})
	}
}

// 恢复时参数变了：拒绝回放，之后的调用也不能越过这条未核对的记录去发送。
func TestDurableInputChangedArgumentsStayRefused(t *testing.T) {
	log := &payLog{}
	ctx, tool := payTool(t, log, nil)
	run := inOperation(t, ctx)
	stop := errors.New("进程中断")
	require.ErrorIs(t, run(func(ctx context.Context) error {
		_, err := pay(ctx, tool, "甲")
		require.NoError(t, err)
		return stop
	}), stop)
	require.ErrorIs(t, run(func(ctx context.Context) error {
		for _, order := range []string{"乙", "丙"} {
			_, err := pay(ctx, tool, order)
			require.ErrorIs(t, err, durable.ErrOperationIntentChanged)
		}
		out, err := pay(ctx, tool, "甲")
		require.NoError(t, err)
		require.Contains(t, out, "甲")
		return stop
	}), stop)
	require.Len(t, log.calls(), 1)
}

// 并发直接调用没有稳定次序，恢复时可能对调；同一操作内只允许一个在途调用。
func TestDurableInputRejectsConcurrentInvokes(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	log := &payLog{reply: func(int) *mcp.CallToolResult { close(entered); <-release; return nil }}
	ctx, tool := payTool(t, log, nil)
	require.NoError(t, inOperation(t, ctx)(func(ctx context.Context) error {
		done := make(chan error, 1)
		go func() { _, err := pay(ctx, tool, "甲"); done <- err }()
		<-entered
		_, err := pay(ctx, tool, "乙")
		require.ErrorContains(t, err, "并发")
		close(release)
		return <-done
	}))
	require.Len(t, log.calls(), 1)
}

// 操作内自行绑定不同执行键的并行分支各有自己的记录，不受同名在途调用限制。
func TestDurableInputBranchKeysCallIndependently(t *testing.T) {
	entered, release := make(chan struct{}, 2), make(chan struct{})
	ctx, s := lossyServer(t, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		entered <- struct{}{}
		<-release
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "已付款"}}}, nil
	}, func() bool { return false })
	adapted, err := Tools(ctx, s, WithDurableInput("v1"))
	require.NoError(t, err)
	require.NoError(t, inOperation(t, ctx)(func(ctx context.Context) error {
		done := make(chan error, 2)
		for _, branch := range []string{"分支一", "分支二"} {
			go func() {
				_, err := pay(durable.WithExecutionKey(ctx, durable.ChildKey(durable.ExecutionKey(ctx), branch)), adapted[0], branch)
				done <- err
			}()
		}
		for range 2 {
			select {
			case <-entered:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		close(release)
		return errors.Join(<-done, <-done)
	}))
}
