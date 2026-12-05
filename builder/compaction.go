package builder

import (
	"context"
	"fmt"

	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/tools"
)

// WithCompaction installs c as the PreStep hook "compaction" with Version
// c.Identity(): when the conversation exceeds the threshold, older messages
// are replaced with a summary. It also appends the RequestError hook
// "compaction/recover": when a request fails because it exceeds the context,
// it keeps only the most recent exchange, forces one compaction, and retries;
// that retry counts against WithMaxRequestRecoveries, so with the default of 0
// it never runs. It applies only to the
// native tool stream. To let
// the model retrieve compacted originals, register contextpolicy.NewRecallTool
// separately.
func (b *AgentBuilder) WithCompaction(c *contextpolicy.Compaction) *AgentBuilder {
	if c == nil {
		return b
	}
	b.WithPreStep(tools.HookSpec{Name: "compaction", Version: c.Identity(), Owner: "goagent"}, func(ctx context.Context, step *Step) (PreStepResult, error) {
		messages, err := c.Reduce(ctx, step.Messages, step.Inputs)
		if err != nil {
			return PreStepResult{}, fmt.Errorf("压缩对话: %w", err)
		}
		step.Messages = messages
		return PreStepResult{}, nil
	})
	b.WithRequestError(tools.HookSpec{Name: "compaction/recover", Version: c.Identity(), Owner: "goagent"}, func(ctx context.Context, f *RequestFailure) (RequestErrorDecision, error) {
		if !f.Class.ShouldCompress || durable.HasJournal(ctx) {
			return RequestErrorDecision{}, nil
		}
		messages, changed, err := c.Recover(ctx, f.Messages)
		if err != nil || !changed {
			return RequestErrorDecision{}, err
		}
		return RequestErrorDecision{Action: RequestRetry, Messages: messages}, nil
	})
	return b
}
