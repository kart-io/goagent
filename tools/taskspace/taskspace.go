// Package taskspace exposes a taskspace.Space to the model through the
// workspace_list, workspace_read and workspace_write tools. The host binds the
// task and view on the context; the tools never choose them.
package taskspace

import (
	"context"
	"errors"
	"fmt"
	"math"
	"unicode/utf8"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/taskspace"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// Tools returns workspace_list, workspace_read and workspace_write over space.
func Tools(space taskspace.Space) []interfaces.Tool {
	return []interfaces.Tool{ListTool(space), ReadTool(space), WriteTool(space)}
}

const classSchema = `{"type": "string", "enum": ["artifact", "finding", "note", "plan"]}`

// ListTool returns workspace_list. Its output is marked untrusted because keys
// are written by the model and sub-agents.
func ListTool(space taskspace.Space) interfaces.Tool {
	return tools.NewBaseTool(constants.ToolWorkspaceList,
		"列出任务工作区中的条目（不含正文），按最后写入顺序排列。可按分类与键前缀过滤。",
		`{
			"type": "object",
			"properties": {
				"class": `+classSchema+`,
				"prefix": {"type": "string", "description": "键前缀，默认列出全部可读条目"}
			},
			"additionalProperties": false
		}`,
		func(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			class, _ := input.Args["class"].(string)
			prefix, _ := input.Args["prefix"].(string)
			items, err := space.List(ctx, taskspace.Class(class), prefix)
			if err != nil {
				return reject(err)
			}
			entries := make([]map[string]any, 0, len(items))
			for _, s := range items {
				entries = append(entries, map[string]any{"class": string(s.Class), "key": s.Key, "version": s.Version, "digest": s.Digest, "bytes": s.Bytes})
			}
			return &interfaces.ToolOutput{Success: true, Result: map[string]any{"entries": entries}}, nil
		}).WithMetadata(interfaces.ToolMetadata{ReadOnly: true, ConcurrentSafe: true, UntrustedOutput: true})
}

// ReadTool returns workspace_read. It pages the body by bytes without
// splitting a UTF-8 character, and its output is marked untrusted.
func ReadTool(space taskspace.Space) interfaces.Tool {
	return tools.NewBaseTool(constants.ToolWorkspaceRead,
		"读取任务工作区中的一个条目。正文按字节分页：用 offset 与 limit 读取，结果中的 next_offset 是下一页的起点。",
		`{
			"type": "object",
			"properties": {
				"class": `+classSchema+`,
				"key": {"type": "string"},
				"offset": {"type": "integer", "minimum": 0, "description": "正文起始字节，默认 0"},
				"limit": {"type": "integer", "minimum": 1, "description": "最多返回的正文字节数，默认读到末尾"}
			},
			"required": ["class", "key"],
			"additionalProperties": false
		}`,
		func(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			class, _ := input.Args["class"].(string)
			key, _ := input.Args["key"].(string)
			offset, okOffset := intArg(input.Args, "offset", 0)
			limit, okLimit := intArg(input.Args, "limit", math.MaxInt)
			if !okOffset || !okLimit || offset < 0 || limit < 1 {
				return tools.Rejected("offset 须为非负整数，limit 须为正整数", nil), nil
			}
			e, err := space.Read(ctx, taskspace.Class(class), key)
			if err != nil {
				return reject(err)
			}
			if offset > len(e.Body) {
				return tools.Rejected(fmt.Sprintf("offset %d 超出正文长度 %d", offset, len(e.Body)), nil), nil
			}
			start, end := page(e.Body, offset, limit)
			result := map[string]any{
				"class": string(e.Class), "key": e.Key, "version": e.Version, "digest": e.Digest,
				"body": e.Body[start:end], "offset": start, "total_bytes": len(e.Body),
			}
			if end < len(e.Body) {
				result["next_offset"] = end
			}
			if len(e.Refs) > 0 {
				result["refs"] = e.Refs
			}
			if e.Supersedes != "" {
				result["supersedes"] = e.Supersedes
			}
			if len(e.Author) > 0 {
				result["author"] = e.Author
			}
			return &interfaces.ToolOutput{Success: true, Result: result}, nil
		}).WithMetadata(interfaces.ToolMetadata{ReadOnly: true, ConcurrentSafe: true, UntrustedOutput: true})
}

// page 返回 [start,end)：start 退到所在字符的首字节，end 不切断字符；limit 小于一个字符时仍返回该字符，保证前进。
func page(body string, offset, limit int) (int, int) {
	start := offset
	for start > 0 && start < len(body) && !utf8.RuneStart(body[start]) {
		start--
	}
	if limit >= len(body)-start {
		return start, len(body)
	}
	end := start + limit
	for end > start && !utf8.RuneStart(body[end]) {
		end--
	}
	if end == start {
		_, size := utf8.DecodeRuneInString(body[start:])
		end = start + size
	}
	return start, end
}

// writeTool 需要 Reconcile，所以在 BaseTool 外再包一层。
type writeTool struct {
	*tools.BaseTool
	space taskspace.Space
}

var _ tools.ReconcilableTool = (*writeTool)(nil)

// WriteTool returns workspace_write. Under durable execution with a CallID
// and an input ExecutionKey, the ExecutionKey identifies the write, so a
// rerun after a crash returns the first result instead of writing again; it
// also implements tools.ReconcilableTool for the Dispatcher's recovery.
func WriteTool(space taskspace.Space) interfaces.Tool {
	t := &writeTool{space: space}
	t.BaseTool = tools.NewBaseTool(constants.ToolWorkspaceWrite,
		"写入任务工作区条目。plan 与 note 可覆盖；finding 与 artifact 写入后不可修改，必须给出 refs，更正时新写一条并用 supersedes 指向旧条目（key@version）。"+
			"提供 expect_version 时只在当前版本等于它时写入（新条目为 0），不等时返回当前版本。",
		`{
			"type": "object",
			"properties": {
				"class": `+classSchema+`,
				"key": {"type": "string", "description": "以 / 分段的键，如 api/auth"},
				"body": {"type": "string"},
				"refs": {"type": "array", "items": {
					"type": "object",
					"properties": {
						"kind": {"type": "string", "enum": ["context_result", "entry", "file", "spill", "url"]},
						"locator": {"type": "string"},
						"sha256": {"type": "string"}
					},
					"required": ["kind", "locator"],
					"additionalProperties": false
				}},
				"expect_version": {"type": "integer", "minimum": 0},
				"supersedes": {"type": "string", "description": "被更正的同类条目，格式 key@version"}
			},
			"required": ["class", "key", "body"],
			"additionalProperties": false
		}`, t.invoke)
	return t
}

func (t *writeTool) invoke(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
	p, err := parsePut(input)
	if err != nil {
		return reject(err)
	}
	p.WriteKey = writeKey(ctx, input)
	res, err := t.space.Write(ctx, p)
	if err != nil {
		return reject(err)
	}
	return output(res), nil
}

// Reconcile implements tools.ReconcilableTool: it reports the result of the
// interrupted write when the entry's ledger still holds its ExecutionKey.
func (t *writeTool) Reconcile(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, bool, error) {
	key := writeKey(ctx, input)
	p, err := parsePut(input)
	if key == "" || err != nil {
		// 参数无效时首次调用必然被拒、没有写入，交给 Dispatcher 重跑得到同样的拒绝。
		return nil, false, nil
	}
	res, found, err := t.space.Recall(ctx, p.Class, p.Key, key)
	if kind := agentErrors.KindOf(err); err != nil && (kind == agentErrors.KindPermissionDenied || kind == agentErrors.KindInvalidInput) {
		// 无权写或无效的键首次调用必然被拒，重跑得到同样的拒绝。
		return nil, false, nil
	}
	if err != nil || !found {
		return nil, false, err
	}
	return output(res), true, nil
}

// writeKey 只在可重放条件下取调用级执行键；ctx 中的执行键是运行键，不能用来判重。
func writeKey(ctx context.Context, input *interfaces.ToolInput) string {
	if !durable.HasJournal(ctx) || input.CallID == "" {
		return ""
	}
	return input.ExecutionKey
}

func output(res taskspace.Result) *interfaces.ToolOutput {
	return &interfaces.ToolOutput{Success: true, Result: map[string]any{
		"class": string(res.Class), "key": res.Key, "version": res.Version, "digest": res.Digest,
	}}
}

func parsePut(input *interfaces.ToolInput) (taskspace.Put, error) {
	class, _ := input.Args["class"].(string)
	key, _ := input.Args["key"].(string)
	body, okBody := input.Args["body"].(string)
	supersedes, _ := input.Args["supersedes"].(string)
	if !okBody {
		return taskspace.Put{}, agentErrors.New(agentErrors.KindInvalidInput, "body 须为字符串")
	}
	p := taskspace.Put{Class: taskspace.Class(class), Key: key, Body: body, Supersedes: supersedes}
	if raw, ok := input.Args["refs"]; ok && raw != nil {
		data, err := json.Marshal(raw)
		if err == nil {
			err = json.Unmarshal(data, &p.Refs)
		}
		if err != nil {
			return taskspace.Put{}, agentErrors.Wrap(err, agentErrors.KindInvalidInput, "refs 须为 {kind, locator, sha256} 对象数组")
		}
	}
	if _, ok := input.Args["expect_version"]; ok {
		v, ok := intArg(input.Args, "expect_version", 0)
		if !ok || v < 0 {
			return taskspace.Put{}, agentErrors.New(agentErrors.KindInvalidInput, "expect_version 须为非负整数")
		}
		ev := int64(v)
		p.ExpectVersion = &ev
	}
	return p, nil
}

// intArg 读取整数参数；缺省返回 def，非整数返回 false。
func intArg(args map[string]any, name string, def int) (int, bool) {
	v, ok := args[name]
	if !ok || v == nil {
		return def, true
	}
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		if n == math.Trunc(n) && math.Abs(n) <= 1<<53 {
			return int(n), true
		}
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i), true
		}
	}
	return 0, false
}

// reject 把模型可纠正的错误转成拒绝结果，其余错误原样返回由 Dispatcher 处理。
func reject(err error) (*interfaces.ToolOutput, error) {
	// 两者的 Kind 也是 Conflict，但表示本进程已失去运行权，不是模型可纠正的版本冲突。
	if errors.Is(err, durable.ErrLeaseLost) || errors.Is(err, durable.ErrScopeRemoved) {
		return nil, err
	}
	switch agentErrors.KindOf(err) {
	case agentErrors.KindInvalidInput, agentErrors.KindPermissionDenied, agentErrors.KindNotFound, agentErrors.KindRejected:
		return tools.Rejected(message(err), nil), nil
	case agentErrors.KindConflict:
		var data map[string]any
		var e *agentErrors.Error
		if errors.As(err, &e) {
			for _, a := range e.Attrs {
				if a.Key == taskspace.CurrentVersionAttr {
					data = map[string]any{taskspace.CurrentVersionAttr: a.Value.Int64()}
				}
			}
		}
		return tools.Rejected(message(err), data), nil
	}
	return nil, err
}

func message(err error) string {
	var e *agentErrors.Error
	if errors.As(err, &e) && e.Message != "" {
		return e.Message
	}
	return err.Error()
}
