package tools

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/core/state"
	"github.com/kart-io/goagent/interfaces"
)

// failingSaveStore 让指定存储 ID 的第 failAt 次 Save 失败，模拟进程在该写入点崩溃。
type failingSaveStore struct {
	durable.Store
	id     string
	failAt int
	mu     sync.Mutex
	saves  int
}

func (s *failingSaveStore) Save(ctx context.Context, id string, snap *durable.Snapshot) error {
	if id == s.id {
		s.mu.Lock()
		s.saves++
		n := s.saves
		s.mu.Unlock()
		if n == s.failAt {
			return errors.New("crash before write")
		}
	}
	return s.Store.Save(ctx, id, snap)
}

type approvalCounter struct {
	asked  atomic.Int32
	answer ApprovalResult
}

func (c *approvalCounter) Approve(context.Context, ApprovalRequest) (ApprovalResult, error) {
	c.asked.Add(1)
	return c.answer, nil
}

func approvalJournalCtx(t *testing.T, store durable.Store) context.Context {
	t.Helper()
	if store == nil {
		var err error
		store, err = durable.NewFileStore(t.TempDir())
		require.NoError(t, err)
	}
	return durable.WithJournal(durable.WithExecutionKey(WithSessionID(context.Background(), "s1"), "run"), store)
}

func runCall(callID, cmd string) ToolRequest {
	return ToolRequest{Name: "run", Input: &interfaces.ToolInput{CallID: callID, Args: map[string]any{"cmd": cmd}}}
}

// 审批记录先于工具 intent 落盘：在“审批已写、intent 未写”与“intent 已写、结果未写”两处崩溃后恢复，都不再询问审批人。
func TestApprovalSurvivesCrash(t *testing.T) {
	toolID := durable.OperationStorageID(durable.ChildKey("run", "tool/c1"))
	for _, tc := range []struct {
		name   string
		failAt int
		runs   int32
	}{
		{"审批已写、intent 未写", 1, 1},
		{"intent 已写、结果未写", 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			ctx := approvalJournalCtx(t, &failingSaveStore{Store: base, id: toolID, failAt: tc.failAt})
			approver := &approvalCounter{answer: ApprovalResult{Outcome: ApprovalAllowedOnce}}
			f := newPipelineFixture(t, &Pipeline{Pre: []PreRule{{Spec: HookSpec{Name: "ask"}, Hook: decide(PreAsk, "")}}, Approver: approver}, DispatchConfig{
				MetadataOverrides: map[string]MetadataOverride{"run": {Danger: interfaces.DangerLow, ReadOnly: true}},
			})

			_, err = f.d.Invoke(ctx, runCall("c1", "ls"))
			require.Error(t, err)
			out, err := f.d.Invoke(ctx, runCall("c1", "ls"))
			require.NoError(t, err)
			require.Equal(t, "ran ls", out.Result)
			require.EqualValues(t, 1, approver.asked.Load(), "恢复后不得再次询问")
			require.Equal(t, tc.runs, f.calls.Load())

			// 审批只绑定 c1：新的调用 c2 即使参数相同也要重新询问。
			_, err = f.d.Invoke(ctx, runCall("c2", "ls"))
			require.NoError(t, err)
			require.EqualValues(t, 2, approver.asked.Load())
		})
	}
}

// 并发重放同一 CallID：审批只询问一次，工具只执行一次。
func TestApprovalConcurrentReplayAsksOnce(t *testing.T) {
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run"), mustFileStore(t))
	var asked atomic.Int32
	approver := ApproverFunc(func(context.Context, ApprovalRequest) (ApprovalResult, error) {
		asked.Add(1)
		time.Sleep(5 * time.Millisecond)
		return ApprovalResult{Outcome: ApprovalAllowedOnce}, nil
	})
	f := newPipelineFixture(t, &Pipeline{Pre: []PreRule{{Spec: HookSpec{Name: "ask"}, Hook: decide(PreAsk, "")}}, Approver: approver}, DispatchConfig{})
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Go(func() { _, errs[i] = f.d.Invoke(ctx, runCall("c1", "ls")) })
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	require.EqualValues(t, 1, asked.Load())
	require.EqualValues(t, 1, f.calls.Load())
}

func mustFileStore(t *testing.T) durable.Store {
	t.Helper()
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	return store
}

// 只有人的明确答复入日志：“无人可答”或超时被拒后、拒绝结果落盘前崩溃，恢复时重新询问而不是回放。
func TestApprovalWithoutAnswerIsNotJournaled(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answer  func(ctx context.Context) ApprovalResult
		timeout time.Duration
		message string
	}{
		{"无人可答", func(context.Context) ApprovalResult { return ApprovalResult{Outcome: ApprovalUnavailable} }, 0, "no approver is available"},
		{"超时", func(ctx context.Context) ApprovalResult {
			<-ctx.Done()
			return ApprovalResult{Outcome: ApprovalAllowedOnce}
		}, 10 * time.Millisecond, "not approved in time"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			toolID := durable.OperationStorageID(durable.ChildKey("run", "tool/c1"))
			ctx := approvalJournalCtx(t, &failingSaveStore{Store: mustFileStore(t), id: toolID, failAt: 1})
			var asked atomic.Int32
			approver := ApproverFunc(func(ctx context.Context, _ ApprovalRequest) (ApprovalResult, error) {
				asked.Add(1)
				return tc.answer(ctx), nil
			})
			f := newPipelineFixture(t, &Pipeline{Pre: []PreRule{{Spec: HookSpec{Name: "ask"}, Hook: decide(PreAsk, "")}}, Approver: approver, ApprovalTimeout: tc.timeout}, DispatchConfig{})
			_, err := f.d.Invoke(ctx, runCall("c1", "ls"))
			require.Error(t, err)
			out, err := f.d.Invoke(ctx, runCall("c1", "ls"))
			requireRejected(t, out, err, tc.message)
			require.EqualValues(t, 2, asked.Load())
			require.Zero(t, f.calls.Load())
		})
	}
}

// approvalSaveFailStore 让审批操作记录的第 2 次写入（结束状态）失败。
type approvalSaveFailStore struct {
	durable.Store
	saves atomic.Int32
}

func (s *approvalSaveFailStore) Save(ctx context.Context, id string, snap *durable.Snapshot) error {
	if strings.Contains(string(snap.Data), `"id":"approval/`) && s.saves.Add(1) == 2 {
		return errors.New("approval record not saved")
	}
	return s.Store.Save(ctx, id, snap)
}

// 无人可答时若审批记录写入失败，调用按存储错误失败，不把写入错误吞成“无人可答”的拒绝。
func TestApprovalSignalKeepsStoreError(t *testing.T) {
	store := &approvalSaveFailStore{Store: mustFileStore(t)}
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run"), store)
	approver := ApproverFunc(func(context.Context, ApprovalRequest) (ApprovalResult, error) {
		return ApprovalResult{Outcome: ApprovalUnavailable}, nil
	})
	f := newPipelineFixture(t, &Pipeline{Pre: []PreRule{{Spec: HookSpec{Name: "ask"}, Hook: decide(PreAsk, "")}}, Approver: approver}, DispatchConfig{})
	_, err := f.d.Invoke(ctx, runCall("c1", "ls"))
	require.ErrorContains(t, err, "approval record not saved")
	require.EqualValues(t, 2, store.saves.Load())
	require.Zero(t, f.calls.Load())
}

// 审批人返回与内部信号同 Code 的错误时按错误处理，不被当成“无人可答”。
func TestApproverErrorIsNotMistakenForSignal(t *testing.T) {
	approver := ApproverFunc(func(context.Context, ApprovalRequest) (ApprovalResult, error) {
		return ApprovalResult{}, durable.ErrApprovalRequired
	})
	f := newPipelineFixture(t, &Pipeline{Pre: []PreRule{{Spec: HookSpec{Name: "ask"}, Hook: decide(PreAsk, "")}}, Approver: approver}, DispatchConfig{})
	_, err := f.d.Invoke(approvalJournalCtx(t, nil), runCall("c1", "ls"))
	require.ErrorIs(t, err, durable.ErrApprovalRequired)
	require.Zero(t, f.calls.Load())
}

// 审批意图变化（主体、租户、提出 Ask 的钩子）时恢复的调用重新询问；意图不变时回放答复。
func TestApprovalIntentChangeAsksAgain(t *testing.T) {
	ask := PreRule{Spec: HookSpec{Name: "ask"}, Hook: decide(PreAsk, "")}
	extra := PreRule{Spec: HookSpec{Name: "extra"}, Hook: decide(PreAsk, "")}
	for _, tc := range []struct {
		name        string
		second      context.Context
		secondRules []PreRule
		wantAsked   int32
	}{
		{"意图不变回放", principalCtx("alice", "t1"), []PreRule{ask}, 1},
		{"主体变化", principalCtx("bob", "t1"), []PreRule{ask}, 2},
		{"租户变化", principalCtx("alice", "t2"), []PreRule{ask}, 2},
		{"钩子集合变化", principalCtx("alice", "t1"), []PreRule{ask, extra}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			toolID := durable.OperationStorageID(durable.ChildKey("run", "tool/c1"))
			store := &failingSaveStore{Store: mustFileStore(t), id: toolID, failAt: 1}
			journal := func(ctx context.Context) context.Context {
				return durable.WithJournal(durable.WithExecutionKey(ctx, "run"), store)
			}
			approver := &approvalCounter{answer: ApprovalResult{Outcome: ApprovalAllowedOnce}}
			f := newPipelineFixture(t, &Pipeline{Pre: []PreRule{ask}, Approver: approver}, DispatchConfig{})
			_, err := f.d.Invoke(journal(principalCtx("alice", "t1")), runCall("c1", "ls"))
			require.Error(t, err)

			f = newPipelineFixture(t, &Pipeline{Pre: tc.secondRules, Approver: approver}, DispatchConfig{})
			out, err := f.d.Invoke(journal(tc.second), runCall("c1", "ls"))
			require.NoError(t, err)
			require.Equal(t, "ran ls", out.Result)
			require.Equal(t, tc.wantAsked, approver.asked.Load())
		})
	}
}

// 绑定单元换了版本（另一次调用产出的订单号）时重新询问，版本不变时回放答复。
func TestApprovalPinnedCellChangeAsksAgain(t *testing.T) {
	newer := orderCellAt("create_order", time.Time{})
	newer.Provenance.Version, newer.Provenance.CallID = 2, "c9"
	for _, tc := range []struct {
		name      string
		cell      state.StateCell
		wantAsked int32
	}{
		{"单元不变回放", orderCellAt("create_order", time.Time{}), 1},
		{"单元版本变化", newer, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			toolID := durable.OperationStorageID(durable.ChildKey("run", "tool/p1"))
			ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run"), &failingSaveStore{Store: mustFileStore(t), id: toolID, failAt: 1})
			approver := &approvalCounter{answer: ApprovalResult{Outcome: ApprovalAllowedOnce}}
			var created int
			var paid []string
			d := orderTools(t, DispatchConfig{Pipeline: &Pipeline{Pre: []PreRule{{Spec: HookSpec{Name: "ask"}, Hook: decide(PreAsk, "")}}, Approver: approver}}, interfaces.ToolMetadata{}, &created, &paid)
			pay := func(cell state.StateCell) error {
				ms := state.NewMechanicalState()
				require.NoError(t, ms.SetCell(cell))
				_, err := d.Invoke(state.WithMechanicalState(ctx, ms), ToolRequest{Name: "pay_order", Input: &interfaces.ToolInput{CallID: "p1", Args: map[string]any{"amount": 5}}})
				return err
			}
			require.Error(t, pay(orderCellAt("create_order", time.Time{})))
			require.NoError(t, pay(tc.cell))
			require.Equal(t, []string{"ord-remembered"}, paid)
			require.Equal(t, tc.wantAsked, approver.asked.Load())
		})
	}
}

// 审批人可以调 durable.Await 异步等待答复：首次调用返回等待错误，宿主带答复续跑后执行工具，之后回放不再询问。
func TestApproverAwaitsInput(t *testing.T) {
	ctx := approvalJournalCtx(t, nil)
	var asked atomic.Int32
	approver := ApproverFunc(func(ctx context.Context, req ApprovalRequest) (ApprovalResult, error) {
		asked.Add(1)
		raw, err := durable.Await(ctx, durable.WaitToken[json.RawMessage]("approval"), json.RawMessage(`{"tool":"run"}`), nil)
		if err != nil {
			return ApprovalResult{}, err
		}
		var answer string
		if err := json.Unmarshal(raw, &answer); err != nil {
			return ApprovalResult{}, err
		}
		if answer == "allow" {
			return ApprovalResult{Outcome: ApprovalAllowedOnce}, nil
		}
		return ApprovalResult{Outcome: ApprovalRejected, Feedback: answer}, nil
	})
	// ApprovalTimeout 只约束同步等待，不影响异步等待与续跑。
	f := newPipelineFixture(t, &Pipeline{Pre: []PreRule{{Spec: HookSpec{Name: "ask"}, Hook: decide(PreAsk, "")}}, Approver: approver, ApprovalTimeout: time.Minute}, DispatchConfig{})

	_, err := f.d.Invoke(ctx, runCall("c1", "ls"))
	waits := durable.Waits(err)
	require.Len(t, waits, 1, "%v", err)
	require.Zero(t, f.calls.Load())
	key := waits[0].Path[len(waits[0].Path)-1].Key

	resumed := durable.WithResume(ctx, key, `"allow"`)
	out, err := f.d.Invoke(resumed, runCall("c1", "ls"))
	require.NoError(t, err)
	require.Equal(t, "ran ls", out.Result)
	out, err = f.d.Invoke(ctx, runCall("c1", "ls"))
	require.NoError(t, err)
	require.Equal(t, "ran ls", out.Result)
	require.EqualValues(t, 1, f.calls.Load())
	require.EqualValues(t, 2, asked.Load(), "续跑重新进入审批人，之后回放不再询问")
}

// 同一会话中同参的两个调用并发等待异步审批时，跟随者不共享发起者的续跑路径，各自得到自己的等待。
// synctest 保证发起者的审批人在跟随者阻塞于合并等待之后才返回，确定走到跟随者分支。
func TestConcurrentAsyncApprovalsWaitSeparately(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := approvalJournalCtx(t, session.DurableStore(session.NewMemoryStore(), "journal"))
		started := make(chan struct{})
		var asked atomic.Int32
		approver := ApproverFunc(func(ctx context.Context, req ApprovalRequest) (ApprovalResult, error) {
			if asked.Add(1) == 1 {
				close(started)
				time.Sleep(time.Second)
			}
			_, err := durable.Await(ctx, durable.WaitToken[json.RawMessage]("approval"), json.RawMessage(`{}`), nil)
			return ApprovalResult{}, err
		})
		f := newPipelineFixture(t, &Pipeline{Pre: []PreRule{{Spec: HookSpec{Name: "ask"}, Hook: decide(PreAsk, "")}}, Approver: approver}, DispatchConfig{})
		var wg sync.WaitGroup
		keys := make([]string, 2)
		for i, id := range []string{"c1", "c2"} {
			if i == 1 {
				<-started
			}
			wg.Go(func() {
				_, err := f.d.Invoke(ctx, runCall(id, "ls"))
				waits := durable.Waits(err)
				if len(waits) == 1 {
					keys[i] = waits[0].Path[len(waits[0].Path)-1].Key
				}
			})
		}
		wg.Wait()
		require.NotEmpty(t, keys[0])
		require.NotEmpty(t, keys[1])
		require.NotEqual(t, keys[0], keys[1])
		require.EqualValues(t, 2, asked.Load(), "跟随者在发起者进入等待后自己发起询问")
	})
}

// grantProcess 模拟一个进程：新的 Pipeline 与 Dispatcher，共用 GrantStore。
func grantProcess(t *testing.T, store durable.Store, ttl time.Duration, rules ...PreRule) (*Pipeline, *pipelineFixture, *approvalCounter) {
	t.Helper()
	approver := &approvalCounter{answer: ApprovalResult{Outcome: ApprovalAllowedSession}}
	p := &Pipeline{Pre: rules, Approver: approver, GrantStore: store, GrantTTL: ttl}
	return p, newPipelineFixture(t, p, DispatchConfig{}), approver
}

func askGrant(g SessionGrant) PreHook {
	return func(context.Context, *Call) (PreDecision, error) {
		return PreDecision{Kind: PreAsk, Grant: g}, nil
	}
}

func principalCtx(subject, tenant string) context.Context {
	ctx, err := interfaces.BindAuthority(WithSessionID(context.Background(), "s1"), interfaces.Principal{Subject: subject, TenantID: tenant}, interfaces.AuthorityScope{})
	if err != nil {
		panic(err)
	}
	return ctx
}

// 持久化的会话授权按 HookSpec.Name 记录：调整钩子顺序后，恢复的授权仍只匹配原钩子。
func TestPersistedGrantFollowsHookName(t *testing.T) {
	store := session.DurableStore(session.NewMemoryStore(), "grants")
	ctx := principalCtx("alice", "t1")
	_, f, approver := grantProcess(t, store, 0,
		PreRule{Spec: HookSpec{Name: "a"}, Hook: askGrant(prefixGrant("go "))},
		PreRule{Spec: HookSpec{Name: "b"}, Hook: decide(PreAllow, "")})
	_, err := f.call(ctx, "go test")
	require.NoError(t, err)
	require.EqualValues(t, 1, approver.asked.Load())

	// 新进程把 b 排到第一位并让它提出同样的 Grant：按下标匹配会误用 a 的授权，按名称则必须询问。
	_, f, approver = grantProcess(t, store, 0,
		PreRule{Spec: HookSpec{Name: "b"}, Hook: askGrant(prefixGrant("go "))},
		PreRule{Spec: HookSpec{Name: "a"}, Hook: decide(PreAllow, "")})
	_, err = f.call(ctx, "go test")
	require.NoError(t, err)
	require.EqualValues(t, 1, approver.asked.Load())

	// 再换一个进程，a 排在后面且提出同样的 Grant：恢复的授权放行，不再询问。
	p, f, approver := grantProcess(t, store, 0,
		PreRule{Spec: HookSpec{Name: "c"}, Hook: decide(PreAllow, "")},
		PreRule{Spec: HookSpec{Name: "a"}, Hook: askGrant(prefixGrant("go "))})
	_, err = f.call(ctx, "go test")
	require.NoError(t, err)
	require.Zero(t, approver.asked.Load())
	grants, err := p.Grants(ctx, "s1")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"run commands starting with go ", "run commands starting with go "}, grants, "a 与 b 各一条")
}

type funcGrant struct{ F func() }

func (funcGrant) Describe() string     { return "func grant" }
func (funcGrant) Matches(c *Call) bool { return true }

type emptyGrant struct{}

func (emptyGrant) Describe() string     { return "empty grant" }
func (emptyGrant) Matches(c *Call) bool { return true }

// 授权只在 Grant 摘要、钩子名、主体都一致且未过期时跨进程生效；不能持久化的情形只留内存。
func TestPersistedGrantMatching(t *testing.T) {
	for _, tc := range []struct {
		name      string
		first     context.Context
		second    context.Context
		grant     SessionGrant
		nextGrant SessionGrant
		revoke    bool
		wait      time.Duration
		reask     bool
	}{
		{"同主体同 Grant 放行", principalCtx("alice", "t1"), principalCtx("alice", "t1"), prefixGrant("go "), prefixGrant("go "), false, 0, false},
		{"缺少主体不持久化", WithSessionID(context.Background(), "s1"), WithSessionID(context.Background(), "s1"), prefixGrant("go "), prefixGrant("go "), false, 0, true},
		{"主体不同重审", principalCtx("alice", "t1"), principalCtx("bob", "t1"), prefixGrant("go "), prefixGrant("go "), false, 0, true},
		{"租户不同重审", principalCtx("alice", "t1"), principalCtx("alice", "t2"), prefixGrant("go "), prefixGrant("go "), false, 0, true},
		{"钩子提出的 Grant 变化重审", principalCtx("alice", "t1"), principalCtx("alice", "t1"), prefixGrant("go "), prefixGrant("g"), false, 0, true},
		{"吊销清空存储", principalCtx("alice", "t1"), principalCtx("alice", "t1"), prefixGrant("go "), prefixGrant("go "), true, 0, true},
		{"过期不匹配", principalCtx("alice", "t1"), principalCtx("alice", "t1"), prefixGrant("go "), prefixGrant("go "), false, 2 * time.Minute, true},
		{"无法序列化的 Grant 只留内存", principalCtx("alice", "t1"), principalCtx("alice", "t1"), funcGrant{F: func() {}}, funcGrant{F: func() {}}, false, 0, true},
		{"序列化为空对象的 Grant 只留内存", principalCtx("alice", "t1"), principalCtx("alice", "t1"), emptyGrant{}, emptyGrant{}, false, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store := session.DurableStore(session.NewMemoryStore(), "grants")
				p, f, approver := grantProcess(t, store, time.Minute, PreRule{Spec: HookSpec{Name: "a"}, Hook: askGrant(tc.grant)})
				_, err := f.call(tc.first, "go test")
				require.NoError(t, err)
				_, err = f.call(tc.first, "go vet")
				require.NoError(t, err)
				require.EqualValues(t, 1, approver.asked.Load(), "本进程内存授权照常生效")
				if tc.revoke {
					require.NoError(t, p.RevokeGrants(tc.first, "s1"))
					grants, err := p.Grants(tc.first, "s1")
					require.NoError(t, err)
					require.Empty(t, grants)
				}
				time.Sleep(tc.wait)

				_, f, approver = grantProcess(t, store, time.Minute, PreRule{Spec: HookSpec{Name: "a"}, Hook: askGrant(tc.nextGrant)})
				_, err = f.call(tc.second, "go test")
				require.NoError(t, err)
				want := int32(0)
				if tc.reask {
					want = 1
				}
				require.Equal(t, want, approver.asked.Load())
			})
		})
	}
}

// 回放“本会话允许”的审批不再登记授权：吊销后恢复同一调用照常放行，但不复活授权，下一次调用重新询问。
func TestReplayedSessionApprovalDoesNotReviveGrant(t *testing.T) {
	grants := session.DurableStore(session.NewMemoryStore(), "grants")
	toolID := durable.OperationStorageID(durable.ChildKey("run", "tool/c1"))
	ctx := durable.WithJournal(durable.WithExecutionKey(principalCtx("alice", "t1"), "run"), &failingSaveStore{Store: mustFileStore(t), id: toolID, failAt: 1})
	p, f, approver := grantProcess(t, grants, 0, PreRule{Spec: HookSpec{Name: "a"}, Hook: askGrant(prefixGrant("go "))})
	_, err := f.d.Invoke(ctx, runCall("c1", "go test"))
	require.Error(t, err)
	require.NoError(t, p.RevokeGrants(ctx, "s1"))

	out, err := f.d.Invoke(ctx, runCall("c1", "go test"))
	require.NoError(t, err)
	require.Equal(t, "ran go test", out.Result)
	require.EqualValues(t, 1, approver.asked.Load())
	listed, err := p.Grants(ctx, "s1")
	require.NoError(t, err)
	require.Empty(t, listed)
	_, err = f.d.Invoke(ctx, runCall("c2", "go vet"))
	require.NoError(t, err)
	require.EqualValues(t, 2, approver.asked.Load())
}

// 读不出的授权记录让调用失败（fail-closed），RevokeGrants 能覆盖它，之后照常询问。
func TestCorruptGrantRecordIsRevocable(t *testing.T) {
	for _, tc := range []struct {
		name string
		snap durable.Snapshot
	}{
		{"版本不符", durable.Snapshot{Version: "goagent-grants-v0", Data: []byte("[]")}},
		{"内容损坏", durable.Snapshot{Version: grantStoreVersion, Data: []byte(`{"hook":"a"}`)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := session.DurableStore(session.NewMemoryStore(), "grants")
			ctx := principalCtx("alice", "t1")
			tc.snap.RunID = grantStorageID("t1", "s1")
			require.NoError(t, store.Save(ctx, grantStorageID("t1", "s1"), &tc.snap))
			p, f, approver := grantProcess(t, store, 0, PreRule{Spec: HookSpec{Name: "a"}, Hook: askGrant(prefixGrant("go "))})
			_, err := f.call(ctx, "go test")
			require.Error(t, err)
			_, err = p.Grants(ctx, "s1")
			require.Error(t, err)

			require.NoError(t, p.RevokeGrants(ctx, "s1"))
			_, err = f.call(ctx, "go test")
			require.NoError(t, err)
			require.EqualValues(t, 1, approver.asked.Load())
			grants, err := p.Grants(ctx, "s1")
			require.NoError(t, err)
			require.Equal(t, []string{"run commands starting with go "}, grants)
		})
	}
}

type failingLoadStore struct{ durable.Store }

func (failingLoadStore) Load(context.Context, string) (*durable.Snapshot, error) {
	return nil, errors.New("store unavailable")
}

// 授权存储读写失败时调用失败：读取失败不询问，写入失败在询问之后，两者都不执行工具。
func TestGrantStoreFailureFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name      string
		store     func(durable.Store) durable.Store
		wantAsked int32
	}{
		{"读取失败", func(s durable.Store) durable.Store { return failingLoadStore{s} }, 0},
		{"写入失败", func(s durable.Store) durable.Store {
			return &failingSaveStore{Store: s, id: grantStorageID("t1", "s1"), failAt: 1}
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := tc.store(session.DurableStore(session.NewMemoryStore(), "grants"))
			_, f, approver := grantProcess(t, store, 0, PreRule{Spec: HookSpec{Name: "a"}, Hook: askGrant(prefixGrant("go "))})
			_, err := f.call(principalCtx("alice", "t1"), "go test")
			require.Error(t, err)
			require.Zero(t, f.calls.Load())
			require.Equal(t, tc.wantAsked, approver.asked.Load())
		})
	}
}

// addGrants 按（钩子名, 摘要, 主体）幂等，写入时清掉已过期条目。
func TestAddGrantsIdempotentAndPrunesExpired(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := principalCtx("alice", "t1")
		p := &Pipeline{GrantStore: session.DurableStore(session.NewMemoryStore(), "grants"), GrantTTL: time.Minute}
		asks := func(g SessionGrant) []hookAsk {
			return []hookAsk{{hook: "a", decision: PreDecision{Kind: PreAsk, Grant: g}}}
		}
		stored := func() []storedGrant {
			rec, err := p.loadGrantRecord(ctx, "t1", "s1")
			require.NoError(t, err)
			return rec.Grants
		}
		require.NoError(t, p.addGrants(ctx, "s1", asks(prefixGrant("go "))))
		require.NoError(t, p.addGrants(ctx, "s1", asks(prefixGrant("go "))))
		require.Len(t, stored(), 1)

		time.Sleep(2 * time.Minute)
		require.NoError(t, p.addGrants(ctx, "s1", asks(prefixGrant("ls"))))
		got := stored()
		require.Len(t, got, 1)
		require.Equal(t, "run commands starting with ls", got[0].Describe)
	})
}
