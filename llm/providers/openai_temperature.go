package providers

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/sashabaranov/go-openai"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
)

type zeroTemperatureKey struct{}

func withOpenAITemperature(ctx context.Context, temperature float64) context.Context {
	return context.WithValue(ctx, zeroTemperatureKey{}, temperature == 0)
}

type emptyToolContentKey struct{}

func withEmptyToolContent(ctx context.Context) context.Context {
	return context.WithValue(ctx, emptyToolContentKey{}, true)
}

// omittedFieldsDoer 补齐 SDK 的 omitempty 丢失的字段：零温，以及空工具结果的 content（协议要求 tool 消息必须有）。
// 不修改 SDK、其他请求或其他端点。使用 RawMessage 保留工具参数中的大整数等字段，不经 float64 往返。
type omittedFieldsDoer struct{ next openai.HTTPDoer }

func (d omittedFieldsDoer) Do(request *http.Request) (*http.Response, error) {
	zero, _ := request.Context().Value(zeroTemperatureKey{}).(bool)
	emptyTool, _ := request.Context().Value(emptyToolContentKey{}).(bool)
	if !zero && !emptyTool || !isChatCompletionsPost(request) {
		return d.next.Do(request)
	}
	data, err := io.ReadAll(request.Body)
	_ = request.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("读取对话请求：%w", err)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("解析对话请求：%w", err)
	}
	if payload == nil {
		return nil, agentErrors.Newf(agentErrors.KindInternal, "对话请求必须为 JSON 对象")
	}
	if zero {
		payload["temperature"] = json.RawMessage("0")
	}
	if emptyTool {
		if payload["messages"], err = fillToolContent(payload["messages"]); err != nil {
			return nil, fmt.Errorf("补齐工具结果：%w", err)
		}
	}
	data, err = json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	request = request.Clone(request.Context())
	request.Body = io.NopCloser(bytes.NewReader(data))
	request.ContentLength = int64(len(data))
	request.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }
	request.Header.Del("Content-Length")
	return d.next.Do(request)
}

// fillToolContent 为缺 content 的 tool 消息补空字符串，其余消息保留原文。
func fillToolContent(raw json.RawMessage) (json.RawMessage, error) {
	var messages []json.RawMessage
	if err := json.Unmarshal(raw, &messages); err != nil {
		return nil, err
	}
	for i := range messages {
		var message map[string]json.RawMessage
		if err := json.Unmarshal(messages[i], &message); err != nil {
			return nil, err
		}
		if _, ok := message["content"]; ok || string(message["role"]) != `"tool"` {
			continue
		}
		message["content"] = json.RawMessage(`""`)
		filled, err := json.Marshal(message)
		if err != nil {
			return nil, err
		}
		messages[i] = filled
	}
	return json.Marshal(messages)
}
