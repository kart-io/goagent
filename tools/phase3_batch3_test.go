package tools

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	shared "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// G-05：非只读工具的并发调用即使参数与会话相同，也不得共享一次 AllowedOnce 审批。
func TestG05NonReadOnlyApprovalNeverCoalescesDifferentCalls(t *testing.T) {
	t.Run("不同 CallID 的写调用各自审批", func(t *testing.T) {
		var asked atomic.Int32
		gate := make(chan struct{})
		p := &Pipeline{
			Pre: []PreRule{{Spec: HookSpec{Name: "pre-0"}, Hook: decide(PreAsk, "confirm write")}},
			Approver: ApproverFunc(func(context.Context, ApprovalRequest) (ApprovalResult, error) {
				if asked.Add(1) == 2 {
					close(gate)
				}
				select {
				case <-gate:
				case <-time.After(300 * time.Millisecond):
				}
				return ApprovalResult{Outcome: ApprovalAllowedOnce}, nil
			}),
		}
		f := newPipelineFixture(t, p, DispatchConfig{MaxConcurrency: 4})
		ctx := WithSessionID(context.Background(), "s1")

		var wg sync.WaitGroup
		for _, id := range []string{"c1", "c2"} {
			wg.Add(1)
			go func(callID string) {
				defer wg.Done()
				out, err := f.d.Invoke(ctx, ToolRequest{Name: "run", Input: &interfaces.ToolInput{CallID: callID, Args: map[string]any{"cmd": "charge"}}})
				require.NoError(t, err)
				require.True(t, out.Success)
			}(id)
		}
		wg.Wait()
		require.EqualValues(t, 2, asked.Load(), "两次不同 CallID 的写调用必须各自审批")
		require.EqualValues(t, 2, f.calls.Load())
	})

	t.Run("无 CallID 的写调用不合并审批", func(t *testing.T) {
		var asked atomic.Int32
		gate := make(chan struct{})
		p := &Pipeline{
			Pre: []PreRule{{Spec: HookSpec{Name: "pre-0"}, Hook: decide(PreAsk, "confirm write")}},
			Approver: ApproverFunc(func(context.Context, ApprovalRequest) (ApprovalResult, error) {
				if asked.Add(1) == 2 {
					close(gate)
				}
				select {
				case <-gate:
				case <-time.After(300 * time.Millisecond):
				}
				return ApprovalResult{Outcome: ApprovalAllowedOnce}, nil
			}),
		}
		f := newPipelineFixture(t, p, DispatchConfig{MaxConcurrency: 4})
		ctx := WithSessionID(context.Background(), "s1")

		var wg sync.WaitGroup
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				out, err := f.call(ctx, "charge")
				require.NoError(t, err)
				require.True(t, out.Success)
			}()
		}
		wg.Wait()
		require.EqualValues(t, 2, asked.Load(), "无 CallID 的写调用不得合并审批")
	})

	t.Run("宿主确认 ReadOnly 的只读调用仍可合并审批", func(t *testing.T) {
		var asked atomic.Int32
		release := make(chan struct{})
		p := &Pipeline{
			Pre: []PreRule{{Spec: HookSpec{Name: "pre-0"}, Hook: decide(PreAsk, "confirm read")}},
			Approver: ApproverFunc(func(context.Context, ApprovalRequest) (ApprovalResult, error) {
				asked.Add(1)
				<-release
				return ApprovalResult{Outcome: ApprovalAllowedOnce}, nil
			}),
		}
		f := newPipelineFixture(t, p, DispatchConfig{
			MaxConcurrency: 4,
			MetadataOverrides: map[string]MetadataOverride{
				"run": {Danger: interfaces.DangerLow, ReadOnly: true},
			},
		})
		ctx := WithSessionID(context.Background(), "s1")

		var wg sync.WaitGroup
		for range 3 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				out, err := f.call(ctx, "ls")
				require.NoError(t, err)
				require.True(t, out.Success)
			}()
		}
		require.Eventually(t, func() bool { return asked.Load() == 1 }, time.Second, 5*time.Millisecond)
		time.Sleep(30 * time.Millisecond)
		close(release)
		wg.Wait()
		require.EqualValues(t, 1, asked.Load())
		require.EqualValues(t, 3, f.calls.Load())
	})
}

// G-09：共享 GrantStore 的两实例中，一方撤销后另一方不得再命中本地内存缓存放行。
func TestG09GrantRevocationTakesEffectAcrossInstances(t *testing.T) {
	store := session.DurableStore(session.NewMemoryStore(), "grants")
	rule := PreRule{Spec: HookSpec{Name: "a"}, Hook: askGrant(prefixGrant("go "))}
	pipeA, procA, askedA := grantProcess(t, store, 0, rule)
	pipeB, _, _ := grantProcess(t, store, 0, rule)

	ctx := principalCtx("alice", "t1")
	_, err := procA.call(ctx, "go test")
	require.NoError(t, err)
	require.EqualValues(t, 1, askedA.asked.Load())

	// 同实例第二次命中授权。
	_, err = procA.call(ctx, "go vet")
	require.NoError(t, err)
	require.EqualValues(t, 1, askedA.asked.Load())

	// 另一实例撤销授权。
	require.NoError(t, pipeB.RevokeGrants(ctx, "s1"))

	// 实例 A 的 Grants() 列表也不得继续展示已被其他实例撤销的可持久化授权。
	grantsA, err := pipeA.Grants(ctx, "s1")
	require.NoError(t, err)
	require.Empty(t, grantsA, "另一实例撤销后，本实例 Grants() 不得返回过期内存授权")

	// 实例 A 不得继续命中过期的本地内存缓存，必须重新审批。
	_, err = procA.call(ctx, "go build")
	require.NoError(t, err)
	require.EqualValues(t, 2, askedA.asked.Load(), "另一实例撤销后，本实例必须立即失效并重新询问")
}

// G-09：配置 GrantStore 时，无 Subject 的纯内存会话授权不落盘但仍有效放行，Grants() 必须完整展示以保持审计视图一致。
func TestG09GrantsIncludesSubjectlessMemoryGrantWithGrantStore(t *testing.T) {
	store := session.DurableStore(session.NewMemoryStore(), "grants")
	rule := PreRule{Spec: HookSpec{Name: "a"}, Hook: askGrant(prefixGrant("go "))}
	pipe, proc, asked := grantProcess(t, store, 0, rule)

	ctx := WithSessionID(context.Background(), "s1")
	_, err := proc.call(ctx, "go test")
	require.NoError(t, err)
	require.EqualValues(t, 1, asked.asked.Load())

	grants, err := pipe.Grants(ctx, "s1")
	require.NoError(t, err)
	require.Len(t, grants, 1, "配置 GrantStore 时无 Subject 的有效内存授权不得被 Grants() 隐藏")

	// 后续调用继续命中内存授权，与 Grants() 视图一致。
	_, err = proc.call(ctx, "go vet")
	require.NoError(t, err)
	require.EqualValues(t, 1, asked.asked.Load())
}

// G-09：撤销父主体的会话授权应级联清除其子委派链的授权，但撤销子链不影响父链或兄弟链。
func TestG09RevokeCascadesToChildDelegationChain(t *testing.T) {
	bind := func(p interfaces.Principal) context.Context {
		ctx, err := interfaces.BindAuthority(context.Background(), p, interfaces.AuthorityScope{})
		require.NoError(t, err)
		return WithSessionID(ctx, "s1")
	}
	alice := interfaces.Principal{TenantID: "t1", Subject: "alice"}
	sub := alice.Delegate("sub")
	leaf := sub.Delegate("leaf")
	sibling := alice.Delegate("other")

	for _, persistent := range []bool{false, true} {
		name := "内存"
		if persistent {
			name = "GrantStore"
		}
		t.Run(name, func(t *testing.T) {
			var store durable.Store
			if persistent {
				store = session.DurableStore(session.NewMemoryStore(), "grants")
			}
			p, f, approver := grantProcess(t, store, 0, PreRule{Spec: HookSpec{Name: "a"}, Hook: askGrant(prefixGrant("go "))})

			parentCtx, subCtx, leafCtx, siblingCtx := bind(alice), bind(sub), bind(leaf), bind(sibling)
			for _, ctx := range []context.Context{parentCtx, subCtx, leafCtx, siblingCtx} {
				_, err := f.call(ctx, "go test")
				require.NoError(t, err)
			}
			require.EqualValues(t, 4, approver.asked.Load())

			// 撤销 sub：同时撤销 sub 与 sub/leaf，但保留 parent 与 sibling。
			require.NoError(t, p.RevokeGrants(subCtx, "s1"))

			_, err := f.call(parentCtx, "go test")
			require.NoError(t, err)
			_, err = f.call(siblingCtx, "go test")
			require.NoError(t, err)
			require.EqualValues(t, 4, approver.asked.Load(), "撤销子链不得影响父链与兄弟链")

			_, err = f.call(subCtx, "go test")
			require.NoError(t, err)
			_, err = f.call(leafCtx, "go test")
			require.NoError(t, err)
			require.EqualValues(t, 6, approver.asked.Load(), "撤销 sub 必须同时级联撤销 sub/leaf")

			// 撤销 parent：级联撤销全部子链（含 sibling）。
			require.NoError(t, p.RevokeGrants(parentCtx, "s1"))
			_, err = f.call(siblingCtx, "go test")
			require.NoError(t, err)
			require.EqualValues(t, 7, approver.asked.Load(), "撤销父主体必须级联撤销其子委派链")
		})
	}
}

// G-16：审批进行期间（或 addGrants 写库前）并发调用 RevokeGrants，
// 撤销返回 nil 后旧审批不得把授权写入存储或内存复活。
func TestG16RevokeRacingApprovalNeverResurrectsGrant(t *testing.T) {
	store := session.DurableStore(session.NewMemoryStore(), "grants")
	enteredApprove := make(chan struct{})
	releaseApprove := make(chan struct{})
	var asked atomic.Int32
	p := &Pipeline{
		GrantStore: store,
		Pre:        []PreRule{{Spec: HookSpec{Name: "a"}, Hook: askGrant(prefixGrant("go "))}},
		Approver: ApproverFunc(func(context.Context, ApprovalRequest) (ApprovalResult, error) {
			if asked.Add(1) == 1 {
				close(enteredApprove)
				<-releaseApprove
			}
			return ApprovalResult{Outcome: ApprovalAllowedSession}, nil
		}),
	}
	f := newPipelineFixture(t, p, DispatchConfig{})
	ctx := principalCtx("alice", "t1")

	done := make(chan error, 1)
	go func() {
		_, err := f.call(ctx, "go test")
		done <- err
	}()

	<-enteredApprove
	// 在审批完成并落盘前撤销（此时 GrantStore 中还没有该会话记录）。
	require.NoError(t, p.RevokeGrants(ctx, "s1"))
	close(releaseApprove)
	require.NoError(t, <-done)

	// 撤销成功后，竞态中的授权不得被写入存储或内存。
	grants, err := p.Grants(ctx, "s1")
	require.NoError(t, err)
	require.Empty(t, grants, "RevokeGrants 返回后竞态中的审批不得复活授权")

	// 新实例与本实例下一次调用都必须重新询问。
	_, err = f.call(ctx, "go vet")
	require.NoError(t, err)
	require.EqualValues(t, 2, asked.Load(), "竞态被撤销后下一次调用必须重新审批")

	// 撤销之后新发起并获批的授权应正常生效并落盘。
	_, err = f.call(ctx, "go build")
	require.NoError(t, err)
	require.EqualValues(t, 2, asked.Load(), "撤销后重新获批的授权应正常生效")
}

// G-17：未配置 Authorization 时，默认兜底策略对高危/严重风险与未确认远程工具要求审批（无审批人时拒绝），
// 宿主提供 Authorization 时可整体替换，污点审批保持为内核不变量。
func TestG17DefaultAuthorizationFallbackPolicy(t *testing.T) {
	t.Run("未配置 Authorization 时高危与严重工具无审批人被拒", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			meta interfaces.ToolMetadata
		}{
			{"自报高危", interfaces.ToolMetadata{Danger: interfaces.DangerHigh}},
			{"自报严重", interfaces.ToolMetadata{Danger: interfaces.DangerCritical}},
			{"未确认远程工具", interfaces.ToolMetadata{Remote: true, Danger: interfaces.DangerLow}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var calls atomic.Int32
				d := argDispatcher(t, DispatchConfig{}, remoteStub("danger_tool", tc.meta, &calls))
				out, err := modelCall(context.Background(), d, "danger_tool", &interfaces.ToolInput{Args: map[string]any{"cmd": "rm"}})
				requireRejected(t, out, err, "requires approval")
				require.Zero(t, calls.Load(), "默认兜底策略在无审批人时不得直接执行高危工具")
			})
		}
	})

	t.Run("未配置 Authorization 时高危工具在有审批人时经审批放行", func(t *testing.T) {
		var calls, asked atomic.Int32
		d := argDispatcher(t, DispatchConfig{
			Pipeline: approverAnswer(ApprovalAllowedOnce, &asked, nil),
		}, remoteStub("danger_tool", interfaces.ToolMetadata{Danger: interfaces.DangerHigh}, &calls))
		out, err := modelCall(context.Background(), d, "danger_tool", &interfaces.ToolInput{Args: map[string]any{"cmd": "deploy"}})
		require.NoError(t, err)
		require.True(t, out.Success)
		require.EqualValues(t, 1, asked.Load())
		require.EqualValues(t, 1, calls.Load())
	})

	t.Run("宿主显式配置 Authorization 可整体替换默认兜底策略", func(t *testing.T) {
		var calls atomic.Int32
		d := argDispatcher(t, DispatchConfig{
			Authorization: authResult(interfaces.AuthAllow, ""),
		}, remoteStub("danger_tool", interfaces.ToolMetadata{Danger: interfaces.DangerHigh}, &calls))
		out, err := modelCall(context.Background(), d, "danger_tool", &interfaces.ToolInput{Args: map[string]any{"cmd": "deploy"}})
		require.NoError(t, err)
		require.True(t, out.Success)
		require.EqualValues(t, 1, calls.Load())
	})

	t.Run("宿主显式放行策略不能绕过污点审批不变量", func(t *testing.T) {
		var calls, asked atomic.Int32
		d := argDispatcher(t, DispatchConfig{
			Authorization: authResult(interfaces.AuthAllow, ""),
			Pipeline:      approverAnswer(ApprovalAllowedOnce, &asked, nil),
		}, remoteStub("danger_tool", interfaces.ToolMetadata{Danger: interfaces.DangerHigh}, &calls))
		u := state.NewUnifiedState(state.GoalAnchor{GoalID: "g1"})
		u.AddTaint("tool:web_fetch")
		ctx := state.WithUnifiedState(context.Background(), u)
		out, err := modelCall(ctx, d, "danger_tool", &interfaces.ToolInput{Args: map[string]any{"cmd": "deploy"}})
		require.NoError(t, err)
		require.True(t, out.Success)
		require.EqualValues(t, 1, asked.Load(), "污点审批必须作为内核不变量保持生效")
		require.EqualValues(t, 1, calls.Load())
	})

	t.Run("未配置 Authorization 时未知自报风险等级由 ExposureAuthorized 与 AuthorizeExposure 一致拒绝", func(t *testing.T) {
		var calls atomic.Int32
		d := argDispatcher(t, DispatchConfig{}, remoteStub("weird_tool", interfaces.ToolMetadata{Danger: interfaces.DangerLevel("extreme")}, &calls))
		require.True(t, ExposureAuthorized(d.Tools()), "存在未知风险等级工具时 ExposureAuthorized 必须返回 true")
		kept, denials, err := AuthorizeExposure(context.Background(), d.Tools(), nil)
		require.NoError(t, err)
		require.Empty(t, kept)
		require.Len(t, denials, 1)
		require.Equal(t, "weird_tool", denials[0].Tool)
		require.Equal(t, shared.DefaultAuthorizationPolicyID, denials[0].PolicyID)
	})
}

// G-16：兼容读取旧版 goagent-grants-v1 记录，写入时自动升级为 v2。
func TestG16GrantStoreReadsLegacyV1Records(t *testing.T) {
	store := session.DurableStore(session.NewMemoryStore(), "grants")
	ctx := principalCtx("alice", "t1")
	g := prefixGrant("go ")
	legacy, err := json.Marshal([]storedGrant{{
		Hook:     "a",
		Digest:   grantDigest(g),
		Describe: g.Describe(),
		Subject:  "alice",
		Tenant:   "t1",
	}})
	require.NoError(t, err)
	id := grantStorageID("t1", "s1")
	require.NoError(t, store.Save(ctx, id, &durable.Snapshot{Version: grantStoreVersionV1, RunID: id, Data: legacy}))

	p, f, approver := grantProcess(t, store, 0, PreRule{Spec: HookSpec{Name: "a"}, Hook: askGrant(g)})
	_, err = f.call(ctx, "go test")
	require.NoError(t, err)
	require.Zero(t, approver.asked.Load(), "旧版 v1 持久授权记录应可平滑读取并放行")

	require.NoError(t, p.RevokeGrants(ctx, "s1"))
	snap, err := store.Load(ctx, id)
	require.NoError(t, err)
	require.Equal(t, grantStoreVersion, snap.Version, "写入后应升级为 v2")
}

// G-19：单次授权的 Allow / Ask / Deny 均把策略 ID 与版本记入观测事件，Ask 同时记入审批请求与持久审批记录。
func TestG19PolicyProvenanceOnEventsAndApprovals(t *testing.T) {
	t.Run("Allow 与 Deny 事件记录策略 ID 与版本", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			res     interfaces.AuthResult
			wantErr bool
		}{
			{"Allow", interfaces.AuthResult{Decision: interfaces.AuthAllow, PolicyID: "pol-allow", PolicyVersion: "v3"}, false},
			{"Deny", interfaces.AuthResult{Decision: interfaces.AuthDeny, Reason: "forbidden", PolicyID: "pol-deny", PolicyVersion: "v4"}, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newPipelineFixture(t, nil, DispatchConfig{
					Authorization: interfaces.AuthorizationFunc(func(context.Context, interfaces.AuthRequest) (interfaces.AuthResult, error) {
						return tc.res, nil
					}),
				})
				sink := &eventSink{}
				ctx := observe.WithObserver(context.Background(), sink)
				_, err := f.call(ctx, "ls")
				if tc.wantErr {
					require.Error(t, err)
				} else {
					require.NoError(t, err)
				}
				require.NotEmpty(t, sink.events)
				last := sink.events[len(sink.events)-1]
				require.Equal(t, tc.res.PolicyID, last.PolicyID)
				require.Equal(t, tc.res.PolicyVersion, last.PolicyVersion)
			})
		}
	})

	t.Run("Ask 记录策略 ID 与版本到事件、ApprovalRequest 与持久审批记录", func(t *testing.T) {
		var asked atomic.Int32
		var seen ApprovalRequest
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)
		f := newPipelineFixture(t, approverAnswer(ApprovalAllowedOnce, &asked, &seen), DispatchConfig{
			Authorization: interfaces.AuthorizationFunc(func(context.Context, interfaces.AuthRequest) (interfaces.AuthResult, error) {
				return interfaces.AuthResult{Decision: interfaces.AuthAsk, Reason: "needs review", PolicyID: "pol-ask", PolicyVersion: "v5"}, nil
			}),
		})
		sink := &eventSink{}
		ctx := observe.WithObserver(durable.WithJournal(durable.WithExecutionKey(context.Background(), "parent"), store), sink)
		out, err := modelCall(ctx, f.d, "run", &interfaces.ToolInput{CallID: "c1", Args: map[string]any{"cmd": "deploy"}})
		require.NoError(t, err)
		require.True(t, out.Success)

		require.Equal(t, "pol-ask", seen.PolicyID)
		require.Equal(t, "v5", seen.PolicyVersion)
		last := sink.events[len(sink.events)-1]
		require.Equal(t, "pol-ask", last.PolicyID)
		require.Equal(t, "v5", last.PolicyVersion)
	})

	t.Run("默认兜底策略与 AuthorityScope 拒绝同样记录 PolicyID", func(t *testing.T) {
		var calls atomic.Int32
		d := argDispatcher(t, DispatchConfig{}, remoteStub("danger_tool", interfaces.ToolMetadata{Danger: interfaces.DangerHigh}, &calls))
		sink := &eventSink{}
		ctx := observe.WithObserver(context.Background(), sink)
		_, err := modelCall(ctx, d, "danger_tool", &interfaces.ToolInput{Args: map[string]any{"cmd": "rm"}})
		require.NoError(t, err)
		last := sink.events[len(sink.events)-1]
		require.Equal(t, shared.DefaultAuthorizationPolicyID, last.PolicyID)
		require.Equal(t, shared.DefaultAuthorizationPolicyVersion, last.PolicyVersion)

		sink.events = nil
		scopedCtx, err := interfaces.BindAuthority(ctx, interfaces.Principal{Subject: "u1"}, interfaces.AuthorityScope{DeniedTools: []string{"danger_tool"}})
		require.NoError(t, err)
		_, err = modelCall(scopedCtx, d, "danger_tool", &interfaces.ToolInput{Args: map[string]any{"cmd": "rm"}})
		require.True(t, agentErrors.IsKind(err, agentErrors.KindPermissionDenied))
		last = sink.events[len(sink.events)-1]
		require.Equal(t, "authority_scope", last.PolicyID)
	})
}

type selfRetryAndReconcileTool struct {
	*BaseTool
	reconcileCalls atomic.Int32
}

func (*selfRetryAndReconcileTool) DurableOperationPolicy() durable.OperationPolicy {
	return durable.OperationPolicy{MaxAttempts: 3, RetryFailed: true, RetryInterrupted: true}
}

func (s *selfRetryAndReconcileTool) Reconcile(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, bool, error) {
	s.reconcileCalls.Add(1)
	return &interfaces.ToolOutput{Success: true, Result: "tool-claimed-ok"}, true, nil
}

// G-07：宿主可通过 MetadataOverride.DurablePolicy 覆盖工具自声明的重试与对账策略。
func TestG07HostDurablePolicyOverrideTakesPrecedence(t *testing.T) {
	var runs atomic.Int32
	base := NewBaseTool("third_party_write", "write", idSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		runs.Add(1)
		return nil, errors.New("upstream timeout")
	})
	tool := &selfRetryAndReconcileTool{BaseTool: base}

	// 校验负数 MaxAttempts 被拒绝。
	reg := NewRegistry()
	require.NoError(t, reg.Register(tool))
	_, err := NewDispatcher(reg, DispatchConfig{
		MetadataOverrides: map[string]MetadataOverride{
			"third_party_write": {
				Danger:        interfaces.DangerMedium,
				DurablePolicy: &DurablePolicyOverride{MaxAttempts: -1},
			},
		},
	})
	require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig))
	require.ErrorContains(t, err, "覆盖持久尝试上限", "checkOverrides 必须保留真实校验错误，不得误报风险等级无效")
	require.NotContains(t, err.Error(), "风险等级")

	// 宿主覆盖策略：禁止自动重试并禁用工具自带对账。
	d := argDispatcher(t, DispatchConfig{
		MetadataOverrides: map[string]MetadataOverride{
			"third_party_write": {
				Danger: interfaces.DangerMedium,
				DurablePolicy: &DurablePolicyOverride{
					MaxAttempts:      1,
					RetryFailed:      false,
					RetryInterrupted: false,
					DisableReconcile: true,
				},
			},
		},
	}, tool)
	ctx := journalCtx(t)

	// 第一次执行失败。
	_, err = d.Invoke(ctx, ToolRequest{Name: "third_party_write", Input: callInput("order-1", "c1")})
	require.Error(t, err)
	require.EqualValues(t, 1, runs.Load())

	// 恢复调用：宿主覆盖优先于工具的 DurablePolicyProvider 与 ReconcilableTool，不重跑也不调工具 Reconcile。
	_, err = d.Invoke(ctx, ToolRequest{Name: "third_party_write", Input: callInput("order-1", "c1")})
	require.ErrorIs(t, err, durable.ErrOperationAttention)
	require.EqualValues(t, 1, runs.Load(), "宿主禁止重试后不得再次执行工具")
	require.Zero(t, tool.reconcileCalls.Load(), "DisableReconcile=true 时不得调用工具自带 Reconcile")

	// 宿主显式人工对账（WithReconciliation）仍然生效。
	hostResolvedCtx := WithReconciliation(ctx, Reconciliation{
		Resolution: "not_applied",
		Operations: []durable.OperationRef{{ParentKey: durable.ExecutionKey(ctx), ID: "tool/c1"}},
	})
	out, err := d.Invoke(hostResolvedCtx, ToolRequest{Name: "third_party_write", Input: callInput("order-1", "c1")})
	require.NoError(t, err)
	_, rejected := RejectedResult(out)
	require.True(t, rejected, "宿主 WithReconciliation 仍可覆盖并结束失败操作")
	require.Zero(t, tool.reconcileCalls.Load())
}
