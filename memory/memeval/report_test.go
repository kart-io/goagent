package memeval

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
)

func TestLoadLoCoMoEvidenceFormats(t *testing.T) {
	for _, tt := range []struct {
		raw  string
		want []string
	}{
		{`"D8:6; D9:17"`, []string{"session_8", "session_9"}},
		{`"D9:1 D4:4 D4:6"`, []string{"session_9", "session_4"}},
		{`"D:11:26"`, []string{"session_11"}},
		{`"D08:6"`, []string{"session_8"}},
		{`"D10:1","D10:2"`, []string{"session_10"}},
		{`"D"`, nil},
	} {
		t.Run(tt.raw, func(t *testing.T) {
			cases, err := LoadLoCoMo(strings.NewReader(`[{"sample_id":"c","conversation":{"speaker_a":"A"},"qa":[{"question":"q","answer":"a","evidence":[` + tt.raw + `],"category":1}]}]`))
			require.NoError(t, err)
			require.Equal(t, tt.want, cases[0].Questions[0].Evidence)
		})
	}
}

// 靠保底得到名额的题型不再参与余数分配：名额 5.5、3.6、0.9 分为 5、4、1。
func TestSampleGuaranteedQuotaTakesNoRemainder(t *testing.T) {
	var c Case
	for typ, n := range map[string]int{"单跳": 55, "多跳": 36, "时间": 9} {
		for i := range n {
			c.Questions = append(c.Questions, Question{ID: fmt.Sprint(typ, i), Type: typ})
		}
	}
	got := map[string]int{}
	for _, s := range Sample([]Case{c}, 10) {
		for _, q := range s.Questions {
			got[q.Type]++
		}
	}
	require.Equal(t, map[string]int{"单跳": 5, "多跳": 4, "时间": 1}, got)
}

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

// 没有可计入召回率的题时显示 -，与全部没有召回区分开。
func TestReportMarksMissingEvidenceRecall(t *testing.T) {
	out := Report([]Result{
		{Run: 1, System: "a", QuestionID: "q_abs", Type: "t", Abstain: true, Correct: true},
		{Run: 1, System: "a", QuestionID: "q", Type: "t", Evidence: []string{"s"}},
	})
	require.Contains(t, out, "| a | t（弃答） | 1 | 100.0% | 21%–100% | 100%–100% | 0.000 | - | 0 |")
	require.Contains(t, out, "| a | t | 1 | 0.0% | 0%–79% | 0%–0% | 0.000 | 0.0% | 0 |")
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
