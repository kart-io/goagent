package middleware

import (
	"context"
	cryptorand "crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"time"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/internal/execscope"
)

// DynamicPromptMiddleware modifies prompts based on context and state
type DynamicPromptMiddleware struct {
	*BaseMiddleware
	promptModifier func(*MiddlewareRequest) string
}

// NewDynamicPromptMiddleware creates a middleware that modifies prompts dynamically
func NewDynamicPromptMiddleware(modifier func(*MiddlewareRequest) string) *DynamicPromptMiddleware {
	return &DynamicPromptMiddleware{
		BaseMiddleware: NewBaseMiddleware("dynamic-prompt"),
		promptModifier: modifier,
	}
}

// OnBefore modifies the prompt based on the current context
func (m *DynamicPromptMiddleware) OnBefore(ctx context.Context, request *MiddlewareRequest) (*MiddlewareRequest, error) {
	if m.promptModifier != nil {
		// Get the current prompt from input
		if prompt, ok := request.Input.(string); ok {
			contextInfo := ""
			if userName, ok := request.Metadata["user_name"]; ok {
				contextInfo = fmt.Sprintf("\n[Context: User=%v]", userName)
			}
			if history, ok := request.Metadata["conversation_history"]; ok {
				contextInfo += fmt.Sprintf("\n[Previous context: %v]", history)
			}

			// Modify the prompt
			modifiedPrompt := m.promptModifier(request)
			if modifiedPrompt == "" {
				modifiedPrompt = prompt
			}
			request.Input = modifiedPrompt + contextInfo

			// Record modification in metadata
			if request.Metadata == nil {
				request.Metadata = make(map[string]interface{})
			}
			request.Metadata["original_prompt"] = prompt
			request.Metadata["modified_prompt"] = request.Input
		}
	}
	return request, nil
}

const minRateLimitSweepBuckets = 1024

// RateLimiterMiddleware implements rate limiting
type RateLimiterMiddleware struct {
	*BaseMiddleware
	maxRequests   int
	windowSize    time.Duration
	requestCounts map[string]*rateLimitWindow
	sweepAt       int
	mu            sync.RWMutex
}

// rateLimitWindow tracks requests in a time window
type rateLimitWindow struct {
	count       int
	windowStart time.Time
}

// NewRateLimiterMiddleware creates a rate limiting middleware
func NewRateLimiterMiddleware(maxRequests int, windowSize time.Duration) *RateLimiterMiddleware {
	return &RateLimiterMiddleware{
		BaseMiddleware: NewBaseMiddleware("rate-limiter"),
		maxRequests:    maxRequests,
		windowSize:     windowSize,
		requestCounts:  make(map[string]*rateLimitWindow),
		sweepAt:        minRateLimitSweepBuckets,
	}
}

// OnBefore checks rate limits
func (m *RateLimiterMiddleware) OnBefore(ctx context.Context, request *MiddlewareRequest) (*MiddlewareRequest, error) {
	// Extract user/session ID for rate limiting
	userID := m.getUserID(request)

	m.mu.Lock()
	defer m.mu.Unlock()

	now := execscope.Now(ctx)
	if m.sweepAt <= 0 {
		m.sweepAt = minRateLimitSweepBuckets
	}
	if len(m.requestCounts) >= m.sweepAt {
		for id, w := range m.requestCounts {
			if now.Sub(w.windowStart) > m.windowSize {
				delete(m.requestCounts, id)
			}
		}
		m.sweepAt = max(minRateLimitSweepBuckets, len(m.requestCounts)*2)
	}
	window, exists := m.requestCounts[userID]

	if !exists || now.Sub(window.windowStart) > m.windowSize {
		// New window
		m.requestCounts[userID] = &rateLimitWindow{
			count:       1,
			windowStart: now,
		}
	} else {
		// Check rate limit
		if window.count >= m.maxRequests {
			return nil, agentErrors.New(agentErrors.KindRateLimited,
				fmt.Sprintf("rate limit exceeded: %d requests in %v", m.maxRequests, m.windowSize))
		}
		window.count++
	}

	// Add rate limit info to metadata
	if request.Metadata == nil {
		request.Metadata = make(map[string]interface{})
	}
	request.Metadata["rate_limit_remaining"] = m.maxRequests - m.requestCounts[userID].count
	request.Metadata["rate_limit_reset"] = m.requestCounts[userID].windowStart.Add(m.windowSize)

	return request, nil
}

// getUserID extracts user ID from request
func (m *RateLimiterMiddleware) getUserID(request *MiddlewareRequest) string {
	if userID, ok := request.Metadata["user_id"]; ok {
		return fmt.Sprintf("%v", userID)
	}

	// Default to a generic ID
	return "default"
}

// Reset clears all rate limit windows
func (m *RateLimiterMiddleware) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requestCounts = make(map[string]*rateLimitWindow)
}

// AuthenticationMiddleware handles authentication
type AuthenticationMiddleware struct {
	*BaseMiddleware
	authFunc func(context.Context, *MiddlewareRequest) (bool, error)
}

// NewAuthenticationMiddleware creates an authentication middleware
func NewAuthenticationMiddleware(authFunc func(context.Context, *MiddlewareRequest) (bool, error)) *AuthenticationMiddleware {
	return &AuthenticationMiddleware{
		BaseMiddleware: NewBaseMiddleware("authentication"),
		authFunc:       authFunc,
	}
}

// OnBefore checks authentication
func (m *AuthenticationMiddleware) OnBefore(ctx context.Context, request *MiddlewareRequest) (*MiddlewareRequest, error) {
	if m.authFunc != nil {
		authenticated, err := m.authFunc(ctx, request)
		if err != nil {
			return nil, fmt.Errorf("authentication error: %w", err)
		}
		if !authenticated {
			return nil, agentErrors.New(agentErrors.KindPermissionDenied, "authentication failed: unauthorized")
		}

		// Mark as authenticated in metadata
		if request.Metadata == nil {
			request.Metadata = make(map[string]interface{})
		}
		request.Metadata["authenticated"] = true
	}
	return request, nil
}

// ValidationMiddleware validates requests
type ValidationMiddleware struct {
	*BaseMiddleware
	validators []func(*MiddlewareRequest) error
}

// NewValidationMiddleware creates a validation middleware
func NewValidationMiddleware(validators ...func(*MiddlewareRequest) error) *ValidationMiddleware {
	return &ValidationMiddleware{
		BaseMiddleware: NewBaseMiddleware("validation"),
		validators:     validators,
	}
}

// OnBefore validates the request
func (m *ValidationMiddleware) OnBefore(ctx context.Context, request *MiddlewareRequest) (*MiddlewareRequest, error) {
	for _, validator := range m.validators {
		if err := validator(request); err != nil {
			return nil, fmt.Errorf("validation failed: %w", err)
		}
	}

	// Mark as validated
	if request.Metadata == nil {
		request.Metadata = make(map[string]interface{})
	}
	request.Metadata["validated"] = true

	return request, nil
}

// TransformMiddleware transforms input/output
type TransformMiddleware struct {
	*BaseMiddleware
	inputTransform  func(interface{}) (interface{}, error)
	outputTransform func(interface{}) (interface{}, error)
}

// NewTransformMiddleware creates a transform middleware
func NewTransformMiddleware(
	inputTransform func(interface{}) (interface{}, error),
	outputTransform func(interface{}) (interface{}, error),
) *TransformMiddleware {
	return &TransformMiddleware{
		BaseMiddleware:  NewBaseMiddleware("transform"),
		inputTransform:  inputTransform,
		outputTransform: outputTransform,
	}
}

// OnBefore transforms the input
func (m *TransformMiddleware) OnBefore(ctx context.Context, request *MiddlewareRequest) (*MiddlewareRequest, error) {
	if m.inputTransform != nil {
		transformed, err := m.inputTransform(request.Input)
		if err != nil {
			return nil, fmt.Errorf("input transform failed: %w", err)
		}
		request.Input = transformed
	}
	return request, nil
}

// OnAfter transforms the output
func (m *TransformMiddleware) OnAfter(ctx context.Context, response *MiddlewareResponse) (*MiddlewareResponse, error) {
	if m.outputTransform != nil && response.Error == nil {
		transformed, err := m.outputTransform(response.Output)
		if err != nil {
			return nil, fmt.Errorf("output transform failed: %w", err)
		}
		response.Output = transformed
	}
	return response, nil
}

// CircuitBreakerMiddleware implements circuit breaker pattern
type CircuitBreakerMiddleware struct {
	*BaseMiddleware
	maxFailures      int
	resetTimeout     time.Duration
	failureCount     int
	lastFailureTime  time.Time
	state            string // "closed", "open", "half-open"
	halfOpenInFlight bool
	halfOpenSince    time.Time
	mu               sync.RWMutex
}

// NewCircuitBreakerMiddleware creates a circuit breaker middleware
func NewCircuitBreakerMiddleware(maxFailures int, resetTimeout time.Duration) *CircuitBreakerMiddleware {
	return &CircuitBreakerMiddleware{
		BaseMiddleware: NewBaseMiddleware("circuit-breaker"),
		maxFailures:    maxFailures,
		resetTimeout:   resetTimeout,
		state:          "closed",
	}
}

// OnBefore checks if circuit is open
func (m *CircuitBreakerMiddleware) OnBefore(ctx context.Context, request *MiddlewareRequest) (*MiddlewareRequest, error) {
	now := execscope.Now(ctx)

	m.mu.RLock()
	state := m.state
	lastFailure := m.lastFailureTime
	inFlight := m.halfOpenInFlight
	halfOpenSince := m.halfOpenSince
	m.mu.RUnlock()

	switch state {
	case "closed":
		return request, nil
	case "open":
		if now.Sub(lastFailure) <= m.resetTimeout {
			return nil, ErrCircuitOpen
		}
	case "half-open":
		if inFlight && now.Sub(halfOpenSince) <= m.resetTimeout {
			return nil, ErrCircuitOpen
		}
	}

	// 写锁内双检，避免多个并发请求同时穿过 open->half-open 边界或覆盖最新 open 状态；
	// 探针超过 resetTimeout 未回写（如下游 panic/提前中止）时回收槽位，防止永久锁死在 half-open。
	m.mu.Lock()
	defer m.mu.Unlock()
	switch m.state {
	case "closed":
		return request, nil
	case "open":
		if now.Sub(m.lastFailureTime) > m.resetTimeout {
			m.state = "half-open"
			m.halfOpenInFlight = true
			m.halfOpenSince = now
			return request, nil
		}
		return nil, ErrCircuitOpen
	case "half-open":
		if m.halfOpenInFlight && now.Sub(m.halfOpenSince) <= m.resetTimeout {
			return nil, ErrCircuitOpen
		}
		m.halfOpenInFlight = true
		m.halfOpenSince = now
		return request, nil
	}

	return request, nil
}

// OnError handles errors and updates circuit state
func (m *CircuitBreakerMiddleware) OnError(ctx context.Context, err error) error {
	if err != nil && !errors.Is(err, ErrCircuitOpen) {
		m.mu.Lock()
		defer m.mu.Unlock()

		m.failureCount++
		m.lastFailureTime = execscope.Now(ctx)
		m.halfOpenInFlight = false

		if m.state == "half-open" {
			// Failed in half-open state, go back to open
			m.state = "open"
			m.failureCount = m.maxFailures
		} else if m.failureCount >= m.maxFailures {
			// Too many failures, open the circuit
			m.state = "open"
		}
	}

	return err
}

// OnAfter handles successful responses
func (m *CircuitBreakerMiddleware) OnAfter(ctx context.Context, response *MiddlewareResponse) (*MiddlewareResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if response == nil || response.Error == nil {
		// 成功关闭半开的熔断器，并清零连续失败计数
		m.state = "closed"
		m.failureCount = 0
		m.halfOpenInFlight = false
		return response, nil
	}
	// 响应携带错误时释放半开探针槽位并按失败回退，防止 halfOpenInFlight 残留。
	m.halfOpenInFlight = false
	m.failureCount++
	m.lastFailureTime = execscope.Now(ctx)
	if m.state == "half-open" {
		m.state = "open"
		m.failureCount = m.maxFailures
	} else if m.failureCount >= m.maxFailures {
		m.state = "open"
	}
	return response, nil
}

// RandomDelayMiddleware adds random delay (for testing/simulation)
type RandomDelayMiddleware struct {
	*BaseMiddleware
	minDelay time.Duration
	maxDelay time.Duration
}

// NewRandomDelayMiddleware creates a random delay middleware
func NewRandomDelayMiddleware(minDelay, maxDelay time.Duration) *RandomDelayMiddleware {
	return &RandomDelayMiddleware{
		BaseMiddleware: NewBaseMiddleware("random-delay"),
		minDelay:       minDelay,
		maxDelay:       maxDelay,
	}
}

// OnBefore adds random delay
func (m *RandomDelayMiddleware) OnBefore(ctx context.Context, request *MiddlewareRequest) (*MiddlewareRequest, error) {
	delayRange := int64(m.maxDelay - m.minDelay)
	if delayRange > 0 {
		// Use crypto/rand for secure random number generation
		n, err := cryptorand.Int(cryptorand.Reader, big.NewInt(delayRange))
		if err != nil {
			return nil, agentErrors.Wrap(err, agentErrors.KindInternal, "failed to generate random delay")
		}
		delay := m.minDelay + time.Duration(n.Int64())
		select {
		case <-time.After(delay):
			// Delay completed
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return request, nil
}
