package builder

import (
	"context"
	"strings"

	"github.com/google/uuid"

	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/usage"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/llm"
)

func (a *ConfigurableAgent) prepareAgentUsage(ctx context.Context) (context.Context, error) {
	c, metered := budget.FromContext(ctx)
	if a.config.AgentID == "" && !metered && !observe.Enabled(ctx) && !budget.HasUsageHook(ctx) {
		return ctx, nil
	}
	id := a.config.AgentID
	if (id != "" || budget.HasUsageHook(ctx)) && len(a.tools) > 0 {
		if _, ok := a.llmClient.(llm.ToolStreamClient); !ok {
			return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "agent usage requires native ToolStreamClient for tool selection")
		}
	}
	if id == "" {
		id = "anonymous"
	}
	if strings.TrimSpace(id) != id || len(id) > 256 {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "invalid AgentID")
	}
	parent, nested := usage.FromContext(ctx)
	runID := observe.RunIDFromContext(ctx)
	if nested {
		if runID != "" && runID != parent.RunID {
			return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "agent observation root conflict")
		}
		runID = parent.RunID
	}
	if metered {
		root := c.Configuration().RootKey
		if runID != "" && runID != root {
			return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "agent budget root conflict")
		}
		runID = root
	}
	if runID == "" {
		runID = uuid.NewString()
	}
	if observe.Enabled(ctx) && observe.RunIDFromContext(ctx) == "" {
		ctx = observe.WithRunID(ctx, runID)
	}
	key := durable.ExecutionKey(ctx)
	if !durable.HasJournal(ctx) || key == "" {
		key = uuid.NewString()
	}
	in := usage.Invocation{Owner: usage.Owner{RunID: runID, AgentID: id, AgentCallKey: key}, VisitID: uuid.NewString()}
	if nested {
		in.ParentAgentCallKey, in.ParentVisitID = parent.AgentCallKey, parent.VisitID
	}
	ctx = usage.WithInvocation(ctx, in)
	if metered {
		if err := c.RegisterAgent(ctx, usage.Lineage(ctx)); err != nil {
			return nil, err
		}
	}
	return ctx, nil
}

type (
	modelMetadataKey struct{}
	modelMetadata    struct {
		Provider, Model     string
		Reasoning           usage.ReasoningConfig `json:",omitzero"`
		ReasoningConfigured bool                  `json:",omitzero"`
	}
)

func withModelMetadata(ctx context.Context, client llm.Client, req *llm.CompletionRequest) context.Context {
	c, _ := budget.FromContext(ctx)
	if !observe.Enabled(ctx) && c == nil && !budget.HasUsageHook(ctx) {
		return ctx
	}
	m := modelMetadata{Provider: string(client.Provider()), Model: "unknown"}
	if req.Model != "" {
		m.Model = req.Model
	} else if named, ok := client.(interface{ ModelName() string }); ok && named.ModelName() != "" {
		m.Model = named.ModelName()
	}
	reasoning := req.Reasoning
	if resolver, ok := client.(interface {
		ResolveReasoning(*llm.CompletionRequest) *usage.ReasoningConfig
	}); ok {
		reasoning = resolver.ResolveReasoning(req)
	}
	if reasoning != nil {
		m.Reasoning, m.ReasoningConfigured = *reasoning, true
	}
	return context.WithValue(ctx, modelMetadataKey{}, m)
}

type evidenceSourceKey struct{}

// publishModelUsage records immutable evidence before notifying optional sinks.
// Replay delivery does not change the original source or revision.
func publishModelUsage(ctx context.Context, operation, key string, attempt int, turn *llm.StreamChunk, replayed bool) error {
	e := usage.Evidence{}
	if turn != nil && turn.Usage != nil {
		e = usage.Evidence{Tokens: turn.Usage.Tokens(), KnownFields: turn.Usage.Fields(), Source: "provider"}
		if source, ok := ctx.Value(evidenceSourceKey{}).(string); ok {
			e.Source = source
		}
	}
	meta, _ := ctx.Value(modelMetadataKey{}).(modelMetadata)
	in, _ := usage.FromContext(ctx)
	notification := usage.ModelEvidence{Owner: in.Owner, OperationKey: operation, AttemptKey: key, Attempt: attempt, Provider: meta.Provider, Model: meta.Model, Evidence: e, Replayed: replayed}
	notification.Reasoning, notification.ReasoningConfigured = meta.Reasoning, meta.ReasoningConfigured
	if turn != nil {
		notification.ResponseModel = turn.ResponseModel
	}
	var err error
	if err = e.Validate(); err != nil {
		notification.Evidence = usage.Evidence{}
		budget.NotifyUsage(ctx, notification, "usage_invalid")
		if observe.Enabled(ctx) {
			observe.Emit(ctx, observe.Event{Type: "model_usage", Path: "usage", OperationKey: key, Replayed: replayed, ErrorKind: "usage_invalid", Usage: &notification})
		}
		code := agentErrors.KindInternal
		if replayed {
			code = agentErrors.KindInvalidInput
		}
		return agentErrors.Wrap(err, code, "模型用量证据无效")
	}
	if c, ok := budget.FromContext(ctx); ok {
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), persistTimeoutFrom(ctx))
		defer cancel()
		var committed usage.Evidence
		committed, err = c.RecordEvidence(saveCtx, key, usage.Lineage(ctx), e)
		if err == nil {
			notification.Evidence = committed
		}
		notification.AccountingCommitted = err == nil
	}
	budget.NotifyUsage(ctx, notification, "")
	if observe.Enabled(ctx) {
		observe.Emit(ctx, observe.Event{Type: "model_usage", Path: "usage", OperationKey: key, Replayed: replayed, Usage: &notification})
	}
	return err
}
