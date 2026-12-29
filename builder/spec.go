package builder

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/google/uuid"

	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/logging"
	"github.com/kart-io/goagent/core/middleware"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

// Built-in framework hook names and owner identifier.
const (
	OwnerGoAgent          = "goagent"
	HookCompaction        = "compaction"
	HookCompactionRecover = "compaction/recover"
	HookOffload           = "offload"
)

// Spec declaratively describes an agent to be constructed by Build. Every field
// except Client is optional. Build validates the complete Spec at once and
// returns all configuration problems joined together.
type Spec struct {
	Client       llm.Client
	SystemPrompt string
	Tools        []interfaces.Tool
	Dispatcher   *tools.Dispatcher
	// ToolOverrides confirms, by tool name, the governance metadata of bare
	// tools in Tools (those no tools.Dispatcher governs). Only an override can
	// make a tool ReadOnly or ConcurrentSafe, and Build fails for a bare tool
	// that no override confirms ReadOnly: register such a tool in a
	// Dispatcher instead. An override replaces the tool's claims as a whole, so
	// set UntrustedOutput when its results come from outside the host.
	ToolOverrides map[string]tools.MetadataOverride
	State         *state.UnifiedState
	Middleware    []middleware.Middleware
	Retriever     interfaces.DocumentRetriever
	Retrieval     RetrievalConfig
	Compaction    *contextpolicy.Compaction
	Images        *ImageConfig
	// ErrorHandler wraps or replaces an execution error before the run returns
	// it. It cannot clear one: when it returns nil the original error is kept.
	// To recover from a failure with an answer, use a middleware instead.
	ErrorHandler    func(error) error
	InputSerializer InputSerializer
	Metadata        map[string]any
	Identity        IdentityConfig
	Loop            LoopConfig
	Model           ModelConfig
	Context         ContextConfig
	Hooks           HooksConfig
	Output          OutputConfig
}

// Build constructs and initializes a ConfigurableAgent from a declarative Spec.
func Build(ctx context.Context, spec Spec) (*ConfigurableAgent, error) {
	cfg := &agentConfig{
		IdentityConfig: spec.Identity,
		LoopConfig:     spec.Loop,
		ModelConfig:    spec.Model,
		ContextConfig:  spec.Context,
		HooksConfig:    spec.Hooks,
		OutputConfig:   spec.Output,
	}
	var specErrs []error
	if view, ok := execscope.Find[interface{ SessionLog() session.Store }](ctx); ok {
		if scopeLog := view.SessionLog(); scopeLog != nil {
			switch {
			case cfg.SessionLog != nil && !reflect.ValueOf(cfg.SessionLog).Comparable():
				// 含切片等字段的值类型用 == 比较会 panic，也无法证明与作用域的存储是同一个。
				specErrs = append(specErrs, agentErrors.Newf(agentErrors.KindInvalidConfig, "builder: Spec.Context.SessionLog 的类型 %T 不可比较，无法确认与 execution.Scope.SessionLog 相同：请改用指针，或不设置 Spec.Context.SessionLog", cfg.SessionLog))
			case cfg.SessionLog != nil && cfg.SessionLog != scopeLog:
				specErrs = append(specErrs, agentErrors.New(agentErrors.KindInvalidConfig, "builder: Spec.Context.SessionLog 与 execution.Scope.SessionLog 冲突"))
			default:
				cfg.SessionLog = scopeLog
			}
		}
	}
	if cfg.Logger == nil {
		if view, ok := execscope.Find[interface{ Logger() logging.Logger }](ctx); ok {
			cfg.Logger = view.Logger()
		}
	}
	boundSession, sessionFrom := cfg.SessionID, sessionDeclared
	if cfg.SessionID == "" {
		if sid := tools.SessionIDFrom(ctx); sid != "" {
			cfg.SessionID = sid
			boundSession, sessionFrom = sid, sessionInherited
			if execscope.SessionPending(ctx) {
				sessionFrom = sessionDefault
			}
		} else {
			cfg.SessionID = "session-" + uuid.NewString()
			sessionFrom = sessionDefault
		}
	}
	if spec.Images != nil {
		cfg.images = &imageConfig{resolve: spec.Images.Resolve, policy: spec.Images.Policy}
	}
	if spec.Compaction != nil {
		c := spec.Compaction
		cfg.PreStep = append(slices.Clone(cfg.PreStep), HookRule[PreStepHook]{
			Spec: tools.HookSpec{Name: HookCompaction, Version: c.Identity(), Owner: OwnerGoAgent},
			Hook: func(ctx context.Context, step *Step) (PreStepResult, error) {
				messages, err := c.Reduce(ctx, step.Messages, step.Inputs)
				if err != nil {
					return PreStepResult{}, fmt.Errorf("压缩对话: %w", err)
				}
				step.Messages = messages
				return PreStepResult{}, nil
			},
		})
		cfg.RequestErrorHooks = append(slices.Clone(cfg.RequestErrorHooks), HookRule[RequestErrorHook]{
			Spec: tools.HookSpec{Name: HookCompactionRecover, Version: c.Identity(), Owner: OwnerGoAgent},
			Hook: func(ctx context.Context, f *RequestFailure) (RequestErrorDecision, error) {
				// 已输出的片段无法撤回，压缩后重试会让调用方收到重复内容。
				if !f.Class.ShouldCompress || f.Emitted || durable.HasJournal(ctx) {
					return RequestErrorDecision{}, nil
				}
				messages, changed, err := c.Recover(ctx, f.Messages)
				if err != nil || !changed {
					return RequestErrorDecision{}, err
				}
				return RequestErrorDecision{Action: RequestRetry, Messages: messages}, nil
			},
		})
	}
	if len(cfg.Offloads) > 0 {
		cfg.PreStep = slices.Clone(cfg.PreStep)
		offloadIndex := 0
		for _, o := range cfg.Offloads {
			if o == nil {
				continue
			}
			offload := o
			name := HookOffload
			if offloadIndex > 0 {
				name = fmt.Sprintf("%s/%d", HookOffload, offloadIndex)
			}
			offloadIndex++
			cfg.PreStep = append(cfg.PreStep, HookRule[PreStepHook]{
				Spec: tools.HookSpec{Name: name, Version: offload.Identity(), Owner: OwnerGoAgent},
				Hook: func(ctx context.Context, step *Step) (PreStepResult, error) {
					messages, err := offload.Reduce(ctx, step.Messages, step.Final)
					if err != nil {
						return PreStepResult{}, err
					}
					step.Messages = messages
					return PreStepResult{}, nil
				},
			})
		}
	}
	serializer := spec.InputSerializer
	if serializer == nil {
		serializer = &DefaultInputSerializer{}
	}
	b := &specBuilder{
		llmClient:       spec.Client,
		dispatcher:      spec.Dispatcher,
		tools:           slices.Clone(spec.Tools),
		toolOverrides:   maps.Clone(spec.ToolOverrides),
		systemPrompt:    spec.SystemPrompt,
		state:           spec.State,
		middlewares:     slices.Clone(spec.Middleware),
		retriever:       spec.Retriever,
		retrievalConfig: spec.Retrieval,
		config:          cfg,
		boundSession:    boundSession,
		sessionFrom:     sessionFrom,
		errorHandler:    spec.ErrorHandler,
		inputSerializer: serializer,
		metadata:        maps.Clone(spec.Metadata),
		specErrs:        specErrs,
	}
	if b.metadata == nil {
		b.metadata = make(map[string]any)
	}
	return b.build(ctx)
}
