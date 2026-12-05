// Package remote 通过官方 A2A 客户端发现和调用外部 Agent。
package remote

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2aclient/agentcard"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// PrincipalMetaKey is the A2A request/message metadata key used to propagate
// the trusted caller Principal and its DelegationChain to remote A2A peers.
const PrincipalMetaKey = "goagent.principal"

// PrincipalHeader is the HTTP header carrying the JSON-encoded caller
// Principal on outbound A2A requests created via Connect.
const PrincipalHeader = "X-GoAgent-Principal"

type outboundPrincipalKey struct{}

func withOutboundPrincipal(ctx context.Context, p interfaces.Principal) context.Context {
	return context.WithValue(ctx, outboundPrincipalKey{}, p.Clone())
}

func outboundPrincipal(ctx context.Context) (interfaces.Principal, bool) {
	if p, ok := ctx.Value(outboundPrincipalKey{}).(interfaces.Principal); ok && p.Valid() {
		return p.Clone(), true
	}
	if p, ok := interfaces.PrincipalFrom(ctx); ok && p.Valid() {
		return p.Clone(), true
	}
	return interfaces.Principal{}, false
}

// PrincipalFromMetadata extracts a propagated Principal from A2A request or
// message metadata.
func PrincipalFromMetadata(meta map[string]any) (interfaces.Principal, bool) {
	if len(meta) == 0 {
		return interfaces.Principal{}, false
	}
	raw, ok := meta[PrincipalMetaKey]
	if !ok || raw == nil {
		return interfaces.Principal{}, false
	}
	if p, ok := raw.(interfaces.Principal); ok {
		return p.Clone(), p.Valid()
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return interfaces.Principal{}, false
	}
	var p interfaces.Principal
	if err := json.Unmarshal(data, &p); err != nil || !p.Valid() {
		return interfaces.Principal{}, false
	}
	return p, true
}

// PrincipalFromHeader extracts a propagated Principal from HTTP headers.
func PrincipalFromHeader(h http.Header) (interfaces.Principal, bool) {
	if h == nil {
		return interfaces.Principal{}, false
	}
	val := strings.TrimSpace(h.Get(PrincipalHeader))
	if val == "" {
		return interfaces.Principal{}, false
	}
	var p interfaces.Principal
	if err := json.Unmarshal([]byte(val), &p); err != nil || !p.Valid() {
		return interfaces.Principal{}, false
	}
	return p, true
}

type principalTransport struct {
	base http.RoundTripper
}

func (t principalTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	if p, ok := outboundPrincipal(req.Context()); ok && req.Header.Get(PrincipalHeader) == "" {
		if data, err := json.Marshal(p); err == nil {
			cloned := req.Clone(req.Context())
			if cloned.Header == nil {
				cloned.Header = make(http.Header)
			}
			cloned.Header.Set(PrincipalHeader, string(data))
			return base.RoundTrip(cloned)
		}
	}
	return base.RoundTrip(req)
}

// Connect 使用宿主 HTTP client 完成能力发现和传输；调用方负责 Destroy。
// 返回官方客户端，直接支持流式发送、重订阅、查询与取消。
// 只使用 Agent Card 中与发现地址同源的接口：宿主 client 可能带凭证，不能被远端声明的地址引向其他主机；
// 接口部署在其他源时，由宿主自行校验 Agent Card 后用 a2aclient.NewFromCard 连接。
func Connect(ctx context.Context, endpoint string, client *http.Client) (*a2aclient.Client, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "A2A 发现地址必须是 HTTP(S) URL")
	}
	var httpClient http.Client
	if client != nil {
		httpClient = *client
	}
	httpClient.Transport = principalTransport{base: httpClient.Transport}
	card, err := agentcard.NewResolver(&httpClient).Resolve(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	card.SupportedInterfaces = slices.DeleteFunc(card.SupportedInterfaces, func(i *a2a.AgentInterface) bool {
		target, err := url.Parse(i.URL)
		return err != nil || target.Scheme != u.Scheme || !strings.EqualFold(target.Host, u.Host)
	})
	if len(card.SupportedInterfaces) == 0 {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "A2A Agent Card 没有与发现地址同源的接口")
	}
	return a2aclient.NewFromCard(ctx, card, a2aclient.WithDefaultsDisabled(), a2aclient.WithJSONRPCTransport(&httpClient), a2aclient.WithRESTTransport(&httpClient))
}

type agentTool struct{ *tools.BaseTool }

func (*agentTool) DurableOperationPolicy() durable.OperationPolicy {
	return durable.OperationPolicy{MaxAttempts: 1}
}

// interruptibleAgentTool 在持久运行中把远端的等待输入转为 durable 等待。
type interruptibleAgentTool struct {
	*tools.BaseTool
	version string
}

func (t *interruptibleAgentTool) Descriptor() interfaces.ToolMetadata {
	return interfaces.ToolMetadata{Remote: true, IntentVersion: t.version, Interruptible: true}
}

// maxInputRounds 限制单次发送的连续输入轮数。
const maxInputRounds = 64

// Option 配置 Tool。
type Option func(*options)

type options struct {
	durableInput   *string
	delegationRole string
}

// WithDelegationRole appends role to the caller Principal's DelegationChain
// before forwarding the request to the remote A2A peer.
func WithDelegationRole(role string) Option {
	return func(o *options) { o.delegationRole = role }
}

// WithDurableInput 让 send 在持久运行中以 durable 等待处理远端的 input-required：每次发送记入日志，
// 任务等待输入时以 durable.Await 暂停，Continuation 的 Info 是该任务的 JSON；宿主以任意 JSON 恢复后，
// 该输入作为下一条消息发往同一任务，消息 ID 由原 message_id 派生，已完成的发送回放而不重发。
// version 是持久 intent 版本（ToolMetadata.IntentVersion），不能为空；此时工具不再声明持久策略。
// 不在持久运行中时 send 照旧返回等待输入的任务。
func WithDurableInput(version string) Option {
	return func(o *options) { o.durableInput = &version }
}

// Tool 将 send/get/cancel 暴露为一个工具；人工回复使用 task_id 和结构化 input。
// send 等到完成或等待输入后返回完整任务；不会自动替用户作审批决定。
func Tool(client *a2aclient.Client, name, description string, opts ...Option) (interfaces.Tool, error) {
	if client == nil || name == "" {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "A2A 客户端和工具名不能为空")
	}
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	if o.durableInput != nil && *o.durableInput == "" {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "A2A 持久输入需要版本")
	}
	schema := `{"type":"object","properties":{"action":{"type":"string","enum":["send","get","cancel"]},"message_id":{"type":"string"},"context_id":{"type":"string"},"task_id":{"type":"string"},"input":{}},"required":["action"],"additionalProperties":false}`
	t := tools.NewBaseTool(name, description, schema, func(ctx context.Context, in *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		if in == nil {
			return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "A2A 工具输入不能为空")
		}
		raw, err := json.Marshal(in.Args)
		if err != nil {
			return nil, err
		}
		var args struct {
			Action    string          `json:"action"`
			MessageID string          `json:"message_id"`
			ContextID string          `json:"context_id"`
			TaskID    string          `json:"task_id"`
			Input     json.RawMessage `json:"input"`
		}
		if err = json.Unmarshal(raw, &args, json.Strict); err != nil {
			return nil, err
		}
		var result any
		principal, hasPrincipal := interfaces.PrincipalFrom(ctx)
		if hasPrincipal && principal.Valid() {
			if o.delegationRole != "" {
				principal = principal.Delegate(o.delegationRole)
			}
			ctx = withOutboundPrincipal(ctx, principal)
		} else {
			hasPrincipal = false
		}
		switch args.Action {
		case "get":
			if args.TaskID == "" {
				return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "A2A 查询和取消需要 task_id")
			}
			req := &a2a.GetTaskRequest{ID: a2a.TaskID(args.TaskID)}
			if hasPrincipal {
				req.Tenant = principal.TenantID
			}
			result, err = client.GetTask(ctx, req)
		case "cancel":
			if args.TaskID == "" {
				return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "A2A 查询和取消需要 task_id")
			}
			req := &a2a.CancelTaskRequest{ID: a2a.TaskID(args.TaskID)}
			if hasPrincipal {
				req.Tenant = principal.TenantID
				req.SetMeta(PrincipalMetaKey, principal)
			}
			result, err = client.CancelTask(ctx, req)
		case "send":
			if args.MessageID == "" || len(args.Input) == 0 {
				return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "A2A 发送需要稳定 message_id 和 input")
			}
			send := func(ctx context.Context, messageID, contextID string, taskID a2a.TaskID, input json.RawMessage) (a2a.SendMessageResult, error) {
				var value any
				if err := json.Unmarshal(input, &value, json.UseNumber); err != nil {
					return nil, err
				}
				part := a2a.NewDataPart(value)
				if text, ok := value.(string); ok {
					part = a2a.NewTextPart(text)
				}
				msg := &a2a.Message{ID: messageID, Role: a2a.MessageRoleUser, ContextID: contextID, TaskID: taskID, Parts: a2a.ContentParts{part}}
				req := &a2a.SendMessageRequest{Message: msg}
				if hasPrincipal {
					req.Tenant = principal.TenantID
					req.SetMeta(PrincipalMetaKey, principal)
					msg.SetMeta(PrincipalMetaKey, principal)
				}
				return client.SendMessage(ctx, req)
			}
			if o.durableInput != nil && durable.CanWait(ctx) {
				result, err = sendDurable(ctx, send, args.MessageID, args.ContextID, a2a.TaskID(args.TaskID), args.Input)
				break
			}
			result, err = send(ctx, args.MessageID, args.ContextID, a2a.TaskID(args.TaskID), args.Input)
		default:
			return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "未知 A2A 操作")
		}
		if err != nil {
			return nil, err
		}
		return &interfaces.ToolOutput{Success: true, Result: result}, nil
	})
	t.WithMetadata(interfaces.ToolMetadata{Remote: true})
	if o.durableInput != nil {
		return &interruptibleAgentTool{BaseTool: t, version: *o.durableInput}, nil
	}
	return &agentTool{t}, nil
}

type sendFunc func(ctx context.Context, messageID, contextID string, taskID a2a.TaskID, input json.RawMessage) (a2a.SendMessageResult, error)

// sendDurable 把每次发送记为子操作，任务等待输入时以 durable.Await 暂停；恢复时重新进入，
// 已完成的发送与已收到的输入从日志回放。发送结果未知时（MaxAttempts 1）交由宿主处理，不盲目重发。
// 返回最后一次发送结果的 JSON。
func sendDurable(ctx context.Context, send sendFunc, messageID, contextID string, taskID a2a.TaskID, input json.RawMessage) (json.RawMessage, error) {
	base := messageID
	for step := 0; ; step++ {
		intentPayload := map[string]any{"message_id": messageID, "context_id": contextID, "task_id": taskID, "input": input}
		if p, ok := outboundPrincipal(ctx); ok {
			intentPayload["principal"] = p
		}
		intent, err := json.Marshal(intentPayload)
		if err != nil {
			return nil, err
		}
		record, err := durable.Do(ctx, fmt.Sprintf("a2a/send/%d", step), intent, durable.OperationPolicy{MaxAttempts: 1}, func(ctx context.Context) (json.RawMessage, error) {
			result, err := send(ctx, messageID, contextID, taskID, input)
			if err != nil {
				return nil, err
			}
			return json.Marshal(result)
		})
		if err != nil {
			return nil, err
		}
		var task struct {
			ID        a2a.TaskID     `json:"id"`
			ContextID string         `json:"contextId"`
			Status    a2a.TaskStatus `json:"status"`
		}
		if err = json.Unmarshal(record.Value, &task); err != nil || task.Status.State != a2a.TaskStateInputRequired {
			return record.Value, nil
		}
		if step >= maxInputRounds {
			return nil, agentErrors.Newf(agentErrors.KindInternal, "A2A 输入轮数超过 %d", maxInputRounds)
		}
		if input, err = durable.Await(ctx, durable.WaitToken[json.RawMessage](fmt.Sprintf("a2a/input/%d", step)), record.Value, nil); err != nil {
			return nil, err
		}
		messageID, contextID, taskID = fmt.Sprintf("%s/input/%d", base, step), task.ContextID, task.ID
	}
}
