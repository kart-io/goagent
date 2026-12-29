package memory

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// 多字段过滤且某字段期望值为 nil 时，只匹配显式写了 nil 的记录，缺少该字段的记录不匹配，与扫描路径一致。
func TestSearchNilFilterSkipsRecordsMissingField(t *testing.T) {
	ctx := context.Background()
	s := New()
	ns := []string{"工单"}
	require.NoError(t, s.PutWithMetadata(ctx, ns, "缺少负责人", 1, map[string]interface{}{"状态": "待处理"}))
	require.NoError(t, s.PutWithMetadata(ctx, ns, "未指派", 1, map[string]interface{}{"状态": "待处理", "负责人": nil}))
	for _, k := range []string{"已关闭一", "已关闭二"} {
		require.NoError(t, s.PutWithMetadata(ctx, ns, k, 1, map[string]interface{}{"状态": "已关闭", "负责人": nil}))
	}
	// 索引从哪个字段开始取决于候选数与 map 遍历顺序，结果不应随之变化。
	for range 200 {
		got, err := s.Search(ctx, ns, map[string]interface{}{"状态": "待处理", "负责人": nil})
		require.NoError(t, err)
		require.Equal(t, []string{"未指派"}, valueKeys(got))
	}
}
