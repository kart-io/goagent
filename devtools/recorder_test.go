package devtools

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/observe"
	agentErrors "github.com/kart-io/goagent/errors"
)

func TestRecorderBoundedAndRedacted(t *testing.T) {
	var out bytes.Buffer
	r, err := NewRecorder(RecorderConfig{Writer: &out, MaxEvents: 2, QueueCapacity: 4})
	require.NoError(t, err)
	for range 5 {
		r.Observe(context.Background(), observe.Event{Type: "node_start", Path: "public-node"})
	}
	require.NoError(t, r.Close(context.Background()))
	stats := r.Stats()
	require.Equal(t, uint64(3), stats.Dropped)
	require.Equal(t, 2, strings.Count(out.String(), "node_start"))
	require.Contains(t, out.String(), "events_dropped")
}

type badWriter struct{}

func (badWriter) Write([]byte) (int, error) { return 0, errors.New("disk failed") }
func TestRecorderReportsDiskFailure(t *testing.T) {
	r, err := NewRecorder(RecorderConfig{Writer: badWriter{}})
	require.NoError(t, err)
	r.Observe(context.Background(), observe.Event{Type: "node_start"})
	require.ErrorContains(t, r.Close(context.Background()), "disk failed")
}

func TestRecorderCountsEventsLostToWriterFailure(t *testing.T) {
	r, err := NewRecorder(RecorderConfig{Writer: badWriter{}, QueueCapacity: 8})
	require.NoError(t, err)
	for range 3 {
		r.Observe(context.Background(), observe.Event{Type: "node_start"})
	}
	require.ErrorContains(t, r.Close(context.Background()), "disk failed")
	stats := r.Stats()
	require.Equal(t, uint64(0), stats.Recorded)
	require.Equal(t, uint64(3), stats.Dropped, "写出失败及其后的事件计入 Dropped")
}

// Writer panic 与返回错误同样计数：正在写的、已排队的和之后到达的事件都计入 Dropped。
func TestRecorderCountsEventsLostToWriterPanic(t *testing.T) {
	r, err := NewRecorder(RecorderConfig{Writer: panicWriter{}, QueueCapacity: 8})
	require.NoError(t, err)
	for range 5 {
		r.Observe(t.Context(), observe.Event{Type: "node_start"})
	}
	var p *agentErrors.PanicError
	require.ErrorAs(t, r.Close(t.Context()), &p)
	require.Equal(t, RecorderStats{Dropped: 5}, r.Stats())
}

// 上游的 events_dropped 汇总事件只交付一次；录制器拒收或写出失败时要接过它携带的数量。
func TestRecorderKeepsUpstreamDropCountOfRejectedSummary(t *testing.T) {
	summary := observe.Event{Type: "events_dropped", Dropped: 100}
	var out bytes.Buffer
	r, err := NewRecorder(RecorderConfig{Writer: &out, MaxEvents: 1})
	require.NoError(t, err)
	r.Observe(t.Context(), observe.Event{Type: "node_start"})
	r.Observe(t.Context(), observe.Event{Type: "node_end"})
	r.Observe(t.Context(), summary)
	require.NoError(t, r.Close(t.Context()))
	require.Equal(t, RecorderStats{Recorded: 1, Dropped: 101}, r.Stats())
	require.Contains(t, out.String(), `"Dropped":101`)

	r, err = NewRecorder(RecorderConfig{Writer: badWriter{}})
	require.NoError(t, err)
	r.Observe(t.Context(), summary)
	r.Observe(t.Context(), summary)
	require.Error(t, r.Close(t.Context()))
	require.Equal(t, RecorderStats{Dropped: 200}, r.Stats())
}
