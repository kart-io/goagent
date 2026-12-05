package builder

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/middleware"
	"github.com/kart-io/goagent/core/state"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

// Spec declaratively describes an agent to be constructed by Build. Every field
// except Client is optional. Build validates the complete Spec at once and
// returns all configuration problems joined together.
type Spec struct {
	Client          llm.Client
	SystemPrompt    string
	Tools           []interfaces.Tool
	Dispatcher      *tools.Dispatcher
	State           *state.UnifiedState
	Middleware      []middleware.Middleware
	Callbacks       []core.Callback
	Retriever       interfaces.DocumentRetriever
	Retrieval       RetrievalConfig
	Compaction      *contextpolicy.Compaction
	Images          *ImageConfig
	ErrorHandler    func(error) error
	InputSerializer InputSerializer
	Metadata        map[string]any
	Config          AgentConfig
}

// Build constructs and initializes a ConfigurableAgent from a declarative Spec.
func Build(ctx context.Context, spec Spec) (*ConfigurableAgent, error) {
	cfg := DefaultAgentConfig()
	defaultSessionID := cfg.SessionID
	cfgVal := spec.Config
	*cfg = cfgVal
	if cfg.SessionID == "" {
		cfg.SessionID = defaultSessionID
	}
	if spec.Images != nil {
		cfg.images = &imageConfig{resolve: spec.Images.Resolve, policy: spec.Images.Policy}
	}
	if spec.Compaction != nil {
		c := spec.Compaction
		cfg.PreStep = append(slices.Clone(cfg.PreStep), HookRule[PreStepHook]{
			Spec: tools.HookSpec{Name: "compaction", Version: c.Identity(), Owner: "goagent"},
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
			Spec: tools.HookSpec{Name: "compaction/recover", Version: c.Identity(), Owner: "goagent"},
			Hook: func(ctx context.Context, f *RequestFailure) (RequestErrorDecision, error) {
				if !f.Class.ShouldCompress || durable.HasJournal(ctx) {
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
	for _, o := range cfg.Offloads {
		if o == nil {
			continue
		}
		offload := o
		cfg.PreStep = append(slices.Clone(cfg.PreStep), HookRule[PreStepHook]{
			Spec: tools.HookSpec{Name: "offload", Version: offload.Identity(), Owner: "goagent"},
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
	serializer := spec.InputSerializer
	if serializer == nil {
		serializer = &DefaultInputSerializer{}
	}
	b := &specBuilder{
		llmClient:       spec.Client,
		dispatcher:      spec.Dispatcher,
		tools:           slices.Clone(spec.Tools),
		systemPrompt:    spec.SystemPrompt,
		state:           spec.State,
		middlewares:     slices.Clone(spec.Middleware),
		retriever:       spec.Retriever,
		retrievalConfig: spec.Retrieval,
		config:          cfg,
		callbacks:       slices.Clone(spec.Callbacks),
		errorHandler:    spec.ErrorHandler,
		inputSerializer: serializer,
		metadata:        maps.Clone(spec.Metadata),
	}
	if b.metadata == nil {
		b.metadata = make(map[string]any)
	}
	return b.build(ctx)
}
