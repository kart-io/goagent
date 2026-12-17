package builder

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
)

type evidenceLLM struct {
	*MockLLMClient
	requests []*llm.CompletionRequest
}

func (m *evidenceLLM) CompleteStream(ctx context.Context, req *llm.CompletionRequest) (<-chan *llm.StreamChunk, error) {
	m.requests = append(m.requests, req)
	return m.MockLLMClient.CompleteStream(ctx, req)
}

func (m *evidenceLLM) CompleteToolsStream(ctx context.Context, req *llm.CompletionRequest, _ []interfaces.Tool) (<-chan *llm.StreamChunk, error) {
	return m.CompleteStream(ctx, req)
}

// buildRetrievalAgent 以显式 Spec 装配检索型 Agent，检索上限取常见的 4 篇 / 12000 字。
func buildRetrievalAgent(client llm.Client, retriever interfaces.DocumentRetriever) (*ConfigurableAgent, error) {
	return Build(context.Background(), Spec{
		Client:    client,
		Retriever: retriever,
		Retrieval: RetrievalConfig{MaxDocuments: 4, MaxContextRunes: 12000},
	})
}

func TestRetrievalAgentRetrievesFreshEvidence(t *testing.T) {
	client := &evidenceLLM{MockLLMClient: NewMockLLMClient("Answer [1]")}
	text := "Original evidence"
	var queries []string
	retriever := documentRetrieverFunc(func(_ context.Context, query string) ([]*interfaces.Document, error) {
		queries = append(queries, query)
		return []*interfaces.Document{{ID: "doc-1", PageContent: text, Score: 0.9, Metadata: map[string]interface{}{"source": "handbook"}}}, nil
	})
	agent, err := buildRetrievalAgent(client, retriever)
	require.NoError(t, err)
	first, err := agent.AsRunnable().Invoke(context.Background(), "What is the policy?")
	require.NoError(t, err)
	text = "Updated evidence"
	second, err := agent.AsRunnable().Invoke(context.Background(), "What is the policy?")
	require.NoError(t, err)
	require.Equal(t, []string{"What is the policy?", "What is the policy?"}, queries)
	require.Len(t, client.requests, 2, "RAG must not return a stale answer for an unchanged query")
	for i, expected := range []string{"Original evidence", "Updated evidence"} {
		last := client.requests[i].Messages[len(client.requests[i].Messages)-1]
		require.Equal(t, constants.RoleUser, last.Role)
		require.Contains(t, last.Content, expected)
		require.True(t, strings.HasSuffix(last.Content, "用户请求：What is the policy?"))
	}
	wantSources := []RetrievalSource{{Reference: 1, ID: "doc-1", Source: "handbook", Score: 0.9}}
	require.Equal(t, wantSources, first.Metadata["retrieval_sources"])
	require.Equal(t, wantSources, second.Metadata["retrieval_sources"])
}

func TestRetrievalLimitsAndSourceAlignment(t *testing.T) {
	doc := &interfaces.Document{ID: "unicode", PageContent: "中文证据内容"}
	client := &evidenceLLM{MockLLMClient: NewMockLLMClient()}
	retriever := documentRetrieverFunc(func(context.Context, string) ([]*interfaces.Document, error) {
		return []*interfaces.Document{nil, {PageContent: "  "}, doc, {ID: "excluded", PageContent: "secret"}}, nil
	})
	agent, err := Build(context.Background(), Spec{Client: client, Retriever: retriever, Retrieval: RetrievalConfig{MaxDocuments: 1, MaxContextRunes: 3}})
	require.NoError(t, err)
	out, err := agent.AsRunnable().Invoke(context.Background(), "question")
	require.NoError(t, err)
	evidence := client.requests[0].Messages[1].Content
	require.True(t, utf8.ValidString(evidence))
	require.Contains(t, evidence, "[1]\n中文证")
	require.NotContains(t, evidence, "secret")
	require.Equal(t, "中文证据内容", doc.PageContent, "retriever-owned documents must not be mutated")
	require.Equal(t, 3, out.Metadata["retrieval_context_runes"])
	require.Equal(t, true, out.Metadata["retrieval_truncated"])
	require.Equal(t, []RetrievalSource{{Reference: 1, ID: "unicode"}}, out.Metadata["retrieval_sources"])
}

func TestRetrievalFailureAndCancellationDoNotCallModel(t *testing.T) {
	sentinel := errors.New("retrieval unavailable")
	for _, canceled := range []bool{false, true} {
		client := &evidenceLLM{MockLLMClient: NewMockLLMClient()}
		calls := 0
		retriever := documentRetrieverFunc(func(context.Context, string) ([]*interfaces.Document, error) {
			calls++
			return nil, sentinel
		})
		agent, err := buildRetrievalAgent(client, retriever)
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		if canceled {
			cancel()
		}
		_, err = agent.AsRunnable().Invoke(ctx, "question")
		cancel()
		if canceled {
			require.ErrorIs(t, err, context.Canceled)
			require.Zero(t, calls)
		} else {
			require.ErrorIs(t, err, sentinel)
		}
		require.Empty(t, client.requests)
	}
}

func TestRetrievalEmptyEvidenceAndTools(t *testing.T) {
	for _, withTools := range []bool{false, true} {
		client := &evidenceLLM{MockLLMClient: NewMockLLMClient()}
		spec := Spec{
			Client: client,
			Retriever: documentRetrieverFunc(func(context.Context, string) ([]*interfaces.Document, error) {
				return nil, nil
			}),
		}
		if withTools {
			spec.Tools = []interfaces.Tool{NewMockTool("lookup", "result")}
		}
		agent, err := Build(context.Background(), spec)
		require.NoError(t, err)
		var out *AgentOutput
		var prompt string
		out, err = agent.AsRunnable().Invoke(context.Background(), "question")
		for _, message := range client.requests[0].Messages {
			prompt += message.Content
		}
		require.NoError(t, err)
		require.Contains(t, prompt, "No relevant documents were found")
		require.Equal(t, 0, out.Metadata["retrieval_document_count"])
	}
}

type retrieveAdapter struct{}

func (*retrieveAdapter) GetRelevantDocuments(context.Context, string) ([]*interfaces.Document, error) {
	return []*interfaces.Document{{PageContent: "retrieved"}}, nil
}

func TestRetrievalAgentAdaptersAndValidation(t *testing.T) {
	client := &evidenceLLM{MockLLMClient: NewMockLLMClient()}
	agent, err := buildRetrievalAgent(client, &retrieveAdapter{})
	require.NoError(t, err)
	out, err := agent.AsRunnable().Invoke(context.Background(), "question")
	require.NoError(t, err)
	require.Equal(t, 1, out.Metadata["retrieval_document_count"])

	var typedNil *retrieveAdapter
	for _, invalid := range []interfaces.DocumentRetriever{typedNil, documentRetrieverFunc(nil)} {
		_, err := buildRetrievalAgent(NewMockLLMClient(), invalid)
		require.Error(t, err)
	}
	_, err = Build(context.Background(), Spec{Client: NewMockLLMClient(), Retriever: documentRetrieverFunc(nil)})
	require.Error(t, err)
	_, err = Build(context.Background(), Spec{Client: NewMockLLMClient(), Retriever: nil, Retrieval: RetrievalConfig{MaxContextRunes: -1}})
	require.Error(t, err)
}

func TestRetrievalDocumentLimitWithoutTextTruncation(t *testing.T) {
	r := documentRetrieverFunc(func(context.Context, string) ([]*interfaces.Document, error) {
		return []*interfaces.Document{{PageContent: "one"}, {PageContent: "two"}}, nil
	})
	evidence, metadata, err := retrieveContext(context.Background(), r, RetrievalConfig{MaxDocuments: 1}, "question")
	require.NoError(t, err)
	require.True(t, strings.Contains(evidence, "one"))
	require.NotContains(t, evidence, "two")
	require.Equal(t, true, metadata["retrieval_truncated"])
}
