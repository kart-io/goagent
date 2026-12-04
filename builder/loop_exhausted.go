package builder

import (
	"fmt"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools/toolargs"
)

// maxAttemptArgRunes 限制 ToolAttempt.Args 的长度，交接记录只用于辨认调用。
const maxAttemptArgRunes = 200

// LoopExhaustedError reports that the model/tool loop ended without an answer.
// Code is errors.CodeExecutionLimit when MaxIterations ran out, and
// errors.CodeLoopStopped when a PreStep hook returned Stop; Hook then names
// that hook. Attempts lets a caller hand the task to a person or another agent
// without reading the run journal.
type LoopExhaustedError struct {
	Code agentErrors.ErrorCode
	// Rounds is the number of loop steps started, including the one that
	// ended the loop.
	Rounds int
	// Hook and Reason are set only for CodeLoopStopped.
	Hook   string
	Reason string
	// LastFailure is the text of the most recent failed tool result, if the
	// latest call failed, cut to 500 characters.
	LastFailure string
	// Attempts lists every tool call the model requested in this run, in the
	// order the model issued them, including calls that were refused before
	// running.
	Attempts []ToolAttempt
}

// ToolAttempt is one tool call requested by the model.
type ToolAttempt struct {
	// Round is the loop step in which the model requested the call.
	Round int
	Tool  string
	// Args is the call's arguments as JSON with sorted keys, cut to 200
	// characters. It may contain user data and is never part of Error().
	Args string
	// Code is empty when the call succeeded. Otherwise it is
	// errors.CodeToolRejected for a business rejection, CodeToolValidation
	// for invalid arguments, CodeToolNotFound for a tool that was not offered,
	// the original error's code for an error fed back to the model (an error
	// with no code or with CodeInternal counts as CodeToolExecution),
	// CodeExecutionLimit for a call left unrun because no model request
	// remained to read its result, and CodeToolExecution for any other failed
	// result. Calls returned in a final round that offered no tools are
	// recorded as CodeToolNotFound.
	Code agentErrors.ErrorCode
}

// Error describes why the loop ended and the latest tool failure.
func (e *LoopExhaustedError) Error() string {
	msg := "模型调用达到 MaxIterations 上限，尚未生成答案"
	if e.Code == agentErrors.CodeLoopStopped {
		msg = fmt.Sprintf("钩子 %q 停止了循环，尚未生成答案：%s", e.Hook, e.Reason)
	}
	if e.LastFailure != "" {
		msg += "；最近一次工具失败：" + e.LastFailure
	}
	return msg
}

// ErrorCode returns Code, so errors.GetCode classifies the error.
func (e *LoopExhaustedError) ErrorCode() agentErrors.ErrorCode { return e.Code }

// attemptArgs 返回键按序排列的 JSON；参数不是对象时保留原文，同样截断。
func attemptArgs(raw string) string {
	if args, ok := toolargs.Parse(raw); ok {
		if b, err := json.Marshal(args, json.NoEscapeHTML); err == nil {
			raw = string(b)
		}
	}
	return truncateRunes(raw, maxAttemptArgRunes)
}

func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// attemptCode 按 ToolAttempt.Code 的约定分类一次调用的结果。
func attemptCode(out *interfaces.ToolOutput, invalid, fed agentErrors.ErrorCode) agentErrors.ErrorCode {
	switch {
	case invalid != "":
		return invalid
	case fed == agentErrors.CodeInternal:
		// 反馈给模型的结果形同业务拒绝，未带错误码的原始错误须按执行失败记。
		return agentErrors.CodeToolExecution
	case fed != "":
		return fed
	case out.Success:
		return ""
	case isRejectedResult(out):
		return agentErrors.CodeToolRejected
	case isArgumentErrorResult(out):
		return agentErrors.CodeToolValidation
	default:
		return agentErrors.CodeToolExecution
	}
}
