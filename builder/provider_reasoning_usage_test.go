package builder

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/usage"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/llm/providers"
)

// TestProviderDefaultReasoningInUsageEvents provider 级 WithReasoning 须出现在用量事件中，而非只在请求体里。
func TestProviderDefaultReasoningInUsageEvents(t *testing.T) {
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		const resp = `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1,"totalTokenCount":4}}`
		if strings.Contains(r.URL.Path, "stream") {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\n", resp)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, resp)
	}))
	defer server.Close()

	client, err := providers.NewGeminiWithOptions(llm.WithAPIKey("k"), llm.WithModel("m"), llm.WithBaseURL(server.URL),
		llm.WithReasoning(usage.ReasoningConfig{BudgetTokens: 512, BudgetSet: true}))
	require.NoError(t, err)
	var events []budget.UsageEvent
	a, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: client, Tools: dispatcherFor(t, plainTool()).Tools(),
		Identity: IdentityConfig{AgentID: "writer", UsageHook: func(_ context.Context, e budget.UsageEvent) { events = append(events, e) }}})
	require.NoError(t, err)
	_, err = a.AsRunnable().Invoke(context.Background(), "task")
	require.NoError(t, err)

	require.NotEmpty(t, bodies)
	require.Contains(t, bodies[0], `"thinkingBudget":512`)
	require.Len(t, events, 1)
	require.True(t, events[0].Model.ReasoningConfigured)
	require.True(t, events[0].Model.Reasoning.BudgetSet)
	require.Equal(t, 512, events[0].Model.Reasoning.BudgetTokens)
}
