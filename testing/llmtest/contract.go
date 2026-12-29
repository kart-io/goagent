// Package llmtest provides reusable contract test suites for llm.ToolStreamClient
// implementations and external provider adapters.
package llmtest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools/toolargs"
)

// ToolStreamFixtures supplies fresh clients configured for each contract case.
type ToolStreamFixtures struct {
	// TextClient returns a client that streams a non-empty text answer.
	TextClient func(t *testing.T) llm.ToolStreamClient
	// ToolCallClient returns a client that emits at least one structured tool call.
	ToolCallClient func(t *testing.T) llm.ToolStreamClient
}

// RunToolStreamClientContract verifies core streaming invariants expected by
// GoAgent's native tool loop: a single terminal Done chunk, non-empty content or
// tool calls, and clean channel closure. Tool calls must appear only in the Done
// chunk, with unique IDs and arguments that parse as a JSON object. After the
// context is canceled the producer must exit and close the channel even though
// nobody reads from it; the check waits one second before reading.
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
			if err := checkCanceledStream(ch, time.Second, 3*time.Second); err != nil {
				t.Fatal(err)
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
			if err := checkToolCallStream(ch); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// checkCanceledStream 在 ctx 取消后调用：先停止读取 grace，此间遵守约定的生产方应已退出，通道里最多剩下缓冲的块；
// 再读到更多块说明生产方仍阻塞在发送上，调用方停止读取时会泄漏 goroutine。
func checkCanceledStream(ch <-chan *llm.StreamChunk, grace, limit time.Duration) error {
	time.Sleep(grace)
	timeout := time.After(limit)
	for n := 0; ; n++ {
		select {
		case _, ok := <-ch:
			if ok {
				continue
			}
			if n > cap(ch) {
				return errors.New("stream producer kept blocking on send after context cancellation and leaks when the caller stops reading")
			}
			return nil
		case <-timeout:
			return errors.New("stream channel did not close promptly after context cancellation")
		}
	}
}

// checkToolCallStream 按原生工具循环的要求检查：完整调用只在成功的终止块中，ID 唯一，参数可解析为 JSON 对象。
func checkToolCallStream(ch <-chan *llm.StreamChunk) error {
	var done *llm.StreamChunk
	for chunk := range ch {
		if done != nil {
			return fmt.Errorf("received chunk after terminal Done chunk: %+v", chunk)
		}
		if chunk.Error != nil {
			return fmt.Errorf("unexpected chunk error: %w", chunk.Error)
		}
		if chunk.Done {
			done = chunk
		} else if len(chunk.ToolCalls) > 0 {
			return fmt.Errorf("tool calls must only appear in the terminal Done chunk: %+v", chunk.ToolCalls)
		}
	}
	if done == nil {
		return errors.New("expected exactly 1 terminal Done chunk, got 0")
	}
	if len(done.ToolCalls) == 0 {
		return errors.New("expected at least one tool call")
	}
	ids := map[string]bool{}
	for _, c := range done.ToolCalls {
		if c.ID == "" || c.Function.Name == "" {
			return fmt.Errorf("tool call missing ID or Name: %+v", c)
		}
		if ids[c.ID] {
			return fmt.Errorf("duplicate tool call ID: %q", c.ID)
		}
		ids[c.ID] = true
		// 与工具循环用同一解析，契约放行的参数 Agent 一定接受。
		if _, ok := toolargs.Parse(c.Function.Arguments); !ok {
			return fmt.Errorf("tool call arguments are not a JSON object: %q", c.Function.Arguments)
		}
	}
	return nil
}
