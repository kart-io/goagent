package builder

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
)

// G-13：Build 后修改调用方传入的 TrustedSources 切片不得改变 Agent 的可信来源配置。
func TestBuildClonesTrustedSources(t *testing.T) {
	trusted := []ContextSource{ContextSourceRetrieval}
	agent, err := Build(context.Background(), Spec{
		Client:  NewMockLLMClient("ok"),
		Context: ContextConfig{TrustedSources: trusted},
	})
	require.NoError(t, err)

	trusted[0] = ContextSourceMemory
	require.Equal(t, []ContextSource{ContextSourceRetrieval}, agent.config.TrustedSources, "修改原切片不得影响已构建 Agent")
}

// G-18：RequireTenantFilter 为 true 且配置了 Retriever 时，缺少 Filter 必须在 Build 阶段报错。
func TestG18RetrievalRequireTenantFilter(t *testing.T) {
	reqRetriever := &requestRetrieverStub{}
	_, err := Build(context.Background(), Spec{
		Client:    NewMockLLMClient("ok"),
		Retriever: reqRetriever,
		Retrieval: RetrievalConfig{RequireTenantFilter: true},
	})
	require.Error(t, err)
	require.ErrorContains(t, err, "require_tenant_filter")

	// 提供 Filter 时构建成功。
	_, err = Build(context.Background(), Spec{
		Client:    NewMockLLMClient("ok"),
		Retriever: reqRetriever,
		Retrieval: RetrievalConfig{
			RequireTenantFilter: true,
			Filter: func(context.Context, string) (map[string]any, error) {
				return map[string]any{"tenant": "t1"}, nil
			},
		},
	})
	require.NoError(t, err)

	// 未配置 Retriever 时，即使开启 RequireTenantFilter 也不报错。
	_, err = Build(context.Background(), Spec{
		Client:    NewMockLLMClient("ok"),
		Retrieval: RetrievalConfig{RequireTenantFilter: true},
	})
	require.NoError(t, err)
}

type requestRetrieverStub struct{}

func (*requestRetrieverStub) GetRelevantDocuments(context.Context, string) ([]*interfaces.Document, error) {
	return nil, nil
}

func (*requestRetrieverStub) Retrieve(context.Context, interfaces.RetrievalRequest) ([]*interfaces.Document, error) {
	return nil, nil
}
