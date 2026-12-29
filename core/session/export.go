package session

import (
	"io"
	"sort"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/llm"
)

// Trajectory is a training trajectory exported from a session journal: the
// conversation the model finally saw (after compaction and rewinds), the latest
// system prompt and tool definitions, and tool call statistics.
type Trajectory struct {
	System   string
	Tools    []ToolDefinition
	Messages []llm.Message
	Turns    int
	Stats    []ToolStat
}

// ToolStat is the call statistics of one tool. Failures is the number of
// unsuccessful results (rejections, argument errors, execution failures).
type ToolStat struct {
	Name     string `json:"name"`
	Calls    int    `json:"calls"`
	Failures int    `json:"failures"`
}

// BuildTrajectory builds a trajectory from events.
func BuildTrajectory(events []Event) (*Trajectory, error) {
	entries, err := Derive(events)
	if err != nil {
		return nil, err
	}
	t := &Trajectory{}
	for _, ev := range events {
		switch ev.Type {
		case constants.SessionEventSystemMessage:
			var d MessageData
			if err := json.Unmarshal(ev.Data, &d); err != nil {
				return nil, err
			}
			t.System = d.Message.Content
		case constants.SessionEventToolDefinitions:
			var d ToolsData
			if err := json.Unmarshal(ev.Data, &d); err != nil {
				return nil, err
			}
			t.Tools = d.Tools
		}
	}
	for _, ev := range activeEvents(events) {
		var d TurnEnd
		if ev.Type == constants.SessionEventTurnEnd && json.Unmarshal(ev.Data, &d) == nil && !d.Aborted {
			t.Turns++
		}
	}
	stats := map[string]*ToolStat{}
	for _, e := range entries {
		t.Messages = append(t.Messages, e.Message)
		if e.Tool == nil {
			continue
		}
		st, ok := stats[e.Tool.Name]
		if !ok {
			st = &ToolStat{Name: e.Tool.Name}
			stats[e.Tool.Name] = st
		}
		st.Calls++
		if !e.Tool.Success {
			st.Failures++
		}
	}
	for _, st := range stats {
		t.Stats = append(t.Stats, *st)
	}
	sort.Slice(t.Stats, func(i, j int) bool { return t.Stats[i].Name < t.Stats[j].Name })
	return t, nil
}

type openAIMessage struct {
	Role       string         `json:"role"`
	Content    any            `json:"content"` // 字符串；带图片时为内容块数组
	ToolCalls  []llm.ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
}

type openAIPart struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	ImageURL *openAIImageURL `json:"image_url,omitempty"`
}

type openAIImageURL struct {
	URL string `json:"url"`
}

// openAIContent 返回消息的 content；只有引用、没有地址的图片无法写入训练文件。
func openAIContent(m llm.Message) (any, error) {
	if len(m.Images) == 0 {
		return m.Content, nil
	}
	var parts []openAIPart
	if m.Content != "" {
		parts = append(parts, openAIPart{Type: "text", Text: m.Content})
	}
	for _, img := range m.Images {
		if img.URL == "" {
			return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "图片 %q 没有地址，无法导出", img.Ref)
		}
		parts = append(parts, openAIPart{Type: "image_url", ImageURL: &openAIImageURL{URL: img.URL}})
	}
	return parts, nil
}

type openAITool struct {
	Type     string         `json:"type"`
	Function ToolDefinition `json:"function"`
}

// WriteOpenAI writes one line of JSON in the OpenAI fine-tuning format:
// {"messages": [...], "tools": [...]}. Images become image_url content parts;
// an image that only has a Ref is an error, so resolve references into
// t.Messages first.
func (t *Trajectory) WriteOpenAI(w io.Writer) error {
	var line struct {
		Messages []openAIMessage `json:"messages"`
		Tools    []openAITool    `json:"tools,omitempty"`
	}
	if t.System != "" {
		line.Messages = append(line.Messages, openAIMessage{Role: constants.RoleSystem, Content: t.System})
	}
	for _, m := range t.Messages {
		content, err := openAIContent(m)
		if err != nil {
			return err
		}
		line.Messages = append(line.Messages, openAIMessage{Role: m.Role, Content: content, ToolCalls: m.ToolCalls, ToolCallID: m.ToolCallID})
	}
	for _, d := range t.Tools {
		line.Tools = append(line.Tools, openAITool{Type: "function", Function: d})
	}
	return writeLine(w, line)
}

// ShareGPT 中的一条对话。
type shareGPTTurn struct {
	From  string `json:"from"`
	Value string `json:"value"`
}

// 用户侧的角色；ShareGPT 要求用户侧与模型侧交替出现。
func userSide(from string) bool { return from == "human" || from == "observation" }

// WriteShareGPT writes one line of JSON in the ShareGPT format (LLaMA-Factory's
// sharegpt dataset format): from in conversations is human, gpt, function_call,
// or observation, and tools is the tool definitions as a JSON string. Multiple
// tool calls or results in the same round are merged into a JSON array. To
// satisfy the alternation requirement, consecutive user-side messages are
// merged into one: a user message immediately following tool results (input
// appended during the run) is attached after the observation. A function_call
// turn holds only the calls, so text the assistant wrote beside them is left
// out, and so are images; use WriteOpenAI to keep both.
func (t *Trajectory) WriteShareGPT(w io.Writer) error {
	var turns []shareGPTTurn
	add := func(from, value string) {
		if n := len(turns); n > 0 {
			last := &turns[n-1]
			if last.From == from && from != "function_call" && from != "observation" || userSide(last.From) && userSide(from) && last.From != from {
				last.Value += "\n\n" + value
				return
			}
		}
		turns = append(turns, shareGPTTurn{From: from, Value: value})
	}
	var pending []json.RawMessage
	flush := func() {
		if len(pending) == 0 {
			return
		}
		add("observation", jsonValue(pending))
		pending = nil
	}
	for _, m := range t.Messages {
		if m.Role != constants.RoleTool {
			flush()
		}
		switch m.Role {
		case constants.RoleUser:
			add("human", m.Content)
		case constants.RoleAssistant:
			if len(m.ToolCalls) == 0 {
				add("gpt", m.Content)
				continue
			}
			var calls []json.RawMessage
			for _, tc := range m.ToolCalls {
				args := json.RawMessage(tc.Function.Arguments)
				if !json.Valid(args) {
					args, _ = json.Marshal(tc.Function.Arguments)
				}
				c, _ := json.Marshal(struct {
					Name      string          `json:"name"`
					Arguments json.RawMessage `json:"arguments"`
				}{tc.Function.Name, args})
				calls = append(calls, c)
			}
			add("function_call", jsonValue(calls))
		case constants.RoleTool:
			c, _ := json.Marshal(m.Content)
			pending = append(pending, c)
		}
	}
	flush()
	if len(turns) == 0 || turns[0].From != "human" {
		return agentErrors.New(agentErrors.KindInvalidInput, "轨迹须以用户消息开始")
	}
	line := struct {
		Conversations []shareGPTTurn `json:"conversations"`
		System        string         `json:"system,omitempty"`
		Tools         string         `json:"tools,omitempty"`
	}{Conversations: turns, System: t.System}
	if len(t.Tools) > 0 {
		data, err := json.Marshal(t.Tools)
		if err != nil {
			return err
		}
		line.Tools = string(data)
	}
	return writeLine(w, line)
}

// jsonValue 把单个元素写为该元素，多个写为数组。
func jsonValue(items []json.RawMessage) string {
	if len(items) == 1 {
		var s string
		if json.Unmarshal(items[0], &s) == nil {
			return s
		}
		return string(items[0])
	}
	data, _ := json.Marshal(items)
	return string(data)
}

func writeLine(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(append(data, '\n'))
	return err
}
