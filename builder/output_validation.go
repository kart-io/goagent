package builder

import (
	"context"
	"errors"

	agentErrors "github.com/kart-io/goagent/errors"
)

// OutputValidator validates the final business output; implementations must be
// read-only and safe to call repeatedly.
type OutputValidator func(context.Context, *AgentOutput) error

func (a *ConfigurableAgent) validateOutput(ctx context.Context, out *AgentOutput) (err error) {
	defer recoverPanic(ctx, "最终输出验收", &err)
	if out == nil {
		return agentErrors.Newf(agentErrors.KindInternal, "最终输出不能为空")
	}
	// 没有验收器时不看 ctx：执行已经完成，随后的取消不丢弃输出。
	for _, validate := range a.config.OutputValidators {
		if err = ctx.Err(); err != nil {
			return err
		}
		if err = validate(ctx, out); err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
	}
	return nil
}

func (a *ConfigurableAgent) outputValidationError(ctx context.Context, err error) error {
	handled := a.handleError(ctx, err)
	if errors.Is(handled, err) {
		return handled
	}
	return errors.Join(err, handled)
}
