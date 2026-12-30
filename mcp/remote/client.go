// Package remote adapts official MCP client sessions to goagent tools.
package remote

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
	"github.com/kart-io/goagent/tools"
)

// PrincipalMetaKey is the MCP _meta key used to propagate the caller
// Principal and its DelegationChain to remote MCP servers when explicitly
// enabled via WithPrincipalPropagation or WithPrincipalFilter.
const PrincipalMetaKey = "goagent.principal"

// PrincipalFromMeta extracts a propagated Principal from MCP request _meta.
//
// Security note: _meta is unsigned client-supplied JSON. Servers MUST only
// trust the extracted Principal when the MCP transport itself authenticates
// the caller (for example, mTLS or an authenticated internal gateway) (G-08).
func PrincipalFromMeta(meta mcp.Meta) (interfaces.Principal, bool) {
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

// principalFilter 决定外发的 Principal，见 WithPrincipalFilter 与 WithPrincipalPropagation。
type principalFilter = func(interfaces.Principal) (interfaces.Principal, bool)

func allowFullPrincipal(p interfaces.Principal) (interfaces.Principal, bool) {
	return p, p.Valid()
}

// TraceParentMetaKey and TraceStateMetaKey are the W3C Trace Context keys
// injected into MCP CallTool _meta when ctx carries a valid SpanContext (O-01).
const (
	TraceParentMetaKey = "traceparent"
	TraceStateMetaKey  = "tracestate"
)

// ExtractTraceContext extracts a W3C Trace Context from MCP request _meta into
// ctx. Returns ctx unchanged when traceparent is absent or invalid (O-01).
func ExtractTraceContext(ctx context.Context, meta mcp.Meta) context.Context {
	if len(meta) == 0 {
		return ctx
	}
	tp, _ := meta[TraceParentMetaKey].(string)
	if tp == "" {
		return ctx
	}
	carrier := propagation.MapCarrier{TraceParentMetaKey: tp}
	if ts, _ := meta[TraceStateMetaKey].(string); ts != "" {
		carrier[TraceStateMetaKey] = ts
	}
	return propagation.TraceContext{}.Extract(ctx, carrier)
}

func cloneCallParams(req *mcp.CallToolParams) *mcp.CallToolParams {
	if req == nil {
		return nil
	}
	cp := *req
	cp.Meta = maps.Clone(req.Meta)
	return &cp
}

func attachTraceMeta(ctx context.Context, req *mcp.CallToolParams) {
	if req == nil || ctx == nil || !trace.SpanContextFromContext(ctx).IsValid() {
		return
	}
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, carrier)
	tp := carrier[TraceParentMetaKey]
	if tp == "" {
		return
	}
	if req.Meta == nil {
		req.Meta = mcp.Meta{}
	}
	req.Meta[TraceParentMetaKey] = tp
	if ts := carrier[TraceStateMetaKey]; ts != "" {
		req.Meta[TraceStateMetaKey] = ts
	}
}

// attachPrincipalMeta 仅在宿主显式提供 filter（经 WithPrincipalPropagation 或 WithPrincipalFilter）时
// 才把 Principal 附到 CallTool _meta；默认不外发（G-08）。
func attachPrincipalMeta(ctx context.Context, req *mcp.CallToolParams, delegationRole string, filter principalFilter) {
	if req == nil || filter == nil {
		return
	}
	p, ok := interfaces.PrincipalFrom(ctx)
	if !ok || !p.Valid() {
		return
	}
	if delegationRole != "" {
		p = p.Delegate(delegationRole)
	}
	if p, ok = filter(p.Clone()); !ok || !p.Valid() {
		return
	}
	if req.Meta == nil {
		req.Meta = mcp.Meta{}
	}
	req.Meta[PrincipalMetaKey] = p
}

// Connect negotiates MCP over an SDK transport (StreamableClientTransport or
// CommandTransport, for example). The caller must Close the returned session.
func Connect(ctx context.Context, transport mcp.Transport) (*mcp.ClientSession, error) {
	return ConnectWithOptions(ctx, transport, nil)
}

// ConnectWithOptions lets the host configure an ElicitationHandler for the old
// protocol or SDK handlers such as sampling. By default, new-protocol input is
// handed to a savable continuation checkpoint; an explicit MultiRoundTrip
// option is left unchanged.
func ConnectWithOptions(ctx context.Context, transport mcp.Transport, options *mcp.ClientOptions) (*mcp.ClientSession, error) {
	var opts mcp.ClientOptions
	if options != nil {
		opts = *options
	}
	// 由适配器显式处理输入，避免 SDK 在没有人工处理器时提前丢失续接结果。
	if opts.MultiRoundTrip == nil {
		opts.MultiRoundTrip = &mcp.MultiRoundTripOptions{Disabled: true}
	}
	if opts.Capabilities == nil {
		opts.Capabilities = &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}}}
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "goagent", Version: execscope.BuildVersion()}, &opts)
	return client.Connect(ctx, transport, nil)
}

// Option configures the tools adapted by Tools.
type Option func(*options)

type options struct {
	name               func(string) (string, bool)
	rejectToolErrs     bool
	policy             *durable.OperationPolicy
	inputHandler       InputHandler
	maxInputRounds     int
	durableInput       *string
	delegationRole     string
	filter             principalFilter
	propagatePrincipal bool
}

// WithPrincipalPropagation opts in to attaching the full caller Principal
// (after WithDelegationRole is applied) to CallTool _meta. By default no
// Principal is sent to remote MCP servers; enable this only when the transport
// authenticates the caller to a trusted MCP server (G-08).
func WithPrincipalPropagation() Option {
	return func(o *options) {
		o.propagatePrincipal = true
		o.filter = allowFullPrincipal
	}
}

// WithPrincipalFilter opts in to attaching a filtered caller Principal to
// CallTool _meta. filter receives a copy of the Principal after
// WithDelegationRole is applied and returns the Principal to send; returning
// false or a Principal without a subject sends none. Without this option (or
// WithPrincipalPropagation), no Principal is sent. The filter is not
// serialized with an InputRequiredError: a restored checkpoint from a filtered
// tool continues without any Principal.
func WithPrincipalFilter(filter func(interfaces.Principal) (interfaces.Principal, bool)) Option {
	return func(o *options) {
		o.propagatePrincipal = false
		o.filter = filter
	}
}

// WithDelegationRole appends role to the caller Principal's DelegationChain
// before attaching it to MCP CallTool _meta.
func WithDelegationRole(role string) Option {
	return func(o *options) { o.delegationRole = role }
}

// WithDurableInput makes remote tools handle input requests in durable runs by
// durable waiting: each remote call is journaled, and when the remote side
// requests input the tool pauses with durable.Await, whose Continuation
// Info is the JSON of an InputRequiredError. After the host resumes with the
// JSON of an mcp.InputResponseMap, the continuation is sent, and completed
// remote calls are replayed rather than resent. version is the durable intent
// version (ToolMetadata.IntentVersion) and cannot be combined with
// WithDurablePolicy. Outside durable runs, WithInputHandler is used, or an
// InputRequiredError is returned.
//
// A durable operation may Invoke these tools directly several times, one after
// another; the operation must make its calls in the same order when it is
// re-entered. After a failed call, repeating it with the same arguments
// returns the recorded failure instead of resending, while different arguments
// make a new call. Concurrent direct calls to one remote tool are refused:
// wrap each in its own durable.Do, or call through a Dispatcher.
//
// A propagated Principal is part of the
// journaled intent, so a resume whose Principal differs is refused with
// durable.ErrOperationIntentChanged; the wait is kept, and resuming with the
// original Principal continues.
func WithDurableInput(version string) Option {
	return func(o *options) { o.durableInput = &version }
}

// WithInputHandler lets the host collect human input; it does not auto-approve
// or guess sampling or roots requests. The maximum number of rounds bounds
// consecutive input and empty-input request retries; each round still honors
// the caller's context.
func WithInputHandler(handler InputHandler, maxRounds int) Option {
	return func(o *options) { o.inputHandler = handler; o.maxInputRounds = maxRounds }
}

// WithToolName decides the name each remote tool exposes to the model;
// returning false omits that tool.
func WithToolName(name func(remote string) (string, bool)) Option {
	return func(o *options) { o.name = name }
}

// WithToolErrorsAsRejected passes error results returned by remote tools
// (IsError) to the model as tools.Rejected instead of aborting the run.
// Connection and protocol errors are still returned as Go errors.
func WithToolErrorsAsRejected() Option {
	return func(o *options) { o.rejectToolErrs = true }
}

// WithDurablePolicy declares the tool's journal policy in durable runs
// (tools.DurablePolicyProvider). For example, with MaxAttempts set to 1,
// interrupted or failed calls are not rerun on resume, so remote calls whose
// side effects cannot be confirmed are not blindly retried.
func WithDurablePolicy(p durable.OperationPolicy) Option {
	return func(o *options) { o.policy = &p }
}

// Tools lists all pages and adapts each remote tool. Session lifetime must exceed
// tool use. Authentication and transport limits are configured on the SDK client
// transport; remote error results become Go errors instead of successful outputs
// unless WithToolErrorsAsRejected is given.
func Tools(ctx context.Context, session *mcp.ClientSession, opts ...Option) ([]interfaces.Tool, error) {
	if session == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "MCP session is required")
	}
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	if o.inputHandler != nil && (o.maxInputRounds < 1 || o.maxInputRounds > maxInputRounds) {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "MCP 输入轮数必须在1到64之间")
	}
	if o.durableInput != nil && (*o.durableInput == "" || o.policy != nil) {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "MCP 持久输入需要版本，且不能与持久策略同用")
	}
	var result []interfaces.Tool
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return nil, err
		}
		name := tool.Name
		if o.name != nil {
			var ok bool
			if name, ok = o.name(tool.Name); !ok {
				continue
			}
		}
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil {
			return nil, fmt.Errorf("MCP tool schema %s: %w", tool.Name, err)
		}
		rt := &remoteTool{session: session, name: name, remoteName: tool.Name, description: tool.Description, schema: string(schema), rejectToolErrs: o.rejectToolErrs, inputHandler: o.inputHandler, maxInputRounds: o.maxInputRounds, delegationRole: o.delegationRole, filter: o.filter, propagatePrincipal: o.propagatePrincipal}
		if o.durableInput != nil {
			rt.durableInput = *o.durableInput
		}
		if o.policy != nil {
			result = append(result, &policyTool{remoteTool: rt, policy: *o.policy})
		} else {
			result = append(result, rt)
		}
	}
	return result, nil
}

type remoteTool struct {
	session                               *mcp.ClientSession
	name, remoteName, description, schema string
	rejectToolErrs                        bool
	inputHandler                          InputHandler
	maxInputRounds                        int
	durableInput                          string
	delegationRole                        string
	filter                                principalFilter
	propagatePrincipal                    bool
}

// maxInputRounds 限制单次调用的连续输入轮数。
const maxInputRounds = 64

// maxErrorDetailBytes 限制取自内嵌资源或结构化内容的错误说明长度，它会进入错误与模型上下文。
const maxErrorDetailBytes = 4096

// Descriptor implements interfaces.DescribedTool. The tool is Remote, and
// interruptible only with WithDurableInput.
func (t *remoteTool) Descriptor() interfaces.ToolMetadata {
	if t.durableInput == "" {
		return interfaces.ToolMetadata{Remote: true}
	}
	return interfaces.ToolMetadata{Remote: true, IntentVersion: t.durableInput, Interruptible: true}
}

type policyTool struct {
	*remoteTool
	policy durable.OperationPolicy
}

func (t *policyTool) DurableOperationPolicy() durable.OperationPolicy { return t.policy }

var _ tools.DurablePolicyProvider = (*policyTool)(nil)

func (t *remoteTool) Name() string        { return t.name }
func (t *remoteTool) Description() string { return t.description }
func (t *remoteTool) ArgsSchema() string  { return t.schema }
func (t *remoteTool) Invoke(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
	if input == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "MCP tool input is required")
	}
	request := &mcp.CallToolParams{Name: t.remoteName, Arguments: input.Args}
	attachPrincipalMeta(ctx, request, t.delegationRole, t.filter)
	if t.durableInput != "" && durable.CanWait(ctx) {
		result, err := t.invokeDurable(ctx, request)
		if err != nil {
			return nil, err
		}
		return t.output(result)
	}
	result, err := t.call(ctx, request)
	if err != nil {
		return nil, err
	}
	if result.NeedsInput() {
		pending, err := pendingCall(request, result, t.delegationRole, t.filter, t.propagatePrincipal)
		if err != nil {
			return nil, err
		}
		for round := 0; ; round++ {
			if t.inputHandler == nil || round >= t.maxInputRounds {
				return nil, pending
			}
			if err = ctx.Err(); err != nil {
				return nil, errors.Join(err, pending)
			}
			responses, e := t.inputHandler(ctx, pending)
			if e != nil {
				return nil, errors.Join(fmt.Errorf("MCP 输入处理失败: %w", e), pending)
			}
			// 尚未发送时 ctx 已结束，检查点仍然有效。
			if err = ctx.Err(); err != nil {
				return nil, errors.Join(err, pending)
			}
			result, e = pending.Continue(ctx, t.session, responses)
			if e != nil {
				next, ok := e.(*InputRequiredError)
				if !ok {
					// 续接可能已生效：不再交还旧检查点，避免宿主据此重复执行。
					if interrupted(ctx, e) || errors.Is(e, durable.ErrEffectUnknown) {
						return nil, e
					}
					return nil, errors.Join(e, pending)
				}
				pending = next
				continue
			}
			break
		}
	}
	return t.output(result)
}

func (t *remoteTool) call(ctx context.Context, request *mcp.CallToolParams) (*mcp.CallToolResult, error) {
	// 出站调用前克隆请求并注入当前 Span 的 W3C Trace Context，不污染调用方用于持久意图哈希的 request（O-01）。
	outbound := cloneCallParams(request)
	attachTraceMeta(ctx, outbound)
	result, err := callTool(ctx, t.session, outbound)
	if err != nil {
		return nil, callFailure(ctx, fmt.Errorf("MCP tool %s: %w", t.name, err))
	}
	if result == nil {
		return nil, callFailure(ctx, agentErrors.Newf(agentErrors.KindInternal, "MCP tool %s returned nil result", t.name))
	}
	return result, nil
}

// callTool 发出调用。远端的畸形响应（如 inputRequests 含 null）会让 SDK 解码 panic，这里转为错误；
// 远端可能已执行，由调用方按结果未知处理。
// nil 参数改为不带类型的 nil，由 SDK 发送空对象而不是 null；r 会被修改，但不影响已计算的持久意图。
func callTool(ctx context.Context, s *mcp.ClientSession, r *mcp.CallToolParams) (result *mcp.CallToolResult, err error) {
	defer func() {
		if p := recover(); p != nil {
			result, err = nil, agentErrors.Newf(agentErrors.KindInternal, "处理 MCP 响应时发生 panic: %v", p)
		}
	}()
	switch args := r.Arguments.(type) {
	case map[string]any:
		if args == nil {
			r.Arguments = nil
		}
	case json.RawMessage:
		if string(args) == "null" {
			r.Arguments = nil
		}
	}
	result, err = s.CallTool(ctx, r)
	if result != nil {
		// 服务端每次都附带自身信息，可含数 KB 的内嵌图标；结果会整体交给模型，宿主可从会话的 InitializeResult 取得它。
		delete(result.Meta, mcp.MetaKeyServerInfo)
	}
	return result, err
}

// invokeDurable 把每次远端调用记为子操作，输入请求以 durable.Await 等待；恢复时重新进入，
// 已完成的调用与已收到的输入从日志回放。远端调用结果未知时（MaxAttempts 1）交由宿主处理，不盲目重发。
//
// 同一操作内可以多次调用同一工具：子操作键带调用序号，见 execscope.CallSlots。
func (t *remoteTool) invokeDurable(ctx context.Context, request *mcp.CallToolParams) (final *mcp.CallToolResult, finalErr error) {
	first, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	// 执行键一并计入：操作内绑定了不同执行键的分支各有自己的记录。
	slot, release, ok := execscope.CallSlotsFrom(ctx).Claim(durable.ChildKey(durable.ExecutionKey(ctx), t.remoteName), string(first))
	if !ok {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "MCP tool %s: 同一持久操作内不能并发直接调用同一远端工具，请让每次调用各在自己的 durable.Do 中执行", t.name)
	}
	outcome := execscope.CallFailed
	defer func() {
		switch {
		case errors.Is(finalErr, durable.ErrOperationIntentChanged):
			outcome = execscope.CallRefused
		case finalErr == nil && final != nil && !final.IsError:
			outcome = execscope.CallSucceeded
		}
		release(outcome)
	}()
	call := func(step int, request *mcp.CallToolParams) (*mcp.CallToolResult, error) {
		intent, err := json.Marshal(request)
		if err != nil {
			return nil, err
		}
		record, err := durable.Do(ctx, fmt.Sprintf("mcp/call/%d/%d/%s", slot, step, t.remoteName), intent, durable.OperationPolicy{MaxAttempts: 1}, func(ctx context.Context) (json.RawMessage, error) {
			result, err := t.call(ctx, request)
			if err != nil {
				return nil, err
			}
			return json.Marshal(result)
		})
		if err != nil {
			return nil, innerFailure(err)
		}
		var result mcp.CallToolResult
		if err = json.Unmarshal(record.Value, &result); err != nil {
			return nil, err
		}
		return &result, nil
	}
	result, err := call(0, request)
	for step := 0; err == nil && result.NeedsInput(); step++ {
		if step >= maxInputRounds {
			return nil, agentErrors.Newf(agentErrors.KindInternal, "MCP tool %s 输入轮数超过 %d", t.name, maxInputRounds)
		}
		pending, e := pendingCall(request, result, t.delegationRole, t.filter, t.propagatePrincipal)
		if e != nil {
			return nil, e
		}
		decode := func(raw json.RawMessage) (*mcp.CallToolParams, error) {
			responses, err := decodeResponses(raw)
			if err != nil {
				return nil, err
			}
			return pending.params(responses)
		}
		raw, e := durable.Await(ctx, durable.WaitToken[json.RawMessage](fmt.Sprintf("mcp/input/%d/%d/%s", slot, step, t.remoteName)), pending, func(raw json.RawMessage) error {
			_, err := decode(raw)
			return err
		})
		if e != nil {
			return nil, e
		}
		if request, e = decode(raw); e != nil {
			return nil, e
		}
		attachPrincipalMeta(ctx, request, t.delegationRole, t.filter)
		result, err = call(step+1, request)
	}
	return result, err
}

// decodeResponses 解码宿主恢复时提供的输入。SDK 把表单内容的数字解成 float64，这里按原文重新取一遍，
// 避免大整数被改成另一个值后发给远端。
func decodeResponses(raw json.RawMessage) (mcp.InputResponseMap, error) {
	var responses mcp.InputResponseMap
	if err := json.Unmarshal(raw, &responses); err != nil {
		return nil, err
	}
	for id, response := range responses {
		result, ok := response.(*mcp.ElicitResult)
		if !ok || len(result.Content) == 0 {
			continue
		}
		var exact map[string]struct {
			Content map[string]any `json:"content"`
		}
		if err := json.Unmarshal(raw, &exact, json.UseNumber); err != nil {
			return nil, err
		}
		result.Content = exact[id].Content
	}
	return responses, nil
}

func (t *remoteTool) output(result *mcp.CallToolResult) (*interfaces.ToolOutput, error) {
	if result.IsError {
		if t.rejectToolErrs {
			return tools.Rejected(fmt.Sprintf("MCP tool %s returned an error: %s", t.name, errorText(result)), nil), nil
		}
		return nil, agentErrors.Newf(agentErrors.KindInternal, "MCP tool %s: %s", t.name, errorText(result))
	}
	// Keep the complete MCP result, including text, images and structured content.
	return &interfaces.ToolOutput{Result: result, Success: true}, nil
}

// errorText 取错误结果的说明：GetError 只在客户端侧设置时非空，服务端通常以文本内容返回错误信息；
// 没有文本时依次取内嵌资源的文本与结构化内容的 JSON。
func errorText(result *mcp.CallToolResult) string {
	if err := result.GetError(); err != nil {
		return err.Error()
	}
	var texts, resources []string
	for _, c := range result.Content {
		switch c := c.(type) {
		case *mcp.TextContent:
			texts = append(texts, c.Text)
		case *mcp.EmbeddedResource:
			if c.Resource != nil && c.Resource.Text != "" {
				resources = append(resources, c.Resource.Text)
			}
		}
	}
	if text := strings.Join(texts, "\n"); strings.TrimSpace(text) != "" {
		return text
	}
	detail := strings.Join(resources, "\n")
	if strings.TrimSpace(detail) == "" && result.StructuredContent != nil {
		if raw, err := json.Marshal(result.StructuredContent); err == nil {
			detail = string(raw)
		}
	}
	if detail == "" {
		return "no error message"
	}
	if len(detail) > maxErrorDetailBytes {
		detail = strings.ToValidUTF8(detail[:maxErrorDetailBytes], "") + "..."
	}
	return detail
}
