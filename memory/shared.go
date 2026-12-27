package memory

import (
	"context"
	"slices"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/store"
)

// maxSharedNamespaces 是一个轮次最多可读的共享命名空间数。
const maxSharedNamespaces = 4

type sharedKey struct{}

// WithSharedNamespaces adds read-only shared namespaces to ctx for recall; it must be used together with WithNamespace.
// A turn that reads shared namespaces extracts only user messages, and the model's memory_save, memory_replace and
// memory_forget calls are rejected; writes, forgets, extraction and access tracking stay on the write namespace.
// Turns whose input origin is session.InputOriginUpstream are dropped from that extraction; hosts feeding upstream
// output into an agent as its input must declare it with session.WithInputOrigin, which the framework cannot check.
// The host owns authorization and passes the current grants on every call; at most four shared namespaces are allowed.
func WithSharedNamespaces(ctx context.Context, shared ...[]string) context.Context {
	cp := make([][]string, len(shared))
	for i, ns := range shared {
		cp[i] = slices.Clone(ns)
	}
	return context.WithValue(ctx, sharedKey{}, cp)
}

func sharedFrom(ctx context.Context) [][]string {
	shared, _ := ctx.Value(sharedKey{}).([][]string)
	return shared
}

// validateShared 校验共享命名空间：数量不超限，各自合法，互不相同且不等于写命名空间。
func validateShared(write []string, shared [][]string) error {
	if len(shared) > maxSharedNamespaces {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "共享命名空间至多 %d 个，收到 %d 个", maxSharedNamespaces, len(shared))
	}
	seen := map[string]bool{store.NamespaceKey(write): true}
	for _, ns := range shared {
		if err := ValidateNamespace(ns); err != nil {
			return err
		}
		k := store.NamespaceKey(ns)
		if seen[k] {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "共享命名空间与写命名空间或其他共享命名空间重复")
		}
		seen[k] = true
	}
	return nil
}

// effectiveRead 是轮次实际可读的命名空间：持久化的 Read 与「宿主当前授权的共享空间加写命名空间」的交集。
// 持久化的 Read 只能缩小读集，不能扩大它；新增授权不进入已开始的轮次。
func effectiveRead(ctx context.Context, t TurnMemory) [][]string {
	granted := sharedFrom(ctx)
	var out [][]string
	for _, ns := range t.Read {
		if !slices.Equal(ns, t.Write) && !slices.ContainsFunc(granted, func(g []string) bool { return slices.Equal(g, ns) }) {
			continue
		}
		if !slices.ContainsFunc(out, func(o []string) bool { return slices.Equal(o, ns) }) {
			out = append(out, slices.Clone(ns))
		}
	}
	return out
}
