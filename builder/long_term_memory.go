package builder

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
)

type turnMemoryBinding struct {
	raw          json.RawMessage
	read         [][]string
	recallPrefix string
}

func (b *specBuilder) validateLongTermMemory() error {
	if isNilValue(b.config.LongTermMemory) {
		b.config.LongTermMemory = nil
	}
	if b.config.LongTermMemory == nil {
		return nil
	}
	if b.config.SessionLog == nil {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "builder", "long_term_memory", "长期记忆需要配置 Spec.Context.SessionLog：抽取任务从会话日志读取轮次")
	}
	return nil
}

// turnMemory 返回本轮的记忆绑定与派生上下文：stored 非空时是已记录的绑定（恢复的轮次），核对宿主的命名空间未变；
// 否则按宿主当前的绑定生成。未配置长期记忆时返回原 ctx 与 nil。
func (a *ConfigurableAgent) turnMemory(ctx context.Context, stored json.RawMessage) (context.Context, *turnMemoryBinding, error) {
	m := a.config.LongTermMemory
	if m == nil {
		return ctx, nil, nil
	}
	boundCtx, raw, read, err := m.BindTurn(ctx, stored)
	if err != nil {
		return ctx, nil, err
	}
	return boundCtx, &turnMemoryBinding{raw: raw, read: read, recallPrefix: m.RecallPrefix()}, nil
}

// deriveHistory 从会话日志推导历史；配置长期记忆时去掉升级前写入历史的召回块。
func (t *sessionTurn) deriveHistory(events []session.Event) ([]llm.Message, error) {
	history, err := session.DeriveMessages(events)
	if err != nil {
		return nil, err
	}
	if t.turnImages, err = sessionTurnImages(events); err != nil || t.memory == nil || t.memory.recallPrefix == "" {
		return history, err
	}
	return slices.DeleteFunc(history, func(msg llm.Message) bool {
		return msg.Role == constants.RoleUser && strings.HasPrefix(msg.Content, t.memory.recallPrefix)
	}), nil
}

// memoryJob 返回在轮次结束后按绑定 raw 登记抽取任务的回调；未配置长期记忆或没有绑定时为 nil。
func (a *ConfigurableAgent) memoryJob(sessionID string, start int64, aborted bool, raw json.RawMessage) func(context.Context, int64) error {
	m := a.config.LongTermMemory
	if m == nil || len(raw) == 0 {
		return nil
	}
	binding := slices.Clone(raw)
	return func(ctx context.Context, end int64) error {
		err := m.EnqueueTurn(ctx, interfaces.MemoryTurnJob{
			Key:     sessionID + "/" + strconv.FormatInt(start, 10),
			Session: sessionID,
			From:    start,
			To:      end,
			Aborted: aborted,
			Turn:    binding,
		})
		if err != nil {
			return fmt.Errorf("登记长期记忆任务: %w", err)
		}
		return nil
	}
}
