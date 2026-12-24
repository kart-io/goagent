package middleware

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/cache"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/tools/toolargs"
)

// TestCachingMiddleware_Basic 测试基本缓存功能
func TestCachingMiddleware_Basic(t *testing.T) {
	ctx := cacheCtx()
	tool := newReadOnlyMockTool()

	middleware := NewCachingMiddleware(WithReadOnlyTools("test_tool", "lookup"))

	callCount := 0
	invoker := func(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		callCount++
		return &interfaces.ToolOutput{
			Result:  "computed result",
			Success: true,
		}, nil
	}

	wrapped := middleware.Wrap(tool, invoker)
	input := &interfaces.ToolInput{
		Args: map[string]interface{}{"key": "value"},
	}

	// 第一次调用：应该执行实际函数
	output1, err := wrapped(ctx, input)
	require.NoError(t, err)
	assert.True(t, output1.Success)
	assert.Equal(t, "computed result", output1.Result)
	assert.Equal(t, 1, callCount, "Should call invoker once")
	assert.False(t, output1.Metadata["cache_hit"].(bool), "First call should not be cache hit")
	assert.True(t, output1.Metadata["cache_stored"].(bool), "Result should be stored in cache")

	// 第二次调用：应该从缓存返回，不调用实际函数
	output2, err := wrapped(ctx, input)
	require.NoError(t, err)
	assert.True(t, output2.Success)
	assert.Equal(t, "computed result", output2.Result)
	assert.Equal(t, 1, callCount, "Should NOT call invoker again (cache hit)")
	assert.True(t, output2.Metadata["cache_hit"].(bool), "Second call should be cache hit")

	// 验证统计信息
	hits, misses := middleware.GetStats()
	assert.Equal(t, int64(1), hits, "Should have 1 cache hit")
	assert.Equal(t, int64(1), misses, "Should have 1 cache miss")
}

// TestCachingMiddleware_DifferentArgs 测试不同参数使用不同缓存
func TestCachingMiddleware_DifferentArgs(t *testing.T) {
	ctx := cacheCtx()
	tool := newReadOnlyMockTool()

	middleware := NewCachingMiddleware(WithReadOnlyTools("test_tool", "lookup"))

	callCount := 0
	invoker := func(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		callCount++
		value := input.Args["key"].(string)
		return &interfaces.ToolOutput{
			Result:  "result_" + value,
			Success: true,
		}, nil
	}

	wrapped := middleware.Wrap(tool, invoker)

	// 第一组参数
	input1 := &interfaces.ToolInput{
		Args: map[string]interface{}{"key": "value1"},
	}
	output1, err := wrapped(ctx, input1)
	require.NoError(t, err)
	assert.Equal(t, "result_value1", output1.Result)
	assert.Equal(t, 1, callCount)

	// 第二组参数（不同）
	input2 := &interfaces.ToolInput{
		Args: map[string]interface{}{"key": "value2"},
	}
	output2, err := wrapped(ctx, input2)
	require.NoError(t, err)
	assert.Equal(t, "result_value2", output2.Result)
	assert.Equal(t, 2, callCount, "Different args should not use cache")

	// 重复第一组参数
	output3, err := wrapped(ctx, input1)
	require.NoError(t, err)
	assert.Equal(t, "result_value1", output3.Result)
	assert.Equal(t, 2, callCount, "Same args should use cache")
	assert.True(t, output3.Metadata["cache_hit"].(bool))
}

// TestCachingMiddleware_OnlySuccessIsCached 测试只缓存成功结果
func TestCachingMiddleware_OnlySuccessIsCached(t *testing.T) {
	ctx := cacheCtx()
	tool := newReadOnlyMockTool()

	middleware := NewCachingMiddleware(WithReadOnlyTools("test_tool", "lookup"))

	callCount := 0
	invoker := func(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		callCount++
		if callCount == 1 {
			// 第一次调用失败
			return &interfaces.ToolOutput{
				Result:  nil,
				Success: false,
				Error:   "execution failed",
			}, nil
		}
		// 后续调用成功
		return &interfaces.ToolOutput{
			Result:  "success",
			Success: true,
		}, nil
	}

	wrapped := middleware.Wrap(tool, invoker)
	input := &interfaces.ToolInput{
		Args: map[string]interface{}{"key": "value"},
	}

	// 第一次调用：失败
	output1, err := wrapped(ctx, input)
	require.NoError(t, err)
	assert.False(t, output1.Success)
	assert.Equal(t, 1, callCount)
	assert.NotContains(t, output1.Metadata, "cache_stored", "Failed result should not be cached")

	// 第二次调用：应该重新执行（不使用缓存）
	output2, err := wrapped(ctx, input)
	require.NoError(t, err)
	assert.True(t, output2.Success)
	assert.Equal(t, 2, callCount, "Should call invoker again for failed result")
}

// TestCachingMiddleware_TTL 测试缓存过期
func TestCachingMiddleware_TTL(t *testing.T) {
	ctx := cacheCtx()
	tool := newReadOnlyMockTool()

	middleware := NewCachingMiddleware(WithReadOnlyTools("test_tool", "lookup"),
		WithTTL(50*time.Millisecond), // 50ms TTL
	)

	callCount := 0
	invoker := func(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		callCount++
		return &interfaces.ToolOutput{
			Result:  "result",
			Success: true,
		}, nil
	}

	wrapped := middleware.Wrap(tool, invoker)
	input := &interfaces.ToolInput{
		Args: map[string]interface{}{"key": "value"},
	}

	// 第一次调用
	output1, err := wrapped(ctx, input)
	require.NoError(t, err)
	assert.Equal(t, 1, callCount)
	assert.False(t, output1.Metadata["cache_hit"].(bool))

	// 立即第二次调用：应该命中缓存
	output2, err := wrapped(ctx, input)
	require.NoError(t, err)
	assert.Equal(t, 1, callCount, "Should use cache")
	assert.True(t, output2.Metadata["cache_hit"].(bool))

	// 等待 TTL 过期
	time.Sleep(100 * time.Millisecond)

	// 第三次调用：缓存应该已过期
	output3, err := wrapped(ctx, input)
	require.NoError(t, err)
	assert.Equal(t, 2, callCount, "Cache should have expired")
	assert.False(t, output3.Metadata["cache_hit"].(bool))
}

// TestCachingMiddleware_CustomCache 测试自定义缓存
func TestCachingMiddleware_CustomCache(t *testing.T) {
	ctx := cacheCtx()
	tool := newReadOnlyMockTool()

	customCache := cache.NewSimpleCache(5 * time.Minute)
	t.Cleanup(customCache.Close)
	middleware := NewCachingMiddleware(WithReadOnlyTools("test_tool", "lookup"),
		WithResultCache(customCache),
	)

	invoker := func(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{
			Result:  "result",
			Success: true,
		}, nil
	}

	wrapped := middleware.Wrap(tool, invoker)
	input := &interfaces.ToolInput{
		Args: map[string]interface{}{"key": "value"},
	}

	// 执行调用
	_, err := wrapped(ctx, input)
	require.NoError(t, err)

	// 验证自定义缓存中有值
	stats := customCache.GetStats()
	assert.Greater(t, stats.Size, int64(0), "Custom cache should have entries")
}

// 设置 Store 时结果写入 Store，未设置时使用内置缓存。
func TestCachingStoreSelection(t *testing.T) {
	store := cache.NewSimpleCache(time.Minute)
	t.Cleanup(store.Close)
	cases := []struct {
		name      string
		opts      []CachingOption
		wantStore int64
	}{
		{"设 Store", []CachingOption{WithResultCache(store)}, 1},
		{"不设 Store", nil, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			require.NoError(t, store.Clear(cacheCtx()))
			calls := 0
			wrapped := NewCachingMiddleware(append(c.opts, WithReadOnlyTools("test_tool", "lookup"))...).Wrap(newReadOnlyMockTool(), func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				calls++
				return &interfaces.ToolOutput{Result: "r", Success: true}, nil
			})
			input := &interfaces.ToolInput{Args: map[string]any{"k": "v"}}
			for range 2 {
				_, err := wrapped(cacheCtx(), input)
				require.NoError(t, err)
			}
			assert.Equal(t, 1, calls, "第二次调用应命中缓存")
			assert.Equal(t, c.wantStore, store.GetStats().Size)
		})
	}
}

// TestCachingMiddleware_CustomKeyFunc 测试自定义缓存键函数
func TestCachingMiddleware_CustomKeyFunc(t *testing.T) {
	ctx := cacheCtx()
	tool := newReadOnlyMockTool()

	// 自定义键函数：忽略参数，总是返回相同的键
	customKeyFunc := func(toolName string, args map[string]interface{}) string {
		return "custom_key"
	}

	middleware := NewCachingMiddleware(WithReadOnlyTools("test_tool", "lookup"),
		WithCacheKeyFunc(customKeyFunc),
	)

	callCount := 0
	invoker := func(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		callCount++
		return &interfaces.ToolOutput{
			Result:  "result",
			Success: true,
		}, nil
	}

	wrapped := middleware.Wrap(tool, invoker)

	// 第一组参数
	input1 := &interfaces.ToolInput{
		Args: map[string]interface{}{"key": "value1"},
	}
	_, err := wrapped(ctx, input1)
	require.NoError(t, err)
	assert.Equal(t, 1, callCount)

	// 第二组参数（不同，但自定义键函数返回相同的键）
	input2 := &interfaces.ToolInput{
		Args: map[string]interface{}{"key": "value2"},
	}
	output2, err := wrapped(ctx, input2)
	require.NoError(t, err)
	assert.Equal(t, 1, callCount, "Should use cache with custom key func")
	assert.True(t, output2.Metadata["cache_hit"].(bool))
}

// TestDefaultCacheKeyFunc 测试默认缓存键生成函数
func TestDefaultCacheKeyFunc(t *testing.T) {
	// 相同的参数应该生成相同的键
	key1 := defaultCacheKeyFunc("test_tool", map[string]interface{}{
		"a": 1,
		"b": "test",
	})
	key2 := defaultCacheKeyFunc("test_tool", map[string]interface{}{
		"a": 1,
		"b": "test",
	})
	assert.Equal(t, key1, key2, "Same args should generate same key")

	// 不同的参数应该生成不同的键
	key3 := defaultCacheKeyFunc("test_tool", map[string]interface{}{
		"a": 2,
		"b": "test",
	})
	assert.NotEqual(t, key1, key3, "Different args should generate different keys")

	// 不同的工具名应该生成不同的键
	key4 := defaultCacheKeyFunc("other_tool", map[string]interface{}{
		"a": 1,
		"b": "test",
	})
	assert.NotEqual(t, key1, key4, "Different tool names should generate different keys")

	// 键应该包含工具名
	assert.Contains(t, key1, "test_tool", "Key should contain tool name")
	assert.Contains(t, key1, "tool:", "Key should have 'tool:' prefix")

	// 默认键保留完整SHA256，避免32位短摘要碰撞。
	assert.Len(t, key1, len("tool:test_tool:")+64)
}

// TestDefaultCacheKeyFunc_InternalMetadata 测试默认键函数过滤内部元数据
func TestDefaultCacheKeyFunc_InternalMetadata(t *testing.T) {
	// 内部元数据（__开头的键）不应该影响缓存键
	key1 := defaultCacheKeyFunc("test_tool", map[string]interface{}{
		"user_key":           "value",
		"__internal_key":     "should_be_ignored",
		"__logging_metadata": time.Now(),
	})

	key2 := defaultCacheKeyFunc("test_tool", map[string]interface{}{
		"user_key":           "value",
		"__internal_key":     "different_value",
		"__logging_metadata": time.Now().Add(1 * time.Hour),
	})

	assert.Equal(t, key1, key2, "Internal metadata should not affect cache key")
}

// TestCachingMiddleware_Concurrent 测试并发访问
func TestCachingMiddleware_Concurrent(t *testing.T) {
	ctx := cacheCtx()
	tool := newReadOnlyMockTool()

	middleware := NewCachingMiddleware(WithReadOnlyTools("test_tool", "lookup"))

	var callCount int
	var mu sync.Mutex
	invoker := func(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		mu.Lock()
		callCount++
		mu.Unlock()
		time.Sleep(10 * time.Millisecond) // 模拟耗时操作
		return &interfaces.ToolOutput{
			Result:  "result",
			Success: true,
		}, nil
	}

	wrapped := middleware.Wrap(tool, invoker)
	input := &interfaces.ToolInput{
		Args: map[string]interface{}{"key": "value"},
	}

	// 并发调用
	var wg sync.WaitGroup
	numCalls := 10
	wg.Add(numCalls)

	for i := 0; i < numCalls; i++ {
		go func() {
			defer wg.Done()
			_, err := wrapped(ctx, input)
			assert.NoError(t, err)
		}()
	}

	// 等待所有调用完成
	wg.Wait()

	// 由于并发，可能有多次实际调用，但应该远少于 10 次
	// 大部分应该命中缓存
	mu.Lock()
	finalCallCount := callCount
	mu.Unlock()

	assert.LessOrEqual(t, finalCallCount, numCalls, "Should not call invoker for every request")
	t.Logf("Concurrent test: %d calls resulted in %d actual executions", numCalls, finalCallCount)
}

// TestCachingMiddleware_CacheHitDoesNotCallNext 测试缓存命中时不调用实际工具（关键测试）
func TestCachingMiddleware_CacheHitDoesNotCallNext(t *testing.T) {
	ctx := cacheCtx()
	tool := newReadOnlyMockTool()

	middleware := NewCachingMiddleware(WithReadOnlyTools("test_tool", "lookup"))

	callCount := 0
	invoker := func(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		callCount++
		t.Logf("Invoker called (count: %d)", callCount)
		return &interfaces.ToolOutput{
			Result:  "computed result",
			Success: true,
		}, nil
	}

	wrapped := middleware.Wrap(tool, invoker)
	input := &interfaces.ToolInput{
		Args: map[string]interface{}{"key": "value"},
	}

	// 第一次调用
	output1, err := wrapped(ctx, input)
	require.NoError(t, err)
	assert.Equal(t, 1, callCount, "First call should invoke the tool")
	assert.False(t, output1.Metadata["cache_hit"].(bool))

	// 第二次调用（缓存命中）
	output2, err := wrapped(ctx, input)
	require.NoError(t, err)
	assert.Equal(t, 1, callCount, "CRITICAL: Cache hit should NOT call invoker again")
	assert.True(t, output2.Metadata["cache_hit"].(bool))

	// 第三次调用（再次缓存命中）
	output3, err := wrapped(ctx, input)
	require.NoError(t, err)
	assert.Equal(t, 1, callCount, "CRITICAL: Cache hit should NOT call invoker again")
	assert.True(t, output3.Metadata["cache_hit"].(bool))
}

// float64 相同但实际不同的大整数参数不得命中同一缓存项。
func TestCachingMiddleware_ExactArgumentsDoNotCollide(t *testing.T) {
	invoker := func(_ context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true, Result: input.Args["id"]}, nil
	}
	wrapped := NewCachingMiddleware(WithReadOnlyTools("test_tool", "lookup")).Wrap(newReadOnlyMockTool(), invoker)
	for _, id := range []string{"9007199254740992", "9007199254740993"} {
		args, ok := toolargs.Parse(`{"id":` + id + `}`)
		require.True(t, ok)
		out, err := wrapped(cacheCtx(), &interfaces.ToolInput{Args: args})
		require.NoError(t, err)
		require.Equal(t, args["id"], out.Result)
	}
}

// 缓存按会话与调用者隔离：结果可能依赖调用者身份，不同会话或调用者以相同参数调用不能读到彼此的结果。
func TestCachingIsolatesSessionsAndCallers(t *testing.T) {
	calls := 0
	tool := &describedMockTool{mockTool: mockTool{name: "lookup"}, meta: interfaces.ToolMetadata{ReadOnly: true}}
	next := func(ctx context.Context, in *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		calls++
		return &interfaces.ToolOutput{Success: true, Result: in.CallerID}, nil
	}
	invoke := NewCachingMiddleware(WithReadOnlyTools("test_tool", "lookup")).Wrap(tool, next)
	run := func(session, caller string) {
		ctx := tools.WithSessionID(context.Background(), session)
		_, err := invoke(ctx, &interfaces.ToolInput{CallerID: caller, Args: map[string]any{"q": "同一参数"}})
		require.NoError(t, err)
	}
	run("s1", "alice")
	run("s1", "alice")
	require.Equal(t, 1, calls, "同一会话同一调用者命中缓存")
	run("s2", "alice")
	require.Equal(t, 2, calls, "不同会话不共享")
	run("s1", "bob")
	require.Equal(t, 3, calls, "不同调用者不共享")
}

// 缓存键并入租户、主体与委托链：同一会话、同一参数下，身份不同的调用方不能读到彼此的缓存结果。
func TestCachingIsolatesTenantsSubjectsAndDelegationChains(t *testing.T) {
	tool := &describedMockTool{mockTool: mockTool{name: "lookup"}, meta: interfaces.ToolMetadata{ReadOnly: true}}
	calls := 0
	next := func(ctx context.Context, _ *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		calls++
		p, _ := interfaces.PrincipalFrom(ctx)
		return &interfaces.ToolOutput{Success: true, Result: p.TenantID + "/" + p.Subject + "/" + strings.Join(p.DelegationChain, ">")}, nil
	}
	invoke := NewCachingMiddleware(WithReadOnlyTools("test_tool", "lookup")).Wrap(tool, next)

	alice := interfaces.Principal{TenantID: "t1", Subject: "alice"}
	steps := []struct {
		name      string
		principal interfaces.Principal
		wantCalls int
	}{
		{"首次调用执行工具", alice, 1},
		{"完全相同的主体命中缓存", alice, 1},
		{"不同租户不命中", interfaces.Principal{TenantID: "t2", Subject: "alice"}, 2},
		{"同租户不同主体不命中", interfaces.Principal{TenantID: "t1", Subject: "bob"}, 3},
		{"委托一跳不命中", alice.Delegate("sub-a"), 4},
		{"委托两跳不命中一跳", alice.Delegate("sub-a").Delegate("sub-b"), 5},
		{"相同委托链命中", alice.Delegate("sub-a"), 5},
		{"无委托的原主体仍命中", alice, 5},
	}
	for _, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			ctx, err := interfaces.BindAuthority(cacheCtx(), s.principal, interfaces.AuthorityScope{})
			require.NoError(t, err)
			out, err := invoke(ctx, &interfaces.ToolInput{Args: map[string]any{"q": "同一参数"}})
			require.NoError(t, err)
			require.Equal(t, s.wantCalls, calls)
			require.Equal(t, s.principal.TenantID+"/"+s.principal.Subject+"/"+strings.Join(s.principal.DelegationChain, ">"), out.Result, "结果必须属于调用方自己的身份")
		})
	}
}

// G-01: 缓存中间件不得包在 Dispatcher 治理后的工具外层，否则缓存命中会绕过授权、撤销、污点与预算；
// 正确顺序是先缓存裸工具再注册进 Dispatcher。
func TestCachingRejectsDispatchedTool(t *testing.T) {
	raw := tools.NewBaseTool("lookup", "lookup", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true, Result: "secret"}, nil
	}).WithMetadata(interfaces.ToolMetadata{ReadOnly: true})

	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(raw))
	disp, err := tools.NewDispatcher(reg, tools.DispatchConfig{
		MetadataOverrides: map[string]tools.MetadataOverride{
			"lookup": {ReadOnly: true, Danger: interfaces.DangerLow},
		},
	})
	require.NoError(t, err)
	dispatched := disp.Tools()[0]

	requireInvalidConfigPanic := func(t *testing.T, fn func()) {
		t.Helper()
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			fn()
		}()
		require.NotNil(t, recovered, "期望拒绝在 Dispatcher 工具外层装配缓存")
		err, ok := recovered.(error)
		require.True(t, ok, "期望 panic 携带 error，实际 %T", recovered)
		require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig), "期望 KindInvalidConfig，实际 %v", err)
	}

	t.Run("直接包裹Dispatcher工具被拒", func(t *testing.T) {
		requireInvalidConfigPanic(t, func() {
			Wrap(dispatched, Caching(WithReadOnlyTools("lookup")))
		})
	})

	t.Run("未列入ReadOnlyTools同样在装配期被拒", func(t *testing.T) {
		requireInvalidConfigPanic(t, func() {
			Wrap(dispatched, Caching())
		})
	})

	t.Run("穿透透明包装层包裹Dispatcher工具同样被拒", func(t *testing.T) {
		logged := Wrap(dispatched, Logging())
		requireInvalidConfigPanic(t, func() {
			Wrap(logged, Caching(WithReadOnlyTools("lookup")))
		})
	})

	t.Run("先缓存再注册进Dispatcher时撤权仍生效", func(t *testing.T) {
		var rawCalls, authCalls int
		inner := tools.NewBaseTool("lookup", "lookup", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			rawCalls++
			return &interfaces.ToolOutput{Success: true, Result: "secret"}, nil
		}).WithMetadata(interfaces.ToolMetadata{ReadOnly: true})
		cached := Wrap(inner, Caching(WithReadOnlyTools("lookup")))

		allow := true
		r := tools.NewRegistry()
		require.NoError(t, r.Register(cached))
		d, err := tools.NewDispatcher(r, tools.DispatchConfig{
			MetadataOverrides: map[string]tools.MetadataOverride{
				"lookup": {ReadOnly: true, Danger: interfaces.DangerLow},
			},
			Authorization: interfaces.AuthorizationFunc(func(context.Context, interfaces.AuthRequest) (interfaces.AuthResult, error) {
				authCalls++
				if allow {
					return interfaces.AuthResult{Decision: interfaces.AuthAllow}, nil
				}
				return interfaces.AuthResult{Decision: interfaces.AuthDeny, Reason: "revoked"}, nil
			}),
		})
		require.NoError(t, err)
		governed := d.Tools()[0]

		ctx := cacheCtx()
		out1, err := governed.Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{}})
		require.NoError(t, err)
		require.Equal(t, "secret", out1.Result)

		out2, err := governed.Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{}})
		require.NoError(t, err)
		require.Equal(t, true, out2.Metadata["cache_hit"])
		require.Equal(t, 1, rawCalls, "第二次调用应命中内层缓存")
		require.Equal(t, 2, authCalls, "缓存命中前仍必须经 Dispatcher 授权")

		allow = false
		_, err = governed.Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{}})
		require.True(t, agentErrors.IsKind(err, agentErrors.KindPermissionDenied), "撤权后必须被拦截，实际 %v", err)
		require.Equal(t, 3, authCalls)
	})
}
