package builder

import (
	"cmp"
	"maps"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// selfReported 把工具自报的元数据当作宿主确认值。
func selfReported(tool interfaces.Tool) tools.MetadataOverride {
	meta := interfaces.DescribeTool(tool)
	return tools.MetadataOverride{ReadOnly: meta.ReadOnly, Danger: cmp.Or(meta.Danger, interfaces.DangerLow), PermissionScope: meta.PermissionScope, UntrustedOutput: meta.UntrustedOutput, ConcurrentSafe: meta.ConcurrentSafe}
}

// allowBare 按自报元数据把 spec 里的裸工具确认为只读，供与工具治理无关的用例装配。
func allowBare(spec Spec) Spec {
	overrides := maps.Clone(spec.ToolOverrides)
	for _, tool := range spec.Tools {
		if tool == nil || isDispatchedTool(tool) {
			continue
		}
		if _, ok := overrides[tool.Name()]; ok {
			continue
		}
		if overrides == nil {
			overrides = map[string]tools.MetadataOverride{}
		}
		o := selfReported(tool)
		o.ReadOnly = true
		overrides[tool.Name()] = o
	}
	spec.ToolOverrides = overrides
	return spec
}
