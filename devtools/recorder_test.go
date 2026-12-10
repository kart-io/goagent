package devtools

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/observe"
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
