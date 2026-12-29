// Package agentbench 提供 GoAgent 的可复现任务评测与外部请求计量。
package agentbench

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/evaluation"
	"github.com/kart-io/goagent/interfaces"
)

// Meter 在SDK 之外执行请求预算和用量计量，包含重试请求。
// 每个实验使用独立实例，Token 阈值只阻止后续请求，不是硬性计费上限。
type Meter struct {
	Endpoint     string
	Budget       evaluation.Budget
	Client       *http.Client
	mu           sync.Mutex
	measurements evaluation.Measurements
}

func (m *Meter) Measurements() evaluation.Measurements {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.measurements
}

// record 用 next 取代同一请求先前报告的 prev；first 表示该请求首次报告用量。
func (m *Meter) record(prev, next interfaces.TokenUsage, first bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u := &m.measurements.Usage
	u.PromptTokens += next.PromptTokens - prev.PromptTokens
	u.CompletionTokens += next.CompletionTokens - prev.CompletionTokens
	u.TotalTokens += next.TotalTokens - prev.TotalTokens
	u.CachedTokens += next.CachedTokens - prev.CachedTokens
	u.ReasoningTokens += next.ReasoningTokens - prev.ReasoningTokens
	u.ToolUsePromptTokens += next.ToolUsePromptTokens - prev.ToolUsePromptTokens
	if first {
		m.measurements.UsageReports++
	}
}

func (m *Meter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/chat/completions" {
		http.Error(w, "仅支持聊天补全", http.StatusNotFound)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	if err != nil {
		http.Error(w, "请求读取失败", http.StatusBadRequest)
		return
	}
	// 值保持原始字节：解码成 any 会把超过 2^53 的整数舍入。
	var body map[string]json.RawMessage
	if json.Unmarshal(data, &body) != nil || body == nil {
		http.Error(w, "请求必须为 JSON 对象", http.StatusBadRequest)
		return
	}
	// 统一模型和生成预算，调用方提示词与工具协议保留原样。
	overrides := map[string]any{"model": m.Budget.Model}
	present := func(field string) bool { return len(body[field]) > 0 && string(body[field]) != "null" }
	if present("max_completion_tokens") {
		// 推理模型只接受 max_completion_tokens，且拒绝 temperature：保留调用方的字段，不补写它没发的温度。
		overrides["max_completion_tokens"] = m.Budget.MaxOutputTokens
		delete(body, "max_tokens")
		if present("temperature") {
			overrides["temperature"] = m.Budget.Temperature
		}
	} else {
		overrides["max_tokens"] = m.Budget.MaxOutputTokens
		delete(body, "max_completion_tokens")
		overrides["temperature"] = m.Budget.Temperature
	}
	if string(body["stream"]) == "true" {
		overrides["stream_options"] = map[string]any{"include_usage": true}
	}
	for field, value := range overrides {
		if body[field], err = json.Marshal(value); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	data, err = json.Marshal(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	m.mu.Lock()
	if m.Budget.MaxCalls <= 0 || m.Budget.MaxOutputTokens <= 0 || m.Budget.Model == "" {
		m.mu.Unlock()
		http.Error(w, "预算无效", http.StatusBadRequest)
		return
	}
	if m.measurements.Calls >= m.Budget.MaxCalls || (m.Budget.ObservedTokens > 0 && m.measurements.Usage.TotalTokens >= m.Budget.ObservedTokens) {
		m.mu.Unlock()
		http.Error(w, "评测预算耗尽", http.StatusTooManyRequests)
		return
	}
	m.measurements.Calls++
	m.mu.Unlock()
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, strings.TrimRight(m.Endpoint, "/")+"/chat/completions", bytes.NewReader(data))
	if err != nil {
		http.Error(w, "上游地址无效", http.StatusBadGateway)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", r.Header.Get("Authorization"))
	client := m.Client
	if client == nil {
		client = http.DefaultClient
	}
	response, err := client.Do(req)
	if err != nil {
		http.Error(w, "上游请求失败", http.StatusBadGateway)
		return
	}
	defer func() { _ = response.Body.Close() }()
	w.Header().Set("Content-Type", response.Header.Get("Content-Type"))
	w.WriteHeader(response.StatusCode)
	reported := false
	before := interfaces.TokenUsage{}
	// 在转发之前入账：SDK 读到 [DONE] 就会发下一个请求，不会等上游关闭连接。
	// 每个请求只计一次，后到的用量取代先到的。
	capture := func(data []byte) {
		var envelope struct {
			Usage *struct {
				interfaces.TokenUsage
				Prompt struct {
					CachedTokens int `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
				Completion struct {
					ReasoningTokens int `json:"reasoning_tokens"`
				} `json:"completion_tokens_details"`
			} `json:"usage"`
		}
		if json.Unmarshal(data, &envelope) == nil && envelope.Usage != nil {
			usage := envelope.Usage.TokenUsage
			usage.CachedTokens = max(usage.CachedTokens, envelope.Usage.Prompt.CachedTokens)
			usage.ReasoningTokens = max(usage.ReasoningTokens, envelope.Usage.Completion.ReasoningTokens)
			m.record(before, usage, !reported)
			before, reported = usage, true
		}
	}
	if strings.Contains(response.Header.Get("Content-Type"), "text/event-stream") {
		scanner := bufio.NewScanner(response.Body)
		scanner.Buffer(make([]byte, 4096), 4<<20)
		completed := false
		for scanner.Scan() {
			line := scanner.Text()
			if strings.TrimSpace(line) == "data: [DONE]" {
				completed = true
			}
			if strings.HasPrefix(line, "data:") {
				capture([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))))
			}
			if _, err := fmt.Fprintln(w, line); err != nil {
				return
			}
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
		}
		// 流损坏必须让 SDK 看到错误帧，不能把截断当作正常结束。
		if err := scanner.Err(); err != nil || !completed {
			_, _ = fmt.Fprint(w, "data: {\"error\":{\"message\":\"上游事件流读取失败\",\"type\":\"stream_error\"}}\n\n")
		}
		return
	}
	data, err = io.ReadAll(io.LimitReader(response.Body, 32<<20))
	if err == nil {
		capture(data)
		_, _ = w.Write(data)
	}
}
