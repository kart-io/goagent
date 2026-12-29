package multiagent

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
)

func TestHandoffPacketRoundTripPreservesGoalAnchor(t *testing.T) {
	createdAt := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	anchor := state.GoalAnchor{
		GoalID:             "goal-42",
		Objective:          "process refund safely",
		NonGoals:           []string{"modify shipping address"},
		HardConstraints:    []string{"require human approval above 500"},
		AcceptanceCriteria: []string{"ledger receipt matches order"},
		CreatedAt:          createdAt,
	}
	pkt := HandoffPacket{
		HandoffID:        "h-1",
		Goal:             anchor,
		FromRole:         "triage",
		ToRole:           "refund",
		Artifacts:        []ArtifactRef{{ID: "a1", URI: "mem://order/1", Digest: "sha256:abc", MediaType: "application/json"}},
		Decisions:        []Decision{{What: "eligible", Why: "within 7 days", Evidence: []ArtifactRef{{ID: "a1"}}}},
		RejectedPaths:    []string{"auto-refund skipped"},
		OpenQuestions:    []string{"is shipping fee refundable?"},
		DelegatedScope:   interfaces.AuthorityScope{AllowedTools: []string{"refund_order"}, MaxRiskLevel: interfaces.DangerMedium},
		AcceptanceChecks: []string{"receipt_written"},
		NextRequired:     []string{"verify_receipt"},
		Visited:          []string{"triage"},
		MaxHops:          3,
		Status:           HandoffPending,
	}

	raw, err := json.Marshal(pkt)
	require.NoError(t, err)
	var decoded HandoffPacket
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, anchor, decoded.Goal)
	require.Equal(t, pkt.DelegatedScope, decoded.DelegatedScope)
	require.Equal(t, pkt.Decisions, decoded.Decisions)
	require.Equal(t, pkt.Visited, decoded.Visited)
}

func TestHandoffPacketFromLoopExhausted(t *testing.T) {
	goal := state.GoalAnchor{GoalID: "g1", Objective: "resolve ticket"}
	loopErr := &builder.LoopExhaustedError{
		Code:        agentErrors.KindRejected,
		Rounds:      3,
		Hook:        "loop-detect",
		Reason:      "repeated identical failure",
		LastFailure: "permission denied",
		Attempts: []builder.ToolAttempt{
			{Round: 1, Tool: "write", Args: `{"id":1}`, Code: agentErrors.KindRejected},
			{Round: 2, Tool: "write", Args: `{"id":1}`, Code: agentErrors.KindRejected},
		},
	}
	scope := interfaces.AuthorityScope{AllowedTools: []string{"escalate"}}
	pkt := HandoffPacketFromLoopExhausted("h-esc", "worker", "human", goal, loopErr, scope)
	require.Equal(t, HandoffEscalated, pkt.Status)
	require.Equal(t, goal, pkt.Goal)
	require.Equal(t, scope, pkt.DelegatedScope)
	require.Len(t, pkt.RejectedPaths, 2)
	require.Contains(t, pkt.RejectedPaths[0], "write")
	require.Equal(t, []string{"repeated identical failure", "permission denied"}, pkt.OpenQuestions)
}

func TestHandoffToolsIsolationNarrowingAndRevocation(t *testing.T) {
	parentPrincipal := interfaces.Principal{Subject: "alice", TenantID: "t1"}
	parentScope := interfaces.AuthorityScope{
		AllowedTools:   []string{"worker", "read", "write", "admin"},
		ResourceScopes: map[string]string{"tenant": "t1"},
		MaxRiskLevel:   interfaces.DangerHigh,
	}
	parentCtx, err := interfaces.BindAuthority(memoryBudget(t), parentPrincipal, parentScope)
	require.NoError(t, err)

	var (
		seenPrincipal interfaces.Principal
		seenScope     interfaces.AuthorityScope
		seenInput     HandoffPacket
		revoked       atomic.Int32
		envCleaned    atomic.Int32
		shouldFail    bool
	)
	type envKey struct{}
	member := Member{
		Name:        "worker",
		Description: "isolated worker",
		Version:     "v1",
		IsolationPolicy: IsolationPolicy{
			RoleScope: interfaces.AuthorityScope{
				AllowedTools: []string{"read", "write"},
				MaxRiskLevel: interfaces.DangerMedium,
			},
			RevokeGrants: func(context.Context) error {
				revoked.Add(1)
				return nil
			},
			IsolateEnv: func(ctx context.Context) (context.Context, func(context.Context) error, error) {
				return context.WithValue(ctx, envKey{}, "sandbox-1"), func(context.Context) error {
					envCleaned.Add(1)
					return nil
				}, nil
			},
		},
		Factory: func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
			return tools.OwnedRunnable[any, *builder.AgentOutput]{
				Runnable: core.NewRunnableFunc(func(ctx context.Context, in any) (*builder.AgentOutput, error) {
					seenPrincipal, _ = interfaces.PrincipalFrom(ctx)
					seenScope, _ = interfaces.AuthorityScopeFrom(ctx)
					require.Equal(t, "sandbox-1", ctx.Value(envKey{}))
					seenInput = in.(HandoffPacket)
					if shouldFail {
						return nil, errors.New("member failed")
					}
					return &builder.AgentOutput{Result: "done"}, nil
				}),
				Close: func(context.Context) error { return nil },
			}, nil
		},
	}

	toolList, err := HandoffTools(member)
	require.NoError(t, err)
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(toolList[0]))
	disp, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
	require.NoError(t, err)

	args := map[string]any{
		"handoff_id": "h-10",
		"goal": map[string]any{
			"goal_id":   "g-10",
			"objective": "inspect data",
		},
		"delegated_scope": map[string]any{
			"allowed_tools": []any{"read"},
		},
	}
	out, err := disp.Invoke(parentCtx, tools.ToolRequest{
		Name:  "worker",
		Input: &interfaces.ToolInput{CallID: "c1", Args: args},
	})
	require.NoError(t, err)
	require.True(t, out.Success)
	require.Equal(t, []string{"worker"}, seenPrincipal.DelegationChain)
	require.Equal(t, []string{"read"}, seenScope.AllowedTools)
	require.Equal(t, interfaces.DangerMedium, seenScope.MaxRiskLevel)
	require.Equal(t, "t1", seenScope.ResourceScopes["tenant"])
	require.Equal(t, "inspect data", seenInput.Goal.Objective)
	require.Equal(t, int32(1), revoked.Load())
	require.Equal(t, int32(1), envCleaned.Load())

	// On member failure, cleanup/revocation still runs and failure is disclosed structurally.
	shouldFail = true
	outFail, err := disp.Invoke(parentCtx, tools.ToolRequest{
		Name:  "worker",
		Input: &interfaces.ToolInput{CallID: "c2", Args: args},
	})
	require.NoError(t, err)
	resMap := outFail.Result.(map[string]any)
	require.Nil(t, resMap["output"])
	require.NotNil(t, resMap["failure"])
	require.Equal(t, int32(2), revoked.Load())
	require.Equal(t, int32(2), envCleaned.Load())
}

func TestHandoffToolsRejectsUnknownHandoffTarget(t *testing.T) {
	factory := func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
		return tools.OwnedRunnable[any, *builder.AgentOutput]{}, nil
	}
	tests := []struct {
		name    string
		members []Member
		want    []string
	}{
		{"拼错的目标", []Member{
			{Name: "triage", Description: "t", Version: "1", CanHandoffTo: []string{"revierwer"}, Factory: factory},
			{Name: "reviewer", Description: "r", Version: "1", Factory: factory},
		}, []string{`"triage"`, `"revierwer"`}},
		{"目标在后声明的成员也合法", []Member{
			{Name: "a", Description: "a", Version: "1", CanHandoffTo: []string{"b"}, Factory: factory},
			{Name: "b", Description: "b", Version: "1", CanHandoffTo: []string{"a"}, Factory: factory},
		}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := HandoffTools(tt.members...)
			if tt.want == nil {
				require.NoError(t, err)
				return
			}
			require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig), "%v", err)
			for _, w := range tt.want {
				require.ErrorContains(t, err, w)
			}
		})
	}
}

func TestHandoffPacketCloneIsIndependent(t *testing.T) {
	orig := HandoffPacket{
		Goal: state.GoalAnchor{
			Objective:          "o",
			NonGoals:           []string{"n"},
			HardConstraints:    []string{"h"},
			AcceptanceCriteria: []string{"a"},
		},
		Artifacts:        []ArtifactRef{{ID: "a1"}},
		Decisions:        []Decision{{What: "w", Evidence: []ArtifactRef{{ID: "e1"}}}},
		RejectedPaths:    []string{"r"},
		OpenQuestions:    []string{"q"},
		DelegatedScope:   interfaces.AuthorityScope{AllowedTools: []string{"read"}},
		AcceptanceChecks: []string{"c"},
		NextRequired:     []string{"n"},
		Visited:          []string{"v"},
	}
	clone := orig.Clone()
	require.Equal(t, orig, clone)

	clone.Goal.NonGoals[0] = "x"
	clone.Goal.HardConstraints[0] = "x"
	clone.Goal.AcceptanceCriteria[0] = "x"
	clone.Artifacts[0].ID = "x"
	clone.Decisions[0].Evidence[0].ID = "x"
	clone.RejectedPaths[0] = "x"
	clone.OpenQuestions[0] = "x"
	clone.DelegatedScope.AllowedTools[0] = "x"
	clone.AcceptanceChecks[0] = "x"
	clone.NextRequired[0] = "x"
	clone.Visited[0] = "x"

	require.Equal(t, "n", orig.Goal.NonGoals[0])
	require.Equal(t, "h", orig.Goal.HardConstraints[0])
	require.Equal(t, "a", orig.Goal.AcceptanceCriteria[0])
	require.Equal(t, "a1", orig.Artifacts[0].ID)
	require.Equal(t, "e1", orig.Decisions[0].Evidence[0].ID)
	require.Equal(t, "r", orig.RejectedPaths[0])
	require.Equal(t, "q", orig.OpenQuestions[0])
	require.Equal(t, "read", orig.DelegatedScope.AllowedTools[0])
	require.Equal(t, "c", orig.AcceptanceChecks[0])
	require.Equal(t, "n", orig.NextRequired[0])
	require.Equal(t, "v", orig.Visited[0])

	t.Run("零值包的克隆保持空切片为 nil", func(t *testing.T) {
		z := HandoffPacket{}.Clone()
		require.Nil(t, z.Decisions)
		require.Nil(t, z.Visited)
	})
}

func TestHandoffPacketFromLoopExhaustedBranches(t *testing.T) {
	goal := state.GoalAnchor{GoalID: "g", Objective: "obj"}
	tests := []struct {
		name       string
		err        *builder.LoopExhaustedError
		wantReason string
		wantQ      []string
		wantPaths  []string
	}{
		{"err 为 nil 时只保留目标并标记升级", nil, "", nil, nil},
		{
			"无 Reason 时用 LastFailure",
			&builder.LoopExhaustedError{Rounds: 2, LastFailure: "tool boom"},
			"tool boom",
			[]string{"tool boom"},
			nil,
		},
		{
			"Reason 与 LastFailure 都空时按轮数生成原因",
			&builder.LoopExhaustedError{Code: agentErrors.KindRateLimited, Rounds: 5},
			"loop exhausted after 5 rounds (rate_limited)",
			[]string{"loop exhausted after 5 rounds (rate_limited)"},
			nil,
		},
		{
			"停止原因与最后失败都保留",
			&builder.LoopExhaustedError{Reason: "重复失败", LastFailure: "库存接口超时"},
			"重复失败",
			[]string{"重复失败", "库存接口超时"},
			nil,
		},
		{
			"二者相同时不重复",
			&builder.LoopExhaustedError{Reason: "库存接口超时", LastFailure: "库存接口超时"},
			"库存接口超时",
			[]string{"库存接口超时"},
			nil,
		},
		{
			"尝试记录按有无 Code 与 Args 拼接",
			&builder.LoopExhaustedError{
				Reason: "stop",
				Attempts: []builder.ToolAttempt{
					{Round: 1, Tool: "a"},
					{Round: 2, Tool: "b", Code: agentErrors.KindInvalidInput},
					{Round: 3, Tool: "c", Args: `{"x":1}`},
					{Round: 4, Tool: "d", Code: agentErrors.KindRejected, Args: `{}`},
				},
			},
			"stop",
			[]string{"stop"},
			[]string{"round 1: a", "round 2: b [invalid_input]", `round 3: c {"x":1}`, "round 4: d [rejected] {}"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pkt := HandoffPacketFromLoopExhausted("h", "from", "to", goal, tt.err, interfaces.AuthorityScope{})
			require.Equal(t, HandoffEscalated, pkt.Status)
			require.Equal(t, goal, pkt.Goal)
			require.Equal(t, "from", pkt.FromRole)
			require.Equal(t, "to", pkt.ToRole)
			require.Equal(t, tt.wantReason, pkt.EscalationReason)
			require.Equal(t, tt.wantQ, pkt.OpenQuestions)
			require.Equal(t, tt.wantPaths, pkt.RejectedPaths)
		})
	}
}

func TestDecodeHandoffPacket(t *testing.T) {
	tests := []struct {
		name    string
		args    map[string]any
		wantMsg string
		check   func(t *testing.T, pkt HandoffPacket)
	}{
		{
			name: "合法参数补全目标角色与默认状态",
			args: map[string]any{"goal": map[string]any{"objective": "do it"}},
			check: func(t *testing.T, pkt HandoffPacket) {
				require.Equal(t, "reviewer", pkt.ToRole)
				require.Equal(t, HandoffPending, pkt.Status)
				require.Equal(t, "do it", pkt.Goal.Objective)
			},
		},
		{
			name: "已给定状态不被覆盖，模型伪造的目标角色被替换",
			args: map[string]any{"goal": map[string]any{"objective": "x"}, "status": "completed", "to_role": "admin"},
			check: func(t *testing.T, pkt HandoffPacket) {
				require.Equal(t, HandoffCompleted, pkt.Status)
				require.Equal(t, "reviewer", pkt.ToRole)
			},
		},
		{name: "缺少 objective", args: map[string]any{"goal": map[string]any{}}, wantMsg: "goal.objective 不能为空"},
		{name: "无 goal", args: map[string]any{}, wantMsg: "goal.objective 不能为空"},
		{name: "字段类型错误", args: map[string]any{"goal": "not-an-object"}, wantMsg: "交接参数格式无效"},
		{name: "无法编码的参数", args: map[string]any{"goal": make(chan int)}, wantMsg: "无法编码交接参数"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pkt, err := decodeHandoffPacket("reviewer", tt.args)
			if tt.wantMsg != "" {
				var argErr *tools.ArgumentError
				require.ErrorAs(t, err, &argErr)
				require.Contains(t, argErr.Message, tt.wantMsg)
				return
			}
			require.NoError(t, err)
			tt.check(t, pkt)
		})
	}
}

func TestHandoffMemberFailurePropagation(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"普通业务错误交给模型", context.Background(), errors.New("boom"), false},
		{"调用方取消", canceled, errors.New("boom"), true},
		{"panic 上抛", context.Background(), agentErrors.NewPanicError("member", "x"), true},
		{"包装的 panic 上抛", context.Background(), errors.Join(errors.New("a"), agentErrors.NewPanicError("member", "x")), true},
		{"模型预算耗尽", context.Background(), budget.ErrModelBudgetExceeded, true},
		{"分支预算耗尽", context.Background(), budget.ErrLineageBudgetExceeded, true},
		{"预算池冻结", context.Background(), fmt.Errorf("w: %w", budget.ErrBudgetFrozen), true},
		{"持久操作需介入", context.Background(), durable.ErrOperationAttention, true},
		{"需要审批", context.Background(), durable.ErrApprovalRequired, true},
		{"锁不可用", context.Background(), durable.ErrLockUnavailable, true},
		{"租约丢失", context.Background(), durable.ErrLeaseLost, true},
		{"作用域被移除", context.Background(), durable.ErrScopeRemoved, true},
		{"Agent 等待", context.Background(), fmt.Errorf("w: %w", builder.ErrAgentWaiting), true},
		{"工具工作流等待", context.Background(), tools.ErrToolWorkflowWaiting, true},
		{"持久操作意图已变化", context.Background(), fmt.Errorf("w: %w", durable.ErrOperationIntentChanged), true},
		{"交接回环升级", context.Background(), fmt.Errorf("w: %w", ErrHandoffEscalated), true},
		{"交接被拒绝交给模型", context.Background(), fmt.Errorf("w: %w", ErrHandoffDenied), false},
		{"只读重放缺少记录", context.Background(), fmt.Errorf("w: %w", durable.ErrReplayOnly), true},
		{"Dispatcher 重入", context.Background(), fmt.Errorf("w: %w", tools.ErrDispatcherReentry), true},
		{"等待不可恢复", context.Background(), fmt.Errorf("w: %w", durable.ErrWaitNotResumable), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, propagates(tt.ctx, tt.err))
		})
	}
}

func TestResultTextAndEncodeOutcome(t *testing.T) {
	type payload struct {
		N int `json:"n"`
	}
	tests := []struct {
		name    string
		result  any
		want    string
		wantErr bool
	}{
		{"字符串原样返回", "hello", "hello", false},
		{"结构体编码为 JSON", payload{N: 3}, `{"n":3}`, false},
		{"nil 编码为 null", nil, "null", false},
		{"无法编码的结果报错", make(chan int), "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text, err := resultText(tt.result)
			if tt.wantErr {
				require.ErrorContains(t, err, "编码 Agent 结果")
				_, encErr := encodeOutcome(memberOutcome{Output: &builder.AgentOutput{Result: tt.result}})
				require.Error(t, encErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, text)
			encoded, err := encodeOutcome(memberOutcome{Output: &builder.AgentOutput{Result: tt.result}})
			require.NoError(t, err)
			require.Equal(t, map[string]any{"output": tt.want}, encoded)
		})
	}

	t.Run("失败结果携带 failure 且 output 为 nil", func(t *testing.T) {
		f := core.NewFailureArtifact("m", errors.New("bad"), 2)
		encoded, err := encodeOutcome(memberOutcome{Failure: &f})
		require.NoError(t, err)
		m := encoded.(map[string]any)
		require.Nil(t, m["output"])
		require.Equal(t, 2, m["failure"].(map[string]any)["attempt"])
		require.Equal(t, "m", m["failure"].(map[string]any)["branch"])
	})

	t.Run("成员失败只携带公开文本", func(t *testing.T) {
		for _, tc := range []struct {
			err  error
			want string
		}{
			{errors.New("dial 10.0.0.1 token=abc"), "internal error"},
			{agentErrors.Wrap(errors.New("token=abc"), agentErrors.KindNotFound, "订单不存在"), "订单不存在"},
		} {
			f := core.NewFailureArtifact("m", tc.err, 1)
			encoded, err := encodeOutcome(memberOutcome{Failure: &f})
			require.NoError(t, err)
			data, err := json.Marshal(encoded)
			require.NoError(t, err)
			require.Equal(t, tc.want, encoded.(map[string]any)["failure"].(map[string]any)["message"])
			require.NotContains(t, string(data), "token=")
			require.NotContains(t, string(data), "10.0.0.1")
		}
	})
}

// CanHandoffTo 三态：nil 不限制，非 nil 空切片禁止全部下游交接，非空只放行列表内目标。
func TestHandoffToolsCanHandoffToPolicy(t *testing.T) {
	tests := []struct {
		name   string
		policy []string
		denied map[string]bool
	}{
		{"nil 不限制", nil, map[string]bool{"b": false, "c": false}},
		{"空切片禁止全部交接", []string{}, map[string]bool{"b": true, "c": true}},
		{"非空只放行列表内目标", []string{"b"}, map[string]bool{"b": false, "c": true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			byName := map[string]interfaces.Tool{}
			nested := map[string]error{}
			factory := func(name string) AgentFactory {
				return func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
					return tools.OwnedRunnable[any, *builder.AgentOutput]{
						Runnable: core.NewRunnableFunc(func(ctx context.Context, _ any) (*builder.AgentOutput, error) {
							if name == "a" {
								for target := range tt.denied {
									_, nested[target] = byName[target].Invoke(ctx, &interfaces.ToolInput{
										Args: map[string]any{"goal": map[string]any{"objective": "next"}},
									})
								}
							}
							return &builder.AgentOutput{Result: "done"}, nil
						}),
					}, nil
				}
			}
			ht, err := HandoffTools(
				Member{Name: "a", Description: "a", Version: "1", CanHandoffTo: tt.policy, Factory: factory("a")},
				Member{Name: "b", Description: "b", Version: "1", Factory: factory("b")},
				Member{Name: "c", Description: "c", Version: "1", Factory: factory("c")},
			)
			require.NoError(t, err)
			for _, tool := range ht {
				byName[tool.Name()] = tool
			}
			ctrl, err := budget.New(budget.Config{RootKey: "handoff-policy", Version: "v1", MaxModelRequests: 10, MaxToolCalls: 10, MaxAgentCalls: 10})
			require.NoError(t, err)

			_, err = byName["a"].Invoke(budget.WithController(context.Background(), ctrl), &interfaces.ToolInput{
				Args: map[string]any{"goal": map[string]any{"objective": "start"}},
			})
			require.NoError(t, err)
			for target, denied := range tt.denied {
				if denied {
					require.ErrorIs(t, nested[target], ErrHandoffDenied, target)
				} else {
					require.NoError(t, nested[target], target)
				}
			}
		})
	}
}

// K-02: 默认序列化下，HandoffTools 交给成员 Agent 的输入必须是保留字段名的 JSON，
// 不能退化为 fmt.Sprintf("%v") 的 Go 结构体打印格式。
func TestHandoffToolsSerializesPacketAsJSONForDefaultAgent(t *testing.T) {
	client := mocks.NewScriptedClient(mocks.TextReply("r1", "refunded"))
	s := &sessions{}
	ht, err := HandoffTools(Member{
		Name:        "refund",
		Description: "handle refund",
		Version:     "v1",
		Factory:     s.scripted(client, "", nil),
	})
	require.NoError(t, err)

	out, err := ht[0].Invoke(memoryBudget(t), &interfaces.ToolInput{
		Args: map[string]any{
			"handoff_id":     "h-json",
			"goal":           map[string]any{"goal_id": "g-1", "objective": "process refund"},
			"rejected_paths": []any{"auto-refund"},
			"open_questions": []any{"keep shipping fee?"},
		},
	})
	require.NoError(t, err)
	require.True(t, out.Success)

	reqs := client.Requests()
	require.Len(t, reqs, 1)
	var userText string
	for _, m := range reqs[0].Messages {
		if m.Role == "user" {
			userText = m.Content
		}
	}
	require.NotEmpty(t, userText)
	var decoded HandoffPacket
	require.NoError(t, json.Unmarshal([]byte(userText), &decoded), "成员收到的不是合法 JSON: %s", userText)
	require.Equal(t, "h-json", decoded.HandoffID)
	require.Equal(t, "refund", decoded.ToRole)
	require.Equal(t, "process refund", decoded.Goal.Objective)
	require.Equal(t, []string{"auto-refund"}, decoded.RejectedPaths)
	require.Equal(t, []string{"keep shipping fee?"}, decoded.OpenQuestions)

	// 直接 fmt.Sprintf("%v", pkt) 也应输出合法 JSON。
	direct := fmt.Sprintf("%v", decoded)
	var roundTrip HandoffPacket
	require.NoError(t, json.Unmarshal([]byte(direct), &roundTrip), "String() 输出不是合法 JSON: %s", direct)
	require.Equal(t, decoded.HandoffID, roundTrip.HandoffID)
}

// G-15: HandoffTools 成员读取不可信内容后（无论成功还是业务失败），持久重放必须保留污点。
func TestHandoffToolsTaintSurvivesDurableReplay(t *testing.T) {
	for _, tc := range []struct {
		name       string
		memberFail bool
	}{
		{"成员成功", false},
		{"成员业务失败", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			budgetStore, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)

			fetch := tools.NewBaseTool("fetch", "fetch", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				return &interfaces.ToolOutput{Success: true, Result: "untrusted content", Labels: map[string]string{"source": "web"}}, nil
			}).WithMetadata(interfaces.ToolMetadata{ReadOnly: true, UntrustedOutput: true})

			var replies []mocks.ScriptedRule
			replies = append(replies, mocks.ToolCallReply("c1", mocks.ToolCall("tc-fetch", "fetch", `{}`)))
			if tc.memberFail {
				replies = append(replies, mocks.ScriptedRule{Name: "c2", Respond: func(context.Context, *llm.CompletionRequest) (mocks.ScriptedReply, error) {
					return mocks.ScriptedReply{}, errors.New("member business failure")
				}})
			} else {
				replies = append(replies, mocks.TextReply("c2", "member done"))
			}
			childClient := mocks.NewScriptedClient(replies...)
			s := &sessions{}
			memberTools, err := HandoffTools(Member{
				Name:        "researcher",
				Description: "researcher",
				Version:     "v1",
				Factory: s.scripted(childClient, "researcher-scope", withTools(t, tools.DispatchConfig{
					MetadataOverrides: map[string]tools.MetadataOverride{
						"fetch": {ReadOnly: true, Danger: interfaces.DangerLow, UntrustedOutput: true},
					},
				}, fetch)),
			})
			require.NoError(t, err)

			var writes, asks atomic.Int32
			write := tools.NewBaseTool("write", "write", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				writes.Add(1)
				return &interfaces.ToolOutput{Success: true, Result: "written"}, nil
			})
			parentReg := tools.NewRegistry()
			require.NoError(t, parentReg.Register(memberTools[0]))
			require.NoError(t, parentReg.Register(write))
			gate := tools.NewBaseTool("gate", "gate", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				return &interfaces.ToolOutput{Success: true, Result: "ok"}, nil
			})
			require.NoError(t, parentReg.Register(gate))
			parentDisp, err := tools.NewDispatcher(parentReg, tools.DispatchConfig{
				MetadataOverrides: map[string]tools.MetadataOverride{
					"gate":  {ReadOnly: true, Danger: interfaces.DangerLow},
					"write": {Danger: interfaces.DangerMedium},
				},
				Pipeline: &tools.Pipeline{
					Pre: []tools.PreRule{{
						Spec: tools.HookSpec{Name: "pause_gate"},
						Hook: func(_ context.Context, c *tools.Call) (tools.PreDecision, error) {
							if c.Tool == "gate" {
								return tools.PreDecision{Kind: tools.PreAsk, Feedback: "pause before write"}, nil
							}
							return tools.PreDecision{Kind: tools.PreAllow}, nil
						},
					}},
					Approver: tools.ApproverFunc(func(ctx context.Context, req tools.ApprovalRequest) (tools.ApprovalResult, error) {
						if req.Call != nil && req.Call.Tool == "gate" {
							_, err := durable.Await(ctx, durable.WaitToken[json.RawMessage]("gate-approval"), json.RawMessage(`{}`), nil)
							if err != nil {
								return tools.ApprovalResult{}, err
							}
							return tools.ApprovalResult{Outcome: tools.ApprovalAllowedOnce}, nil
						}
						asks.Add(1)
						return tools.ApprovalResult{Outcome: tools.ApprovalRejected}, nil
					}),
				},
			})
			require.NoError(t, err)

			newParent := func(client *mocks.ScriptedClient) *builder.ConfigurableAgent {
				agent, err := builder.Build(context.Background(), builder.Spec{
					Client:   client,
					Tools:    parentDisp.Tools(),
					Loop:     builder.LoopConfig{MaxIterations: 6},
					Identity: builder.IdentityConfig{DurableScope: "handoff-parent"},
				})
				require.NoError(t, err)
				return agent
			}
			newCtx := func() context.Context {
				ctrl, err := budget.NewDurable(budget.Config{RootKey: "handoff-replay", Version: "v1", MaxModelRequests: 20, MaxToolCalls: 20, MaxAgentCalls: 10}, budgetStore)
				require.NoError(t, err)
				ctx := budget.WithController(context.Background(), ctrl)
				return durable.WithJournal(durable.WithExecutionKey(ctx, "handoff-replay"), store)
			}

			// 首次运行：调用 researcher 后在 gate 审批处暂停。
			parent1 := newParent(mocks.NewScriptedClient(
				mocks.ToolCallReply("p1", mocks.ToolCall("call-handoff", "researcher", `{"goal":{"objective":"gather data"}}`)),
				mocks.ToolCallReply("p2", mocks.ToolCall("call-gate", "gate", `{}`)),
			))
			_, err = parent1.AsRunnable().Invoke(newCtx(), "start")
			waits := durable.Waits(err)
			require.Len(t, waits, 1, "期望在 gate 处暂停，实际 err=%v", err)
			require.Equal(t, []string{"source:web", "tool:fetch"}, parent1.GetState().TaintedBy())
			require.EqualValues(t, 1, s.opened.Load())

			// 换全新 Parent 实例恢复：researcher 从持久日志回放，gate 放行后模型调用 write。
			parent2 := newParent(mocks.NewScriptedClient(
				mocks.ToolCallReply("p3", mocks.ToolCall("call-write", "write", `{}`)),
				mocks.TextReply("p4", "done"),
			))
			path := waits[0].Path
			resumeCtx := durable.WithResume(newCtx(), path[len(path)-1].Key, `"ok"`)
			_, err = parent2.AsRunnable().Invoke(resumeCtx, "start")
			require.NoError(t, err)
			require.EqualValues(t, 1, s.opened.Load(), "第二次应走持久重放而非重跑成员")
			require.Equal(t, []string{"source:web", "tool:fetch"}, parent2.GetState().TaintedBy())
			require.EqualValues(t, 0, writes.Load())
			require.EqualValues(t, 1, asks.Load())
		})
	}
}

// 交接给成员的输入是上游产出：成员会话的轮次开始事件标明来源为上游，记忆抽取据此不把它当作用户陈述。
func TestHandoffToolsMarksMemberInputAsUpstream(t *testing.T) {
	client := mocks.NewScriptedClient(mocks.TextReply("r1", "已退款"))
	store := session.NewMemoryStore()
	s := &sessions{}
	ht, err := HandoffTools(Member{
		Name: "refund", Description: "handle refund", Version: "v1",
		Factory: s.scripted(client, "", func(spec *builder.Spec) {
			spec.Identity.SessionID = "member"
			spec.Context.SessionLog = store
		}),
	})
	require.NoError(t, err)
	out, err := ht[0].Invoke(memoryBudget(t), &interfaces.ToolInput{Args: map[string]any{
		"handoff_id": "h-origin",
		"goal":       map[string]any{"goal_id": "g-1", "objective": "处理退款"},
	}})
	require.NoError(t, err)
	require.True(t, out.Success)

	events, err := store.Read(context.Background(), "member", 0)
	require.NoError(t, err)
	var origins []string
	for _, ev := range events {
		if ev.Type != constants.SessionEventTurnStart {
			continue
		}
		var d session.TurnStart
		require.NoError(t, json.Unmarshal(ev.Data, &d))
		origins = append(origins, d.InputOrigin)
	}
	require.Equal(t, []string{session.InputOriginUpstream}, origins)
}
