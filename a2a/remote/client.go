// Package remote 通过官方 A2A 客户端发现和调用外部 Agent。
package remote

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2aclient/agentcard"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// PrincipalMetaKey is the A2A request/message metadata key used to propagate
// the caller Principal and its DelegationChain to remote A2A peers when
// explicitly enabled via WithPrincipalPropagation or WithPrincipalFilter.
const PrincipalMetaKey = "goagent.principal"

// PrincipalHeader is the HTTP header carrying the JSON-encoded caller
// Principal on outbound A2A requests created via Connect when explicitly
// enabled via WithPrincipalPropagation or WithPrincipalFilter.
const PrincipalHeader = "X-GoAgent-Principal"

type outboundPrincipalKey struct{}

// withOutboundPrincipal 记录本次外发的 Principal；传入无效 Principal 表示不外发。
func withOutboundPrincipal(ctx context.Context, p interfaces.Principal) context.Context {
	return context.WithValue(ctx, outboundPrincipalKey{}, p.Clone())
}

// outboundPrincipal 只返回 withOutboundPrincipal 记录的 Principal，不回退到上下文里的调用方 Principal：
// 未经宿主显式开启，不外发身份。
func outboundPrincipal(ctx context.Context) (interfaces.Principal, bool) {
	p, _ := ctx.Value(outboundPrincipalKey{}).(interfaces.Principal)
	return p.Clone(), p.Valid()
}

// PrincipalFromMetadata extracts a propagated Principal from A2A request or
// message metadata. The metadata is unsigned JSON: trust the result only when
// the transport authenticates the caller.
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

// PrincipalFromHeader extracts a propagated Principal from HTTP headers. The
// header is unsigned JSON: trust the result only when the transport
// authenticates the caller.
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

// ExtractTraceContext extracts a W3C Trace Context from inbound HTTP headers
// into ctx. Returns ctx unchanged when traceparent is absent or invalid (O-01).
func ExtractTraceContext(ctx context.Context, h http.Header) context.Context {
	if len(h) == 0 || strings.TrimSpace(h.Get("traceparent")) == "" {
		return ctx
	}
	return propagation.TraceContext{}.Extract(ctx, propagation.HeaderCarrier(h))
}

type principalTransport struct {
	base http.RoundTripper
}

func (t principalTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	var cloned *http.Request
	ensureClone := func() *http.Request {
		if cloned == nil {
			cloned = req.Clone(req.Context())
			if cloned.Header == nil {
				cloned.Header = make(http.Header)
			}
		}
		return cloned
	}
	if p, ok := outboundPrincipal(req.Context()); ok && req.Header.Get(PrincipalHeader) == "" {
		if data, err := json.Marshal(p); err == nil {
			ensureClone().Header.Set(PrincipalHeader, string(data))
		}
	}
	if req.Header.Get("traceparent") == "" && trace.SpanContextFromContext(req.Context()).IsValid() {
		propagation.TraceContext{}.Inject(req.Context(), propagation.HeaderCarrier(ensureClone().Header))
	}
	if cloned != nil {
		return base.RoundTrip(cloned)
	}
	return base.RoundTrip(req)
}

// Connect 使用宿主 HTTP client 完成能力发现和传输；调用方负责 Destroy。
// 返回官方客户端，直接支持流式发送、重订阅、查询与取消。
// 只跟随同源重定向，跨源重定向返回 KindInvalidConfig 错误。
// 只使用 Agent Card 中与发现地址同源的接口：宿主 client 可能带凭证，不能被远端声明的地址引向其他主机；
// 接口部署在其他源时，由宿主自行校验 Agent Card 后用 a2aclient.NewFromCard 连接。
// Agent Card 请求与直接用返回客户端发出的请求都不附带 ctx 中的 Principal；后者需要时由宿主在自己的传输层设置 PrincipalHeader。
func Connect(ctx context.Context, endpoint string, client *http.Client) (*a2aclient.Client, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || (u.Scheme != constants.HTTPScheme && u.Scheme != constants.HTTPSScheme) || u.User != nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "A2A 发现地址必须是 HTTP(S) URL")
	}
	var httpClient http.Client
	if client != nil {
		httpClient = *client
	}
	httpClient.Transport = principalTransport{base: httpClient.Transport}
	// 重定向后的请求同样经过 principalTransport，307/308 还会重发带 Principal 元数据的请求体，所以只跟随同源重定向。
	hostCheck := httpClient.CheckRedirect
	httpClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if !sameOrigin(req.URL, u) {
			return agentErrors.Newf(agentErrors.KindInvalidConfig, "A2A 不跟随跨源重定向")
		}
		if hostCheck != nil {
			return hostCheck(req, via)
		}
		if len(via) >= maxRedirects {
			return agentErrors.Newf(agentErrors.KindInvalidConfig, "A2A 重定向次数超过 %d", maxRedirects)
		}
		return nil
	}
	card, err := agentcard.NewResolver(&httpClient).Resolve(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	card.SupportedInterfaces = slices.DeleteFunc(card.SupportedInterfaces, func(i *a2a.AgentInterface) bool {
		if i == nil {
			return true
		}
		target, err := url.Parse(i.URL)
		return err != nil || !sameOrigin(target, u)
	})
	if len(card.SupportedInterfaces) == 0 {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "A2A Agent Card 没有与发现地址同源的接口")
	}
	return a2aclient.NewFromCard(ctx, card, a2aclient.WithDefaultsDisabled(), a2aclient.WithJSONRPCTransport(&httpClient), a2aclient.WithRESTTransport(&httpClient))
}

// maxRedirects 与 net/http 未设置 CheckRedirect 时的默认上限一致。
const maxRedirects = 10

func sameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme &&
		strings.EqualFold(a.Hostname(), b.Hostname()) &&
		originPort(a) == originPort(b)
}

// originPort returns the port used by u, defaulting to 80 for http and 443 for https.
func originPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	return getProtByScheme(u.Scheme)
}

// getProtByScheme returns the default port for a given scheme, or "80" if the scheme is unrecognized.
func getProtByScheme(scheme string) string {
	var schemes = map[string]string{
		constants.HTTPSScheme: constants.HTTPSSchemePort,
		constants.HTTPScheme:  constants.HTTPSchemePort,
	}
	if prot, ok := schemes[scheme]; ok {
		return prot
	}
	return constants.HTTPSchemePort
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
	durableInput    *string
	delegationRole  string
	principalFilter func(interfaces.Principal) (interfaces.Principal, bool)
}

// WithPrincipalPropagation opts in to sending the full caller Principal (after
// WithDelegationRole is applied) to the remote peer, in the HTTP header,
// request and message metadata, and as the request tenant. By default no
// Principal is sent; enable this only for a trusted peer whose transport
// authenticates the caller. If WithPrincipalFilter is also set, the last one
// wins.
func WithPrincipalPropagation() Option {
	return WithPrincipalFilter(func(p interfaces.Principal) (interfaces.Principal, bool) { return p, true })
}

// WithPrincipalFilter opts in to sending a filtered caller Principal to the
// remote peer, in the same places as WithPrincipalPropagation. filter receives
// a copy of the Principal after WithDelegationRole is applied and returns the
// Principal to send; returning false or a Principal without a subject sends
// none. Without this option (or WithPrincipalPropagation), no Principal is
// sent.
func WithPrincipalFilter(filter func(interfaces.Principal) (interfaces.Principal, bool)) Option {
	return func(o *options) { o.principalFilter = filter }
}

// WithDelegationRole appends role to the caller Principal's DelegationChain
// before it is sent to the remote A2A peer. It does not by itself send the
// Principal; see WithPrincipalPropagation and WithPrincipalFilter.
func WithDelegationRole(role string) Option {
	return func(o *options) { o.delegationRole = role }
}

// WithDurableInput makes send handle a remote input-required state with a
// durable wait inside a durable run. Each send is journaled; while the task
// waits for input the run pauses with durable.Await and the Continuation Info
// is the task JSON. The host resumes with any JSON, which is sent as the next
// message to the same task with an ID derived from the first message ID;
// completed sends are replayed, not resent, and the ownership of task_id is
// checked only before the first send. version is the durable intent
// version (ToolMetadata.IntentVersion) and must not be empty; the tool then no
// longer declares a durable policy. Outside a durable run send still returns
// the waiting task. A durable send requires ToolInput.CallID and
// ToolInput.ExecutionKey (the Dispatcher supplies both) and otherwise fails
// with KindInvalidConfig. The message ID and contextId are recorded in the
// send intent, so the session ID must stay the same across resumes: resuming
// under another session ID, or with another propagated Principal, fails with
// KindConflict. The wait is kept, and resuming with the original values
// continues.
func WithDurableInput(version string) Option {
	return func(o *options) { o.durableInput = &version }
}

// Tool exposes send, get and cancel as one tool; human replies use task_id
// and a structured input. send returns the full task once it completes or
// waits for input, and never makes approval decisions on the user's behalf.
// The message ID and contextId are derived by the framework and cannot be set
// by the model: the contextId from the tool name and the session
// (tools.SessionIDFrom), the message ID additionally from
// ToolInput.ExecutionKey and ToolInput.CallID. Without a durable journal or
// either of those, every call uses a fresh random message ID. get, cancel and
// send with task_id first fetch the task and only act on tasks whose contextId
// belongs to the current session.
// Calls without a session are rejected.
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
	schema := `{"type":"object","properties":{"action":{"type":"string","enum":["send","get","cancel"]},"task_id":{"type":"string"},"input":{}},"required":["action"],"additionalProperties":false}`
	t := tools.NewBaseTool(name, description, schema, func(ctx context.Context, in *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		if in == nil {
			return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "A2A 工具输入不能为空")
		}
		raw, err := json.Marshal(in.Args)
		if err != nil {
			return nil, err
		}
		var args struct {
			Action string          `json:"action"`
			TaskID string          `json:"task_id"`
			Input  json.RawMessage `json:"input"`
		}
		if err = json.Unmarshal(raw, &args, json.Strict); err != nil {
			return nil, err
		}
		sessionID := tools.SessionIDFrom(ctx)
		if sessionID == "" {
			return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "A2A 工具需要会话 ID 才能界定任务归属")
		}
		var result any
		principal, hasPrincipal := interfaces.PrincipalFrom(ctx)
		// 归属按入站主体界定，同名会话在不同租户或主体下不共用 contextId 与消息 ID。
		owner := []string{name, sessionID}
		if hasPrincipal && (principal.TenantID != "" || principal.Subject != "") {
			owner = []string{principal.TenantID, principal.Subject, name, sessionID}
		}
		contextID := derivedID("goagent-ctx-", owner...)
		if hasPrincipal && principal.Valid() && o.principalFilter != nil {
			if o.delegationRole != "" {
				principal = principal.Delegate(o.delegationRole)
			}
			principal, hasPrincipal = o.principalFilter(principal.Clone())
			hasPrincipal = hasPrincipal && principal.Valid()
		} else {
			hasPrincipal = false
		}
		if !hasPrincipal {
			principal = interfaces.Principal{}
		}
		ctx = withOutboundPrincipal(ctx, principal)
		// ownedTask 只返回 contextId 属于本会话的任务；其他任务与不存在同样拒绝，不暴露是否存在。
		ownedTask := func() (*a2a.Task, error) {
			req := &a2a.GetTaskRequest{ID: a2a.TaskID(args.TaskID)}
			if hasPrincipal {
				req.Tenant = principal.TenantID
			}
			task, err := client.GetTask(ctx, req)
			if err != nil && !errors.Is(err, a2a.ErrTaskNotFound) {
				return nil, err
			}
			if err != nil || task == nil || task.ContextID != contextID {
				return nil, agentErrors.Newf(agentErrors.KindNotFound, "A2A 任务不存在或不属于当前会话")
			}
			return task, nil
		}
		switch args.Action {
		case constants.A2AActionByGet:
			if args.TaskID == "" {
				return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "A2A 查询和取消需要 task_id")
			}
			result, err = ownedTask()
		case constants.A2AActionByCancel:
			if args.TaskID == "" {
				return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "A2A 查询和取消需要 task_id")
			}
			if _, err = ownedTask(); err != nil {
				return nil, err
			}
			req := &a2a.CancelTaskRequest{ID: a2a.TaskID(args.TaskID)}
			if hasPrincipal {
				req.Tenant = principal.TenantID
				req.SetMeta(PrincipalMetaKey, principal)
			}
			result, err = client.CancelTask(ctx, req)
			err = callFailure(ctx, err)
		case constants.A2AActionBySend:
			if len(args.Input) == 0 {
				return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "A2A 发送需要 input")
			}
			durableSend := o.durableInput != nil && durable.CanWait(ctx)
			// 供应方 CallID 可能跨轮复用（如每轮都从 call_0 开始）；Builder 只在有日志时给 CallID 加轮次，
			// 所以只有日志、执行键与 CallID 齐备时才能唯一标识一次调用。
			messageID := derivedID("goagent-msg-", append(slices.Clip(owner), in.ExecutionKey, in.CallID)...)
			if in.CallID == "" || in.ExecutionKey == "" || !durable.HasJournal(ctx) {
				if durableSend {
					return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "A2A 持久发送需要 CallID 与执行键")
				}
				// 没有可重试的调用身份，每次调用都是新消息。
				messageID = "goagent-msg-" + rand.Text()
			}
			// 首次发送一旦记账，归属已核对过，意图也绑定了 contextId；恢复时再查远端只会让一次网络失败丢掉人工输入。
			sent := false
			if durableSend && args.TaskID != "" {
				_, e := durable.InspectOperation(ctx, sendOperation(0))
				if e != nil && !errors.Is(e, os.ErrNotExist) {
					return nil, e
				}
				sent = e == nil
			}
			if args.TaskID != "" && !sent {
				if _, err = ownedTask(); err != nil {
					return nil, err
				}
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
				result, err := client.SendMessage(ctx, req)
				return result, callFailure(ctx, err)
			}
			if durableSend {
				result, err = sendDurable(ctx, send, messageID, contextID, a2a.TaskID(args.TaskID), args.Input)
				break
			}
			result, err = send(ctx, messageID, contextID, a2a.TaskID(args.TaskID), args.Input)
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

// derivedID 以长度前缀拼接各段后取 SHA-256，避免拼接歧义，也不把本地会话 ID、执行键与 CallID 原文发给远端。
func derivedID(prefix string, parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = fmt.Fprintf(h, "%d:%s", len(p), p)
	}
	return prefix + hex.EncodeToString(h.Sum(nil))
}

type sendFunc func(ctx context.Context, messageID, contextID string, taskID a2a.TaskID, input json.RawMessage) (a2a.SendMessageResult, error)

func sendOperation(step int) string { return fmt.Sprintf("a2a/send/%d", step) }

// sendDurable 把每次发送记为子操作，任务等待输入时以 durable.Await 暂停；恢复时重新进入，
// 已完成的发送与已收到的输入从日志回放。发送结果未知时（MaxAttempts 1）交由宿主处理，不盲目重发。
// 返回最后一次发送结果的 JSON。
func sendDurable(ctx context.Context, send sendFunc, messageID, contextID string, taskID a2a.TaskID, input json.RawMessage) (json.RawMessage, error) {
	base := messageID
	for step := 0; ; step++ {
		intentPayload := map[string]any{
			"message_id": messageID,
			"context_id": contextID,
			"task_id":    taskID,
			"input":      input,
		}
		if p, ok := outboundPrincipal(ctx); ok {
			intentPayload["principal"] = p
		}
		intent, err := json.Marshal(intentPayload)
		if err != nil {
			return nil, err
		}
		record, err := durable.Do(ctx, sendOperation(step), intent, durable.OperationPolicy{MaxAttempts: 1}, func(ctx context.Context) (json.RawMessage, error) {
			result, err := send(ctx, messageID, contextID, taskID, input)
			if err != nil {
				return nil, err
			}
			return json.Marshal(result)
		})
		if err != nil {
			return nil, innerFailure(err)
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
		// durable.Await 只返回最后一次发送结果的 JSON；宿主收到输入后继续发送，直到任务完成或不再等待输入。
		if input, err = durable.Await(ctx, durable.WaitToken[json.RawMessage](fmt.Sprintf("a2a/input/%d", step)), record.Value, nil); err != nil {
			return nil, err
		}
		messageID, contextID, taskID = fmt.Sprintf("%s/input/%d", base, step), task.ContextID, task.ID
	}
}
