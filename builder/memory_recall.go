package builder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/internal/execscope"
	"github.com/kart-io/goagent/llm"
)

// recallSlot 是一步请求中的召回消息：实际请求带正文，持久意图中换成由日志子集决定的占位消息，
// 使意图只由日志决定，恢复时引用被删除、召回消息消失也不改变意图。
type recallSlot struct {
	// snapshot 与 refs 固定本步采用的引用，纯聊天实际发送前按它们重新还原。
	snapshot json.RawMessage
	refs     json.RawMessage
	// text 是插入请求的召回消息正文，为空时请求中没有召回消息。
	text string
	// placeholder 是意图中代替召回消息的内容；日志中本步的引用子集为空时为空。
	placeholder string
	// index 是召回消息在组装后请求中的位置；Request 钩子之后可能偏移，只作首选位置。
	index int
}

// snapshotRecall 在 PreStep 之前以本轮输入（末尾 inputs 条消息）召回；持久运行中只把引用记入 memory/recall。
func (a *ConfigurableAgent) snapshotRecall(ctx context.Context, messages []llm.Message, inputs int) (json.RawMessage, error) {
	m := a.config.LongTermMemory
	if m == nil || inputs <= 0 {
		return nil, nil
	}
	var query []string
	for _, msg := range messages[max(len(messages)-inputs, 0):] {
		query = append(query, msg.Content)
	}
	s, err := journaled(ctx, "memory/recall", func(context.Context) (json.RawMessage, error) {
		raw, err := m.SnapshotRecall(ctx, strings.Join(query, "\n"))
		return json.RawMessage(raw), err
	})
	if err != nil {
		return nil, fmt.Errorf("召回长期记忆: %w", err)
	}
	return s, nil
}

// hydrateRecall 还原第 round 步的召回块，持久运行中把采用的引用子集记入 memory/use/<round>。
// 回放时按日志中的子集宽松还原：已删除的项不再发送。
func (a *ConfigurableAgent) hydrateRecall(ctx context.Context, s json.RawMessage, round int) (recallSlot, error) {
	if len(s) == 0 {
		return recallSlot{}, nil
	}
	m := a.config.LongTermMemory
	var freshText string
	var freshDigest string
	freshReady := false
	refs, err := journaled(ctx, fmt.Sprintf("memory/use/%d", round), func(context.Context) (json.RawMessage, error) {
		text, adopted, digest, err := m.HydrateRecall(ctx, s, nil)
		if err != nil {
			return nil, err
		}
		freshText, freshDigest, freshReady = text, digest, true
		return json.RawMessage(adopted), nil
	})
	if err != nil {
		return recallSlot{}, fmt.Errorf("还原长期记忆: %w", err)
	}
	if !freshReady {
		text, _, digest, err := m.HydrateRecall(ctx, s, refs)
		if err != nil {
			return recallSlot{}, fmt.Errorf("还原长期记忆: %w", err)
		}
		freshText, freshDigest = text, digest
	}
	slot := recallSlot{text: freshText, snapshot: s, refs: refs}
	// 重放时 digest 按记录的引用计算：原执行采用过条目，即使条目已删除也照样打污点。
	if freshText != "" || freshDigest != "" {
		a.taintContext(ctx, ContextSourceMemory)
	}
	if freshDigest != "" {
		slot.placeholder = m.RecallPrefix() + freshDigest
	}
	return slot, nil
}

// recallIntent 返回意图使用的消息：去掉召回消息，子集非空时在原位置放占位消息。
// 先认 slot.index 处的召回正文，用户原文与召回同文时不误删；钩子增删消息使位置偏移时，退回按正文从后往前找（召回在本轮输入之后）。
// 都找不到（钩子改写了召回）就保留正文，让意图不一致显式报冲突。
func recallIntent(msgs []llm.Message, slot recallSlot) []llm.Message {
	if slot.text == "" && slot.placeholder == "" {
		return msgs
	}
	out := slices.Clone(msgs)
	at := min(slot.index, len(out))
	if slot.text != "" {
		isRecall := func(m llm.Message) bool { return m.Role == constants.RoleUser && m.Content == slot.text }
		i := at
		if i == len(out) || !isRecall(out[i]) {
			for i = len(out) - 1; i >= 0 && !isRecall(out[i]); i-- {
			}
		}
		if i >= 0 {
			at, out = i, slices.Delete(out, i, i+1)
		}
	}
	if slot.placeholder != "" {
		out = slices.Insert(out, at, llm.UserMessage(slot.placeholder))
	}
	return out
}

// plainRecallSlot 核对新协议的操作顺序；首次请求先记召回引用，恢复时只还原该快照。
func (a *ConfigurableAgent) plainRecallSlot(ctx context.Context, messages []llm.Message) (recallSlot, error) {
	if durable.HasJournal(ctx) {
		if _, err := durable.InspectOperation(ctx, "memory/recall"); errors.Is(err, os.ErrNotExist) {
			for _, id := range []string{"memory/use/0", "model/answer/0"} {
				if _, err := durable.InspectOperation(ctx, id); err == nil {
					return recallSlot{}, agentErrors.Newf(agentErrors.KindInvalidInput, "纯聊天轮次已记录 %s，却缺少 memory/recall", id)
				} else if !errors.Is(err, os.ErrNotExist) {
					return recallSlot{}, err
				}
			}
		} else if err != nil {
			return recallSlot{}, err
		}
	}
	snapshot, err := a.snapshotRecall(ctx, messages, 1)
	if err != nil {
		return recallSlot{}, err
	}
	return a.hydrateRecall(ctx, snapshot, 0)
}

// withPlainRecall 为一次请求追加低信任消息，不修改会话历史。
func withPlainRecall(messages []llm.Message, text string) []llm.Message {
	if text == "" {
		return messages
	}
	return append(slices.Clone(messages), llm.UserMessage(text))
}

// taintContext 把非可信来源记为本次运行的污点：之后调用非只读工具需要审批。
func (a *ConfigurableAgent) taintContext(ctx context.Context, src ContextSource) {
	if !slices.Contains(a.config.TrustedSources, src) {
		label := "source:" + string(src)
		a.state.AddTaint(label)
		execscope.RecordTaint(ctx, label)
	}
}
