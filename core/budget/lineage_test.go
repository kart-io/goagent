package budget

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/usage"
)

// lineageOf 按 AgentID 路径造一条归属链，call 区分同一路径的多次调用。
func lineageOf(call string, agents ...string) []usage.Owner {
	chain := make([]usage.Owner, 0, len(agents))
	parent := ""
	for i, id := range agents {
		key := fmt.Sprintf("%s-%d-%s", call, i, id)
		chain = append(chain, usage.Owner{RunID: "root", AgentID: id, AgentCallKey: key, ParentAgentCallKey: parent})
		parent = key
	}
	return chain
}

func lineageConfig(limits ...LineageLimit) Config {
	return Config{RootKey: "root", Version: "v1", LineageLimits: limits}
}

func TestLineageLimitIsolatesSiblings(t *testing.T) {
	ctx := context.Background()
	c, err := New(lineageConfig(
		LineageLimit{Prefix: []string{"lead", "a"}, MaxModelRequests: 2},
		LineageLimit{Prefix: []string{"lead", "b"}, MaxModelRequests: 2},
	))
	require.NoError(t, err)
	// 同一路径的两次调用累计计数
	require.NoError(t, c.ReserveAttributed(ctx, "a1", 0, lineageOf("one", "lead", "a")))
	require.NoError(t, c.ReserveAttributed(ctx, "a2", 0, lineageOf("two", "lead", "a")))
	err = c.ReserveAttributed(ctx, "a3", 0, lineageOf("three", "lead", "a"))
	require.ErrorIs(t, err, ErrLineageBudgetExceeded)
	require.ErrorContains(t, err, "lead/a")
	require.True(t, IsBudgetStop(err))
	require.NoError(t, c.ReserveAttributed(ctx, "b1", 0, lineageOf("four", "lead", "b")))
	require.NoError(t, c.ReserveAttributed(ctx, "lead", 0, lineageOf("five", "lead")))
	require.NoError(t, c.ReserveAttributed(ctx, "none", 0, nil))
	s, err := c.Snapshot(ctx)
	require.NoError(t, err)
	require.Equal(t, 5, s.ReservedRequests)
}

func TestLineageLimitCountsSubtree(t *testing.T) {
	ctx := context.Background()
	c, err := New(lineageConfig(LineageLimit{Prefix: []string{"lead", "a"}, MaxModelRequests: 1}))
	require.NoError(t, err)
	require.NoError(t, c.ReserveAttributed(ctx, "child", 0, lineageOf("one", "lead", "a", "helper")))
	require.ErrorIs(t, c.ReserveAttributed(ctx, "self", 0, lineageOf("two", "lead", "a")), ErrLineageBudgetExceeded)
}

func TestLineageLimitAdmitsExactlyUnderContention(t *testing.T) {
	ctx := context.Background()
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	cfg := lineageConfig(LineageLimit{Prefix: []string{"lead"}, MaxModelRequests: 5})
	var admitted atomic.Int32
	var wg sync.WaitGroup
	for i := range 20 {
		c, err := NewDurable(cfg, store)
		require.NoError(t, err)
		wg.Go(func() {
			e := c.ReserveAttributed(ctx, fmt.Sprint(i), 0, lineageOf(fmt.Sprint(i), "lead"))
			if e == nil {
				admitted.Add(1)
				return
			}
			if !errors.Is(e, ErrLineageBudgetExceeded) {
				t.Errorf("意外错误：%v", e)
			}
		})
	}
	wg.Wait()
	require.EqualValues(t, 5, admitted.Load())
}

func TestRootLimitStillBoundsLineage(t *testing.T) {
	ctx := context.Background()
	cfg := lineageConfig(LineageLimit{Prefix: []string{"lead"}, MaxModelRequests: 10})
	cfg.MaxModelRequests = 1
	c, err := New(cfg)
	require.NoError(t, err)
	require.NoError(t, c.ReserveAttributed(ctx, "one", 0, lineageOf("one", "lead")))
	require.ErrorIs(t, c.ReserveAttributed(ctx, "two", 0, lineageOf("two", "lead")), ErrModelBudgetExceeded)
}

func TestLineageTokenAndAgentCallLimits(t *testing.T) {
	ctx := context.Background()
	cfg := lineageConfig(LineageLimit{Prefix: []string{"lead", "a"}, MaxReservedTokens: 10, MaxAgentCalls: 2})
	cfg.MaxReservedTokens, cfg.TokenPolicyVersion = 100, "tokens-v1"
	c, err := New(cfg)
	require.NoError(t, err)
	require.NoError(t, c.ReserveAttributed(ctx, "one", 7, lineageOf("one", "lead", "a")))
	require.ErrorIs(t, c.ReserveAttributed(ctx, "two", 4, lineageOf("one", "lead", "a")), ErrLineageBudgetExceeded)
	require.NoError(t, c.ReserveAttributed(ctx, "two", 3, lineageOf("one", "lead", "a")))
	require.NoError(t, c.RegisterAgent(ctx, lineageOf("two", "lead", "a")))
	require.ErrorIs(t, c.RegisterAgent(ctx, lineageOf("three", "lead", "a")), ErrLineageBudgetExceeded)
	require.NoError(t, c.RegisterAgent(ctx, lineageOf("two", "lead", "a")), "恢复同一调用不重复占槽")
	require.NoError(t, c.RegisterAgent(ctx, lineageOf("three", "lead", "b")))
}

func TestLineageReplayDoesNotCountTwice(t *testing.T) {
	ctx := context.Background()
	c, err := New(lineageConfig(LineageLimit{Prefix: []string{"lead"}, MaxModelRequests: 2}))
	require.NoError(t, err)
	require.NoError(t, c.ReserveAttributed(ctx, "one", 0, lineageOf("one", "lead")))
	require.ErrorIs(t, c.ReserveAttributed(ctx, "one", 0, lineageOf("one", "lead")), ErrReservationExists)
	require.NoError(t, c.ReserveAttributed(ctx, "two", 0, lineageOf("one", "lead")))
	require.ErrorIs(t, c.ReserveAttributed(ctx, "two", 0, lineageOf("one", "lead")), ErrReservationExists, "键重复优先于超限")
}

func TestLineageUsageSurvivesProcessExit(t *testing.T) {
	cfg := lineageConfig(LineageLimit{Prefix: []string{"lead"}, MaxModelRequests: 1})
	if dir := os.Getenv("GOAGENT_LINEAGE_CHILD"); dir != "" {
		store, err := durable.NewFileStore(dir)
		require.NoError(t, err)
		c, err := NewDurable(cfg, store)
		require.NoError(t, err)
		require.NoError(t, c.ReserveAttributed(context.Background(), "one", 0, lineageOf("one", "lead")))
		os.Exit(0)
	}
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestLineageUsageSurvivesProcessExit$")
	cmd.Env = append(os.Environ(), "GOAGENT_LINEAGE_CHILD="+dir)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	store, err := durable.NewFileStore(dir)
	require.NoError(t, err)
	c, err := NewDurable(cfg, store)
	require.NoError(t, err)
	require.ErrorIs(t, c.ReserveAttributed(context.Background(), "two", 0, lineageOf("two", "lead")), ErrLineageBudgetExceeded)

	changed := lineageConfig(LineageLimit{Prefix: []string{"lead"}, MaxModelRequests: 2})
	other, err := NewDurable(changed, store)
	require.NoError(t, err)
	_, err = other.Snapshot(context.Background())
	require.Error(t, err, "修改分支限额后旧账本须拒绝")
}

func TestLineageLimitValidation(t *testing.T) {
	ok := LineageLimit{Prefix: []string{"a"}, MaxModelRequests: 1}
	for _, tc := range []struct {
		name   string
		limits []LineageLimit
	}{
		{"前缀为空", []LineageLimit{{MaxModelRequests: 1}}},
		{"前缀含空 AgentID", []LineageLimit{{Prefix: []string{"a", ""}}}},
		{"前缀重复", []LineageLimit{ok, ok}},
		{"负模型请求数", []LineageLimit{{Prefix: []string{"a"}, MaxModelRequests: -1}}},
		{"负 Token", []LineageLimit{{Prefix: []string{"a"}, MaxReservedTokens: -1}}},
		{"负 Agent 调用数", []LineageLimit{{Prefix: []string{"a"}, MaxAgentCalls: -1}}},
		{"限 Token 但根预算未限", []LineageLimit{{Prefix: []string{"a"}, MaxReservedTokens: 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(lineageConfig(tc.limits...))
			require.Error(t, err)
		})
	}
}

func TestLineageLimitsAreCopied(t *testing.T) {
	ctx := context.Background()
	limits := []LineageLimit{{Prefix: []string{"lead"}, MaxModelRequests: 1}}
	c, err := New(lineageConfig(limits...))
	require.NoError(t, err)
	limits[0].Prefix[0] = "other"
	got := c.Configuration()
	got.LineageLimits[0].MaxModelRequests = 100
	require.NoError(t, c.ReserveAttributed(ctx, "one", 0, lineageOf("one", "lead")))
	require.ErrorIs(t, c.ReserveAttributed(ctx, "two", 0, lineageOf("two", "lead")), ErrLineageBudgetExceeded)
}

func TestUnmatchedLineageReportsMisspelledPrefix(t *testing.T) {
	ctx := context.Background()
	c, err := New(lineageConfig(
		LineageLimit{Prefix: []string{"lead", "a"}, MaxModelRequests: 5},
		LineageLimit{Prefix: []string{"lead", "reviewr"}, MaxModelRequests: 5},
		LineageLimit{Prefix: []string{"lead", "a", "helper"}, MaxAgentCalls: 2},
	))
	require.NoError(t, err)

	// 没有任何调用时全部未匹配，结果与配置顺序一致。
	got, err := c.UnmatchedLineage(ctx)
	require.NoError(t, err)
	require.Equal(t, [][]string{{"lead", "a"}, {"lead", "reviewr"}, {"lead", "a", "helper"}}, got)

	require.NoError(t, c.ReserveAttributed(ctx, "a1", 0, lineageOf("one", "lead", "a")))
	require.NoError(t, c.ReserveAttributed(ctx, "r1", 0, lineageOf("two", "lead", "reviewer")))
	got, err = c.UnmatchedLineage(ctx)
	require.NoError(t, err)
	require.Equal(t, [][]string{{"lead", "reviewr"}, {"lead", "a", "helper"}}, got)

	// 子孙节点也算匹配；返回的是副本，改动不影响配置。
	require.NoError(t, c.ReserveAttributed(ctx, "h1", 0, lineageOf("three", "lead", "a", "helper")))
	got, err = c.UnmatchedLineage(ctx)
	require.NoError(t, err)
	require.Equal(t, [][]string{{"lead", "reviewr"}}, got)
	got[0][1] = "x"
	require.Equal(t, "reviewr", c.Configuration().LineageLimits[1].Prefix[1])

	// 没有配置分支限额时没有可报告的前缀。
	none, err := New(Config{RootKey: "root", Version: "v1"})
	require.NoError(t, err)
	got, err = none.UnmatchedLineage(ctx)
	require.NoError(t, err)
	require.Empty(t, got)
}
