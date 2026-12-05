package builder

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/usage"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/llm"
)

type modelScopeKey struct{}

func ensureModelScope(ctx context.Context) context.Context {
	if ctx.Value(modelScopeKey{}) == nil {
		return context.WithValue(ctx, modelScopeKey{}, new(atomic.Int64))
	}
	return ctx
}

func modelInvocations(ctx context.Context) int64 {
	n, _ := ctx.Value(modelScopeKey{}).(*atomic.Int64)
	if n == nil {
		return 0
	}
	return n.Load()
}

func validateModelBudget(ctx context.Context) error {
	if c, ok := budget.FromContext(ctx); ok && durable.HasJournal(ctx) && !c.IsDurable() {
		return agentErrors.Newf(agentErrors.CodeInvalidConfig, "durable model calls require a durable root budget").WithComponent("builder").WithOperation("validate_model_budget")
	}
	return nil
}

type requestRecoveryKey struct{}

// requestRecovery 在模型请求失败时询问 RequestError 钩子，返回 nil 表示放弃。每条请求路径各自安装，子 Agent 不继承父 Agent 的钩子。
type requestRecovery func(ctx context.Context, emitted bool, err error) (*RequestErrorDecision, error)

func withRequestRecovery(ctx context.Context, r requestRecovery) context.Context {
	return context.WithValue(ctx, requestRecoveryKey{}, r)
}

type modelResendKey struct{}

// withInterruptedModelResend 与 withRequestRecovery 一样由每条请求路径安装，子 Agent 不继承。
func withInterruptedModelResend(ctx context.Context, resends int) context.Context {
	return context.WithValue(ctx, modelResendKey{}, resends)
}

// replanRequest 是要求替换消息或客户端的恢复决定：须在模型操作之外重新组装请求。
type replanRequest struct {
	decision *RequestErrorDecision
	err      error
}

func (r *replanRequest) Error() string { return r.err.Error() }
func (r *replanRequest) Unwrap() error { return r.err }

// savedTurn 是持久日志中的模型回合；Attempt 记下成功或最终失败的是第几次尝试，Resend 记下是第几次中断后重发，
// 恢复时用它们找回该次尝试的预算键。旧记录没有这些字段，即第 0 次。
type savedTurn struct {
	llm.StreamChunk
	Attempt        int            `json:"model_attempt,omitzero"`
	Resend         int            `json:"model_resend,omitzero"`
	Metadata       *modelMetadata `json:"model_metadata,omitzero"`
	EvidenceSource string         `json:"evidence_source,omitempty"`
	// Cached reports that the turn came from the model call cache: nothing was
	// reserved, and replay does not charge it.
	Cached bool `json:"model_cached,omitzero"`
	// Fingerprint records structural and non-structural intent digests for
	// declarative TurnMigrationPolicy matching on future resumes.
	Fingerprint *turnFingerprint `json:"turn_fingerprint,omitzero"`
}

// modelOperation 执行一次模型回合。cacheable 是写入缓存前的校验，与 cr 一起决定本次能否查找与写入缓存；
// cacheable 为 nil 时不缓存。
func modelOperation(ctx context.Context, id string, intent json.RawMessage, migSpec *turnMigrationSpec, invoke func(context.Context, func(AgentEvent) error) (*llm.StreamChunk, error), validate, cacheable func(*llm.StreamChunk) error, cr cacheRequest, emit func(AgentEvent) error) (result *llm.StreamChunk, resultErr error) {
	c, metered := budget.FromContext(ctx)
	key := durable.ChildKey(durable.ExecutionKey(ctx), id)
	if (metered || observe.Enabled(ctx) || budget.HasUsageHook(ctx)) && (!durable.HasJournal(ctx) || key == "") {
		key = uuid.NewString()
	}
	ctx, endModel := observe.Start(ctx, observe.Event{Type: "model", Path: id, OperationKey: key})
	replayed := false
	defer func() { endModel(resultErr, replayed) }()
	if err := validateModelBudget(ctx); err != nil {
		return nil, err
	}
	// 每次尝试各占一份预算：同一键不能重复预留，且已登记的用量不可改写。
	resend := 0
	attemptKey := func(n int) string {
		base := key
		if resend > 0 && key != "" {
			base = durable.ChildKey(key, fmt.Sprintf("resend/%d", resend))
		}
		if n == 0 || key == "" {
			return base
		}
		return durable.ChildKey(base, fmt.Sprintf("retry/%d", n))
	}
	lastAttempted, recordedAttempt := -1, -1
	var lastTurn *llm.StreamChunk
	recordUsage := func(n int, turn *llm.StreamChunk, replay bool) error {
		if !metered && !observe.Enabled(ctx) && !budget.HasUsageHook(ctx) {
			return nil
		}
		if !replay && (lastAttempted < 0 || n <= recordedAttempt) {
			return nil
		}
		if !replay {
			recordedAttempt = n
		}
		return publishModelUsage(ctx, key, attemptKey(n), n, turn, replay)
	}
	defer func() {
		if lastAttempted > recordedAttempt {
			resultErr = errors.Join(resultErr, recordUsage(lastAttempted, lastTurn, false))
		}
	}()
	defer recoverPanic("模型调用", &resultErr)
	reserve := func(callCtx context.Context, n int) error {
		if metered {
			return reserveModelBudget(callCtx, c, attemptKey(n))
		}
		return nil
	}
	send := func(callCtx context.Context, n int) (*llm.StreamChunk, bool, error) {
		lastTurn = nil
		lastAttempted = n
		if observe.Enabled(callCtx) {
			in, _ := usage.FromContext(callCtx)
			meta, _ := callCtx.Value(modelMetadataKey{}).(modelMetadata)
			observe.Emit(callCtx, observe.Event{Type: "model_attempt_start", Path: "attempt", OperationKey: attemptKey(n), Usage: &usage.ModelEvidence{Owner: in.Owner, OperationKey: key, AttemptKey: attemptKey(n), Attempt: n, Provider: meta.Provider, Model: meta.Model, Reasoning: meta.Reasoning, ReasoningConfigured: meta.ReasoningConfigured}})
		}
		if counter, ok := ctx.Value(modelScopeKey{}).(*atomic.Int64); ok {
			counter.Add(1)
		}
		if s, _ := ctx.Value(modelCacheScopeKey{}).(*modelCacheScope); s != nil {
			s.sent.Add(1)
		}
		emitted := false
		turn, err := invoke(callCtx, func(event AgentEvent) error {
			emitted = true
			return emit(event)
		})
		lastTurn = turn
		return turn, emitted, err
	}
	// 键在第一次查找前只计算一次，写入时复用；持久路径只在回调内计算，回放不查缓存。
	var entry *modelCacheEntry
	resolved := false
	cached := func() *llm.StreamChunk {
		if !resolved {
			resolved = true
			if cacheable != nil {
				entry = resolveModelCache(ctx, cr)
			}
		}
		if entry == nil {
			return nil
		}
		turn := entry.lookup(ctx, cacheable)
		if turn != nil {
			observe.MarkCached(ctx)
		}
		return turn
	}
	store := func(turn *llm.StreamChunk) {
		if entry != nil {
			entry.store(ctx, turn, cacheable)
		}
	}
	emitCached := func(turn *llm.StreamChunk) error {
		if err := emit(AgentEvent{Type: "step", Step: "model_cached"}); err != nil {
			return err
		}
		if turn.Content != "" {
			return emit(AgentEvent{Type: "text", Delta: turn.Content})
		}
		return nil
	}
	recovery, _ := ctx.Value(requestRecoveryKey{}).(requestRecovery)
	// call 按 RequestError 钩子的决定在同一次模型回合操作内原样重试，持久日志仍只有一条回合记录；返回最后一次发出请求的尝试序号。
	call := func(callCtx context.Context) (*llm.StreamChunk, int, error) {
		if err := reserve(callCtx, 0); err != nil {
			return nil, 0, err
		}
		turn, emitted, err := send(callCtx, 0)
		for n := 1; ; n++ {
			if err == nil || recovery == nil || callCtx.Err() != nil {
				return turn, n - 1, err
			}
			decision, herr := recovery(callCtx, emitted, err)
			switch {
			case herr != nil:
				return turn, n - 1, errors.Join(err, herr)
			case decision == nil:
				return turn, n - 1, err
			case decision.Messages != nil || decision.Client != nil:
				if durable.HasJournal(ctx) {
					return turn, n - 1, errors.Join(err, agentErrors.NewInvalidConfigError("builder", "request_error_recovery", "持久运行中 RequestError 只能原样重试，不能替换消息或客户端"))
				}
				return turn, n - 1, &replanRequest{decision: decision, err: err}
			}
			if e := recordUsage(n-1, turn, false); e != nil {
				return turn, n - 1, errors.Join(err, e)
			}
			if decision.Delay > 0 {
				timer := time.NewTimer(decision.Delay)
				select {
				case <-callCtx.Done():
					timer.Stop()
					return turn, n - 1, errors.Join(err, callCtx.Err())
				case <-timer.C:
				}
			}
			// 额度不足时在发送前停止，保留上一次尝试的结果作为证据。
			if e := reserve(callCtx, n); e != nil {
				return turn, n - 1, errors.Join(err, e)
			}
			retryCtx, endRetry := observe.Start(callCtx, observe.Event{Type: "model_retry", Path: fmt.Sprintf("retry/%d", n), OperationKey: attemptKey(n)})
			turn, emitted, err = send(retryCtx, n)
			endRetry(err, false)
		}
	}
	if !durable.HasJournal(ctx) {
		if turn := cached(); turn != nil {
			return turn, emitCached(turn)
		}
		turn, n, err := call(ctx)
		err = errors.Join(err, recordUsage(n, turn, false))
		if err == nil {
			store(turn)
		}
		return turn, err
	}
	type meteredCore struct {
		Owners []usage.Owner
		Model  modelMetadata
	}
	var (
		meteredEnv       *struct {
			Budget budget.Config
			Owners []usage.Owner
			Model  modelMetadata
		}
		meteredCoreVal   any
		meteredBudgetVal any
	)
	wrapIntent := func(raw json.RawMessage, meta modelMetadata) (json.RawMessage, error) {
		if meteredEnv == nil {
			return raw, nil
		}
		return json.Marshal(struct {
			Original json.RawMessage
			Budget   budget.Config
			Owners   []usage.Owner
			Model    modelMetadata
		}{raw, meteredEnv.Budget, meteredEnv.Owners, meta})
	}
	if metered {
		meta, _ := ctx.Value(modelMetadataKey{}).(modelMetadata)
		cfg := c.Configuration()
		owners := usage.Lineage(ctx)
		meteredEnv = &struct {
			Budget budget.Config
			Owners []usage.Owner
			Model  modelMetadata
		}{Budget: cfg, Owners: owners, Model: meta}
		meteredCoreVal = meteredCore{Owners: owners, Model: meta}
		meteredBudgetVal = cfg
		var err error
		intent, err = wrapIntent(intent, meteredEnv.Model)
		if err != nil {
			return nil, err
		}
	}
	var currentFP *turnFingerprint
	if migSpec != nil {
		var err error
		currentFP, err = computeTurnFingerprint(migSpec.current, meteredCoreVal, meteredBudgetVal)
		if err != nil {
			return nil, err
		}
	}
	attempted, hit := false, false
	policy := durable.OperationPolicy{}
	if resends, _ := ctx.Value(modelResendKey{}).(int); resends > 0 {
		policy = durable.OperationPolicy{MaxAttempts: resends + 1, RetryInterrupted: true}
	}
	if migPolicy, _ := ctx.Value(turnMigrationKey{}).(*TurnMigrationPolicy); migPolicy != nil && migSpec != nil {
		policy.MigrateIntent = func(_ context.Context, stored durable.OperationRecord, _ string) (bool, error) {
			for _, priorFn := range migPolicy.PriorIntents {
				if priorFn == nil {
					continue
				}
				candidate := priorFn(cloneTurnIntent(migSpec.current))
				raw, err := migSpec.encode(candidate)
				if err != nil {
					return false, err
				}
				var candidateMeta modelMetadata
				if meteredEnv != nil {
					candidateMeta = meteredEnv.Model
					if candidate.Provider != "" {
						candidateMeta.Provider = candidate.Provider
					}
					if candidate.Request != nil {
						if candidate.Request.Model != "" {
							candidateMeta.Model = candidate.Request.Model
						}
						if candidate.Request.Reasoning != nil {
							candidateMeta.Reasoning = *candidate.Request.Reasoning
							candidateMeta.ReasoningConfigured = true
						} else if migSpec.current.Request != nil && migSpec.current.Request.Reasoning != nil {
							candidateMeta.Reasoning = usage.ReasoningConfig{}
							candidateMeta.ReasoningConfigured = false
						}
					}
				}
				wrapped, err := wrapIntent(raw, candidateMeta)
				if err != nil {
					return false, err
				}
				if durable.IntentHash(wrapped) == stored.InputHash {
					return true, nil
				}
			}
			if !migPolicy.AllowPromptWording && !migPolicy.AllowToolDescription && !migPolicy.AllowThresholdRelaxation {
				return false, nil
			}
			if currentFP == nil || len(stored.Value) == 0 || string(stored.Value) == "null" {
				return false, nil
			}
			var saved savedTurn
			if err := json.Unmarshal(stored.Value, &saved); err != nil || saved.Fingerprint == nil {
				return false, nil
			}
			if saved.Fingerprint.CoreHash != currentFP.CoreHash {
				return false, nil
			}
			if saved.Fingerprint.PromptHash != currentFP.PromptHash && !migPolicy.AllowPromptWording {
				return false, nil
			}
			if saved.Fingerprint.ToolDescHash != currentFP.ToolDescHash && !migPolicy.AllowToolDescription {
				return false, nil
			}
			if saved.Fingerprint.ThresholdHash != currentFP.ThresholdHash && !migPolicy.AllowThresholdRelaxation {
				return false, nil
			}
			return true, nil
		}
	}
	record, opErr := durable.Do(ctx, id, intent, policy, func(callCtx context.Context) (json.RawMessage, error) {
		attempted = true
		resend = durable.OperationAttempt(callCtx) - 1
		var turn *llm.StreamChunk
		var n int
		var err error
		if turn = cached(); turn != nil {
			hit = true
		} else {
			hit = false
			turn, n, err = call(callCtx)
		}
		if turn == nil {
			return nil, err
		}
		saved := savedTurn{StreamChunk: *turn, Attempt: n, Resend: resend, Cached: hit, Fingerprint: currentFP}
		if meta, ok := ctx.Value(modelMetadataKey{}).(modelMetadata); ok {
			saved.Metadata = &meta
			saved.EvidenceSource = "provider"
		}
		if hit {
			saved.EvidenceSource = "cache"
		}
		saved.Error = nil
		if err == nil && validate != nil {
			err = validate(&saved.StreamChunk)
		}
		data, e := json.Marshal(&saved)
		return data, errors.Join(err, e)
	})
	if record != nil {
		replayed = record.Replayed
	}
	var turn *llm.StreamChunk
	usageAttempt, replayedCache := 0, false
	// Failed operations retain known usage. An intent mismatch is not a replay.
	if record != nil && (opErr == nil || record.Replayed || attempted) && len(record.Value) > 0 && string(record.Value) != "null" {
		var saved savedTurn
		if err := json.Unmarshal(record.Value, &saved); err != nil {
			return nil, errors.Join(opErr, err)
		}
		turn, usageAttempt, resend = &saved.StreamChunk, saved.Attempt, saved.Resend
		if saved.Metadata != nil {
			ctx = context.WithValue(ctx, modelMetadataKey{}, *saved.Metadata)
		}
		if record.Replayed && saved.Cached {
			// 回放命中的记录：照常计入命中并标记 Cached，但它没有预留，不能记账。
			replayedCache = true
			observe.MarkCached(ctx)
			if s, _ := ctx.Value(modelCacheScopeKey{}).(*modelCacheScope); s != nil {
				s.hits.Add(1)
			}
		}
		if record.Replayed {
			source := saved.EvidenceSource
			if source == "" {
				source = "legacy_unknown"
			}
			ctx = context.WithValue(ctx, evidenceSourceKey{}, source)
		}
	}
	if turn != nil && !replayedCache {
		opErr = errors.Join(opErr, recordUsage(usageAttempt, turn, record.Replayed))
	}
	if opErr != nil {
		return turn, opErr
	}
	if turn == nil {
		return nil, agentErrors.Newf(agentErrors.CodeInvalidOutput, "model operation has no result").WithComponent("builder").WithOperation("model_operation")
	}
	if record.Replayed {
		if err := emit(AgentEvent{Type: "step", Step: "model_replayed"}); err != nil {
			return turn, err
		}
		if turn.Content != "" {
			if err := emit(AgentEvent{Type: "text", Delta: turn.Content}); err != nil {
				return turn, err
			}
		}
		return turn, nil
	}
	if hit {
		return turn, emitCached(turn)
	}
	if attempted {
		store(turn)
	}
	return turn, nil
}

func readPlainModelTurn(ctx context.Context, id string, client llm.Client, req *llm.CompletionRequest, emit func(AgentEvent) error) (*llm.StreamChunk, error) {
	return readPlainModelTurnWithIntent(ctx, id, client, req, req, nil, emit)
}

func readPlainModelTurnWithIntent(ctx context.Context, id string, client llm.Client, req, intentReq *llm.CompletionRequest, currentRequest func(context.Context) (*llm.CompletionRequest, error), emit func(AgentEvent) error) (*llm.StreamChunk, error) {
	if err := llm.ValidateReasoningRequest(client, req); err != nil {
		return nil, err
	}

	ctx = withModelMetadata(ctx, client, req)
	ctx = withTokenRequest(ctx, req, nil)
	var intent json.RawMessage
	var migSpec *turnMigrationSpec
	var err error
	if durable.HasJournal(ctx) {
		encode := func(ti TurnIntent) (json.RawMessage, error) {
			return json.Marshal(struct {
				Provider string
				Request  *llm.CompletionRequest
			}{ti.Provider, ti.Request})
		}
		ti := TurnIntent{Provider: string(client.Provider()), Request: intentReq}
		intent, err = encode(ti)
		migSpec = &turnMigrationSpec{current: ti, encode: encode}
	}
	if err != nil {
		return nil, err
	}
	return modelOperation(ctx, id, intent, migSpec, func(callCtx context.Context, emit func(AgentEvent) error) (*llm.StreamChunk, error) {
		current := req
		if currentRequest != nil {
			var e error
			current, e = currentRequest(callCtx)
			if e != nil {
				return nil, e
			}
		}
		// 与工具循环相同：只解析本次发送的副本。
		current, e := resolveImages(callCtx, current)
		if e != nil {
			return nil, e
		}
		stream, e := client.CompleteStream(callCtx, current)
		if e != nil {
			return nil, e
		}
		return readToolTurn(callCtx, stream, emit)
	}, nil, func(turn *llm.StreamChunk) error { return validateDurableTurn(turn, nil, false, false) }, cacheRequest{client: client, req: req}, emit)
}
