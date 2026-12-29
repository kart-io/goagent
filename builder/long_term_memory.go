package builder

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/logging"
	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
	"github.com/kart-io/goagent/llm"
)

type turnMemoryBinding struct {
	raw  json.RawMessage
	read [][]string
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
	return boundCtx, &turnMemoryBinding{raw: raw, read: read}, nil
}

// deriveHistory 从会话日志推导历史与本轮图片。
func (t *sessionTurn) deriveHistory(events []session.Event) ([]llm.Message, error) {
	history, err := session.DeriveMessages(events)
	if err != nil {
		return nil, err
	}
	t.turnImages, err = sessionTurnImages(events)
	return history, err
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
		a.learnedTurn = start
		return nil
	}
}

// memoryBackfillWindow 限制补登多久以前结束的轮次：任务的去重记录会过期，更早的轮次再登记会重复抽取。
const memoryBackfillWindow = 24 * time.Hour

// backfillMemoryJob 在新一轮开始前补登最近一个已结束的轮次：turn/end 写入后登记失败或进程退出时，
// 只有它的执行键重放才会再次登记，非持久执行没有这个机会。本实例已登记过的不再登记。
// 登记按任务键幂等。补登失败只记警告，不让记忆后端的故障或更换挡住整个会话。
func (a *ConfigurableAgent) backfillMemoryJob(ctx context.Context, id string, events []session.Event) error {
	if a.config.LongTermMemory == nil {
		return nil
	}
	var end *session.Event
	for i := len(events) - 1; i >= 0; i-- {
		ev := &events[i]
		switch {
		case ev.Type == constants.SessionEventRewind:
			return nil // 退回由 RewindableMemory 处理，不恢复被退回的内容。
		case ev.Type == constants.SessionEventTurnEnd && end == nil:
			end = ev
		case ev.Type == constants.SessionEventTurnStart && end != nil:
			if ev.Seq == a.learnedTurn || execscope.Now(ctx).Sub(end.Time) > memoryBackfillWindow {
				return nil
			}
			var start session.TurnStart
			if err := json.Unmarshal(ev.Data, &start); err != nil {
				return fmt.Errorf("会话日志事件 %d：%w", ev.Seq, err)
			}
			var done session.TurnEnd
			if err := json.Unmarshal(end.Data, &done); err != nil {
				return fmt.Errorf("会话日志事件 %d：%w", end.Seq, err)
			}
			if learn := a.memoryJob(id, ev.Seq, done.Aborted, start.Memory); learn != nil {
				if err := learn(ctx, end.Seq); err != nil {
					logging.OrDefault(a.config.Logger).WarnContext(ctx, "补登上一轮的长期记忆任务失败", "session", id, "turn", ev.Seq, "error", err)
				}
			}
			return nil
		}
	}
	return nil
}
