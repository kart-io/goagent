package builder

import (
	"context"
	"fmt"
	"unicode/utf8"

	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/llm"
)

// requestSources 给出请求中各消息的来源标签。召回、检索证据与步骤上下文只在本步请求中存在，按位置与正文识别；
// 其余按角色与 Kind 归类。正文为空的证据不参与匹配，历史里与证据同文的消息会被归为 retrieval（已知边界）。
type requestSources struct {
	memoryIndex int
	memoryText  string
	evidence    []llm.Message
	promptCtx   string
}

func (s requestSources) classify(i int, m llm.Message) string {
	switch {
	case s.memoryText != "" && i == s.memoryIndex && m.Content == s.memoryText:
		return "memory"
	case m.Role == constants.RoleSystem:
		return "system"
	case m.Kind == llm.KindAnchor:
		return "anchor"
	case m.Kind == llm.KindSummary:
		return "summary"
	case s.promptCtx != "" && m.Content == s.promptCtx:
		return "prompt_context"
	}
	for _, e := range s.evidence {
		if e.Content != "" && e.Content == m.Content {
			return "retrieval"
		}
	}
	return "history"
}

// buildRequestManifest 把连续同源的消息合并为一段，只统计数量、字符数与估算 Token，不含正文。
func buildRequestManifest(round int, msgs []llm.Message, src requestSources) session.RequestManifest {
	out := session.RequestManifest{Round: round, Segments: []session.ManifestSegment{}}
	for i, m := range msgs {
		source := src.classify(i, m)
		if n := len(out.Segments); n == 0 || out.Segments[n-1].Source != source {
			out.Segments = append(out.Segments, session.ManifestSegment{Source: source})
		}
		seg := &out.Segments[len(out.Segments)-1]
		seg.Messages++
		seg.Chars += utf8.RuneCountInString(m.Content)
		seg.Tokens += contextpolicy.EstimateTokens(m)
	}
	return out
}

// recordRequestManifest 在开启 RecordRequestManifest 且有会话日志时记录本步请求的组成。
// 回放已记录的位置（续写或已完成轮次）不重复写入；写入失败时中止本步，避免日志与实际请求悄悄失配。
func (a *ConfigurableAgent) recordRequestManifest(ctx context.Context, round int, msgs []llm.Message, src requestSources) error {
	if !a.config.RecordRequestManifest {
		return nil
	}
	t := sessionTurnFrom(ctx)
	if t == nil || t.completed || t.resumed > 0 {
		return nil
	}
	if err := t.rec.RecordManifest(ctx, buildRequestManifest(round, msgs, src)); err != nil {
		return fmt.Errorf("会话日志: %w", err)
	}
	return nil
}
