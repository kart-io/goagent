package builder

import (
	"context"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/memory"
	"github.com/kart-io/goagent/testing/mocks"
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

type evidenceItem struct {
	Ref     int    `json:"ref"`
	ID      string `json:"id"`
	Source  string `json:"source"`
	Content string `json:"content"`
}

// requestEvidence 找出请求中唯一的证据消息并解析其文档；没有证据消息时返回 nil。
func requestEvidence(t *testing.T, msgs []llm.Message) []evidenceItem {
	t.Helper()
	var items []evidenceItem
	found := 0
	for _, msg := range msgs {
		body, ok := strings.CutPrefix(msg.Content, retrievalHeader)
		if !ok {
			continue
		}
		found++
		require.Equal(t, constants.RoleUser, msg.Role)
		require.NoError(t, json.Unmarshal([]byte(body), &items))
	}
	require.LessOrEqual(t, found, 1, "每个请求最多一条证据消息")
	return items
}

// buildRetrievalAgent 以显式 Spec 装配检索型 Agent，检索上限取常见的 4 篇 / 12000 字。
func buildRetrievalAgent(client llm.Client, retriever interfaces.DocumentRetriever) (*ConfigurableAgent, error) {
	return Build(context.Background(), Spec{
		Loop:      LoopConfig{Unbounded: true},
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
		msgs := client.requests[i].Messages
		require.Equal(t, []evidenceItem{{Ref: 1, ID: "doc-1", Source: "handbook", Content: expected}}, requestEvidence(t, msgs))
		require.Equal(t, requestEvidence(t, msgs[len(msgs)-1:]), requestEvidence(t, msgs), "证据消息在请求末尾")
		require.Equal(t, llm.UserMessage("What is the policy?"), msgs[len(msgs)-2], "用户消息是原话")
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
	agent, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: client, Retriever: retriever, Retrieval: RetrievalConfig{MaxDocuments: 1, MaxContextRunes: 3}})
	require.NoError(t, err)
	out, err := agent.AsRunnable().Invoke(context.Background(), "question")
	require.NoError(t, err)
	evidence := requestEvidence(t, client.requests[0].Messages)
	require.Len(t, evidence, 1)
	require.True(t, utf8.ValidString(evidence[0].Content))
	require.Equal(t, evidenceItem{Ref: 1, ID: "unicode", Content: "中文证"}, evidence[0])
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
		spec.Loop.Unbounded = true
		agent, err := Build(context.Background(), allowBare(spec))
		require.NoError(t, err)
		var out *AgentOutput
		var prompt string
		out, err = agent.AsRunnable().Invoke(context.Background(), "question")
		for _, message := range client.requests[0].Messages {
			prompt += message.Content
		}
		require.NoError(t, err)
		require.NotContains(t, prompt, retrievalHeader, "空命中不发证据消息")
		require.Equal(t, 0, out.Metadata["retrieval_document_count"])
		require.Equal(t, []RetrievalSource{}, out.Metadata["retrieval_sources"], "空命中时元数据照常存在")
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
	evidence, err := retrieveContext(context.Background(), r, RetrievalConfig{MaxDocuments: 1}, "question")
	require.NoError(t, err)
	require.Len(t, evidence.Documents, 1)
	require.Equal(t, "one", evidence.Documents[0].Content)
	require.Equal(t, true, evidence.metadata()["retrieval_truncated"])
}

// 检索结果以 durable 操作记录：同一执行键同一输入重放快照、不再检索；换输入则拒绝重放。
func TestRetrievalEvidenceDurableReplay(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "node"), store)
	calls := 0
	retriever := documentRetrieverFunc(func(context.Context, string) ([]*interfaces.Document, error) {
		calls++
		return []*interfaces.Document{{ID: "doc", PageContent: "第" + strconv.Itoa(calls) + "次检索"}}, nil
	})
	client := &evidenceLLM{MockLLMClient: NewMockLLMClient()}
	agent, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: client, Retriever: retriever, Identity: IdentityConfig{DurableScope: "retrieval"}})
	require.NoError(t, err)

	tests := []struct {
		name    string
		input   string
		wantErr error
	}{
		{name: "首次执行", input: "问一"},
		{name: "同输入重放", input: "问一"},
		{name: "换输入拒绝", input: "问二", wantErr: durable.ErrOperationIntentChanged},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := agent.AsRunnable().Invoke(ctx, tt.input)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, 1, calls, "检索只在首次执行")
			require.Len(t, client.requests, 1, "重放与拒绝都不再请求模型")
			require.Equal(t, []evidenceItem{{Ref: 1, ID: "doc", Content: "第1次检索"}}, requestEvidence(t, client.requests[0].Messages))
		})
	}
}

// 开启会话日志时检索失败：本轮未写入消息，下一轮打开时补写中止，历史只含成功轮次。
func TestRetrievalFailureLeavesSessionUsable(t *testing.T) {
	sentinel := errors.New("retrieval unavailable")
	log := session.NewMemoryStore()
	fail := true
	retriever := documentRetrieverFunc(func(context.Context, string) ([]*interfaces.Document, error) {
		if fail {
			return nil, sentinel
		}
		return []*interfaces.Document{{ID: "doc", PageContent: "证据"}}, nil
	})
	client := &evidenceLLM{MockLLMClient: NewMockLLMClient()}
	agent, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: client, Retriever: retriever, Identity: IdentityConfig{SessionID: "s"}, Context: ContextConfig{SessionLog: log}})
	require.NoError(t, err)

	_, err = agent.AsRunnable().Invoke(context.Background(), "失败的问题")
	require.ErrorIs(t, err, sentinel)
	require.Empty(t, client.requests)

	fail = false
	_, err = agent.AsRunnable().Invoke(context.Background(), "成功的问题")
	require.NoError(t, err)
	require.Len(t, client.requests, 1)
	require.Equal(t, []evidenceItem{{Ref: 1, ID: "doc", Content: "证据"}}, requestEvidence(t, client.requests[0].Messages))
	for _, msg := range client.requests[0].Messages {
		require.NotEqual(t, "失败的问题", msg.Content, "失败轮次不进入后续请求")
	}

	aborted := 0
	for _, ev := range sessionEvents(t, log, "s") {
		var end session.TurnEnd
		if ev.Type == constants.SessionEventTurnEnd && json.Unmarshal(ev.Data, &end) == nil && end.Aborted {
			aborted++
		}
	}
	require.Equal(t, 1, aborted, "失败轮次在下一轮打开时补写中止")
	history := sessionMessages(t, log, "s")
	require.Len(t, history, 2)
	require.Equal(t, "成功的问题", history[0].Content, "会话日志不含证据")
}

// 召回与证据同时存在时，请求末尾依次为用户原话、召回、证据；同一执行键重放直接使用记录，不再请求模型。
func TestRetrievalEvidenceFollowsRecall(t *testing.T) {
	tests := []struct {
		name   string
		native bool
	}{
		{name: "纯聊天召回模式", native: false},
		{name: "工具流召回", native: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ns := memory.WithNamespace(context.Background(), "t", "alice")
			m, _ := newTestMemory(t, ns, "用户喜欢喝美式咖啡")
			log := session.NewMemoryStore()
			journal := session.DurableStore(log, "s")
			model := mocks.NewScriptedClient(mocks.TextReply("回答", "好"))
			var client llm.Client = model
			spec := Spec{Retriever: documentRetrieverFunc(func(context.Context, string) ([]*interfaces.Document, error) {
				return []*interfaces.Document{{ID: "doc", PageContent: "菜单"}}, nil
			}), Identity: IdentityConfig{SessionID: "s", DurableScope: "plain"}, Context: ContextConfig{SessionLog: log, LongTermMemory: m}}
			if tt.native {
				spec.Tools = dispatcherFor(t, plainTool()).Tools()
			} else {
				client = plainSessionClient{model}
			}
			spec.Client = client
			spec.Loop.Unbounded = true
			agent, err := Build(context.Background(), spec)
			require.NoError(t, err)
			ctx := durable.WithJournal(durable.WithExecutionKey(ns, "one"), journal)
			for range 2 {
				_, err = agent.AsRunnable().Invoke(ctx, plainQuery)
				require.NoError(t, err)
			}
			require.Len(t, model.Requests(), 1, "第二次按记录重放")
			msgs := model.Requests()[0].Messages
			require.GreaterOrEqual(t, len(msgs), 3)
			require.Equal(t, llm.UserMessage(plainQuery), msgs[len(msgs)-3])
			recall, ok := recallIn(msgs[len(msgs)-2 : len(msgs)-1])
			require.True(t, ok, "召回紧接用户原话")
			require.Contains(t, recall.Content, "美式咖啡")
			require.Equal(t, []evidenceItem{{Ref: 1, ID: "doc", Content: "菜单"}}, requestEvidence(t, msgs[len(msgs)-1:]))
			require.Equal(t, []evidenceItem{{Ref: 1, ID: "doc", Content: "菜单"}}, requestEvidence(t, msgs), "整条请求只有一条证据消息")
		})
	}
}

// RequestError 替换消息后重新组装请求，证据仍只在末尾出现一次。
func TestRetrievalEvidenceSurvivesMessageReplacement(t *testing.T) {
	model := &flakyModel{nativeEventModel: nativeModel(bareAnswerTurn()), steps: []error{unavailable(503, 0)}}
	replace := func(_ context.Context, f *RequestFailure) (RequestErrorDecision, error) {
		return RequestErrorDecision{Action: RequestRetry, Messages: append(slices.Clone(f.Messages), llm.UserMessage("压缩后的补充"))}, nil
	}
	agent, err := Build(context.Background(), allowBare(Spec{
		Client: model, Tools: []interfaces.Tool{plainTool()},
		Retriever: documentRetrieverFunc(func(context.Context, string) ([]*interfaces.Document, error) {
			return []*interfaces.Document{{ID: "doc", PageContent: "证据"}}, nil
		}),
		Loop:  LoopConfig{Unbounded: true, MaxRequestRecoveries: 1},
		Hooks: HooksConfig{RequestErrorHooks: []HookRule[RequestErrorHook]{{Spec: testSpec("replace", ""), Hook: replace}}},
	}))
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(context.Background(), "问题")
	require.NoError(t, err)
	require.Len(t, model.requests, 1, "失败的那次请求在调用模型前就返回错误")
	msgs := model.requests[0].Messages
	require.Equal(t, llm.UserMessage("压缩后的补充"), msgs[len(msgs)-2])
	require.Equal(t, []evidenceItem{{Ref: 1, ID: "doc", Content: "证据"}}, requestEvidence(t, msgs[len(msgs)-1:]))
	require.Equal(t, []evidenceItem{{Ref: 1, ID: "doc", Content: "证据"}}, requestEvidence(t, msgs), "整条请求只有一条证据消息")
}

// 检索结果须能编码进消息与 durable 记录：空命中、非有限分数和非法 UTF-8 都不应让持久运行失败。
func TestRetrievalEvidenceDurableEncoding(t *testing.T) {
	tests := []struct {
		name string
		docs []*interfaces.Document
		want []evidenceItem
	}{
		{name: "空命中", docs: nil},
		{name: "非有限分数", docs: []*interfaces.Document{{ID: "nan", PageContent: "甲", Score: math.NaN()}, {ID: "inf", PageContent: "乙", Score: math.Inf(1)}},
			want: []evidenceItem{{Ref: 1, ID: "nan", Content: "甲"}, {Ref: 2, ID: "inf", Content: "乙"}}},
		{name: "非法 UTF-8", docs: []*interfaces.Document{{ID: "bad\xff", PageContent: "丙\xff", Metadata: map[string]interface{}{"source": "src\xfe"}}},
			want: []evidenceItem{{Ref: 1, ID: "bad\uFFFD", Source: "src\uFFFD", Content: "丙\uFFFD"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "node"), store)
			calls := 0
			client := &evidenceLLM{MockLLMClient: NewMockLLMClient()}
			agent, err := Build(context.Background(), Spec{Loop: LoopConfig{Unbounded: true}, Client: client, Identity: IdentityConfig{DurableScope: "retrieval"},
				Retriever: documentRetrieverFunc(func(context.Context, string) ([]*interfaces.Document, error) {
					calls++
					return tt.docs, nil
				})})
			require.NoError(t, err)
			var sources []any
			for range 2 {
				out, err := agent.AsRunnable().Invoke(ctx, "问题")
				require.NoError(t, err)
				require.Equal(t, len(tt.want), out.Metadata["retrieval_document_count"])
				sources = append(sources, out.Metadata["retrieval_sources"])
			}
			require.Equal(t, sources[0], sources[1], "首次执行与重放的来源元数据一致")
			require.Equal(t, 1, calls, "重放不再检索")
			require.Len(t, client.requests, 1)
			require.Equal(t, tt.want, requestEvidence(t, client.requests[0].Messages))
		})
	}
}
