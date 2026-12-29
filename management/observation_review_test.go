package management

import (
	"testing"
	"time"

	"github.com/kart-io/goagent/codec/json"
)

func TestReviewRecoveredDuration(t *testing.T) {
	b := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)
	end := b.Add(10 * time.Second)
	r := Run{Task: Task{Meta: Meta{CreatedAt: b}, FinishedAt: &end}, Attempts: []Attempt{{Meta: Meta{CreatedAt: b}, Number: 1}, {Meta: Meta{CreatedAt: b.Add(8 * time.Second)}, Number: 2, FinishedAt: &end}}}
	projectDurations(&r, end)
	if r.ExecutionMillis != 2000 {
		t.Fatalf("仅新Attempt可确定执行2秒，不能把未结束旧Attempt重复累计：execution=%d elapsed=%d", r.ExecutionMillis, r.ElapsedMillis)
	}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err = json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	if result["duration_complete"] != false {
		t.Fatal("崩溃区间必须明确标记时长不完整")
	}
	if result["unfinished_attempts"] != float64(1) {
		t.Fatal("必须报告一个未结束历史Attempt")
	}
}

func TestProjectDurationsCountsBlockedGapAsQueued(t *testing.T) {
	b := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)
	at := func(s int) *time.Time { v := b.Add(time.Duration(s) * time.Second); return &v }
	r := Run{Task: Task{Meta: Meta{CreatedAt: b}, State: Succeeded, FinishedAt: at(10)}, Attempts: []Attempt{
		{Meta: Meta{CreatedAt: *at(1)}, Number: 1, Outcome: "blocked", FinishedAt: at(1)},
		{Meta: Meta{CreatedAt: *at(8)}, Number: 2, Outcome: string(Succeeded), FinishedAt: at(10)},
	}}
	projectDurations(&r, *at(20))
	if r.QueuedMillis != 8000 || r.ExecutionMillis != 2000 || r.ElapsedMillis != 10000 {
		t.Fatalf("构建阻塞后的 7 秒应计入排队：queued=%d execution=%d elapsed=%d", r.QueuedMillis, r.ExecutionMillis, r.ElapsedMillis)
	}
}
