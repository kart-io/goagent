package httpclient_test

import (
	"sync"
	"testing"
	"time"

	"github.com/kart-io/goagent/utils/httpclient"
)

// TestClientCaching 测试客户端缓存功能
func TestClientCaching(t *testing.T) {
	// 清空缓存
	httpclient.ClearCache()

	config1 := &httpclient.Config{
		Timeout: 30 * time.Second,
		Headers: map[string]string{
			"Content-Type": "application/json",
			"X-API-Key":    "test-key-1",
		},
		BaseURL: "https://api.example.com",
	}

	config2 := &httpclient.Config{
		Timeout: 30 * time.Second,
		Headers: map[string]string{
			"Content-Type": "application/json",
			"X-API-Key":    "test-key-1",
		},
		BaseURL: "https://api.example.com",
	}

	config3 := &httpclient.Config{
		Timeout: 30 * time.Second,
		Headers: map[string]string{
			"Content-Type": "application/json",
			"X-API-Key":    "test-key-2", // 不同的 API Key
		},
		BaseURL: "https://api.example.com",
	}

	// 测试相同配置共享底层 Transport 连接池且返回独立 Client 实例
	client1 := httpclient.GetOrCreateClient(config1)
	client2 := httpclient.GetOrCreateClient(config2)

	if client1 == client2 {
		t.Error("相同配置应返回各自独立的 Client 实例以隔离可变状态")
	}
	if client1.Resty().GetClient().Transport != client2.Resty().GetClient().Transport {
		t.Error("相同配置应该共享同一底层 Transport 连接池")
	}

	// 测试不同配置使用不同底层 Transport
	client3 := httpclient.GetOrCreateClient(config3)

	if client1.Resty().GetClient().Transport == client3.Resty().GetClient().Transport {
		t.Error("不同配置应该使用不同的底层 Transport")
	}

	// 验证缓存统计
	stats := httpclient.GetCacheStats()
	if stats["cached_clients"] != 2 {
		t.Errorf("期望缓存 2 个连接池，实际缓存 %d 个", stats["cached_clients"])
	}
}

// TestClientCachingConcurrency 测试并发场景下的客户端缓存
func TestClientCachingConcurrency(t *testing.T) {
	httpclient.ClearCache()

	config := &httpclient.Config{
		Timeout: 30 * time.Second,
		Headers: map[string]string{
			"Content-Type": "application/json",
		},
		BaseURL: "https://api.test.com",
	}

	const goroutines = 100
	var wg sync.WaitGroup
	clients := make([]*httpclient.Client, goroutines)

	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func(index int) {
			defer wg.Done()
			clients[index] = httpclient.GetOrCreateClient(config)
		}(i)
	}
	wg.Wait()

	// 验证所有 goroutine 共享同一个底层 Transport 连接池
	firstTransport := clients[0].Resty().GetClient().Transport
	for i := 1; i < goroutines; i++ {
		if clients[i].Resty().GetClient().Transport != firstTransport {
			t.Errorf("并发场景下，第 %d 个客户端底层 Transport 与第一个不同", i)
		}
	}

	// 验证只缓存了 1 个连接池
	stats := httpclient.GetCacheStats()
	if stats["cached_clients"] != 1 {
		t.Errorf("并发场景下应该只缓存 1 个连接池，实际缓存 %d 个", stats["cached_clients"])
	}
}

// TestClearCache 测试清空缓存功能
func TestClearCache(t *testing.T) {
	httpclient.ClearCache()

	config := &httpclient.Config{
		BaseURL: "https://api.test.com",
	}

	// 创建客户端
	_ = httpclient.GetOrCreateClient(config)

	// 验证缓存中有客户端
	stats := httpclient.GetCacheStats()
	if stats["cached_clients"] != 1 {
		t.Error("清空前应该有 1 个缓存的客户端")
	}

	// 清空缓存
	httpclient.ClearCache()

	// 验证缓存已清空
	stats = httpclient.GetCacheStats()
	if stats["cached_clients"] != 0 {
		t.Error("清空后应该没有缓存的客户端")
	}
}

// TestCachingEnabled 测试启用/禁用缓存
func TestCachingEnabled(t *testing.T) {
	httpclient.ClearCache()

	config := &httpclient.Config{
		BaseURL: "https://api.test.com",
	}

	// 启用缓存
	httpclient.SetCachingEnabled(true)
	client1 := httpclient.GetOrCreateClient(config)
	client2 := httpclient.GetOrCreateClient(config)

	if client1.Resty().GetClient().Transport != client2.Resty().GetClient().Transport {
		t.Error("启用缓存时，相同配置应该共享同一底层 Transport")
	}

	// 禁用缓存
	httpclient.SetCachingEnabled(false)
	client3 := httpclient.GetOrCreateClient(config)
	client4 := httpclient.GetOrCreateClient(config)

	if client3.Resty().GetClient().Transport == client4.Resty().GetClient().Transport {
		t.Error("禁用缓存时，每次应该创建新的底层 Transport")
	}

	// 重新启用缓存（为后续测试）
	httpclient.SetCachingEnabled(true)
}

// BenchmarkClientCreation 基准测试：直接创建客户端
func BenchmarkClientCreation(b *testing.B) {
	config := &httpclient.Config{
		Timeout: 30 * time.Second,
		Headers: map[string]string{
			"Content-Type": "application/json",
		},
		BaseURL: "https://api.test.com",
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = httpclient.NewClient(config)
	}
}

// BenchmarkClientCaching 基准测试：使用缓存获取客户端
func BenchmarkClientCaching(b *testing.B) {
	httpclient.ClearCache()

	config := &httpclient.Config{
		Timeout: 30 * time.Second,
		Headers: map[string]string{
			"Content-Type": "application/json",
		},
		BaseURL: "https://api.test.com",
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = httpclient.GetOrCreateClient(config)
	}
}

// BenchmarkClientCachingParallel 基准测试：并发使用缓存
func BenchmarkClientCachingParallel(b *testing.B) {
	httpclient.ClearCache()

	config := &httpclient.Config{
		Timeout: 30 * time.Second,
		Headers: map[string]string{
			"Content-Type": "application/json",
		},
		BaseURL: "https://api.test.com",
	}

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_ = httpclient.GetOrCreateClient(config)
		}
	})
}

// TestClientCachingDistinguishesBehaviorFields 超时、重试等影响请求行为的配置不同，不能共用同一客户端
func TestClientCachingDistinguishesBehaviorFields(t *testing.T) {
	base := func() *httpclient.Config {
		return &httpclient.Config{
			Timeout: 30 * time.Second,
			Headers: map[string]string{"X-API-Key": "same"},
			BaseURL: "https://api.example.com",
		}
	}
	variants := map[string]func(*httpclient.Config){
		"Timeout":             func(c *httpclient.Config) { c.Timeout = 5 * time.Second },
		"RetryCount":          func(c *httpclient.Config) { c.RetryCount = 3 },
		"RetryWaitTime":       func(c *httpclient.Config) { c.RetryWaitTime = time.Second },
		"RetryMaxWaitTime":    func(c *httpclient.Config) { c.RetryMaxWaitTime = time.Minute },
		"Debug":               func(c *httpclient.Config) { c.Debug = true },
		"DisableKeepAlive":    func(c *httpclient.Config) { c.DisableKeepAlive = true },
		"MaxIdleConnsPerHost": func(c *httpclient.Config) { c.MaxIdleConnsPerHost = 50 },
	}
	for name, mutate := range variants {
		t.Run(name, func(t *testing.T) {
			httpclient.ClearCache()
			first := httpclient.GetOrCreateClient(base())
			cfg := base()
			mutate(cfg)
			if httpclient.GetOrCreateClient(cfg).Resty().GetClient().Transport == first.Resty().GetClient().Transport {
				t.Errorf("%s 不同的配置不应复用同一底层 Transport", name)
			}
			if httpclient.GetOrCreateClient(base()).Resty().GetClient().Transport != first.Resty().GetClient().Transport {
				t.Error("相同配置应复用同一底层 Transport")
			}
		})
	}
}
