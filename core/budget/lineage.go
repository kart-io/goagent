package budget

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/kart-io/goagent/core/usage"
	agentErrors "github.com/kart-io/goagent/errors"
)

// LineageLimit caps the usage of one branch of the agent call tree. Prefix is
// a path of agent IDs from the root agent; every call whose lineage starts with
// it, including all descendants, counts against the same limit, so repeated
// calls of one agent accumulate. Each limit means "unlimited" when 0. The root
// limits of Config still apply to the same requests. An agent without an ID
// appears in the path as "anonymous"; a Prefix that matches nothing limits
// nothing.
type LineageLimit struct {
	Prefix []string
	// MaxModelRequests caps model requests reserved in the branch.
	MaxModelRequests int `json:",omitzero"`
	// MaxReservedTokens caps reserved tokens in the branch; it requires
	// Config.MaxReservedTokens, which makes every request carry an estimate.
	MaxReservedTokens int `json:",omitzero"`
	// MaxAgentCalls caps agent call nodes in the branch, the prefix itself included.
	MaxAgentCalls int `json:",omitzero"`
}

func cloneLimits(limits []LineageLimit) []LineageLimit {
	if len(limits) == 0 {
		return nil
	}
	out := slices.Clone(limits)
	for i := range out {
		out[i].Prefix = slices.Clone(out[i].Prefix)
	}
	return out
}

func validateLimits(c Config) error {
	for i, l := range c.LineageLimits {
		if len(l.Prefix) == 0 || slices.Contains(l.Prefix, "") || l.MaxModelRequests < 0 || l.MaxReservedTokens < 0 || l.MaxAgentCalls < 0 {
			return agentErrors.Newf(agentErrors.KindInvalidConfig, "分支限额需要非空的 AgentID 路径与非负限额")
		}
		if l.MaxReservedTokens > 0 && c.MaxReservedTokens == 0 {
			return agentErrors.Newf(agentErrors.KindInvalidConfig, "分支限 Token 时须同时设置根级 MaxReservedTokens")
		}
		if slices.ContainsFunc(c.LineageLimits[:i], func(o LineageLimit) bool { return slices.Equal(o.Prefix, l.Prefix) }) {
			return agentErrors.Newf(agentErrors.KindInvalidConfig, "分支限额的路径重复：%s", strings.Join(l.Prefix, "/"))
		}
	}
	return nil
}

func hasPrefix(chain []usage.Owner, prefix []string) bool {
	return len(chain) >= len(prefix) && slices.EqualFunc(chain[:len(prefix)], prefix, func(o usage.Owner, id string) bool { return o.AgentID == id })
}

// savedChain 还原账本里一个调用节点的根到自身链；validateAttribution 已保证无环且祖先齐全。
func savedChain(calls map[string]usage.Owner, key string) []usage.Owner {
	var chain []usage.Owner
	for o, ok := calls[key]; ok; o, ok = calls[o.ParentAgentCallKey] {
		chain = append(chain, o)
	}
	slices.Reverse(chain)
	return chain
}

// UnmatchedLineage returns the Config.LineageLimits prefixes that no recorded
// agent call has matched so far. A prefix that matches nothing limits nothing,
// so a non-empty result after a run usually means a misspelled agent ID. Hosts
// call it when a run ends; the result is in Config order and each prefix is a
// copy.
func (c *Controller) UnmatchedLineage(ctx context.Context) (out [][]string, err error) {
	err = c.transaction(ctx, false, func(l *ledger) error {
		chains := make([][]usage.Owner, 0, len(l.AgentCalls))
		for key := range l.AgentCalls {
			chains = append(chains, savedChain(l.AgentCalls, key))
		}
		for _, limit := range c.config.LineageLimits {
			if !slices.ContainsFunc(chains, func(chain []usage.Owner) bool { return hasPrefix(chain, limit.Prefix) }) {
				out = append(out, slices.Clone(limit.Prefix))
			}
		}
		return nil
	})
	return
}

func lineageExceeded(prefix []string, dimension string, limit int) error {
	return fmt.Errorf("%w：分支 %s 的%s超过上限 %d", ErrLineageBudgetExceeded, strings.Join(prefix, "/"), dimension, limit)
}

// checkLineageCalls 在登记 chain 中的新节点前检查各分支的 Agent 调用数。
func (c *Controller) checkLineageCalls(l *ledger, chain []usage.Owner) error {
	for _, limit := range c.config.LineageLimits {
		if limit.MaxAgentCalls == 0 || !hasPrefix(chain, limit.Prefix) {
			continue
		}
		total, added := 0, 0
		for i := len(limit.Prefix) - 1; i < len(chain); i++ {
			if _, ok := l.AgentCalls[chain[i].AgentCallKey]; !ok {
				added++
			}
		}
		if added == 0 {
			continue
		}
		for key := range l.AgentCalls {
			if hasPrefix(savedChain(l.AgentCalls, key), limit.Prefix) {
				total++
			}
		}
		if exceeds(total+added, limit.MaxAgentCalls) {
			return lineageExceeded(limit.Prefix, " Agent 调用数", limit.MaxAgentCalls)
		}
	}
	return nil
}

// checkLineageReservation 检查一次预留是否超出 chain 所属各分支的请求数与 Token。
// 分支计数由账本条目的归属聚合得出，不另存计数器。
func (c *Controller) checkLineageReservation(l *ledger, chain []usage.Owner, tokens int) error {
	for _, limit := range c.config.LineageLimits {
		if !hasPrefix(chain, limit.Prefix) {
			continue
		}
		requests, reserved := 0, 0
		for _, item := range l.Entries {
			if hasPrefix(savedChain(l.AgentCalls, item.AgentCallKey), limit.Prefix) {
				requests++
				reserved += item.Estimate
			}
		}
		if exceeds(requests+1, limit.MaxModelRequests) {
			return lineageExceeded(limit.Prefix, "模型请求数", limit.MaxModelRequests)
		}
		if limit.MaxReservedTokens > 0 && tokens > limit.MaxReservedTokens-reserved {
			return lineageExceeded(limit.Prefix, "预留 Token ", limit.MaxReservedTokens)
		}
	}
	return nil
}
