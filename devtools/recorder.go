// Package devtools records and displays execution observations without controlling runs.
package devtools

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/observe"
	agentErrors "github.com/kart-io/goagent/errors"
)

// RecorderConfig sets bounded asynchronous recording. Supply Writer or Path.
type RecorderConfig struct {
	Writer        io.Writer `json:"-"`
	Path          string    `json:"path"`
	QueueCapacity int       `json:"queue_capacity"`
	MaxEvents     int       `json:"max_events"`
}

// RecorderStats reports written and dropped events independently of business output.
// Dropped counts events rejected by the queue or the event limit and events lost to a Writer failure.
// An upstream "events_dropped" summary lost this way counts as the number it carries.
type RecorderStats struct{ Recorded, Dropped uint64 }

// Recorder is a nonblocking Observer. A custom Writer must eventually return.
type Recorder struct {
	mu               sync.Mutex
	queue            chan observe.Event
	done             chan struct{}
	closed           bool
	max, accepted    int
	dropped, written atomic.Uint64
	err              error
	writer           io.Writer
	owned            io.Closer
}

// NewRecorder starts an isolated writer; it never configures a tracer or model.
func NewRecorder(cfg RecorderConfig) (*Recorder, error) {
	if cfg.QueueCapacity == 0 {
		cfg.QueueCapacity = 64
	}
	if cfg.MaxEvents == 0 {
		cfg.MaxEvents = 10000
	}
	if cfg.QueueCapacity < 1 || cfg.MaxEvents < 1 {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "positive recorder limits required")
	}
	if cfg.Writer != nil && cfg.Path != "" {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "choose writer or path")
	}
	r := &Recorder{queue: make(chan observe.Event, cfg.QueueCapacity), done: make(chan struct{}), max: cfg.MaxEvents, writer: cfg.Writer}
	if cfg.Path != "" {
		if err := os.MkdirAll(filepath.Dir(cfg.Path), 0o700); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(cfg.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, err
		}
		r.writer = f
		r.owned = f
	}
	if r.writer == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "recorder writer or new path required")
	}
	go r.write()
	return r, nil
}

// Observe never waits for the writer. Overflow is visible via Stats and a trailer.
func (r *Recorder) Observe(_ context.Context, e observe.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.accepted >= r.max {
		r.dropped.Add(lost(e))
		return
	}
	select {
	case r.queue <- e:
		r.accepted++
	default:
		r.dropped.Add(lost(e))
	}
}

// lost 返回丢失 e 时应计入的事件数：汇总事件自身不是业务事件，按它携带的上游丢弃数计。
func lost(e observe.Event) uint64 {
	return max(e.Dropped, 1)
}

func (r *Recorder) write() {
	defer close(r.done)
	defer func() {
		if r.owned != nil {
			r.err = errors.Join(r.err, r.owned.Close())
		}
	}()
	for e := range r.queue {
		if r.err != nil {
			r.dropped.Add(lost(e))
			continue
		}
		if err := r.encode(e); err != nil {
			r.err = err
			r.dropped.Add(lost(e))
		} else {
			r.written.Add(1)
		}
	}
	if n := r.dropped.Load(); n > 0 && r.err == nil {
		r.err = r.encode(observe.Event{Type: "events_dropped", Dropped: n})
	}
}

// encode 写出一个事件。宿主提供的 Writer 在本 goroutine 中 panic 时转为错误，按写入失败处理：
// 由 Close 返回，之后的事件不再写出但继续计入 Dropped。
func (r *Recorder) encode(e observe.Event) (err error) {
	defer core.RecoverPanic(context.Background(), "devtools_recorder", "write", &err)
	return json.Encode(r.writer, e)
}

// Close drains already accepted events or returns ctx.Err. It cannot abort a stuck Writer.
func (r *Recorder) Close(ctx context.Context) error {
	r.mu.Lock()
	if !r.closed {
		r.closed = true
		close(r.queue)
	}
	r.mu.Unlock()
	select {
	case <-r.done:
		return r.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Stats can be read concurrently with the writer.
func (r *Recorder) Stats() RecorderStats {
	return RecorderStats{Recorded: r.written.Load(), Dropped: r.dropped.Load()}
}
