package memory

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
)

var (
	wsW  = []string{"t1", "alice"}
	wsS1 = []string{"t1", "shared", "prefs"}
	wsS2 = []string{"t1", "shared", "docs"}
)

func TestWithSharedValidates(t *testing.T) {
	cases := []struct {
		name   string
		shared [][]string
		ok     bool
	}{
		{"空集合合法", nil, true},
		{"一个共享空间", [][]string{wsS1}, true},
		{"四个共享空间", [][]string{{"s", "1"}, {"s", "2"}, {"s", "3"}, {"s", "4"}}, true},
		{"五个共享空间超限", [][]string{{"s", "1"}, {"s", "2"}, {"s", "3"}, {"s", "4"}, {"s", "5"}}, false},
		{"空白组件非法", [][]string{{"s", " "}}, false},
		{"空命名空间非法", [][]string{nil}, false},
		{"等于写命名空间非法", [][]string{wsW}, false},
		{"重复非法", [][]string{wsS1, wsS1}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newMemory(t, Config{})
			ctx := WithSharedNamespaces(WithNamespace(context.Background(), wsW...), tc.shared...)
			turn, err := m.Turn(ctx)
			if tc.ok {
				require.NoError(t, err)
				require.Equal(t, append([][]string{wsW}, tc.shared...), turn.Read)
				require.Equal(t, wsW, turn.Write)
				return
			}
			require.Error(t, err)
			require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err))
		})
	}
}

func TestEffectiveReadIntersectsCurrentGrant(t *testing.T) {
	base := WithNamespace(context.Background(), wsW...)
	stored := TurnMemory{Write: wsW, Read: [][]string{wsW, wsS1, wsS2}}
	cases := []struct {
		name string
		ctx  context.Context
		want [][]string
	}{
		{"授权不变", WithSharedNamespaces(base, wsS1, wsS2), [][]string{wsW, wsS1, wsS2}},
		{"撤销一个", WithSharedNamespaces(base, wsS2), [][]string{wsW, wsS2}},
		{"全部撤销", base, [][]string{wsW}},
		{"新增授权不进入已开始的轮次", WithSharedNamespaces(base, wsS1, wsS2, []string{"t1", "shared", "new"}), [][]string{wsW, wsS1, wsS2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, effectiveRead(tc.ctx, stored))
		})
	}
	t.Run("持久化读集不含写命名空间时不补回", func(t *testing.T) {
		got := effectiveRead(WithSharedNamespaces(base, wsS1), TurnMemory{Write: wsW, Read: [][]string{wsS1}})
		require.Equal(t, [][]string{wsS1}, got)
	})
	t.Run("持久化读集含伪造的写命名空间副本不重复", func(t *testing.T) {
		got := effectiveRead(base, TurnMemory{Write: wsW, Read: [][]string{wsW, wsW}})
		require.Equal(t, [][]string{wsW}, got)
	})
}

func TestBindTurnRestoreReturnsEffectiveRead(t *testing.T) {
	m := newMemory(t, Config{})
	base := WithNamespace(context.Background(), wsW...)
	_, raw, read, err := m.BindTurn(WithSharedNamespaces(base, wsS1, wsS2), nil)
	require.NoError(t, err)
	require.Equal(t, [][]string{wsW, wsS1, wsS2}, read)

	_, got, read, err := m.BindTurn(WithSharedNamespaces(base, wsS2), raw)
	require.NoError(t, err)
	require.Equal(t, raw, got, "恢复时返回原样的持久化绑定")
	require.Equal(t, [][]string{wsW, wsS2}, read, "撤销的共享空间不再进入读集")

	_, _, read, err = m.BindTurn(base, raw)
	require.NoError(t, err)
	require.Equal(t, [][]string{wsW}, read)
}

// 共享记录的引用在授权撤销后不再还原；授权仍在时还原，且更新、遗忘之后不再发出旧内容。
func TestHydrateHonorsCurrentGrant(t *testing.T) {
	m := newMemory(t, Config{})
	wctx := WithNamespace(context.Background(), wsW...)
	sctx := WithNamespace(context.Background(), wsS1...)
	rec, err := m.Remember(sctx, Record{Content: "共享偏好：用户喜欢喝美式咖啡", Importance: 0.5})
	require.NoError(t, err)
	shared, err := m.Snapshot(sctx, "咖啡")
	require.NoError(t, err)
	require.Len(t, shared.Refs, 1)

	granted := WithSharedNamespaces(wctx, wsS1)
	turn, err := m.Turn(granted)
	require.NoError(t, err)
	snap := Snapshot{Protocol: RecallProtocol, Identity: m.identity, Turn: turn, Refs: shared.Refs}

	got, adopted, err := m.Hydrate(granted, snap, snap.Refs)
	require.NoError(t, err)
	require.Len(t, adopted, 1)
	require.Contains(t, got.Text, "美式咖啡")

	// 篡改持久化的 Read 无法扩大授权：当前授权里没有 S1 时引用被丢弃。
	got, adopted, err = m.Hydrate(wctx, snap, snap.Refs)
	require.NoError(t, err)
	require.Empty(t, adopted)
	require.Empty(t, got.Text)

	// 持久化的读集里没有 S1 时，即使当前授权有，也不还原。
	narrow := snap
	narrow.Turn.Read = [][]string{wsW}
	_, adopted, err = m.Hydrate(granted, narrow, narrow.Refs)
	require.NoError(t, err)
	require.Empty(t, adopted)

	// S1 内容被更新后旧引用不再还原，遗忘后同样。
	latte := "共享偏好：用户改喝拿铁"
	_, err = m.Update(sctx, rec.ID, rec.Revision, Patch{Content: &latte})
	require.NoError(t, err)
	_, adopted, err = m.Hydrate(granted, snap, snap.Refs)
	require.NoError(t, err)
	require.Empty(t, adopted)
	fresh, err := m.Snapshot(sctx, "拿铁")
	require.NoError(t, err)
	snap.Refs = fresh.Refs
	got, adopted, err = m.Hydrate(granted, snap, snap.Refs)
	require.NoError(t, err)
	require.Len(t, adopted, 1)
	require.Contains(t, got.Text, "拿铁")
	require.NoError(t, m.Forget(sctx, rec.ID))
	got, adopted, err = m.Hydrate(granted, snap, snap.Refs)
	require.NoError(t, err)
	require.Empty(t, adopted)
	require.NotContains(t, got.Text, "拿铁")
}

func TestTurnBindingRoundTripKeepsRead(t *testing.T) {
	m := newMemory(t, Config{})
	turn, err := m.Turn(WithSharedNamespaces(WithNamespace(context.Background(), wsW...), wsS1))
	require.NoError(t, err)
	raw, err := json.Marshal(turn)
	require.NoError(t, err)
	var back TurnMemory
	require.NoError(t, json.Unmarshal(raw, &back))
	require.Equal(t, turn, back)
}

// 共享空间的遗忘改变读集的缓存版本，写命名空间的版本不动；Update 只改正文不改版本（由请求里的召回文本使缓存键变化）。
func TestCacheVersionCoversSharedNamespaces(t *testing.T) {
	m := newMemory(t, Config{})
	_, err := m.Remember(nsCtx(wsS1), Record{ID: "s1", Content: "共享：用户偏好简短回答", Importance: 0.5})
	require.NoError(t, err)
	_, err = m.Remember(nsCtx(wsW), Record{ID: "w1", Content: "私有：用户住在上海", Importance: 0.5})
	require.NoError(t, err)
	turn, err := m.Turn(sharedCtx(wsS1))
	require.NoError(t, err)

	before, err := m.CacheVersion(context.Background(), turn.Read)
	require.NoError(t, err)
	require.Len(t, before, 2)
	require.NoError(t, m.Forget(nsCtx(wsS1), "s1"))
	after, err := m.CacheVersion(context.Background(), turn.Read)
	require.NoError(t, err)
	require.NotEqual(t, before, after, "共享空间遗忘使读集版本变化")
	for i := range before {
		if slices.Equal(before[i].Namespace, wsW) {
			require.Equal(t, before[i], after[i], "写命名空间的版本不受影响")
		}
	}
}
