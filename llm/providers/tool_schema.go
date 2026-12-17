package providers

import (
	"strings"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
)

// parseToolSchema 解析工具的 JSON Schema 字符串。空串视为无参数；非法 JSON 或非对象（含 null）返回 KindInvalidInput，
// 避免绕过 Dispatcher 的 toolargs.Compile 时静默退化为空 schema。
func parseToolSchema(provider, tool, raw string) (map[string]any, error) {
	if strings.TrimSpace(raw) == "" {
		return map[string]any{}, nil
	}
	var schema map[string]any
	if err := json.Unmarshal([]byte(raw), &schema); err != nil {
		return nil, agentErrors.Wrapf(err, agentErrors.KindInvalidInput, "%s: tool %s schema is not a valid JSON object", provider, tool)
	}
	if schema == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "%s: tool %s schema must be a JSON object, got null", provider, tool)
	}
	return schema, nil
}
