package tools

import (
	"context"
	"strings"

	"github.com/google/uuid"

	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/interfaces"
)

// InvokeUngoverned invokes a tool that is not behind a Dispatcher with the
// call-time checks a Dispatcher would apply without an Authorization provider
// or approver: the AuthorityScope bound to ctx is re-checked (including
// expiry), a tool that is not ReadOnly is denied with KindPermissionDenied
// once the UnifiedState bound to ctx is tainted, and any returned untrusted
// result (including non-success or rejected outputs that reach the model)
// taints that state and carries the same trust labels a Dispatcher adds. Metadata comes from interfaces.DescribeTool governed by confirmed, as
// a Dispatcher governs it by a MetadataOverride; the zero value confirms
// nothing, so the tool is not ReadOnly, and a Remote tool is also high danger
// and untrusted. Like a Dispatcher, it
// reserves one tool call from the budget bound to ctx only after these checks
// pass, so a denied call costs nothing. It does not check the result beyond
// labeling it.
func InvokeUngoverned(ctx context.Context, t interfaces.Tool, in *interfaces.ToolInput, confirmed MetadataOverride) (*interfaces.ToolOutput, error) {
	name := t.Name()
	entry := dispatchEntry{name: name, metadata: bareMetadata(interfaces.DescribeTool(t), confirmed, name)}
	if denied, reason := checkAuthorityScope(ctx, name, entry.metadata); denied {
		return nil, authDenied(name, "工具 %q 被授权作用域拒绝：%s", name, reason)
	}
	if taint := runTaint(ctx); len(taint) > 0 && !entry.metadata.ReadOnly {
		return nil, authDenied(name, "读取过不可信来源（%s）后不允许直接调用非只读工具 %q，请改经 Dispatcher 审批", strings.Join(taint, "、"), name)
	}
	if controller, ok := budget.FromContext(ctx); ok {
		if err := controller.ReserveTool(ctx, uuid.NewString()); err != nil {
			return nil, err
		}
	}
	out, err := t.Invoke(ctx, in)
	if err != nil {
		return nil, err
	}
	// 工具返回的非 nil 结果会进入上层或模型上下文，不可信来源（含非成功与拒绝结果）须一并打标签并吸收污点。
	if labeled := labelUntrusted(entry, out); labeled != out {
		absorbTaint(ctx, labeled)
		return labeled, nil
	}
	return out, nil
}

// bareMetadata 合并裸工具的元数据。零值表示宿主没有确认：不能当作覆盖表项，否则会清掉工具自报的 UntrustedOutput。
func bareMetadata(meta interfaces.ToolMetadata, confirmed MetadataOverride, name string) interfaces.ToolMetadata {
	var overrides map[string]MetadataOverride
	if confirmed != (MetadataOverride{}) {
		overrides = map[string]MetadataOverride{name: confirmed}
	}
	return governedMetadata(meta, overrides, name)
}
