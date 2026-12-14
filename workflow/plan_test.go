package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// scriptedSteps 按步骤 ID 返回预设结果，并记录每个步骤的执行次数。
type scriptedSteps struct {
	mu    sync.Mutex
	calls map[string]int
	order []string
	fail  map[string]error
	panic map[string]bool
}

func newScripted() *scriptedSteps {
	return &scriptedSteps{calls: map[string]int{}, fail: map[string]error{}, panic: map[string]bool{}}
}

func (s *scriptedSteps) ExecuteStep(_ context.Context, step state.PlanStep) (StepOutput, error) {
	s.mu.Lock()
	s.calls[step.ID]++
	s.order = append(s.order, step.ID)
	err, boom := s.fail[step.ID], s.panic[step.ID]
	s.mu.Unlock()
	if boom {
		panic("步骤崩溃")
	}
	if err != nil {
		return StepOutput{}, err
	}
	out, _ := json.Marshal(map[string]any{"id": step.ID, "attempt": step.Attempt})
	return StepOutput{Output: out, ArtifactRefs: []string{"artifact://" + step.ID}}, nil
}

func (s *scriptedSteps) count(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[id]
}

type probeFunc func(context.Context, interfaces.AcceptanceRequest) (interfaces.AcceptanceResult, error)

func (f probeFunc) Probe(ctx context.Context, req interfaces.AcceptanceRequest) (interfaces.AcceptanceResult, error) {
	return f(ctx, req)
}

// stepOf 从探针的 OutcomeKey（plan/step/<代>/<id>/<尝试>）取出步骤 ID。
func stepOf(key string) string { return strings.Split(key, "/")[3] }

func probeStatus(byStep map[string]interfaces.AcceptanceStatus) interfaces.ExternalAcceptanceProbe {
	return probeFunc(func(_ context.Context, req interfaces.AcceptanceRequest) (interfaces.AcceptanceResult, error) {
		id := stepOf(req.OutcomeKey)
		st, ok := byStep[id]
		if !ok {
			st = interfaces.AcceptancePassed
		}
		return interfaces.AcceptanceResult{Status: st, Reason: "核对 " + id, ReceiptRef: "receipt://" + id}, nil
	})
}

func newPlanStore(t *testing.T) *durable.FileStore {
	t.Helper()
	s, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	return s
}

func chainPlan() []state.PlanStep {
	return []state.PlanStep{
		{ID: "a", Title: "a"},
		{ID: "b", Title: "b", DependsOn: []string{"a"}},
		{ID: "c", Title: "c", DependsOn: []string{"b"}},
		{ID: "x", Title: "x"},
	}
}

// replaceWith 返回一个把失败范围替换为 b2→c2 的 Replanner。
func replaceWith(calls *int) Replanner {
	return func(_ context.Context, f StepFailure, _ []state.PlanStep) ([]state.PlanStep, error) {
		*calls++
		return []state.PlanStep{
			{ID: f.Step.ID + "2", Title: "替代", DependsOn: []string{"a"}},
			{ID: "c2", Title: "c2", DependsOn: []string{f.Step.ID + "2"}},
		}, nil
	}
}

func statuses(steps []state.PlanStep) map[string]state.StepStatus {
	out := map[string]state.StepStatus{}
	for _, s := range steps {
		out[s.ID] = s.Status
	}
	return out
}

func requireStopped(t *testing.T, err error, reason PlanStopReason, step string) *PlanStoppedError {
	t.Helper()
	var stop *PlanStoppedError
	require.ErrorAs(t, err, &stop)
	require.Equal(t, reason, stop.Reason)
	require.Equal(t, step, stop.StepID)
	return stop
}

func TestNewPlanExecutorValidatesConfig(t *testing.T) {
	exec := newScripted()
	cases := []struct {
		name  string
		cfg   PlanConfig
		steps []state.PlanStep
		code  agentErrors.Kind
	}{
		{"缺少 Executor", PlanConfig{}, chainPlan(), agentErrors.KindInvalidConfig},
		{"MaxReplans 为负", PlanConfig{Executor: exec, MaxReplans: -1}, chainPlan(), agentErrors.KindInvalidConfig},
		{"MaxConcurrency 为负", PlanConfig{Executor: exec, MaxConcurrency: -1}, chainPlan(), agentErrors.KindInvalidConfig},
		{"重规划缺少 Replanner", PlanConfig{Executor: exec, MaxReplans: 1}, chainPlan(), agentErrors.KindInvalidConfig},
		{"初始步骤已失败", PlanConfig{Executor: exec}, []state.PlanStep{{ID: "a", Status: state.StepFailed}}, agentErrors.KindInvalidConfig},
		{"初始步骤运行中", PlanConfig{Executor: exec}, []state.PlanStep{{ID: "a", Status: state.StepRunning}}, agentErrors.KindInvalidConfig},
		{"依赖不存在", PlanConfig{Executor: exec}, []state.PlanStep{{ID: "a", DependsOn: []string{"zz"}}}, agentErrors.KindInvalidInput},
		{"必需写入缺 Key", PlanConfig{Executor: exec, State: state.NewUnifiedState(state.GoalAnchor{RequiredWrites: []state.CellRef{{Scope: "ticket"}}})}, chainPlan(), agentErrors.KindInvalidConfig},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewPlanExecutor(tc.cfg, tc.steps)
			require.True(t, agentErrors.IsKind(err, tc.code), "%v", err)
		})
	}
	_, err := NewPlanExecutor(PlanConfig{Executor: exec}, chainPlan())
	require.NoError(t, err)
}

func TestPlanExecutorRun(t *testing.T) {
	cases := []struct {
		name       string
		setup      func(s *scriptedSteps)
		maxReplans int
		probe      interfaces.ExternalAcceptanceProbe
		check      func(t *testing.T, s *scriptedSteps, res *PlanResult, err error, replans int)
	}{
		{
			name:  "全部完成，输出与证据写入台账",
			probe: probeStatus(nil),
			check: func(t *testing.T, s *scriptedSteps, res *PlanResult, err error, _ int) {
				require.NoError(t, err)
				require.Equal(t, []string{"a", "x", "b", "c"}, s.order)
				for _, st := range res.Steps {
					require.Equal(t, state.StepCompleted, st.Status)
					require.Equal(t, 1, st.Attempt)
					require.Equal(t, []string{"artifact://" + st.ID, "receipt://" + st.ID}, st.ArtifactRefs)
				}
				require.JSONEq(t, `{"id":"b","attempt":1}`, string(res.Outputs["b"].Output))
			},
		},
		{
			name:       "只替换失败步骤及其下游，已完成步骤只跑一次",
			setup:      func(s *scriptedSteps) { s.fail["b"] = errors.New("接口超时") },
			maxReplans: 1,
			check: func(t *testing.T, s *scriptedSteps, res *PlanResult, err error, replans int) {
				require.NoError(t, err)
				require.Equal(t, 1, replans)
				require.Equal(t, 1, res.Replans)
				require.Equal(t, map[string]state.StepStatus{"a": state.StepCompleted, "x": state.StepCompleted, "b2": state.StepCompleted, "c2": state.StepCompleted}, statuses(res.Steps))
				require.Equal(t, 1, s.count("a"))
				require.Equal(t, 1, s.count("x"))
				require.Zero(t, s.count("c"))
			},
		},
		{
			name:  "未开启重规划时失败即停止",
			setup: func(s *scriptedSteps) { s.fail["b"] = agentErrors.Newf(agentErrors.KindInternal, "接口超时") },
			check: func(t *testing.T, s *scriptedSteps, res *PlanResult, err error, replans int) {
				stop := requireStopped(t, err, PlanStepFailed, "b")
				require.True(t, agentErrors.IsKind(stop.Err, agentErrors.KindInternal), "%v", stop.Err)
				require.Zero(t, replans)
				require.Equal(t, state.StepFailed, statuses(res.Steps)["b"])
				require.Equal(t, state.StepPending, statuses(res.Steps)["c"])
				require.Equal(t, state.StepCompleted, statuses(res.Steps)["x"])
			},
		},
		{
			name: "重规划次数用尽后停止",
			setup: func(s *scriptedSteps) {
				s.fail["b"] = errors.New("第一次失败")
				s.fail["b2"] = errors.New("第二次失败")
			},
			maxReplans: 1,
			check: func(t *testing.T, s *scriptedSteps, res *PlanResult, err error, replans int) {
				requireStopped(t, err, PlanStepFailed, "b2")
				require.Equal(t, 1, replans)
				require.Equal(t, 1, res.Replans)
				failed := 0
				for _, st := range res.Steps {
					if st.Status == state.StepFailed {
						failed++
						require.Equal(t, "internal error", st.Error, "步骤台账不保存错误原文：%s", st.ID)
					}
				}
				require.Positive(t, failed)
			},
		},
		{
			name:  "panic 记为步骤失败",
			setup: func(s *scriptedSteps) { s.panic["x"] = true },
			check: func(t *testing.T, s *scriptedSteps, res *PlanResult, err error, _ int) {
				stop := requireStopped(t, err, PlanStepFailed, "x")
				require.True(t, agentErrors.IsKind(stop.Err, agentErrors.KindInternal), "%v", stop.Err)
				require.True(t, agentErrors.IsFault(stop.Err))
				require.Equal(t, "internal error", stop.Err.Error(), "恢复的失败只带公开文本")
				require.Equal(t, state.StepCompleted, statuses(res.Steps)["c"])
			},
		},
		{
			name:       "预算耗尽立即停止",
			setup:      func(s *scriptedSteps) { s.fail["a"] = budget.ErrBudgetFrozen },
			maxReplans: 3,
			check: func(t *testing.T, s *scriptedSteps, res *PlanResult, err error, replans int) {
				requireStopped(t, err, PlanBudget, "a")
				require.ErrorIs(t, err, budget.ErrBudgetFrozen)
				require.Zero(t, replans)
				require.Zero(t, s.count("b"))
			},
		},
		{
			name:  "验收未通过进入待复核并阻塞下游",
			probe: probeStatus(map[string]interfaces.AcceptanceStatus{"a": interfaces.AcceptanceFailed}),
			check: func(t *testing.T, s *scriptedSteps, res *PlanResult, err error, _ int) {
				requireStopped(t, err, PlanNeedsReview, "a")
				st := statuses(res.Steps)
				require.Equal(t, state.StepNeedsReview, st["a"])
				require.Equal(t, state.StepBlocked, st["b"])
				require.Equal(t, state.StepBlocked, st["c"])
				require.Equal(t, state.StepCompleted, st["x"])
				require.Equal(t, "验收未通过：核对 a", res.Steps[0].Error)
				require.Zero(t, s.count("b"))
			},
		},
		{
			name:  "验收无结论同样待复核",
			probe: probeStatus(map[string]interfaces.AcceptanceStatus{"c": interfaces.AcceptanceInconclusive}),
			check: func(t *testing.T, s *scriptedSteps, res *PlanResult, err error, _ int) {
				requireStopped(t, err, PlanNeedsReview, "c")
				require.Equal(t, "验收无结论：核对 c", res.Steps[2].Error)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newScripted()
			if tc.setup != nil {
				tc.setup(s)
			}
			var replans int
			cfg := PlanConfig{Executor: s, MaxReplans: tc.maxReplans, Probe: tc.probe}
			if tc.maxReplans > 0 {
				cfg.Replanner = replaceWith(&replans)
			}
			e, err := NewPlanExecutor(cfg, chainPlan())
			require.NoError(t, err)
			res, err := e.Run(context.Background())
			require.NotNil(t, res)
			tc.check(t, s, res, err, replans)
		})
	}
}

func TestPlanExecutorReplanFailures(t *testing.T) {
	cases := []struct {
		name      string
		replanner Replanner
		contains  string
	}{
		{"Replanner 返回错误", func(context.Context, StepFailure, []state.PlanStep) ([]state.PlanStep, error) {
			return nil, errors.New("模型不可用")
		}, "模型不可用"},
		{"新计划与范围外步骤冲突", func(context.Context, StepFailure, []state.PlanStep) ([]state.PlanStep, error) {
			return []state.PlanStep{{ID: "x"}}, nil
		}, "x"},
		{"Replanner panic", func(context.Context, StepFailure, []state.PlanStep) ([]state.PlanStep, error) {
			panic("重规划崩溃")
		}, "replanner"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newScripted()
			s.fail["b"] = errors.New("失败")
			e, err := NewPlanExecutor(PlanConfig{Executor: s, MaxReplans: 2, Replanner: tc.replanner}, chainPlan())
			require.NoError(t, err)
			res, err := e.Run(context.Background())
			stop := requireStopped(t, err, PlanReplanFailed, "b")
			require.Contains(t, stop.Err.Error(), tc.contains)
			require.Zero(t, res.Replans)
			require.Equal(t, state.StepFailed, statuses(res.Steps)["b"])
		})
	}
}

func TestPlanExecutorReplannerSeesFailureAndScope(t *testing.T) {
	s := newScripted()
	// b 第一次失败；替代步骤复用 ID "b"，第二次成功。
	exec := StepExecutorFunc(func(ctx context.Context, step state.PlanStep) (StepOutput, error) {
		first := step.ID == "b" && s.count("b") == 0
		out, err := s.ExecuteStep(ctx, step)
		if first {
			return StepOutput{}, agentErrors.Newf(agentErrors.KindInternal, "接口超时")
		}
		return out, err
	})
	var got StepFailure
	var plan []state.PlanStep
	e, err := NewPlanExecutor(PlanConfig{Executor: exec, MaxReplans: 1, Replanner: func(_ context.Context, f StepFailure, steps []state.PlanStep) ([]state.PlanStep, error) {
		got, plan = f, steps
		return []state.PlanStep{{ID: "b", DependsOn: []string{"a"}}, {ID: "c", DependsOn: []string{"b"}}}, nil
	}}, chainPlan())
	require.NoError(t, err)
	res, err := e.Run(context.Background())
	require.NoError(t, err)
	require.Equal(t, []string{"b", "c"}, got.Scope)
	require.Equal(t, "b", got.Failure.Branch)
	require.Equal(t, string(agentErrors.KindInternal), got.Failure.Code)
	require.Equal(t, 1, got.Failure.Attempt)
	require.Equal(t, state.StepFailed, got.Step.Status)
	require.Len(t, plan, 4)
	require.Equal(t, 2, s.count("b"))
	for _, st := range res.Steps {
		require.Equal(t, state.StepCompleted, st.Status, st.ID)
	}
}

func TestPlanExecutorReviewUnblocksDownstream(t *testing.T) {
	rec := func(next state.StepStatus) state.ReviewRecord {
		return state.ReviewRecord{Reviewer: "ops", Conclusion: "人工核对", EvidenceRefs: []string{"ticket://1"}, Next: next}
	}
	cases := []struct {
		name  string
		next  state.StepStatus
		check func(t *testing.T, s *scriptedSteps, res *PlanResult, err error)
	}{
		{"复核通过后下游继续", state.StepCompleted, func(t *testing.T, s *scriptedSteps, res *PlanResult, err error) {
			require.NoError(t, err)
			require.Equal(t, 1, s.count("a"))
			require.Equal(t, 1, s.count("c"))
			require.JSONEq(t, `{"id":"a","attempt":1}`, string(res.Outputs["a"].Output), "复核通过的步骤保留首次输出")
		}},
		{"复核退回重跑", state.StepPending, func(t *testing.T, s *scriptedSteps, res *PlanResult, err error) {
			require.NoError(t, err)
			require.Equal(t, 2, s.count("a"))
			require.Equal(t, 2, res.Steps[0].Attempt)
			require.JSONEq(t, `{"id":"a","attempt":2}`, string(res.Outputs["a"].Output))
		}},
		{"复核判失败后重规划", state.StepFailed, func(t *testing.T, s *scriptedSteps, res *PlanResult, err error) {
			require.NoError(t, err)
			require.Equal(t, 1, res.Replans)
			require.Equal(t, 1, s.count("a2"))
			require.NotContains(t, res.Outputs, "a", "复核未通过的输出被丢弃")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newScripted()
			var replans int
			probed := 0
			probe := probeFunc(func(_ context.Context, req interfaces.AcceptanceRequest) (interfaces.AcceptanceResult, error) {
				if stepOf(req.OutcomeKey) == "a" && probed == 0 {
					probed++
					return interfaces.AcceptanceResult{Status: interfaces.AcceptanceFailed, Reason: "金额不符"}, nil
				}
				return interfaces.AcceptanceResult{Status: interfaces.AcceptancePassed}, nil
			})
			replanner := func(_ context.Context, f StepFailure, _ []state.PlanStep) ([]state.PlanStep, error) {
				replans++
				require.Equal(t, "复核未通过：人工核对", f.Failure.Message)
				require.Equal(t, string(agentErrors.KindRejected), f.Failure.Code)
				require.True(t, f.Failure.Expected, "复核拒绝是预期结果，不是故障")
				require.False(t, agentErrors.IsFault(f.Failure.Err()))
				return []state.PlanStep{{ID: "a2"}, {ID: "b", DependsOn: []string{"a2"}}, {ID: "c", DependsOn: []string{"b"}}}, nil
			}
			e, err := NewPlanExecutor(PlanConfig{Executor: s, Probe: probe, MaxReplans: 1, Replanner: replanner}, chainPlan())
			require.NoError(t, err)
			res, err := e.Run(context.Background())
			requireStopped(t, err, PlanNeedsReview, "a")
			require.JSONEq(t, `{"id":"a","attempt":1}`, string(res.Outputs["a"].Output), "待复核步骤的输出供复核人查看")

			require.True(t, agentErrors.IsKind(e.Review(context.Background(), "a", rec(state.StepRunning)), agentErrors.KindInvalidInput))
			require.NoError(t, e.Review(context.Background(), "a", rec(tc.next)))
			res, err = e.Run(context.Background())
			tc.check(t, s, res, err)
		})
	}
}

func TestPlanExecutorDownstreamOfReviewIsNotReplanned(t *testing.T) {
	// r 待复核；c 依赖 a 与 r，a 失败后不能越过 r 重规划。
	steps := []state.PlanStep{{ID: "r"}, {ID: "a"}, {ID: "c", DependsOn: []string{"a", "r"}}}
	s := newScripted()
	s.fail["a"] = errors.New("失败")
	calls := 0
	e, err := NewPlanExecutor(PlanConfig{
		Executor:   s,
		Probe:      probeStatus(map[string]interfaces.AcceptanceStatus{"r": interfaces.AcceptanceFailed}),
		MaxReplans: 1,
		Replanner: func(context.Context, StepFailure, []state.PlanStep) ([]state.PlanStep, error) {
			calls++
			return []state.PlanStep{{ID: "a2"}, {ID: "c", DependsOn: []string{"a2", "r"}}}, nil
		},
	}, steps)
	require.NoError(t, err)
	res, err := e.Run(context.Background())
	requireStopped(t, err, PlanStepFailed, "a")
	require.Zero(t, calls)
	require.Equal(t, state.StepBlocked, statuses(res.Steps)["c"])

	require.NoError(t, e.Review(context.Background(), "r", state.ReviewRecord{Reviewer: "ops", Conclusion: "确认", EvidenceRefs: []string{"t://1"}, Next: state.StepCompleted}))
	res, err = e.Run(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, calls)
	require.Equal(t, 1, s.count("r"))
	require.Equal(t, map[string]state.StepStatus{"r": state.StepCompleted, "a2": state.StepCompleted, "c": state.StepCompleted}, statuses(res.Steps))
}

func TestPlanExecutorRunsReadyStepsConcurrently(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(2)
	exec := StepExecutorFunc(func(ctx context.Context, step state.PlanStep) (StepOutput, error) {
		wg.Done()
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
			return StepOutput{}, nil
		case <-time.After(5 * time.Second):
			return StepOutput{}, errors.New("两个步骤没有并发执行")
		}
	})
	e, err := NewPlanExecutor(PlanConfig{Executor: exec, MaxConcurrency: 2}, []state.PlanStep{{ID: "a"}, {ID: "b"}})
	require.NoError(t, err)
	_, err = e.Run(context.Background())
	require.NoError(t, err)
}

func TestPlanExecutorProbeRequestAndError(t *testing.T) {
	var got interfaces.AcceptanceRequest
	fail := true
	probe := probeFunc(func(_ context.Context, req interfaces.AcceptanceRequest) (interfaces.AcceptanceResult, error) {
		got = req
		if fail {
			return interfaces.AcceptanceResult{}, errors.New("探针不可达")
		}
		return interfaces.AcceptanceResult{Status: interfaces.AcceptancePassed}, nil
	})
	s := newScripted()
	steps := []state.PlanStep{{ID: "a", Verification: "账单已入账", ExpectedOutputs: []string{"bill_id"}}}
	e, err := NewPlanExecutor(PlanConfig{Executor: s, Probe: probe}, steps)
	require.NoError(t, err)
	ctx, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{Subject: "u1", TenantID: "t1"}, interfaces.AuthorityScope{})
	require.NoError(t, err)

	res, err := e.Run(ctx)
	var stopped *PlanStoppedError
	require.ErrorAs(t, err, &stopped)
	require.Equal(t, PlanStepFailed, stopped.Reason)
	require.Equal(t, state.StepFailed, res.Steps[0].Status, "无 durable 日志时重跑会重复副作用，探针出错记为失败")
	require.Equal(t, "plan/step/0/a/1", got.OutcomeKey, "探针按步骤操作 ID 区分每次执行")
	require.Equal(t, "t1", got.Principal.TenantID)
	require.Equal(t, []string{"artifact://a"}, got.ReceiptRefs)
	require.Equal(t, map[string]any{"verification": "账单已入账", "expected_outputs": []string{"bill_id"}}, got.Metadata)

	fail = false
	_, err = e.Run(ctx)
	require.ErrorAs(t, err, &stopped)
	require.Equal(t, 1, s.count("a"), "失败的步骤不会被重跑")
}

// 有 durable 日志时探针出错只算中断：下次 Run 回放步骤结果重新验收，不重跑步骤。
func TestPlanExecutorProbeErrorWithJournalReplays(t *testing.T) {
	fail := true
	probe := probeFunc(func(context.Context, interfaces.AcceptanceRequest) (interfaces.AcceptanceResult, error) {
		if fail {
			return interfaces.AcceptanceResult{}, errors.New("探针不可达")
		}
		return interfaces.AcceptanceResult{Status: interfaces.AcceptancePassed}, nil
	})
	s := newScripted()
	e, err := NewPlanExecutor(PlanConfig{Executor: s, Probe: probe}, []state.PlanStep{{ID: "a"}})
	require.NoError(t, err)
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run-probe"), newPlanStore(t))

	res, err := e.Run(ctx)
	require.ErrorContains(t, err, "探针不可达")
	require.Equal(t, state.StepPending, res.Steps[0].Status, "探针出错时步骤保持原状")

	fail = false
	res, err = e.Run(ctx)
	require.NoError(t, err)
	require.Equal(t, state.StepCompleted, res.Steps[0].Status)
	require.Equal(t, 1, s.count("a"), "回放步骤结果，不重跑")
}

func TestPlanExecutorDurableResume(t *testing.T) {
	store := newPlanStore(t)
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run-1"), store)
	newExec := func(s *scriptedSteps, maxReplans int) *PlanExecutor {
		var replans int
		cfg := PlanConfig{Executor: s, MaxReplans: maxReplans, MaxConcurrency: 2, Policy: durable.OperationPolicy{MaxAttempts: 2, RetryInterrupted: true}}
		if maxReplans > 0 {
			cfg.Replanner = replaceWith(&replans)
		}
		e, err := NewPlanExecutor(cfg, chainPlan())
		require.NoError(t, err)
		return e
	}

	// 第一个进程：b 失败、重规划后 b2 被取消，模拟崩溃前的中断。
	first := newScripted()
	first.fail["b"] = errors.New("接口超时")
	cancelCtx, cancel := context.WithCancel(ctx)
	e1 := newExec(first, 1)
	e1.cfg.Executor = StepExecutorFunc(func(c context.Context, step state.PlanStep) (StepOutput, error) {
		if step.ID == "b2" {
			cancel()
			return StepOutput{}, c.Err()
		}
		return first.ExecuteStep(c, step)
	})
	res, err := e1.Run(cancelCtx)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, res.Replans)

	// 新进程从检查点续跑：已完成步骤与重规划都不再执行。
	second := newScripted()
	e2 := newExec(second, 1)
	res, err = e2.Run(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, res.Replans)
	require.Zero(t, second.count("a"))
	require.Zero(t, second.count("x"))
	require.Zero(t, second.count("b"))
	require.Equal(t, 1, second.count("b2"))
	require.Equal(t, 1, second.count("c2"))
	require.JSONEq(t, `{"id":"a","attempt":1}`, string(res.Outputs["a"].Output))

	// 再次运行直接返回完成状态。
	third := newScripted()
	res, err = newExec(third, 1).Run(ctx)
	require.NoError(t, err)
	require.Empty(t, third.order)
	require.Len(t, res.Steps, 4)

	// 意图变化（MaxReplans 不同）拒绝续跑。
	_, err = newExec(newScripted(), 2).Run(ctx)
	require.ErrorIs(t, err, durable.ErrOperationIntentChanged)
}

// failingPlanSave 让计划检查点的第一次写入失败，模拟步骤完成后、检查点落盘前崩溃。
type failingPlanSave struct {
	*durable.FileStore
	failed bool
}

func (f *failingPlanSave) Save(ctx context.Context, id string, snap *durable.Snapshot) error {
	if !f.failed && strings.HasPrefix(id, "goagent/plan/") {
		f.failed = true
		return errors.New("磁盘写满")
	}
	return f.FileStore.Save(ctx, id, snap)
}

func TestPlanExecutorDurableReplaysStepWithoutCheckpoint(t *testing.T) {
	store := &failingPlanSave{FileStore: newPlanStore(t)}
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run-2"), store)
	steps := []state.PlanStep{{ID: "a"}, {ID: "b", DependsOn: []string{"a"}}}

	first := newScripted()
	e, err := NewPlanExecutor(PlanConfig{Executor: first}, steps)
	require.NoError(t, err)
	_, err = e.Run(ctx)
	require.ErrorContains(t, err, "磁盘写满")
	require.Equal(t, 1, first.count("a"))

	second := newScripted()
	e, err = NewPlanExecutor(PlanConfig{Executor: second}, steps)
	require.NoError(t, err)
	res, err := e.Run(ctx)
	require.NoError(t, err)
	require.Zero(t, second.count("a"), "步骤操作已记下，续跑回放而不重跑")
	require.Equal(t, 1, second.count("b"))
	require.JSONEq(t, `{"id":"a","attempt":1}`, string(res.Outputs["a"].Output))
	require.Equal(t, 1, res.Steps[0].Attempt)
}

// 有日志时步骤自身取消或超时算中断：步骤保持原状，是否重跑由 Policy 决定，首次执行与回放结论一致。
// 无日志时副作用无从核对，记为失败，交给 Replan。
func TestPlanExecutorStepOwnTimeout(t *testing.T) {
	tests := []struct {
		name    string
		journal bool
		policy  durable.OperationPolicy
		err     error
		second  func(t *testing.T, res *PlanResult, err error, calls int)
	}{
		{
			name: "零 Policy 下取消的步骤需宿主处理", journal: true, err: context.Canceled,
			second: func(t *testing.T, res *PlanResult, err error, calls int) {
				require.ErrorIs(t, err, durable.ErrOperationAttention)
				require.Equal(t, 1, calls, "不重跑可能已生效的步骤")
				require.Equal(t, state.StepPending, res.Steps[0].Status)
			},
		},
		{
			name: "零 Policy 下超时的步骤需宿主处理", journal: true, err: context.DeadlineExceeded,
			second: func(t *testing.T, res *PlanResult, err error, calls int) {
				require.ErrorIs(t, err, durable.ErrOperationAttention)
				require.Equal(t, 1, calls)
			},
		},
		{
			name: "RetryInterrupted 时下次 Run 重跑", journal: true, err: context.DeadlineExceeded, policy: durable.OperationPolicy{MaxAttempts: 2, RetryInterrupted: true},
			second: func(t *testing.T, res *PlanResult, err error, calls int) {
				require.NoError(t, err)
				require.Equal(t, 2, calls)
				require.Equal(t, 1, res.Steps[0].Attempt)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run-interrupt"), newPlanStore(t))
			calls := 0
			exec := StepExecutorFunc(func(context.Context, state.PlanStep) (StepOutput, error) {
				calls++
				if calls == 1 {
					return StepOutput{}, fmt.Errorf("步骤内部：%w", tt.err)
				}
				return StepOutput{}, nil
			})
			newExec := func() *PlanExecutor {
				e, err := NewPlanExecutor(PlanConfig{Executor: exec, Policy: tt.policy}, []state.PlanStep{{ID: "a"}})
				require.NoError(t, err)
				return e
			}
			res, err := newExec().Run(ctx)
			require.ErrorIs(t, err, tt.err)
			require.Equal(t, state.StepPending, res.Steps[0].Status, "中断不记为失败")
			res, err = newExec().Run(ctx)
			tt.second(t, res, err, calls)
		})
	}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run("无日志时记为失败并重规划/"+cause.Error(), func(t *testing.T) {
			s := newScripted()
			s.fail["b"] = fmt.Errorf("步骤内部：%w", cause)
			var calls int
			e, err := NewPlanExecutor(PlanConfig{Executor: s, MaxReplans: 1, Replanner: replaceWith(&calls)}, chainPlan())
			require.NoError(t, err)
			res, err := e.Run(context.Background())
			require.NoError(t, err)
			require.Equal(t, 1, calls)
			require.Equal(t, 1, res.Replans)
		})
	}
}

// Replanner 自身超时：有日志时算中断，零值 Policy 下次 Run 需宿主处理；无日志时以 replan_failed 停止。
func TestPlanExecutorReplannerOwnTimeout(t *testing.T) {
	tests := []struct {
		name    string
		journal bool
	}{
		{name: "有日志时算中断", journal: true},
		{name: "无日志时重规划失败"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			if tt.journal {
				ctx = durable.WithJournal(durable.WithExecutionKey(ctx, "run-replan-timeout"), newPlanStore(t))
			}
			s := newScripted()
			s.fail["b"] = errors.New("失败")
			calls := 0
			replanner := func(context.Context, StepFailure, []state.PlanStep) ([]state.PlanStep, error) {
				calls++
				return nil, fmt.Errorf("重规划：%w", context.DeadlineExceeded)
			}
			newExec := func() *PlanExecutor {
				e, err := NewPlanExecutor(PlanConfig{Executor: s, MaxReplans: 1, Replanner: replanner}, chainPlan())
				require.NoError(t, err)
				return e
			}
			_, err := newExec().Run(ctx)
			if !tt.journal {
				requireStopped(t, err, PlanReplanFailed, "b")
				require.ErrorIs(t, err, context.DeadlineExceeded)
				return
			}
			require.ErrorIs(t, err, context.DeadlineExceeded)
			var stopped *PlanStoppedError
			require.NotErrorAs(t, err, &stopped, "中断不是停止")
			res, err := newExec().Run(ctx)
			require.ErrorIs(t, err, durable.ErrOperationAttention)
			require.Equal(t, 1, calls, "不重跑可能已生效的重规划")
			require.Zero(t, res.Replans)
		})
	}
}

// Replanner 遇预算停止后，解冻再 Run 会以新键重新调用它，而不是回放失败记录。
// 检查点存盘失败时仍报告预算停止，但新键未落盘，下次 Run 回放失败记录而以 replan_failed 停止。
func TestPlanExecutorReplanBudgetRetriesAfterUnfreeze(t *testing.T) {
	tests := []struct {
		name     string
		freezes  int
		saveFail bool
		calls    int
		stop     PlanStopReason
	}{
		{name: "冻结一次", freezes: 1, calls: 2},
		{name: "连续冻结两次", freezes: 2, calls: 3},
		{name: "检查点存盘失败", freezes: 1, saveFail: true, calls: 1, stop: PlanReplanFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &toggleSave{FileStore: newPlanStore(t)}
			ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run-budget"), store)
			s := newScripted()
			s.fail["b"] = errors.New("失败")
			var calls int
			replace := replaceWith(&calls)
			replanner := func(ctx context.Context, f StepFailure, steps []state.PlanStep) ([]state.PlanStep, error) {
				if calls < tt.freezes {
					calls++
					store.fail = tt.saveFail
					return nil, budget.ErrBudgetFrozen
				}
				return replace(ctx, f, steps)
			}
			newExec := func() *PlanExecutor {
				e, err := NewPlanExecutor(PlanConfig{Executor: s, MaxReplans: 1, Replanner: replanner}, chainPlan())
				require.NoError(t, err)
				return e
			}
			for i := 0; i < tt.freezes; i++ {
				_, err := newExec().Run(ctx)
				requireStopped(t, err, PlanBudget, "b")
				require.ErrorIs(t, err, budget.ErrBudgetFrozen)
				if tt.saveFail {
					require.ErrorContains(t, err, "磁盘写满")
				}
				store.fail = false
			}
			res, err := newExec().Run(ctx)
			require.Equal(t, tt.calls, calls)
			if tt.stop != "" {
				requireStopped(t, err, tt.stop, "b")
				return
			}
			require.NoError(t, err)
			require.Equal(t, 1, res.Replans)
			require.Equal(t, 1, s.count("b"), "失败步骤不重跑")
			require.Equal(t, 1, s.count("b2"))
		})
	}
}

// toggleSave 在 fail 为 true 时让计划检查点写入失败。
type toggleSave struct {
	*durable.FileStore
	fail bool
}

func (f *toggleSave) Save(ctx context.Context, id string, snap *durable.Snapshot) error {
	if f.fail && strings.HasPrefix(id, "goagent/plan/") {
		return errors.New("磁盘写满")
	}
	return f.FileStore.Save(ctx, id, snap)
}

// 步骤全部完成但目标要求的写入未经写回门禁落地时，计划不能报告完成。
func TestPlanExecutorRequiredWrites(t *testing.T) {
	ticket := state.CellRef{Scope: "ticket", Key: "t-1"}
	prov := func(callID, receiptRef string) state.Provenance {
		return state.Provenance{ProducerTool: "update_ticket", CallID: callID, ReceiptRef: receiptRef, CapturedAt: time.Now(), Version: 1}
	}
	target := func(receiptRef string) *state.StateCell {
		return &state.StateCell{Scope: ticket.Scope, Key: ticket.Key, Value: "closed", Provenance: prov("c1", receiptRef)}
	}
	receipt := func(to state.CellRef, immutable bool) *state.StateCell {
		return &state.StateCell{
			Scope: state.WritebackScope, Key: "update_ticket/k1", Immutable: immutable, Provenance: prov("c1", ""),
			Value: state.WritebackReceipt{Tool: "update_ticket", CallID: "c1", IdempotencyKey: "k1", Target: to},
		}
	}
	const ref = "writeback/update_ticket/k1"
	overwritten := target(ref)
	overwritten.Provenance = prov("c2", ref)
	cases := []struct {
		name      string
		cells     []*state.StateCell
		roundTrip bool
		missing   bool
	}{
		{name: "经门禁写入", cells: []*state.StateCell{receipt(ticket, true), target(ref)}},
		{name: "经门禁写入且状态经 JSON 往返", cells: []*state.StateCell{receipt(ticket, true), target(ref)}, roundTrip: true},
		{name: "带旧 ReceiptRef 被其他调用覆盖", cells: []*state.StateCell{receipt(ticket, true), overwritten}, missing: true},
		{name: "未写入", missing: true},
		{name: "绕过门禁写入", cells: []*state.StateCell{target("")}, missing: true},
		{name: "ReceiptRef 不在写回作用域", cells: []*state.StateCell{target("other/update_ticket/k1")}, missing: true},
		{name: "回执不存在", cells: []*state.StateCell{target(ref)}, missing: true},
		{name: "回执指向其他对象", cells: []*state.StateCell{receipt(state.CellRef{Scope: "ticket", Key: "t-2"}, true), target(ref)}, missing: true},
		{name: "回执可变", cells: []*state.StateCell{receipt(ticket, false), target(ref)}, missing: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := state.NewUnifiedState(state.GoalAnchor{GoalID: "g1", Objective: "关闭工单", RequiredWrites: []state.CellRef{ticket}})
			for _, c := range tc.cells {
				require.NoError(t, st.Mechanical.SetCell(*c))
			}
			if tc.roundTrip {
				data, err := json.Marshal(st)
				require.NoError(t, err)
				st = &state.UnifiedState{}
				require.NoError(t, json.Unmarshal(data, st))
			}
			exec := newScripted()
			p, err := NewPlanExecutor(PlanConfig{Executor: exec, State: st}, chainPlan())
			require.NoError(t, err)
			res, err := p.Run(context.Background())
			for _, s := range res.Steps {
				require.Equal(t, state.StepCompleted, s.Status)
			}
			if !tc.missing {
				require.NoError(t, err)
				return
			}
			stop := requireStopped(t, err, PlanWritebackIncomplete, "")
			require.True(t, agentErrors.IsKind(stop.Err, agentErrors.KindInvalidInput), "%v", stop.Err)
			require.Contains(t, err.Error(), "计划停止（writeback_incomplete）")
			require.Contains(t, err.Error(), "ticket/t-1")
		})
	}
}

// 两个互相独立的失败步骤连续重规划：两次替换都生效、互不覆盖，旧步骤无重复替换或遗漏。
func TestPlanExecutorConsecutiveReplansOfIndependentFailures(t *testing.T) {
	s := newScripted()
	s.fail["p"] = errors.New("p 失败")
	s.fail["q"] = errors.New("q 失败")
	plan := []state.PlanStep{
		{ID: "a", Title: "a"},
		{ID: "p", Title: "p", DependsOn: []string{"a"}},
		{ID: "pc", Title: "pc", DependsOn: []string{"p"}},
		{ID: "q", Title: "q", DependsOn: []string{"a"}},
		{ID: "qc", Title: "qc", DependsOn: []string{"q"}},
	}
	var failed []string
	var seen [][]string
	replanner := func(_ context.Context, f StepFailure, steps []state.PlanStep) ([]state.PlanStep, error) {
		failed = append(failed, f.Step.ID)
		ids := make([]string, len(steps))
		for i, st := range steps {
			ids[i] = st.ID
		}
		seen = append(seen, ids)
		id := f.Step.ID
		return []state.PlanStep{
			{ID: id + "2", Title: "替代", DependsOn: []string{"a"}},
			{ID: id + "c2", Title: "替代下游", DependsOn: []string{id + "2"}},
		}, nil
	}
	e, err := NewPlanExecutor(PlanConfig{Executor: s, MaxReplans: 2, Replanner: replanner}, plan)
	require.NoError(t, err)
	res, err := e.Run(context.Background())
	require.NoError(t, err)

	require.Equal(t, 2, res.Replans)
	require.ElementsMatch(t, []string{"p", "q"}, failed, "每个失败步骤各重规划一次")
	require.Contains(t, seen[1], failed[0]+"2", "第二次重规划看到的是第一次替换后的计划")
	require.NotContains(t, seen[1], failed[0], "第二次重规划看到的计划不应含已被替换的旧步骤")

	got := statuses(res.Steps)
	for _, id := range []string{"a", "p2", "pc2", "q2", "qc2"} {
		require.Equal(t, state.StepCompleted, got[id], id)
	}
	for _, id := range []string{"p", "pc", "q", "qc"} {
		require.NotContains(t, got, id, "旧步骤应已被替换")
	}
	require.Len(t, got, 5)
	for _, id := range []string{"p", "q"} {
		require.Equal(t, 1, s.count(id), "失败步骤不重跑")
	}
}
