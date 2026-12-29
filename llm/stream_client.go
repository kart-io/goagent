package llm

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/kart-io/goagent/core/usage"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// ToolStreamClient either selects tools or streams an answer directly within a
// single request, preserving native messages and usage. The full tool list is
// returned only in an error-free Done chunk; incomplete argument fragments must
// not be executed.
type ToolStreamClient interface {
	Client
	CompleteToolsStream(context.Context, *CompletionRequest, []interfaces.Tool) (<-chan *StreamChunk, error)
}

// StreamChunk is an LLM streaming response chunk.
type StreamChunk struct {
	// ResponseModel is the supplier-reported model/version; empty means unreported.
	ResponseModel string         `json:"response_model,omitempty"`
	ProviderState *ProviderState `json:"provider_state,omitzero"`
	// ToolCalls contains the complete tool calls of this turn, only in a successful
	// terminal chunk.
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	// ReasoningContent is used only for native continuation of tool turns and is
	// not shown as answer text delta.
	ReasoningContent string `json:"reasoning_content,omitempty"`
	// Content is the full (accumulated) content.
	Content string `json:"content"`

	// Delta is the incremental content.
	Delta string `json:"delta"`

	// Role is the role.
	Role string `json:"role,omitempty"`

	// FinishReason is the finish reason.
	FinishReason string `json:"finish_reason,omitempty"`

	// Usage is the usage information (only in the last chunk).
	Usage *Usage `json:"usage,omitzero"`

	// Index is the chunk sequence number.
	Index int `json:"index"`

	// Timestamp is the timestamp.
	Timestamp time.Time `json:"timestamp"`

	// Done reports whether the stream is complete.
	Done bool `json:"done"`

	// Error is the error information.
	Error error `json:"error,omitzero"`
}

// Usage is token usage information.
type Usage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	TotalTokens         int `json:"total_tokens"`
	CachedTokens        int `json:"cached_tokens,omitzero"`
	ReasoningTokens     int `json:"reasoning_tokens,omitzero"`
	ToolUsePromptTokens int `json:"tool_use_prompt_tokens,omitzero"`
	// KnownFields nil preserves legacy three-field semantics. An explicit zero mask means unknown.
	KnownFields *usage.Fields `json:"known_fields,omitzero"`
}

// Tokens returns an independent token value without deriving or adding totals.
func (u *Usage) Tokens() interfaces.TokenUsage {
	if u == nil {
		return interfaces.TokenUsage{}
	}
	return interfaces.TokenUsage{PromptTokens: u.PromptTokens, CompletionTokens: u.CompletionTokens, TotalTokens: u.TotalTokens, CachedTokens: u.CachedTokens, ReasoningTokens: u.ReasoningTokens, ToolUsePromptTokens: u.ToolUsePromptTokens}
}

// Fields reports available fields; legacy usage values report the basic fields.
func (u *Usage) Fields() usage.Fields {
	if u == nil {
		return 0
	}
	if u.KnownFields == nil {
		return usage.BasicFields
	}
	return *u.KnownFields
}

// StreamReader is a stream reader.
//
// It provides convenience methods for reading a stream.
type StreamReader struct {
	stream <-chan *StreamChunk
	buffer []string
}

// NewStreamReader creates a stream reader.
func NewStreamReader(stream <-chan *StreamChunk) *StreamReader {
	return &StreamReader{
		stream: stream,
		buffer: make([]string, 0),
	}
}

// ReadAll reads all content. If the stream closes after ctx ended, it returns the
// content read so far with ctx.Err().
func (r *StreamReader) ReadAll(ctx context.Context) (string, error) {
	var content string
	var deltaBuf strings.Builder

	for {
		select {
		case <-ctx.Done():
			if content == "" {
				return deltaBuf.String(), ctx.Err()
			}
			return content, ctx.Err()
		case chunk, ok := <-r.stream:
			if !ok {
				// 流已关闭；内置 Provider 在取消时也会不带终止块地关闭，须报告 ctx 的错误。
				if content == "" {
					return deltaBuf.String(), ctx.Err()
				}
				return content, ctx.Err()
			}

			if chunk.Error != nil {
				if content == "" {
					return deltaBuf.String(), chunk.Error
				}
				return content, chunk.Error
			}

			if chunk.Content != "" {
				content = chunk.Content
			} else if chunk.Delta != "" {
				deltaBuf.WriteString(chunk.Delta)
			}

			if chunk.Done {
				if content == "" {
					return deltaBuf.String(), nil
				}
				return content, nil
			}
		}
	}
}

// ReadChunks reads chunk by chunk.
func (r *StreamReader) ReadChunks(ctx context.Context, handler func(*StreamChunk) error) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case chunk, ok := <-r.stream:
			if !ok {
				// 流已关闭
				return ctx.Err()
			}

			if chunk.Error != nil {
				return chunk.Error
			}

			if err := handler(chunk); err != nil {
				return err
			}

			if chunk.Done {
				return nil
			}
		}
	}
}

// CollectDeltas collects all deltas.
func (r *StreamReader) CollectDeltas(ctx context.Context) ([]string, error) {
	deltas := make([]string, 0)

	for {
		select {
		case <-ctx.Done():
			return deltas, ctx.Err()
		case chunk, ok := <-r.stream:
			if !ok {
				return deltas, ctx.Err()
			}

			if chunk.Error != nil {
				return deltas, chunk.Error
			}

			if chunk.Delta != "" {
				deltas = append(deltas, chunk.Delta)
			}

			if chunk.Done {
				return deltas, nil
			}
		}
	}
}

// StreamWriter is a stream writer.
//
// It converts written content into stream chunks. Close is idempotent and safe
// with concurrent Write/WriteChunk calls.
type StreamWriter struct {
	mu     sync.RWMutex
	closed bool
	out    chan<- *StreamChunk
}

// NewStreamWriter creates a stream writer.
func NewStreamWriter(out chan<- *StreamChunk) *StreamWriter {
	return &StreamWriter{
		out: out,
	}
}

// Write writes incremental content, returning ctx.Err() if ctx is canceled
// before the consumer reads from the channel.
func (w *StreamWriter) Write(ctx context.Context, delta string) error {
	return w.WriteChunk(ctx, &StreamChunk{
		Delta:     delta,
		Index:     0,
		Timestamp: time.Now(), // wallclock: StreamWriter 面向宿主自定义流按真实时间打戳。
		Done:      false,
	})
}

// WriteChunk writes a complete chunk, returning ctx.Err() if ctx is canceled
// before the consumer reads from the channel.
func (w *StreamWriter) WriteChunk(ctx context.Context, chunk *StreamChunk) error {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed {
		return agentErrors.New(agentErrors.KindInternal, "stream writer closed")
	}
	select {
	case w.out <- chunk:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close closes the stream idempotently. It waits for an in-flight WriteChunk to
// return, so to abort a writer blocked on a reader that stopped, cancel that
// writer's ctx first.
func (w *StreamWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	close(w.out)
	return nil
}
