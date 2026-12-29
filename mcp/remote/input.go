package remote

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
)

// InputHandler collects host input for a pending remote tool call (see
// WithInputHandler). It returns one response per request in the error, or an
// error to abort the call.
type InputHandler func(context.Context, *InputRequiredError) (mcp.InputResponseMap, error)

// InputRequiredError is a serializable continuation checkpoint; the host can
// save it and continue with a reconnected session. Whether continuation across
// sessions is allowed is still up to the remote service; the initial
// stateless call is not resent here.
type InputRequiredError struct {
	Name           string              `json:"name"`
	Arguments      json.RawMessage     `json:"arguments"`
	RequestState   string              `json:"request_state"`
	Requests       mcp.InputRequestMap `json:"requests"`
	DelegationRole string              `json:"delegation_role,omitempty"`
	// PrincipalFiltered records that the tool had WithPrincipalFilter; a
	// restored checkpoint without the filter continues without any Principal.
	PrincipalFiltered bool `json:"principal_filtered,omitempty"`
	// PropagatePrincipal records that the tool opted in to full Principal
	// propagation via WithPrincipalPropagation.
	PropagatePrincipal bool `json:"propagate_principal,omitempty"`

	filter principalFilter
}

// Error implements the error interface.
func (e *InputRequiredError) Error() string {
	return fmt.Sprintf("MCP 工具 %s 等待宿主输入", e.Name)
}

// Unwrap returns an internal sentinel error classifying this failure.
func (e *InputRequiredError) Unwrap() error {
	return agentErrors.Newf(agentErrors.KindInternal, "MCP 需要输入续接")
}

func pendingCall(r *mcp.CallToolParams, result *mcp.CallToolResult, delegationRole string, filter principalFilter, propagateFull bool) (*InputRequiredError, error) {
	args, err := json.Marshal(r.Arguments)
	if err != nil {
		return nil, err
	}
	return &InputRequiredError{
		Name:               r.Name,
		Arguments:          args,
		RequestState:       result.RequestState,
		Requests:           result.InputRequests,
		DelegationRole:     delegationRole,
		PrincipalFiltered:  filter != nil && !propagateFull,
		PropagatePrincipal: propagateFull,
		filter:             filter,
	}, nil
}

// Continue resends the pending call on session s with responses, which must
// answer every request in e with a matching response type. If the remote side
// asks for more input, it returns a new *InputRequiredError.
//
// List tools on a reconnected session (see Tools) before calling Continue: the
// SDK derives Mcp-Param-* headers from the listed schema, and servers that
// annotate parameters with x-mcp-header reject calls without them.
//
// An error matching durable.ErrEffectUnknown, or a context error, means the
// request may already have taken effect: check with the remote side before
// calling Continue on e again.
func (e *InputRequiredError) Continue(ctx context.Context, s *mcp.ClientSession, responses mcp.InputResponseMap) (*mcp.CallToolResult, error) {
	if s == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "MCP 续接参数无效")
	}
	r, err := e.params(responses)
	if err != nil {
		return nil, err
	}
	filter := e.filter
	if filter == nil && e.PropagatePrincipal && !e.PrincipalFiltered {
		filter = allowFullPrincipal
	}
	attachPrincipalMeta(ctx, r, e.DelegationRole, filter)
	attachTraceMeta(ctx, r)
	result, err := callTool(ctx, s, r)
	if err != nil {
		return nil, callFailure(ctx, err)
	}
	if result == nil {
		return nil, callFailure(ctx, agentErrors.Newf(agentErrors.KindInternal, "MCP 返回空结果"))
	}
	if result.NeedsInput() {
		next, err := pendingCall(r, result, e.DelegationRole, filter, e.PropagatePrincipal)
		if err != nil {
			return nil, err
		}
		return nil, next
	}
	return result, nil
}

// params 校验输入响应与等待中的请求一一对应，构造携带原业务参数与请求状态的续接调用。
func (e *InputRequiredError) params(responses mcp.InputResponseMap) (*mcp.CallToolParams, error) {
	if e == nil || e.Name == "" || !json.Valid(e.Arguments) || len(responses) != len(e.Requests) {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "MCP 续接参数无效")
	}
	for id, req := range e.Requests {
		response, ok := responses[id]
		if !ok || response == nil {
			return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "MCP 续接缺少输入响应")
		}
		valid := false
		switch req.(type) {
		case *mcp.ElicitParams:
			r, ok := response.(*mcp.ElicitResult)
			valid = ok && r != nil && (r.Action == "accept" || r.Action == "decline" || r.Action == "cancel")
		default:
			valid = legacyResponseMatches(req, response)
		}
		if !valid {
			return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "MCP 输入响应类型不匹配")
		}
	}
	return &mcp.CallToolParams{Name: e.Name, Arguments: e.Arguments, RequestState: e.RequestState, InputResponses: responses}, nil
}

// legacyResponseMatches 保留官方仍支持的 roots/sampling 续接，不能把旧协议响应当成无效类型。
//
//nolint:staticcheck // MCP 2026-07-28 起弃用但仍处于至少十二个月过渡期；宿主显式授权后继续兼容。
func legacyResponseMatches(req mcp.InputRequest, response mcp.InputResponse) bool {
	switch req.(type) {
	case *mcp.ListRootsParams:
		r, ok := response.(*mcp.ListRootsResult)
		return ok && r != nil
	case *mcp.CreateMessageParams:
		r, ok := response.(*mcp.CreateMessageResult)
		return ok && r != nil
	case *mcp.CreateMessageWithToolsParams:
		r, ok := response.(*mcp.CreateMessageWithToolsResult)
		return ok && r != nil
	default:
		return false
	}
}
