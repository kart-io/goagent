// Package llmtest provides reusable contract test suites for llm.ToolStreamClient
// implementations and external provider adapters.
package llmtest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/llm"
)

// ToolStreamFixtures supplies fresh clients configured for each contract case.
type ToolStreamFixtures struct {
	// TextClient returns a client that streams a non-empty text answer.
	TextClient func(t *testing.T) llm.ToolStreamClient
	// ToolCallClient returns a client that emits at least one structured tool call.
	ToolCallClient func(t *testing.T) llm.ToolStreamClient
}

// RunToolStreamClientContract verifies core streaming invariants expected by
// GoAgent's native tool loop: single terminal done chunk, non-empty content or
// tool calls, and clean channel closure.
func RunToolStreamClientContract(t *testing.T, f ToolStreamFixtures) {
	t.Helper()

	if f.TextClient != nil {
		t.Run("TextStreamSingleTerminalChunk", func(t *testing.T) {
			client := f.TextClient(t)
			req := &llm.CompletionRequest{
				Messages: []llm.Message{{Role: constants.RoleUser, Content: "hello"}},
			}
			ch, err := client.CompleteToolsStream(context.Background(), req, nil)
			if err != nil {
				t.Fatalf("CompleteToolsStream failed: %v", err)
			}
			var text strings.Builder
			doneCount := 0
			sawDone := false
			for chunk := range ch {
				if sawDone {
					t.Fatalf("received chunk after terminal Done chunk: %+v", chunk)
				}
				if chunk.Error != nil {
					t.Fatalf("unexpected chunk error: %v", chunk.Error)
				}
				if chunk.Delta != "" {
					text.WriteString(chunk.Delta)
				} else if chunk.Content != "" && text.Len() == 0 {
					text.WriteString(chunk.Content)
				}
				if chunk.Done {
					doneCount++
					sawDone = true
				}
			}
			if doneCount != 1 {
				t.Fatalf("expected exactly 1 terminal Done chunk, got %d", doneCount)
			}
			if strings.TrimSpace(text.String()) == "" {
				t.Fatal("expected non-empty streamed text")
			}
		})

		t.Run("CancelClosesStream", func(t *testing.T) {
			client := f.TextClient(t)
			ctx, cancel := context.WithCancel(context.Background())
			req := &llm.CompletionRequest{
				Messages: []llm.Message{{Role: constants.RoleUser, Content: "hello"}},
			}
			ch, err := client.CompleteToolsStream(ctx, req, nil)
			if err != nil {
				cancel()
				t.Fatalf("CompleteToolsStream failed: %v", err)
			}
			cancel()
			closed := make(chan struct{})
			go func() {
				for range ch {
				}
				close(closed)
			}()
			select {
			case <-closed:
			case <-time.After(3 * time.Second):
				t.Fatal("stream channel did not close promptly after context cancellation")
			}
		})
	}

	if f.ToolCallClient != nil {
		t.Run("ToolCallStreamSingleTerminalChunk", func(t *testing.T) {
			client := f.ToolCallClient(t)
			req := &llm.CompletionRequest{
				Messages: []llm.Message{{Role: constants.RoleUser, Content: "call tool"}},
			}
			ch, err := client.CompleteToolsStream(context.Background(), req, nil)
			if err != nil {
				t.Fatalf("CompleteToolsStream failed: %v", err)
			}
			doneCount := 0
			sawDone := false
			var calls []llm.ToolCall
			for chunk := range ch {
				if sawDone {
					t.Fatalf("received chunk after terminal Done chunk: %+v", chunk)
				}
				if chunk.Error != nil {
					t.Fatalf("unexpected chunk error: %v", chunk.Error)
				}
				calls = append(calls, chunk.ToolCalls...)
				if chunk.Done {
					doneCount++
					sawDone = true
				}
			}
			if doneCount != 1 {
				t.Fatalf("expected exactly 1 terminal Done chunk, got %d", doneCount)
			}
			if len(calls) == 0 {
				t.Fatal("expected at least one tool call")
			}
			for _, c := range calls {
				if c.ID == "" || c.Function.Name == "" {
					t.Fatalf("tool call missing ID or Name: %+v", c)
				}
				if c.Function.Arguments != "" && !json.Valid([]byte(c.Function.Arguments)) {
					t.Fatalf("tool call arguments are not valid JSON: %q", c.Function.Arguments)
				}
			}
		})
	}
}
