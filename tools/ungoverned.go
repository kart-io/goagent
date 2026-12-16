package tools

import (
	"context"
	"strings"

	"github.com/google/uuid"

	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/interfaces"
)

// UngovernedPolicy configures InvokeUngoverned. The zero value is the strict
// default: a tool that is not ReadOnly is denied once the run is tainted.
type UngovernedPolicy struct {
	// AllowAfterTaint lets tools that are not ReadOnly run after the run
	// has been tainted. Taint from their results is still recorded.
	AllowAfterTaint bool
}

// InvokeUngoverned invokes a tool that is not behind a Dispatcher with the
// call-time checks a Dispatcher would apply without an Authorization provider
// or approver: the AuthorityScope bound to ctx is re-checked (including
// expiry), a tool that is not ReadOnly is denied with KindPermissionDenied
// once the UnifiedState bound to ctx is tainted unless policy allows it, and
// a successful untrusted result taints that state and carries the same
// trust labels a Dispatcher adds. Metadata comes from interfaces.DescribeTool;
// a Remote tool is treated as high danger, not ReadOnly and untrusted, as a
// Dispatcher treats one without a MetadataOverride. Like a Dispatcher, it
// reserves one tool call from the budget bound to ctx only after these checks
// pass, so a denied call costs nothing. It does not check the result beyond
// labeling it.
func InvokeUngoverned(ctx context.Context, t interfaces.Tool, in *interfaces.ToolInput, policy UngovernedPolicy) (*interfaces.ToolOutput, error) {
	name := t.Name()
	entry := dispatchEntry{name: name, metadata: governedMetadata(interfaces.DescribeTool(t), nil, name)}
	if denied, reason := checkAuthorityScope(ctx, name, entry.metadata); denied {
		return nil, authDenied(name, "工具 %q 被授权作用域拒绝：%s", name, reason)
	}
	if taint := runTaint(ctx); len(taint) > 0 && !entry.metadata.ReadOnly && !policy.AllowAfterTaint {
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
	// 失败结果原样返回给调用方（Dispatcher 会把它转成错误），不得因工具自带的 trust 标签留下污点。
	if labeled := labelUntrusted(entry, out); labeled != out {
		absorbTaint(ctx, labeled)
		return labeled, nil
	}
	return out, nil
}
