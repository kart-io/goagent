package main

import (
	"bytes"
	"context"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/multiagent"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/workflow"
)

// lockedWriter 让示例写入与测试读取共用一把锁，超时分支读取输出时不触发 -race。
type lockedWriter struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *lockedWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// demoOutput 是模型回复固定时各场景的完整输出；只看完成标记发现不了评审、合并或审批的结果错误。
const demoOutput = `  [triage] refund
  [refund] 已登记退款
  [triage] logistics
  [logistics] 已催促承运商
  [triage] FINISH
S1 完成
  [write] 退款已处理。
  [review] REJECT 缺少到账时间
  [write] 退款已处理，预计 3 个工作日到账。
  [review] PASS
S2 完成
  [kb] 七天无理由退货
  [order] A1 已签收
  [shipping] 签收于 11-01
  [answer] 可在 11-08 前申请退货
S3 完成
  等待审核：{"amount_cents":80000,"order_id":"A1","reason":"金额超过 500 元"}
  [triage] refund
  [refund] 已退款，回执 receipt-refund-A1，审核人 finance:li
  [triage] FINISH
S5 完成
  [supervisor] 已为您退回重复扣款，并请按指引重置密码
S7 完成
  [triage] 退款（原因：重复扣款）
  [human] 已转人工，交接上下文含 1 轮记录
S9 完成
  [extract] 订单 A1，退款
  [write] 退款已处理。
  [review] REJECT 缺少到账时间
  [write] 退款已处理，3 个工作日到账。
  [review] PASS
  [compliance] 合规
组合流程 完成
`

// 示例离线运行：每个场景的结果都应与固定输出一致。不能只依赖 ctx 超时，图会等节点关闭流，不响应取消的节点会让调用挂住。
func TestMultiAgentPatternsDemo(t *testing.T) {
	out := &lockedWriter{}
	done := make(chan error, 1)
	go func() { done <- run(context.Background(), out) }()
	select {
	case err := <-done:
		require.NoError(t, err, out.String())
	case <-time.After(30 * time.Second):
		t.Fatalf("示例未在 30 秒内结束：\n%s", out.String())
	}
	require.Equal(t, demoOutput, out.String())
}

// refundRun 用给定提议执行一次退款成员的持久运行；resume 用同一次运行提交审核输入。
type refundRun struct {
	ctx context.Context
	run *workflow.DurableGraph[conversation]
	id  string
}

func newRefundRun(t *testing.T, book *refundBook, id, proposal string) *refundRun {
	t.Helper()
	k := &kit{dir: t.TempDir()}
	store, err := durable.NewFileStore(k.dir)
	require.NoError(t, err)
	agent, err := k.agent(mocks.NewScriptedClient(reply("提议", proposal)), "refund")
	require.NoError(t, err)
	g, err := multiagent.Sequential(workflow.Config{}, book.member(agent))
	require.NoError(t, err)
	d, err := g.CompileDurable(t.Context(), workflow.DurableConfig{Store: store, Version: "v1"})
	require.NoError(t, err)
	ctx, err := budgetFor(t.Context(), id, store)
	require.NoError(t, err)
	return &refundRun{ctx: ctx, run: d, id: id}
}

func (r *refundRun) start() (*workflow.GraphSnapshot[conversation], error) {
	return r.run.Run(r.ctx, r.id, conversation{Input: "申请退款"}, "")
}

func (r *refundRun) resume(key, input string) (*workflow.GraphSnapshot[conversation], error) {
	return r.run.Resume(r.ctx, r.id, workflow.ResumeRequest{Key: key, Input: json.RawMessage(input)})
}

func newRefundBook() *refundBook {
	return &refundBook{requests: map[string]refundRequest{}, receipts: map[string]string{}}
}

// 同一申请 ID 换了金额不是同一意图：无论首单是否已退款，登记都应拒绝，不能沿用旧判定或旧回执。
func TestRefundRejectsSecondProposalWithDifferentAmount(t *testing.T) {
	for name, executed := range map[string]bool{"首单已退款": true, "首单已登记未退款": false} {
		t.Run(name, func(t *testing.T) {
			book := newRefundBook()
			_, err := newRefundRun(t, book, "工单-1", `{"order_id":"A1","amount_cents":1000}`).start()
			require.NoError(t, err)
			if !executed {
				clear(book.receipts)
			}
			before := maps.Clone(book.receipts)

			snap, err := newRefundRun(t, book, "工单-2", `{"order_id":"A1","amount_cents":80000}`).start()

			require.ErrorContains(t, err, "已按 1000 分登记")
			require.Empty(t, snap.State.Turns)
			require.Equal(t, before, book.receipts)
		})
	}
}

// 相同金额是同一意图，重复提交返回已有回执。
func TestRefundRepeatsSameProposal(t *testing.T) {
	book := newRefundBook()
	for _, id := range []string{"工单-1", "工单-2"} {
		snap, err := newRefundRun(t, book, id, `{"order_id":"A1","amount_cents":1000}`).start()
		require.NoError(t, err)
		require.Equal(t, "已退款，回执 receipt-refund-A1，审核人 rule:auto", snap.State.Turns[0].Output)
	}
}

func TestRefundRejectsInvalidProposal(t *testing.T) {
	for _, proposal := range []string{`{}`, `{"order_id":"A1"}`, `{"order_id":"A1","amount_cents":0}`, `{"order_id":"A1","amount_cents":-80000}`, `{"amount_cents":1000}`} {
		t.Run(proposal, func(t *testing.T) {
			book := newRefundBook()
			_, err := newRefundRun(t, book, "工单-1", proposal).start()
			require.ErrorContains(t, err, "退款提议需要订单号和大于 0 的金额")
			require.Empty(t, book.requests)
			require.Empty(t, book.receipts)
		})
	}
}

// 无效的审核输入应被拒绝并保持等待，随后的有效输入仍能续跑。
func TestRefundReviewInputValidation(t *testing.T) {
	for _, input := range []string{`{}`, `null`, `{"approved":null}`, `{"approver":"finance:li","aproved":true}`, `{"approved":true}`, `{"approved":false,"备注":"多余字段"}`} {
		t.Run(input, func(t *testing.T) {
			book := newRefundBook()
			run := newRefundRun(t, book, "工单-1", `{"order_id":"A1","amount_cents":80000}`)
			snap, err := run.start()
			require.ErrorIs(t, err, durable.ErrApprovalRequired)
			key := snap.Interrupts[0].Key

			_, err = run.resume(key, input)
			require.ErrorContains(t, err, "审核输入需要 approved，批准时需要 approver")
			require.Empty(t, book.receipts)

			snap, err = run.resume(key, `{"approved":false,"reason":"timeout"}`)
			require.NoError(t, err)
			require.Equal(t, "审核超时，按拒绝处理", snap.State.Turns[0].Output)
		})
	}
}
