package cache

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestSimpleCache_GetSet(t *testing.T) {
	cache := NewSimpleCache(1 * time.Minute)
	defer cache.Close()

	ctx := context.Background()

	// Set
	err := cache.Set(ctx, "key1", "value1", 0)
	if err != nil {
		t.Fatalf("Set failed: %v", err)
	}

	// Get
	val, err := cache.Get(ctx, "key1")
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	if val.(string) != "value1" {
		t.Errorf("Expected value1, got %v", val)
	}
}

func TestSimpleCache_Miss(t *testing.T) {
	cache := NewSimpleCache(1 * time.Minute)
	defer cache.Close()

	ctx := context.Background()

	_, err := cache.Get(ctx, "nonexistent")
	if err != ErrCacheMiss {
		t.Errorf("Expected ErrCacheMiss, got %v", err)
	}
}

func TestSimpleCache_TTL(t *testing.T) {
	cache := NewSimpleCache(100 * time.Millisecond)
	defer cache.Close()

	ctx := context.Background()

	// Set with custom TTL
	cache.Set(ctx, "key1", "value1", 50*time.Millisecond)

	// Should exist
	val, err := cache.Get(ctx, "key1")
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	if val.(string) != "value1" {
		t.Errorf("Expected value1, got %v", val)
	}

	// Wait for expiration
	time.Sleep(60 * time.Millisecond)

	// Should be expired
	_, err = cache.Get(ctx, "key1")
	if err != ErrCacheMiss {
		t.Errorf("Expected ErrCacheMiss after expiration, got %v", err)
	}
}

func TestSimpleCache_Delete(t *testing.T) {
	cache := NewSimpleCache(1 * time.Minute)
	defer cache.Close()

	ctx := context.Background()

	cache.Set(ctx, "key1", "value1", 0)
	cache.Delete(ctx, "key1")

	_, err := cache.Get(ctx, "key1")
	if err != ErrCacheMiss {
		t.Errorf("Expected ErrCacheMiss after delete, got %v", err)
	}
}

func TestSimpleCache_Clear(t *testing.T) {
	cache := NewSimpleCache(1 * time.Minute)
	defer cache.Close()

	ctx := context.Background()

	cache.Set(ctx, "key1", "value1", 0)
	cache.Set(ctx, "key2", "value2", 0)
	cache.Clear(ctx)

	_, err := cache.Get(ctx, "key1")
	if err != ErrCacheMiss {
		t.Errorf("Expected ErrCacheMiss after clear, got %v", err)
	}

	_, err = cache.Get(ctx, "key2")
	if err != ErrCacheMiss {
		t.Errorf("Expected ErrCacheMiss after clear, got %v", err)
	}
}

func TestSimpleCache_Has(t *testing.T) {
	cache := NewSimpleCache(1 * time.Minute)
	defer cache.Close()

	ctx := context.Background()

	cache.Set(ctx, "key1", "value1", 0)

	has, err := cache.Has(ctx, "key1")
	if err != nil {
		t.Fatalf("Has failed: %v", err)
	}
	if !has {
		t.Error("Expected key1 to exist")
	}

	has, err = cache.Has(ctx, "nonexistent")
	if err != nil {
		t.Fatalf("Has failed: %v", err)
	}
	if has {
		t.Error("Expected nonexistent to not exist")
	}
}

func TestSimpleCache_Stats(t *testing.T) {
	cache := NewSimpleCache(1 * time.Minute)
	defer cache.Close()

	ctx := context.Background()

	cache.Set(ctx, "key1", "value1", 0)
	cache.Get(ctx, "key1")        // hit
	cache.Get(ctx, "nonexistent") // miss

	stats := cache.GetStats()
	if stats.Hits != 1 {
		t.Errorf("Expected 1 hit, got %d", stats.Hits)
	}
	if stats.Misses != 1 {
		t.Errorf("Expected 1 miss, got %d", stats.Misses)
	}
	if stats.HitRate != 0.5 {
		t.Errorf("Expected 0.5 hit rate, got %f", stats.HitRate)
	}
}

func TestSimpleCacheStatsCountsSets(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		write func(c *SimpleCache) error
		want  int64
	}{
		{"Set", func(c *SimpleCache) error { return c.Set(ctx, "k", 1, 0) }, 1},
		{"SetTagged", func(c *SimpleCache) error { return c.SetTagged(ctx, "k", []byte("v"), 0, "t") }, 1},
		{"覆盖同一键各计一次", func(c *SimpleCache) error {
			if err := c.Set(ctx, "k", 1, 0); err != nil {
				return err
			}
			return c.SetTagged(ctx, "k", []byte("v"), 0, "t")
		}, 2},
		{"未写入", func(*SimpleCache) error { return nil }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := NewSimpleCache(time.Minute, WithoutBackgroundCleanup())
			defer c.Close()
			if err := tc.write(c); err != nil {
				t.Fatal(err)
			}
			if got := c.GetStats().Sets; got != tc.want {
				t.Fatalf("Sets = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestSimpleCacheStatsCountsConcurrentSets(t *testing.T) {
	const workers, perWorker = 8, 500
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		write func(c *SimpleCache, key string) error
	}{
		{"Set", func(c *SimpleCache, key string) error { return c.Set(ctx, key, 1, 0) }},
		{"SetTagged", func(c *SimpleCache, key string) error { return c.SetTagged(ctx, key, []byte("v"), 0, "t") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := NewSimpleCache(time.Minute, WithoutBackgroundCleanup())
			defer c.Close()
			var wg sync.WaitGroup
			errs := make(chan error, workers)
			for w := range workers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for i := range perWorker {
						// 键空间小于写入次数，覆盖同一键也要各计一次。
						if err := tc.write(c, "k"+string(rune('a'+(w*perWorker+i)%16))); err != nil {
							errs <- err
							return
						}
					}
				}()
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				t.Fatal(err)
			}
			if got := c.GetStats().Sets; got != workers*perWorker {
				t.Fatalf("Sets = %d, want %d", got, workers*perWorker)
			}
		})
	}
}

func TestSimpleCache_Concurrent(t *testing.T) {
	cache := NewSimpleCache(1 * time.Minute)
	defer cache.Close()

	ctx := context.Background()
	var wg sync.WaitGroup

	// Concurrent writes
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			cache.Set(ctx, "key", n, 0)
		}(i)
	}

	// Concurrent reads
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cache.Get(ctx, "key")
		}()
	}

	wg.Wait()
}

func TestSimpleCache_Cleanup(t *testing.T) {
	cache := NewSimpleCache(50 * time.Millisecond)
	defer cache.Close()

	ctx := context.Background()

	// Add entries with short TTL
	for i := 0; i < 10; i++ {
		cache.Set(ctx, "key", i, 30*time.Millisecond)
	}

	// Wait for cleanup to run
	time.Sleep(100 * time.Millisecond)

	// All should be cleaned up
	_, err := cache.Get(ctx, "key")
	if err != ErrCacheMiss {
		t.Errorf("Expected ErrCacheMiss after cleanup, got %v", err)
	}
}

// 设置上限后条目数不超过上限：先回收过期条目，仍超出时淘汰其他条目，刚写入的保留。
func TestSimpleCacheMaxEntries(t *testing.T) {
	ctx := context.Background()
	c := NewSimpleCache(time.Minute, WithoutBackgroundCleanup(), WithMaxEntries(3))
	for i := range 10 {
		key := string(rune('a' + i))
		if err := c.Set(ctx, key, i, 0); err != nil {
			t.Fatal(err)
		}
		if size := c.GetStats().Size; size > 3 {
			t.Fatalf("写入 %s 后有 %d 个条目", key, size)
		}
		if v, err := c.Get(ctx, key); err != nil || v != i {
			t.Fatalf("刚写入的 %s 不应被淘汰: %v %v", key, v, err)
		}
	}
	if err := c.Set(ctx, "j", 99, 0); err != nil || c.GetStats().Size != 3 {
		t.Fatalf("覆盖已有键不应增加条目: size=%d", c.GetStats().Size)
	}
	if err := c.Delete(ctx, "j"); err != nil {
		t.Fatal(err)
	}
	if err := c.Set(ctx, "k", 1, 0); err != nil || c.GetStats().Size != 3 {
		t.Fatalf("删除后计数应同步: size=%d", c.GetStats().Size)
	}
}

// 淘汰者读到旧条目后该键被覆盖写：仍按键淘汰，全部写入返回后不超过上限。
func TestSimpleCacheMaxEntriesHoldsUnderOverwrite(t *testing.T) {
	ctx := context.Background()
	c := NewSimpleCache(time.Minute, WithoutBackgroundCleanup(), WithMaxEntries(1))
	if err := c.Set(ctx, "北京", "晴", 0); err != nil {
		t.Fatal(err)
	}
	c.tagMu.Lock() // 固定交错：淘汰停在取锁处
	done := make(chan error, 1)
	go func() { done <- c.Set(ctx, "上海", "多云", 0) }()
	time.Sleep(20 * time.Millisecond)
	if err := c.Set(ctx, "北京", "雨", 0); err != nil {
		t.Fatal(err)
	}
	c.tagMu.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if size := c.GetStats().Size; size != 1 {
		t.Fatalf("写入全部返回后有 %d 个条目，上限 1", size)
	}
}

// 并发插入的淘汰者在锁内核对上限，不会各自淘汰一个条目而把缓存清空。
func TestSimpleCacheMaxEntriesKeepsEntriesUnderConcurrentInsert(t *testing.T) {
	ctx := context.Background()
	for range 50 {
		c := NewSimpleCache(time.Minute, WithoutBackgroundCleanup(), WithMaxEntries(1))
		_ = c.Set(ctx, "北京", "晴", 0)
		c.tagMu.Lock()
		done := make(chan error, 2)
		for _, city := range []string{"上海", "杭州"} {
			go func() { done <- c.Set(ctx, city, "多云", 0) }()
		}
		time.Sleep(time.Millisecond)
		c.tagMu.Unlock()
		for range 2 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		if size := c.GetStats().Size; size != 1 {
			t.Fatalf("并发写入两个键后有 %d 个条目，上限 1", size)
		}
	}
}
