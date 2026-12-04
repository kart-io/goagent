package builder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools/toolargs"
)

// ToolIntentDefinition is the tool metadata included in a durable model turn
// intent.
type ToolIntentDefinition struct {
	Name        string `json:"Name"`
	Description string `json:"Description"`
	Schema      string `json:"Schema"`
}

// TurnIntent is the normalized model-turn payload hashed into durable
// operation intents. Hosts may inspect or transform a copy in
// TurnMigrationPolicy.PriorIntents to match completed turns written by a prior
// deployment.
type TurnIntent struct {
	Provider string
	Request  *llm.CompletionRequest
	Tools    []ToolIntentDefinition
}

// TurnMigrationPolicy declares which non-structural differences are accepted
// when replaying an already-completed durable model turn (model/turn/* or
// model/answer/*). Structural changes (different Provider, Model, Reasoning,
// tool set, tool schemas, or non-system conversation turns) are always refused
// unless explicitly matched by PriorIntents.
type TurnMigrationPolicy struct {
	// AllowPromptWording accepts completed turns whose system prompt wording
	// changed while the structural fingerprint matches.
	AllowPromptWording bool
	// AllowToolDescription accepts completed turns whose tool descriptions
	// changed while tool names and schemas remain identical.
	AllowToolDescription bool
	// AllowThresholdRelaxation accepts completed turns when non-structural
	// decoding thresholds (MaxTokens, Temperature, TopP, Stop) changed.
	AllowThresholdRelaxation bool
	// PriorIntents lists host functions that map the current TurnIntent back to
	// a prior version's TurnIntent. If any candidate produces a durable intent
	// hash matching the stored completed record, replay is accepted.
	PriorIntents []func(TurnIntent) TurnIntent
}

type turnMigrationKey struct{}

// withTurnMigration 与 withInterruptedModelResend 一样由每条请求路径安装，子 Agent 不继承。
func withTurnMigration(ctx context.Context, policy *TurnMigrationPolicy) context.Context {
	return context.WithValue(ctx, turnMigrationKey{}, policy)
}

type turnFingerprint struct {
	CoreHash      string `json:"core_hash,omitempty"`
	PromptHash    string `json:"prompt_hash,omitempty"`
	ToolDescHash  string `json:"tool_desc_hash,omitempty"`
	ThresholdHash string `json:"threshold_hash,omitempty"`
}

type turnMigrationSpec struct {
	current TurnIntent
	encode  func(TurnIntent) (json.RawMessage, error)
}

func cloneTurnIntent(in TurnIntent) TurnIntent {
	out := TurnIntent{
		Provider: in.Provider,
		Tools:    slices.Clone(in.Tools),
	}
	if in.Request != nil {
		reqCopy := *in.Request
		reqCopy.Reasoning = in.Request.Reasoning.Clone()
		reqCopy.Messages = slices.Clone(in.Request.Messages)
		for i := range reqCopy.Messages {
			reqCopy.Messages[i].ToolCalls = slices.Clone(reqCopy.Messages[i].ToolCalls)
			reqCopy.Messages[i].Images = slices.Clone(reqCopy.Messages[i].Images)
		}
		reqCopy.Stop = slices.Clone(in.Request.Stop)
		out.Request = &reqCopy
	}
	return out
}

func computeTurnFingerprint(ti TurnIntent, meteredCore, meteredThreshold any) (*turnFingerprint, error) {
	type toolCore struct {
		Name   string
		Schema string
	}
	toolCores := make([]toolCore, len(ti.Tools))
	toolDescs := make([]string, len(ti.Tools))
	for i, t := range ti.Tools {
		toolCores[i] = toolCore{Name: t.Name, Schema: t.Schema}
		toolDescs[i] = t.Description
	}
	var (
		model     string
		reasoning any
		roles     []string
		nonSystem []llm.Message
		sysMsgs   []llm.Message
		threshold any
	)
	if ti.Request != nil {
		model = ti.Request.Model
		reasoning = ti.Request.Reasoning
		roles = make([]string, len(ti.Request.Messages))
		for i, m := range ti.Request.Messages {
			roles[i] = m.Role
			if m.Role == "system" {
				sysMsgs = append(sysMsgs, m)
			} else {
				nonSystem = append(nonSystem, m)
			}
		}
		threshold = struct {
			Temperature float64
			MaxTokens   int
			Stop        []string
			TopP        float64
			Budget      any
		}{ti.Request.Temperature, ti.Request.MaxTokens, ti.Request.Stop, ti.Request.TopP, meteredThreshold}
	} else if meteredThreshold != nil {
		threshold = meteredThreshold
	}
	hashOf := func(v any) (string, error) {
		raw, err := json.Marshal(v)
		if err != nil {
			return "", err
		}
		return durable.IntentHash(raw), nil
	}
	coreHash, err := hashOf(struct {
		Provider  string
		Model     string
		Reasoning any
		Tools     []toolCore
		Roles     []string
		Messages  []llm.Message
		Metered   any
	}{ti.Provider, model, reasoning, toolCores, roles, nonSystem, meteredCore})
	if err != nil {
		return nil, err
	}
	promptHash, err := hashOf(sysMsgs)
	if err != nil {
		return nil, err
	}
	toolDescHash, err := hashOf(toolDescs)
	if err != nil {
		return nil, err
	}
	thresholdHash, err := hashOf(threshold)
	if err != nil {
		return nil, err
	}
	return &turnFingerprint{
		CoreHash:      coreHash,
		PromptHash:    promptHash,
		ToolDescHash:  toolDescHash,
		ThresholdHash: thresholdHash,
	}, nil
}

// allowEmpty 为真时，正常结束的空回答按已完成记录，由调用方重问。
// recall 是本步的召回消息：意图中按 recallIntent 换成占位消息。
func readJournaledTurn(ctx context.Context, round int, client llm.Client, req *llm.CompletionRequest, tools []interfaces.Tool, allowEmpty, feedback bool, recall recallSlot, emit func(AgentEvent) error) (*llm.StreamChunk, error) {
	if err := llm.ValidateReasoningRequest(client, req); err != nil {
		return nil, err
	}

	ctx = withModelMetadata(ctx, client, req)
	ctx = withTokenRequest(ctx, req, tools)
	invoke := func(callCtx context.Context, emit func(AgentEvent) error) (*llm.StreamChunk, error) {
		// 图片只在真实发送的副本中解析：意图与缓存键已由 req 中的引用算出，回放不会走到这里。
		sent, err := resolveImages(callCtx, req)
		if err != nil {
			return nil, err
		}
		var stream <-chan *llm.StreamChunk
		if native, ok := client.(llm.ToolStreamClient); ok {
			stream, err = native.CompleteToolsStream(callCtx, sent, tools)
		} else {
			stream, err = client.CompleteStream(callCtx, sent)
		}
		if err != nil {
			return nil, err
		}
		return readToolTurn(callCtx, stream, emit)
	}
	// 反馈模式下未提供的工具与非法参数同样不写入缓存。
	cacheable := func(turn *llm.StreamChunk) error { return validateDurableTurn(turn, tools, false, false) }
	cr := cacheRequest{client: client, req: req, tools: tools}
	if !durable.HasJournal(ctx) {
		return modelOperation(ctx, fmt.Sprintf("model/turn/%d", round), nil, nil, invoke, nil, cacheable, cr, emit)
	}
	definitions := make([]ToolIntentDefinition, 0, len(tools))
	for _, tool := range tools {
		definitions = append(definitions, ToolIntentDefinition{Name: tool.Name(), Description: tool.Description(), Schema: tool.ArgsSchema()})
	}
	normalized := *req
	normalized.Messages = recallIntent(req.Messages, recall)
	encode := func(ti TurnIntent) (json.RawMessage, error) {
		return json.Marshal(struct {
			Provider string
			Request  *llm.CompletionRequest
			Tools    []ToolIntentDefinition
		}{ti.Provider, ti.Request, ti.Tools})
	}
	ti := TurnIntent{Provider: string(client.Provider()), Request: &normalized, Tools: definitions}
	intent, err := encode(ti)
	if err != nil {
		return nil, err
	}
	return modelOperation(ctx, fmt.Sprintf("model/turn/%d", round), intent, &turnMigrationSpec{current: ti, encode: encode}, invoke, func(turn *llm.StreamChunk) error { return validateDurableTurn(turn, tools, allowEmpty, feedback) }, cacheable, cr, emit)
}

// feedback 为真时未提供的工具与非 JSON 参数照常提交，由工具循环交还模型。
func validateDurableTurn(turn *llm.StreamChunk, tools []interfaces.Tool, allowEmpty, feedback bool) error {
	if turn.FinishReason != "stop" && turn.FinishReason != "tool_calls" {
		return agentErrors.Newf(agentErrors.CodeInvalidOutput, "incomplete model turn").WithComponent("builder").WithOperation("validate_durable_turn")
	}
	if allowEmpty && isEmptyAnswer(turn) {
		return nil
	}
	if len(turn.ToolCalls) == 0 {
		if turn.FinishReason == "tool_calls" || strings.TrimSpace(turn.Content) == "" {
			return agentErrors.Newf(agentErrors.CodeInvalidOutput, "model returned no final answer or tool calls").WithComponent("builder").WithOperation("validate_durable_turn")
		}
		return nil
	}
	known, ids, byName := map[string]*jsonschema.Resolved{}, map[string]bool{}, map[string]interfaces.Tool{}
	for _, t := range tools {
		byName[t.Name()] = t
		var schema jsonschema.Schema
		if err := json.Unmarshal([]byte(t.ArgsSchema()), &schema); err != nil {
			return agentErrors.Newf(agentErrors.CodeInvalidConfig, "invalid tool schema %q", t.Name()).WithComponent("builder").WithOperation("validate_durable_turn")
		}
		resolved, err := schema.Resolve(nil)
		if err != nil {
			return fmt.Errorf("invalid tool schema %q: %w", t.Name(), err)
		}
		known[t.Name()] = resolved
	}
	for _, call := range turn.ToolCalls {
		// 错误文本只返回给调用方，日志只记录 FailureKind。
		name := call.Function.Name
		switch {
		case call.ID == "":
			return agentErrors.Newf(agentErrors.CodeInvalidOutput, "模型返回的工具 %q 调用缺少 ID", name).WithComponent("builder").WithOperation("validate_durable_turn")
		case ids[call.ID]:
			return agentErrors.Newf(agentErrors.CodeInvalidOutput, "模型返回的工具 %q 调用 ID 重复", name).WithComponent("builder").WithOperation("validate_durable_turn")
		case known[name] == nil:
			if feedback {
				ids[call.ID] = true
				continue
			}
			return agentErrors.Newf(agentErrors.CodeInvalidOutput, "模型请求了未提供的工具 %q", name).WithComponent("builder").WithOperation("validate_durable_turn")
		}
		args, ok := toolargs.Parse(call.Function.Arguments)
		if !ok {
			if feedback {
				ids[call.ID] = true
				continue
			}
			return agentErrors.Newf(agentErrors.CodeInvalidOutput, "模型返回的工具 %q 参数不是 JSON 对象", name).WithComponent("builder").WithOperation("validate_durable_turn")
		}
		// 工具会把参数错误作为结果交还模型时，回合照常提交。
		if !interfaces.DescribeTool(byName[call.Function.Name]).ReturnArgErrors {
			if err := toolargs.Validate(known[call.Function.Name], args); err != nil {
				return fmt.Errorf("model returned invalid arguments for %q: %w", call.Function.Name, err)
			}
		}
		ids[call.ID] = true
	}
	return nil
}

// scopeDurableExecution runs before middleware, retrieval and model calls so
// unsupported paths cannot silently bypass journaling or consume paid requests.
func (a *ConfigurableAgent) scopeDurableExecution(ctx context.Context) (context.Context, error) {
	if !durable.HasJournal(ctx) {
		return ctx, nil
	}
	if len(a.tools) > 0 {
		if _, ok := a.llmClient.(llm.ToolStreamClient); !ok {
			return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "durable tools require llm.ToolStreamClient; legacy tool selection is not journaled").WithComponent("builder").WithOperation("scope_durable_execution")
		}
		for _, tool := range a.tools {
			if !interfaces.DescribeTool(tool).DurableCalls {
				return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "durable tool %q requires a journaled adapter such as Dispatcher.Tools", tool.Name()).WithComponent("builder").WithOperation("scope_durable_execution")
			}
		}
	}
	scope := a.config.DurableScope
	if strings.TrimSpace(scope) == "" || strings.TrimSpace(scope) != scope {
		return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "durable Agent requires a nonempty stable DurableScope; use WithDurableScope").WithComponent("builder").WithOperation("scope_durable_execution")
	}
	// Do not silently move an old unscoped run to new keys: that would rerun
	// completed tools under different idempotency keys.
	for _, id := range []string{"model/turn/0", "model/answer/0"} {
		if _, err := durable.InspectOperation(ctx, id); err == nil {
			return nil, agentErrors.Newf(agentErrors.CodeStateValidation, "unscoped checkpoint exists; reconcile its effects and migrate the workflow version before using DurableScope").WithComponent("builder").WithOperation("scope_durable_execution")
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	ctx = context.WithValue(ctx, hostExecutionKey{}, durable.ExecutionKey(ctx))
	return durable.WithExecutionKey(ctx, durable.ChildKey(durable.ExecutionKey(ctx), "agent/"+scope)), nil
}

// hostExecutionKey 保存宿主传入的执行键（DurableScope 派生之前），会话日志据此记录可直接用于恢复与重放的键。
type hostExecutionKey struct{}
