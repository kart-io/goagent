package cache

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestLazyCleanupReclaimsExpiredEntriesOnWrite(t *testing.T) {
	c := NewSimpleCache(time.Minute, WithoutBackgroundCleanup())
	defer c.Close()
	ctx := context.Background()
	require.NoError(t, c.Set(ctx, "expired", "旧值", time.Nanosecond))
	c.nextCleanup.Store(0)
	require.NoError(t, c.Set(ctx, "fresh", "新值", time.Minute))
	size := 0
	c.data.Range(func(key, value any) bool { size++; return true })
	require.Equal(t, 1, size, "新写入需要回收已过期的其他键")
	value, err := c.Get(ctx, "fresh")
	require.NoError(t, err)
	require.Equal(t, "新值", value)
}

// 只有读取时也回收其他到期条目，未命中的读取同样触发。
func TestLazyCleanupReclaimsExpiredEntriesOnRead(t *testing.T) {
	ctx := context.Background()
	for name, read := range map[string]func(c *SimpleCache){
		"Get": func(c *SimpleCache) { _, _ = c.Get(ctx, "未写入的键") },
		"Has": func(c *SimpleCache) { _, _ = c.Has(ctx, "未写入的键") },
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			c := NewSimpleCache(time.Minute, WithoutBackgroundCleanup(), WithClock(func() time.Time { return now }))
			for _, city := range []string{"北京", "上海", "杭州"} {
				require.NoError(t, c.Set(ctx, city, "晴", 0))
			}
			read(c)
			require.EqualValues(t, 3, c.GetStats().Size)
			now = now.Add(time.Hour)
			read(c)
			require.Zero(t, c.GetStats().Size)
		})
	}
}
