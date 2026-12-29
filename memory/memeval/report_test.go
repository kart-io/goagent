package memeval

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
)

// 各题轮数不同时，证据召回率与准确率一样先按题平均。
func TestSummarizeEvidenceRecallPerQuestion(t *testing.T) {
	ev := []string{"s"}
	row := Summarize([]Result{
		{Run: 1, System: "a", QuestionID: "q1", Type: "t", Evidence: ev, EvidenceHit: true, Correct: true},
		{Run: 1, System: "a", QuestionID: "q2", Type: "t", Evidence: ev},
		{Run: 2, System: "a", QuestionID: "q2", Type: "t", Evidence: ev},
		{Run: 3, System: "a", QuestionID: "q2", Type: "t", Evidence: ev},
		{Run: 1, System: "a", QuestionID: "q3", Type: "t"},
	})[0]
	require.InDelta(t, 1.0/3, row.Accuracy, 1e-9)
	require.InDelta(t, 0.5, row.EvidenceRecall, 1e-9)
}

// 不同 Case 中 ID 相同的题是两道题。
func TestSummarizeSeparatesCasesWithSameQuestionID(t *testing.T) {
	rs := []Result{
		{Run: 1, System: "a", CaseID: "c1", QuestionID: "q1", Type: "t", Correct: true},
		{Run: 1, System: "a", CaseID: "c2", QuestionID: "q1", Type: "t", Correct: true},
		{Run: 1, System: "b", CaseID: "c1", QuestionID: "q1", Type: "t"},
		{Run: 1, System: "b", CaseID: "c2", QuestionID: "q1", Type: "t"},
	}
	require.Equal(t, 2, Summarize(rs)[0].Questions)
	require.Equal(t, 2, Compare(rs)[0].Wins)
}

// 汇总以名称区分方案，同名的两个方案会合成一行，因此拒绝运行。
func TestRunnerRejectsDuplicateSystemNames(t *testing.T) {
	rs, err := Runner{Systems: []System{Recent{Runes: 10}, Recent{Runes: 50}}, RecallOnly: true}.Run(context.Background(), []Case{{ID: "c"}})
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err))
	require.Empty(t, rs)
}

// failingSystem 灌入时取消评测并返回 err。
type failingSystem struct {
	cancel context.CancelFunc
	err    error
}

func (failingSystem) Name() string { return "failing" }

func (s failingSystem) Ingest(context.Context, Case) (Retriever, error) {
	s.cancel()
	return nil, s.err
}

func TestRunnerKeepsCaseErrorsWhenCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	disk := agentErrors.New(agentErrors.KindInternal, "磁盘已满")
	_, err := Runner{Systems: []System{failingSystem{cancel, disk}}}.Run(ctx, []Case{{ID: "c1"}})
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, err, disk)
}
