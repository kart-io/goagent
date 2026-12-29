package budget

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

type clockScope struct{ now time.Time }

func (s clockScope) Clock() interfaces.Clock {
	return interfaces.ClockFunc(func() time.Time { return s.now })
}

// 未设 WithClock 时，Bind 与 Reserve 都按执行作用域的时钟判断截止时间。
func TestBindUsesScopeClock(t *testing.T) {
	deadline := time.Date(2020, 1, 1, 0, 5, 0, 0, time.UTC)
	c, err := New(Config{RootKey: "订单排查", Version: "v1", DeadlineUnixMilli: deadline.UnixMilli()})
	require.NoError(t, err)

	early := execscope.With(context.Background(), clockScope{deadline.Add(-5 * time.Minute)})
	ctx, cancel := Bind(early, c)
	defer cancel()
	require.NoError(t, ctx.Err())
	require.NoError(t, c.Reserve(ctx, "请求"))

	late := execscope.With(context.Background(), clockScope{deadline.Add(time.Minute)})
	ctx, cancel = Bind(late, c)
	defer cancel()
	require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
}
